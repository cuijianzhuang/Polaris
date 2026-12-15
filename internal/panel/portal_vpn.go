package panel

import (
	_ "embed"
	"fmt"
	"html/template"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// VPN section of the user center (design vpn-protocols batch 4 +
// openvpn-module batch 3, sharing one section per design §11 Q6):
// the member sees their VPN identity, the system-VPN inbounds they
// can reach with connection parameters, and their OpenVPN profiles
// with per-inbound .ovpn downloads.

//go:embed assets/portal-vpn.html
var portalVPNHTML string

var portalVPNTpl = template.Must(template.New("vpn").Parse(portalVPNHTML))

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
	HasCert        bool
	CertExpiry     string
	DownloadURL    string
	QRURL          string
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
			for _, f := range vpnExportFormats(m.Protocol.Type) {
				label, ok := map[string]string{
					vpnFormatSSWAN: "Android 配置 (.sswan)",
					vpnFormatPS1:   "Windows 脚本 (.ps1)",
					vpnFormatTXT:   "参数卡 (.txt)",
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
				NodeName:    node.Name,
				Host:        host,
				Port:        m.Port,
				Certpass:    m.Protocol.OVPNMode == "certpass",
				DownloadURL: fmt.Sprintf("%s/vpn/ovpn/%s", portalPath, ins[i].ID),
				QRURL:       fmt.Sprintf("%s/vpn/ovpn/%s/qr", portalPath, ins[i].ID),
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
	if u == nil || u.VPNUsername == "" {
		return false
	}
	ike, ovpn := s.portalVPNAccess(u)
	return len(ike) > 0 || len(ovpn) > 0
}

type portalVPNView struct {
	Title       string
	Username    string
	HasPassword bool
	IKE         []portalVPNRow
	OVPN        []portalOVPNRow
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
	data := portalVPNView{
		Title:       s.subTitle(s.st.GetSetting("site_title", "Polaris")),
		Username:    u.VPNUsername,
		HasPassword: u.VPNPasswordEnc != "",
		IKE:         ike,
		OVPN:        ovpn,
	}
	s.renderPortalSection(c, http.StatusOK, "vpn", "VPN 接入", portalVPNTpl, data, u)
}

// portalOVPNProfile resolves the portal user, the OpenVPN inbound
// from :inboundID and the user's entitlement, issues the certificate
// on first use and returns the assembled .ovpn text. It is the one
// assembly path shared by the .ovpn download and the QR endpoint, so
// the two can never drift apart. On any failure it has already
// written the response and ok is false.
func (s *Server) portalOVPNProfile(c *gin.Context) (u *store.User, in *store.Inbound, profile string, ok bool) {
	u = s.portalUser(c)
	if u == nil {
		c.Redirect(http.StatusFound, portalPath)
		return nil, nil, "", false
	}
	in = &store.Inbound{}
	if err := s.st.DB.First(in, "id = ? AND core = ?", c.Param("inboundID"), model.CoreOpenVPN).Error; err != nil {
		c.String(http.StatusNotFound, "入站不存在")
		return nil, nil, "", false
	}
	// Entitlement: the user must be served on this inbound.
	users, err := s.inboundUsers([]string{in.ID})
	if err != nil {
		serverError(c, err)
		return nil, nil, "", false
	}
	entitled := false
	for _, x := range users[in.ID] {
		if x.ID == u.ID {
			entitled = true
		}
	}
	if !entitled {
		c.String(http.StatusForbidden, "你的账号没有这个入站的使用权")
		return nil, nil, "", false
	}
	cert, err := s.activeOVPNCert(u.ID)
	if err != nil {
		serverError(c, err)
		return nil, nil, "", false
	}
	if cert == nil {
		if cert, err = s.issueOVPNCert(u); err != nil {
			c.String(http.StatusBadRequest, err.Error())
			return nil, nil, "", false
		}
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", in.NodeID).Error; err != nil {
		serverError(c, err)
		return nil, nil, "", false
	}
	profile, err = s.assembleOVPN(u, in, &node, cert)
	if err != nil {
		serverError(c, err)
		return nil, nil, "", false
	}
	return u, in, profile, true
}

// portalVPNDownload is GET /u/vpn/ovpn/:inboundID: it issues the
// user's certificate on first use, then returns the assembled .ovpn.
func (s *Server) portalVPNDownload(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	_, in, profile, ok := s.portalOVPNProfile(c)
	if !ok {
		return
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, in.Tag)
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.ovpn\"", name))
	c.Data(http.StatusOK, "application/x-openvpn-profile", []byte(profile))
}
