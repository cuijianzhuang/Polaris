package sub

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

func gameHy2Node(name, password string) Node {
	return Node{Name: name, Server: "203.0.113.9", Port: 24443,
		Protocol: model.ProtoHysteria2, Password: password,
		TLS: model.ClientTLS{Type: model.SecTLS, ServerName: "example.com", Insecure: true}}
}

func parseGameConfig(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatalf("config is not JSON: %v\n%s", err, body)
	}
	return cfg
}

func outboundByTag(t *testing.T, cfg map[string]any, tag string) map[string]any {
	t.Helper()
	for _, raw := range cfg["outbounds"].([]any) {
		if o := raw.(map[string]any); o["tag"] == tag {
			return o
		}
	}
	t.Fatalf("outbound %q not found in %v", tag, cfg["outbounds"])
	return nil
}

// The game config is a TUN config whose final is direct, whose game
// rules (process / domain / CIDR) point at the node selector, and
// whose DNS steers game domains through the node while everything
// else resolves locally.
func TestRenderGameSingbox(t *testing.T) {
	nodes := []Node{gameHy2Node("tokyo", "pw-a"), gameHy2Node("osaka", "pw-b")}
	body, err := RenderGameSingbox(nodes, model.GameServices)
	if err != nil {
		t.Fatal(err)
	}
	cfg := parseGameConfig(t, body)

	route := cfg["route"].(map[string]any)
	if route["final"] != "direct" {
		t.Fatalf("final = %v, want direct", route["final"])
	}
	sel := outboundByTag(t, cfg, GameSelectorTag)
	if sel["type"] != "selector" {
		t.Fatalf("selector type %v", sel["type"])
	}
	members := sel["outbounds"].([]any)
	if len(members) != 2 || members[0] != "tokyo" || members[1] != "osaka" {
		t.Fatalf("selector members %v", members)
	}
	if got := outboundByTag(t, cfg, "tokyo"); got["type"] != "hysteria2" || got["password"] != "pw-a" {
		t.Fatalf("tokyo outbound %+v", got)
	}
	// Both PUBG regions share their rule entries: each rule kind must
	// appear exactly once, aimed at the selector.
	kinds := map[string]int{}
	for _, raw := range route["rules"].([]any) {
		r := raw.(map[string]any)
		for _, k := range []string{"process_name", "domain_suffix", "ip_cidr"} {
			if _, ok := r[k]; ok {
				kinds[k]++
				if r["outbound"] != GameSelectorTag {
					t.Fatalf("rule %v outbound %v", r, r["outbound"])
				}
			}
		}
		if pn, ok := r["process_name"]; ok && !slices.Contains(pn.([]any), any("TslGame.exe")) {
			t.Fatalf("process rule %v lacks TslGame.exe", pn)
		}
	}
	if kinds["process_name"] != 1 || kinds["domain_suffix"] != 1 {
		t.Fatalf("rule kinds %v, want one process and one domain rule", kinds)
	}
	dns := cfg["dns"].(map[string]any)
	if dns["final"] != "local" {
		t.Fatalf("dns final %v, want local", dns["final"])
	}
	dnsRules := dns["rules"].([]any)
	if len(dnsRules) != 1 || dnsRules[0].(map[string]any)["server"] != "remote" {
		t.Fatalf("dns rules %v", dnsRules)
	}
	inbounds := cfg["inbounds"].([]any)
	if len(inbounds) != 1 || inbounds[0].(map[string]any)["type"] != "tun" {
		t.Fatalf("inbounds %v, want a single TUN inbound", inbounds)
	}
}

// A lone reason placeholder renders as a one-member selector config,
// so clients display the reason instead of failing to import.
func TestRenderGameSingboxReasonOnly(t *testing.T) {
	reason := Node{Name: "⚠️ 账号未开通游戏加速", Protocol: "shadowsocks", Server: "127.0.0.1", Port: 1,
		Method: "aes-128-gcm", Password: "info", Source: "info"}
	body, err := RenderGameSingbox([]Node{reason}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := parseGameConfig(t, body)
	sel := outboundByTag(t, cfg, GameSelectorTag)
	if members := sel["outbounds"].([]any); len(members) != 1 || members[0] != reason.Name {
		t.Fatalf("selector members %v", members)
	}
	if _, err := RenderGameSingbox(nil, nil); err == nil {
		t.Fatal("empty node list rendered, want error")
	}
}
