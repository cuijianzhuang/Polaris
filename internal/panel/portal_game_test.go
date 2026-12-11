package panel

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Batch 3 fixtures: the batch 2 node / inbound layout plus three
// portal members — alice (traffic entitlement), bob (none) and carol
// (time entitlement).
func portalGameUsers(t *testing.T, s *Server) (alice, bob, carol *store.User) {
	t.Helper()
	alice = &store.User{ID: "pg-alice", Username: "pg-alice", Email: "pg-alice@example.com",
		UUID: "uuid-pg-alice", Password: "pw-a", SubToken: "subtok-pg-alice-000001",
		GameToken: "gametok-pg-alice-0000001", GameSource: "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameDevices: 2,
			GameServices: store.NewJSON([]string{"pubg-krjp"}), GameTraffic: 200 << 30}}
	bob = &store.User{ID: "pg-bob", Username: "pg-bob", Email: "pg-bob@example.com",
		UUID: "uuid-pg-bob", Password: "pw-b", SubToken: "subtok-pg-bob-000000001",
		GameToken: "gametok-pg-bob-000000001"}
	carol = &store.User{ID: "pg-carol", Username: "pg-carol", Email: "pg-carol@example.com",
		UUID: "uuid-pg-carol", Password: "pw-c", SubToken: "subtok-pg-carol-0000001",
		GameToken: "gametok-pg-carol-00000001", GameSource: "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "time", GameDevices: 1,
			GameTimeLimitSec: 100 * 3600}}
	for _, u := range []*store.User{alice, bob, carol} {
		mkGameUser(t, s, u)
	}
	return alice, bob, carol
}

func portalGameClient(t *testing.T, base string, s *Server, u *store.User) *portalClient {
	t.Helper()
	tok, err := s.issuePortalMailToken(u)
	if err != nil {
		t.Fatal(err)
	}
	b := newShopClient(t, base) // does not follow redirects: statuses stay observable
	b.setCookie(portalCookie, tok)
	return b
}

func portalGameFixture(t *testing.T) (*Server, string, *store.User, *store.User, *store.User) {
	t.Helper()
	s, srv, _ := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	gameBatch2Fixture(t, s)
	alice, bob, carol := portalGameUsers(t, s)
	return s, srv.URL, alice, bob, carol
}

// The visibility rule decided for batch 3: master switch off hides
// the section for everyone (D9); switch on shows it to entitled
// users always and to unentitled users once a game node is live —
// the latter get the read-only explanation state, never config
// material.
func TestPortalGameVisibility(t *testing.T) {
	s, base, alice, bob, _ := portalGameFixture(t)
	aliceC := portalGameClient(t, base, s, alice)
	bobC := portalGameClient(t, base, s, bob)

	// Switch off (the default): even an entitled user has no section,
	// neither the page nor the nav entry on other section pages.
	if code, _ := aliceC.req("GET", "/u/game", nil, false); code != http.StatusFound {
		t.Fatalf("switch off: entitled user got %d, want redirect", code)
	}
	if _, body := aliceC.req("GET", "/u/shares", nil, false); strings.Contains(body, "游戏加速") {
		t.Fatal("switch off: nav entry leaked onto another section page")
	}

	// Switch on, no game nodes yet: entitled users see the section,
	// unentitled users still do not.
	s.st.SetSetting("game_accel_enabled", "true")
	if code, body := aliceC.req("GET", "/u/game", nil, false); code != http.StatusOK || !strings.Contains(body, "流量套餐") {
		t.Fatalf("entitled without nodes: %d", code)
	}
	if code, _ := bobC.req("GET", "/u/game", nil, false); code != http.StatusFound {
		t.Fatalf("unentitled without nodes: got %d, want redirect", code)
	}

	// A live game node appears: the unentitled user now sees the
	// read-only explanation state — and none of alice's config
	// material (session isolation).
	enableGameRole(t, s, "pubg-krjp")
	code, body := bobC.req("GET", "/u/game", nil, false)
	if code != http.StatusOK || !strings.Contains(body, "未开通游戏加速") {
		t.Fatalf("read-only state: %d", code)
	}
	if strings.Contains(body, alice.GameToken) || strings.Contains(body, "/sub/game/") || strings.Contains(body, "重置游戏令牌") {
		t.Fatal("read-only state leaks config material or controls")
	}
	if _, body := bobC.req("GET", "/u/shares", nil, false); !strings.Contains(body, "游戏加速") {
		t.Fatal("nav entry missing on another section page")
	}

	// Signed out: the page is a redirect, never content.
	anon := newShopClient(t, base)
	if code, _ := anon.req("GET", "/u/game", nil, false); code != http.StatusFound {
		t.Fatalf("anonymous: got %d, want redirect", code)
	}
}

// The entitled views: traffic renders quota in bytes with a live
// config (link, QR, import link, reachable node), time renders its
// quota in hours with the normal remaining-time display (batch 4:
// session metering is live, the "not open yet" copy is gone).
func TestPortalGameEntitledPages(t *testing.T) {
	s, base, alice, _, carol := portalGameFixture(t)
	enableGameRole(t, s, "pubg-krjp")

	aliceC := portalGameClient(t, base, s, alice)
	code, body := aliceC.req("GET", "/u/game", nil, false)
	if code != http.StatusOK {
		t.Fatalf("alice: %d", code)
	}
	for _, want := range []string{
		"流量套餐", "200.00 GB", "计量功能尚未开放",
		"/sub/game/" + alice.GameToken, "data:image/png;base64,",
		"sing-box://import-remote-profile",
		"tokyo", "IPLC 专线", "PUBG · KR/JP 服",
		"已导入的游戏配置会失效",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("alice page missing %q", want)
		}
	}
	// No probe data exists in this fixture: the latency figure must
	// be omitted, not invented.
	if strings.Contains(body, "探测延迟") {
		t.Fatal("latency shown without probe data")
	}
	// Isolation: carol's token never appears on alice's page.
	if strings.Contains(body, carol.GameToken) {
		t.Fatal("another user's game token leaked into the page")
	}

	carolC := portalGameClient(t, base, s, carol)
	code, body = carolC.req("GET", "/u/game", nil, false)
	if code != http.StatusOK {
		t.Fatalf("carol: %d", code)
	}
	for _, want := range []string{"计时套餐", "100 小时", "计时计量已开放", "连接时长"} {
		if !strings.Contains(body, want) {
			t.Fatalf("carol page missing %q", want)
		}
	}
	if strings.Contains(body, "尚未开放") {
		t.Fatal("carol page still carries a not-open-yet note")
	}
}

// Resetting from the portal rotates the caller's own game token and
// credential version: the old token stops resolving at once, the new
// one serves, and nobody else's rows move.
func TestPortalGameResetToken(t *testing.T) {
	s, base, alice, bob, _ := portalGameFixture(t)
	enableGameRole(t, s, "pubg-krjp")
	aliceC := portalGameClient(t, base, s, alice)
	bobC := portalGameClient(t, base, s, bob)

	if code, _ := bobC.req("POST", "/u/game/reset-token", map[string]any{}, true); code != http.StatusBadRequest {
		t.Fatalf("unentitled reset: got %d, want 400", code)
	}
	oldToken, oldSub := alice.GameToken, alice.SubToken
	if code, _ := aliceC.req("POST", "/u/game/reset-token", map[string]any{}, true); code != http.StatusOK {
		t.Fatalf("reset: got %d", code)
	}
	got := loadUser(t, s, alice.ID)
	if got.GameToken == oldToken || got.GameToken == "" {
		t.Fatal("game token did not rotate")
	}
	if got.GameCredentialVersion != alice.GameCredentialVersion+1 {
		t.Fatalf("credential version %d, want %d", got.GameCredentialVersion, alice.GameCredentialVersion+1)
	}
	if got.SubToken != oldSub {
		t.Fatal("subscription token moved with the game reset")
	}
	if code, _, _ := getGameConfig(t, base, oldToken, ""); code != http.StatusNotFound {
		t.Fatalf("old game token still resolves: %d", code)
	}
	if code, _, _ := getGameConfig(t, base, got.GameToken, ""); code != http.StatusOK {
		t.Fatalf("new game token does not resolve: %d", code)
	}
	other := loadUser(t, s, bob.ID)
	if other.GameToken != bob.GameToken || other.GameCredentialVersion != bob.GameCredentialVersion {
		t.Fatal("another user's game credentials moved")
	}
}
