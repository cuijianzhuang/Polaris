package hysteria

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// Game session source (design game-acceleration D6): successful
// authentications are counted per user and drained exactly once;
// failed authentications never count. The online counts come from
// the same stats endpoint OnlineIPs already reads.
func TestGameSessionSource(t *testing.T) {
	online := map[string]int{"u1": 2, "u2": 1}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/online" || r.Header.Get("Authorization") != "secret" {
			http.Error(w, "no", 404)
			return
		}
		_ = json.NewEncoder(w).Encode(online)
	}))
	defer srv.Close()
	a := New(core.Options{WorkDir: t.TempDir()})
	a.secret = "secret"
	a.users["hy"] = map[string]string{"pw1": "u1", "pw2": "u2"}
	a.insts["hy"] = &instance{tag: "hy", api: strings.TrimPrefix(srv.URL, "http://")}

	auth(t, a, "pw1", "1.1.1.1:1000")
	auth(t, a, "pw1", "1.1.1.1:1001")
	auth(t, a, "pw2", "2.2.2.2:2000")
	auth(t, a, "wrong", "3.3.3.3:3000") // failed auth: not an event

	events := a.DrainGameAuthEvents()
	if events["u1"] != 2 || events["u2"] != 1 || len(events) != 2 {
		t.Fatalf("events %v", events)
	}
	if again := a.DrainGameAuthEvents(); len(again) != 0 {
		t.Fatalf("drain did not clear: %v", again)
	}

	counts, err := a.GameOnlineCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if counts["u1"] != 2 || counts["u2"] != 1 || len(counts) != 2 {
		t.Fatalf("counts %v", counts)
	}

	// The adapter satisfies the agent-facing interface.
	var _ core.GameSessionSource = a
}
