package panel

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Events riding a traffic batch land exactly once (the batch dedup
// covers them), with the anti-spoofing treatment audit rows need:
// an unknown claimed user id is stripped but the event — CN and
// source IP included — is kept, an unknown kind is dropped, and an
// inbound that is not on the reporting node degrades to "".
func TestIngestOVPNEvents(t *testing.T) {
	onEngines(t, func(t *testing.T, pgDSN string) {
		s, _ := newTrafficServers(t, pgDSN)
		if err := s.st.DB.Create(&store.Inbound{ID: "i1", NodeID: "n", Core: model.CoreOpenVPN, Tag: "ovpn-a"}).Error; err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		b := &polarisv1.TrafficBatch{BatchId: "e1", Epoch: "e1", Seq: 1, OvpnEvents: []*polarisv1.OVPNEvent{
			{InboundId: "i1", Kind: "connect", UserId: "u", Cn: "alice", RemoteIp: "1.2.3.4", VirtualIp: "10.11.0.2", At: now.Unix()},
			{InboundId: "i1", Kind: "disconnect", UserId: "u", Cn: "alice", RemoteIp: "1.2.3.4", VirtualIp: "10.11.0.2", BytesIn: 350, BytesOut: 560, At: now.Unix()},
			{InboundId: "i1", Kind: "auth_failed", UserId: "mallory-id", Cn: "mallory", RemoteIp: "9.9.9.9", At: now.Unix()},
			{InboundId: "not-on-this-node", Kind: "connect", UserId: "u", Cn: "alice", At: now.Unix()},
			{InboundId: "i1", Kind: "bogus", UserId: "u", Cn: "alice", At: now.Unix()},
			{InboundId: "i1", Kind: "connect", UserId: "u", Cn: "", At: now.Unix()},
		}}
		ingest(t, s, b)
		// The same batch resent (reply lost) must not duplicate rows.
		ingest(t, s, b)
		var rows []store.OVPNEvent
		if err := s.st.DB.Order("kind, cn").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 4 {
			t.Fatalf("rows = %d (%+v), want 4 (bogus kind and empty CN dropped)", len(rows), rows)
		}
		byKind := map[string]store.OVPNEvent{}
		for _, r := range rows {
			byKind[r.Kind+"|"+r.CN+"|"+r.InboundID] = r
		}
		if r := byKind["connect|alice|i1"]; r.UserID != "u" || r.RemoteIP != "1.2.3.4" || r.VirtualIP != "10.11.0.2" || r.NodeID != "n" {
			t.Fatalf("connect row = %+v", r)
		}
		if r := byKind["disconnect|alice|i1"]; r.BytesIn != 350 || r.BytesOut != 560 {
			t.Fatalf("disconnect row = %+v", r)
		}
		if r := byKind["auth_failed|mallory|i1"]; r.UserID != "" || r.RemoteIP != "9.9.9.9" {
			t.Fatalf("auth_failed row = %+v, want user stripped, evidence kept", r)
		}
		if r := byKind["connect|alice|"]; r.InboundID != "" {
			t.Fatalf("spoofed-inbound row = %+v, want inbound degraded to \"\"", r)
		}
	})
}

func seedOVPNEvents(t *testing.T, s *Server) {
	t.Helper()
	db := s.st.DB
	db.Create(&store.User{ID: "u1", Username: "alice"})
	db.Create(&store.Node{ID: "n1", Name: "line-jp"})
	db.Create(&store.Inbound{ID: "i1", NodeID: "n1", Tag: "ovpn-jp", Core: model.CoreOpenVPN})
	now := time.Now().UTC()
	mk := func(id, kind, userID, cn, ip string, at time.Time) store.OVPNEvent {
		return store.OVPNEvent{ID: id, NodeID: "n1", InboundID: "i1", UserID: userID, CN: cn, Kind: kind, RemoteIP: ip, At: at, CreatedAt: now}
	}
	for _, e := range []store.OVPNEvent{
		mk("e1", "connect", "u1", "alice-vpn", "1.2.3.4", now.Add(-time.Hour)),
		mk("e2", "disconnect", "u1", "alice-vpn", "1.2.3.4", now.Add(-30*time.Minute)),
		mk("e3", "auth_failed", "", "mallory", "9.9.9.9", now.Add(-10*time.Minute)),
	} {
		e := e
		db.Create(&e)
	}
}

// The events endpoint: server-side pagination envelope, filters by
// kind / user / q / time range, newest first, display names joined.
func TestOVPNEventsAPI(t *testing.T) {
	s, _, c := newAdminClient(t)
	seedOVPNEvents(t, s)

	code, out := c.do("GET", "/openvpn/events?limit=2&offset=0", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, out)
	}
	if out["total"].(float64) != 3 {
		t.Fatalf("total = %v, want 3", out["total"])
	}
	items := out["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("page 1 items = %d, want 2", len(items))
	}
	first := items[0].(map[string]any)
	if first["kind"] != "auth_failed" || first["cn"] != "mallory" || first["remoteIp"] != "9.9.9.9" {
		t.Fatalf("newest row = %v, want mallory's auth_failed first", first)
	}
	code, out = c.do("GET", "/openvpn/events?limit=2&offset=2", nil)
	items = out["items"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["kind"] != "connect" {
		t.Fatalf("page 2 = %d %v", code, out)
	}
	if items[0].(map[string]any)["username"] != "alice" || items[0].(map[string]any)["inboundTag"] != "ovpn-jp" ||
		items[0].(map[string]any)["nodeName"] != "line-jp" {
		t.Fatalf("joined names missing: %v", items[0])
	}

	for path, want := range map[string]float64{
		"/openvpn/events?kind=auth_failed": 1,
		"/openvpn/events?user=u1":          2,
		"/openvpn/events?q=mallory":        1,
		"/openvpn/events?q=alice":          2, // username and CN both match
		"/openvpn/events?q=9.9":            1,
		"/openvpn/events?inbound=i1":       3,
		"/openvpn/events?inbound=nope":     0,
	} {
		code, out := c.do("GET", path, nil)
		if code != 200 || out["total"].(float64) != want {
			t.Fatalf("GET %s = %d total %v, want %v", path, code, out["total"], want)
		}
	}
	from := time.Now().UTC().Add(-45 * time.Minute).Format(time.RFC3339)
	code, out = c.do("GET", "/openvpn/events?from="+from, nil)
	if code != 200 || out["total"].(float64) != 2 {
		t.Fatalf("from filter = %d total %v, want 2", code, out["total"])
	}
	if code, _ := c.do("GET", "/openvpn/events?kind=bogus", nil); code != 400 {
		t.Fatalf("bogus kind = %d, want 400", code)
	}
	if code, _ := c.do("GET", "/openvpn/events?from=not-a-time", nil); code != 400 {
		t.Fatalf("bogus from = %d, want 400", code)
	}
}

// The CSV export carries the same filters as the list.
func TestOVPNEventsCSV(t *testing.T) {
	s, _, c := newAdminClient(t)
	seedOVPNEvents(t, s)
	get := func(path string) (int, string) {
		req, _ := http.NewRequest("GET", c.base+path, nil)
		req.Header.Set("Authorization", "Bearer "+c.tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	code, body := get("/openvpn/events.csv")
	if code != 200 {
		t.Fatalf("csv: %d %s", code, body)
	}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "time,kind,username,cn,") {
		t.Fatalf("csv = %q", body)
	}
	if !strings.Contains(lines[1], "auth_failed") || !strings.Contains(lines[1], "mallory") || !strings.Contains(lines[1], "9.9.9.9") {
		t.Fatalf("csv newest row = %q", lines[1])
	}
	code, body = get("/openvpn/events.csv?kind=connect")
	lines = strings.Split(strings.TrimSpace(body), "\n")
	if code != 200 || len(lines) != 2 || !strings.Contains(lines[1], "connect") {
		t.Fatalf("filtered csv = %d %q", code, body)
	}
}

// Retention: the daily cleanup drops events older than 30 days and
// keeps newer ones.
func TestCleanupPrunesOVPNEvents(t *testing.T) {
	s := newTestServer(t)
	db := s.st.DB
	now := time.Now().UTC()
	db.Create(&store.OVPNEvent{ID: "old", Kind: "connect", CN: "alice", At: now.AddDate(0, 0, -31), CreatedAt: now})
	db.Create(&store.OVPNEvent{ID: "fresh", Kind: "connect", CN: "alice", At: now.AddDate(0, 0, -29), CreatedAt: now})
	s.cleanup()
	var ids []string
	db.Model(&store.OVPNEvent{}).Pluck("id", &ids)
	if len(ids) != 1 || ids[0] != "fresh" {
		t.Fatalf("events left = %v, want [fresh]", ids)
	}
}
