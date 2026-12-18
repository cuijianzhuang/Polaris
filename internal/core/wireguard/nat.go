package wireguard

import (
	"context"
	"net"
	"os/exec"
	"sort"
	"strconv"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// NAT and forwarding policy for the mesh pools, following the
// OpenVPN adapter's nat.go discipline: the kernel forwards between
// the wg interface, the node's networks and the peers' announced
// subnets, but it is this rule set that decides what may actually
// flow. Rules are added idempotently (-C then -A) and removed on
// Stop / re-apply.
//
// The default policy per inbound (design wireguard-mesh §4.3/§9):
//
//   - MASQUERADE for pool sources leaving the node;
//   - the #651 MSS clamp (1360) on forwarded pool TCP, both
//     directions — the same fixed budget strongSwan uses, for the
//     same reason (PMTU black holes on carrier paths);
//   - pool -> pool FORWARD is DROPped unless the inbound allows
//     client-to-client, in which case the blanket accepts below
//     cover it;
//   - blanket FORWARD accepts for pool-sourced traffic and for
//     established return traffic into the pool.
//
// Graded policy (batch 3, WGGroupRules with at least one group):
// client-to-client stays on, but the blanket pool accept no longer
// covers mesh-internal traffic. Instead the renderer emits, in
// order: specific ACCEPTs for every reachable ordered pair of
// device address sets (a device's set is its pinned /32 plus its
// announced subnets — subnets follow their gateway device's
// group), then DROPs fencing off the whole mesh-internal matrix
// (pool<->pool, pool<->subnet, subnet<->subnet), then the blanket
// accepts, which from there only serve traffic leaving the mesh
// (egress) and established replies. Reachability: same group, an
// undirected allow pair between two groups, or — for users in no
// group — the same user (an ungrouped user is a singleton group of
// their own devices). Every mesh device owns a pinned address, so
// unlike OpenVPN's graded mode there is no dynamic-pool fallback
// gap.

const poolMSSClamp = 1360

type natRule struct {
	bin  string
	args []string
}

func (r natRule) withVerb(verb string) []string {
	out := append([]string(nil), r.args...)
	for i, a := range out {
		if a == "-A" {
			out[i] = verb
			break
		}
	}
	return out
}

// natClient is one served device as the graded policy renderer
// sees it: pinned tunnel address, owning user, resolved group name
// ("" = ungrouped) and announced subnets.
type natClient struct {
	ip      string
	userID  string
	group   string
	subnets []string
}

// addrSet is the device's full address footprint: its pinned /32
// plus every announced subnet.
func (c natClient) addrSet() []string {
	out := make([]string, 0, len(c.subnets)+1)
	out = append(out, c.ip+"/32")
	return append(out, c.subnets...)
}

// label is the reachability identity of a device: its group when
// grouped, otherwise its owner — an ungrouped user's devices share
// one label (and reach only each other), two ungrouped users never
// do.
func (c natClient) label() string {
	if c.group != "" {
		return "g\x00" + c.group
	}
	return "u\x00" + c.userID
}

// natPolicy is one inbound's forwarding policy for its IPv4 pool.
type natPolicy struct {
	pool           string
	clientToClient bool
	// graded is true when the inbound defines inter-client groups;
	// allowPairs holds both directions of every undirected pair.
	graded     bool
	allowPairs map[[2]string]bool
	clients    []natClient
}

// canReach decides device->device (or device->that device's
// subnet) reachability under the graded matrix: a device always
// reaches its own address set; two devices reach each other when
// they share a label (same group, or same ungrouped owner) or when
// an allow pair joins their two groups.
func (p natPolicy) canReach(a, b natClient) bool {
	if a.ip == b.ip {
		return true
	}
	if a.label() == b.label() {
		return true
	}
	if a.group != "" && b.group != "" {
		return p.allowPairs[[2]string{a.group, b.group}]
	}
	return false
}

func (p natPolicy) rules() []natRule {
	bin := "iptables"
	var rules []natRule
	add := func(args ...string) { rules = append(rules, natRule{bin, args}) }

	add("-t", "nat", "-A", "POSTROUTING", "-s", p.pool, "-j", "MASQUERADE")
	// MSS clamp, both directions (see poolMSSClamp).
	mss := strconv.Itoa(poolMSSClamp)
	add("-t", "mangle", "-A", "FORWARD", "-s", p.pool, "-p", "tcp", "--tcp-flags", "SYN,RST", "SYN", "-j", "TCPMSS", "--set-mss", mss)
	add("-t", "mangle", "-A", "FORWARD", "-d", p.pool, "-p", "tcp", "--tcp-flags", "SYN,RST", "SYN", "-j", "TCPMSS", "--set-mss", mss)
	if !p.clientToClient {
		// Peer-to-peer through the server is off: drop pool->pool
		// forwarding before the blanket accepts below can allow it.
		// Peers can still reach the server side and the outside.
		add("-A", "FORWARD", "-s", p.pool, "-d", p.pool, "-j", "DROP")
	}
	if p.clientToClient && p.graded {
		rules = append(rules, p.gradedRules()...)
	}
	add("-A", "FORWARD", "-s", p.pool, "-j", "ACCEPT")
	add("-A", "FORWARD", "-d", p.pool, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT")
	return rules
}

// gradedRules renders the graded inter-client matrix: ACCEPTs for
// reachable address-set pairs first, then the DROP fence around
// the whole mesh-internal space. The caller appends the blanket
// accepts after these, so anything not accepted here and not
// mesh-internal (egress) still flows.
func (p natPolicy) gradedRules() []natRule {
	bin := "iptables"
	var rules []natRule
	seen := map[string]bool{}
	add := func(args ...string) {
		key := ""
		for _, a := range args {
			key += a + "\x00"
		}
		if seen[key] {
			return
		}
		seen[key] = true
		rules = append(rules, natRule{bin, args})
	}
	clients := make([]natClient, 0, len(p.clients))
	for _, c := range p.clients {
		if c.ip != "" {
			clients = append(clients, c)
		}
	}
	sort.Slice(clients, func(i, j int) bool { return clients[i].ip < clients[j].ip })
	for _, a := range clients {
		for _, b := range clients {
			if !p.canReach(a, b) {
				continue
			}
			for _, src := range a.addrSet() {
				for _, dst := range b.addrSet() {
					if src == dst {
						continue
					}
					add("-A", "FORWARD", "-s", src, "-d", dst, "-j", "ACCEPT")
				}
			}
		}
	}
	// The fence: everything mesh-internal that was not accepted
	// above dies here, before the blanket egress accept.
	add("-A", "FORWARD", "-s", p.pool, "-d", p.pool, "-j", "DROP")
	subnetSet := map[string]bool{}
	for _, c := range clients {
		for _, s := range c.subnets {
			subnetSet[s] = true
		}
	}
	subnets := make([]string, 0, len(subnetSet))
	for s := range subnetSet {
		subnets = append(subnets, s)
	}
	sort.Strings(subnets)
	for _, s := range subnets {
		add("-A", "FORWARD", "-s", p.pool, "-d", s, "-j", "DROP")
		add("-A", "FORWARD", "-s", s, "-d", p.pool, "-j", "DROP")
	}
	for _, s1 := range subnets {
		for _, s2 := range subnets {
			if s1 != s2 {
				add("-A", "FORWARD", "-s", s1, "-d", s2, "-j", "DROP")
			}
		}
	}
	return rules
}

func natPoliciesFor(in model.Inbound) []natPolicy {
	if in.Protocol.VPNPoolV4 == "" {
		return nil
	}
	p := natPolicy{pool: in.Protocol.VPNPoolV4, clientToClient: in.Protocol.WGClientToClient}
	if in.Protocol.WGGroupsActive() {
		p.graded = true
		p.allowPairs = map[[2]string]bool{}
		for _, a := range in.Protocol.WGGroupRules.Allow {
			p.allowPairs[[2]string{a.A, a.B}] = true
			p.allowPairs[[2]string{a.B, a.A}] = true
		}
		for _, u := range in.Users {
			// Only devices the adapter actually serves (live key +
			// pinned address) take part in the matrix; anything
			// else is fenced off by the DROPs like a stranger.
			if u.WGPubKey == "" || u.VPNStaticIP == "" {
				continue
			}
			c := natClient{ip: u.VPNStaticIP, userID: u.ID, group: u.WGGroup}
			for _, s := range u.WGSubnets {
				if _, rn, err := net.ParseCIDR(s); err == nil && rn.IP.To4() != nil {
					c.subnets = append(c.subnets, rn.String())
				}
			}
			p.clients = append(p.clients, c)
		}
	}
	return []natPolicy{p}
}

func poolPoliciesRules(policies []natPolicy) []natRule {
	var rules []natRule
	for _, p := range policies {
		rules = append(rules, p.rules()...)
	}
	return rules
}

var runCmd = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (a *Adapter) applyNAT(ctx context.Context, policies []natPolicy) {
	if len(policies) > 0 {
		_, _ = runCmd(ctx, "sysctl", "-w", "net.ipv4.ip_forward=1")
	}
	for _, r := range poolPoliciesRules(policies) {
		if _, err := runCmd(ctx, r.bin, r.withVerb("-C")...); err != nil {
			_, _ = runCmd(ctx, r.bin, r.args...)
		}
	}
}

func (a *Adapter) removeNAT(ctx context.Context, policies []natPolicy) {
	for _, r := range poolPoliciesRules(policies) {
		_, _ = runCmd(ctx, r.bin, r.withVerb("-D")...)
	}
}
