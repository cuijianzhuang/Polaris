package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Pre-dimension shape of ovpn_static_ips (migration 5's starting
// point): no device_id column, primary key (user_id, inbound_id).
type oldOVPNStaticIP struct {
	UserID     string `gorm:"primaryKey;size:64"`
	InboundID  string `gorm:"primaryKey;size:64;index"`
	IP         string `gorm:"size:45"`
	Subnets    string `gorm:"type:text"`
	PushRoutes string `gorm:"type:text"`
	PushDNS    string `gorm:"type:text"`
	CreatedAt  time.Time
}

func (oldOVPNStaticIP) TableName() string { return "ovpn_static_ips" }

// Migration 5: a database whose ovpn_static_ips table predates the
// device dimension keeps every row (attributed to the default device,
// device_id ""), networking fields included, gains device_id in the
// primary key, and afterwards rows for named devices of the same
// user × inbound coexist with the default-device row.
func TestMigration5OVPNStaticIPDeviceDimension(t *testing.T) {
	p := filepath.Join(t.TempDir(), "old.db")
	db, err := gorm.Open(sqlite.Open(p), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&oldOVPNStaticIP{}); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	stock := []oldOVPNStaticIP{
		{UserID: "u1", InboundID: "i1", IP: "10.12.0.2", Subnets: `["192.168.1.0/24"]`, PushRoutes: `["10.0.0.0/8"]`, PushDNS: `["192.168.1.1"]`, CreatedAt: created},
		{UserID: "u1", InboundID: "i2", IP: "10.13.0.2", CreatedAt: created},
		{UserID: "u2", InboundID: "i1", IP: "", Subnets: `["172.16.0.0/16"]`, CreatedAt: created}, // config-only row, no address yet
	}
	for _, r := range stock {
		if err := db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.Close()
	}

	st, err := Open(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	db = st.DB
	if !db.Migrator().HasColumn(&OVPNStaticIP{}, "DeviceID") {
		t.Fatal("ovpn_static_ips missing device_id after Open")
	}

	// Stock rows survive, attributed to the default device, with the
	// group-networking fields untouched.
	var rows []OVPNStaticIP
	if err := db.Order("user_id, inbound_id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(stock) {
		t.Fatalf("rows = %d, want %d: %+v", len(rows), len(stock), rows)
	}
	for i, r := range rows {
		want := stock[i]
		if r.DeviceID != "" || r.UserID != want.UserID || r.InboundID != want.InboundID ||
			r.IP != want.IP || r.Subnets != want.Subnets || r.PushRoutes != want.PushRoutes ||
			r.PushDNS != want.PushDNS || !r.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("row %d = %+v, want stock %+v on the default device", i, r, want)
		}
	}

	// The widened key: a named device of the same user × inbound
	// coexists with the default-device row, the same device key
	// upserts in place, and the default row keeps accumulating
	// separately.
	upsert := func(deviceID, ip string) {
		t.Helper()
		r := db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "device_id"}, {Name: "inbound_id"}},
			DoUpdates: clause.Assignments(map[string]any{"ip": ip}),
		}).Create(&OVPNStaticIP{UserID: "u1", DeviceID: deviceID, InboundID: "i1", IP: ip, CreatedAt: created})
		if r.Error != nil {
			t.Fatalf("upsert device %q: %v", deviceID, r.Error)
		}
	}
	upsert("abcd1234", "10.12.0.3")
	upsert("abcd1234", "10.12.0.4") // same device key: update, not a new row
	upsert("", "10.12.0.9")         // default device: its own row
	var n int64
	if err := db.Model(&OVPNStaticIP{}).Count(&n).Error; err != nil || n != int64(len(stock)+1) {
		t.Fatalf("rows after upserts = %d, err %v; want %d", n, err, len(stock)+1)
	}
	var dev OVPNStaticIP
	if err := db.First(&dev, "user_id = ? AND device_id = ? AND inbound_id = ?", "u1", "abcd1234", "i1").Error; err != nil {
		t.Fatal(err)
	}
	if dev.IP != "10.12.0.4" {
		t.Fatalf("device row IP = %q, want the upserted 10.12.0.4", dev.IP)
	}
	var def OVPNStaticIP
	if err := db.First(&def, "user_id = ? AND device_id = ? AND inbound_id = ?", "u1", "", "i1").Error; err != nil {
		t.Fatal(err)
	}
	if def.IP != "10.12.0.9" || def.Subnets != `["192.168.1.0/24"]` {
		t.Fatalf("default row = %+v, want IP replaced and subnets kept", def)
	}
	// A second row on the exact same full key is a conflict, not a
	// silent duplicate: the primary key is really in place.
	if err := db.Create(&OVPNStaticIP{UserID: "u1", DeviceID: "abcd1234", InboundID: "i1"}).Error; err == nil {
		t.Fatal("duplicate full-key row was accepted; primary key not rebuilt")
	}

	// Reopening runs nothing twice and loses nothing.
	st2, err := Open(p, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st2.DB.Model(&OVPNStaticIP{}).Count(&n).Error; err != nil || n != int64(len(stock)+1) {
		t.Fatalf("rows after reopen = %d, err %v; want %d", n, err, len(stock)+1)
	}
	ms, err := AppliedMigrations(st2.DB)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range ms {
		if m.Version == 5 {
			found = true
		}
	}
	if !found {
		t.Fatalf("migration 5 not recorded: %+v", ms)
	}
}
