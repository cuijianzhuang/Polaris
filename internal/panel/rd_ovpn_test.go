package panel

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// The OpenVPN carriage of remote desktop (design §6): with the WG
// inbound's client-to-client off, resolution falls back to an
// OpenVPN inbound both devices hold certs on and whose inter-client
// policy is open; sessions on it are born with path ovpn-relay.
func TestRDSessionOverOpenVPN(t *testing.T) {
	s, _, c := newAdminClient(t)
	base := c.base
	serverKey, err := pki.TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com"})
	db.Create(&store.Inbound{
		ID: "w1", NodeID: "n1", Tag: "wg-jp", Core: model.CoreWireGuard, Port: 51820, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{
			Type: model.ProtoWireGuard, VPNPoolV4: "10.66.0.0/24",
			WGClientToClient: false, // WG carriage closed on purpose
		}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	db.Create(&store.Inbound{
		ID: "o1", NodeID: "n1", Tag: "ovpn-jp", Core: model.CoreOpenVPN, Port: 1194, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{
			Type: model.ProtoOpenVPN, VPNPoolV4: "10.11.0.0/24",
			OVPNClientToClient: true,
			OVPNTLSServerKey:   s.st.Box.Seal(string(serverKey)),
		}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	mkUser := func(name string) string {
		_, out := c.do("POST", "/users", map[string]any{
			"username": name, "email": name + "@example.com", "nodeIds": []string{"n1"},
		})
		id := out["id"].(string)
		if code, out := c.do("PUT", "/users/"+id, map[string]any{
			"username": name, "vpnUsername": name + "-vpn", "vpnPassword": "secret-1",
		}); code != 200 {
			t.Fatalf("vpn creds %s: %d %v", name, code, out)
		}
		return id
	}
	alice := rdCast{userID: mkUser("alice")}
	bob := rdCast{userID: mkUser("bob")}
	alice.token, alice.deviceID, _ = wgRegisterDevice(t, c, alice.userID, "alice-pc")
	bob.token, bob.deviceID, _ = wgRegisterDevice(t, c, bob.userID, "bob-pc")
	// Both devices hold certs on the OpenVPN inbound.
	for _, dev := range []rdCast{alice, bob} {
		if code, out := c.do("POST", "/users/"+dev.userID+"/ovpn-cert", map[string]any{"deviceId": dev.deviceID}); code != 200 {
			t.Fatalf("issue cert %s: %d %v", dev.userID, code, out)
		}
	}
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	if code, out := rdSetHost(t, base, bob, map[string]any{"allowHost": true}); code != 200 {
		t.Fatalf("host declare: %d %v", code, out)
	}
	// No inbound named: WG is closed, so the OpenVPN carriage wins
	// and the session is born an ovpn-relay.
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	if code != 200 || out["status"] != "pending" || out["path"] != "ovpn-relay" || out["inboundId"] != "o1" {
		t.Fatalf("ovpn initiate: %d %v", code, out)
	}
	sid := out["id"].(string)
	// Pinning the closed WG inbound explicitly is a hard refusal.
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"inboundId": "w1"}); code != 403 || out["code"] != "host_not_reachable" {
		t.Fatalf("pinned closed WG inbound: %d %v", code, out)
	}
	// The host accepts over the same control plane; path reports
	// on the OpenVPN carriage only ever say ovpn-relay.
	if code, out := wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/respond", map[string]any{"accept": true}); code != 200 || out["status"] != "accepted" {
		t.Fatalf("respond: %d %v", code, out)
	}
	if code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+sid+"/report", map[string]any{"path": "wg-direct"}); code != 400 {
		t.Fatalf("wg path on an ovpn session: %d %v", code, out)
	}
	if code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+sid+"/report", map[string]any{"path": "ovpn-relay"}); code != 200 || out["path"] != "ovpn-relay" {
		t.Fatalf("ovpn report: %d %v", code, out)
	}
}
