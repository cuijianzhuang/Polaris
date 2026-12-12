package panel

import (
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Batch 6: the settings write path validates the custom game
// directory strictly — a bad entry fails the save and nothing is
// stored (the directory is replaced whole, so silently dropping an
// entry would mislead the admin who typed it).
func TestGameCustomServicesSettingsValidation(t *testing.T) {
	_, _, c := newAdminClient(t)
	good := `[{"key":"my-game","name":"My Game","processNames":["MyGame.exe"],"domainSuffixes":["mygame.com"],"ipCidrs":["203.0.113.0/24"]}]`
	if code, out := c.do("PUT", "/settings", map[string]string{"game_custom_services": good}); code != 200 {
		t.Fatalf("valid directory: %d %v", code, out)
	}
	if code, out := c.do("GET", "/settings", nil); code != 200 || !strings.Contains(out["game_custom_services"].(string), "my-game") {
		t.Fatalf("stored directory not returned: %d %v", code, out["game_custom_services"])
	}
	bads := map[string]string{
		"malformed json":  `[{"key":`,
		"bad key":         `[{"key":"Bad Key","name":"X","processNames":[],"domainSuffixes":[]}]`,
		"empty name":      `[{"key":"ok-key","name":"","processNames":[],"domainSuffixes":[]}]`,
		"bad process":     "[{\"key\":\"ok-key\",\"name\":\"X\",\"processNames\":[\"bad\\nname.exe\"],\"domainSuffixes\":[]}]",
		"bad domain":      `[{"key":"ok-key","name":"X","processNames":[],"domainSuffixes":["https://x.com"]}]`,
		"bad cidr":        `[{"key":"ok-key","name":"X","processNames":[],"domainSuffixes":[],"ipCidrs":["999.0.0.0/24"]}]`,
		"duplicate key":   `[{"key":"dup","name":"A","processNames":[],"domainSuffixes":[]},{"key":"dup","name":"B","processNames":[],"domainSuffixes":[]}]`,
		"not an array":    `{"key":"x"}`,
		"empty processes": `[{"key":"ok-key","name":"X"}]`,
	}
	// "empty processes" is actually valid (a domain-only entry); pull it
	// out of the rejection set and assert it separately below.
	delete(bads, "empty processes")
	for name, raw := range bads {
		if code, out := c.do("PUT", "/settings", map[string]string{"game_custom_services": raw}); code != 400 {
			t.Fatalf("%s: got %d %v, want 400", name, code, out)
		}
	}
	// The rejections stored nothing: the good directory survives.
	if code, out := c.do("GET", "/settings", nil); code != 200 || !strings.Contains(out["game_custom_services"].(string), "my-game") {
		t.Fatalf("directory changed by rejected saves: %d %v", code, out["game_custom_services"])
	}
	// A domain-only entry (no process names) is fine.
	domainOnly := `[{"key":"web-game","name":"Web Game","domainSuffixes":["webgame.example.com"]}]`
	if code, out := c.do("PUT", "/settings", map[string]string{"game_custom_services": domainOnly}); code != 200 {
		t.Fatalf("domain-only entry: %d %v", code, out)
	}
	// Clearing stores empty.
	if code, _ := c.do("PUT", "/settings", map[string]string{"game_custom_services": ""}); code != 200 {
		t.Fatalf("clear: %d", code)
	}
	if code, out := c.do("GET", "/settings", nil); code != 200 || out["game_custom_services"] != "" {
		t.Fatalf("cleared directory: %d %v", code, out["game_custom_services"])
	}
}

// The catalogue endpoint feeds the settings editor and the service
// pickers: built-ins verbatim, custom entries in their saved form.
func TestGameCatalogEndpoint(t *testing.T) {
	s, _, c := newAdminClient(t)
	if err := s.st.SetSetting("game_custom_services",
		`[{"key":"my-game","name":"My Game","processNames":["MyGame.exe"],"domainSuffixes":["mygame.com"]}]`); err != nil {
		t.Fatal(err)
	}
	code, out := c.do("GET", "/game/catalog", nil)
	if code != 200 {
		t.Fatalf("catalog: %d %v", code, out)
	}
	builtin, _ := out["builtin"].([]any)
	if len(builtin) != len(model.GameServices) {
		t.Fatalf("builtin = %d entries, want %d", len(builtin), len(model.GameServices))
	}
	custom, _ := out["custom"].([]any)
	if len(custom) != 1 || custom[0].(map[string]any)["key"] != "my-game" {
		t.Fatalf("custom = %v", out["custom"])
	}
	// The effective catalogue (used for config rendering) merges them.
	if _, ok := s.gameServiceByKey("my-game"); !ok {
		t.Fatal("custom entry missing from effective catalogue")
	}
	if _, ok := s.gameServiceByKey("pubg-krjp"); !ok {
		t.Fatal("built-in missing from effective catalogue")
	}
}

// The admin usage view reports both metering calibres: traffic days
// from the ledger and billed sessions, with node names resolved.
func TestGetUserGameUsage(t *testing.T) {
	s, _, c := newAdminClient(t)
	u := &store.User{ID: "gu1", Username: "gamer", GameUsed: 5 << 30, GameEntitlement: store.GameEntitlement{
		GameBillingMode: "traffic", GameTraffic: 100 << 30}}
	mkGameUser(t, s, u)
	if err := s.st.DB.Create(&store.Node{ID: "gn1", Name: "game-node"}).Error; err != nil {
		t.Fatal(err)
	}
	today := time.Now().Format("2006-01-02")
	old := time.Now().AddDate(0, 0, -40).Format("2006-01-02")
	for _, d := range []store.GameTrafficDay{
		{UserID: "gu1", Day: today, NodeID: "gn1", Up: 100, Down: 200},
		{UserID: "gu1", Day: old, NodeID: "gn1", Up: 1, Down: 1}, // outside the 30-day window
		{UserID: "other", Day: today, NodeID: "gn1", Up: 9, Down: 9},
	} {
		if err := s.st.DB.Create(&d).Error; err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now().Add(-2 * time.Hour)
	for _, r := range []store.GameSession{
		{ID: "gs1", SessionID: "s1", NodeID: "gn1", UserID: "gu1", StartedAt: started, LastSeenAt: started, State: "open", BilledMin: 30},
		{ID: "gs2", SessionID: "s2", NodeID: "gn1", UserID: "gu1", StartedAt: started.Add(-time.Hour), LastSeenAt: started, State: "closed", BilledMin: 61, CloseReason: "disconnect"},
	} {
		if err := s.st.DB.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
	}
	code, out := c.do("GET", "/users/gu1/game-usage", nil)
	if code != 200 {
		t.Fatalf("usage: %d %v", code, out)
	}
	days, _ := out["trafficDays"].([]any)
	if len(days) != 1 {
		t.Fatalf("trafficDays = %v, want only today's row", out["trafficDays"])
	}
	d0 := days[0].(map[string]any)
	if d0["nodeName"] != "game-node" || d0["up"].(float64) != 100 || d0["down"].(float64) != 200 {
		t.Fatalf("day row = %v", d0)
	}
	sessions, _ := out["sessions"].([]any)
	if len(sessions) != 2 || sessions[0].(map[string]any)["nodeName"] != "game-node" {
		t.Fatalf("sessions = %v", out["sessions"])
	}
	if out["openSessions"].(float64) != 1 {
		t.Fatalf("openSessions = %v", out["openSessions"])
	}
	if code, _ := c.do("GET", "/users/nobody/game-usage", nil); code != 404 {
		t.Fatalf("unknown user: %d, want 404", code)
	}
}

// validateGameCustomServices normalizes nil lists so the stored JSON
// is stable for the settings editor's round-trip.
func TestValidateGameCustomServicesNormalizes(t *testing.T) {
	out, err := validateGameCustomServices(`[{"key":"a-game","name":"A"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"processNames":[]`) || !strings.Contains(out, `"domainSuffixes":[]`) {
		t.Fatalf("normalized = %s", out)
	}
	if out, err := validateGameCustomServices("  "); err != nil || out != "" {
		t.Fatalf("blank = %q, %v", out, err)
	}
	if out, err := validateGameCustomServices(`[]`); err != nil || out != "" {
		t.Fatalf("empty list = %q, %v", out, err)
	}
}
