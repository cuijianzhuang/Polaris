package model

import "testing"

// The game protocol sets (§11): traffic carriage and session
// metering are separate judgments — TUIC carries game traffic but
// has no session source, and the session set must stay a subset of
// the traffic set or time users could be promised metering that
// cannot happen.
func TestGameProtocolSets(t *testing.T) {
	if !GameProtocolSupported(ProtoHysteria2) || !GameProtocolSupported(ProtoTUIC) ||
		!GameProtocolSupported(ProtoShadowsocks) {
		t.Fatal("hysteria2, tuic and shadowsocks must be game protocols")
	}
	for _, p := range []Protocol{ProtoVLESS, ProtoVMess, ProtoTrojan,
		ProtoAnyTLS, ProtoSnell, ProtoShadowTLS, ProtoNaive, ProtoSOCKS, ProtoHTTP} {
		if GameProtocolSupported(p) {
			t.Fatalf("%s must not be a game protocol (audit §11)", p)
		}
	}
	if !GameSessionProtocolSupported(ProtoHysteria2) {
		t.Fatal("hysteria2 must support session metering")
	}
	if GameSessionProtocolSupported(ProtoTUIC) {
		t.Fatal("tuic has no session source; it must stay traffic-only")
	}
	for _, p := range GameSessionProtocols {
		if !GameProtocolSupported(p) {
			t.Fatalf("session protocol %s is not a game protocol", p)
		}
	}
}

// The built-in catalogue ships exactly the two PUBG services (design
// D2) and every entry must satisfy the renderer's invariants.
func TestGameCatalogueShape(t *testing.T) {
	if len(GameServices) != 2 {
		t.Fatalf("built-ins = %d, want 2 (PUBG KR/JP + AS)", len(GameServices))
	}
	seen := map[string]bool{}
	for _, svc := range GameServices {
		if seen[svc.Key] {
			t.Fatalf("duplicate key %q", svc.Key)
		}
		seen[svc.Key] = true
		if err := ValidateGameService(svc); err != nil {
			t.Fatalf("built-in %q invalid: %v", svc.Key, err)
		}
		found := false
		for _, p := range svc.ProcessNames {
			if p == "TslGame.exe" {
				found = true
			}
		}
		if !found {
			t.Fatalf("%q lacks the TslGame.exe process rule", svc.Key)
		}
	}
	for _, key := range []string{"pubg-krjp", "pubg-as"} {
		if _, ok := GameServiceByKey(key); !ok {
			t.Fatalf("missing built-in %q", key)
		}
		if GameServiceNames[key] == "" {
			t.Fatalf("missing display name for %q", key)
		}
	}
	if len(GameServiceKeys) != len(GameServices) {
		t.Fatal("GameServiceKeys out of sync with GameServices")
	}
}

func TestValidateGameServiceRejectsBadEntries(t *testing.T) {
	good := GameService{Key: "my-game", Name: "My Game",
		ProcessNames:   []string{"game.exe"},
		DomainSuffixes: []string{"example.com"},
		IPCIDRs:        []string{"203.0.113.0/24", "198.51.100.7"}}
	if err := ValidateGameService(good); err != nil {
		t.Fatalf("valid entry rejected: %v", err)
	}
	bads := []GameService{
		{Key: "Bad Key", Name: "x"},
		{Key: "", Name: "x"},
		{Key: "ok", Name: ""},
		{Key: "ok", Name: "x", DomainSuffixes: []string{"https://example.com"}},
		{Key: "ok", Name: "x", DomainSuffixes: []string{"nodot"}},
		{Key: "ok", Name: "x", DomainSuffixes: []string{"EXAMPLE.com"}},
		{Key: "ok", Name: "x", IPCIDRs: []string{"999.1.1.1/24"}},
		{Key: "ok", Name: "x", ProcessNames: []string{""}},
	}
	for _, svc := range bads {
		if err := ValidateGameService(svc); err == nil {
			t.Errorf("entry %+v accepted, want rejection", svc)
		}
	}
}
