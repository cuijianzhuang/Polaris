package panel

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Apple configuration profiles for the system VPN inbounds (design
// vpn-protocols D7): one tap installs the VPN on iOS / macOS with
// server, account and remote ID prefilled. Passwords are never
// embedded (the system prompts once, then stores it); the L2TP /
// XAUTH shared secret is, by design — it is a "server ticket" the
// section also shows to entitled users. A self-signed IKEv2 inbound
// additionally embeds its certificate as a trusted root payload and
// pins the issuer name, which is the only way bare-IP line entries
// can authenticate on Apple platforms.

func newProfileUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func plistEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&apos;")
	return r.Replace(s)
}

func plistKV(b *strings.Builder, key, val string) {
	fmt.Fprintf(b, "<key>%s</key><string>%s</string>", key, plistEscape(val))
}

func plistKInt(b *strings.Builder, key string, val int) {
	fmt.Fprintf(b, "<key>%s</key><integer>%d</integer>", key, val)
}

type mobileconfigParams struct {
	NodeName  string
	Tag       string
	InboundID string
	Proto     model.Protocol
	Host      string
	RemoteID  string
	Username  string
	PSK       string // L2TP / XAUTH shared secret
	Group     string // XAUTH group name
	SelfCert  *x509.Certificate
	SelfDER   []byte
}

func buildMobileconfig(p mobileconfigParams) string {
	var payloads strings.Builder
	// VPN payload.
	payloads.WriteString("<dict>")
	plistKV(&payloads, "PayloadType", "com.apple.vpn.managed")
	plistKInt(&payloads, "PayloadVersion", 1)
	plistKV(&payloads, "PayloadIdentifier", "com.polaris.vpn."+p.InboundID)
	plistKV(&payloads, "PayloadUUID", newProfileUUID())
	plistKV(&payloads, "PayloadDisplayName", p.NodeName)
	plistKV(&payloads, "UserDefinedName", p.NodeName)
	switch p.Proto {
	case model.ProtoIKEv2:
		plistKV(&payloads, "VPNType", "IKEv2")
		payloads.WriteString("<key>IKEv2</key><dict>")
		plistKV(&payloads, "RemoteAddress", p.Host)
		plistKV(&payloads, "RemoteIdentifier", p.RemoteID)
		plistKV(&payloads, "LocalIdentifier", p.Username)
		plistKV(&payloads, "AuthenticationMethod", "None")
		plistKInt(&payloads, "ExtendedAuthEnabled", 1)
		plistKV(&payloads, "AuthName", p.Username)
		payloads.WriteString("<key>IKESecurityAssociationParameters</key><dict>")
		plistKV(&payloads, "EncryptionAlgorithm", "AES-256")
		plistKV(&payloads, "IntegrityAlgorithm", "SHA2-256")
		plistKInt(&payloads, "DiffieHellmanGroup", 14)
		plistKInt(&payloads, "LifeTimeInMinutes", 1440)
		payloads.WriteString("</dict><key>ChildSecurityAssociationParameters</key><dict>")
		plistKV(&payloads, "EncryptionAlgorithm", "AES-256")
		plistKV(&payloads, "IntegrityAlgorithm", "SHA2-256")
		plistKInt(&payloads, "DiffieHellmanGroup", 14)
		plistKInt(&payloads, "LifeTimeInMinutes", 60)
		payloads.WriteString("</dict>")
		plistKV(&payloads, "DeadPeerDetectionRate", "Medium")
		if p.SelfCert != nil {
			plistKV(&payloads, "ServerCertificateIssuerCommonName", p.SelfCert.Issuer.CommonName)
			plistKV(&payloads, "ServerCertificateCommonName", p.SelfCert.Subject.CommonName)
		}
		payloads.WriteString("</dict>")
	case model.ProtoL2TP:
		plistKV(&payloads, "VPNType", "L2TP")
		payloads.WriteString("<key>PPP</key><dict>")
		plistKV(&payloads, "CommRemoteAddress", p.Host)
		plistKV(&payloads, "AuthName", p.Username)
		payloads.WriteString("</dict><key>IPSec</key><dict>")
		plistKV(&payloads, "AuthenticationMethod", "SharedSecret")
		fmt.Fprintf(&payloads, "<key>SharedSecret</key><data>%s</data>", base64.StdEncoding.EncodeToString([]byte(p.PSK)))
		payloads.WriteString("</dict>")
	case model.ProtoIPSec:
		plistKV(&payloads, "VPNType", "IPSec")
		payloads.WriteString("<key>IPSec</key><dict>")
		plistKV(&payloads, "AuthenticationMethod", "SharedSecret")
		fmt.Fprintf(&payloads, "<key>SharedSecret</key><data>%s</data>", base64.StdEncoding.EncodeToString([]byte(p.PSK)))
		plistKInt(&payloads, "XAuthEnabled", 1)
		plistKV(&payloads, "XAuthName", p.Username)
		if p.Group != "" {
			plistKV(&payloads, "LocalIdentifier", p.Group)
			plistKV(&payloads, "LocalIdentifierType", "KeyID")
		}
		payloads.WriteString("</dict>")
	}
	payloads.WriteString("</dict>")
	// Trusted-root payload pinning the self-signed server certificate.
	if p.SelfDER != nil {
		payloads.WriteString("<dict>")
		plistKV(&payloads, "PayloadType", "com.apple.security.root")
		plistKInt(&payloads, "PayloadVersion", 1)
		plistKV(&payloads, "PayloadIdentifier", "com.polaris.vpn.root."+p.InboundID)
		plistKV(&payloads, "PayloadUUID", newProfileUUID())
		plistKV(&payloads, "PayloadDisplayName", "Polaris VPN 根证书（自签钉扎）")
		plistKV(&payloads, "PayloadCertificateFileName", p.Host+".cer")
		fmt.Fprintf(&payloads, "<key>PayloadContent</key><data>%s</data>", base64.StdEncoding.EncodeToString(p.SelfDER))
		payloads.WriteString("</dict>")
	}

	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\">\n<dict>")
	plistKV(&b, "PayloadType", "Configuration")
	plistKInt(&b, "PayloadVersion", 1)
	plistKV(&b, "PayloadIdentifier", "com.polaris.vpn.config."+p.InboundID)
	plistKV(&b, "PayloadUUID", newProfileUUID())
	plistKV(&b, "PayloadDisplayName", "Polaris VPN · "+p.NodeName)
	plistKV(&b, "PayloadDescription", "Polaris 传统 VPN 接入（"+p.Tag+"）")
	b.WriteString("<key>PayloadContent</key><array>")
	b.WriteString(payloads.String())
	b.WriteString("</array></dict>\n</plist>\n")
	return b.String()
}

// portalVPNMobileconfig is GET /u/vpn/mobileconfig/:inboundID.
func (s *Server) portalVPNMobileconfig(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil {
		c.Redirect(http.StatusFound, portalPath)
		return
	}
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ? AND core = ? AND enabled = ?", c.Param("inboundID"), model.CoreStrongswan, true).Error; err != nil {
		c.String(http.StatusNotFound, "入站不存在")
		return
	}
	users, err := s.inboundUsers([]string{in.ID})
	if err != nil {
		serverError(c, err)
		return
	}
	entitled := false
	for _, x := range users[in.ID] {
		if x.ID == u.ID {
			entitled = true
		}
	}
	if !entitled {
		c.String(http.StatusForbidden, "你的账号没有这个入站的使用权")
		return
	}
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", in.NodeID).Error; err != nil {
		serverError(c, err)
		return
	}
	m := s.toModelInbound(&in)
	params := mobileconfigParams{
		NodeName: node.Name, Tag: in.Tag, InboundID: in.ID,
		Proto: m.Protocol.Type, Host: nodeHost(&node), Username: u.VPNUsername,
		PSK: m.Protocol.VPNPSK, Group: m.Protocol.VPNGroup,
	}
	params.RemoteID = m.Security.ServerName
	if params.RemoteID == "" {
		params.RemoteID = params.Host
	}
	if m.Protocol.Type == model.ProtoIKEv2 && m.Protocol.VPNSelfSigned && m.Security.CertificateID != "" {
		var cert store.Certificate
		if err := s.st.DB.First(&cert, "id = ?", m.Security.CertificateID).Error; err == nil {
			if block, _ := pem.Decode([]byte(cert.Cert)); block != nil {
				if parsed, err := x509.ParseCertificate(block.Bytes); err == nil {
					params.SelfCert, params.SelfDER = parsed, block.Bytes
				}
			}
		}
	}
	profile := buildMobileconfig(params)
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.mobileconfig\"", in.Tag))
	c.Data(http.StatusOK, "application/x-apple-aspen-config", []byte(profile))
}
