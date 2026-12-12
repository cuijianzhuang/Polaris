package panel

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Regression for the live 404: an entitled user's game token was
// only ever created by an explicit reset, so a user granted game
// access (or sold a game plan) who had never reset saw a portal
// config link ending in "/sub/game/" — no token, a 404 on fetch.
// The token must be born on first need instead.

func TestEnsureGameTokenIdempotent(t *testing.T) {
	s := newTestServer(t)
	u := &store.User{ID: "tk-u1", Username: "tk-u1", Status: "active"}
	mkGameUser(t, s, u)
	if err := s.ensureGameToken(u); err != nil {
		t.Fatal(err)
	}
	if len(u.GameToken) < 16 {
		t.Fatalf("token not issued: %q", u.GameToken)
	}
	var row store.User
	if err := s.st.DB.First(&row, "id = ?", u.ID).Error; err != nil || row.GameToken != u.GameToken {
		t.Fatalf("token not persisted: %q %v", row.GameToken, err)
	}
	first := u.GameToken
	if err := s.ensureGameToken(u); err != nil {
		t.Fatal(err)
	}
	if u.GameToken != first {
		t.Fatal("ensure rotated an existing token")
	}
}

func TestPortalGameFirstViewIssuesToken(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	s.st.SetSetting("game_accel_enabled", "true")
	gameBatch2Fixture(t, s)
	u := &store.User{ID: "tk-view", Username: "tk-view", Email: "tk-view@example.com",
		UUID: "uuid-tk-view", Password: "pw", SubToken: "subtok-tk-view-0000001",
		GameSource: "grant",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic", GameDevices: 2,
			GameServices: store.NewJSON([]string{"pubg-krjp"}), GameTraffic: 200 << 30}}
	mkGameUser(t, s, u)
	c := portalGameClient(t, srv.URL, s, u)
	code, body := c.req("GET", "/u/game", nil, false)
	if code != http.StatusOK {
		t.Fatalf("portal game page: %d", code)
	}
	var row store.User
	if err := s.st.DB.First(&row, "id = ?", u.ID).Error; err != nil {
		t.Fatal(err)
	}
	if len(row.GameToken) < 16 {
		t.Fatalf("first view did not issue a token: %q", row.GameToken)
	}
	if !strings.Contains(body, "/sub/game/"+row.GameToken) {
		t.Fatal("page does not carry the issued token in its config link")
	}
	// The issued link actually serves a config, not a 404.
	resp, err := http.Get(srv.URL + "/sub/game/" + row.GameToken)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("config fetch with issued token: %d", resp.StatusCode)
	}
	// A second view keeps the same token (no rotation on read).
	if _, body2 := c.req("GET", "/u/game", nil, false); !strings.Contains(body2, "/sub/game/"+row.GameToken) {
		t.Fatal("second view changed the token")
	}
}

func TestApplyPlanIssuesGameToken(t *testing.T) {
	s := newTestServer(t)
	u := &store.User{ID: "tk-plan", Username: "tk-plan", Status: "active"}
	mkGameUser(t, s, u)
	applyPlanTx(t, s, u, gamePlan("tk-plan-traffic", "traffic"), false, time.Now())
	var row store.User
	if err := s.st.DB.First(&row, "id = ?", u.ID).Error; err != nil {
		t.Fatal(err)
	}
	if len(row.GameToken) < 16 {
		t.Fatalf("plan application did not issue a token: %q", row.GameToken)
	}
}

func TestApplyGameGrantIssuesToken(t *testing.T) {
	u := &store.User{ID: "tk-grant", Username: "tk-grant", Status: "active"}
	mode, traffic := "traffic", int64(50<<30)
	if _, err := applyGameGrant(u, &userGameReq{BillingMode: &mode, Traffic: &traffic}); err != nil {
		t.Fatal(err)
	}
	if len(u.GameToken) < 16 {
		t.Fatalf("direct grant did not issue a token: %q", u.GameToken)
	}
	// Clearing the entitlement does not mint (or rotate) anything.
	u2 := &store.User{ID: "tk-grant2", Username: "tk-grant2", Status: "active", GameToken: "gametok-existing-000001"}
	empty := ""
	if _, err := applyGameGrant(u2, &userGameReq{BillingMode: &empty}); err != nil {
		t.Fatal(err)
	}
	if u2.GameToken != "gametok-existing-000001" {
		t.Fatal("grant edit touched an existing token")
	}
}
