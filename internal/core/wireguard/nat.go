package wireguard

import (
	"context"
	"os/exec"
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
// Batch 0 renders the default policy per inbound (design
// wireguard-mesh §4.3/§9):
//
//   - MASQUERADE for pool sources leaving the node;
//   - the #651 MSS clamp (1360) on forwarded pool TCP, both
//     directions — the same fixed budget strongSwan uses, for the
//     same reason (PMTU black holes on carrier paths);
//   - pool -> pool FORWARD is DROPped unless the inbound allows
//     client-to-client, in which case the blanket accepts below
//     cover it (graded per-pair rules are batch 3);
//   - blanket FORWARD accepts for pool-sourced traffic and for
//     established return traffic into the pool.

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

// natPolicy is one inbound's forwarding policy for its IPv4 pool.
type natPolicy struct {
	pool           string
	clientToClient bool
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
	add("-A", "FORWARD", "-s", p.pool, "-j", "ACCEPT")
	add("-A", "FORWARD", "-d", p.pool, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT")
	return rules
}

func natPoliciesFor(in model.Inbound) []natPolicy {
	if in.Protocol.VPNPoolV4 == "" {
		return nil
	}
	return []natPolicy{{pool: in.Protocol.VPNPoolV4, clientToClient: in.Protocol.WGClientToClient}}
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
