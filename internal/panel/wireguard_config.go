package panel

import (
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// WireGuard client-config rendering and one-time download tokens
// (design wireguard-mesh §6, batch 1): the .conf twin of the
// OpenVPN profile path — same entitlement checks, same token
// discipline (hash-only storage, 5 minutes, single use), but the
// rendered artifact is a WireGuard config whose QR form is the
// plain config text rather than a download URL.

// resolveWGInbound is resolveOVPNInbound's twin for CoreWireGuard:
// it loads the inbound, rejects non-WireGuard rows, and verifies
// the user is entitled to it.
func (s *Server) resolveWGInbound(u *store.User, inboundID string) (in *store.Inbound, status int, msg string, err error) {
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", inboundID).Error; err != nil {
		if isNotFound(err) {
			return nil, http.StatusNotFound, "入站不存在", nil
		}
		return nil, 0, "", err
	}
	if row.Core != model.CoreWireGuard {
		return nil, http.StatusNotFound, "入站不存在", nil
	}
	byInbound, err := s.inboundUsers([]string{row.ID})
	if err != nil {
		return nil, 0, "", err
	}
	for _, entitled := range byInbound[row.ID] {
		if entitled.ID == u.ID {
			return &row, 0, "", nil
		}
	}
	return nil, http.StatusForbidden, "你没有这个入站的使用权限", nil
}

// wgMeshAllowedIPs builds the mesh-mode AllowedIPs list of one
// client config (design §6): the pool itself, the inbound's pushed
// routes, and every subnet announced into this inbound by any
// device — announced subnets are mesh-wide knowledge, exactly like
// the OpenVPN iroute set. Order is stable (pool, declared routes,
// sorted subnets) so re-downloads diff cleanly.
func (s *Server) wgMeshAllowedIPs(in *store.Inbound) ([]string, error) {
	_, ipnet, err := net.ParseCIDR(in.Protocol.V.VPNPoolV4)
	if err != nil {
		return nil, fmt.Errorf("地址池 %q 无效", in.Protocol.V.VPNPoolV4)
	}
	seen := map[string]bool{ipnet.String(): true}
	out := []string{ipnet.String()}
	for _, r := range in.Protocol.V.WGRoutes {
		if _, rn, err := net.ParseCIDR(r); err == nil && !seen[rn.String()] {
			seen[rn.String()] = true
			out = append(out, rn.String())
		}
	}
	var rows []store.WGStaticIP
	if err := s.st.DB.Where("inbound_id = ?", in.ID).Find(&rows).Error; err != nil {
		return nil, err
	}
	subnets := map[string]bool{}
	for _, r := range rows {
		for _, sn := range wgSubnetList(r) {
			subnets[sn] = true
		}
	}
	sorted := make([]string, 0, len(subnets))
	for sn := range subnets {
		if !seen[sn] {
			sorted = append(sorted, sn)
		}
	}
	sort.Strings(sorted)
	return append(out, sorted...), nil
}

// assembleWGConfig renders one device's .conf for one inbound
// (design §6). full selects the AllowedIPs mode: true renders
// 0.0.0.0/0 (all traffic through the tunnel), false renders the
// mesh set from wgMeshAllowedIPs. Rendering allocates (or reuses)
// the device's pinned tunnel address on this inbound.
func (s *Server) assembleWGConfig(u *store.User, in *store.Inbound, node *store.Node, key *store.UserWGKey, full bool) (string, error) {
	priv, err := s.st.Box.Open(key.PrivKeyEnc)
	if err != nil {
		return "", fmt.Errorf("设备密钥材料损坏，请重签: %w", err)
	}
	m := s.toModelInbound(in)
	addr, err := s.wgStaticIPFor(u.ID, key.DeviceID, in.ID, m.Protocol.VPNPoolV4)
	if err != nil {
		return "", err
	}
	host := nodeHost(node)
	if host == "" {
		return "", fmt.Errorf("节点缺少可用地址，无法生成客户端配置")
	}
	var allowed string
	if full {
		allowed = "0.0.0.0/0"
	} else {
		mesh, err := s.wgMeshAllowedIPs(in)
		if err != nil {
			return "", err
		}
		allowed = strings.Join(mesh, ", ")
	}
	var b strings.Builder
	b.WriteString("[Interface]\n")
	fmt.Fprintf(&b, "PrivateKey = %s\n", priv)
	fmt.Fprintf(&b, "Address = %s/32\n", addr)
	if len(m.Protocol.VPNDNS) > 0 {
		fmt.Fprintf(&b, "DNS = %s\n", strings.Join(m.Protocol.VPNDNS, ", "))
	}
	fmt.Fprintf(&b, "MTU = %d\n", m.Protocol.EffectiveWGMTU())
	b.WriteString("\n[Peer]\n")
	fmt.Fprintf(&b, "PublicKey = %s\n", m.Protocol.WGServerPublicKey)
	if key.PskEnc != "" {
		psk, err := s.st.Box.Open(key.PskEnc)
		if err != nil {
			return "", fmt.Errorf("设备预共享密钥材料损坏，请重签: %w", err)
		}
		fmt.Fprintf(&b, "PresharedKey = %s\n", psk)
	}
	fmt.Fprintf(&b, "Endpoint = %s:%d\n", host, in.Port)
	fmt.Fprintf(&b, "AllowedIPs = %s\n", allowed)
	b.WriteString("PersistentKeepalive = 25\n")
	return b.String(), nil
}

// wgConfigFor renders the config of one device of the user on one
// inbound, after the entitlement check. full == nil takes the
// inbound's default mode (WGFullTunnel); a caller-supplied mode
// (the download-time choice of design §6) wins. The device must
// hold a live key — auto-issuance is the callers' decision, made
// explicitly before calling (portal default-device downloads only).
func (s *Server) wgConfigFor(u *store.User, inboundID, deviceID string, full *bool) (in *store.Inbound, content string, status int, msg string, err error) {
	in, status, msg, err = s.resolveWGInbound(u, inboundID)
	if err != nil || in == nil {
		return in, "", status, msg, err
	}
	key, err := s.activeWGKeyForDevice(u.ID, deviceID)
	if err != nil {
		return nil, "", 0, "", err
	}
	if key == nil {
		return nil, "", http.StatusNotFound, "这台设备还没有 WireGuard 密钥，请先签发", nil
	}
	if wgKeySourceOf(key) == wgKeySourceClient {
		// Self-built-client devices hold their private key on the
		// device (design wireguard-p2p-client §4): there is no
		// config for the panel to render, in any download path.
		return nil, "", http.StatusBadRequest, "自研客户端设备没有可下发的配置（私钥只在设备本地）", nil
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", in.NodeID).Error; err != nil {
		return nil, "", 0, "", err
	}
	mode := in.Protocol.V.WGFullTunnel
	if full != nil {
		mode = *full
	}
	content, err = s.assembleWGConfig(u, in, &node, key, mode)
	if err != nil {
		return nil, "", 0, "", err
	}
	return in, content, 0, "", nil
}

// wgFileName names a downloaded .conf after its inbound tag, the
// twin of ovpnFileName.
func wgFileName(in *store.Inbound) string {
	return in.Tag + ".conf"
}

// --- One-time download tokens ------------------------------------

// mintWGProfileToken creates a one-time WireGuard config download
// token (design §6, the OVPNProfileToken discipline): only the
// SHA-256 hash is stored, the plaintext rides in the URL. Minting
// for the same (user, inbound, device) voids the previous unused
// token, so at most one live link exists per device and inbound.
// The token binds the key material live at mint time — a later
// reissue rotates the public key and the link dies with it.
func (s *Server) mintWGProfileToken(userID, inboundID, deviceID string) (string, *store.WGProfileToken, error) {
	key, err := s.activeWGKeyForDevice(userID, deviceID)
	if err != nil {
		return "", nil, err
	}
	if key == nil {
		return "", nil, fmt.Errorf("这台设备还没有 WireGuard 密钥，请先签发")
	}
	if wgKeySourceOf(key) == wgKeySourceClient {
		return "", nil, fmt.Errorf("自研客户端设备没有可下发的配置（私钥只在设备本地）")
	}
	tok := pki.Token(24)
	now := time.Now().UTC()
	row := &store.WGProfileToken{
		ID: store.NewID(), TokenHash: hashToken(tok),
		UserID: userID, InboundID: inboundID, DeviceID: deviceID, PubKey: key.PubKey,
		CreatedAt: now, ExpiresAt: now.Add(ovpnProfileTokenTTL),
	}
	err = s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ? AND inbound_id = ? AND device_id = ? AND used_at IS NULL",
			userID, inboundID, deviceID).Delete(&store.WGProfileToken{}).Error; err != nil {
			return err
		}
		return tx.Create(row).Error
	})
	if err != nil {
		return "", nil, err
	}
	// Opportunistic sweep of expired tokens (same as the OVPN twin).
	s.st.DB.Where("expires_at < ?", now).Delete(&store.WGProfileToken{})
	return tok, row, nil
}

// portalWGDownloadByToken is GET /u/vpn/wg-dl/:token: the public
// half of the admin one-time-link flow, deliberately not behind
// the portal session — the token is the credential. Unknown,
// expired and already-used tokens all get the same 404. A valid
// token is consumed atomically before the config is assembled, and
// assembly re-checks entitlement and key liveness at download
// time; a reissue since minting (public key changed) also kills
// the link.
func (s *Server) portalWGDownloadByToken(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	fail := func() {
		c.String(http.StatusNotFound, "下载链接已失效，请联系管理员重新生成")
	}
	var row store.WGProfileToken
	if err := s.st.DB.Where("token_hash = ?", hashToken(c.Param("token"))).First(&row).Error; err != nil {
		fail()
		return
	}
	now := time.Now().UTC()
	if row.UsedAt != nil || !now.Before(row.ExpiresAt) {
		fail()
		return
	}
	res := s.st.DB.Model(&store.WGProfileToken{}).
		Where("id = ? AND used_at IS NULL", row.ID).Update("used_at", now)
	if res.Error != nil {
		serverError(c, res.Error)
		return
	}
	if res.RowsAffected != 1 {
		fail()
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", row.UserID).Error; err != nil {
		fail()
		return
	}
	key, err := s.activeWGKeyForDevice(u.ID, row.DeviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	if key == nil || key.PubKey != row.PubKey {
		fail()
		return
	}
	in, content, status, msg, err := s.wgConfigFor(&u, row.InboundID, row.DeviceID, nil)
	if err != nil {
		serverError(c, err)
		return
	}
	if in == nil {
		if status == http.StatusForbidden {
			c.String(status, msg)
		} else {
			fail()
		}
		return
	}
	s.audit("user:"+u.Username, "user.wg_token_download", u.Username, in.Tag, clientIP(c.Request))
	c.Header("Content-Disposition", "attachment; filename=\""+wgFileName(in)+"\"")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(content))
}
