package panel

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// VPN batch 1 (design vpn-protocols): the spec builder serves only
// credentialed main identities on strongSwan inbounds, and fails
// closed when the node lacks the agent feature or the inbound lacks
// a certificate.
func vpnFixture(t *testing.T, features []string, withCert bool) (*Server, *apiClient, string) {
	t.Helper()
	s, _, c := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", AgentFeatures: store.NewJSON(features)})
	if withCert {
		db.Create(&store.Certificate{ID: "cert1", Domain: "jp.example.com", Provider: "selfsigned", Cert: "CERTPEM", Key: s.st.Box.Seal("KEYPEM")})
	}
	certID := ""
	if withCert {
		certID = "cert1"
	}
	db.Create(&store.Inbound{
		ID: "v1", NodeID: "n1", Tag: "ikev2-jp", Core: model.CoreStrongswan, Port: 500, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoIKEv2, VPNPoolV4: "10.9.0.0/24"}),
		Security: store.NewJSON(model.SecuritySpec{Type: model.SecTLS, ServerName: "jp.example.com", CertificateID: certID}),
	})
	_, alice := c.do("POST", "/users", map[string]any{"username": "alice", "nodeIds": []string{"n1"}})
	aliceID := alice["id"].(string)
	code, out := c.do("PUT", "/users/"+aliceID, map[string]any{
		"username": "alice", "vpnUsername": "alice-vpn", "vpnPassword": "secret-1",
	})
	if code != 200 {
		t.Fatalf("set alice VPN credentials: %d %v", code, out)
	}
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	_ = bob
	return s, c, aliceID
}

func specInbound(t *testing.T, s *Server, id string) *model.Inbound {
	t.Helper()
	spec, err := s.BuildSpec("n1")
	if err != nil {
		t.Fatal(err)
	}
	for i := range spec.Inbounds {
		if spec.Inbounds[i].ID == id {
			return &spec.Inbounds[i]
		}
	}
	return nil
}

func TestVPNSpecServesCredentialedUsersOnly(t *testing.T) {
	s, _, aliceID := vpnFixture(t, []string{model.VPNIKEv2Feature}, true)
	in := specInbound(t, s, "v1")
	if in == nil {
		t.Fatal("VPN inbound missing from spec")
	}
	if in.Security.CertPEM != "CERTPEM" {
		t.Fatalf("cert not resolved into spec: %q", in.Security.CertPEM)
	}
	if len(in.Users) != 1 || in.Users[0].ID != aliceID {
		t.Fatalf("spec users = %+v, want only alice", in.Users)
	}
	u := in.Users[0]
	if u.VPNUsername != "alice-vpn" || u.VPNPassword != "secret-1" {
		t.Fatalf("VPN credentials not carried into spec: %+v", u)
	}
}

func TestVPNSpecFailsClosed(t *testing.T) {
	s, _, _ := vpnFixture(t, nil, true)
	if in := specInbound(t, s, "v1"); in != nil {
		t.Fatal("inbound dispatched to a node without vpn-ikev2-v1")
	}
	s2, _, _ := vpnFixture(t, []string{model.VPNIKEv2Feature}, false)
	if in := specInbound(t, s2, "v1"); in != nil {
		t.Fatal("IKEv2 inbound without a certificate was dispatched")
	}
}

func TestVPNUsernameUniquenessAndClear(t *testing.T) {
	s, c, aliceID := vpnFixture(t, []string{model.VPNIKEv2Feature}, true)
	_, bob := c.do("GET", "/users", nil)
	_ = bob
	// A second user cannot take alice's VPN username.
	_, carol := c.do("POST", "/users", map[string]any{"username": "carol"})
	carolID := carol["id"].(string)
	code, out := c.do("PUT", "/users/"+carolID, map[string]any{
		"username": "carol", "vpnUsername": "alice-vpn", "vpnPassword": "secret-2",
	})
	if code == 200 {
		t.Fatalf("duplicate VPN username accepted: %v", out)
	}
	// Clearing removes alice from the served set.
	code, out = c.do("PUT", "/users/"+aliceID, map[string]any{"username": "alice", "vpnClear": true})
	if code != 200 {
		t.Fatalf("clear VPN credentials: %d %v", code, out)
	}
	in := specInbound(t, s, "v1")
	if in == nil {
		t.Fatal("VPN inbound missing from spec")
	}
	if len(in.Users) != 0 {
		t.Fatalf("cleared user still served: %+v", in.Users)
	}
}

func TestVPNL2TPSpecGating(t *testing.T) {
	mk := func(t *testing.T, features []string, psk string) *Server {
		s, _, _ := newAdminClient(t)
		db := s.st.DB
		db.Create(&store.Node{ID: "n1", Name: "line-jp", AgentFeatures: store.NewJSON(features)})
		db.Create(&store.Inbound{
			ID: "l1", NodeID: "n1", Tag: "l2tp-jp", Core: model.CoreStrongswan, Port: 1701, Enabled: true,
			Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoL2TP, VPNPSK: s.st.Box.Seal(psk), VPNPoolV4: "10.10.0.0/24"}),
		})
		return s
	}
	if in := specInbound(t, mk(t, []string{model.VPNL2TPFeature}, "sharedsecret"), "l1"); in == nil {
		t.Fatal("L2TP inbound with the feature and a PSK must be dispatched")
	} else if in.Protocol.VPNPSK != "sharedsecret" {
		t.Fatalf("spec PSK = %q, want unsealed", in.Protocol.VPNPSK)
	}
	if in := specInbound(t, mk(t, []string{model.VPNIKEv2Feature}, "sharedsecret"), "l1"); in != nil {
		t.Fatal("L2TP inbound must fail closed without vpn-l2tp-v1")
	}
	if in := specInbound(t, mk(t, []string{model.VPNL2TPFeature}, ""), "l1"); in != nil {
		t.Fatal("L2TP inbound without a PSK must fail closed")
	}
}

func TestVPNIPSecSpecGating(t *testing.T) {
	mk := func(t *testing.T, features []string, psk string) *Server {
		s, _, _ := newAdminClient(t)
		db := s.st.DB
		db.Create(&store.Node{ID: "n1", Name: "line-jp", AgentFeatures: store.NewJSON(features)})
		db.Create(&store.Inbound{
			ID: "x1", NodeID: "n1", Tag: "ipsec-jp", Core: model.CoreStrongswan, Port: 500, Enabled: true,
			Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoIPSec, VPNPSK: s.st.Box.Seal(psk), VPNPoolV4: "10.11.0.0/24"}),
		})
		return s
	}
	if in := specInbound(t, mk(t, []string{model.VPNIKEv2Feature}, "groupsecret"), "x1"); in == nil {
		t.Fatal("IPsec inbound with the strongSwan feature and a PSK must be dispatched")
	}
	if in := specInbound(t, mk(t, []string{model.VPNIKEv2Feature}, ""), "x1"); in != nil {
		t.Fatal("IPsec inbound without a PSK must fail closed")
	}
	if in := specInbound(t, mk(t, nil, "groupsecret"), "x1"); in != nil {
		t.Fatal("IPsec inbound must fail closed without the strongSwan capability")
	}
}
