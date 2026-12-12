package panel

import (
	"testing"
)

// The settings page can delete a built-in directory entry: the
// tombstone (game_removed_builtins) drops it from the effective
// catalogue everywhere — config generation, pickers, lookups — while
// a custom entry under the same key still wins (it is the admin's own
// entry, not the built-in).
func TestGameCatalogRemovedBuiltins(t *testing.T) {
	s := newTestServer(t)
	if err := s.st.SetSetting("game_removed_builtins", `["pubg-as"]`); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.gameServiceByKey("pubg-as"); ok {
		t.Fatal("removed built-in still resolves")
	}
	if _, ok := s.gameServiceByKey("pubg-krjp"); !ok {
		t.Fatal("untouched built-in no longer resolves")
	}
	for _, svc := range s.gameCatalog() {
		if svc.Key == "pubg-as" {
			t.Fatal("removed built-in still in the effective catalogue")
		}
	}
	// A custom entry under the removed key revives the slot with the
	// admin's own content.
	raw := `[{"key":"pubg-as","name":"PUBG · AS 服（自维护）","processNames":["TslGame.exe"],"domainSuffixes":["pubg.com"]}]`
	if err := s.st.SetSetting("game_custom_services", raw); err != nil {
		t.Fatal(err)
	}
	svc, ok := s.gameServiceByKey("pubg-as")
	if !ok || svc.Name != "PUBG · AS 服（自维护）" {
		t.Fatalf("custom entry over a tombstone: %+v %v", svc, ok)
	}
	// Restoring (clearing the tombstone) brings the built-in back —
	// here still shadowed by the custom override, which is the
	// documented precedence.
	if err := s.st.SetSetting("game_removed_builtins", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetSetting("game_custom_services", ""); err != nil {
		t.Fatal(err)
	}
	if svc, ok := s.gameServiceByKey("pubg-as"); !ok || svc.Name != "PUBG · AS 服（新加坡）" {
		t.Fatalf("restored built-in: %+v %v", svc, ok)
	}
}

func TestValidateGameRemovedBuiltins(t *testing.T) {
	got, err := validateGameRemovedBuiltins(`["pubg-as","pubg-as","pubg-krjp"]`)
	if err != nil || got != `["pubg-as","pubg-krjp"]` {
		t.Fatalf("dedupe: %q %v", got, err)
	}
	if got, err := validateGameRemovedBuiltins(""); err != nil || got != "" {
		t.Fatalf("empty: %q %v", got, err)
	}
	for _, raw := range []string{`["nope"]`, `{"key":"pubg-as"}`, `[1]`, `["pubg-as"`} {
		if _, err := validateGameRemovedBuiltins(raw); err == nil {
			t.Fatalf("%s: want error", raw)
		}
	}
}

// The settings API round-trips the tombstone and rejects bad saves
// without storing anything.
func TestGameRemovedBuiltinsSettingsAPI(t *testing.T) {
	_, _, c := newAdminClient(t)
	if code, out := c.do("PUT", "/settings", map[string]string{"game_removed_builtins": `["pubg-as"]`}); code != 200 {
		t.Fatalf("valid tombstone: %d %v", code, out)
	}
	if code, out := c.do("GET", "/settings", nil); code != 200 || out["game_removed_builtins"] != `["pubg-as"]` {
		t.Fatalf("stored tombstone not returned: %d %v", code, out["game_removed_builtins"])
	}
	if code, out := c.do("PUT", "/settings", map[string]string{"game_removed_builtins": `["not-a-game"]`}); code != 400 {
		t.Fatalf("unknown key: got %d %v, want 400", code, out)
	}
	if code, out := c.do("GET", "/settings", nil); code != 200 || out["game_removed_builtins"] != `["pubg-as"]` {
		t.Fatalf("tombstone changed by rejected save: %d %v", code, out["game_removed_builtins"])
	}
	code, out := c.do("GET", "/game/catalog", nil)
	if code != 200 {
		t.Fatalf("catalog: %d %v", code, out)
	}
	removed, _ := out["removed"].([]any)
	if len(removed) != 1 || removed[0] != "pubg-as" {
		t.Fatalf("catalog removed: %v", out["removed"])
	}
}
