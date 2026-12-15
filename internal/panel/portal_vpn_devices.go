package panel

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// Portal OpenVPN device management (design openvpn-devices batch 2,
// §8): the user center lists every device certificate of the user
// and lets the user add a device, rename one (display name only —
// the CN never changes), revoke one device on its own, and
// download each device's own .ovpn per inbound. Revoking or losing
// one device never touches the others; with no live certificate at
// all, the historical "download auto-issues the default device"
// behaviour is unchanged (portalOVPNProfile).

type portalOVPNDeviceDL struct {
	Label string // inbound node / tag label
	URL   string // direct per-device download
	QRURL string // per-device QR (token bound to this certificate)
}

type portalOVPNDevice struct {
	CertID      string // live certificate row id ("" when not live)
	DeviceID    string
	Name        string // display name, localised fallback applied
	IsDefault   bool
	SerialTail  string // last 8 chars of the serial
	Issued      string
	Expiry      string
	Status      string // active / revoked / expired
	StatusLabel string
	Downloads   []portalOVPNDeviceDL
}

// portalOVPNDevices builds the device list for the VPN page: one
// entry per device (its newest certificate row decides name and
// status), default device first, then by DeviceID. Live devices
// get one download entry per entitled OpenVPN inbound.
func (s *Server) portalOVPNDevices(c *gin.Context, u *store.User, ovpn []portalOVPNRow) []portalOVPNDevice {
	var rows []store.UserOVPNCert
	if err := s.st.DB.Where("user_id = ?", u.ID).
		Order("device_id ASC, issued_at DESC").Find(&rows).Error; err != nil {
		return nil
	}
	lang := portalLang(c)
	now := time.Now()
	seen := map[string]bool{}
	out := make([]portalOVPNDevice, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		if seen[r.DeviceID] {
			continue
		}
		seen[r.DeviceID] = true
		status := ovpnCertStatus(r, now)
		d := portalOVPNDevice{
			DeviceID:   r.DeviceID,
			IsDefault:  r.DeviceID == "",
			Issued:     r.IssuedAt.Format("2006-01-02"),
			Expiry:     r.ExpiresAt.Format("2006-01-02"),
			Status:     status,
			SerialTail: r.Serial,
		}
		if len(d.SerialTail) > 8 {
			d.SerialTail = d.SerialTail[len(d.SerialTail)-8:]
		}
		switch {
		case r.DeviceName != "":
			d.Name = r.DeviceName
		case r.DeviceID == "":
			d.Name = sub.PortalText(lang, "ovpnDefaultDevice")
		default:
			d.Name = sub.PortalText(lang, "ovpnUnnamedDevice")
		}
		switch status {
		case "active":
			d.StatusLabel = sub.PortalText(lang, "ovpnStatusActive")
			d.CertID = r.ID
			for _, in := range ovpn {
				d.Downloads = append(d.Downloads, portalOVPNDeviceDL{
					Label: in.NodeName,
					URL:   fmt.Sprintf("%s?certId=%s", in.DownloadURL, r.ID),
					QRURL: fmt.Sprintf("%s?certId=%s", in.QRURL, r.ID),
				})
			}
		case "revoked":
			d.StatusLabel = sub.PortalText(lang, "ovpnStatusRevoked")
		default:
			d.StatusLabel = sub.PortalText(lang, "ovpnStatusExpired")
		}
		out = append(out, d)
	}
	return out
}

// portalOVPNDeviceUser is the shared gate of the device action
// endpoints: CSRF header, signed-in portal user, VPN identity set.
func (s *Server) portalOVPNDeviceUser(c *gin.Context) *store.User {
	if !portalWrite(c) {
		return nil
	}
	u := s.portalUser(c)
	if u == nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return nil
	}
	if u.VPNUsername == "" {
		badRequest(c, fmt.Errorf("尚未设置 VPN 用户名，无法管理 OpenVPN 设备"))
		return nil
	}
	return u
}

type portalOVPNDeviceReq struct {
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	CertID     string `json:"certId"`
}

// portalOVPNDeviceAdd is POST /u/vpn/ovpn/devices {deviceName}:
// issue a certificate for a NEW device. The device cap error from
// the issuance layer is returned verbatim so the page can present
// it next to the form.
func (s *Server) portalOVPNDeviceAdd(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalOVPNDeviceUser(c)
	if u == nil {
		return
	}
	var req portalOVPNDeviceReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	row, err := s.issueOVPNDeviceCert(u, req.DeviceName)
	if err != nil {
		badRequest(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.ovpn_device_issue", u.Username,
		"设备 "+row.DeviceID+"，序列号 "+row.Serial, clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true, "deviceId": row.DeviceID, "certId": row.ID})
}

// portalOVPNDeviceRename is POST /u/vpn/ovpn/devices/rename
// {deviceId, deviceName}: display name only, the certificate (and
// its CN) is untouched.
func (s *Server) portalOVPNDeviceRename(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalOVPNDeviceUser(c)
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
	if err := s.renameOVPNDevice(u.ID, deviceID, req.DeviceName); err != nil {
		badRequest(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.ovpn_device_rename", u.Username,
		"设备 "+deviceID+" 改名为 "+strings.TrimSpace(req.DeviceName), clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// portalOVPNDeviceRevoke is POST /u/vpn/ovpn/devices/revoke
// {certId} (or {deviceId}): revoke exactly one device's live
// certificate; the user's other devices keep working.
func (s *Server) portalOVPNDeviceRevoke(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalOVPNDeviceUser(c)
	if u == nil {
		return
	}
	var req portalOVPNDeviceReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	var row *store.UserOVPNCert
	var err error
	if req.CertID != "" {
		row, err = s.revokeOVPNCertByID(u, req.CertID)
	} else {
		deviceID := strings.TrimSpace(req.DeviceID)
		if deviceID != "" && !ovpnDeviceIDRe.MatchString(deviceID) {
			badRequest(c, fmt.Errorf("deviceId %q 不是 8 位小写 hex 设备 ID", deviceID))
			return
		}
		row, err = s.revokeOVPNCertForDevice(u, deviceID)
	}
	if err != nil {
		badRequest(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.ovpn_device_revoke", u.Username,
		"设备 "+row.DeviceID+"，序列号 "+row.Serial, clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
