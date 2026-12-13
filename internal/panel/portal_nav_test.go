package panel

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// The overview (/u) must show the same sidebar feature entries as the
// section pages: it renders through sub.RenderPage, which used to
// never receive the feature URLs that renderPortalSection sets.
func TestPortalOverviewSidebarFeatureEntries(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	s.st.SetSetting("game_accel_enabled", "true")
	u := store.User{ID: "nav-kim", Username: "nav-kim", Email: "nav-kim@example.com", SubToken: "nav-kim-sub-token",
		UUID: "nav-kim-uuid", Password: "pw", Status: "active",
		GameEntitlement: store.GameEntitlement{GameBillingMode: "traffic"}}
	if err := s.st.DB.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	token, err := s.issuePortalMailToken(&u)
	if err != nil {
		t.Fatal(err)
	}
	p := portalCookieClient(t, srv.URL, token)

	aside := func(body string) string {
		i, j := strings.Index(body, "<aside"), strings.Index(body, "</aside>")
		if i < 0 || j < i {
			t.Fatalf("no sidebar in /u page")
		}
		return body[i:j]
	}
	code, body := p.req("GET", "/u", nil, false)
	if code != http.StatusOK {
		t.Fatalf("GET /u: %d", code)
	}
	nav := aside(body)
	for _, want := range []string{`href="/u/my-nodes-page"`, "我的节点", `href="/u/shares"`, "分享订阅", `href="/u/game"`, "游戏加速"} {
		if !strings.Contains(nav, want) {
			t.Errorf("overview sidebar missing %q", want)
		}
	}

	// With every feature off, the entries leave the sidebar again.
	s.st.SetSetting("game_accel_enabled", "false")
	s.st.SetSetting("user_nodes_mode", "off")
	s.st.SetSetting(shareSubMaxSetting, "0")
	code, body = p.req("GET", "/u", nil, false)
	if code != http.StatusOK {
		t.Fatalf("GET /u (features off): %d", code)
	}
	nav = aside(body)
	for _, unwanted := range []string{"我的节点", "分享订阅", "游戏加速"} {
		if strings.Contains(nav, unwanted) {
			t.Errorf("overview sidebar still shows %q with the feature off", unwanted)
		}
	}
}
