package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// Streaming/AI unlock checks (design docs/design/media-unlock-check.md).
// The agent runs the probes on the node's own egress; the panel only
// dispatches, stores the latest verdict per (node, family) and serves
// it to the node list and detail views.

const mediaCheckCooldown = 60 * time.Second

// mediaCheckPortalEnabled gates showing unlock verdicts on the user
// portal and subscription pages (the admin views are not gated).
func (s *Server) mediaCheckPortalEnabled() bool {
	return s.st.GetSetting("media_check_portal", "true") == "true"
}

var (
	errMediaCommand = errors.New("流媒体检测未完成，请检查节点状态或稍后重试")
	errMediaResult  = errors.New("节点返回了无效的流媒体检测结果")
)

// mediaCheckView renders the stored rows for one node plus the live
// capability/online state the UI needs to explain an empty result.
func (s *Server) mediaCheckView(n store.Node) gin.H {
	var rows []store.NodeMediaCheck
	s.st.DB.Where("node_id = ?", n.ID).Order("family ASC").Find(&rows)
	families := make([]gin.H, 0, len(rows))
	var last time.Time
	for _, r := range rows {
		fam := gin.H{
			"family": r.Family, "exitIp": r.ExitIP, "services": r.Services.V,
			"checkedAt": r.CheckedAt, "durationMs": r.DurationMs,
		}
		if len(r.ViaServices.V) > 0 {
			fam["via"] = r.ViaServices.V
			fam["viaExitIp"] = r.ViaExitIP
		}
		families = append(families, fam)
		if r.CheckedAt.After(last) {
			last = r.CheckedAt
		}
	}
	customSvcs := []gin.H{}
	{
		probes := s.unlockServiceProbes()
		names := s.unlockCustomServiceNames()
		ks := make([]string, 0, len(probes))
		for k := range probes {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			customSvcs = append(customSvcs, gin.H{"key": k, "name": names[k]})
		}
	}
	view := gin.H{
		"customServices": customSvcs,
		"nodeId":         n.ID,
		"supported":      contains(n.AgentFeatures.V, model.MediaCheckFeature),
		"online":         s.hub.Online(n.ID),
		"families":       families,
	}
	if !last.IsZero() {
		view["checkedAt"] = last
		if remain := mediaCheckCooldown - time.Since(last); remain > 0 {
			view["cooldownSeconds"] = int(remain.Seconds()) + 1
		}
	}
	return view
}

func (s *Server) getNodeMediaCheck(c *gin.Context) {
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, s.mediaCheckView(n))
}

// listMediaChecks serves the node list's badges: every node's latest
// per-family verdicts in one payload.
func (s *Server) listMediaChecks(c *gin.Context) {
	var rows []store.NodeMediaCheck
	if err := s.st.DB.Order("node_id ASC, family ASC").Find(&rows).Error; err != nil {
		dbError(c, err)
		return
	}
	nodes := gin.H{}
	for _, r := range rows {
		entry, _ := nodes[r.NodeID].(gin.H)
		if entry == nil {
			entry = gin.H{}
			nodes[r.NodeID] = entry
		}
		entry[r.Family] = gin.H{"exitIp": r.ExitIP, "services": r.Services.V, "checkedAt": r.CheckedAt}
	}
	c.JSON(http.StatusOK, gin.H{"nodes": nodes})
}

func (s *Server) triggerNodeMediaCheck(c *gin.Context) {
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	if !contains(n.AgentFeatures.V, model.MediaCheckFeature) {
		c.JSON(http.StatusConflict, gin.H{"error": "节点 Agent 不支持流媒体检测，请先升级"})
		return
	}
	if !s.hub.Online(n.ID) {
		c.JSON(http.StatusConflict, gin.H{"error": "节点离线"})
		return
	}
	var latest store.NodeMediaCheck
	found := s.st.DB.Where("node_id = ?", n.ID).Order("checked_at DESC").Limit(1).Find(&latest).RowsAffected > 0
	if remain := mediaCheckCooldown - time.Since(latest.CheckedAt); found && remain > 0 {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "检测冷却中", "cooldownSeconds": int(remain.Seconds()) + 1})
		return
	}
	if err := s.runMediaCheck(c.Request.Context(), n.ID); err != nil {
		if errors.Is(err, errMediaCommand) || errors.Is(err, errMediaResult) {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		} else {
			serverError(c, err)
		}
		return
	}
	c.JSON(http.StatusOK, s.mediaCheckView(n))
}

// runMediaCheck dispatches one check to the agent and upserts the
// per-family verdicts. Shared by the manual trigger and the scheduler.
func (s *Server) runMediaCheck(parent context.Context, nodeID string) error {
	ctx, cancel := context.WithTimeout(parent, model.MediaCheckTimeout)
	defer cancel()
	args := map[string]string{"families": "v4,v6"}
	if probes := s.unlockServiceProbes(); len(probes) > 0 {
		if b, err := json.Marshal(probes); err == nil {
			args["probes"] = string(b)
		}
	}
	if targets := s.unlockViaTargets(nodeID); len(targets) > 0 {
		if b, err := json.Marshal(targets); err == nil {
			args["via"] = string(b)
		}
	}
	res, err := s.hub.Command(ctx, nodeID, model.MediaCheckFeature, args, model.MediaCheckTimeout-5*time.Second)
	if err != nil || !res.Ok {
		return errMediaCommand
	}
	var results []model.MediaCheckResult
	if len(res.Output) > 64*1024 || json.Unmarshal([]byte(res.Output), &results) != nil || len(results) == 0 {
		return errMediaResult
	}
	for _, r := range results {
		if r.Family != "v4" && r.Family != "v6" {
			return errMediaResult
		}
		row := store.NodeMediaCheck{
			NodeID:     nodeID,
			Family:     r.Family,
			ExitIP:     r.ExitIP,
			CheckedAt:  r.CheckedAt,
			DurationMs: r.DurationMs,
		}
		row.Services.V = r.Services
		row.ViaServices.V = r.Via
		row.ViaExitIP = r.ViaExitIP
		if err := s.st.DB.Save(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

// unlockViaTargets builds the via-path check targets for a consumer
// node (design F1): one entry per checker service with an effective
// (failover-applied) backend that has a known address. ExpectIP is the
// backend's own latest measured exit, when it has one.
func (s *Server) unlockViaTargets(nodeID string) []model.MediaViaTarget {
	if !s.unlockEnabled() {
		return nil
	}
	row := s.nodeUnlockRow(nodeID)
	if row == nil {
		return nil
	}
	eff, _ := s.effectiveUnlockRoutes(row)
	probes := s.unlockServiceProbes()
	svcKeys := append(append([]string{}, model.MediaServiceKeys...), func() []string {
		ks := make([]string, 0, len(probes))
		for k := range probes {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return ks
	}()...)
	var out []model.MediaViaTarget
	for _, svc := range svcKeys {
		backendID := eff[svc]
		if backendID == "" {
			continue
		}
		ips := s.nodeKnownIPs(backendID)
		if len(ips) == 0 {
			continue
		}
		if unlockModeOf(row, svc) == "proxy" {
			// Proxy-mode via: check through the backend's SOCKS proxy.
			if !s.nodeSupportsFeature(backendID, model.UnlockProxyFeature) {
				continue
			}
			pp, user, pass, ok := s.backendProxyCreds(backendID)
			if !ok {
				continue
			}
			out = append(out, model.MediaViaTarget{
				Service: svc, Mode: "proxy", ProbeURL: probes[svc],
				ProxyHost: ips[0], ProxyPort: pp, ProxyUser: user, ProxyPass: pass,
			})
			continue
		}
		brow := s.nodeUnlockRow(backendID)
		port := 53
		if brow != nil && brow.DNSPort > 0 {
			port = brow.DNSPort
		}
		target := model.MediaViaTarget{
			Service: svc, ProbeURL: probes[svc],
			Host: ips[0],
			DNS:  net.JoinHostPort(ips[0], fmt.Sprint(port)),
		}
		var mc store.NodeMediaCheck
		if err := s.st.DB.First(&mc, "node_id = ? AND family = ?", backendID, "v4").Error; err == nil && mc.ExitIP != "" {
			target.ExpectIP = mc.ExitIP
		}
		out = append(out, target)
		// IPv6 via path: when the backend has a known v6 egress, check
		// the unlock path over AAAA + tcp6 as well.
		if probes[svc] == "" {
			var mc6 store.NodeMediaCheck
			if err := s.st.DB.First(&mc6, "node_id = ? AND family = ?", backendID, "v6").Error; err == nil && mc6.ExitIP != "" {
				out = append(out, model.MediaViaTarget{
					Service: svc, Host: mc6.ExitIP, ExpectIP: mc6.ExitIP, Family: "v6",
					DNS: net.JoinHostPort(mc6.ExitIP, fmt.Sprint(port)),
				})
			}
		}
	}
	return out
}
