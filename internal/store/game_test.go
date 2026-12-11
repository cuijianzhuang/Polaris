package store

import (
	"path/filepath"
	"testing"
	"time"
)

// The game-acceleration model lands additively (batch 1): a fresh
// database gets the two new tables and the game columns on users /
// groups, and reopening the same database migrates nothing twice.
func TestGameModelMigration(t *testing.T) {
	p := filepath.Join(t.TempDir(), "g.db")
	st, err := Open(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	db := st.DB
	for _, m := range []any{&NodeGame{}, &GameTrafficDay{}} {
		if !db.Migrator().HasTable(m) {
			t.Fatalf("table for %T missing after Open", m)
		}
	}
	for _, col := range []string{"game_billing_mode", "game_devices", "game_services", "game_traffic",
		"game_time_limit_sec", "game_unlimited", "game_used", "game_time_used_sec", "game_capped",
		"game_source", "game_reset_day", "game_expire_at", "game_last_reset_at", "game_token",
		"game_credential_version", "game_exhausted_at"} {
		if !db.Migrator().HasColumn(&User{}, col) {
			t.Fatalf("users.%s missing after Open", col)
		}
	}
	for _, col := range []string{"game_billing_mode", "game_devices", "game_services", "game_traffic",
		"game_time_limit_sec", "game_unlimited"} {
		if !db.Migrator().HasColumn(&Group{}, col) {
			t.Fatalf("groups.%s missing after Open", col)
		}
	}
	// Reopen: the schema stamp changed with the new model, so the
	// second Open runs AutoMigrate again — it must be a no-op success.
	st2, err := Open(p, nil, false)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	_ = st2
}

// Game entitlement and role rows round-trip with their JSON service
// lists and the user's runtime fields intact.
func TestGameModelRoundTrip(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "g.db"), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	db := st.DB
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	u := User{ID: "u1", Username: "u1", UUID: "uuid-u1", SubToken: "token-u1", GameToken: "gtoken-u1"}
	u.GameEntitlement = GameEntitlement{GameBillingMode: "traffic", GameDevices: 2,
		GameServices: NewJSON([]string{"pubg-krjp", "pubg-as"}), GameTraffic: 200 << 30}
	u.GameUsed, u.GameSource, u.GameCredentialVersion = 42, "plan", 3
	u.GameExpireAt = &exp
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	var got User
	if err := db.First(&got, "id = ?", "u1").Error; err != nil {
		t.Fatal(err)
	}
	if got.GameBillingMode != "traffic" || got.GameTraffic != 200<<30 || got.GameDevices != 2 ||
		got.GameUsed != 42 || got.GameSource != "plan" || got.GameCredentialVersion != 3 ||
		got.GameToken != "gtoken-u1" || got.GameExpireAt == nil || !got.GameExpireAt.Equal(exp) {
		t.Fatalf("user game fields did not round-trip: %+v", got.GameEntitlement)
	}
	if len(got.GameServices.V) != 2 || got.GameServices.V[0] != "pubg-krjp" {
		t.Fatalf("services did not round-trip: %v", got.GameServices.V)
	}

	ng := NodeGame{NodeID: "n1", Enabled: true, LineType: "iplc", InboundID: "in1",
		Services: NewJSON([]string{"pubg-krjp"})}
	if err := db.Create(&ng).Error; err != nil {
		t.Fatal(err)
	}
	var gotNG NodeGame
	if err := db.First(&gotNG, "node_id = ?", "n1").Error; err != nil {
		t.Fatal(err)
	}
	if !gotNG.Enabled || gotNG.LineType != "iplc" || gotNG.InboundID != "in1" || len(gotNG.Services.V) != 1 {
		t.Fatalf("node game did not round-trip: %+v", gotNG)
	}

	// The day ledger's composite key takes one row per user/day/node.
	day := GameTrafficDay{UserID: "u1", Day: "2026-12-12", NodeID: "n1", Up: 10, Down: 20}
	if err := db.Create(&day).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&day).Error; err == nil {
		t.Fatal("duplicate (user, day, node) day row was accepted")
	}
	var days []GameTrafficDay
	if err := db.Find(&days).Error; err != nil || len(days) != 1 || days[0].Up != 10 || days[0].Down != 20 {
		t.Fatalf("day rows: %v %v", days, err)
	}
}
