package panel

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// Portal WireGuard section (design wireguard-mesh §7, batch 1):
// the /u/vpn page gains a WireGuard block mirroring the OpenVPN
// device block — per-device key state, per-inbound .conf downloads
// and config QR codes, inline rename, dialog-confirmed revoke and
// add-device. Two deliberate differences from OpenVPN: no VPN
// username is required (WireGuard authenticates by key alone), and
// the QR code encodes the config text itself (the WireGuard
// standard), not a download token — there is no token to expire.

type portalWGRow struct {
	InboundID      string
	NodeName, Host string
	Port           int
	Pool           string
	FullTunnel     bool // inbound default download mode
	AllowDirect    bool // inbound allows self-built-client direct connections
	DownloadURL    string
	QRURL          string
	// Graded inter-client groups (batch 3), resolved for the
	// viewing user: Grouped says the inbound defines groups at
	// all, GroupName is this user's group ("" = ungrouped).
	Grouped   bool
	GroupName string
}

type portalWGDeviceDL struct {
	Label   string // inbound node name
	URL     string // per-device download (mode = inbound default)
	QRURL   string // per-device config QR (inbound default mode)
	MeshURL string // per-device download, mesh mode forced
	FullURL string // per-device download, full-tunnel mode forced
}

type portalWGDevice struct {
	DeviceID    string
	Name        string
	IsDefault   bool
	Fingerprint string // short public-key fingerprint ("" without a key)
	Issued      string
	Status      string // active / revoked / none (no key yet)
	StatusLabel string
	// KeySource is the credential provenance of the device's key
	// (design wireguard-p2p-client §4): "client" devices are
	// self-built-client registrations whose private key never
	// left the device — they get no downloads here.
	KeySource string
	IsClient  bool
	Downloads []portalWGDeviceDL
	Nets      []portalWGDeviceNet
}

// portalWGDeviceNet is one device's networking state on one
// inbound (batch 3): its group membership (read-only — groups are
// the admin's call) and its announced subnets (user-editable).
type portalWGDeviceNet struct {
	InboundID    string
	Label        string // inbound node name
	Grouped      bool   // the inbound defines groups at all
	GroupName    string // this user's group on the inbound ("" = ungrouped)
	StaticIP     string
	Subnets      []string
	SubnetsText  string // newline-joined, for the editor textarea
	SubnetsLabel string // comma-joined display form ("" when none)
}

// portalWGAccess lists the WireGuard inbounds the user is entitled
// to, with their nodes — the WG twin of the OpenVPN half of
// portalVPNAccess. Entitlement uses the same inboundUsers path, so
// grants (group / direct / level) behave identically.
func (s *Server) portalWGAccess(u *store.User) []portalWGRow {
	var ins []store.Inbound
	if err := s.st.DB.Where("enabled = ? AND core = ?", true, model.CoreWireGuard).
		Order("port").Find(&ins).Error; err != nil || len(ins) == 0 {
		return nil
	}
	ids := make([]string, len(ins))
	for i := range ins {
		ids[i] = ins[i].ID
	}
	users, err := s.inboundUsers(ids)
	if err != nil {
		return nil
	}
	var out []portalWGRow
	for i := range ins {
		mine := false
		for _, x := range users[ins[i].ID] {
			if x.ID == u.ID {
				mine = true
				break
			}
		}
		if !mine {
			continue
		}
		var node store.Node
		if err := s.st.DB.First(&node, "id = ?", ins[i].NodeID).Error; err != nil {
			continue
		}
		m := s.toModelInbound(&ins[i])
		out = append(out, portalWGRow{
			InboundID:   ins[i].ID,
			NodeName:    node.Name,
			Host:        nodeHost(&node),
			Port:        m.Port,
			Pool:        m.Protocol.VPNPoolV4,
			FullTunnel:  m.Protocol.WGFullTunnel,
			AllowDirect: m.Protocol.WGAllowDirect,
			DownloadURL: fmt.Sprintf("%s/vpn/wg/%s", portalPath, ins[i].ID),
			QRURL:       fmt.Sprintf("%s/vpn/wg/%s/qr", portalPath, ins[i].ID),
			Grouped:     m.Protocol.WGGroupsActive(),
			GroupName:   m.Protocol.WGGroupOf(u.ID),
		})
	}
	return out
}

// portalWGDevices builds the WireGuard device list for the VPN
// page: the union of the user's devices across both credential
// kinds (a device known only from OpenVPN appears too — its first
// WG download issues its key), default device first, then by
// DeviceID. Name and status come from the WG key row when one
// exists; the name falls back to the certificate side (renameDevice
// keeps the two in sync).
func (s *Server) portalWGDevices(c *gin.Context, u *store.User, wg []portalWGRow) []portalWGDevice {
	lang := portalLang(c)
	ids := []string{}
	seen := map[string]bool{}
	var keyRows []store.UserWGKey
	_ = s.st.DB.Where("user_id = ?", u.ID).Order("device_id ASC").Find(&keyRows).Error
	keyOf := map[string]*store.UserWGKey{}
	for i := range keyRows {
		keyOf[keyRows[i].DeviceID] = &keyRows[i]
		if !seen[keyRows[i].DeviceID] {
			seen[keyRows[i].DeviceID] = true
			ids = append(ids, keyRows[i].DeviceID)
		}
	}
	var certs []store.UserOVPNCert
	_ = s.st.DB.Where("user_id = ?", u.ID).Order("device_id ASC, issued_at DESC").Find(&certs).Error
	certName := map[string]string{}
	for _, r := range certs {
		if !seen[r.DeviceID] {
			seen[r.DeviceID] = true
			ids = append(ids, r.DeviceID)
		}
		if _, ok := certName[r.DeviceID]; !ok {
			certName[r.DeviceID] = r.DeviceName
		}
	}
	// Announced subnets + pinned addresses per (inbound, device),
	// for the per-inbound networking blocks of each device card.
	var netRows []store.WGStaticIP
	_ = s.st.DB.Where("user_id = ?", u.ID).Find(&netRows).Error
	netOf := map[string]store.WGStaticIP{}
	for _, r := range netRows {
		netOf[r.InboundID+"\x00"+r.DeviceID] = r
	}
	// ids is already default-first ("" sorts first in both queries).
	out := make([]portalWGDevice, 0, len(ids))
	for _, id := range ids {
		d := portalWGDevice{DeviceID: id, IsDefault: id == ""}
		key := keyOf[id]
		switch {
		case key != nil && key.DeviceName != "":
			d.Name = key.DeviceName
		case certName[id] != "":
			d.Name = certName[id]
		case id == "":
			d.Name = sub.PortalText(lang, "ovpnDefaultDevice")
		default:
			d.Name = sub.PortalText(lang, "ovpnUnnamedDevice")
		}
		if key != nil {
			d.KeySource = wgKeySourceOf(key)
			d.IsClient = d.KeySource == wgKeySourceClient
		}
		switch {
		case key == nil:
			d.Status = "none"
			d.StatusLabel = sub.PortalText(lang, "wgStatusNone")
		case key.RevokedAt != nil:
			d.Status = "revoked"
			d.StatusLabel = sub.PortalText(lang, "ovpnStatusRevoked")
		default:
			d.Status = "active"
			d.StatusLabel = sub.PortalText(lang, "ovpnStatusActive")
			d.Fingerprint = wgShortFingerprint(key.PubKey)
			d.Issued = key.CreatedAt.Format("2006-01-02")
		}
		for _, in := range wg {
			n := portalWGDeviceNet{
				InboundID: in.InboundID, Label: in.NodeName,
				Grouped: in.Grouped, GroupName: in.GroupName,
			}
			if row, ok := netOf[in.InboundID+"\x00"+id]; ok {
				n.StaticIP = row.IP
				n.Subnets = wgSubnetList(row)
				n.SubnetsText = strings.Join(n.Subnets, "\n")
				n.SubnetsLabel = strings.Join(n.Subnets, ", ")
			}
			d.Nets = append(d.Nets, n)
		}
		// Downloads are offered for live keys and for devices with
		// no key yet (the download issues the first key). A revoked
		// key is NOT silently revived by a download click — the
		// admin reissues it, or the user adds a new device.
		// Self-built-client devices never get downloads: their
		// private key exists only on the device itself.
		if d.Status != "revoked" && !d.IsClient {
			for _, in := range wg {
				d.Downloads = append(d.Downloads, portalWGDeviceDL{
					Label:   in.NodeName,
					URL:     fmt.Sprintf("%s?deviceId=%s", in.DownloadURL, id),
					QRURL:   fmt.Sprintf("%s?deviceId=%s", in.QRURL, id),
					MeshURL: fmt.Sprintf("%s?deviceId=%s&mode=mesh", in.DownloadURL, id),
					FullURL: fmt.Sprintf("%s?deviceId=%s&mode=full", in.DownloadURL, id),
				})
			}
		}
		out = append(out, d)
	}
	return out
}

// portalWGDeviceUser is the shared gate of the WG device action
// endpoints: CSRF header + signed-in portal user. Unlike OpenVPN
// there is no VPN-username requirement.
func (s *Server) portalWGDeviceUser(c *gin.Context) *store.User {
	if !portalWrite(c) {
		return nil
	}
	u := s.portalUser(c)
	if u == nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return nil
	}
	return u
}

// portalWGDeviceAdd is POST /u/vpn/wg/devices {deviceName}: issue a
// key for a NEW device (shared device cap applies).
func (s *Server) portalWGDeviceAdd(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalWGDeviceUser(c)
	if u == nil {
		return
	}
	var req portalOVPNDeviceReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	row, err := s.issueWGDeviceKey(u, req.DeviceName)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.wg_device_issue", u.Username,
		"设备 "+row.DeviceID+"，公钥指纹 "+wgShortFingerprint(row.PubKey), clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true, "deviceId": row.DeviceID})
}

// portalWGDeviceRename is POST /u/vpn/wg/devices/rename
// {deviceId, deviceName}: the shared rename — the device's OpenVPN
// side (if any) takes the same name.
func (s *Server) portalWGDeviceRename(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalWGDeviceUser(c)
	if u == nil {
		return
	}
	var req portalOVPNDeviceReq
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
	s.audit(s.portalActorFor(c, u), "user.wg_device_rename", u.Username,
		"设备 "+deviceID+" 改名为 "+strings.TrimSpace(req.DeviceName), clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// portalWGDeviceRevoke is POST /u/vpn/wg/devices/revoke
// {deviceId}: revoke exactly one device's key and release its
// pinned tunnel addresses (revokeWGKeyAndRelease).
func (s *Server) portalWGDeviceRevoke(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalWGDeviceUser(c)
	if u == nil {
		return
	}
	var req portalOVPNDeviceReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	deviceID := strings.TrimSpace(req.DeviceID)
	if deviceID != "" && !ovpnDeviceIDRe.MatchString(deviceID) {
		badRequest(c, fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", deviceID))
		return
	}
	row, err := s.revokeWGKeyAndRelease(u.ID, deviceID)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.wg_device_revoke", u.Username,
		"设备 "+row.DeviceID+"，公钥指纹 "+wgShortFingerprint(row.PubKey), clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// portalWGDeviceSubnets is POST /u/vpn/wg/devices/subnets
// {deviceId, inboundId, subnets}: the user edits the subnets one
// of their devices announces on one inbound (batch 3). Validation
// is the admin path's (saveWGClientNet): CIDR syntax, no overlap
// with the pool or with any other device's announcements on the
// inbound. Group membership is NOT editable here — it is the
// admin's call and only displayed on the page.
func (s *Server) portalWGDeviceSubnets(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalWGDeviceUser(c)
	if u == nil {
		return
	}
	var req struct {
		DeviceID  string   `json:"deviceId"`
		InboundID string   `json:"inboundId"`
		Subnets   []string `json:"subnets"`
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
	in, status, msg, err := s.resolveWGInbound(u, req.InboundID)
	if err != nil {
		serverError(c, err)
		return
	}
	if in == nil {
		c.JSON(status, gin.H{"error": msg})
		return
	}
	if err := s.saveWGClientNet(u, in, deviceID, req.Subnets); err != nil {
		badRequest(c, err)
		return
	}
	s.MarkDirty("wireguard client net", in.NodeID)
	s.audit(s.portalActorFor(c, u), "user.wg_client_net", u.Username,
		"入站 "+in.Tag+"，设备 "+deviceID, clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// portalWGProfile is the shared core of the WG download and QR
// endpoints: it resolves the caller's device (default device when
// no ?deviceId= is given), issues the device's first key when it
// has none (a revoked key is never revived here), and renders the
// config. ?mode=full|mesh overrides the inbound default.
func (s *Server) portalWGProfile(c *gin.Context) (u *store.User, in *store.Inbound, content string, ok bool) {
	u = s.portalUser(c)
	if u == nil {
		c.Redirect(http.StatusFound, portalPath+"/login")
		return nil, nil, "", false
	}
	inboundID := c.Param("inboundID")
	deviceID := strings.TrimSpace(c.Query("deviceId"))
	if deviceID != "" && !ovpnDeviceIDRe.MatchString(deviceID) {
		c.String(http.StatusBadRequest, "deviceId 不合法")
		return nil, nil, "", false
	}
	key, err := s.activeWGKeyForDevice(u.ID, deviceID)
	if err != nil {
		serverError(c, err)
		return nil, nil, "", false
	}
	if key == nil {
		row, err := s.wgKeyRow(u.ID, deviceID)
		if err != nil {
			serverError(c, err)
			return nil, nil, "", false
		}
		if row != nil {
			c.String(http.StatusNotFound, "这台设备的 WireGuard 密钥已吊销，请联系管理员重签")
			return nil, nil, "", false
		}
		if deviceID != "" {
			// A named device must be a known device (a certificate
			// or a retired key identifies it); anything else is a
			// made-up ID.
			var n int64
			if err := s.st.DB.Model(&store.UserOVPNCert{}).
				Where("user_id = ? AND device_id = ?", u.ID, deviceID).Count(&n).Error; err != nil {
				serverError(c, err)
				return nil, nil, "", false
			}
			if n == 0 {
				c.String(http.StatusNotFound, "设备不存在")
				return nil, nil, "", false
			}
		}
		if _, err := s.issueWGKeyForDevice(u, deviceID, ""); err != nil {
			badRequest(c, err)
			return nil, nil, "", false
		}
	}
	in, content, status, msg, err := s.wgConfigFor(u, inboundID, deviceID, wgDownloadMode(c))
	if err != nil {
		serverError(c, err)
		return nil, nil, "", false
	}
	if in == nil {
		c.String(status, msg)
		return nil, nil, "", false
	}
	return u, in, content, true
}

// portalWGDownload is GET /u/vpn/wg/:inboundID.
func (s *Server) portalWGDownload(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u, in, content, ok := s.portalWGProfile(c)
	if !ok {
		return
	}
	s.audit(s.portalActorFor(c, u), "user.wg_config_download", u.Username, in.Tag, clientIP(c.Request))
	c.Header("Content-Disposition", "attachment; filename=\""+wgFileName(in)+"\"")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(content))
}

// portalWGQR is GET /u/vpn/wg/:inboundID/qr: a PNG QR of the config
// text itself (the WireGuard standard import form — the official
// mobile apps scan exactly this). No token, no expiry: the QR is
// only reachable behind the portal session.
func (s *Server) portalWGQR(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u, in, content, ok := s.portalWGProfile(c)
	if !ok {
		return
	}
	pngBytes, err := ovpnQRSinglePNG(content)
	if err != nil {
		serverError(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.wg_config_qr", u.Username, in.Tag, clientIP(c.Request))
	c.Data(http.StatusOK, "image/png", pngBytes)
}
