package openvpn

import (
	"context"
	"net"
)

// NAT for the client pools: OpenVPN's own `server` directive handles
// addressing but leaves forwarding to the host, so the adapter owns
// ip_forward plus MASQUERADE / FORWARD rules for its pools, mirroring
// the strongSwan adapter. Rules are added idempotently (-C then -A)
// and removed on Stop.

type natRule struct {
	bin  string
	args []string
}

func (r natRule) withVerb(verb string) []string {
	out := append([]string(nil), r.args...)
	out[0] = verb
	return out
}

func poolNATRules(pools []string) []natRule {
	var rules []natRule
	for _, pool := range pools {
		_, ipnet, err := net.ParseCIDR(pool)
		if err != nil {
			continue
		}
		bin := "iptables"
		if ipnet.IP.To4() == nil {
			bin = "ip6tables"
		}
		rules = append(rules,
			natRule{bin, []string{"-t", "nat", "-A", "POSTROUTING", "-s", pool, "-j", "MASQUERADE"}},
			natRule{bin, []string{"-A", "FORWARD", "-s", pool, "-j", "ACCEPT"}},
			natRule{bin, []string{"-A", "FORWARD", "-d", pool, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT"}},
		)
	}
	return rules
}

func (a *Adapter) applyNAT(ctx context.Context) {
	a.mu.Lock()
	pools := append([]string(nil), a.pools...)
	a.mu.Unlock()
	for _, pool := range pools {
		if ip, _, err := net.ParseCIDR(pool); err == nil && ip.To4() != nil {
			_, _ = runCmd(ctx, "sysctl", "-w", "net.ipv4.ip_forward=1")
		} else if err == nil {
			_, _ = runCmd(ctx, "sysctl", "-w", "net.ipv6.conf.all.forwarding=1")
		}
	}
	for _, r := range poolNATRules(pools) {
		if _, err := runCmd(ctx, r.bin, r.withVerb("-C")...); err != nil {
			_, _ = runCmd(ctx, r.bin, r.args...)
		}
	}
}

func (a *Adapter) removeNAT(ctx context.Context) {
	a.mu.Lock()
	pools := append([]string(nil), a.pools...)
	a.mu.Unlock()
	for _, r := range poolNATRules(pools) {
		_, _ = runCmd(ctx, r.bin, r.withVerb("-D")...)
	}
}
