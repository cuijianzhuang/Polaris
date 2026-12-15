package panel

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// OpenVPN module page roster (GET /openvpn/certs): issued certs show
// up joined with their owner, revocation flips the status, and users
// without a certificate never appear.

type ovpnRosterRow struct {
	UserID       string  `json:"userId"`
	Username     string  `json:"username"`
	VPNUsername  string  `json:"vpnUsername"`
	Serial       string  `json:"serial"`
	Status       string  `json:"status"`
	DeviceName   string  `json:"deviceName"`
	InboundCount int     `json:"inboundCount"`
	NotBefore    string  `json:"notBefore"`
	NotAfter     string  `json:"notAfter"`
	RevokedAt    *string `json:"revokedAt"`
}

func getOVPNRoster(t *testing.T, c *apiClient) []ovpnRosterRow {
	t.Helper()
	req, _ := http.NewRequest("GET", c.base+"/openvpn/certs", nil)
	req.Header.Set("Authorization", "Bearer "+c.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("roster status %d", resp.StatusCode)
	}
	var rows []ovpnRosterRow
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatalf("roster decode: %v", err)
	}
	return rows
}

func TestOVPNCertRoster(t *testing.T) {
	_, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})

	// Nobody holds a certificate yet: the roster is an empty array,
	// not null, and alice does not appear.
	rows := getOVPNRoster(t, c)
	if rows == nil || len(rows) != 0 {
		t.Fatalf("roster before issue = %+v, want empty", rows)
	}

	// A second user without a certificate must never appear either.
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)

	code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil)
	if code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	serial := out["ovpnCert"].(map[string]any)["serial"].(string)

	rows = getOVPNRoster(t, c)
	if len(rows) != 1 {
		t.Fatalf("roster after issue = %+v, want exactly alice", rows)
	}
	r := rows[0]
	if r.UserID != aliceID || r.Username != "alice" || r.VPNUsername != "alice-vpn" {
		t.Fatalf("roster row identity = %+v", r)
	}
	if r.Serial != serial || r.Status != "active" || r.RevokedAt != nil {
		t.Fatalf("roster row cert = %+v", r)
	}
	if r.NotBefore == "" || r.NotAfter == "" {
		t.Fatalf("roster row missing validity window: %+v", r)
	}
	// Alice is granted node n1, which hosts the one openvpn inbound.
	if r.InboundCount != 1 {
		t.Fatalf("roster inboundCount = %d, want 1", r.InboundCount)
	}
	for _, row := range rows {
		if row.UserID == bobID {
			t.Fatal("user without a certificate appeared in the roster")
		}
	}

	// Revoke: the row stays as the audit trail, status flips.
	if code, _ := c.do("DELETE", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	rows = getOVPNRoster(t, c)
	if len(rows) != 1 || rows[0].Status != "revoked" || rows[0].RevokedAt == nil {
		t.Fatalf("roster after revoke = %+v, want one revoked row", rows)
	}
}

type ovpnBatchResp struct {
	Results []struct {
		UserID   string `json:"userId"`
		Username string `json:"username"`
		OK       bool   `json:"ok"`
		Serial   string `json:"serial"`
		Error    string `json:"error"`
	} `json:"results"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
}

func postOVPNBatch(t *testing.T, c *apiClient, body map[string]any) (int, ovpnBatchResp) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", c.base+"/openvpn/certs/batch", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+c.tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out ovpnBatchResp
	if resp.StatusCode == 200 {
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("batch decode: %v", err)
		}
	}
	return resp.StatusCode, out
}

// issueForTestUser creates a user with a VPN identity and an issued
// certificate, returning the user id and the certificate serial.
func issueForTestUser(t *testing.T, c *apiClient, name string) (string, string) {
	t.Helper()
	_, u := c.do("POST", "/users", map[string]any{"username": name, "nodeIds": []string{"n1"}})
	id := u["id"].(string)
	if code, out := c.do("PUT", "/users/"+id, map[string]any{
		"username": name, "vpnUsername": name + "-vpn", "vpnPassword": "secret-1",
	}); code != 200 {
		t.Fatalf("set %s VPN credentials: %d %v", name, code, out)
	}
	code, out := c.do("POST", "/users/"+id+"/ovpn-cert", nil)
	if code != 200 {
		t.Fatalf("issue %s: %d %v", name, code, out)
	}
	return id, out["ovpnCert"].(map[string]any)["serial"].(string)
}

// Batch revoke over a mixed selection: the live certificate is
// revoked, the already-revoked one and the unknown id report
// per-row failures, and the batch as a whole still succeeds.
func TestOVPNBatchRevokeMixed(t *testing.T) {
	_, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("issue alice: %d %v", code, out)
	}
	bobID, _ := issueForTestUser(t, c, "bob")

	// Alice is revoked before the batch runs: her row must fail
	// without stopping bob's revocation.
	if code, _ := c.do("DELETE", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("pre-revoke alice: %d", code)
	}
	code, out := postOVPNBatch(t, c, map[string]any{
		"action": "revoke", "userIds": []string{aliceID, bobID, "no-such-user"},
	})
	if code != 200 {
		t.Fatalf("batch revoke: %d", code)
	}
	if out.Succeeded != 1 || out.Failed != 2 || len(out.Results) != 3 {
		t.Fatalf("batch summary = %+v", out)
	}
	byID := map[string]int{}
	for i, r := range out.Results {
		byID[r.UserID] = i
	}
	if out.Results[byID[aliceID]].OK || out.Results[byID[aliceID]].Error == "" {
		t.Fatalf("already-revoked row = %+v, want failure with reason", out.Results[byID[aliceID]])
	}
	if !out.Results[byID[bobID]].OK || out.Results[byID[bobID]].Serial == "" {
		t.Fatalf("live row = %+v, want ok with serial", out.Results[byID[bobID]])
	}
	if out.Results[byID["no-such-user"]].OK || out.Results[byID["no-such-user"]].Error == "" {
		t.Fatalf("unknown-id row = %+v, want failure with reason", out.Results[byID["no-such-user"]])
	}
	for _, r := range getOVPNRoster(t, c) {
		if r.Status != "revoked" {
			t.Fatalf("roster after batch revoke has non-revoked row: %+v", r)
		}
	}
}

// Batch reissue replaces the live certificate: the old serial ends
// up revoked and a new active certificate with a different serial
// appears.
func TestOVPNBatchReissue(t *testing.T) {
	_, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	_, out0 := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil)
	oldSerial := out0["ovpnCert"].(map[string]any)["serial"].(string)

	code, out := postOVPNBatch(t, c, map[string]any{
		"action": "reissue", "userIds": []string{aliceID},
	})
	if code != 200 || out.Succeeded != 1 || len(out.Results) != 1 {
		t.Fatalf("batch reissue: %d %+v", code, out)
	}
	newSerial := out.Results[0].Serial
	if !out.Results[0].OK || newSerial == "" || newSerial == oldSerial {
		t.Fatalf("reissue result = %+v, want ok with a fresh serial", out.Results[0])
	}
	rows := getOVPNRoster(t, c)
	if len(rows) != 2 {
		t.Fatalf("roster after reissue = %+v, want old + new rows", rows)
	}
	for _, r := range rows {
		if r.Serial == oldSerial && r.Status != "revoked" {
			t.Fatalf("old cert not revoked: %+v", r)
		}
		if r.Serial == newSerial && r.Status != "active" {
			t.Fatalf("new cert not active: %+v", r)
		}
	}
}

// An empty selection and an unknown action are client errors, not
// silent no-ops.
func TestOVPNBatchRejectsEmptyAndBadAction(t *testing.T) {
	_, c, _ := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	if code, _ := postOVPNBatch(t, c, map[string]any{"action": "revoke", "userIds": []string{}}); code != 400 {
		t.Fatalf("empty selection: %d, want 400", code)
	}
	if code, _ := postOVPNBatch(t, c, map[string]any{"action": "delete", "userIds": []string{"x"}}); code != 400 {
		t.Fatalf("bad action: %d, want 400", code)
	}
}

// The batch endpoint is owner-only like the rest of the roster
// mutations: a read-only staff role is rejected by the role guard.
func TestOVPNBatchForbiddenForViewerStaff(t *testing.T) {
	_, owner, _ := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	viewer, _ := staffLogin(t, owner, "staff-viewer", "viewer", []string{"n1"})
	if code, _ := postOVPNBatch(t, viewer, map[string]any{"action": "revoke", "userIds": []string{"x"}}); code != 403 {
		t.Fatalf("viewer batch revoke: %d, want 403", code)
	}
}

type ovpnSessionRow struct {
	UserID      string `json:"userId"`
	Username    string `json:"username"`
	VPNUsername string `json:"vpnUsername"`
	InboundID   string `json:"inboundId"`
	InboundTag  string `json:"inboundTag"`
	NodeID      string `json:"nodeId"`
	NodeName    string `json:"nodeName"`
	VirtualIP   string `json:"virtualIp"`
	LastSeen    string `json:"lastSeen"`
}

func getOVPNSessions(t *testing.T, c *apiClient) []ovpnSessionRow {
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
	var rows []ovpnSessionRow
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatalf("sessions decode: %v", err)
	}
	return rows
}

// OpenVPN module page sessions (GET /openvpn/sessions): derived from
// the agent online-IP reports — an entitled user reported on the
// inbound's node with an address inside the inbound's pool counts as
// connected; other addresses, unentitled users and stale reports do
// not.
func TestOVPNSessions(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})

	rows := getOVPNSessions(t, c)
	if rows == nil || len(rows) != 0 {
		t.Fatalf("sessions before any report = %+v, want empty", rows)
	}

	// Alice is reported on n1 with a tunnel address and a public
	// source address: only the tunnel address is a session.
	s.shared.setNodeIPs(aliceID, "n1", []string{"10.11.0.5", "203.0.113.9"}, time.Now())
	rows = getOVPNSessions(t, c)
	if len(rows) != 1 {
		t.Fatalf("sessions after report = %+v, want exactly one", rows)
	}
	r := rows[0]
	if r.UserID != aliceID || r.Username != "alice" || r.VPNUsername != "alice-vpn" {
		t.Fatalf("session identity = %+v", r)
	}
	if r.InboundID != "o1" || r.InboundTag != "ovpn-jp" || r.NodeID != "n1" || r.NodeName != "line-jp" {
		t.Fatalf("session target = %+v", r)
	}
	if r.VirtualIP != "10.11.0.5" || r.LastSeen == "" {
		t.Fatalf("session address = %+v", r)
	}

	// Bob holds a tunnel address on the same node but is not granted
	// the inbound: no session.
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob"})
	bobID := bob["id"].(string)
	s.shared.setNodeIPs(bobID, "n1", []string{"10.11.0.6"}, time.Now())
	if rows = getOVPNSessions(t, c); len(rows) != 1 {
		t.Fatalf("sessions with unentitled report = %+v, want still one", rows)
	}

	// A stale sighting (older than the online window) ends the
	// session.
	s.shared.setNodeIPs(aliceID, "n1", []string{"10.11.0.5"}, time.Now().Add(-2*time.Minute))
	if rows = getOVPNSessions(t, c); len(rows) != 0 {
		t.Fatalf("sessions after stale report = %+v, want empty", rows)
	}
}
