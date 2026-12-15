package panel

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// Rich session rows (batch B): an agent report carrying ovpn_sessions
// enriches the derived session row with CN / real address / byte
// counters / connect time; an IP-only report (old agent) keeps the
// row with the rich fields absent.

type ovpnRichRow struct {
	UserID         string  `json:"userId"`
	VirtualIP      string  `json:"virtualIp"`
	CN             *string `json:"cn"`
	RealAddr       *string `json:"realAddr"`
	BytesIn        *uint64 `json:"bytesIn"`
	BytesOut       *uint64 `json:"bytesOut"`
	ConnectedSince *string `json:"connectedSince"`
	DurationSec    *int64  `json:"durationSec"`
}

func getOVPNRichSessions(t *testing.T, c *apiClient) []ovpnRichRow {
	t.Helper()
	req, _ := http.NewRequest("GET", c.base+"/openvpn/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+c.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("sessions status %d", resp.StatusCode)
	}
	var rows []ovpnRichRow
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatalf("sessions decode: %v", err)
	}
	return rows
}

func TestOVPNSessionsRichFromAgentReport(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	// Issue + publish so alice is in n1's spec: handleOnlineIPs only
	// accepts reports for users the node actually serves.
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	if _, _, err := s.Publish("n1", "test", true); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if !s.nodeUsers("n1")[aliceID] {
		t.Fatal("alice not in n1's served set after publish")
	}
	since := time.Now().Add(-time.Hour).Unix()
	s.handleOnlineIPs("n1", &polarisv1.OnlineIPs{Users: []*polarisv1.UserIPs{{
		UserId: aliceID, Ips: []string{"10.11.0.5"},
		OvpnSessions: []*polarisv1.OVPNSession{{
			InboundId: "o1", Cn: "alice-vpn", VirtualIp: "10.11.0.5",
			RealAddr: "198.51.100.7:5000", BytesIn: 1000, BytesOut: 2000,
			ConnectedSince: since,
		}},
	}}})
	rows := getOVPNRichSessions(t, c)
	if len(rows) != 1 {
		t.Fatalf("sessions = %+v, want exactly one", rows)
	}
	r := rows[0]
	if r.CN == nil || *r.CN != "alice-vpn" {
		t.Fatalf("cn = %v, want alice-vpn", r.CN)
	}
	if r.RealAddr == nil || *r.RealAddr != "198.51.100.7:5000" {
		t.Fatalf("realAddr = %v", r.RealAddr)
	}
	if r.BytesIn == nil || *r.BytesIn != 1000 || r.BytesOut == nil || *r.BytesOut != 2000 {
		t.Fatalf("bytes = %v/%v, want 1000/2000", r.BytesIn, r.BytesOut)
	}
	if r.ConnectedSince == nil || *r.ConnectedSince == "" {
		t.Fatalf("connectedSince missing: %+v", r)
	}
	if r.DurationSec == nil || *r.DurationSec < 3500 || *r.DurationSec > 3700 {
		t.Fatalf("durationSec = %v, want ~3600", r.DurationSec)
	}
}

func TestOVPNSessionsOldAgentDegrades(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	// Old agent: IPs only, no rich rows. The session still appears.
	s.shared.setNodeIPs(aliceID, "n1", []string{"10.11.0.5"}, time.Now())
	rows := getOVPNRichSessions(t, c)
	if len(rows) != 1 {
		t.Fatalf("sessions = %+v, want exactly one degraded row", rows)
	}
	r := rows[0]
	if r.VirtualIP != "10.11.0.5" {
		t.Fatalf("virtualIp = %q", r.VirtualIP)
	}
	if r.CN != nil || r.RealAddr != nil || r.BytesIn != nil || r.ConnectedSince != nil || r.DurationSec != nil {
		t.Fatalf("old-agent row must carry no rich fields: %+v", r)
	}
}

// fakeOVPNKillAgent answers ovpn_kill_session commands for node n1:
// alice-vpn kills cleanly, any other CN is already gone.
func fakeOVPNKillAgent(t *testing.T, s *Server) (chan map[string]string, func()) {
	t.Helper()
	conn := s.hub.register("n1")
	got := make(chan map[string]string, 4)
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case m := <-conn.out:
				cmd := m.GetCommand()
				if cmd == nil || cmd.Kind != "ovpn_kill_session" {
					continue
				}
				got <- cmd.Args
				if cmd.Args["cn"] == "alice-vpn" {
					s.hub.resolve("n1", &polarisv1.CommandResult{Id: cmd.Id, Ok: true})
				} else {
					s.hub.resolve("n1", &polarisv1.CommandResult{Id: cmd.Id, Ok: false, Error: "openvpn session not found"})
				}
			}
		}
	}()
	return got, func() { close(stop); s.hub.unregister(conn) }
}

func TestOVPNKillSessionEndpoint(t *testing.T) {
	s, c, _ := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	got, stop := fakeOVPNKillAgent(t, s)
	defer stop()

	// Happy path: the command is dispatched with the exact
	// (node, inbound, CN) triple.
	code, out := c.do("POST", "/openvpn/sessions/kill", map[string]any{
		"nodeId": "n1", "inboundId": "o1", "cn": "alice-vpn",
	})
	if code != 200 || out["ok"] != true {
		t.Fatalf("kill: %d %v", code, out)
	}
	select {
	case args := <-got:
		if args["inbound_id"] != "o1" || args["cn"] != "alice-vpn" {
			t.Fatalf("dispatched args = %v", args)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("kill command never dispatched")
	}

	// Session already gone on the daemon: 404, not a success.
	code, out = c.do("POST", "/openvpn/sessions/kill", map[string]any{
		"nodeId": "n1", "inboundId": "o1", "cn": "ghost",
	})
	if code != 404 || out["error"] == nil {
		t.Fatalf("gone kill: %d %v, want 404 with error", code, out)
	}

	// Wrong node for the inbound: rejected before any dispatch.
	code, _ = c.do("POST", "/openvpn/sessions/kill", map[string]any{
		"nodeId": "other-node", "inboundId": "o1", "cn": "alice-vpn",
	})
	if code != 400 {
		t.Fatalf("node mismatch: %d, want 400", code)
	}

	// Unknown inbound: 404 from the lookup.
	code, _ = c.do("POST", "/openvpn/sessions/kill", map[string]any{
		"nodeId": "n1", "inboundId": "nope", "cn": "alice-vpn",
	})
	if code != 404 {
		t.Fatalf("unknown inbound: %d, want 404", code)
	}

	// Missing CN: 400.
	code, _ = c.do("POST", "/openvpn/sessions/kill", map[string]any{
		"nodeId": "n1", "inboundId": "o1",
	})
	if code != 400 {
		t.Fatalf("missing cn: %d, want 400", code)
	}
}

// Offline node: the command cannot be delivered, so the endpoint
// fails honestly (502) instead of reporting a disconnect.
func TestOVPNKillSessionOfflineNode(t *testing.T) {
	_, c, _ := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	code, out := c.do("POST", "/openvpn/sessions/kill", map[string]any{
		"nodeId": "n1", "inboundId": "o1", "cn": "alice-vpn",
	})
	if code != 502 || out["error"] == nil {
		t.Fatalf("offline kill: %d %v, want 502 with error", code, out)
	}
}

// The kill endpoint is admin-only: a read-only staff role is
// rejected by the role guard, like the batch endpoint.
func TestOVPNKillSessionForbiddenForViewerStaff(t *testing.T) {
	_, owner, _ := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	viewer, _ := staffLogin(t, owner, "staff-viewer", "viewer", []string{"n1"})
	code, _ := viewer.do("POST", "/openvpn/sessions/kill", map[string]any{
		"nodeId": "n1", "inboundId": "o1", "cn": "alice-vpn",
	})
	if code != 403 {
		t.Fatalf("viewer kill: %d, want 403", code)
	}
}
