package panel

import (
	"fmt"
	"strings"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// assembleOVPN builds the single-file client profile for one user and
// one OpenVPN inbound (design openvpn-module §5): CA, certificate and
// private key inlined, and the per-user tls-crypt-v2 client key
// wrapped on the spot with this inbound's server key — the server key
// itself never leaves the panel.
func (s *Server) assembleOVPN(u *store.User, in *store.Inbound, node *store.Node, cert *store.UserOVPNCert) (string, error) {
	m := s.toModelInbound(in)
	host := nodeHost(node)
	if host == "" {
		return "", fmt.Errorf("节点 %s 没有可用的连接地址", node.Name)
	}
	if _, _, err := s.ovpnCA(); err != nil { // ensure the CA exists
		return "", err
	}
	trust := s.ovpnTrustBundlePEM()
	kc := []byte(s.st.Box.MustOpen(cert.TLSCryptKeyEnc))
	clientKey, err := pki.TLSCryptClientKey([]byte(m.Protocol.OVPNTLSServerKey), kc)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Polaris OpenVPN profile\n")
	proto := "udp"
	if m.Transport.Type == model.TransTCP {
		proto = "tcp"
	}
	b.WriteString("client\ndev tun\nproto " + proto + "\n")
	fmt.Fprintf(&b, "remote %s %d\n", host, m.Port)
	b.WriteString("resolv-retry infinite\nnobind\npersist-key\npersist-tun\nremote-cert-tls server\n")
	b.WriteString("data-ciphers AES-256-GCM:AES-128-GCM:CHACHA20-POLY1305\nauth SHA256\nverb 3\n")
	if m.Protocol.OVPNMode == "certpass" {
		b.WriteString("auth-user-pass\n")
	}
	fmt.Fprintf(&b, "<ca>\n%s</ca>\n", trust)
	fmt.Fprintf(&b, "<cert>\n%s</cert>\n", cert.CertPEM)
	fmt.Fprintf(&b, "<key>\n%s</key>\n", s.st.Box.MustOpen(cert.KeyEnc))
	fmt.Fprintf(&b, "<tls-crypt-v2>\n%s</tls-crypt-v2>\n", clientKey)
	// Administrator escape hatch: the inbound's client append block
	// goes last, verbatim (validated against the forbidden list at
	// save time — see model.ValidateOVPNClientDirectives). Every
	// download path funnels through here, so the portal download,
	// the one-time-token download and the admin export all carry it.
	// Empty keeps the profile byte-identical to the plain assembly.
	if extra := strings.TrimRight(m.Protocol.OVPNClientExtra, " \t\r\n"); extra != "" {
		b.WriteString("# polaris: custom client directives\n")
		b.WriteString(extra)
		b.WriteString("\n")
	}
	return b.String(), nil
}

// ovpnTrustBundlePEM returns the CA certificates clients must trust:
// the signing CA plus, during a rotation transition, the previous CA.
func (s *Server) ovpnTrustBundlePEM() string {
	var out strings.Builder
	var rows []store.VPNCa
	s.st.DB.Find(&rows)
	for _, id := range []string{ovpnCAID, ovpnCAPreviousID} {
		for _, r := range rows {
			if r.ID == id {
				out.WriteString(r.CertPEM)
				if !strings.HasSuffix(r.CertPEM, "\n") {
					out.WriteString("\n")
				}
			}
		}
	}
	return out.String()
}

var _ = model.ProtoOpenVPN // keep the model import for protocol docs above
