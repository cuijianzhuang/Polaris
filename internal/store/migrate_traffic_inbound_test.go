package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Pre-dimension shapes of the three traffic tables (migration 4's
// starting point): no inbound_id column, narrower primary keys.
type oldTrafficDaily struct {
	UserID string `gorm:"primaryKey;size:32"`
	NodeID string `gorm:"primaryKey;size:32"`
	Day    string `gorm:"primaryKey;size:10;index"`
	Up     int64
	Down   int64
}

func (oldTrafficDaily) TableName() string { return "traffic_dailies" }

type oldTrafficHourly struct {
	UserID string    `gorm:"primaryKey;size:32"`
	NodeID string    `gorm:"primaryKey;size:32"`
	Hour   time.Time `gorm:"primaryKey;index:idx_traffic_hourlies_hour"`
	Up     int64
	Down   int64
}

func (oldTrafficHourly) TableName() string { return "traffic_hourlies" }

type oldTrafficInbox struct {
	NodeID string `gorm:"primaryKey;size:32"`
	UserID string `gorm:"primaryKey;size:200"`
	Up     int64  `gorm:"not null;default:0"`
	Down   int64  `gorm:"not null;default:0"`
}

func (oldTrafficInbox) TableName() string { return "traffic_inboxes" }

// Migration 4: a database whose traffic tables predate the inbound
// dimension keeps every row (attributed to ""), gains the column in
// the primary key, and afterwards upserts split by inbound while the
// unattributed row keeps accumulating separately.
func TestMigration4TrafficInboundDimension(t *testing.T) {
	p := filepath.Join(t.TempDir(), "old.db")
	db, err := gorm.Open(sqlite.Open(p), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&oldTrafficDaily{}, &oldTrafficHourly{}, &oldTrafficInbox{}); err != nil {
		t.Fatal(err)
	}
	hour := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := db.Create(&oldTrafficDaily{UserID: "u", NodeID: "n", Day: "2026-12-01", Up: 5, Down: 6}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&oldTrafficHourly{UserID: "u", NodeID: "n", Hour: hour, Up: 5, Down: 6}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&oldTrafficInbox{NodeID: "n", UserID: "u", Up: 3, Down: 4}).Error; err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.Close()
	}

	st, err := Open(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	db = st.DB
	for _, m := range []any{&TrafficDaily{}, &TrafficHourly{}, &TrafficInbox{}} {
		if !db.Migrator().HasColumn(m, "InboundID") {
			t.Fatalf("%T missing inbound_id after Open", m)
		}
	}
	// Stock rows survive, unattributed.
	var d TrafficDaily
	if err := db.First(&d, "user_id = ? AND node_id = ?", "u", "n").Error; err != nil {
		t.Fatal(err)
	}
	if d.InboundID != "" || d.Up != 5 || d.Down != 6 {
		t.Fatalf("stock daily = %+v", d)
	}
	var inbox TrafficInbox
	if err := db.First(&inbox, "node_id = ?", "n").Error; err != nil {
		t.Fatal(err)
	}
	if inbox.InboundID != "" || inbox.Up != 3 || inbox.Down != 4 {
		t.Fatalf("stock inbox = %+v", inbox)
	}

	// The widened key: same user / node / day on two inbounds coexists,
	// the same inbound accumulates, and "" accumulates separately.
	upsertDaily := func(inbound string, up int64) {
		t.Helper()
		r := db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "node_id"}, {Name: "day"}, {Name: "inbound_id"}},
			DoUpdates: clause.Assignments(map[string]any{"up": gorm.Expr("traffic_dailies.up + excluded.up")}),
		}).Create(&TrafficDaily{UserID: "u", NodeID: "n", Day: "2026-12-01", InboundID: inbound, Up: up})
		if r.Error != nil {
			t.Fatalf("upsert %q: %v", inbound, r.Error)
		}
	}
	upsertDaily("i1", 10)
	upsertDaily("i2", 20)
	upsertDaily("i1", 1)
	upsertDaily("", 100)
	var rows []TrafficDaily
	if err := db.Order("inbound_id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"": 105, "i1": 11, "i2": 20}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v", rows)
	}
	for _, r := range rows {
		if want[r.InboundID] != r.Up {
			t.Fatalf("row %q up = %d, want %d", r.InboundID, r.Up, want[r.InboundID])
		}
	}
	// Hourly widened key likewise.
	r := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "node_id"}, {Name: "hour"}, {Name: "inbound_id"}},
		DoUpdates: clause.Assignments(map[string]any{"up": gorm.Expr("traffic_hourlies.up + excluded.up")}),
	}).Create(&TrafficHourly{UserID: "u", NodeID: "n", Hour: hour, InboundID: "i1", Up: 7})
	if r.Error != nil {
		t.Fatalf("hourly upsert: %v", r.Error)
	}
	var n int64
	if err := db.Model(&TrafficHourly{}).Count(&n).Error; err != nil || n != 2 {
		t.Fatalf("hourly rows = %d, err %v; want 2", n, err)
	}

	// Reopening runs nothing twice and loses nothing.
	st2, err := Open(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st2.DB.Model(&TrafficDaily{}).Count(&n).Error; err != nil || n != 3 {
		t.Fatalf("daily rows after reopen = %d, err %v; want 3", n, err)
	}
	ms, err := AppliedMigrations(st2.DB)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range ms {
		if m.Version == 4 {
			found = true
		}
	}
	if !found {
		t.Fatalf("migration 4 not recorded: %+v", ms)
	}
}
