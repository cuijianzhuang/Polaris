package panel

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
)

func TestSubHostOnlyServesSubscriptions(t *testing.T) {
	s := newTestServer(t)
	s.cfg.PublicURL = "https://panel.example.com"
	s.cfg.AdminPath = "/admin"
	s.st.SetSetting("sub_base_url", "https://sub.example.com")
	s.resetSubHostCache()
	h := s.Router()
	get := func(host, path string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	decoyCode, decoyBody := get("panel.example.com", "/no-such-page")
	api := s.cfg.APIBase() + "/auth/me"

	// The panel host is unchanged.
	if code, body := get("panel.example.com", api); code == decoyCode && body == decoyBody {
		t.Errorf("panel host API answered with the decoy")
	}
	// The subscription host hides the admin UI and API...
	for _, p := range []string{api, "/admin", "/admin/", "/install.sh"} {
		if code, body := get("sub.example.com", p); code != decoyCode || body != decoyBody {
			t.Errorf("sub host %s: %d %q, want the decoy", p, code, body[:min(len(body), 80)])
		}
	}
	// ...but serves subscriptions.
	s.st.DB.Create(&store.User{ID: "u1", Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Password: "p", Status: "active", SubToken: "tok1-0123456789abcdef"})
	if code, _ := get("sub.example.com:443", "/sub/tok1-0123456789abcdef"); code != http.StatusOK {
		t.Errorf("sub host subscription: %d", code)
	}
	// Strict mode off: no separation.
	s.st.SetSetting("sub_host_strict", "0")
	s.resetSubHostCache()
	if code, body := get("sub.example.com", api); code == decoyCode && body == decoyBody {
		t.Errorf("non-strict sub host still hides the API")
	}
}

func TestSubHostServesWGClientControlPlane(t *testing.T) {
	s := newTestServer(t)
	s.cfg.PublicURL = "https://panel.example.com"
	s.st.SetSetting("sub_base_url", "https://sub.example.com")
	s.resetSubHostCache()
	h := s.Router()
	get := func(host, path string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	decoyCode, decoyBody := get("panel.example.com", "/no-such-page")
	api := s.cfg.APIBase()

	// The client control plane is reachable on the subscription host:
	// without a device token the handlers answer 401, not the decoy.
	for _, p := range []string{api + "/wg-client/inbounds", api + "/wg-client/me", api + "/wg-client/rd/hosts", api + "/wg-client/client-update"} {
		if code, body := get("sub.example.com", p); code != http.StatusUnauthorized || (code == decoyCode && body == decoyBody) {
			t.Errorf("sub host %s: %d %q, want the wg-client handler's 401", p, code, body[:min(len(body), 80)])
		}
	}
	// The client download route also passes the gate (the handler 404s
	// while distribution is off — still not the decoy).
	if code, body := get("sub.example.com", "/client-download/polaris-client.zip"); code == decoyCode && body == decoyBody {
		t.Errorf("sub host /client-download/... answered with the decoy")
	}
	// The rest of the API stays hidden on the subscription host.
	for _, p := range []string{api + "/auth/me", api + "/users"} {
		if code, body := get("sub.example.com", p); code != decoyCode || body != decoyBody {
			t.Errorf("sub host %s: %d %q, want the decoy", p, code, body[:min(len(body), 80)])
		}
	}
	// The panel host still serves the control plane the same way.
	if code, _ := get("panel.example.com", api+"/wg-client/inbounds"); code != http.StatusUnauthorized {
		t.Errorf("panel host wg-client inbounds: %d, want 401", code)
	}
}

func TestSubHostGuardsAdminLockout(t *testing.T) {
	s := newTestServer(t)
	s.cfg.PublicURL = ""
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(`{"sub_base_url":"https://panel.example.com"}`))
	c.Request.Host = "panel.example.com"
	c.Request.Header.Set("Content-Type", "application/json")
	s.putSettings(c)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "后台会打不开") {
		t.Fatalf("setting the admin's own host as sub domain: %d %s", w.Code, w.Body.String())
	}
	if got := s.st.GetSetting("sub_base_url", ""); got != "" {
		t.Fatalf("saved anyway: %q", got)
	}
}

// The mirror rule: with a separate subscription domain in strict
// mode, user-center and subscription loads that land on the panel
// host redirect to the same path on the subscription domain, while
// actions (non-GET), the API, the admin UI and the subscription
// host itself are untouched.
func TestSubHostRedirectsUserPagesToSub(t *testing.T) {
	s := newTestServer(t)
	s.cfg.PublicURL = "https://panel.example.com"
	s.st.SetSetting("sub_base_url", "https://sub.example.com")
	s.resetSubHostCache()
	h := s.Router()
	req := func(method, host, path string) (int, string) {
		r := httptest.NewRequest(method, path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Header().Get("Location")
	}

	// User center on the panel host → 302 to the subscription
	// domain, path and query preserved.
	if code, loc := req(http.MethodGet, "panel.example.com", "/u"); code != http.StatusFound || loc != "https://sub.example.com/u" {
		t.Errorf("panel host GET /u: %d %q, want 302 to the sub domain", code, loc)
	}
	auth := "/u/wg-client/authorize?deviceName=pc&platform=windows"
	if code, loc := req(http.MethodGet, "panel.example.com", auth); code != http.StatusFound || loc != "https://sub.example.com"+auth {
		t.Errorf("panel host GET authorize: %d %q, want 302 with the query intact", code, loc)
	}
	if code, loc := req(http.MethodHead, "panel.example.com", "/u"); code != http.StatusFound || loc != "https://sub.example.com/u" {
		t.Errorf("panel host HEAD /u: %d %q, want 302 to the sub domain", code, loc)
	}
	// Subscription fetches redirect too (the handler would have
	// answered 200 for this token had it been reached).
	s.st.DB.Create(&store.User{ID: "u1", Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Password: "p", Status: "active", SubToken: "tok1-0123456789abcdef"})
	if code, loc := req(http.MethodGet, "panel.example.com", "/sub/tok1-0123456789abcdef"); code != http.StatusFound || loc != "https://sub.example.com/sub/tok1-0123456789abcdef" {
		t.Errorf("panel host GET /sub/<token>: %d %q, want 302 to the sub domain", code, loc)
	}
	// Non-GET actions are served, never redirected (a 302 could
	// drop the method or body).
	if code, loc := req(http.MethodPost, "panel.example.com", "/u/wg-client/authorize/confirm"); code == http.StatusFound || loc != "" {
		t.Errorf("panel host POST confirm: %d %q, want no redirect", code, loc)
	}
	// The API and the admin side stay on the panel host.
	if code, loc := req(http.MethodGet, "panel.example.com", s.cfg.APIBase()+"/auth/me"); code == http.StatusFound || loc != "" {
		t.Errorf("panel host GET api auth/me: %d %q, want no redirect", code, loc)
	}
	// The subscription host itself never redirects (no loop).
	if code, loc := req(http.MethodGet, "sub.example.com", "/u"); code == http.StatusFound || loc != "" {
		t.Errorf("sub host GET /u: %d %q, want no redirect", code, loc)
	}
	// Strict mode off: no separation, no redirect.
	s.st.SetSetting("sub_host_strict", "0")
	s.resetSubHostCache()
	if code, loc := req(http.MethodGet, "panel.example.com", "/u"); code == http.StatusFound || loc != "" {
		t.Errorf("non-strict panel host GET /u: %d %q, want no redirect", code, loc)
	}
}

func TestSubHostNoRedirectWithoutSubDomain(t *testing.T) {
	s := newTestServer(t)
	s.cfg.PublicURL = "https://panel.example.com"
	s.resetSubHostCache()
	r := httptest.NewRequest(http.MethodGet, "/u", nil)
	r.Host = "panel.example.com"
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	if w.Code == http.StatusFound || w.Header().Get("Location") != "" {
		t.Errorf("no sub domain configured: %d %q, want no redirect", w.Code, w.Header().Get("Location"))
	}
}

// The OAuth callback lands on the panel host, but the user center
// lives on the subscription domain: the session must be handed over
// with a single-use ticket so the cookie is set on the sub host,
// not lost across the /u redirect.
func TestPortalOAuthLandingCrossHost(t *testing.T) {
	s := newTestServer(t)
	s.cfg.PublicURL = "https://panel.example.com"
	s.st.SetSetting("sub_base_url", "https://sub.example.com")
	s.st.SetSetting("portal_enabled", "true")
	s.resetSubHostCache()
	defer s.resetSubHostCache()
	h := s.Router()

	// Callback side: landing from the panel host redirects to the
	// sub domain with a ticket, and sets no cookie here.
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback", nil)
	c.Request.Host = "panel.example.com"
	s.portalOAuthLanding(c, "session-token")
	loc := w.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://sub.example.com/u/oauth-session?t=") {
		t.Fatalf("landing redirect = %q, want sub oauth-session", loc)
	}
	if ck := w.Header().Get("Set-Cookie"); ck != "" {
		t.Fatalf("panel host set a cookie: %q", ck)
	}

	// Redemption on the sub host sets the cookie and lands on /u.
	path := strings.TrimPrefix(loc, "https://sub.example.com")
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Host = "sub.example.com"
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r)
	if w2.Code != http.StatusFound || w2.Header().Get("Location") != "/u" {
		t.Fatalf("redeem: %d %q", w2.Code, w2.Header().Get("Location"))
	}
	if ck := w2.Header().Get("Set-Cookie"); !strings.Contains(ck, "polaris_u=session-token") {
		t.Fatalf("redeem cookie = %q", ck)
	}

	// Single use: replaying the ticket fails to the login page.
	w3 := httptest.NewRecorder()
	r3 := httptest.NewRequest(http.MethodGet, path, nil)
	r3.Host = "sub.example.com"
	h.ServeHTTP(w3, r3)
	if loc := w3.Header().Get("Location"); !strings.HasPrefix(loc, "/u/login") {
		t.Fatalf("replay redirect = %q, want login", loc)
	}
}

// The gate decision is cached per server: one instance's strict
// subscription domain must not redirect another instance's user-center
// loads within the cache TTL (the package-global cache did exactly
// that, which made `-run WGClient` fail while the full package passed
// once the 15 s TTL had expired between the two tests).
func TestSubHostCacheIsPerServer(t *testing.T) {
	withSub := newTestServer(t)
	withSub.cfg.PublicURL = "https://panel.example.com"
	withSub.st.SetSetting("sub_base_url", "https://sub.example.com")
	plain := newTestServer(t)
	plain.cfg.PublicURL = "https://panel.example.com"

	get := func(s *Server) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "/u", nil)
		r.Host = "panel.example.com"
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		return w.Code, w.Header().Get("Location")
	}
	// Warm withSub's cache first, then ask plain inside the TTL.
	if code, loc := get(withSub); code != http.StatusFound || loc != "https://sub.example.com/u" {
		t.Fatalf("server with sub domain: %d %q, want 302 to the sub domain", code, loc)
	}
	if code, loc := get(plain); code == http.StatusFound || loc != "" {
		t.Errorf("server without sub domain: %d %q, want no redirect (cache leaked across servers)", code, loc)
	}
	// And the reverse: plain's empty decision must not clear withSub's.
	if code, loc := get(withSub); code != http.StatusFound || loc != "https://sub.example.com/u" {
		t.Errorf("server with sub domain after plain: %d %q, want 302 to the sub domain", code, loc)
	}
}
