package panel

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// WireGuard mesh batch 2 (design wireguard-mesh §5): session rows
// with rates and device attribution, the over-quota peer removal,
// and the per-core traffic scoping of the two module pages.

// Session rows: a peer is served while its handshake is fresh; the
// device comes from the exact public-key lookup (and only for the
// key's own user); rates appear from the second report, computed
// from the counter delta over the report interval.
func TestWGSessionsRowsRatesAndAttribution(t *testing.T) {
	s, c, aliceID, _, _ := wgFixture(t, []string{model.VPNWireGuardFeature})
	keyRow, _, _ := wgKeyFor(t, s, aliceID, "dev1")
	if err := s.st.DB.Model(&store.UserWGKey{}).
		Where("user_id = ? AND device_id = ?", aliceID, "dev1").
		Update("device_name", "alice-laptop").Error; err != nil {
		t.Fatal(err)
	}
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)

	t0 := time.Now()
	mk := func(pub string, in, out uint64, hs time.Time) []wgRichSession {
		return []wgRichSession{{
			InboundID: "w1", PubKey: pub, VirtualIP: "10.13.0.2",
			Endpoint: "203.0.113.7:51820", BytesIn: in, BytesOut: out,
			LastHandshake: hs, LastSeen: hs,
		}}
	}
	s.setWGSessions(aliceID, "n1", mk(keyRow.PubKey, 1000, 2000, t0), t0)
	rows, err := s.wgSessionRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %v, want one session row", rows)
	}
	r := rows[0]
	if r["userId"] != aliceID || r["inboundTag"] != "wg-jp" || r["virtualIp"] != "10.13.0.2" ||
		r["realAddr"] != "203.0.113.7:51820" || r["bytesIn"] != uint64(1000) || r["bytesOut"] != uint64(2000) {
		t.Fatalf("row = %v, want alice's wg-jp session with counters 1000/2000", r)
	}
	if r["deviceId"] != "dev1" || r["deviceName"] != "alice-laptop" {
		t.Fatalf("attribution = %v/%v, want dev1/alice-laptop", r["deviceId"], r["deviceName"])
	}
	if _, rated := r["upBps"]; rated {
		t.Fatalf("first report must not carry rates: %v", r)
	}

	// Second report 10s later: +1000 in / +2000 out → 100 / 200 B/s.
	t1 := t0.Add(10 * time.Second)
	s.setWGSessions(aliceID, "n1", mk(keyRow.PubKey, 2000, 4000, t1), t1)
	rows, err = s.wgSessionRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["upBps"] != int64(100) || rows[0]["downBps"] != int64(200) {
		t.Fatalf("rated rows = %v, want upBps=100 downBps=200", rows)
	}

	// The same public key reported under a DIFFERENT user is not
	// attributed to alice's device.
	s.setWGSessions(bobID, "n1", mk(keyRow.PubKey, 5, 5, t1), t1)
	rows, err = s.wgSessionRows()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row["userId"] == bobID {
			if _, ok := row["deviceId"]; ok {
				t.Fatalf("bob's row must not inherit alice's device: %v", row)
			}
		}
	}

	// Handshake gone stale (10 min): the peer is offline even though
	// the report itself is fresh.
	fresh := time.Now()
	s.setWGSessions(aliceID, "n1", []wgRichSession{{
		InboundID: "w1", PubKey: keyRow.PubKey, VirtualIP: "10.13.0.2",
		Endpoint: "203.0.113.7:51820", BytesIn: 2000, BytesOut: 4000,
		LastHandshake: fresh.Add(-10 * time.Minute), LastSeen: fresh,
	}}, fresh)
	rows, err = s.wgSessionRows()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row["userId"] == aliceID {
			t.Fatalf("stale-handshake row still served: %v", row)
		}
	}
}

// Over-quota removal rides the platform-wide status machinery: a
// user flipped to "limited" by enforceLimits drops out of
// inboundUsers, so the WireGuard spec loses her peer; restoring the
// quota brings the peer back on the next build. No WG-specific
// quota code exists — this test pins that the shared path covers
// WireGuard peers.
func TestWGOverQuotaPeerRemovedAndRestored(t *testing.T) {
	s, _, aliceID, _, _ := wgFixture(t, []string{model.VPNWireGuardFeature})
	keyRow, _, _ := wgKeyFor(t, s, aliceID, "")
	hasPeer := func() bool {
		in := specInbound(t, s, "w1")
		if in == nil {
			return false
		}
		for _, u := range in.Users {
			if u.ID == aliceID && u.WGPubKey == keyRow.PubKey {
				return true
			}
		}
		return false
	}
	if !hasPeer() {
		t.Fatal("alice's peer missing from the spec before the quota test")
	}
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", aliceID).
		Updates(map[string]any{"traffic_limit": 100, "used_up": 100}).Error; err != nil {
		t.Fatal(err)
	}
	s.enforceLimits()
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if u.Status != "limited" {
		t.Fatalf("status = %q, want limited after exceeding the quota", u.Status)
	}
	if hasPeer() {
		t.Fatal("over-quota user's WireGuard peer still in the spec")
	}
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", aliceID).
		Update("used_up", 0).Error; err != nil {
		t.Fatal(err)
	}
	s.enforceLimits()
	if err := s.st.DB.First(&u, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if u.Status != "active" {
		t.Fatalf("status = %q, want active after the quota is restored", u.Status)
	}
	if !hasPeer() {
		t.Fatal("restored user's WireGuard peer did not come back")
	}
}

// The two module pages partition the attributed TrafficDaily rows
// by core: WireGuard rows land only on /wireguard/traffic, and the
// OpenVPN page no longer absorbs them (batch 2 is where WireGuard
// rows start existing at all).
func TestWGTrafficHandlerScoping(t *testing.T) {
	s, _, aliceID, _, _ := wgFixture(t, []string{model.VPNWireGuardFeature})
	if err := s.st.DB.Create(&store.Inbound{
		ID: "o1", NodeID: "n1", Tag: "ovpn-jp", Core: model.CoreOpenVPN, Port: 1194, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoOpenVPN}),
		Security: store.NewJSON(model.SecuritySpec{}),
	}).Error; err != nil {
		t.Fatal(err)
	}
	today := time.Now().In(s.cfg.Location()).Format(dayLayout)
	rows := []store.TrafficDaily{
		{UserID: aliceID, NodeID: "n1", Day: today, InboundID: "w1", Up: 100, Down: 50},
		{UserID: aliceID, NodeID: "n1", Day: today, InboundID: "o1", Up: 30, Down: 20},
		{UserID: aliceID, NodeID: "n1", Day: today, InboundID: "", Up: 999, Down: 999}, // unattributed: neither page
	}
	if err := s.st.DB.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	call := func(path string, h func(*gin.Context)) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", path+"?days=30", nil)
		h(c)
		if w.Code != 200 {
			t.Fatalf("GET %s = %d: %s", path, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	sumDaily := func(out map[string]any) (up, down float64) {
		for _, d := range out["daily"].([]any) {
			m := d.(map[string]any)
			up += m["up"].(float64)
			down += m["down"].(float64)
		}
		return
	}
	wg := call("/wireguard/traffic", s.wgTrafficHandler)
	if up, down := sumDaily(wg); up != 100 || down != 50 {
		t.Fatalf("wireguard daily = %v/%v, want 100/50 (WG rows only)", up, down)
	}
	if ins := wg["inbounds"].([]any); len(ins) != 1 || ins[0].(map[string]any)["inboundId"] != "w1" {
		t.Fatalf("wireguard inbounds = %v, want only w1", ins)
	}
	ov := call("/openvpn/traffic", s.ovpnTrafficHandler)
	if up, down := sumDaily(ov); up != 30 || down != 20 {
		t.Fatalf("openvpn daily = %v/%v, want 30/20 (WG rows carved out)", up, down)
	}
	if ins := ov["inbounds"].([]any); len(ins) != 1 || ins[0].(map[string]any)["inboundId"] != "o1" {
		t.Fatalf("openvpn inbounds = %v, want only o1", ins)
	}
}
