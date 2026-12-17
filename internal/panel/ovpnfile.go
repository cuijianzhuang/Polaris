package panel

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// maxOVPNBackupRemotes caps the failover list: more remotes than a
// client can plausibly fall through are a configuration smell, and
// each one costs a full connect timeout on total failure.
const maxOVPNBackupRemotes = 16

// validateOVPNBackupRemotes checks the admin-configured failover
// entries of an OpenVPN inbound: each must be a "host:port" pair
// with a valid IP or hostname and a port in 1–65535. It runs at
// inbound save time (prepareInbound) so a bad entry is a 400, never
// a broken profile discovered by a user.
func validateOVPNBackupRemotes(entries []string) error {
	if len(entries) > maxOVPNBackupRemotes {
		return fmt.Errorf("OpenVPN 备用入口最多 %d 个", maxOVPNBackupRemotes)
	}
	for _, e := range entries {
		host, portStr, err := net.SplitHostPort(strings.TrimSpace(e))
		if err != nil {
			return fmt.Errorf("OpenVPN 备用入口 %q 格式应为 host:port：%v", e, err)
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("OpenVPN 备用入口 %q 的端口应在 1–65535 之间", e)
		}
		if !validRemoteHost(host) {
			return fmt.Errorf("OpenVPN 备用入口 %q 的主机不是合法 IP 或主机名", e)
		}
	}
	return nil
}

// validRemoteHost accepts an IP literal or an RFC 1123 hostname.
func validRemoteHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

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
	if m.Protocol.OVPNMultiRemote {
		// Failover remotes in configured order, after the primary.
		// Entries were validated at inbound save time; the parse
		// here cannot fail for stored data, but skip defensively
		// rather than emit a malformed remote line.
		for _, e := range m.Protocol.OVPNBackupRemotes {
			bh, bp, err := net.SplitHostPort(strings.TrimSpace(e))
			if err != nil {
				continue
			}
			fmt.Fprintf(&b, "remote %s %s\n", bh, bp)
		}
		if m.Protocol.OVPNRemoteRandom {
			b.WriteString("remote-random\n")
		}
	}
	b.WriteString("resolv-retry infinite\nnobind\npersist-key\npersist-tun\nremote-cert-tls server\n")
	b.WriteString("data-ciphers AES-256-GCM:AES-128-GCM:CHACHA20-POLY1305\nauth SHA256\nverb 3\n")
	// Batch-2 render knobs mirrored from the server side: reneg-sec
	// and tun-mtu only take effect when both ends agree, so the
	// profile carries the same values server.conf renders. Unset
	// knobs render nothing, keeping the profile byte-identical.
	if m.Protocol.OVPNRenegSec > 0 {
		fmt.Fprintf(&b, "reneg-sec %d\n", m.Protocol.OVPNRenegSec)
	}
	if m.Protocol.OVPNTunMTU > 0 {
		fmt.Fprintf(&b, "tun-mtu %d\n", m.Protocol.OVPNTunMTU)
	}
	// The client is asked for credentials exactly when this user's
	// effective mode on the inbound authenticates with a password
	// (ovpn-auth-batch2): a certpass inbound, or a certpass override
	// on a certificate-only inbound. A certonly-effective user on a
	// certpass inbound keeps the line — the daemon's hook runs for
	// every login on that inbound — but the helper accepts them
	// with any (or no) password content.
	if effMode, _ := m.Protocol.EffectiveOVPNMode(u.OVPNModeOverride); effMode == model.OVPNModeCertPass || m.Protocol.OVPNMode == "certpass" {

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
