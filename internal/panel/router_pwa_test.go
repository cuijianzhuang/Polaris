package panel

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// The PWA plumbing files are served from the SPA root under whatever admin
// path is configured: the manifest with its own media type, the service
// worker uncacheable so update checks always see the newest script.
func TestSPAHandlerServesPWAFiles(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := newTestServer(t)
	dir := t.TempDir()
	files := map[string]string{
		"index.html":           "<html><head></head><body></body></html>",
		"manifest.webmanifest": `{"name":"Polaris"}`,
		"sw.js":                "self.addEventListener('fetch', () => {})",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s.webFS = http.Dir(dir)
	spa := s.spaHandler("/secret")

	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, path, nil)
		spa(c)
		return w
	}

	w := get("/secret/manifest.webmanifest")
	if w.Code != http.StatusOK {
		t.Fatalf("manifest status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/manifest+json" {
		t.Errorf("manifest Content-Type = %q, want application/manifest+json", ct)
	}
	if !strings.Contains(w.Body.String(), `"Polaris"`) {
		t.Errorf("manifest body = %s", w.Body.String())
	}

	w = get("/secret/sw.js")
	if w.Code != http.StatusOK {
		t.Fatalf("sw.js status = %d, want 200", w.Code)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("sw.js Cache-Control = %q, want no-cache", cc)
	}
}
