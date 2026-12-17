package openvpn

import (
	"net"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Traffic-policy batch 2 rendering tests: host access, inter-client
// grading + legacy boolean compatibility, directional group rules
// and the DMZ host. Everything here is pure rendering — the rule
// slices and server.conf text the adapter would hand to iptables /
// the daemon.

func policyInbound(p model.ProtocolSpec, users ...model.User) model.Inbound {
	p.Type = model.ProtoOpenVPN
	if p.VPNPoolV4 == "" {
		p.VPNPoolV4 = "10.11.0.0/24"
	}
	return model.Inbound{
		ID: "i1", Tag: "ovpn-pol", Core: model.CoreOpenVPN, Enabled: true, Port: 1194,
		Protocol: p, Users: users,
	}
}

func ruleStrings(rs []natRule) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.bin+" "+strings.Join(r.args, " "))
	}
	return out
}

func hasRule(rs []string, want string) bool {
	for _, r := range rs {
		if r == want {
			return true
		}
	}
	return false
}

func rulesFor(in model.Inbound) []string {
	return ruleStrings(poolPoliciesRules(natPoliciesFor(in)))
}

func serverConf(in model.Inbound) string {
	_, ipnet, _ := net.ParseCIDR(in.Protocol.VPNPoolV4)
	return renderServerConf(in, "/tmp/ovpn-pol", ipnet)
}

const (
	fwdPoolDrop  = "iptables -A FORWARD -s 10.11.0.0/24 -d 10.11.0.0/24 -j DROP"
	masqRule     = "iptables -t nat -A POSTROUTING -s 10.11.0.0/24 -j MASQUERADE"
	inputDrop    = "iptables -A INPUT -s 10.11.0.0/24 -j DROP"
	fwdAcceptSrc = "iptables -A FORWARD -s 10.11.0.0/24 -j ACCEPT"
)

func TestPolicyPlainRenderingUnchanged(t *testing.T) {
	// Default inbound (legacy bool off, no new fields): the rule set
	// gains exactly the pool->pool DROP that makes "off" real, and
	// nothing else changes.
	rs := rulesFor(policyInbound(model.ProtocolSpec{}))
	want := []string{
		masqRule,
		fwdPoolDrop,
		fwdAcceptSrc,
		"iptables -A FORWARD -d 10.11.0.0/24 -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT",
	}
	if strings.Join(rs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("default rules:\n got %q\nwant %q", rs, want)
	}
	// Legacy bool on, no grade, no rules: byte-identical legacy set
	// (no DROP) and the client-to-client directive.
	in := policyInbound(model.ProtocolSpec{OVPNClientToClient: true})
	rs = rulesFor(in)
	for _, r := range rs {
		if strings.Contains(r, "DROP") {
			t.Fatalf("plain all must not render DROPs: %v", rs)
		}
	}
	if len(rs) != 3 {
		t.Fatalf("plain all rules = %v, want the legacy 3", rs)
	}
	if !strings.Contains(serverConf(in), "client-to-client\n") {
		t.Fatal("plain all must render client-to-client")
	}
}

func TestPolicyLegacyBoolGradeMatrix(t *testing.T) {
	// The four legacy-bool x grade combinations: a non-empty grade
	// always wins over the boolean.
	cases := []struct {
		name      string
		boolVal   bool
		grade     string
		directive bool
		poolDrop  bool
	}{
		{"bool off, grade empty", false, "", false, true},
		{"bool on, grade empty", true, "", true, false},
		{"bool off, grade all", false, "all", true, false},
		{"bool on, grade off", true, "off", false, true},
		{"bool on, grade group", true, "group", false, true},
		{"bool off, grade group", false, "group", false, true},
	}
	for _, c := range cases {
		in := policyInbound(model.ProtocolSpec{OVPNClientToClient: c.boolVal, OVPNInterClient: c.grade})
		if got := strings.Contains(serverConf(in), "client-to-client\n"); got != c.directive {
			t.Errorf("%s: directive = %v, want %v", c.name, got, c.directive)
		}
		if got := hasRule(rulesFor(in), fwdPoolDrop); got != c.poolDrop {
			t.Errorf("%s: pool drop = %v, want %v", c.name, got, c.poolDrop)
		}
	}
	// Unknown grade falls back to the boolean mapping.
	p := model.ProtocolSpec{OVPNClientToClient: true, OVPNInterClient: "bogus"}
	if p.EffectiveOVPNInterClient() != model.OVPNInterAll {
		t.Fatal("unknown grade must fall back to the boolean")
	}
}

func TestPolicyHostAccess(t *testing.T) {
	if hasRule(rulesFor(policyInbound(model.ProtocolSpec{})), inputDrop) {
		t.Fatal("default must keep host access (no INPUT drop)")
	}
	rs := rulesFor(policyInbound(model.ProtocolSpec{OVPNBlockHostAccess: true}))
	if !hasRule(rs, inputDrop) {
		t.Fatalf("block-host rules missing INPUT drop: %v", rs)
	}
	// The block must not touch client egress / inter-client rules.
	if !hasRule(rs, masqRule) || !hasRule(rs, fwdAcceptSrc) {
		t.Fatalf("block-host must keep NAT rules: %v", rs)
	}
}

func TestPolicyGroupGrade(t *testing.T) {
	users := []model.User{
		{ID: "a", VPNUsername: "a", VPNStaticIP: "10.11.0.2", OVPNGroups: []string{"g1"}},
		{ID: "b", VPNUsername: "b", VPNStaticIP: "10.11.0.3", OVPNGroups: []string{"g1"}},
		{ID: "c", VPNUsername: "c", VPNStaticIP: "10.11.0.4", OVPNGroups: []string{"g2"}},
		{ID: "d", VPNUsername: "d", OVPNGroups: []string{"g1"}}, // dynamic: no pinned IP
	}
	rs := rulesFor(policyInbound(model.ProtocolSpec{OVPNInterClient: "group"}, users...))
	if !hasRule(rs, "iptables -A FORWARD -s 10.11.0.2/32 -d 10.11.0.3/32 -j ACCEPT") ||
		!hasRule(rs, "iptables -A FORWARD -s 10.11.0.3/32 -d 10.11.0.2/32 -j ACCEPT") {
		t.Fatalf("same-group pair must be accepted both ways: %v", rs)
	}
	for _, r := range rs {
		if strings.Contains(r, "10.11.0.4") && strings.Contains(r, "ACCEPT") {
			t.Fatalf("cross-group pair must not be accepted: %v", rs)
		}
	}
	if !hasRule(rs, fwdPoolDrop) {
		t.Fatalf("graded mode must end with the pool drop: %v", rs)
	}
}

func TestPolicyGroupRulesDirection(t *testing.T) {
	users := []model.User{
		{ID: "a", VPNUsername: "a", VPNStaticIP: "10.11.0.2", OVPNGroups: []string{"g1"}},
		{ID: "b", VPNUsername: "b", VPNStaticIP: "10.11.0.3", OVPNGroups: []string{"g1"}},
		{ID: "c", VPNUsername: "c", VPNStaticIP: "10.11.0.4", OVPNGroups: []string{"g2"}},
	}
	rules := []model.OVPNGroupRule{{From: "g1", To: "g2"}}
	// Grade off + one direction: g1 -> g2 only, intra-group denied.
	rs := rulesFor(policyInbound(model.ProtocolSpec{OVPNInterClient: "off", OVPNGroupRules: rules}, users...))
	if !hasRule(rs, "iptables -A FORWARD -s 10.11.0.2/32 -d 10.11.0.4/32 -j ACCEPT") {
		t.Fatalf("rule direction g1->g2 must be accepted: %v", rs)
	}
	if hasRule(rs, "iptables -A FORWARD -s 10.11.0.4/32 -d 10.11.0.2/32 -j ACCEPT") {
		t.Fatalf("reverse direction must not be accepted: %v", rs)
	}
	if hasRule(rs, "iptables -A FORWARD -s 10.11.0.2/32 -d 10.11.0.3/32 -j ACCEPT") {
		t.Fatalf("grade off must deny intra-group even with rules present: %v", rs)
	}
	// Grade group + same rule: intra-group opens, direction stands.
	rs = rulesFor(policyInbound(model.ProtocolSpec{OVPNInterClient: "group", OVPNGroupRules: rules}, users...))
	if !hasRule(rs, "iptables -A FORWARD -s 10.11.0.2/32 -d 10.11.0.3/32 -j ACCEPT") {
		t.Fatalf("grade group must allow intra-group with rules present: %v", rs)
	}
	// Rules present suppress the client-to-client directive even at
	// grade all (the daemon would bypass iptables entirely).
	in := policyInbound(model.ProtocolSpec{OVPNInterClient: "all", OVPNGroupRules: rules}, users...)
	if strings.Contains(serverConf(in), "client-to-client\n") {
		t.Fatal("rules present must suppress client-to-client")
	}
}

func TestPolicyAnnouncedSubnetsFollowGrade(t *testing.T) {
	users := []model.User{
		{ID: "a", VPNUsername: "a", VPNStaticIP: "10.11.0.2", OVPNGroups: []string{"g1"}},
		{ID: "b", VPNUsername: "b", VPNStaticIP: "10.11.0.3", OVPNGroups: []string{"g1"}, OVPNSubnets: []string{"192.168.7.0/24"}},
	}
	subDrop := "iptables -A FORWARD -s 10.11.0.0/24 -d 192.168.7.0/24 -j DROP"
	subAccept := "iptables -A FORWARD -s 10.11.0.2/32 -d 192.168.7.0/24 -j ACCEPT"
	rs := rulesFor(policyInbound(model.ProtocolSpec{OVPNInterClient: "group"}, users...))
	if !hasRule(rs, subAccept) || !hasRule(rs, subDrop) {
		t.Fatalf("group grade: same-group subnet accept + drop expected: %v", rs)
	}
	rs = rulesFor(policyInbound(model.ProtocolSpec{OVPNInterClient: "off"}, users...))
	if hasRule(rs, subAccept) || !hasRule(rs, subDrop) {
		t.Fatalf("off grade: subnet must be drop-only: %v", rs)
	}
	// The owner reaches its own subnet in every graded mode.
	if !hasRule(rs, "iptables -A FORWARD -s 10.11.0.3/32 -d 192.168.7.0/24 -j ACCEPT") {
		t.Fatalf("owner must reach its own announced subnet: %v", rs)
	}
}

func TestPolicyDMZ(t *testing.T) {
	users := []model.User{
		{ID: "a", VPNUsername: "a", VPNStaticIP: "10.11.0.2"},
		{ID: "dmz", VPNUsername: "dmz", VPNStaticIP: "10.11.0.5"},
	}
	in := policyInbound(model.ProtocolSpec{OVPNStaticIP: true, OVPNDMZUser: "dmz", OVPNDMZIP: "10.11.0.5"}, users...)
	rs := rulesFor(in)
	if !hasRule(rs, "iptables -t nat -A PREROUTING ! -s 10.11.0.0/24 -d 10.11.0.2/32 -j RETURN") {
		t.Fatalf("pinned clients must be RETURN-exempt from the DMZ DNAT: %v", rs)
	}
	if !hasRule(rs, "iptables -t nat -A PREROUTING ! -s 10.11.0.0/24 -d 10.11.0.0/24 -j DNAT --to-destination 10.11.0.5") {
		t.Fatalf("DMZ catch-all DNAT missing: %v", rs)
	}
	if !hasRule(rs, "iptables -A FORWARD -d 10.11.0.5/32 -j ACCEPT") {
		t.Fatalf("DMZ forward accept missing: %v", rs)
	}
	// RETURN must precede the DNAT.
	ri, di := -1, -1
	for i, r := range rs {
		if strings.Contains(r, "-j RETURN") {
			ri = i
		}
		if strings.Contains(r, "DNAT") {
			di = i
		}
	}
	if ri < 0 || di < 0 || ri > di {
		t.Fatalf("RETURN must come before DNAT: %v", rs)
	}
	// No resolved address -> no DMZ rules at all.
	in2 := policyInbound(model.ProtocolSpec{OVPNStaticIP: true, OVPNDMZUser: "dmz"}, users...)
	for _, r := range rulesFor(in2) {
		if strings.Contains(r, "DNAT") {
			t.Fatalf("unresolved DMZ must render nothing: %v", r)
		}
	}
}

func TestPolicyNATVerbPlacement(t *testing.T) {
	// withVerb must replace the -A wherever it sits (after -t nat
	// for nat-table rules), so -C checks and -D removals target the
	// same rule that -A added.
	r := natRule{"iptables", []string{"-t", "nat", "-A", "PREROUTING", "-j", "RETURN"}}
	if got := strings.Join(r.withVerb("-C"), " "); got != "-t nat -C PREROUTING -j RETURN" {
		t.Fatalf("withVerb = %q", got)
	}
}
