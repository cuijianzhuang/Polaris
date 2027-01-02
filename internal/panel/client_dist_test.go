package panel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// clientDistFake is a minimal GitHub stand-in for the sync: it
// serves one "latest release" document and the asset bytes behind
// the API asset endpoints, with a sha256sums.txt generated from the
// package contents (entries in badSum get a corrupted hash).
type clientDistFake struct {
	tag        string
	pkgs       map[string][]byte // asset name -> content
	badSum     map[string]bool
	downLatest bool
	downAssets bool
	auth       string // last Authorization header seen
}

func (f *clientDistFake) sums() string {
	names := make([]string, 0, len(f.pkgs))
	for n := range f.pkgs {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		sum := sha256.Sum256(f.pkgs[n])
		h := hex.EncodeToString(sum[:])
		if f.badSum[n] {
			h = strings.Repeat("0", 64)
		}
		fmt.Fprintf(&b, "%s  %s\n", h, n)
	}
	return b.String()
}

func (f *clientDistFake) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.auth = r.Header.Get("Authorization")
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			if f.downLatest {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			type asset struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
				Size int64  `json:"size"`
			}
			assets := []asset{{ID: 1, Name: clientDistSumsName, Size: int64(len(f.sums()))}}
			id := int64(2)
			names := make([]string, 0, len(f.pkgs))
			for n := range f.pkgs {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				assets = append(assets, asset{ID: id, Name: n, Size: int64(len(f.pkgs[n]))})
				id++
			}
			json.NewEncoder(w).Encode(map[string]any{
				"tag_name": f.tag, "name": "Polaris Client " + f.tag,
				"body":         "## 更新\n\n- 首个版本",
				"published_at": "2026-12-18T08:00:00Z",
				"assets":       assets,
			})
		case strings.Contains(r.URL.Path, "/releases/assets/"):
			if f.downAssets {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			var id int64
			fmt.Sscanf(filepath.Base(r.URL.Path), "%d", &id)
			if id == 1 {
				io.WriteString(w, f.sums())
				return
			}
			names := make([]string, 0, len(f.pkgs))
			for n := range f.pkgs {
				names = append(names, n)
			}
			sort.Strings(names)
			if int(id-2) < len(names) {
				w.Write(f.pkgs[names[id-2]])
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

func clientDistFixture(t *testing.T) (*Server, *httptest.Server, *apiClient, *clientDistFake) {
	t.Helper()
	s, srv, c := newAdminClient(t)
	fake := &clientDistFake{tag: "v0.1.0", pkgs: map[string][]byte{
		"polaris-client-v0.1.0-windows-amd64.zip":   []byte("win-pkg"),
		"polaris-client-v0.1.0-darwin-arm64.tar.gz": []byte("mac-pkg"),
		"polaris-client-v0.1.0-linux-amd64.tar.gz":  []byte("linux-pkg"),
	}}
	gh := httptest.NewServer(fake.handler())
	t.Cleanup(gh.Close)
	old := clientDistAPIBase
	clientDistAPIBase = gh.URL
	t.Cleanup(func() { clientDistAPIBase = old })
	s.st.SetSetting(settingClientDistEnabled, "true")
	s.st.SetSetting(settingClientDistRepo, "acme/polaris-client")
	s.st.SetSetting(settingClientDistToken, s.st.Box.Seal("gh-token-1"))
	return s, srv, c, fake
}

func TestClientDistSyncAndServe(t *testing.T) {
	s, srv, c, fake := clientDistFixture(t)
	if err := s.syncClientDist(context.Background(), "root"); err != nil {
		t.Fatal(err)
	}
	if fake.auth != "Bearer gh-token-1" {
		t.Fatalf("github auth = %q, want the configured token", fake.auth)
	}
	rel, ok := s.currentClientRelease()
	if !ok || rel.Version != "v0.1.0" {
		t.Fatalf("current release = %+v ok=%v", rel, ok)
	}
	if len(rel.Assets.V) != 3 {
		t.Fatalf("assets = %d, want 3", len(rel.Assets.V))
	}
	for _, a := range rel.Assets.V {
		want := sha256.Sum256(fake.pkgs[a.Name])
		if a.SHA256 != hex.EncodeToString(want[:]) || a.Size != int64(len(fake.pkgs[a.Name])) {
			t.Fatalf("asset %+v does not match the source bytes", a)
		}
		if a.OS == "" || a.Arch == "" {
			t.Fatalf("asset %+v missing os/arch parse", a)
		}
		p := filepath.Join(s.cfg.DataDir, "downloads", "client", "v0.1.0", a.Name)
		if b, err := os.ReadFile(p); err != nil || string(b) != string(fake.pkgs[a.Name]) {
			t.Fatalf("mirrored file %s: %v %q", p, err, b)
		}
		// The public download route serves the mirrored bytes.
		resp, err := http.Get(srv.URL + "/client-download/" + a.Name)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != string(fake.pkgs[a.Name]) {
			t.Fatalf("download %s: %d %q", a.Name, resp.StatusCode, body)
		}
	}
	if resp, _ := http.Get(srv.URL + "/client-download/polaris-client-v9.9.9-windows-amd64.zip"); resp.StatusCode != 404 {
		t.Fatalf("unknown asset: %d, want 404", resp.StatusCode)
	}
	if resp, _ := http.Get(srv.URL + "/client-download/..%2F..%2Fp.db"); resp.StatusCode != 404 {
		t.Fatalf("traversal: %d, want 404", resp.StatusCode)
	}
	// Admin status endpoint reflects the sync; the token never comes back.
	code, out := c.do("GET", "/settings/client-dist", nil)
	if code != 200 {
		t.Fatalf("status: %d %v", code, out)
	}
	if out["tokenSet"] != true || out["lastError"] != "" {
		t.Fatalf("status = %v", out)
	}
	if cur, _ := out["current"].(map[string]any); cur["version"] != "v0.1.0" {
		t.Fatalf("status current = %v", out["current"])
	}
	code, settings := c.do("GET", "/settings", nil)
	if code != 200 || settings["client_dist_token_set"] != true {
		t.Fatalf("settings: %d token_set=%v", code, settings["client_dist_token_set"])
	}
	if _, leaked := settings["client_dist_token"]; leaked {
		t.Fatal("the token value must never be readable through /settings")
	}
	// The manual sync endpoint runs the same implementation.
	if code, out := c.do("POST", "/settings/client-dist/sync", nil); code != 200 {
		t.Fatalf("manual sync: %d %v", code, out)
	}
}

func TestClientDistSyncDropsBadAsset(t *testing.T) {
	s, _, _, fake := clientDistFixture(t)
	fake.badSum = map[string]bool{"polaris-client-v0.1.0-darwin-arm64.tar.gz": true}
	if err := s.syncClientDist(context.Background(), "root"); err != nil {
		t.Fatal(err)
	}
	rel, ok := s.currentClientRelease()
	if !ok || len(rel.Assets.V) != 2 {
		t.Fatalf("current = %+v ok=%v, want 2 surviving assets", rel, ok)
	}
	for _, a := range rel.Assets.V {
		if strings.Contains(a.Name, "darwin") {
			t.Fatalf("bad asset was kept: %+v", a)
		}
	}
	bad := filepath.Join(s.cfg.DataDir, "downloads", "client", "v0.1.0", "polaris-client-v0.1.0-darwin-arm64.tar.gz")
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatalf("bad asset on disk: %v", err)
	}
	var drops int64
	s.st.DB.Model(&store.AuditLog{}).Where("action = ?", "client_dist.asset_dropped").Count(&drops)
	if drops != 1 {
		t.Fatalf("asset_dropped audit rows = %d, want 1", drops)
	}
}

func TestClientDistSyncFailureKeepsPrevious(t *testing.T) {
	s, srv, _, fake := clientDistFixture(t)
	if err := s.syncClientDist(context.Background(), "root"); err != nil {
		t.Fatal(err)
	}
	// GitHub goes down entirely: previous release stays current and
	// downloadable, the error lands in the status settings.
	fake.downLatest = true
	if err := s.syncClientDist(context.Background(), "root"); err == nil {
		t.Fatal("sync should fail while GitHub is down")
	}
	if got := s.st.GetSetting(settingClientDistLastError, ""); got == "" {
		t.Fatal("last_error not recorded")
	}
	if rel, ok := s.currentClientRelease(); !ok || rel.Version != "v0.1.0" {
		t.Fatalf("current after failure = %+v ok=%v", rel, ok)
	}
	resp, _ := http.Get(srv.URL + "/client-download/polaris-client-v0.1.0-linux-amd64.tar.gz")
	if resp.StatusCode != 200 {
		t.Fatalf("download after failed sync: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// A newer release whose assets fail to download must not move
	// the pointer either.
	fake.downLatest = false
	fake.downAssets = true
	fake.tag = "v0.2.0"
	fake.pkgs = map[string][]byte{"polaris-client-v0.2.0-linux-amd64.tar.gz": []byte("new")}
	if err := s.syncClientDist(context.Background(), "root"); err == nil {
		t.Fatal("sync should fail while asset downloads fail")
	}
	if rel, _ := s.currentClientRelease(); rel.Version != "v0.1.0" {
		t.Fatalf("current moved to %s on a failed sync", rel.Version)
	}
}

func TestClientDistUpdateFeed(t *testing.T) {
	s, _, c, aliceID, _, _ := wgClientFixture(t)
	base := c.base
	token, _, _ := wgRegisterDevice(t, c, aliceID, "feed-pc")

	// Nothing synced yet: 204 is the "no update information" answer,
	// and anonymous calls are refused by the device-token auth.
	if code, _ := wgDevDo(t, base, token, "GET", "/wg-client/client-update", nil); code != 204 {
		t.Fatalf("feed before sync: %d, want 204", code)
	}
	if code, _ := wgDevDo(t, base, "", "GET", "/wg-client/client-update", nil); code != 401 {
		t.Fatalf("feed anonymous: %d, want 401", code)
	}

	_, _, _, fake := clientDistFixtureOn(t, s)
	if err := s.syncClientDist(context.Background(), "root"); err != nil {
		t.Fatal(err)
	}
	code, out := wgDevDo(t, base, token, "GET", "/wg-client/client-update", nil)
	if code != 200 || out["version"] != "v0.1.0" || out["releasedAt"] == nil {
		t.Fatalf("feed: %d %v", code, out)
	}
	assets, _ := out["assets"].([]any)
	if len(assets) != 3 {
		t.Fatalf("feed assets = %v", out["assets"])
	}
	for _, raw := range assets {
		a, _ := raw.(map[string]any)
		u, _ := a["url"].(string)
		if !strings.Contains(u, "/client-download/polaris-client-v0.1.0-") {
			t.Fatalf("feed asset url = %q", u)
		}
		name := filepath.Base(u)
		want := sha256.Sum256(fake.pkgs[name])
		if a["sha256"] != hex.EncodeToString(want[:]) || a["os"] == "" || a["arch"] == "" {
			t.Fatalf("feed asset = %v", a)
		}
	}
	// Distribution off: the feed goes quiet again (204).
	s.st.SetSetting(settingClientDistEnabled, "false")
	if code, _ := wgDevDo(t, base, token, "GET", "/wg-client/client-update", nil); code != 204 {
		t.Fatalf("feed while disabled: %d, want 204", code)
	}
}

// clientDistFixtureOn enables distribution on an existing server
// and points the sync at a fresh fake GitHub.
func clientDistFixtureOn(t *testing.T, s *Server) (*Server, *httptest.Server, *apiClient, *clientDistFake) {
	t.Helper()
	fake := &clientDistFake{tag: "v0.1.0", pkgs: map[string][]byte{
		"polaris-client-v0.1.0-windows-amd64.zip":   []byte("win-pkg"),
		"polaris-client-v0.1.0-darwin-arm64.tar.gz": []byte("mac-pkg"),
		"polaris-client-v0.1.0-linux-amd64.tar.gz":  []byte("linux-pkg"),
	}}
	gh := httptest.NewServer(fake.handler())
	t.Cleanup(gh.Close)
	old := clientDistAPIBase
	clientDistAPIBase = gh.URL
	t.Cleanup(func() { clientDistAPIBase = old })
	s.st.SetSetting(settingClientDistEnabled, "true")
	s.st.SetSetting(settingClientDistRepo, "acme/polaris-client")
	s.st.SetSetting(settingClientDistToken, s.st.Box.Seal("gh-token-1"))
	return s, nil, nil, fake
}

func TestPortalClientDownloadPage(t *testing.T) {
	s, srv, c := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	_, out := c.do("POST", "/users", map[string]any{"username": "dave", "email": "dave@example.com"})
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", out["id"]).Error; err != nil {
		t.Fatal(err)
	}
	pc := portalGameClient(t, srv.URL, s, &u)

	// Distribution off: no page (redirect to the portal home).
	if code, _ := pc.req("GET", "/u/client", nil, false); code != 302 {
		t.Fatalf("client page while off: %d, want 302", code)
	}
	// On but never synced: the "not available yet" state, no dead links.
	s.st.SetSetting(settingClientDistEnabled, "true")
	code, body := pc.req("GET", "/u/client", nil, false)
	if code != 200 || !strings.Contains(body, "暂未提供") || strings.Contains(body, "/client-download/") {
		t.Fatalf("empty state: %d %.200s", code, body)
	}
	// After a sync: version, per-platform buttons and checksums show.
	clientDistFixtureOn(t, s)
	if err := s.syncClientDist(context.Background(), "root"); err != nil {
		t.Fatal(err)
	}
	code, body = pc.req("GET", "/u/client", nil, false)
	if code != 200 || !strings.Contains(body, "v0.1.0") ||
		!strings.Contains(body, "/client-download/polaris-client-v0.1.0-windows-amd64.zip") ||
		!strings.Contains(body, "客户端下载") {
		t.Fatalf("synced page: %d %.300s", code, body)
	}
}

func TestClientDistSyncPrunesOldVersions(t *testing.T) {
	s, _, _, fake := clientDistFixture(t)
	if err := s.syncClientDist(context.Background(), "root"); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(s.cfg.DataDir, "downloads", "client")
	// Stock from before retention existed: an older version dir +
	// row, an orphaned staging dir, and a stray file.
	for _, d := range []string{"v0.0.9", ".staging-123"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, d, "pkg"), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "README"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := store.ClientRelease{ID: store.NewID(), Version: "v0.0.9", Assets: store.NewJSON([]store.ClientAsset{})}
	if err := s.st.DB.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	// A newer release syncs: only it survives on disk and in the DB.
	fake.tag = "v0.2.0"
	fake.pkgs = map[string][]byte{"polaris-client-v0.2.0-linux-amd64.tar.gz": []byte("new")}
	if err := s.syncClientDist(context.Background(), "root"); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"v0.0.9", "v0.1.0", ".staging-123"} {
		if _, err := os.Stat(filepath.Join(base, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s should be pruned: %v", gone, err)
		}
	}
	for _, keep := range []string{"v0.2.0", "README"} {
		if _, err := os.Stat(filepath.Join(base, keep)); err != nil {
			t.Fatalf("%s should survive: %v", keep, err)
		}
	}
	var rows []store.ClientRelease
	s.st.DB.Find(&rows)
	if len(rows) != 1 || rows[0].Version != "v0.2.0" {
		t.Fatalf("rows = %+v, want only v0.2.0", rows)
	}
	if rel, ok := s.currentClientRelease(); !ok || rel.Version != "v0.2.0" {
		t.Fatalf("current = %+v ok=%v", rel, ok)
	}
}
