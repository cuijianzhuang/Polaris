package openvpn

import (
	"context"
	"net"
	"sort"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// NAT and forwarding policy for the client pools: OpenVPN's own
// `server` directive handles addressing but leaves forwarding to the
// host, so the adapter owns ip_forward plus the iptables rule set for
// its pools, mirroring the strongSwan adapter. Rules are added
// idempotently (-C then -A) and removed on Stop.
//
// Beyond plain MASQUERADE, each inbound contributes a natPolicy that
// renders, in order (first match wins inside a chain):
//
//   - DMZ (OVPNDMZUser, resolved to a pinned address by the panel):
//     nat PREROUTING RETURNs for every pinned client address, then a
//     DNAT of everything else arriving from outside the pool and
//     destined to the pool, plus a FORWARD accept for the DMZ host.
//   - Host access (OVPNBlockHostAccess): an INPUT DROP for pool
//     sources, closing the gateway host's own services to clients.
//   - Inter-client grading (OVPNInterClient / OVPNGroupRules):
//     specific FORWARD accepts for allowed client->client and
//     client->announced-subnet pairs, then pool->pool and
//     pool->subnet DROPs. Enforcement only exists when the grade is
//     not a plain "all" (or group rules are present): a plain "all"
//     renders the client-to-client directive instead and traffic
//     never leaves the daemon, so no FORWARD rules are needed — and
//     none could work. Graded enforcement keys on pinned addresses:
//     only users with a static IP appear in the pair rules, so
//     dynamic-pool clients get no inter-client access while it is
//     active (documented degradation).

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

// natClient is one served client as the policy renderer sees it: a
// pinned tunnel address (empty for dynamic-pool clients, which take
// no part in graded rules), the user's group names and the subnets
// the user announces behind their client.
type natClient struct {
	ip      string
	groups  []string
	subnets []string
}

// natPolicy is one inbound's forwarding policy for one pool.
type natPolicy struct {
	pool       string
	blockHost  bool
	inter      string // model.OVPNInter* grade, already normalised
	groupRules []model.OVPNGroupRule
	clients    []natClient
	dmzIP      string
}

func (p natPolicy) bin() string {
	if ip, _, err := net.ParseCIDR(p.pool); err == nil && ip.To4() == nil {
		return "ip6tables"
	}
	return "iptables"
}

// graded reports whether inter-client traffic is policed by iptables
// (grade not a plain "all", or directional group rules exist).
func (p natPolicy) graded() bool {
	return p.inter != model.OVPNInterAll || len(p.groupRules) > 0
}

func (p natPolicy) sharesGroup(a, b natClient) bool {
	for _, ga := range a.groups {
		for _, gb := range b.groups {
			if ga == gb {
				return true
			}
		}
	}
	return false
}

// ruleAllows reports whether any directional group rule lets a
// client of a's groups reach clients of b's groups.
func (p natPolicy) ruleAllows(a, b natClient) bool {
	for _, r := range p.groupRules {
		for _, ga := range a.groups {
			if ga != r.From {
				continue
			}
			for _, gb := range b.groups {
				if gb == r.To {
					return true
				}
			}
		}
	}
	return false
}

// canReach decides client->client (or client->that client's subnet)
// reachability under the grade + rules matrix:
//
//   - same client: always (its own announced subnets are its own);
//   - intra-group: the grade decides (group/all allow, off denies);
//   - inter-group: when any group rule exists, only a listed
//     direction allows; with no rules the grade decides (all
//     allows, group/off deny).
func (p natPolicy) canReach(a, b natClient) bool {
	if a.ip == b.ip {
		return true
	}
	if p.sharesGroup(a, b) {
		return p.inter == model.OVPNInterGroup || p.inter == model.OVPNInterAll
	}
	if len(p.groupRules) > 0 {
		return p.ruleAllows(a, b)
	}
	return p.inter == model.OVPNInterAll
}

func (p natPolicy) rules() []natRule {
	bin := p.bin()
	_, ipnet, err := net.ParseCIDR(p.pool)
	if err != nil {
		return nil
	}
	v4 := ipnet.IP.To4() != nil
	var rules []natRule
	add := func(args ...string) { rules = append(rules, natRule{bin, args}) }

	// DMZ (IPv4 only: the pinned-address allocation is an IPv4 pool
	// feature). RETURNs first so pinned clients keep their own
	// traffic, then the catch-all DNAT for outside sources.
	if v4 && p.dmzIP != "" {
		seen := map[string]bool{}
		for _, c := range p.clients {
			if c.ip == "" || c.ip == p.dmzIP || seen[c.ip] {
				continue
			}
			seen[c.ip] = true
			add("-t", "nat", "-A", "PREROUTING", "!", "-s", p.pool, "-d", c.ip+"/32", "-j", "RETURN")
		}
		add("-t", "nat", "-A", "PREROUTING", "!", "-s", p.pool, "-d", p.pool, "-j", "DNAT", "--to-destination", p.dmzIP)
	}
	add("-t", "nat", "-A", "POSTROUTING", "-s", p.pool, "-j", "MASQUERADE")

	if p.blockHost {
		add("-A", "INPUT", "-s", p.pool, "-j", "DROP")
	}

	if p.graded() {
		pinned := make([]natClient, 0, len(p.clients))
		for _, c := range p.clients {
			if c.ip != "" {
				pinned = append(pinned, c)
			}
		}
		sort.Slice(pinned, func(i, j int) bool { return pinned[i].ip < pinned[j].ip })
		// Allowed client->client pairs.
		for _, a := range pinned {
			for _, b := range pinned {
				if a.ip != b.ip && p.canReach(a, b) {
					add("-A", "FORWARD", "-s", a.ip+"/32", "-d", b.ip+"/32", "-j", "ACCEPT")
				}
			}
		}
		// Allowed client->announced-subnet pairs, then the subnet
		// drop, then the pool->pool drop. A subnet announced by
		// several users is reachable if any owner is reachable.
		subOwners := map[string][]natClient{}
		var subnets []string
		for _, c := range p.clients {
			for _, s := range c.subnets {
				if _, ok := subOwners[s]; !ok {
					subnets = append(subnets, s)
				}
				subOwners[s] = append(subOwners[s], c)
			}
		}
		sort.Strings(subnets)
		for _, s := range subnets {
			for _, a := range pinned {
				for _, owner := range subOwners[s] {
					if owner.ip != "" && p.canReach(a, owner) {
						add("-A", "FORWARD", "-s", a.ip+"/32", "-d", s, "-j", "ACCEPT")
						break
					}
				}
			}
			add("-A", "FORWARD", "-s", p.pool, "-d", s, "-j", "DROP")
		}
		add("-A", "FORWARD", "-s", p.pool, "-d", p.pool, "-j", "DROP")
	}
	if v4 && p.dmzIP != "" {
		// The DNAT'd catch-all traffic is new inbound forwarding to
		// the DMZ host; the generic rules below only cover
		// pool-sourced and established traffic.
		add("-A", "FORWARD", "-d", p.dmzIP+"/32", "-j", "ACCEPT")
	}
	add("-A", "FORWARD", "-s", p.pool, "-j", "ACCEPT")
	add("-A", "FORWARD", "-d", p.pool, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT")
	return rules
}

func poolPoliciesRules(policies []natPolicy) []natRule {
	var rules []natRule
	for _, p := range policies {
		rules = append(rules, p.rules()...)
	}
	return rules
}

// natPoliciesFor builds the per-inbound policies from a rendered
// inbound: one for the IPv4 pool (full policy) and, when present, a
// plain one for the IPv6 pool (MASQUERADE + host block only —
// grading, group rules and DMZ key on the IPv4 pinned addresses).
func natPoliciesFor(in model.Inbound) []natPolicy {
	clients := make([]natClient, 0, len(in.Users))
	for _, u := range in.Users {
		var subnets []string
		for _, s := range u.OVPNSubnets {
			if _, rn, err := net.ParseCIDR(s); err == nil && rn.IP.To4() != nil {
				subnets = append(subnets, rn.String())
			}
		}
		clients = append(clients, natClient{ip: u.VPNStaticIP, groups: u.OVPNGroups, subnets: subnets})
	}
	base := natPolicy{
		blockHost:  in.Protocol.OVPNBlockHostAccess,
		inter:      in.Protocol.EffectiveOVPNInterClient(),
		groupRules: in.Protocol.OVPNGroupRules,
		clients:    clients,
		dmzIP:      in.Protocol.OVPNDMZIP,
	}
	out := []natPolicy{}
	if in.Protocol.VPNPoolV4 != "" {
		p := base
		p.pool = in.Protocol.VPNPoolV4
		out = append(out, p)
	}
	if in.Protocol.VPNPoolV6 != "" {
		out = append(out, natPolicy{pool: in.Protocol.VPNPoolV6, blockHost: base.blockHost, inter: model.OVPNInterAll})
	}
	return out
}

func (a *Adapter) applyNAT(ctx context.Context) {
	a.mu.Lock()
	policies := append([]natPolicy(nil), a.policies...)
	a.mu.Unlock()
	for _, p := range policies {
		if ip, _, err := net.ParseCIDR(p.pool); err == nil && ip.To4() != nil {
			_, _ = runCmd(ctx, "sysctl", "-w", "net.ipv4.ip_forward=1")
		} else if err == nil {
			_, _ = runCmd(ctx, "sysctl", "-w", "net.ipv6.conf.all.forwarding=1")
		}
	}
	for _, r := range poolPoliciesRules(policies) {
		if _, err := runCmd(ctx, r.bin, r.withVerb("-C")...); err != nil {
			_, _ = runCmd(ctx, r.bin, r.args...)
		}
	}
}

func (a *Adapter) removeNAT(ctx context.Context) {
	a.mu.Lock()
	policies := append([]natPolicy(nil), a.policies...)
	a.mu.Unlock()
	for _, r := range poolPoliciesRules(policies) {
		_, _ = runCmd(ctx, r.bin, r.withVerb("-D")...)
	}
}
