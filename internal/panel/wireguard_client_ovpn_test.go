package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// The client's mesh page lists entitled OpenVPN inbounds next to
// the WireGuard ones and fetches the profile for the picked node
// through the device token.
func TestWGClientOVPNMeshNodes(t *testing.T) {
	s, _, c, aliceID, _, carolID := wgClientFixture(t)
	base := c.base
	db := s.st.DB
	serverKey, err := pki.TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}
	mkInbound := func(id, nodeID, tag string, port int) {
		db.Create(&store.Inbound{
			ID: id, NodeID: nodeID, Tag: tag, Core: model.CoreOpenVPN, Port: port, Enabled: true,
			Protocol: store.NewJSON(model.ProtocolSpec{
				Type: model.ProtoOpenVPN, VPNPoolV4: "10.11.0.0/24",
				OVPNTLSServerKey: s.st.Box.Seal(string(serverKey)),
			}),
			Security: store.NewJSON(model.SecuritySpec{}),
		})
	}
	mkInbound("o1", "n1", "ovpn-jp", 1194)
	db.Create(&store.Node{ID: "n2", Name: "line-us", Domain: "us.example.com"})
	mkInbound("o2", "n2", "ovpn-us", 1195)
	if code, out := c.do("PUT", "/users/"+aliceID, map[string]any{
		"username": "alice", "vpnUsername": "alice-vpn", "vpnPassword": "secret-1",
	}); code != 200 {
		t.Fatalf("set VPN credentials: %d %v", code, out)
	}
	aTok, _, _ := wgRegisterDevice(t, c, aliceID, "alice-pc")

	code, out := wgDevDo(t, base, aTok, "GET", "/wg-client/ovpn-inbounds", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, out)
	}
	ins, _ := out["inbounds"].([]any)
	if len(ins) != 1 {
		t.Fatalf("want exactly the entitled inbound, got %v", out)
	}
	row, _ := ins[0].(map[string]any)
	if row["inboundId"] != "o1" || row["tag"] != "ovpn-jp" || row["host"] != "jp.example.com" || row["transport"] != "udp" {
		t.Fatalf("row mismatch: %v", row)
	}

	// Profile for the entitled inbound: assembled + cert auto-issued.
	code, out = wgDevDo(t, base, aTok, "POST", "/wg-client/ovpn-profile", map[string]any{"inboundId": "o1"})
	if code != 200 {
		t.Fatalf("profile: %d %v", code, out)
	}
	profile, _ := out["profile"].(string)
	for _, want := range []string{"<ca>", "<cert>", "<key>", "remote jp.example.com 1194"} {
		if !strings.Contains(profile, want) {
			t.Fatalf("profile missing %q", want)
		}
	}
	if cert, err := s.activeOVPNCert(aliceID); err != nil || cert == nil {
		t.Fatalf("cert not auto-issued: %v", err)
	}

	// Unentitled inbound and unentitled user are refused.
	if code, _ := wgDevDo(t, base, aTok, "POST", "/wg-client/ovpn-profile", map[string]any{"inboundId": "o2"}); code != 403 {
		t.Fatalf("unentitled inbound: got %d, want 403", code)
	}
	cTok, _, _ := wgRegisterDevice(t, c, carolID, "carol-pc")
	code, out = wgDevDo(t, base, cTok, "GET", "/wg-client/ovpn-inbounds", nil)
	if code != 200 || len(out["inbounds"].([]any)) != 0 {
		t.Fatalf("carol list: %d %v", code, out)
	}
	if code, _ := wgDevDo(t, base, cTok, "POST", "/wg-client/ovpn-profile", map[string]any{"inboundId": "o1"}); code != 403 {
		t.Fatalf("carol profile: got %d, want 403", code)
	}
}
