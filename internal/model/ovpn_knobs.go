package model

import (
	"fmt"
	"net"
	"strings"
)

// OpenVPN render knobs validation (ovpn enhancement batch 2). The
// knobs are declarative form fields, so — unlike the free-text
// append blocks — every value is checked at save time and a bad
// value is a save error, never a daemon that fails to start on the
// node. Zero values are always valid: they render nothing and keep
// the pre-knob output byte-identical.

// validIPOrHostname accepts an IP literal or an RFC 1123 hostname
// (the same shape the panel accepts for failover remotes).
func validIPOrHostname(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	return validHostname(host)
}

// validHostname checks RFC 1123 hostname syntax: dot-separated
// labels of letters, digits and hyphens, no leading/trailing hyphen
// or dot, label ≤ 63 bytes, total ≤ 253 bytes.
func validHostname(host string) bool {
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

// ovpnAEADCiphers is the set of data-channel ciphers the rendered
// configs negotiate (the data-ciphers list in the openvpn core and
// in the assembled client profile). All of them are AEAD, which is
// what the DCO kernel module requires: it implements no legacy
// (non-AEAD) cipher at all.
var ovpnAEADCiphers = map[string]bool{
	"AES-256-GCM": true, "AES-192-GCM": true, "AES-128-GCM": true,
	"CHACHA20-POLY1305": true,
}

// checkOVPNDCOCipherCompat rejects, at save time, an OVPNDCO inbound
// whose custom directive blocks would steer negotiation away from
// the AEAD-only rendered cipher list: DCO cannot serve a non-AEAD
// data cipher, so a `cipher` / `data-ciphers` line naming one would
// produce a server that either refuses to enable DCO or breaks
// every client that negotiates it. The rendered lines themselves
// are already AEAD-only, so only the administrator's append blocks
// can introduce a conflict.
func checkOVPNDCOCipherCompat(p *ProtocolSpec) error {
	for _, block := range []struct {
		kind string
		text string
	}{
		{"服务端附加指令", p.OVPNServerDirectives},
		{"客户端追加段", p.OVPNClientExtra},
	} {
		for i, raw := range strings.Split(block.text, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			switch strings.ToLower(fields[0]) {
			case "cipher":
				if !ovpnAEADCiphers[strings.ToUpper(fields[1])] {
					return fmt.Errorf("%s 第 %d 行：cipher %s 不是 AEAD 加密，与 DCO 加速不兼容（DCO 仅支持 AES-GCM / CHACHA20-POLY1305）", block.kind, i+1, fields[1])
				}
			case "data-ciphers":
				for _, c := range strings.Split(fields[1], ":") {
					if c != "" && !ovpnAEADCiphers[strings.ToUpper(c)] {
						return fmt.Errorf("%s 第 %d 行：data-ciphers 中的 %s 不是 AEAD 加密，与 DCO 加速不兼容（DCO 仅支持 AES-GCM / CHACHA20-POLY1305）", block.kind, i+1, c)
					}
				}
			}
		}
	}
	return nil
}

// ValidateOVPNKnobs checks the batch-2 render knob fields of an
// OpenVPN inbound's protocol spec.
func (p *ProtocolSpec) ValidateOVPNKnobs() error {
	if p.OVPNLocal != "" && !validIPOrHostname(p.OVPNLocal) {
		return fmt.Errorf("OpenVPN 监听地址 %q 不是合法 IP 或主机名", p.OVPNLocal)
	}
	if p.OVPNDomain != "" {
		// A dhcp-option DOMAIN value is a DNS suffix: hostname
		// syntax with at least one dot (a bare label is not a
		// suffix clients can append).
		if !validHostname(p.OVPNDomain) || !strings.Contains(p.OVPNDomain, ".") {
			return fmt.Errorf("OpenVPN 域后缀 %q 不是合法域名（需含至少一个点，如 example.com）", p.OVPNDomain)
		}
	}
	if p.OVPNRenegSec < 0 {
		return fmt.Errorf("OpenVPN reneg 间隔不能为负数（%d）", p.OVPNRenegSec)
	}
	if p.OVPNTunMTU != 0 && (p.OVPNTunMTU < 576 || p.OVPNTunMTU > 9000) {
		return fmt.Errorf("OpenVPN tun-mtu 应在 576–9000 之间（0 表示不设置），当前 %d", p.OVPNTunMTU)
	}
	if p.OVPNMSSFix != 0 && (p.OVPNMSSFix < 100 || p.OVPNMSSFix > 9000) {
		return fmt.Errorf("OpenVPN mssfix 应在 100–9000 之间（0 表示用默认值 1400），当前 %d", p.OVPNMSSFix)
	}
	if p.OVPNDCO {
		if err := checkOVPNDCOCipherCompat(p); err != nil {
			return err
		}
	}
	return nil
}
