package model

import (
	"strings"
	"testing"
)

// Batch-2 render knobs: zero values always validate; each knob's
// documented range / shape is enforced at save time.
func TestValidateOVPNKnobs(t *testing.T) {
	base := func() ProtocolSpec {
		return ProtocolSpec{Type: ProtoOpenVPN}
	}
	ok := []ProtocolSpec{
		base(),
		{Type: ProtoOpenVPN, OVPNLocal: "192.0.2.1"},
		{Type: ProtoOpenVPN, OVPNLocal: "2001:db8::1"},
		{Type: ProtoOpenVPN, OVPNLocal: "vpn.example.com"},
		{Type: ProtoOpenVPN, OVPNDomain: "corp.example.com"},
		{Type: ProtoOpenVPN, OVPNRenegSec: 1800},
		{Type: ProtoOpenVPN, OVPNTunMTU: 576},
		{Type: ProtoOpenVPN, OVPNTunMTU: 9000},
		{Type: ProtoOpenVPN, OVPNMSSFix: 100},
		{Type: ProtoOpenVPN, OVPNMSSFix: 9000},
		{Type: ProtoOpenVPN, OVPNDCO: true},
		// DCO with AEAD-only custom ciphers is fine.
		{Type: ProtoOpenVPN, OVPNDCO: true, OVPNServerDirectives: "data-ciphers AES-256-GCM:CHACHA20-POLY1305"},
		{Type: ProtoOpenVPN, OVPNDCO: true, OVPNClientExtra: "cipher AES-128-GCM"},
		// Without DCO the same non-AEAD override is the admin's
		// own choice (existing escape-hatch semantics).
		{Type: ProtoOpenVPN, OVPNServerDirectives: "cipher BF-CBC"},
	}
	for i, p := range ok {
		if err := p.ValidateOVPNKnobs(); err != nil {
			t.Errorf("ok[%d] (%+v): %v", i, p, err)
		}
	}
	bad := []struct {
		p    ProtocolSpec
		want string
	}{
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNLocal: "not a host!"}, "监听地址"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNLocal: "-bad-.example.com"}, "监听地址"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNDomain: "localhost"}, "域后缀"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNDomain: "bad_domain.example"}, "域后缀"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNRenegSec: -1}, "reneg"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNTunMTU: 100}, "tun-mtu"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNTunMTU: 9001}, "tun-mtu"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNMSSFix: 99}, "mssfix"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNMSSFix: 9001}, "mssfix"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNDCO: true, OVPNServerDirectives: "cipher BF-CBC"}, "DCO"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNDCO: true, OVPNServerDirectives: "data-ciphers AES-256-GCM:AES-256-CBC"}, "DCO"},
		{ProtocolSpec{Type: ProtoOpenVPN, OVPNDCO: true, OVPNClientExtra: "cipher AES-128-CBC"}, "DCO"},
	}
	for i, c := range bad {
		err := c.p.ValidateOVPNKnobs()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("bad[%d] (%+v): err=%v, want mention of %q", i, c.p, err, c.want)
		}
	}
	// The knobs are also wired into Inbound.Validate.
	in := &Inbound{Tag: "x", Port: 1194, Protocol: ProtocolSpec{Type: ProtoOpenVPN, OVPNRenegSec: -5}}
	if err := in.Validate(); err == nil {
		t.Error("Inbound.Validate accepted a negative reneg-sec")
	}
}
