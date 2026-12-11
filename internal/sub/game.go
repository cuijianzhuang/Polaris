package sub

import (
	"encoding/json"
	"fmt"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// GameSelectorTag is the outbound tag of the game-node selector in a
// game config; route and DNS rules point at it.
const GameSelectorTag = "游戏加速"

// RenderGameSingbox renders the game-acceleration sing-box config
// (design docs/design/game-acceleration.md D7): a TUN inbound, one
// selector over every reachable game node, and route rules built from
// the covered services' directory entries (process names, domain
// suffixes, IP ranges) pointing at the selector — everything else goes
// direct (final = "direct"), unlike a normal subscription whose final
// is the proxy. Game domains resolve through the node (the "remote"
// DNS server detours via the selector) so local resolver pollution
// cannot steer the game to the wrong CDN; all other DNS stays local.
//
// nodes must already carry the caller's game credentials (the panel
// builds them from the shadow identity); a node that cannot be
// converted is skipped, and rendering with no convertible node is an
// error — the panel serves a reason placeholder instead in that case.
func RenderGameSingbox(nodes []Node, services []model.GameService) ([]byte, error) {
	var outs []any
	var tags []string
	for _, n := range nodes {
		o := SingboxOutbound(n)
		if o == nil {
			continue
		}
		outs = append(outs, o)
		tags = append(tags, n.Name)
	}
	if len(tags) == 0 {
		return nil, fmt.Errorf("no renderable game nodes")
	}
	outbounds := make([]any, 0, len(outs)+2)
	outbounds = append(outbounds, map[string]any{
		"type": "selector", "tag": GameSelectorTag, "outbounds": tags, "default": tags[0],
	})
	outbounds = append(outbounds, outs...)
	outbounds = append(outbounds, map[string]any{"type": "direct", "tag": "direct"})

	rules := []any{
		map[string]any{"action": "sniff"},
		map[string]any{"protocol": "dns", "action": "hijack-dns"},
	}
	var dnsDomains []string
	seenRule := map[string]bool{}
	addRule := func(rule map[string]any, key string, values []string) {
		if len(values) == 0 {
			return
		}
		sig := key + "\x00" + fmt.Sprint(values)
		if seenRule[sig] {
			return // two services sharing an entry (PUBG's regions) render once
		}
		seenRule[sig] = true
		rule["outbound"] = GameSelectorTag
		rules = append(rules, rule)
	}
	for _, svc := range services {
		addRule(map[string]any{"process_name": svc.ProcessNames}, "process_name", svc.ProcessNames)
		addRule(map[string]any{"domain_suffix": svc.DomainSuffixes}, "domain_suffix", svc.DomainSuffixes)
		addRule(map[string]any{"ip_cidr": svc.IPCIDRs}, "ip_cidr", svc.IPCIDRs)
		dnsDomains = append(dnsDomains, svc.DomainSuffixes...)
	}

	dns := map[string]any{
		"servers": []any{
			map[string]any{"tag": "remote", "type": "https", "server": "1.1.1.1", "detour": GameSelectorTag},
			map[string]any{"tag": "local", "type": "udp", "server": "223.5.5.5"},
		},
		"final": "local",
	}
	if len(dnsDomains) > 0 {
		dns["rules"] = []any{map[string]any{"domain_suffix": dnsDomains, "server": "remote"}}
	}

	cfg := map[string]any{
		"log": map[string]any{"level": "warn"},
		"dns": dns,
		"inbounds": []any{
			map[string]any{"type": "tun", "tag": "tun-in",
				"address":    []string{"172.19.0.1/30", "fdfe:dcba:9876::1/126"},
				"auto_route": true, "strict_route": true},
		},
		"outbounds": outbounds,
		"route": map[string]any{
			"rules":                   rules,
			"final":                   "direct",
			"auto_detect_interface":   true,
			"default_domain_resolver": "local",
		},
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	// Validate and re-indent, like the subscription renderer.
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	return json.MarshalIndent(v, "", "  ")
}
