package panel

import (
	"encoding/json"
	"net/http"
	"testing"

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
