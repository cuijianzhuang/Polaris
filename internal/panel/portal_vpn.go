package panel

import (
	_ "embed"
	"fmt"
	"html/template"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/panel/vpnexport"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// VPN section of the user center (design vpn-protocols batch 4 +
// openvpn-module batch 3, sharing one section per design §11 Q6):
// the member sees their VPN identity, the system-VPN inbounds they
// can reach with connection parameters, and their OpenVPN profiles
// with per-inbound .ovpn downloads.

//go:embed assets/portal-vpn.html
var portalVPNHTML string

var portalVPNTpl = template.Must(template.New("vpn").Funcs(template.FuncMap{"t": sub.PortalText}).Parse(portalVPNHTML))

type portalVPNRow struct {
	NodeName, Proto, Host string
	Port                  int
	PSK                   string // L2TP / XAUTH shared secret (a server ticket, shown by design)
	Group                 string // XAUTH group name
	SelfSigned            bool   // IKEv2 with a panel self-signed cert: profile pins it
	ProfileURL            string
	Exports               []portalExportLink // extra formats beyond the profile (sswan / ps1 / txt)
}

type portalExportLink struct {
	Label string
	URL   string
}

type portalOVPNRow struct {
	NodeName, Host string
	Transport      string
	Port           int
	Certpass       bool
	// TOTPRequired: this inbound demands a bound TOTP second factor
	// (ovpn-totp); the page warns users who have not bound one that
	// they will be refused at connect time.
	TOTPRequired bool
	HasCert      bool
	CertExpiry   string
	DownloadURL  string
	QRURL        string
}

// portalVPNAccess lists the VPN inbounds (both cores) the user is
// entitled to, with their nodes.
func (s *Server) portalVPNAccess(u *store.User) (ike []portalVPNRow, ovpn []portalOVPNRow) {
	var ins []store.Inbound
	if err := s.st.DB.Where("enabled = ? AND core IN ?", true, []string{string(model.CoreStrongswan), string(model.CoreOpenVPN)}).
		Order("port").Find(&ins).Error; err != nil || len(ins) == 0 {
		return nil, nil
	}
	ids := make([]string, len(ins))
	for i := range ins {
		ids[i] = ins[i].ID
	}
	users, err := s.inboundUsers(ids)
	if err != nil {
		return nil, nil
	}
	cert, _ := s.activeOVPNCert(u.ID)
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
		host := nodeHost(&node)
		switch m.Protocol.Type {
		case model.ProtoIKEv2, model.ProtoL2TP, model.ProtoIPSec:
			label := map[model.Protocol]string{
				model.ProtoIKEv2: "IKEv2", model.ProtoL2TP: "L2TP/IPsec", model.ProtoIPSec: "IPsec (XAUTH)",
			}[m.Protocol.Type]
			port := 0
			if m.Protocol.Type != model.ProtoIKEv2 {
				port = m.Port
			}
			row := portalVPNRow{
				NodeName: node.Name, Proto: label, Host: host, Port: port,
				PSK: m.Protocol.VPNPSK, Group: m.Protocol.VPNGroup,
				SelfSigned: m.Protocol.Type == model.ProtoIKEv2 && m.Protocol.VPNSelfSigned,
				ProfileURL: fmt.Sprintf("%s/vpn/mobileconfig/%s", portalPath, ins[i].ID),
			}
			for _, f := range vpnexport.Formats(m.Protocol.Type) {
				label, ok := map[string]string{
					vpnexport.FormatSSWAN: "Android 配置 (.sswan)",
					vpnexport.FormatPS1:   "Windows 脚本 (.ps1)",
					vpnexport.FormatTXT:   "参数卡 (.txt)",
				}[f]
				if !ok {
					continue
				}
				row.Exports = append(row.Exports, portalExportLink{
					Label: label,
					URL:   fmt.Sprintf("%s/vpn/export/%s?format=%s", portalPath, ins[i].ID, f),
				})
			}
			ike = append(ike, row)
		case model.ProtoOpenVPN:
			row := portalOVPNRow{
				NodeName:     node.Name,
				Host:         host,
				Port:         m.Port,
				Certpass:     m.Protocol.OVPNMode == "certpass",
				TOTPRequired: m.Protocol.OVPNMode == "certpass" && m.Protocol.OVPNTOTPRequired,
				DownloadURL:  fmt.Sprintf("%s/vpn/ovpn/%s", portalPath, ins[i].ID),
				QRURL:        fmt.Sprintf("%s/vpn/ovpn/%s/qr", portalPath, ins[i].ID),
			}
			if m.Transport.Type == model.TransTCP {
				row.Transport = "TCP"
			}
			if cert != nil {
				row.HasCert = true
				row.CertExpiry = cert.ExpiresAt.Format("2006-01-02")
			}
			ovpn = append(ovpn, row)
		}
	}
	return ike, ovpn
}

func (s *Server) portalVPNVisible(u *store.User) bool {
	if u == nil {
		return false
	}
	// WireGuard needs no VPN username (keys authenticate), so WG
	// access alone makes the page visible.
	if len(s.portalWGAccess(u)) > 0 {
		return true
	}
	if u.VPNUsername == "" {
		return false
	}
	ike, ovpn := s.portalVPNAccess(u)
	return len(ike) > 0 || len(ovpn) > 0
}

type portalVPNView struct {
	Title       string
	Lang        string
	Username    string
	HasPassword bool
	// TOTP state for the binding card (ovpn-totp): whether any of
	// the user's OpenVPN inbounds is certpass at all (the card only
	// makes sense there), whether a seed is bound, and whether an
	// inbound REQUIRES it while the user has none — the page calls
	// that out explicitly because such a user is refused at connect.
	HasCertpass       bool
	TOTPEnabled       bool
	TOTPMissingNeeded bool
	IKE               []portalVPNRow
	OVPN              []portalOVPNRow
	WG                []portalWGRow
	WGDevices         []portalWGDevice
	Devices           []portalOVPNDevice
	DeviceCount       int    // live devices (cap accounting)
	DeviceCap         int    // ovpn_max_devices_per_user; <= 0 = unlimited
	CapText           string // "3 / 5" style summary, empty when unlimited
}

// portalVPN is GET /u/vpn.
func (s *Server) portalVPN(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil || !s.portalVPNVisible(u) {
		c.Redirect(http.StatusFound, portalPath)
		return
	}
	ike, ovpn := s.portalVPNAccess(u)
	wg := s.portalWGAccess(u)
	lang := portalLang(c)
	devices := s.portalOVPNDevices(c, u, ovpn)
	count, _ := s.ovpnDeviceCount(u.ID)
	cap := s.ovpnMaxDevicesPerUser()
	data := portalVPNView{
		Title:       s.subTitle(s.st.GetSetting("site_title", "Polaris")),
		Lang:        lang,
		Username:    u.VPNUsername,
		HasPassword: u.VPNPasswordEnc != "",
		TOTPEnabled: u.VPNTOTPEnabled,
		IKE:         ike,
		OVPN:        ovpn,
		WG:          wg,
		WGDevices:   s.portalWGDevices(c, u, wg),
		Devices:     devices,
		DeviceCount: count,
		DeviceCap:   cap,
	}
	for _, r := range ovpn {
		if r.Certpass {
			data.HasCertpass = true
		}
		if r.TOTPRequired && !u.VPNTOTPEnabled {
			data.TOTPMissingNeeded = true
		}
	}
	if cap > 0 {
		data.CapText = fmt.Sprintf("%d / %d", count, cap)
	}
	s.renderPortalSection(c, http.StatusOK, "vpn", "VPN 接入", portalVPNTpl, data, u)
}

// resolveOVPNInbound resolves one OpenVPN inbound and the user's
// entitlement to it without writing a response: it returns the
// inbound, or an HTTP status + message describing the refusal (err
// is set only for server-side failures). This is the single
// entitlement check behind every .ovpn entry point — the portal
// download, the QR token issue and the admin-issued token link —
// so a token can never be minted for an inbound the download would
// refuse anyway.
func (s *Server) resolveOVPNInbound(u *store.User, inboundID string) (in *store.Inbound, status int, msg string, err error) {
	in = &store.Inbound{}
	if err := s.st.DB.First(in, "id = ? AND core = ?", inboundID, model.CoreOpenVPN).Error; err != nil {
		return nil, http.StatusNotFound, "入站不存在", nil
	}
	// Entitlement: the user must be served on this inbound.
	users, err := s.inboundUsers([]string{in.ID})
	if err != nil {
		return nil, 0, "", err
	}
	entitled := false
	for _, x := range users[in.ID] {
		if x.ID == u.ID {
			entitled = true
		}
	}
	if !entitled {
		return nil, http.StatusForbidden, "你的账号没有这个入站的使用权", nil
	}
	return in, 0, "", nil
}

// ovpnInboundFor is resolveOVPNInbound writing the refusal itself,
// in the portal's plain-text shape.
func (s *Server) ovpnInboundFor(c *gin.Context, u *store.User, inboundID string) (in *store.Inbound, ok bool) {
	in, status, msg, err := s.resolveOVPNInbound(u, inboundID)
	if err != nil {
		serverError(c, err)
		return nil, false
	}
	if status != 0 {
		c.String(status, msg)
		return nil, false
	}
	return in, true
}

// ovpnProfileFor assembles the .ovpn profile for an already
// identified user and inbound id: entitlement check, certificate
// issuance on first use, then the one assembly path
// (assembleOVPN). The session download, the admin export and the
// one-time-token download all funnel through here or assembleOVPN
// itself, so the served file can never drift between entry points.
// On any failure it has already written the response and ok is
// false.
func (s *Server) ovpnProfileFor(c *gin.Context, u *store.User, inboundID string) (in *store.Inbound, profile string, ok bool) {
	return s.ovpnProfileForCert(c, u, inboundID, nil)
}

// ovpnProfileForCert is ovpnProfileFor for one specific device
// certificate (batch 2 per-device downloads): cert must be a live
// row of this user and is used as-is — no auto-issuance, so a
// revoked or replaced certificate fails instead of silently
// serving another device's profile. A nil cert keeps the default
// device behaviour of ovpnProfileFor (auto-issue on first use).
func (s *Server) ovpnProfileForCert(c *gin.Context, u *store.User, inboundID string, want *store.UserOVPNCert) (in *store.Inbound, profile string, ok bool) {
	in, ok = s.ovpnInboundFor(c, u, inboundID)
	if !ok {
		return nil, "", false
	}
	cert := want
	if cert != nil {
		live, err := s.activeOVPNCertByID(u.ID, cert.ID)
		if err != nil {
			serverError(c, err)
			return nil, "", false
		}
		if live == nil {
			c.String(http.StatusNotFound, "这台设备的证书已失效，请回用户中心刷新后重试")
			return nil, "", false
		}
		cert = live
	} else {
		var err error
		cert, err = s.activeOVPNCert(u.ID)
		if err != nil {
			serverError(c, err)
			return nil, "", false
		}
		if cert == nil {
			if cert, err = s.issueOVPNCert(u); err != nil {
				c.String(http.StatusBadRequest, err.Error())
				return nil, "", false
			}
		}
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", in.NodeID).Error; err != nil {
		serverError(c, err)
		return nil, "", false
	}
	profile, err := s.assembleOVPN(u, in, &node, cert)
	if err != nil {
		serverError(c, err)
		return nil, "", false
	}
	return in, profile, true
}

// portalOVPNProfile resolves the portal user and assembles their
// .ovpn profile for :inboundID (see ovpnProfileFor). A ?certId=
// query selects one device certificate (batch 2 per-device
// download); without it the default device is served, with the
// historical auto-issue on first use.
func (s *Server) portalOVPNProfile(c *gin.Context) (u *store.User, in *store.Inbound, profile string, ok bool) {
	u = s.portalUser(c)
	if u == nil {
		c.Redirect(http.StatusFound, portalPath)
		return nil, nil, "", false
	}
	if certID := c.Query("certId"); certID != "" {
		cert, err := s.activeOVPNCertByID(u.ID, certID)
		if err != nil {
			serverError(c, err)
			return nil, nil, "", false
		}
		if cert == nil {
			c.String(http.StatusNotFound, "这台设备的证书已失效，请回用户中心刷新后重试")
			return nil, nil, "", false
		}
		in, profile, ok = s.ovpnProfileForCert(c, u, c.Param("inboundID"), cert)
		return u, in, profile, ok
	}
	in, profile, ok = s.ovpnProfileFor(c, u, c.Param("inboundID"))
	return u, in, profile, ok
}

// ovpnFileName is the download file name for an inbound's profile,
// shared by the session download and the one-time-token download.
func ovpnFileName(in *store.Inbound) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, in.Tag)
	return name + ".ovpn"
}

// portalVPNDownload is GET /u/vpn/ovpn/:inboundID: it issues the
// user's certificate on first use, then returns the assembled .ovpn.
func (s *Server) portalVPNDownload(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	_, in, profile, ok := s.portalOVPNProfile(c)
	if !ok {
		return
	}
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", ovpnFileName(in)))
	c.Data(http.StatusOK, "application/x-openvpn-profile", []byte(profile))
}
