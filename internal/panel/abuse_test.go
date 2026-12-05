package panel

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

func TestIPChurnAlert(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	db := s.st.DB
	db.Create(&store.User{ID: "u1", Username: "alice", Status: "active"})
	db.Create(&store.User{ID: "u2", Username: "bob", Status: "active"})
	now := time.Now().UTC()
	for i := 0; i < 25; i++ {
		db.Create(&store.UserIPSighting{UserID: "u1", IP: fmt.Sprintf("198.51.100.%d", i), FirstSeen: now, LastSeen: now})
	}
	for i := 0; i < 3; i++ {
		db.Create(&store.UserIPSighting{UserID: "u2", IP: fmt.Sprintf("203.0.113.%d", i), FirstSeen: now, LastSeen: now})
	}
	s.st.SetSetting("abuse_churn_ips_24h", "20")
	s.checkAbuse()
	if txt := next(t, ch); !strings.Contains(txt, "alice") || !strings.Contains(txt, "25 个不同 IP") {
		t.Fatalf("churn alert: %q", txt)
	}
	select {
	case e := <-ch:
		t.Fatalf("unexpected second alert: %q", e.Text)
	default:
	}
	// Disabled again: no alert even for a fresh offender.
	s.st.SetSetting("abuse_churn_ips_24h", "0")
	db.Create(&store.User{ID: "u3", Username: "carol", Status: "active"})
	for i := 0; i < 30; i++ {
		db.Create(&store.UserIPSighting{UserID: "u3", IP: fmt.Sprintf("192.0.2.%d", i), FirstSeen: now, LastSeen: now})
	}
	s.checkAbuse()
	select {
	case e := <-ch:
		t.Fatalf("alert while disabled: %q", e.Text)
	default:
	}
}

func TestSubLeakAlert(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	db := s.st.DB
	db.Create(&store.User{ID: "u1", Username: "alice", Status: "active"})
	hour := time.Now().UTC().Truncate(time.Hour)
	for i := 0; i < 12; i++ {
		db.Create(&store.SubFetchStat{UserID: "u1", Hour: hour, IP: fmt.Sprintf("198.51.100.%d", i), UA: "clash", Count: 3})
	}
	s.st.SetSetting("abuse_sub_ips_24h", "10")
	s.checkAbuse()
	if txt := next(t, ch); !strings.Contains(txt, "alice") || !strings.Contains(txt, "12 个 IP") {
		t.Fatalf("sub leak alert: %q", txt)
	}
}

func TestRecordSubFetchAggregates(t *testing.T) {
	s := newTestServer(t)
	// Mid-hour on purpose: the +2m call must land in the same hour bucket
	// (a wall-clock now near the hour boundary flakes this test).
	now := time.Now().UTC().Truncate(time.Hour).Add(10 * time.Minute)
	s.recordSubFetch("u1", "198.51.100.1", "clash", now)
	s.recordSubFetch("u1", "198.51.100.1", "clash", now.Add(30*time.Second)) // throttled
	s.recordSubFetch("u1", "198.51.100.1", "clash", now.Add(2*time.Minute))
	var rows []store.SubFetchStat
	s.st.DB.Find(&rows)
	if len(rows) != 1 || rows[0].Count != 2 {
		t.Fatalf("fetch stats: %+v", rows)
	}
}

func TestMultiAccountAlert(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	db := s.st.DB
	db.Create(&store.User{ID: "u1", Username: "alice", UUID: "a", SubToken: "alice-sub-token-1", Status: "active"})
	db.Create(&store.User{ID: "u2", Username: "bob", UUID: "b", SubToken: "bob-sub-token-222", Status: "active"})
	now := time.Now().UTC()
	db.Create(&store.UserDevice{ID: "d1", UserID: "u1", HWID: "hwid-shared-1234", FirstSeen: now, LastSeen: now})
	db.Create(&store.UserDevice{ID: "d2", UserID: "u2", HWID: "hwid-shared-1234", FirstSeen: now, LastSeen: now})
	db.Create(&store.UserDevice{ID: "d3", UserID: "u1", HWID: "hwid-solo", FirstSeen: now, LastSeen: now})
	s.checkAbuse()
	if txt := next(t, ch); !strings.Contains(txt, "alice") || !strings.Contains(txt, "bob") || !strings.Contains(txt, "2 个账号") {
		t.Fatalf("multi-account alert: %q", txt)
	}
	select {
	case e := <-ch:
		t.Fatalf("unexpected second alert: %q", e.Text)
	default:
	}
}

func TestSubEnumAlert(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	for i := 0; i < subEnumThreshold; i++ {
		s.noteSubEnum("203.0.113.9")
	}
	select {
	case e := <-ch:
		t.Fatalf("alert below threshold: %q", e.Text)
	default:
	}
	s.noteSubEnum("203.0.113.9")
	if txt := next(t, ch); !strings.Contains(txt, "203.0.113.9") || !strings.Contains(txt, "枚举") {
		t.Fatalf("enum alert: %q", txt)
	}
	for i := 0; i < 10; i++ { // same window: no repeat
		s.noteSubEnum("203.0.113.9")
	}
	select {
	case e := <-ch:
		t.Fatalf("repeat alert: %q", e.Text)
	default:
	}
}

func TestTrafficSpikeNoBaseline(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	db := s.st.DB
	gb := int64(1 << 30)
	db.Create(&store.User{ID: "u1", Username: "newbie", Status: "active", TrafficLimit: 10 * gb})
	db.Create(&store.User{ID: "u2", Username: "whale", Status: "active", TrafficLimit: 100 * gb})
	h := time.Now().Add(-time.Hour).UTC().Truncate(time.Hour)
	db.Create(&store.TrafficHourly{UserID: "u1", NodeID: "n1", Hour: h, Down: 6 * gb}) // 60% of quota, no history
	db.Create(&store.TrafficHourly{UserID: "u2", NodeID: "n1", Hour: h, Down: 6 * gb}) // 6% of quota
	s.st.SetSetting("traffic_spike_new_pct", "50")
	s.checkTrafficSpikes()
	if txt := next(t, ch); !strings.Contains(txt, "newbie") || !strings.Contains(txt, "无历史基线") {
		t.Fatalf("no-baseline spike alert: %q", txt)
	}
	select {
	case e := <-ch:
		t.Fatalf("unexpected second alert: %q", e.Text)
	default:
	}
}

func TestDeviceLimitNotifies(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	db := s.st.DB
	u := &store.User{ID: "u1", Username: "alice", Status: "active", DeviceLimit: 1}
	db.Create(u)
	now := time.Now().UTC()
	db.Create(&store.UserDevice{ID: "d1", UserID: "u1", HWID: "hwid-first", FirstSeen: now, LastSeen: now})
	r := httptest.NewRequest("GET", "/sub/token", nil)
	r.Header.Set("X-HWID", "hwid-second")
	r.RemoteAddr = "198.51.100.7:1234"
	if s.checkDevice(u, r) {
		t.Fatal("second device should be refused")
	}
	if txt := next(t, ch); !strings.Contains(txt, "alice") || !strings.Contains(txt, "设备数已达上限") {
		t.Fatalf("device limit alert: %q", txt)
	}
}
