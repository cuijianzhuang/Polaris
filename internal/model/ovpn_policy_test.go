package model

import "testing"

// Traffic-policy batch 2: save-time validation for the inter-client
// grade, directional group rules and the DMZ static-IP dependency.

func ovpnInboundForPolicy(p ProtocolSpec) *Inbound {
	p.Type = ProtoOpenVPN
	return &Inbound{
		Tag: "ovpn-pol", Port: 1194, Core: CoreOpenVPN,
		Protocol: p,
		Security: SecuritySpec{Type: SecNone},
	}
}

func TestOVPNPolicyValidation(t *testing.T) {
	if err := ovpnInboundForPolicy(ProtocolSpec{OVPNDMZUser: "dmz"}).Validate(); err == nil {
		t.Fatal("DMZ without static IP must be rejected")
	}
	if err := ovpnInboundForPolicy(ProtocolSpec{OVPNDMZUser: "dmz", OVPNStaticIP: true}).Validate(); err != nil {
		t.Fatalf("DMZ with static IP must pass: %v", err)
	}
	if err := ovpnInboundForPolicy(ProtocolSpec{OVPNInterClient: "sometimes"}).Validate(); err == nil {
		t.Fatal("unknown inter-client grade must be rejected")
	}
	for _, g := range []string{"", "off", "group", "all"} {
		if err := ovpnInboundForPolicy(ProtocolSpec{OVPNInterClient: g}).Validate(); err != nil {
			t.Fatalf("grade %q must pass: %v", g, err)
		}
	}
	if err := ovpnInboundForPolicy(ProtocolSpec{OVPNGroupRules: []OVPNGroupRule{{From: "a", To: "a"}}}).Validate(); err == nil {
		t.Fatal("intra-group rule must be rejected")
	}
	if err := ovpnInboundForPolicy(ProtocolSpec{OVPNGroupRules: []OVPNGroupRule{{From: "", To: "b"}}}).Validate(); err == nil {
		t.Fatal("rule with an empty side must be rejected")
	}
	if err := ovpnInboundForPolicy(ProtocolSpec{OVPNGroupRules: []OVPNGroupRule{{From: "a", To: "b"}}}).Validate(); err != nil {
		t.Fatalf("directional rule must pass: %v", err)
	}
}

func TestEffectiveOVPNInterClient(t *testing.T) {
	cases := []struct {
		p    ProtocolSpec
		want string
	}{
		{ProtocolSpec{}, OVPNInterOff},
		{ProtocolSpec{OVPNClientToClient: true}, OVPNInterAll},
		{ProtocolSpec{OVPNClientToClient: true, OVPNInterClient: "group"}, OVPNInterGroup},
		{ProtocolSpec{OVPNInterClient: "all"}, OVPNInterAll},
		{ProtocolSpec{OVPNClientToClient: true, OVPNInterClient: "bogus"}, OVPNInterAll},
		{ProtocolSpec{OVPNInterClient: "bogus"}, OVPNInterOff},
	}
	for _, c := range cases {
		if got := c.p.EffectiveOVPNInterClient(); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.p, got, c.want)
		}
	}
}
