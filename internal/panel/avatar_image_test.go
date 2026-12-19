package panel

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/sub"
)

// The avatar image is proxied through the panel so browsers that
// cannot reach gravatar.com still get the picture: the endpoint
// streams the upstream bytes for a valid hash, and 404s for a
// malformed hash or a dead upstream.
func TestServeAvatarImageProxiesGravatar(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/avatar/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNGBYTES"))
	}))
	defer upstream.Close()
	old := gravatarBase
	gravatarBase = upstream.URL
	defer func() { gravatarBase = old }()

	s, _, _ := newAdminClient(t)
	srv := httptest.NewServer(s.Router())
	defer srv.Close()

	hash := sub.EmailHash("alice@example.com")
	resp, err := http.Get(srv.URL + "/api/v1/auth/avatar/" + hash)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "PNGBYTES" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/") {
		t.Fatalf("proxy = %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Type"))
	}

	resp2, err := http.Get(srv.URL + "/api/v1/auth/avatar/not-a-hash")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("bad hash status = %d", resp2.StatusCode)
	}
}
