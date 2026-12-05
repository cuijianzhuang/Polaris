package singbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
)

// clashPollServer serves a mutable /connections document, standing in
// for an official sing-box's Clash API.
func clashPollServer(t *testing.T, doc *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/connections" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, *doc)
	}))
}

func clashDoc(conns ...string) string {
	return `{"connections":[` + strings.Join(conns, ",") + `]}`
}

func clashConnJSON(id, network, src, dst string) string {
	return fmt.Sprintf(`{"id":%q,"upload":10,"download":20,"chains":[],"metadata":{"type":"vless/in","network":%q,"sourceIP":%q,"destinationIP":%q,"host":""}}`,
		id, network, src, dst)
}

// TestDestStatsApproxAttribution: a new Clash connection is credited
// only when its source IP belongs to exactly one online user; shared
// and unknown sources are dropped (and counted), source-less rows are
// not client connections at all. Buckets come out marked approx.
func TestDestStatsApproxAttribution(t *testing.T) {
	doc := clashDoc()
	srv := clashPollServer(t, &doc)
	defer srv.Close()
	a := New(core.Options{Version: "1.13.5"})
	a.stats = false // official build: Clash API path
	a.secret = "test-secret"
	a.opt.APIListen = strings.TrimPrefix(srv.URL, "http://")
	// alice alone on .1; bob and carol share .2 (the log tracker keys are
	// panel user ids, as sing-box names its users by id).
	now := time.Now()
	a.online.seen["alice"] = map[string]time.Time{"198.51.100.1": now}
	a.online.seen["bob"] = map[string]time.Time{"198.51.100.2": now}
	a.online.seen["carol"] = map[string]time.Time{"198.51.100.2": now}

	if !a.DestStatsEnabled() {
		t.Fatal("official build with a Clash secret should produce shape data")
	}
	doc = clashDoc(
		clashConnJSON("c1", "tcp", "198.51.100.1", "203.0.113.7"),  // alice, unique owner
		clashConnJSON("c2", "tcp", "198.51.100.2", "203.0.113.8"),  // shared source: dropped
		clashConnJSON("c3", "udp", "198.51.100.99", "203.0.113.9"), // unknown source: dropped
		clashConnJSON("c4", "tcp", "", "203.0.113.10"),             // no source: skipped, not dropped
	)
	if _, err := a.clashTraffic(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Second poll: c1 is old news, c5 is new for alice.
	doc = clashDoc(
		clashConnJSON("c1", "tcp", "198.51.100.1", "203.0.113.7"),
		clashConnJSON("c5", "udp", "198.51.100.1", "203.0.113.11"),
	)
	if _, err := a.clashTraffic(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := a.destDropped.Load(); got != 2 {
		t.Fatalf("dropped = %d, want 2 (shared + unknown source)", got)
	}
	out := a.CollectDestStats(time.Now().Add(2 * time.Hour))
	if len(out) != 1 {
		t.Fatalf("stats: %+v", out)
	}
	st := out[0]
	if st.UserID != "alice" || st.DistinctDstIPs != 2 || st.Connections != 2 || st.UDPConnections != 1 {
		t.Fatalf("stat: %+v", st)
	}
	if !st.Approx {
		t.Fatal("sing-box buckets must be marked approx")
	}
}

// TestDestStatsEnabledGate: v2ray_api builds never poll the Clash API,
// so they produce no shape data (design §4: unsupported).
func TestDestStatsEnabledGate(t *testing.T) {
	a := New(core.Options{Version: "1.13.5"})
	a.stats = true
	a.secret = "test-secret"
	if a.DestStatsEnabled() {
		t.Fatal("v2ray_api build must not claim shape data")
	}
	a.stats = false
	a.secret = ""
	if a.DestStatsEnabled() {
		t.Fatal("no Clash secret, no shape data")
	}
}
