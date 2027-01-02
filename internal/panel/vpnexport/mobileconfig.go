package vpnexport

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/cuijianzhuang/polaris/internal/model"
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

// Params is the per-user export parameter set assembled by package
// panel (entitlement, credentials and certificate lookup stay there).
type Params struct {
	NodeName  string
	Tag       string
	InboundID string
	Proto     model.Protocol
	Host      string
	RemoteID  string
	Port      int
	Username  string
	PSK       string // L2TP / XAUTH shared secret
	Group     string // XAUTH group name
	DNS       []string
	// Password is the user's recovered VPN password. Only the
	// credential-file formats (.sswan,
	// .txt) may use it; BuildMobileconfig must never embed it.
	Password string
	SelfCert *x509.Certificate
	SelfDER  []byte
}

// BuildMobileconfig renders the Apple configuration profile. It
// never embeds Params.Password.
func BuildMobileconfig(p Params) string {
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
