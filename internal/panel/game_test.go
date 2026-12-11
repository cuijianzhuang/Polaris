package panel

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// applyPlanTx runs applyPlan in a transaction, the way its callers do.
func applyPlanTx(t *testing.T, s *Server, u *store.User, p *store.Group, renew bool, now time.Time) {
	t.Helper()
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		_, err := applyPlan(tx, u, p, renew, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func gamePlan(id, mode string) *store.Group {
	p := &store.Group{ID: id, Name: id, Plan: true, Days: 30, TrafficLimit: 100 << 30}
	switch mode {
	case "traffic":
		p.GameEntitlement = store.GameEntitlement{GameBillingMode: "traffic", GameDevices: 2,
			GameServices: store.NewJSON([]string{"pubg-krjp"}), GameTraffic: 200 << 30}
	case "time":
		p.GameEntitlement = store.GameEntitlement{GameBillingMode: "time", GameDevices: 1,
			GameTimeLimitSec: 100 * 3600}
	}
	return p
}

func mkGameUser(t *testing.T, s *Server, u *store.User) {
	t.Helper()
	if u.Status == "" {
		u.Status = "active"
	}
	if u.ResetPolicy == "" {
		u.ResetPolicy = "none"
	}
	if err := s.st.DB.Create(u).Error; err != nil {
		t.Fatal(err)
	}
}

// Applying a plan copies its game entitlement whole (both billing
// modes), stamps the source and writes the game expiry from the plan's
// validity.
func TestGamePlanApplyCopiesEntitlement(t *testing.T) {
	s := newTestServer(t)
	now := time.Now().UTC()
	for _, mode := range []string{"traffic", "time"} {
		p := gamePlan("plan-"+mode, mode)
		if err := s.st.DB.Create(p).Error; err != nil {
			t.Fatal(err)
		}
		u := &store.User{ID: "u-" + mode, Username: "u-" + mode, UUID: "uuid-" + mode, SubToken: "tok-" + mode}
		mkGameUser(t, s, u)
		applyPlanTx(t, s, u, p, false, now)
		got := loadUser(t, s, u.ID)
		ge, pe := got.GameEntitlement, p.GameEntitlement
		if ge.GameBillingMode != pe.GameBillingMode || ge.GameDevices != pe.GameDevices ||
			ge.GameTraffic != pe.GameTraffic || ge.GameTimeLimitSec != pe.GameTimeLimitSec ||
			ge.GameUnlimited != pe.GameUnlimited || len(ge.GameServices.V) != len(pe.GameServices.V) {
			t.Fatalf("%s: entitlement %+v, want %+v", mode, ge, pe)
		}
		if got.GameSource != "plan" {
			t.Fatalf("%s: source %q", mode, got.GameSource)
		}
		wantExp := now.AddDate(0, 0, 30)
		if got.GameExpireAt == nil || got.GameExpireAt.Sub(wantExp) > time.Second || wantExp.Sub(*got.GameExpireAt) > time.Second {
			t.Fatalf("%s: game expiry %v, want ~%v", mode, got.GameExpireAt, wantExp)
		}
		if got.GameResetDay != 0 {
			t.Fatalf("%s: reset day %d, want 0 (plan-managed)", mode, got.GameResetDay)
		}
	}
}

// The independent reset judgment (D4): renewals and switches of the
// main account must not decide the game quota's fate — the game
// entitlement's own state does.
func TestGamePlanResetJudgment(t *testing.T) {
	s := newTestServer(t)
	now := time.Now().UTC()
	p := gamePlan("plan-t", "traffic")
	other := gamePlan("plan-o", "traffic")
	other.GameTraffic = 300 << 30
	for _, pl := range []*store.Group{p, other} {
		if err := s.st.DB.Create(pl).Error; err != nil {
			t.Fatal(err)
		}
	}
	exp := now.AddDate(0, 0, 10)
	base := func(id string) *store.User {
		return &store.User{ID: id, Username: id, UUID: "uuid-" + id, SubToken: "tok-" + id,
			PlanID: p.ID, TrafficLimit: 100 << 30, UsedUp: 5, ExpireAt: &exp,
			GameEntitlement: p.GameEntitlement, GameSource: "plan", GameExpireAt: &exp}
	}

	// Renewal with game quota left: usage and the period survive, the
	// game expiry extends with the account's.
	u := base("keep")
	u.GameUsed = 100
	mkGameUser(t, s, u)
	applyPlanTx(t, s, u, p, true, now)
	got := loadUser(t, s, "keep")
	if got.GameUsed != 100 {
		t.Fatalf("renewal cleared an unexhausted game quota: %d", got.GameUsed)
	}
	if want := now.AddDate(0, 0, 40); got.GameExpireAt == nil || got.GameExpireAt.Sub(want) > time.Second {
		t.Fatalf("game expiry %v, want ~%v (extended)", got.GameExpireAt, want)
	}

	// The regression case: the account is active with traffic to
	// spare, but the game quota is exhausted — renewing the same plan
	// must restore the game quota even though the main reset judgment
	// keeps everything.
	u = base("exhausted")
	u.GameUsed = p.GameTraffic
	u.GameCapped = true
	u.GameExhaustedAt = &now
	mkGameUser(t, s, u)
	applyPlanTx(t, s, u, p, true, now)
	got = loadUser(t, s, "exhausted")
	if got.GameUsed != 0 || got.GameCapped || got.GameExhaustedAt != nil {
		t.Fatalf("renewal did not restore the exhausted game quota: used %d capped %v exhaustedAt %v",
			got.GameUsed, got.GameCapped, got.GameExhaustedAt)
	}
	if got.UsedUp != 5 {
		t.Fatalf("the account's own traffic was touched: %d", got.UsedUp)
	}

	// Same for the time pool.
	u = base("timeup")
	u.GameEntitlement = gamePlan("plan-x", "time").GameEntitlement
	u.GameTimeUsedSec = u.GameTimeLimitSec
	mkGameUser(t, s, u)
	applyPlanTx(t, s, u, p, true, now)
	if got = loadUser(t, s, "timeup"); got.GameTimeUsedSec != 0 {
		t.Fatalf("renewal did not restore the exhausted time pool: %d", got.GameTimeUsedSec)
	}

	// Switching plans starts a fresh game period even mid-quota.
	u = base("switch")
	u.GameUsed = 100
	mkGameUser(t, s, u)
	applyPlanTx(t, s, u, other, false, now)
	got = loadUser(t, s, "switch")
	if got.GameUsed != 0 || got.GameTraffic != other.GameTraffic {
		t.Fatalf("switch: used %d traffic %d", got.GameUsed, got.GameTraffic)
	}

	// A game-expired entitlement renews into a fresh period too.
	u = base("gameexpired")
	past := now.AddDate(0, 0, -1)
	u.GameExpireAt = &past
	u.GameUsed = 100
	mkGameUser(t, s, u)
	applyPlanTx(t, s, u, p, true, now)
	if got = loadUser(t, s, "gameexpired"); got.GameUsed != 0 {
		t.Fatalf("game-expired renewal kept usage: %d", got.GameUsed)
	}
}

// A plan application that replaces a direct game grant writes an audit
// row; the grant itself follows the forwarding grant's convert rule.
func TestGameGrantAndOverwriteAudit(t *testing.T) {
	s := newTestServer(t)
	now := time.Now().UTC()
	p := gamePlan("plan-g", "traffic")
	if err := s.st.DB.Create(p).Error; err != nil {
		t.Fatal(err)
	}
	u := &store.User{ID: "g1", Username: "g1", UUID: "uuid-g1", SubToken: "tok-g1",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "time", GameTimeLimitSec: 3600},
		GameSource:      "grant", GameResetDay: 9}
	mkGameUser(t, s, u)
	applyPlanTx(t, s, u, p, false, now)
	var audits []store.AuditLog
	s.st.DB.Where("action = ?", "game.grant_overwritten_by_plan").Find(&audits)
	if len(audits) != 1 || audits[0].Target != "g1" {
		t.Fatalf("overwrite audits: %+v", audits)
	}
	got := loadUser(t, s, "g1")
	if got.GameSource != "plan" || got.GameResetDay != 0 || got.GameBillingMode != "traffic" {
		t.Fatalf("after overwrite: %+v source %q resetDay %d", got.GameEntitlement, got.GameSource, got.GameResetDay)
	}

	// Grant validation and the convert rule, exercised directly.
	traffic := int64(1000)
	usr := &store.User{GameEntitlement: p.GameEntitlement, GameSource: "plan"}
	if _, err := applyGameGrant(usr, &userGameReq{Traffic: &traffic}); err == nil {
		t.Fatal("grant over a plan-managed entitlement without convert was accepted")
	}
	if _, err := applyGameGrant(usr, &userGameReq{Traffic: &traffic, Convert: true}); err != nil {
		t.Fatal(err)
	}
	if usr.GameSource != "grant" || usr.GameTraffic != 1000 {
		t.Fatalf("converted grant: source %q traffic %d", usr.GameSource, usr.GameTraffic)
	}
	zero := int64(0)
	if _, err := applyGameGrant(usr, &userGameReq{Traffic: &zero}); err == nil {
		t.Fatal("traffic mode with no quota and no unlimited flag was accepted")
	}
	bad := "sideways"
	if _, err := applyGameGrant(usr, &userGameReq{BillingMode: &bad}); err == nil {
		t.Fatal("unknown billing mode was accepted")
	}
	day := 29
	if _, err := applyGameGrant(usr, &userGameReq{ResetDay: &day}); err == nil {
		t.Fatal("reset day 29 was accepted")
	}
	// Revoking (empty mode) clears the source with the entitlement.
	empty := ""
	if _, err := applyGameGrant(usr, &userGameReq{BillingMode: &empty}); err != nil {
		t.Fatal(err)
	}
	if usr.GameSource != "" {
		t.Fatalf("revoked grant kept source %q", usr.GameSource)
	}

	// A grant that raises the quota past the usage lifts the capped
	// marker but keeps the counters.
	usr2 := &store.User{GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameTraffic: 100},
		GameSource: "grant", GameUsed: 100, GameCapped: true, GameExhaustedAt: &now}
	bigger := int64(200)
	if _, err := applyGameGrant(usr2, &userGameReq{Traffic: &bigger}); err != nil {
		t.Fatal(err)
	}
	if usr2.GameCapped || usr2.GameExhaustedAt != nil || usr2.GameUsed != 100 {
		t.Fatalf("grant adjustment: capped %v exhaustedAt %v used %d", usr2.GameCapped, usr2.GameExhaustedAt, usr2.GameUsed)
	}
}

// The plan API carries the game fields end to end (D4 names), rejects
// a quota-less traffic plan, and the user API applies a grant group.
func TestGamePlanAndGrantAPI(t *testing.T) {
	s, _, c := newAdminClient(t)
	if code, out := c.do("POST", "/plans", map[string]any{"name": "游戏坏", "game_billing_mode": "traffic"}); code != 400 {
		t.Fatalf("quota-less traffic plan: %d %v", code, out)
	}
	code, out := c.do("POST", "/plans", map[string]any{"name": "游戏版", "days": 30,
		"game_billing_mode": "traffic", "game_traffic": 200 << 30, "game_devices": 2,
		"game_services": []string{"pubg-krjp"}})
	if code != 200 {
		t.Fatalf("create plan: %d %v", code, out)
	}
	if out["game_billing_mode"] != "traffic" || out["game_traffic"] != float64(200<<30) {
		t.Fatalf("plan game fields: %v %v", out["game_billing_mode"], out["game_traffic"])
	}
	code, out = c.do("POST", "/users", map[string]any{"username": "gamer"})
	if code != 201 {
		t.Fatalf("create user: %d %v", code, out)
	}
	uid := out["id"].(string)
	var u store.User
	s.st.DB.First(&u, "id = ?", uid)
	if u.GameToken == "" {
		t.Fatal("a new user has no game token")
	}
	code, out = c.do("PUT", "/users/"+uid, map[string]any{"username": "gamer",
		"game": map[string]any{"billingMode": "time", "timeLimitSec": 7200, "devices": 1}})
	if code != 200 {
		t.Fatalf("grant: %d %v", code, out)
	}
	if out["game_source"] != "grant" || out["game_billing_mode"] != "time" || out["game_time_limit_sec"] != float64(7200) {
		t.Fatalf("grant result: source %v mode %v limit %v", out["game_source"], out["game_billing_mode"], out["game_time_limit_sec"])
	}
	var audits []store.AuditLog
	s.st.DB.Where("action = ?", "game.grant_update").Find(&audits)
	if len(audits) != 1 {
		t.Fatalf("grant audits: %d", len(audits))
	}
	// The master switch defaults off and is editable as a setting.
	if s.gameAccelEnabled() {
		t.Fatal("game_accel_enabled defaulted on")
	}
	if code, out := c.do("PUT", "/settings", map[string]any{"game_accel_enabled": "true"}); code != 200 {
		t.Fatalf("settings: %d %v", code, out)
	}
	if !s.gameAccelEnabled() {
		t.Fatal("game_accel_enabled did not turn on")
	}
}

// Resetting the game token rotates the token and the credential
// version; resetting the main credentials rotates the version too
// (D3) — in both cases the previously derived password stops matching.
func TestGameTokenResetsRotateCredential(t *testing.T) {
	s, _, c := newAdminClient(t)
	code, out := c.do("POST", "/users", map[string]any{"username": "tokuser"})
	if code != 201 {
		t.Fatalf("create user: %d %v", code, out)
	}
	uid := out["id"].(string)
	load := func() store.User {
		var u store.User
		s.st.DB.First(&u, "id = ?", uid)
		return u
	}
	u := load()
	if u.GameCredentialVersion != 0 {
		t.Fatalf("version %d, want 0", u.GameCredentialVersion)
	}
	pw0 := gameCredential(s.cfg.SecretKey, uid, u.GameCredentialVersion)
	if gameCredential(s.cfg.SecretKey, uid, 0) != pw0 {
		t.Fatal("derivation is not deterministic")
	}
	code, out = c.do("POST", "/users/"+uid+"/reset-game-token", nil)
	if code != 200 {
		t.Fatalf("reset game token: %d %v", code, out)
	}
	u = load()
	if u.GameToken == "" || u.GameCredentialVersion != 1 {
		t.Fatalf("after game reset: token set %v version %d", u.GameToken != "", u.GameCredentialVersion)
	}
	if gameCredential(s.cfg.SecretKey, uid, u.GameCredentialVersion) == pw0 {
		t.Fatal("derived password survived the game token reset")
	}
	tok := u.GameToken
	code, _ = c.do("POST", "/users/"+uid+"/reset-token", nil)
	if code != 200 {
		t.Fatalf("reset token: %d", code)
	}
	u = load()
	if u.GameCredentialVersion != 2 {
		t.Fatalf("main credential reset: version %d, want 2", u.GameCredentialVersion)
	}
	if u.GameToken != tok {
		t.Fatal("main credential reset changed the game token")
	}
	if gameCredential(s.cfg.SecretKey, uid, u.GameCredentialVersion) == gameCredential(s.cfg.SecretKey, uid, 1) {
		t.Fatal("derived password survived the main credential reset")
	}
}

// The admin usage reset clears both pools and the exhaustion markers.
func TestGameUsageResetEndpoint(t *testing.T) {
	s, _, c := newAdminClient(t)
	code, out := c.do("POST", "/users", map[string]any{"username": "resetme"})
	if code != 201 {
		t.Fatalf("create user: %d %v", code, out)
	}
	uid := out["id"].(string)
	now := time.Now().UTC()
	s.st.DB.Model(&store.User{}).Where("id = ?", uid).Updates(map[string]any{
		"game_used": 500, "game_time_used_sec": 600, "game_capped": true, "game_exhausted_at": now})
	if code, out := c.do("POST", "/users/"+uid+"/reset-game-usage", nil); code != 204 {
		t.Fatalf("reset usage: %d %v", code, out)
	}
	var u store.User
	s.st.DB.First(&u, "id = ?", uid)
	if u.GameUsed != 0 || u.GameTimeUsedSec != 0 || u.GameCapped || u.GameExhaustedAt != nil || u.GameLastResetAt == nil {
		t.Fatalf("after reset: %+v", u)
	}
}

// Periodic resets (D4): the game quota follows the account cycle by
// default and cycles on its own day when GameResetDay > 0 — the two
// paths never clear it twice, and neither touches the other's counters.
func TestGamePeriodicReset(t *testing.T) {
	s := newTestServer(t)
	now := time.Now()
	yesterday := now.AddDate(0, 0, -1)
	mk := func(u *store.User) {
		t.Helper()
		if err := s.st.DB.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	// No account reset policy: the game quota still cycles on its day.
	mk(&store.User{ID: "a", Username: "ann", UUID: "a", Password: "p", Status: "active", SubToken: "ann-token-00000000000",
		ResetPolicy: "none", UsedUp: 111,
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameTraffic: 1000}, GameSource: "grant",
		GameUsed: 500, GameTimeUsedSec: 60, GameCapped: true, GameResetDay: now.Day(), GameLastResetAt: &yesterday})
	// Account reset due, game day not due (just stamped): the account
	// path must leave the game counters alone.
	mk(&store.User{ID: "b", Username: "ben", UUID: "b", Password: "p", Status: "active", SubToken: "ben-token-00000000000",
		ResetPolicy: "monthly", ResetDay: now.Day(), LastResetAt: &yesterday, UsedUp: 999,
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameTraffic: 1000}, GameSource: "grant",
		GameUsed: 333, GameResetDay: now.Day(), GameLastResetAt: &now})
	// Following the account cycle (game reset day 0): cleared with it.
	mk(&store.User{ID: "c", Username: "cat", UUID: "c", Password: "p", Status: "active", SubToken: "cat-token-00000000000",
		ResetPolicy: "monthly", ResetDay: now.Day(), LastResetAt: &yesterday, UsedUp: 888,
		GameEntitlement: store.GameEntitlement{GameBillingMode: "time", GameTimeLimitSec: 3600}, GameSource: "plan",
		GameTimeUsedSec: 444})
	s.resetTrafficCycles()
	a := loadUser(t, s, "a")
	if a.GameUsed != 0 || a.GameTimeUsedSec != 0 || a.GameCapped || a.GameExhaustedAt != nil || a.UsedUp != 111 {
		t.Fatalf("independent game reset: %+v", a)
	}
	b := loadUser(t, s, "b")
	if b.UsedUp != 0 || b.GameUsed != 333 {
		t.Fatalf("account reset cleared the independent game quota: proxy %d game %d", b.UsedUp, b.GameUsed)
	}
	cu := loadUser(t, s, "c")
	if cu.UsedUp != 0 || cu.GameTimeUsedSec != 0 {
		t.Fatalf("account-following game quota: proxy %d time %d", cu.UsedUp, cu.GameTimeUsedSec)
	}
	// The stamp holds: a second run does not clear a fresh period again.
	s.st.DB.Model(&store.User{}).Where("id = ?", "a").Update("game_used", 7)
	s.resetTrafficCycles()
	if a = loadUser(t, s, "a"); a.GameUsed != 7 {
		t.Fatalf("second run cleared again: %d", a.GameUsed)
	}
}
