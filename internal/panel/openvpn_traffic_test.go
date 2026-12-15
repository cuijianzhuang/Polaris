package panel

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// The inbound dimension end to end: deltas carrying different inbound
// ids for the same user and node settle into separate hourly / daily
// rows, a repeat on the same inbound accumulates onto its row, the
// user's billed totals still sum every split, and an inbound id that
// does not belong to the reporting node degrades to unattributed.
func TestSettleSplitsTrafficByInbound(t *testing.T) {
	onEngines(t, func(t *testing.T, pgDSN string) {
		s, _ := newTrafficServers(t, pgDSN)
		for _, in := range []store.Inbound{
			{ID: "i1", NodeID: "n", Core: model.CoreOpenVPN, Tag: "ovpn-a"},
			{ID: "i2", NodeID: "n", Core: model.CoreOpenVPN, Tag: "ovpn-b"},
		} {
			if err := s.st.DB.Create(&in).Error; err != nil {
				t.Fatal(err)
			}
		}
		mk := func(id string, seq uint64, users ...*polarisv1.UserTraffic) *polarisv1.TrafficBatch {
			return &polarisv1.TrafficBatch{BatchId: id, Epoch: "e1", Seq: seq, Users: users}
		}
		ut := func(inbound string, up, down int64) *polarisv1.UserTraffic {
			return &polarisv1.UserTraffic{UserId: "u", InboundId: inbound, Up: up, Down: down}
		}
		ingest(t, s, mk("s1", 1,
			ut("i1", 100, 50),
			ut("i2", 30, 20),
			ut("", 10, 10),
			ut("not-on-this-node", 7, 3), // spoofed: degrades to ""
		))
		if err := s.settleTraffic(); err != nil {
			t.Fatal(err)
		}
		assertSplits := func(want map[string][2]int64) {
			t.Helper()
			var dailies []store.TrafficDaily
			if err := s.st.DB.Find(&dailies).Error; err != nil {
				t.Fatal(err)
			}
			got := map[string][2]int64{}
			for _, r := range dailies {
				got[r.InboundID] = [2]int64{r.Up, r.Down}
			}
			if len(got) != len(want) {
				t.Fatalf("daily rows = %v, want %v", got, want)
			}
			for k, v := range want {
				if got[k] != v {
					t.Fatalf("daily[%q] = %v, want %v (all: %v)", k, got[k], v, got)
				}
			}
			var hourlies []store.TrafficHourly
			if err := s.st.DB.Find(&hourlies).Error; err != nil {
				t.Fatal(err)
			}
			if len(hourlies) != len(want) {
				t.Fatalf("hourly rows = %d, want %d: %+v", len(hourlies), len(want), hourlies)
			}
			for _, r := range hourlies {
				if w, ok := want[r.InboundID]; !ok || w != [2]int64{r.Up, r.Down} {
					t.Fatalf("hourly[%q] = %d/%d, want %v", r.InboundID, r.Up, r.Down, w)
				}
			}
		}
		// The spoofed 7/3 lands on the unattributed row with the plain 10/10.
		assertSplits(map[string][2]int64{"i1": {100, 50}, "i2": {30, 20}, "": {17, 13}})

		// Same inbound again: accumulates onto its own row, no new rows.
		ingest(t, s, mk("s2", 2, ut("i1", 10, 10)))
		if err := s.settleTraffic(); err != nil {
			t.Fatal(err)
		}
		assertSplits(map[string][2]int64{"i1": {110, 60}, "i2": {30, 20}, "": {17, 13}})

		// Billing is per user across every split: 110+30+17 up.
		var u store.User
		if err := s.st.DB.First(&u, "id = ?", "u").Error; err != nil {
			t.Fatal(err)
		}
		if u.UsedUp != 157 || u.UsedDown != 93 {
			t.Fatalf("billed = %d/%d, want 157/93", u.UsedUp, u.UsedDown)
		}
	})
}

// The module-page aggregation: attributed rows only, windowed, with
// per-day series, per-inbound totals and the top-user ranking.
func TestOVPNTrafficHandler(t *testing.T) {
	s, _ := newTrafficServers(t, "")
	if err := s.st.DB.Create(&store.User{ID: "u2", Username: "bob", UUID: "u2", SubToken: "u2", Status: "active"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, in := range []store.Inbound{
		{ID: "i1", NodeID: "n", Core: model.CoreOpenVPN, Tag: "ovpn-a"},
		{ID: "i2", NodeID: "n", Core: model.CoreOpenVPN, Tag: "ovpn-b"},
	} {
		if err := s.st.DB.Create(&in).Error; err != nil {
			t.Fatal(err)
		}
	}
	today := time.Now().In(s.cfg.Location()).Format(dayLayout)
	yesterday := time.Now().In(s.cfg.Location()).AddDate(0, 0, -1).Format(dayLayout)
	old := time.Now().In(s.cfg.Location()).AddDate(0, 0, -40).Format(dayLayout)
	rows := []store.TrafficDaily{
		{UserID: "u", NodeID: "n", Day: today, InboundID: "i1", Up: 100, Down: 50},
		{UserID: "u", NodeID: "n", Day: today, InboundID: "i2", Up: 30, Down: 20},
		{UserID: "u2", NodeID: "n", Day: today, InboundID: "i1", Up: 10, Down: 5},
		{UserID: "u", NodeID: "n", Day: yesterday, InboundID: "i1", Up: 40, Down: 40},
		{UserID: "u", NodeID: "n", Day: today, InboundID: "", Up: 999, Down: 999}, // unattributed: excluded
		{UserID: "u", NodeID: "n", Day: old, InboundID: "i1", Up: 777, Down: 777}, // outside the window
	}
	if err := s.st.DB.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}

	call := func(query string) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/openvpn/traffic?"+query, nil)
		s.ovpnTrafficHandler(c)
		if w.Code != 200 {
			t.Fatalf("GET ?%s = %d: %s", query, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	sumDays := func(out map[string]any) (up, down float64, n int) {
		for _, d := range out["daily"].([]any) {
			m := d.(map[string]any)
			up += m["up"].(float64)
			down += m["down"].(float64)
			n++
		}
		return
	}

	out := call("days=30")
	if up, down, n := sumDays(out); n != 30 || up != 180 || down != 115 {
		t.Fatalf("daily = %d days %v/%v, want 30 days 180/115", n, up, down)
	}
	inbounds := out["inbounds"].([]any)
	if len(inbounds) != 2 {
		t.Fatalf("inbounds = %v", inbounds)
	}
	first := inbounds[0].(map[string]any)
	if first["inboundId"] != "i1" || first["tag"] != "ovpn-a" || first["up"].(float64) != 150 || first["down"].(float64) != 95 {
		t.Fatalf("inbounds[0] = %v", first)
	}
	top := out["topUsers"].([]any)
	if len(top) != 2 || top[0].(map[string]any)["username"] != "alice" || top[1].(map[string]any)["username"] != "bob" {
		t.Fatalf("topUsers = %v", top)
	}
	if len(out["users"].([]any)) != 2 {
		t.Fatalf("users = %v", out["users"])
	}

	// Inbound filter narrows the series and the ranking, not the
	// per-inbound comparison table.
	out = call("days=30&inbound=i2")
	if up, down, _ := sumDays(out); up != 30 || down != 20 {
		t.Fatalf("filtered daily = %v/%v, want 30/20", up, down)
	}
	if len(out["inbounds"].([]any)) != 2 {
		t.Fatalf("filtered inbounds = %v, want both for comparison", out["inbounds"])
	}
	if top := out["topUsers"].([]any); len(top) != 1 || top[0].(map[string]any)["userId"] != "u" {
		t.Fatalf("filtered topUsers = %v", top)
	}

	// User filter narrows the series and the inbound totals.
	out = call("days=7&user=u2")
	if up, down, n := sumDays(out); n != 7 || up != 10 || down != 5 {
		t.Fatalf("user daily = %d days %v/%v, want 7 days 10/5", n, up, down)
	}
	if inbounds := out["inbounds"].([]any); len(inbounds) != 1 || inbounds[0].(map[string]any)["inboundId"] != "i1" {
		t.Fatalf("user inbounds = %v", inbounds)
	}
}
