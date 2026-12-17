package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN batch 1 (design openvpn-module): cert issuance, spec
// material resolution and CRL revocation, end to end at panel level.
func ovpnFixture(t *testing.T, features []string) (*Server, *apiClient, string) {
	t.Helper()
	s, _, c := newAdminClient(t)
	db := s.st.DB
	serverKey, err := pki.TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com", AgentFeatures: store.NewJSON(features)})
	db.Create(&store.Inbound{
		ID: "o1", NodeID: "n1", Tag: "ovpn-jp", Core: model.CoreOpenVPN, Port: 1194, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{
			Type: model.ProtoOpenVPN, VPNPoolV4: "10.11.0.0/24",
			OVPNTLSServerKey: s.st.Box.Seal(string(serverKey)),
		}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	_, alice := c.do("POST", "/users", map[string]any{"username": "alice", "nodeIds": []string{"n1"}})
	aliceID := alice["id"].(string)
	code, out := c.do("PUT", "/users/"+aliceID, map[string]any{
		"username": "alice", "vpnUsername": "alice-vpn", "vpnPassword": "secret-1",
	})
	if code != 200 {
		t.Fatalf("set alice VPN credentials: %d %v", code, out)
	}
	return s, c, aliceID
}

func TestOVPNIssueSpecRevoke(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})

	// No cert yet: the user is not served on the openvpn inbound.
	in := specInbound(t, s, "o1")
	if in == nil {
		t.Fatal("openvpn inbound missing from spec")
	}
	if len(in.Users) != 0 {
		t.Fatalf("uncertified user served: %+v", in.Users)
	}
	if in.Security.CACertPEM == "" || in.Security.CertPEM == "" || in.Security.CRLPEM == "" {
		t.Fatal("spec missing CA / server cert / CRL material")
	}
	if !strings.Contains(in.Security.CertPEM, "CERTIFICATE") {
		t.Fatal("server cert is not PEM")
	}
	firstCRL := in.Security.CRLPEM

	// Issue, then the user appears under her cert CN.
	code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil)
	if code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	// A second issue while one is live is refused.
	code, _ = c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil)
	if code == 200 {
		t.Fatal("double issue must be refused")
	}
	in = specInbound(t, s, "o1")
	if len(in.Users) != 1 || in.Users[0].VPNUsername != "alice-vpn" {
		t.Fatalf("spec users after issue = %+v", in.Users)
	}
	if in.Security.CRLPEM != firstCRL {
		t.Fatal("CRL bytes changed without a revocation (spec churn)")
	}

	// Revoke: user disappears and the CRL changes (serial listed).
	code, _ = c.do("DELETE", "/users/"+aliceID+"/ovpn-cert", nil)
	if code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	in = specInbound(t, s, "o1")
	if len(in.Users) != 0 {
		t.Fatalf("revoked user still served: %+v", in.Users)
	}
	if in.Security.CRLPEM == firstCRL {
		t.Fatal("CRL did not change after revocation")
	}
}

func TestOVPNCertpassSpecCarriesPassword(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	// Switch the inbound to certpass mode.
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&in)
	m.Protocol.OVPNMode = "certpass"
	in.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&in).Error; err != nil {
		t.Fatal(err)
	}
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	spec := specInbound(t, s, "o1")
	if len(spec.Users) != 1 || spec.Users[0].VPNPassword != "secret-1" {
		t.Fatalf("certpass spec users = %+v, want alice with her VPN password", spec.Users)
	}
}

func TestOVPNSpecFailsClosed(t *testing.T) {
	s, _, _ := ovpnFixture(t, nil)
	if in := specInbound(t, s, "o1"); in != nil {
		t.Fatal("openvpn inbound dispatched without vpn-openvpn-v1")
	}
}
