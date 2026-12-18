package model

import "testing"

// WireGuard mesh batch 3 (design wireguard-mesh §4.3/§7): save-time
// validation for the graded inter-client group rules, and the
// group-membership helpers the panel and adapter key on.

func wgInboundForPolicy(p ProtocolSpec) *Inbound {
	p.Type = ProtoWireGuard
	p.VPNPoolV4 = "10.13.0.0/24"
	p.WGServerPublicKey = "server-pub"
	p.WGServerPrivateKey = "server-priv"
	return &Inbound{
		Tag: "wg-pol", Port: 51820, Core: CoreWireGuard,
		Protocol: p,
		Security: SecuritySpec{Type: SecNone},
	}
}

func wgRules(groups []WGGroup, allow []WGGroupAllow) *WGGroupRules {
	return &WGGroupRules{Groups: groups, Allow: allow}
}

func TestWGGroupRulesValidation(t *testing.T) {
	good := wgRules(
		[]WGGroup{{Name: "home", Members: []string{"u1", "u2"}}, {Name: "office", Members: []string{"u3"}}},
		[]WGGroupAllow{{A: "home", B: "office"}},
	)
	if err := wgInboundForPolicy(ProtocolSpec{WGGroupRules: good}).Validate(); err != nil {
		t.Fatalf("valid rules must pass: %v", err)
	}
	if err := wgInboundForPolicy(ProtocolSpec{}).Validate(); err != nil {
		t.Fatalf("no rules must pass: %v", err)
	}
	if err := wgInboundForPolicy(ProtocolSpec{WGGroupRules: &WGGroupRules{}}).Validate(); err != nil {
		t.Fatalf("empty rules must pass: %v", err)
	}
	bad := map[string]*WGGroupRules{
		"empty group name": wgRules([]WGGroup{{Name: " ", Members: []string{"u1"}}}, nil),
		"duplicate group": wgRules([]WGGroup{
			{Name: "a", Members: []string{"u1"}}, {Name: "a", Members: []string{"u2"}},
		}, nil),
		"empty member": wgRules([]WGGroup{{Name: "a", Members: []string{""}}}, nil),
		"member twice in one group": wgRules([]WGGroup{
			{Name: "a", Members: []string{"u1", "u1"}},
		}, nil),
		"user in two groups": wgRules([]WGGroup{
			{Name: "a", Members: []string{"u1"}}, {Name: "b", Members: []string{"u1"}},
		}, nil),
		"allow unknown group": wgRules([]WGGroup{
			{Name: "a", Members: []string{"u1"}},
		}, []WGGroupAllow{{A: "a", B: "ghost"}}),
		"allow self pair": wgRules([]WGGroup{
			{Name: "a", Members: []string{"u1"}}, {Name: "b", Members: []string{"u2"}},
		}, []WGGroupAllow{{A: "a", B: "a"}}),
		"allow pair duplicated reversed": wgRules([]WGGroup{
			{Name: "a", Members: []string{"u1"}}, {Name: "b", Members: []string{"u2"}},
		}, []WGGroupAllow{{A: "a", B: "b"}, {A: "b", B: "a"}}),
		"allow empty side": wgRules([]WGGroup{
			{Name: "a", Members: []string{"u1"}},
		}, []WGGroupAllow{{A: "", B: "a"}}),
	}
	for name, rules := range bad {
		if err := wgInboundForPolicy(ProtocolSpec{WGGroupRules: rules}).Validate(); err == nil {
			t.Errorf("%s: must be rejected", name)
		}
	}
}

func TestWGGroupHelpers(t *testing.T) {
	p := ProtocolSpec{WGGroupRules: wgRules(
		[]WGGroup{{Name: "home", Members: []string{"u1", "u2"}}, {Name: "office", Members: []string{"u3"}}},
		nil,
	)}
	if !p.WGGroupsActive() {
		t.Fatal("rules with groups must be active")
	}
	if got := p.WGGroupOf("u2"); got != "home" {
		t.Fatalf("WGGroupOf(u2) = %q, want home", got)
	}
	if got := p.WGGroupOf("u9"); got != "" {
		t.Fatalf("WGGroupOf(u9) = %q, want ungrouped", got)
	}
	plain := ProtocolSpec{}
	if plain.WGGroupsActive() {
		t.Fatal("no rules must not be active")
	}
	if got := plain.WGGroupOf("u1"); got != "" {
		t.Fatalf("WGGroupOf without rules = %q, want \"\"", got)
	}
	empty := ProtocolSpec{WGGroupRules: &WGGroupRules{}}
	if empty.WGGroupsActive() {
		t.Fatal("empty rules must not be active")
	}
}
