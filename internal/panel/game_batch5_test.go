package panel

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Batch 5 (design game-acceleration D5): the traffic fold's #game
// branch. Game bytes land in the game ledger only — game_used plus
// GameTrafficDay — and never touch used_up / used_down or the
// ordinary traffic charts; the identity test runs before the share
// suffix path, and share folding is unchanged.

// The fold separation matrix in one settlement: a traffic user's
// game, main and share deltas, an unlimited user's game delta and a
// time-mode user's game delta (billed by sessions, never folded).
func TestGameTrafficFoldSeparateLedger(t *testing.T) {
	s := newTestServer(t)
	s.st.DB.Create(&store.Node{ID: "n1", Name: "n1", Status: "online"})
	mk := func(id string, ent store.GameEntitlement) {
		u := &store.User{ID: id, Username: id, UUID: "uuid-" + id, SubToken: "tok-" + id,
			GameSource: "grant", GameEntitlement: ent}
		mkGameUser(t, s, u)
	}
	mk("g-traf", store.GameEntitlement{GameBillingMode: "traffic", GameTraffic: 100000})
	mk("g-unlim", store.GameEntitlement{GameBillingMode: "traffic", GameUnlimited: true})
	mk("g-time", store.GameEntitlement{GameBillingMode: "time", GameTimeLimitSec: 3600})

	s.traffic.Add("n1", []model.TrafficDelta{
		{UserID: "g-traf#game", Up: 300, Down: 200},
		{UserID: "g-traf", Up: 50, Down: 50},
		{UserID: "g-traf#sh-x", Up: 10, Down: 5},
		{UserID: "g-unlim#game", Up: 700, Down: 300},
		{UserID: "g-time#game", Up: 999, Down: 999},
	})
	if err := s.settleTraffic(); err != nil {
		t.Fatal(err)
	}

	g := loadUser(t, s, "g-traf")
	if g.GameUsed != 500 {
		t.Fatalf("game_used %d, want 500 (game delta only)", g.GameUsed)
	}
	if g.UsedUp != 60 || g.UsedDown != 55 {
		t.Fatalf("main ledger up/down %d/%d, want 60/55 (own + share, no game bytes)", g.UsedUp, g.UsedDown)
	}
	if g.GameCapped {
		t.Fatal("capped below quota")
	}
	// The ordinary charts hold the main + share bytes and nothing else.
	var hUp, hDown, dUp, dDown int64
	var hourlies []store.TrafficHourly
	s.st.DB.Where("user_id = ?", "g-traf").Find(&hourlies)
	for _, h := range hourlies {
		hUp, hDown = hUp+h.Up, hDown+h.Down
	}
	var dailies []store.TrafficDaily
	s.st.DB.Where("user_id = ?", "g-traf").Find(&dailies)
	for _, d := range dailies {
		dUp, dDown = dUp+d.Up, dDown+d.Down
	}
	if hUp != 60 || hDown != 55 || dUp != 60 || dDown != 55 {
		t.Fatalf("charts hourly %d/%d daily %d/%d, want 60/55 throughout", hUp, hDown, dUp, dDown)
	}
	// The game day ledger holds exactly the game delta, on the
	// settlement day in server-local time.
	day := time.Now().In(s.cfg.Location()).Format("2006-01-02")
	var days []store.GameTrafficDay
	s.st.DB.Where("user_id = ?", "g-traf").Find(&days)
	if len(days) != 1 || days[0].Up != 300 || days[0].Down != 200 || days[0].NodeID != "n1" || days[0].Day != day {
		t.Fatalf("game days %+v, want one row 300/200 on n1 %s", days, day)
	}

	un := loadUser(t, s, "g-unlim")
	if un.GameUsed != 1000 || un.GameCapped {
		t.Fatalf("unlimited: used %d capped %v, want 1000 / false", un.GameUsed, un.GameCapped)
	}
	// The time-mode shadow's bytes went nowhere: not the game pool,
	// not the day ledger, and above all not the main account (the
	// suffix-order regression: #game must be tested before the
	// share-strip path can see the identity).
	tm := loadUser(t, s, "g-time")
	if tm.GameUsed != 0 || tm.UsedUp != 0 || tm.UsedDown != 0 {
		t.Fatalf("time user polluted: game %d main %d/%d, want all zero", tm.GameUsed, tm.UsedUp, tm.UsedDown)
	}
	var n int64
	s.st.DB.Model(&store.GameTrafficDay{}).Where("user_id = ?", "g-time").Count(&n)
	if n != 0 {
		t.Fatal("time user gained a game traffic day row")
	}
}

// Crossing the quota inside a fold caps the user in the same round:
// marker, exhaustion stamp, the shadow dropped from the next spec
// (stop, plan A), and later tail traffic still folds without moving
// the stamp.
func TestGameTrafficFoldCapStopsService(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	enableGameRole(t, s, "pubg-krjp")
	u := &store.User{ID: "cap1", Username: "cap1", UUID: "uuid-cap1", SubToken: "tok-cap1",
		GameToken: "gametok-cap1-00000000008", GameSource: "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameTraffic: 1000}}
	mkGameUser(t, s, u)
	if ids := specUserIDs(specInboundUsers(t, s, "g-in")); !slices.Contains(ids, "cap1#game") {
		t.Fatalf("shadow not served before the fold: %v", ids)
	}
	feed := func(up, down int64) {
		s.traffic.Add("n1", []model.TrafficDelta{{UserID: "cap1#game", Up: up, Down: down}})
		if err := s.settleTraffic(); err != nil {
			t.Fatal(err)
		}
	}
	feed(400, 200) // 600 < 1000
	got := loadUser(t, s, "cap1")
	if got.GameUsed != 600 || got.GameCapped || got.GameExhaustedAt != nil {
		t.Fatalf("below quota: used %d capped %v stamp %v", got.GameUsed, got.GameCapped, got.GameExhaustedAt)
	}
	feed(300, 200) // 1100 >= 1000: capped in this round
	got = loadUser(t, s, "cap1")
	if got.GameUsed != 1100 || !got.GameCapped || got.GameExhaustedAt == nil {
		t.Fatalf("crossing fold: used %d capped %v stamp %v", got.GameUsed, got.GameCapped, got.GameExhaustedAt)
	}
	stamp := *got.GameExhaustedAt
	// Both rounds accumulated into a single day row (the upsert).
	var days []store.GameTrafficDay
	s.st.DB.Where("user_id = ?", "cap1").Find(&days)
	if len(days) != 1 || days[0].Up != 700 || days[0].Down != 400 {
		t.Fatalf("game days %+v, want one accumulated row 700/400", days)
	}
	// Stop: the next spec round drops the shadow identity, and the
	// config endpoint gives the used-up reason.
	if ids := specUserIDs(specInboundUsers(t, s, "g-in")); slices.Contains(ids, "cap1#game") {
		t.Fatal("capped user still served by spec")
	}
	if _, _, reason := s.gameConfigFor(&got); reason != "游戏流量已用完，请联系管理员" {
		t.Fatalf("config reason %q", reason)
	}
	// Plan-A tail: connections already up keep reporting; the bytes
	// fold but the exhaustion stamp — set once, in the crossing
	// transaction — does not move.
	feed(50, 50)
	got = loadUser(t, s, "cap1")
	if got.GameUsed != 1200 || got.GameExhaustedAt == nil || !got.GameExhaustedAt.Equal(stamp) {
		t.Fatalf("tail fold: used %d stamp %v, want 1200 / %v", got.GameUsed, got.GameExhaustedAt, stamp)
	}
}

// The periodic reset (batch 1's independent game judgment, account
// cycle branch) clears the pool, the marker and the stamp, and the
// shadow identity returns on the next spec round.
func TestGameTrafficResetRestoresService(t *testing.T) {
	s := newTestServer(t)
	gameBatch2Fixture(t, s)
	enableGameRole(t, s, "pubg-krjp")
	exhausted := time.Now().UTC().Add(-time.Hour)
	u := &store.User{ID: "cap2", Username: "cap2", UUID: "uuid-cap2", SubToken: "tok-cap2",
		GameToken: "gametok-cap2-00000000009", GameSource: "grant", GameUsed: 1100,
		GameCapped: true, GameExhaustedAt: &exhausted,
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameTraffic: 1000}}
	mkGameUser(t, s, u)
	last := time.Now().AddDate(0, 0, -40)
	s.st.DB.Model(&store.User{}).Where("id = ?", "cap2").Updates(map[string]any{
		"reset_policy": "monthly", "reset_day": 1, "last_reset_at": last})
	if ids := specUserIDs(specInboundUsers(t, s, "g-in")); slices.Contains(ids, "cap2#game") {
		t.Fatal("capped user served before the reset")
	}
	s.resetTrafficCycles()
	got := loadUser(t, s, "cap2")
	if got.GameUsed != 0 || got.GameCapped || got.GameExhaustedAt != nil {
		t.Fatalf("after reset: used %d capped %v stamp %v, want cleared", got.GameUsed, got.GameCapped, got.GameExhaustedAt)
	}
	if ids := specUserIDs(specInboundUsers(t, s, "g-in")); !slices.Contains(ids, "cap2#game") {
		t.Fatal("shadow identity not restored after the reset")
	}
}

// Device scopes (D7): the game scope and the subscription scope
// share device rows but count separately. A game-only device takes
// no subscription slot and vice versa; a legacy row with neither
// stamp counts as a subscription device.
func TestGameDeviceScopes(t *testing.T) {
	s := newTestServer(t)
	u := &store.User{ID: "dev1", Username: "dev1", UUID: "uuid-dev1", SubToken: "tok-dev1", DeviceLimit: 1,
		GameSource:      "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameDevices: 1, GameTraffic: 1000}}
	mkGameUser(t, s, u)
	req := func(hwid string) *http.Request {
		r := httptest.NewRequest("GET", "/sub/game/x", nil)
		if hwid != "" {
			r.Header.Set("X-HWID", hwid)
		}
		return r
	}
	if !s.checkGameDevice(u, req("dev-A")) {
		t.Fatal("first game device refused")
	}
	if s.checkGameDevice(u, req("dev-B")) {
		t.Fatal("second game device admitted over the game cap")
	}
	if !s.checkGameDevice(u, req("dev-A")) {
		t.Fatal("known game device refused")
	}
	if !s.checkGameDevice(u, req("")) {
		t.Fatal("request without HWID refused")
	}
	// dev-B never fetched a game config, so the subscription scope
	// is still empty for it: it takes the subscription's only slot.
	if !s.checkDevice(u, req("dev-B")) {
		t.Fatal("first subscription device refused")
	}
	// The subscription scope is now full (dev-B); dev-A's game usage
	// reserved nothing there, so dev-A is refused as a *new*
	// subscription device, and dev-C is refused outright.
	if s.checkDevice(u, req("dev-A")) {
		t.Fatal("game-only device adopted over a full subscription scope")
	}
	if s.checkDevice(u, req("dev-C")) {
		t.Fatal("second subscription device admitted over the cap")
	}
	if s.checkGameDevice(u, req("dev-B")) {
		t.Fatal("subscription-only device admitted over the game cap")
	}
	// One row per device, stamped per scope.
	rows := map[string]store.UserDevice{}
	var devs []store.UserDevice
	s.st.DB.Where("user_id = ?", "dev1").Find(&devs)
	for _, d := range devs {
		rows[d.HWID] = d
	}
	if len(rows) != 2 {
		t.Fatalf("device rows %v, want dev-A and dev-B only", rows)
	}
	if a := rows["dev-A"]; a.GameLastSeen == nil || a.SubLastSeen != nil {
		t.Fatalf("dev-A stamps game %v sub %v, want game only", a.GameLastSeen, a.SubLastSeen)
	}
	if b := rows["dev-B"]; b.SubLastSeen == nil || b.GameLastSeen != nil {
		t.Fatalf("dev-B stamps sub %v game %v, want sub only", b.SubLastSeen, b.GameLastSeen)
	}
	// A legacy row (neither stamp, as written before scoped counting)
	// is a known subscription device without any counting drama.
	now := time.Now().UTC()
	s.st.DB.Create(&store.UserDevice{ID: "legacy1", UserID: "dev1", HWID: "dev-old", FirstSeen: now, LastSeen: now})
	if !s.checkDevice(u, req("dev-old")) {
		t.Fatal("legacy device refused by the subscription check")
	}
}

// Endpoint level: a served fetch registers the device in the game
// scope; the next unknown device gets the device-limit reason
// placeholder; a request without an HWID is served regardless.
func TestGameSubscriptionDeviceLimit(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	gameBatch2Fixture(t, s)
	enableGameRole(t, s, "pubg-krjp")
	u := &store.User{ID: "u-dev", Username: "u-dev", UUID: "uuid-u-dev", SubToken: "subtok-dev-00000000007",
		GameToken: "gametok-dev-00000000007", GameSource: "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameDevices: 1, GameTraffic: 200 << 30}}
	mkGameUser(t, s, u)

	fetch := func(hwid string) (int, string) {
		req, err := http.NewRequest("GET", srv.URL+"/sub/game/"+u.GameToken, nil)
		if err != nil {
			t.Fatal(err)
		}
		if hwid != "" {
			req.Header.Set("X-HWID", hwid)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if code, raw := fetch("dev-A"); code != 200 || !strings.Contains(raw, "tokyo") || strings.Contains(raw, "设备数已达上限") {
		t.Fatalf("first device: %d %s", code, raw)
	}
	if code, raw := fetch("dev-B"); code != 200 || !strings.Contains(raw, "设备数已达上限（1 台）") {
		t.Fatalf("over-cap device: %d %s", code, raw)
	}
	if code, raw := fetch(""); code != 200 || !strings.Contains(raw, "tokyo") {
		t.Fatalf("no HWID: %d %s", code, raw)
	}
	if code, raw := fetch("dev-A"); code != 200 || !strings.Contains(raw, "tokyo") {
		t.Fatalf("known device again: %d %s", code, raw)
	}
	var devs []store.UserDevice
	s.st.DB.Where("user_id = ?", "u-dev").Find(&devs)
	if len(devs) != 1 || devs[0].HWID != "dev-A" || devs[0].GameLastSeen == nil || devs[0].SubLastSeen != nil {
		t.Fatalf("device rows %+v, want one game-scoped dev-A row", devs)
	}
}

// The portal traffic view renders the folded usage (batch 3's
// "metering not open yet" copy is gone for traffic mode): used and
// remaining come from the game ledger the fold maintains.
func TestGameTrafficPortalShowsRealUsage(t *testing.T) {
	s, base, alice, _, _ := portalGameFixture(t)
	enableGameRole(t, s, "pubg-krjp")
	s.traffic.Add("n1", []model.TrafficDelta{{UserID: "pg-alice#game", Up: 3 << 30, Down: 0}})
	if err := s.settleTraffic(); err != nil {
		t.Fatal(err)
	}
	aliceC := portalGameClient(t, base, s, alice)
	code, body := aliceC.req("GET", "/u/game", nil, false)
	if code != http.StatusOK {
		t.Fatalf("portal game page: %d", code)
	}
	for _, want := range []string{"流量计量已开放", "3.00 GB", "197.00 GB"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page missing %q", want)
		}
	}
	if strings.Contains(body, "尚未开放") {
		t.Fatal("page still carries a not-open-yet note")
	}
}
