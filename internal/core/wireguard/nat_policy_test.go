package wireguard

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// WireGuard mesh batch 3 (design wireguard-mesh §4.3/§7): the
// graded FORWARD matrix. Rules are asserted on the rendered rule
// list itself (natPoliciesFor + poolPoliciesRules), in order.

func gradedSpec(c2c bool, rules *model.WGGroupRules, users []model.User) model.Inbound {
	return model.Inbound{
		ID: "w1", Tag: "wg-jp", Core: model.CoreWireGuard, Port: 51820, Enabled: true,
		Protocol: model.ProtocolSpec{
			Type: model.ProtoWireGuard, VPNPoolV4: "10.13.0.0/24",
			WGClientToClient: c2c, WGGroupRules: rules,
		},
		Users: users,
	}
}

func peer(user, ip, group string, subnets ...string) model.User {
	return model.User{ID: user, WGPubKey: "key-" + ip, VPNStaticIP: ip, WGGroup: group, WGSubnets: subnets}
}

func ruleList(in model.Inbound) []string {
	var out []string
	for _, r := range poolPoliciesRules(natPoliciesFor(in)) {
		out = append(out, strings.Join(r.args, " "))
	}
	return out
}

func ruleIndex(rules []string, want string) int {
	for i, r := range rules {
		if r == want {
			return i
		}
	}
	return -1
}

func mustRule(t *testing.T, rules []string, want string) int {
	t.Helper()
	i := ruleIndex(rules, want)
	if i < 0 {
		t.Fatalf("rule %q missing from %v", want, rules)
	}
	return i
}

func mustNoRule(t *testing.T, rules []string, want string) {
	t.Helper()
	if i := ruleIndex(rules, want); i >= 0 {
		t.Fatalf("rule %q must not be rendered: %v", want, rules)
	}
}

const (
	acceptAB = "-A FORWARD -s 10.13.0.2/32 -d 10.13.0.3/32 -j ACCEPT"
	acceptBA = "-A FORWARD -s 10.13.0.3/32 -d 10.13.0.2/32 -j ACCEPT"
	dropPool = "-A FORWARD -s 10.13.0.0/24 -d 10.13.0.0/24 -j DROP"
)

// Scenario 1: no group rules — the plain boolean policy of batch 0
// is unchanged (blanket accept, no pool->pool fence).
func TestWGNATNoRulesBlanket(t *testing.T) {
	in := gradedSpec(true, nil, []model.User{peer("alice", "10.13.0.2", ""), peer("bob", "10.13.0.3", "")})
	rules := ruleList(in)
	mustRule(t, rules, "-A FORWARD -s 10.13.0.0/24 -j ACCEPT")
	mustNoRule(t, rules, dropPool)
	mustNoRule(t, rules, acceptAB)
}

// Scenario 2: groups defined — same group reaches, other groups do
// not, and the pool->pool DROP fence lands after the pair ACCEPTs.
func TestWGNATGradedSameGroupOnly(t *testing.T) {
	rules := &model.WGGroupRules{Groups: []model.WGGroup{
		{Name: "home", Members: []string{"alice", "bob"}},
		{Name: "office", Members: []string{"carol"}},
	}}
	in := gradedSpec(true, rules, []model.User{
		peer("alice", "10.13.0.2", "home"),
		peer("bob", "10.13.0.3", "home"),
		peer("carol", "10.13.0.4", "office"),
	})
	got := ruleList(in)
	ia := mustRule(t, got, acceptAB)
	mustRule(t, got, acceptBA)
	id := mustRule(t, got, dropPool)
	if ia > id {
		t.Fatalf("pair ACCEPT must precede the pool DROP fence: %v", got)
	}
	mustNoRule(t, got, "-A FORWARD -s 10.13.0.2/32 -d 10.13.0.4/32 -j ACCEPT")
	mustNoRule(t, got, "-A FORWARD -s 10.13.0.4/32 -d 10.13.0.2/32 -j ACCEPT")
	// Egress still flows: the blanket pool accept survives, after
	// the fence.
	if bi := ruleIndex(got, "-A FORWARD -s 10.13.0.0/24 -j ACCEPT"); bi < id {
		t.Fatalf("blanket egress ACCEPT must follow the fence: %v", got)
	}
}

// Scenario 3: an undirected allow pair joins two groups both ways.
func TestWGNATGradedAllowPair(t *testing.T) {
	rules := &model.WGGroupRules{
		Groups: []model.WGGroup{
			{Name: "home", Members: []string{"alice"}},
			{Name: "office", Members: []string{"carol"}},
		},
		Allow: []model.WGGroupAllow{{A: "office", B: "home"}},
	}
	in := gradedSpec(true, rules, []model.User{
		peer("alice", "10.13.0.2", "home"),
		peer("carol", "10.13.0.4", "office"),
	})
	got := ruleList(in)
	mustRule(t, got, "-A FORWARD -s 10.13.0.2/32 -d 10.13.0.4/32 -j ACCEPT")
	mustRule(t, got, "-A FORWARD -s 10.13.0.4/32 -d 10.13.0.2/32 -j ACCEPT")
}

// Scenario 4: ungrouped users are singleton groups — two devices
// of one ungrouped user reach each other, two ungrouped users do
// not, and an ungrouped user reaches no grouped device either.
func TestWGNATGradedUngroupedIsolation(t *testing.T) {
	rules := &model.WGGroupRules{Groups: []model.WGGroup{
		{Name: "home", Members: []string{"alice"}},
	}}
	in := gradedSpec(true, rules, []model.User{
		peer("alice", "10.13.0.2", "home"),
		peer("dave", "10.13.0.5", ""),
		peer("dave", "10.13.0.6", ""),
		peer("erin", "10.13.0.7", ""),
	})
	got := ruleList(in)
	mustRule(t, got, "-A FORWARD -s 10.13.0.5/32 -d 10.13.0.6/32 -j ACCEPT")
	mustRule(t, got, "-A FORWARD -s 10.13.0.6/32 -d 10.13.0.5/32 -j ACCEPT")
	mustNoRule(t, got, "-A FORWARD -s 10.13.0.5/32 -d 10.13.0.7/32 -j ACCEPT")
	mustNoRule(t, got, "-A FORWARD -s 10.13.0.5/32 -d 10.13.0.2/32 -j ACCEPT")
	mustNoRule(t, got, "-A FORWARD -s 10.13.0.2/32 -d 10.13.0.5/32 -j ACCEPT")
}

// Scenario 5: announced subnets follow their gateway device's
// group — reachable from groupmates (both directions, including
// subnet-sourced traffic), fenced off from everyone else.
func TestWGNATGradedSubnetFollowsGateway(t *testing.T) {
	rules := &model.WGGroupRules{Groups: []model.WGGroup{
		{Name: "home", Members: []string{"alice", "bob"}},
		{Name: "office", Members: []string{"carol"}},
	}}
	in := gradedSpec(true, rules, []model.User{
		peer("alice", "10.13.0.2", "home"),
		peer("bob", "10.13.0.3", "home", "192.168.7.0/24"),
		peer("carol", "10.13.0.4", "office"),
	})
	got := ruleList(in)
	// Groupmate -> subnet and subnet -> groupmate.
	mustRule(t, got, "-A FORWARD -s 10.13.0.2/32 -d 192.168.7.0/24 -j ACCEPT")
	mustRule(t, got, "-A FORWARD -s 192.168.7.0/24 -d 10.13.0.2/32 -j ACCEPT")
	// The gateway device itself hairpins to its own subnet.
	mustRule(t, got, "-A FORWARD -s 10.13.0.3/32 -d 192.168.7.0/24 -j ACCEPT")
	// Other group: no accept, and the fence covers the subnet.
	mustNoRule(t, got, "-A FORWARD -s 10.13.0.4/32 -d 192.168.7.0/24 -j ACCEPT")
	mustNoRule(t, got, "-A FORWARD -s 192.168.7.0/24 -d 10.13.0.4/32 -j ACCEPT")
	mustRule(t, got, "-A FORWARD -s 10.13.0.0/24 -d 192.168.7.0/24 -j DROP")
	mustRule(t, got, "-A FORWARD -s 192.168.7.0/24 -d 10.13.0.0/24 -j DROP")
}

// The render digest must move when only the group policy changes:
// the agent's reconcile loop treats an unchanged digest as "nothing
// to do" and would never re-apply the NAT rules.
func TestWGRenderDigestCoversGroupPolicy(t *testing.T) {
	a := newAdapter(core.Options{}, newFakeOps())
	d1, err := a.Render(wgSpec(t, true))
	if err != nil {
		t.Fatal(err)
	}
	grouped := wgSpec(t, true)
	grouped.Inbounds[0].Protocol.WGGroupRules = &model.WGGroupRules{
		Groups: []model.WGGroup{{Name: "home", Members: []string{"alice"}}},
	}
	grouped.Inbounds[0].Users[0].WGGroup = "home"
	d2, err := a.Render(grouped)
	if err != nil {
		t.Fatal(err)
	}
	if string(d1) == string(d2) {
		t.Fatal("group-policy-only change must change the render digest")
	}
}

// Scenario 6: client-to-client off wins over group rules — no pair
// ACCEPTs at all, just the batch-0 pool->pool DROP.
func TestWGNATGradedOffWins(t *testing.T) {
	rules := &model.WGGroupRules{Groups: []model.WGGroup{
		{Name: "home", Members: []string{"alice", "bob"}},
	}}
	in := gradedSpec(false, rules, []model.User{
		peer("alice", "10.13.0.2", "home"),
		peer("bob", "10.13.0.3", "home"),
	})
	got := ruleList(in)
	mustRule(t, got, dropPool)
	mustNoRule(t, got, acceptAB)
}
