package panel

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// WireGuard admin API (design wireguard-mesh §7, batch 1): the
// per-user key endpoints mirror the ovpn-cert ones in shape and
// audit discipline, and the /wireguard module endpoints serve the
// peer roster page. Device selection reuses the ovpnCertTarget
// body/query shape (certId is meaningless here and ignored).

// wgTargetDeviceID resolves a target's device for the WG handlers:
// an explicit deviceId (validated against the generated shape)
// wins; anything else means the default device.
func wgTargetDeviceID(t ovpnCertTarget) (string, error) {
	if t.DeviceID != nil {
		id := strings.TrimSpace(*t.DeviceID)
		if id != "" && !ovpnDeviceIDRe.MatchString(id) {
			return "", fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", id)
		}
		return id, nil
	}
	return "", nil
}

func wgAuditDetail(row *store.UserWGKey) string {
	detail := "公钥指纹 " + wgPubFingerprint(row.PubKey)
	if len(detail) > len("公钥指纹 ")+16 {
		detail = detail[:len("公钥指纹 ")+16] + "…"
	}
	if row.DeviceID != "" {
		detail += "，设备 " + row.DeviceID
	} else {
		detail += "，默认设备"
	}
	return detail
}

// getWGKeyHandler is GET /users/:id/wg-key: the live default-device
// key plus every key row of the user (all devices, all states) for
// the admin drawer's WireGuard section.
func (s *Server) getWGKeyHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	active, err := s.activeWGKeyForDevice(u.ID, "")
	if err != nil {
		serverError(c, err)
		return
	}
	var rows []store.UserWGKey
	if err := s.st.DB.Where("user_id = ?", u.ID).
		Order("device_id ASC").Find(&rows).Error; err != nil {
		serverError(c, err)
		return
	}
	views := make([]gin.H, 0, len(rows))
	for i := range rows {
		views = append(views, wgKeyView(&rows[i]))
	}
	var def gin.H
	if active != nil {
		def = wgKeyView(active)
	}
	c.JSON(http.StatusOK, gin.H{"wgKey": def, "wgKeys": views})
}

func (s *Server) issueWGKeyHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	t, ok := parseOVPNCertTarget(c)
	if !ok {
		return
	}
	var row *store.UserWGKey
	var err error
	switch {
	case t.NewDevice || t.DeviceName != nil:
		name := ""
		if t.DeviceName != nil {
			name = *t.DeviceName
		}
		row, err = s.issueWGDeviceKey(&u, name)
	case t.DeviceID != nil:
		var deviceID string
		deviceID, err = wgTargetDeviceID(t)
		if err == nil {
			row, err = s.issueWGKeyForDevice(&u, deviceID, "")
		}
	default:
		row, err = s.issueWGKey(&u)
	}
	if err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "user.wg_key_issue", u.Username, wgAuditDetail(row))
	c.JSON(http.StatusOK, gin.H{"wgKey": wgKeyView(row)})
}

func (s *Server) reissueWGKeyHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	t, ok := parseOVPNCertTarget(c)
	if !ok {
		return
	}
	deviceID, err := wgTargetDeviceID(t)
	if err != nil {
		badRequest(c, err)
		return
	}
	had, err := s.activeWGKeyForDevice(u.ID, deviceID)
	if err != nil {
		serverError(c, err)
		return
	}
	row, err := s.reissueWGKeyForDevice(&u, deviceID)
	if err != nil {
		badRequest(c, err)
		return
	}
	if had == nil {
		s.auditCtx(c, "user.wg_key_issue", u.Username, "重签（此前无有效密钥）"+wgAuditDetail(row))
	} else {
		s.auditCtx(c, "user.wg_key_reissue", u.Username, wgAuditDetail(row))
	}
	c.JSON(http.StatusOK, gin.H{"wgKey": wgKeyView(row)})
}

func (s *Server) revokeWGKeyHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	t, ok := parseOVPNCertTarget(c)
	if !ok {
		return
	}
	deviceID, err := wgTargetDeviceID(t)
	if err != nil {
		badRequest(c, err)
		return
	}
	row, err := s.revokeWGKeyAndRelease(u.ID, deviceID)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "user.wg_key_revoke", u.Username, wgAuditDetail(row))
	c.JSON(http.StatusOK, gin.H{"wgKey": wgKeyView(row)})
}

func (s *Server) deleteWGKeyHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	t, ok := parseOVPNCertTarget(c)
	if !ok {
		return
	}
	deviceID, err := wgTargetDeviceID(t)
	if err != nil {
		badRequest(c, err)
		return
	}
	row, err := s.purgeWGKey(u.ID, deviceID)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "user.wg_key_delete", u.Username, wgAuditDetail(row))
	c.JSON(http.StatusOK, gin.H{"deleted": true})
}

// renameWGDeviceHandler is PUT /users/:id/wg-key/device-name
// {deviceId, deviceName}: the same shared rename as the OpenVPN
// side (renameDevice), audited under its own action.
func (s *Server) renameWGDeviceHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var req struct {
		DeviceID   string `json:"deviceId"`
		DeviceName string `json:"deviceName"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID != "" && !ovpnDeviceIDRe.MatchString(deviceID) {
		badRequest(c, fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", deviceID))
		return
	}
	if err := s.renameDevice(u.ID, deviceID, req.DeviceName); err != nil {
		badRequest(c, err)
		return
	}
	detail := "设备 " + deviceID
	if deviceID == "" {
		detail = "默认设备"
	}
	s.auditCtx(c, "user.wg_device_rename", u.Username, detail+" 改名为 "+strings.TrimSpace(req.DeviceName))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// --- /wireguard module page --------------------------------------

// listWGPeersHandler is GET /wireguard/peers: the panel-wide peer
// roster — one row per key (device), with the owner's identity, the
// key fingerprint, the pinned tunnel addresses per inbound and the
// user's WireGuard inbound reach. q searches username / email /
// device name / public key / fingerprint; limit+offset page
// server-side. The envelope is always {peers, total}.
func (s *Server) listWGPeersHandler(c *gin.Context) {
	var keys []store.UserWGKey
	if err := s.st.DB.Order("created_at DESC").Find(&keys).Error; err != nil {
		serverError(c, err)
		return
	}
	users := map[string]store.User{}
	if len(keys) > 0 {
		ids := make([]string, 0, len(keys))
		seen := map[string]bool{}
		for _, r := range keys {
			if !seen[r.UserID] {
				seen[r.UserID] = true
				ids = append(ids, r.UserID)
			}
		}
		var us []store.User
		if err := s.st.DB.Where("id IN ?", ids).Find(&us).Error; err != nil {
			serverError(c, err)
			return
		}
		for _, u := range us {
			users[u.ID] = u
		}
	}
	// Pinned addresses per (user, device), with inbound tags.
	var ins []store.Inbound
	if err := s.st.DB.Where("core = ?", model.CoreWireGuard).Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	tagOf := map[string]string{}
	inIDs := make([]string, 0, len(ins))
	for _, in := range ins {
		tagOf[in.ID] = in.Tag
		inIDs = append(inIDs, in.ID)
	}
	addrOf := map[string][]gin.H{}
	if len(inIDs) > 0 {
		var rows []store.WGStaticIP
		if err := s.st.DB.Where("inbound_id IN ? AND ip <> ''", inIDs).Find(&rows).Error; err != nil {
			serverError(c, err)
			return
		}
		for _, r := range rows {
			k := r.UserID + "\x00" + r.DeviceID
			addrOf[k] = append(addrOf[k], gin.H{
				"inboundId": r.InboundID, "inboundTag": tagOf[r.InboundID], "ip": r.IP,
			})
		}
	}
	// Inbound reach per user over the WireGuard inbounds.
	reach := map[string]int{}
	if len(inIDs) > 0 {
		byInbound, err := s.inboundUsers(inIDs)
		if err != nil {
			serverError(c, err)
			return
		}
		for _, us := range byInbound {
			for _, u := range us {
				if _, ok := users[u.ID]; ok {
					reach[u.ID]++
				}
			}
		}
	}
	out := make([]gin.H, 0, len(keys))
	for i := range keys {
		r := &keys[i]
		u := users[r.UserID]
		addrs := addrOf[r.UserID+"\x00"+r.DeviceID]
		if addrs == nil {
			addrs = []gin.H{}
		}
		v := wgKeyView(r)
		v["userId"] = r.UserID
		v["username"] = u.Username
		v["email"] = u.Email
		v["addresses"] = addrs
		v["inboundCount"] = reach[r.UserID]
		out = append(out, v)
	}
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		needle := strings.ToLower(q)
		filtered := make([]gin.H, 0, len(out))
		for _, r := range out {
			hay := strings.ToLower(strings.Join([]string{
				wgRowStr(r, "username"), wgRowStr(r, "email"), wgRowStr(r, "deviceName"),
				wgRowStr(r, "pubKey"), wgRowStr(r, "fingerprint"), wgRowStr(r, "deviceId"),
			}, " "))
			if strings.Contains(hay, needle) {
				filtered = append(filtered, r)
			}
		}
		out = filtered
	}
	if status := c.Query("status"); status == "active" || status == "revoked" {
		filtered := make([]gin.H, 0, len(out))
		for _, r := range out {
			if wgRowStr(r, "status") == status {
				filtered = append(filtered, r)
			}
		}
		out = filtered
	}
	total := len(out)
	if v := c.Query("limit"); v != "" {
		if limit, err := strconv.Atoi(v); err == nil && limit > 0 {
			offset := 0
			if ov, err := strconv.Atoi(c.Query("offset")); err == nil && ov > 0 {
				offset = ov
			}
			if offset > total {
				offset = total
			}
			end := offset + limit
			if end > total {
				end = total
			}
			out = out[offset:end]
		}
	}
	c.JSON(http.StatusOK, gin.H{"peers": out, "total": total})
}

func wgRowStr(r gin.H, k string) string {
	if v, ok := r[k].(string); ok {
		return v
	}
	return ""
}

// wgSummaryHandler is GET /wireguard/summary: the module page's
// header strip — inbound / node / peer / device counts.
func (s *Server) wgSummaryHandler(c *gin.Context) {
	var ins []store.Inbound
	if err := s.st.DB.Where("core = ?", model.CoreWireGuard).Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	nodes := map[string]bool{}
	for _, in := range ins {
		nodes[in.NodeID] = true
	}
	var live, revoked int64
	if err := s.st.DB.Model(&store.UserWGKey{}).Where("revoked_at IS NULL").Count(&live).Error; err != nil {
		serverError(c, err)
		return
	}
	if err := s.st.DB.Model(&store.UserWGKey{}).Where("revoked_at IS NOT NULL").Count(&revoked).Error; err != nil {
		serverError(c, err)
		return
	}
	// Devices = distinct (user, device) pairs holding a live key.
	devices := map[string]bool{}
	var rows []store.UserWGKey
	if err := s.st.DB.Where("revoked_at IS NULL").Find(&rows).Error; err != nil {
		serverError(c, err)
		return
	}
	for _, r := range rows {
		devices[r.UserID+"\x00"+r.DeviceID] = true
	}
	// Sessions counted from the same rows the sessions table
	// serves, so the strip can never drift from it (batch 2).
	sessRows, err := s.wgSessionRows()
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"inbounds": len(ins), "nodes": len(nodes),
		"peers": live, "revoked": revoked, "devices": len(devices),
		"sessions": len(sessRows),
	})
}

// wgDownloadMode parses the ?mode= download-time choice (design
// §6): "full" / "mesh" pin the mode, anything else defers to the
// inbound default.
func wgDownloadMode(c *gin.Context) *bool {
	switch c.Query("mode") {
	case "full":
		b := true
		return &b
	case "mesh":
		b := false
		return &b
	}
	return nil
}

// wgAdminDownloadHandler is GET /wireguard/peers/download
// ?userId&inboundId&deviceId&mode: the admin-side direct .conf
// download from the roster / drawer. Every download is audited —
// the file carries the device's private key.
func (s *Server) wgAdminDownloadHandler(c *gin.Context) {
	userID := c.Query("userId")
	inboundID := c.Query("inboundId")
	if userID == "" || inboundID == "" {
		badRequest(c, fmt.Errorf("userId 与 inboundId 必填"))
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", userID).Error; err != nil {
		dbError(c, err)
		return
	}
	deviceID := c.Query("deviceId")
	if deviceID != "" && !ovpnDeviceIDRe.MatchString(deviceID) {
		badRequest(c, fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", deviceID))
		return
	}
	in, content, status, msg, err := s.wgConfigFor(&u, inboundID, deviceID, wgDownloadMode(c))
	if err != nil {
		serverError(c, err)
		return
	}
	if in == nil {
		c.JSON(status, gin.H{"error": msg})
		return
	}
	s.auditCtx(c, "user.wg_config_download_admin", u.Username, in.Tag+"，设备 "+deviceID)
	c.Header("Content-Disposition", "attachment; filename=\""+wgFileName(in)+"\"")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(content))
}

// wgAdminTokenLinkHandler is POST /wireguard/peers/token-link
// {userId, inboundId, deviceId}: mint a one-time download link for
// a device's config on one inbound (the WG twin of the OpenVPN
// admin token link). Audited like the OpenVPN one.
func (s *Server) wgAdminTokenLinkHandler(c *gin.Context) {
	var req struct {
		UserID    string `json:"userId"`
		InboundID string `json:"inboundId"`
		DeviceID  string `json:"deviceId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", req.UserID).Error; err != nil {
		dbError(c, err)
		return
	}
	if req.DeviceID != "" && !ovpnDeviceIDRe.MatchString(req.DeviceID) {
		badRequest(c, fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", req.DeviceID))
		return
	}
	in, status, msg, err := s.resolveWGInbound(&u, req.InboundID)
	if err != nil {
		serverError(c, err)
		return
	}
	if in == nil {
		c.JSON(status, gin.H{"error": msg})
		return
	}
	tok, row, err := s.mintWGProfileToken(u.ID, in.ID, req.DeviceID)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.auditCtx(c, "user.wg_token_issue_admin", u.Username, in.Tag+"，设备 "+req.DeviceID)
	c.JSON(http.StatusOK, gin.H{
		"url":       s.portalURL() + "/vpn/wg-dl/" + tok,
		"expiresAt": row.ExpiresAt,
	})
}
