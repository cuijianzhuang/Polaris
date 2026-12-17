package panel

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN page operations, batch 2: administrator direct profile
// download, the technical-support bundle and the cross-node summary
// strip. All three routes sit in the admin group next to the other
// roster endpoints, which the role guard already restricts to full
// administrators — the profile download hands out a user's private
// key and the bundle aggregates fleet-wide diagnostics, so neither
// may leak to a scoped role.

// adminDownloadOVPNProfileHandler is GET
// /openvpn/certs/download?userId=&inboundId=&certId=: a full
// administrator downloads one user's one device's complete .ovpn
// directly, instead of minting a one-time link for the user to use
// themselves. The bytes come from the exact self-service path
// (ovpnProfileForCert → assembleOVPN) — same entitlement gate, same
// certificate resolution, same assembly — so an admin download can
// never drift from what the user would have downloaded. certId
// binds the download to that roster row's device; without it the
// default device is served (auto-issued on first use, exactly like
// the portal download). The file contains the user's private key:
// the roster UI says so before the click, and every download is
// audited with the acting admin, the target user, the device /
// certificate and the inbound.
func (s *Server) adminDownloadOVPNProfileHandler(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	userID, inboundID, certID := strings.TrimSpace(c.Query("userId")), strings.TrimSpace(c.Query("inboundId")), strings.TrimSpace(c.Query("certId"))
	if userID == "" || inboundID == "" {
		badRequest(c, fmt.Errorf("userId 与 inboundId 必填"))
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", userID).Error; err != nil {
		dbError(c, err)
		return
	}
	var want *store.UserOVPNCert
	if certID != "" {
		cert, err := s.activeOVPNCertByID(u.ID, certID)
		if err != nil {
			serverError(c, err)
			return
		}
		if cert == nil {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "这台设备的证书已失效，无法下载"})
			return
		}
		want = cert
	}
	in, profile, ok := s.ovpnProfileForCert(c, &u, inboundID, want)
	if !ok {
		return // ovpnProfileForCert already wrote the refusal
	}
	// Resolve the certificate that was actually served (the default
	// device may have been auto-issued inside the assembly path) so
	// the audit names it precisely.
	served := want
	if served == nil {
		var err error
		if served, err = s.activeOVPNCert(u.ID); err != nil {
			serverError(c, err)
			return
		}
	}
	detail := "入站 " + in.Tag
	if served != nil {
		detail += "，证书 " + served.ID + "（序列号 " + served.Serial + "）"
		if served.DeviceID != "" {
			detail += "，设备 " + served.DeviceID
			if served.DeviceName != "" {
				detail += "（" + served.DeviceName + "）"
			}
		} else {
			detail += "，默认设备"
		}
	}
	s.auditCtx(c, "user.ovpn_profile_download_admin", u.Username, detail)
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", ovpnFileName(in)))
	c.Data(http.StatusOK, "application/x-openvpn-profile", []byte(profile))
}

// ovpnSummaryHandler is GET /openvpn/summary: the four numbers of
// the module page's summary strip, aggregated server-side so the
// strip and the sections below it always agree.
//
//   - nodes: nodes carrying at least one OpenVPN inbound.
//   - sessions: live sessions, counted from the very rows
//     GET /openvpn/sessions serves (ovpnSessionRows).
//   - certs: every issued certificate row, all statuses — the
//     roster's unfiltered total.
//   - expiring: active certificates inside the 30-day warning
//     window, the same predicate as the roster banner
//     (ovpnRosterExpiring over status + expiresAt).
func (s *Server) ovpnSummaryHandler(c *gin.Context) {
	var ins []store.Inbound
	if err := s.st.DB.Select("node_id").Where("core = ?", model.CoreOpenVPN).Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	nodeSet := map[string]bool{}
	for _, in := range ins {
		nodeSet[in.NodeID] = true
	}
	sessions, err := s.ovpnSessionRows()
	if err != nil {
		serverError(c, err)
		return
	}
	var certs []store.UserOVPNCert
	if err := s.st.DB.Select("expires_at", "revoked_at").Find(&certs).Error; err != nil {
		serverError(c, err)
		return
	}
	now := time.Now()
	expiring := 0
	for i := range certs {
		r := &certs[i]
		if ovpnCertStatus(r, now) == "active" && !r.ExpiresAt.After(now.AddDate(0, 0, 30)) {
			expiring++
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"nodes":    len(nodeSet),
		"sessions": len(sessions),
		"certs":    len(certs),
		"expiring": expiring,
	})
}

// --- Technical-support bundle -------------------------------------
//
// GET /openvpn/support-bundle builds a zip an administrator can
// hand to support: versions, a REDACTED inbound summary, per-node
// openvpn core version / status, a bounded excerpt of each node's
// daemon logs (the same core_logs channel the page's log viewer
// uses), certificate roster metadata and a bounded excerpt of the
// event history. The content list is fixed (see docs/user-guide/
// vpn.md) and everything in it is assembled field by field from a
// whitelist — no stored row is ever dumped whole, because inbound
// rows carry the sealed tls-crypt server key and user rows carry
// sealed passwords and TOTP seeds. As a fail-closed backstop the
// finished files are scanned for a private-key block before the
// zip is written; a hit aborts the generation instead of shipping.

const (
	ovpnBundleLogLines   = 200  // daemon log lines per openvpn core
	ovpnBundleEventLimit = 200  // most recent events in the excerpt
	ovpnBundleCertLimit  = 5000 // roster metadata rows, newest first
)

// ovpnBundleFile is one file of the support bundle.
type ovpnBundleFile struct {
	name string
	body string
}

// buildOVPNSupportBundle assembles the bundle files and returns the
// zipped bytes. Log collection is best-effort per node: an offline
// node's file carries the failure note instead of its logs, and
// never blocks the rest of the bundle.
func (s *Server) buildOVPNSupportBundle(ctx context.Context, now time.Time) ([]byte, error) {
	files, err := s.ovpnSupportBundleFiles(ctx, now)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Server) ovpnSupportBundleFiles(ctx context.Context, now time.Time) ([]ovpnBundleFile, error) {
	nodes := map[string]store.Node{}
	{
		var ns []store.Node
		if err := s.st.DB.Find(&ns).Error; err != nil {
			return nil, err
		}
		for _, n := range ns {
			nodes[n.ID] = n
		}
	}
	var ins []store.Inbound
	if err := s.st.DB.Where("core = ?", model.CoreOpenVPN).Order("node_id, tag").Find(&ins).Error; err != nil {
		return nil, err
	}
	var cores []store.Core
	if err := s.st.DB.Where("type = ?", model.CoreOpenVPN).Order("node_id").Find(&cores).Error; err != nil {
		return nil, err
	}

	files := []ovpnBundleFile{
		{name: "README.txt", body: ovpnBundleReadme(now)},
		{name: "summary.txt", body: s.ovpnBundleSummary(now, nodes, ins, cores)},
		{name: "inbounds.txt", body: s.ovpnBundleInbounds(nodes, ins)},
		{name: "cores.txt", body: ovpnBundleCores(nodes, cores)},
	}

	certsCSV, err := s.ovpnBundleCertsCSV(now)
	if err != nil {
		return nil, err
	}
	files = append(files, ovpnBundleFile{name: "certificates.csv", body: certsCSV})

	events, err := s.ovpnBundleEvents(nodes, ins)
	if err != nil {
		return nil, err
	}
	files = append(files, ovpnBundleFile{name: "events.txt", body: events})

	for _, core := range cores {
		files = append(files, ovpnBundleFile{
			name: "logs/" + ovpnBundleFileSlug(nodes[core.NodeID].Name) + ".log",
			body: s.ovpnBundleCoreLogs(ctx, core),
		})
	}

	// Fail-closed backstop: no file may carry a private-key block.
	// Everything above is whitelist-assembled, so a hit means a bug
	// (or a daemon log echoing key material) — refuse to ship.
	for _, f := range files {
		if strings.Contains(f.body, "-----BEGIN") && strings.Contains(f.body, "PRIVATE KEY-----") {
			return nil, fmt.Errorf("支持包文件 %s 检出私钥材料，已中止生成", f.name)
		}
	}
	return files, nil
}

func ovpnBundleReadme(now time.Time) string {
	return "Polaris OpenVPN 技术支持包\n" +
		"生成时间：" + now.Format(time.RFC3339) + "\n\n" +
		"内容清单（固定）：\n" +
		"- summary.txt：面板版本、生成时间、各相关节点的 Agent 版本\n" +
		"- inbounds.txt：OpenVPN 入站配置摘要（已脱敏：不含 tls-crypt 服务端密钥、附加指令原文）\n" +
		"- cores.txt：各节点 OpenVPN 内核的版本与运行状态\n" +
		"- logs/<节点>.log：各节点 openvpn 守护进程近期日志摘录（每节点上限 " + fmt.Sprint(ovpnBundleLogLines) + " 行）\n" +
		"- certificates.csv：证书名册元数据（CN、序列号、状态、签发 / 到期；不含任何密钥材料）\n" +
		"- events.txt：近期连接 / 断开 / 认证失败事件摘录（上限 " + fmt.Sprint(ovpnBundleEventLimit) + " 条）\n\n" +
		"脱敏口径：包内不包含任何私钥、PSK、用户密码、TOTP 种子、订阅令牌或许可证令牌；\n" +
		"生成前会对全部文件做私钥块扫描，检出即中止生成。\n"
}

func (s *Server) ovpnBundleSummary(now time.Time, nodes map[string]store.Node, ins []store.Inbound, cores []store.Core) string {
	var b strings.Builder
	fmt.Fprintf(&b, "panelVersion: %s\n", Version)
	fmt.Fprintf(&b, "generatedAt: %s\n", now.Format(time.RFC3339))
	fmt.Fprintf(&b, "openvpnInbounds: %d\n", len(ins))
	seen := map[string]bool{}
	var ids []string
	for _, in := range ins {
		if !seen[in.NodeID] {
			seen[in.NodeID] = true
			ids = append(ids, in.NodeID)
		}
	}
	for _, core := range cores {
		if !seen[core.NodeID] {
			seen[core.NodeID] = true
			ids = append(ids, core.NodeID)
		}
	}
	sort.Strings(ids)
	b.WriteString("nodes:\n")
	for _, id := range ids {
		n := nodes[id]
		fmt.Fprintf(&b, "  - name: %s\n    agentVersion: %s\n", n.Name, n.AgentVersion)
	}
	return b.String()
}

// ovpnBundleInbounds renders the redacted per-inbound summary. Only
// whitelisted, non-secret fields are read off the protocol spec:
// the sealed tls-crypt server key and the free-form directive
// blocks (an admin escape hatch that could quote anything) are
// deliberately excluded, the latter reported as a line count only.
func (s *Server) ovpnBundleInbounds(nodes map[string]store.Node, ins []store.Inbound) string {
	var b strings.Builder
	for i := range ins {
		in := &ins[i]
		m := s.toModelInbound(in)
		p := m.Protocol
		proto := "udp"
		if m.Transport.Type == model.TransTCP {
			proto = "tcp"
		}
		mode := p.OVPNMode
		if mode == "" {
			mode = "cert"
		}
		fmt.Fprintf(&b, "inbound: %s\n", in.Tag)
		fmt.Fprintf(&b, "  node: %s\n", nodes[in.NodeID].Name)
		fmt.Fprintf(&b, "  port: %d/%s\n", in.Port, proto)
		fmt.Fprintf(&b, "  enabled: %v\n", in.Enabled)
		fmt.Fprintf(&b, "  mode: %s\n", mode)
		fmt.Fprintf(&b, "  poolV4: %s\n  poolV6: %s\n", p.VPNPoolV4, p.VPNPoolV6)
		fmt.Fprintf(&b, "  redirectGateway: %v\n  clientToClient: %v\n  staticIp: %v\n", p.OVPNRedirectGW, p.OVPNClientToClient, p.OVPNStaticIP)
		fmt.Fprintf(&b, "  totpRequired: %v\n  maxClients: %d\n", p.OVPNTOTPRequired, p.OVPNMaxClients)
		fmt.Fprintf(&b, "  routes: %s\n", strings.Join(p.OVPNRoutes, ", "))
		fmt.Fprintf(&b, "  multiRemote: %v (backupRemotes: %d, remoteRandom: %v)\n", p.OVPNMultiRemote, len(p.OVPNBackupRemotes), p.OVPNRemoteRandom)
		fmt.Fprintf(&b, "  serverDirectivesLines: %d\n  clientExtraLines: %d\n",
			ovpnBundleLineCount(p.OVPNServerDirectives), ovpnBundleLineCount(p.OVPNClientExtra))
	}
	if len(ins) == 0 {
		b.WriteString("（没有 OpenVPN 入站）\n")
	}
	return b.String()
}

func ovpnBundleLineCount(s string) int {
	if strings.TrimSpace(s) == "" {
		return 0
	}
	return strings.Count(strings.TrimRight(s, "\n"), "\n") + 1
}

func ovpnBundleCores(nodes map[string]store.Node, cores []store.Core) string {
	var b strings.Builder
	for _, core := range cores {
		fmt.Fprintf(&b, "node: %s\n  coreVersion: %s\n  runningVersion: %s\n  status: %s\n",
			nodes[core.NodeID].Name, core.Version, core.RunningVersion, core.Status)
		if core.StartedAt != nil {
			fmt.Fprintf(&b, "  startedAt: %s\n", core.StartedAt.Format(time.RFC3339))
		}
		if core.Error != "" {
			fmt.Fprintf(&b, "  error: %s\n", truncateRunes(core.Error, 500))
		}
	}
	if len(cores) == 0 {
		b.WriteString("（没有节点安装 OpenVPN 内核）\n")
	}
	return b.String()
}

// ovpnBundleCertsCSV is the roster metadata export: owner, CN,
// device, serial, status and validity — never the certificate PEM
// and never any key material.
func (s *Server) ovpnBundleCertsCSV(now time.Time) (string, error) {
	var certs []store.UserOVPNCert
	if err := s.st.DB.Order("issued_at DESC").Limit(ovpnBundleCertLimit).Find(&certs).Error; err != nil {
		return "", err
	}
	users := map[string]store.User{}
	if len(certs) > 0 {
		ids := make([]string, 0, len(certs))
		seen := map[string]bool{}
		for _, r := range certs {
			if !seen[r.UserID] {
				seen[r.UserID] = true
				ids = append(ids, r.UserID)
			}
		}
		var us []store.User
		if err := s.st.DB.Select("id", "username", "vpn_username").Where("id IN ?", ids).Find(&us).Error; err != nil {
			return "", err
		}
		for _, u := range us {
			users[u.ID] = u
		}
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"username", "vpnUsername", "cn", "deviceId", "deviceName", "serial", "status", "issuedAt", "expiresAt", "revokedAt"})
	for i := range certs {
		r := &certs[i]
		u := users[r.UserID]
		revoked := ""
		if r.RevokedAt != nil {
			revoked = r.RevokedAt.Format(time.RFC3339)
		}
		_ = w.Write([]string{
			u.Username, u.VPNUsername, ovpnCertCN(u.VPNUsername, r.DeviceID),
			r.DeviceID, r.DeviceName, r.Serial, ovpnCertStatus(r, now),
			r.IssuedAt.Format(time.RFC3339), r.ExpiresAt.Format(time.RFC3339), revoked,
		})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// ovpnBundleEvents renders the most recent events with the display
// names resolved, mirroring the events tab's columns.
func (s *Server) ovpnBundleEvents(nodes map[string]store.Node, ins []store.Inbound) (string, error) {
	var events []store.OVPNEvent
	if err := s.st.DB.Order("at DESC").Limit(ovpnBundleEventLimit).Find(&events).Error; err != nil {
		return "", err
	}
	inboundTag := map[string]string{}
	for _, in := range ins {
		inboundTag[in.ID] = in.Tag
	}
	usernames := map[string]string{}
	{
		seen := map[string]bool{}
		var ids []string
		for _, e := range events {
			if e.UserID != "" && !seen[e.UserID] {
				seen[e.UserID] = true
				ids = append(ids, e.UserID)
			}
		}
		if len(ids) > 0 {
			var us []store.User
			if err := s.st.DB.Select("id", "username").Where("id IN ?", ids).Find(&us).Error; err != nil {
				return "", err
			}
			for _, u := range us {
				usernames[u.ID] = u.Username
			}
		}
	}
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "%s %s user=%s cn=%s inbound=%s node=%s remote=%s virtual=%s bytesIn=%d bytesOut=%d\n",
			e.At.Format(time.RFC3339), e.Kind, usernames[e.UserID], e.CN,
			inboundTag[e.InboundID], nodes[e.NodeID].Name, e.RemoteIP, e.VirtualIP, e.BytesIn, e.BytesOut)
	}
	if len(events) == 0 {
		b.WriteString("（近期没有 OpenVPN 事件）\n")
	}
	return b.String(), nil
}

// ovpnBundleCoreLogs fetches one node's openvpn daemon logs through
// the same hub command the page's log viewer uses, bounded to
// ovpnBundleLogLines. Any failure (offline node, old agent) becomes
// a note line in the file — the bundle still ships.
func (s *Server) ovpnBundleCoreLogs(ctx context.Context, core store.Core) string {
	res, err := s.hub.Command(ctx, core.NodeID, "core_logs",
		map[string]string{"type": string(model.CoreOpenVPN), "lines": fmt.Sprint(ovpnBundleLogLines)}, 10*time.Second)
	if err != nil {
		return fmt.Sprintf("（日志不可用：节点未连接或未响应：%v）\n", err)
	}
	if !res.Ok {
		return fmt.Sprintf("（日志不可用：%s）\n", res.Error)
	}
	if strings.TrimSpace(res.Output) == "" {
		return "（暂无日志）\n"
	}
	return res.Output
}

// ovpnBundleFileSlug makes a node name safe as a zip entry path
// segment (same character discipline as ovpnFileName).
func ovpnBundleFileSlug(name string) string {
	if name == "" {
		return "node"
	}
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, name)
}

// ovpnSupportBundleHandler is GET /openvpn/support-bundle: build
// the bundle, audit the generation, and serve it as a download.
func (s *Server) ovpnSupportBundleHandler(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	now := time.Now()
	data, err := s.buildOVPNSupportBundle(c.Request.Context(), now)
	if err != nil {
		serverError(c, err)
		return
	}
	s.auditCtx(c, "openvpn.support_bundle", "openvpn",
		fmt.Sprintf("生成 OpenVPN 技术支持包（%d 字节）", len(data)))
	name := "polaris-openvpn-support-" + now.Format("20060102-150405") + ".zip"
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", name))
	c.Data(http.StatusOK, "application/zip", data)
}
