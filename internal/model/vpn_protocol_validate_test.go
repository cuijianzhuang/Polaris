package model

import "testing"

// The remote-access VPN protocols are deliberately absent from
// AllProtocols (a subscription-facing list), but Validate must still
// accept them — otherwise no VPN inbound can be created through the
// API at all (production report: unknown protocol "ikev2").
func TestValidateAcceptsVPNProtocols(t *testing.T) {
	for _, p := range []Protocol{ProtoIKEv2, ProtoL2TP, ProtoIPSec, ProtoOpenVPN} {
		in := &Inbound{Tag: "vpn", Port: 500, Protocol: ProtocolSpec{Type: p}}
		if err := in.Validate(); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	in := &Inbound{Tag: "x", Port: 443, Protocol: ProtocolSpec{Type: "nope"}}
	if err := in.Validate(); err == nil {
		t.Fatal("unknown protocol must still be rejected")
	}
	// The subscription list must stay free of VPN protocols.
	for _, p := range AllProtocols {
		if p == ProtoIKEv2 || p == ProtoL2TP || p == ProtoIPSec || p == ProtoOpenVPN {
			t.Fatalf("VPN protocol %s leaked into AllProtocols", p)
		}
	}
}
