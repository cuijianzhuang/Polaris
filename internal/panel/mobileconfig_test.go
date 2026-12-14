package panel

import (
	"encoding/base64"
	"encoding/xml"
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// VPN batch 4 remainder (design D7): mobileconfig generation for the
// three system-VPN protocols, with self-signed pinning.

func mobileconfigFixture(t *testing.T) (*Server, string, *store.User) {
	t.Helper()
	s, srv, c := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com",
		AgentFeatures: store.NewJSON([]string{model.VPNIKEv2Feature, model.VPNL2TPFeature})})
	db.Create(&store.Inbound{
		ID: "k1", NodeID: "n1", Tag: "ike-jp", Core: model.CoreStrongswan, Port: 500, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoIKEv2, VPNPoolV4: "10.12.0.0/24"}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	db.Create(&store.Inbound{
		ID: "l1", NodeID: "n1", Tag: "l2tp-jp", Core: model.CoreStrongswan, Port: 1701, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoL2TP, VPNPoolV4: "10.13.0.0/24", VPNPSK: s.st.Box.Seal("psk-line-1")}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	_, alice := c.do("POST", "/users", map[string]any{"username": "alice", "email": "alice@example.com", "nodeIds": []string{"n1"}})
	aliceID := alice["id"].(string)
	if code, out := c.do("PUT", "/users/"+aliceID, map[string]any{
		"username": "alice", "vpnUsername": "alice-vpn", "vpnPassword": "secret-1",
	}); code != 200 {
		t.Fatalf("credentials: %d %v", code, out)
	}
	var u store.User
	if err := db.First(&u, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	return s, srv.URL, &u
}

func assertPlistWellFormed(t *testing.T, body string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(body))
	for {
		_, err := dec.Token()
		if err != nil {
			if err.Error() == "EOF" {
				return
			}
			t.Fatalf("profile is not well-formed XML: %v", err)
		}
	}
}

func TestMobileconfigIKEv2AndL2TP(t *testing.T) {
	s, base, alice := mobileconfigFixture(t)
	c := portalGameClient(t, base, s, alice)

	code, page := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "/u/vpn/mobileconfig/k1") || !strings.Contains(page, "psk-line-1") {
		t.Fatalf("vpn page lacks profile link or PSK: %d", code)
	}

	code, prof := c.req("GET", "/u/vpn/mobileconfig/k1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("ikev2 profile: %d", code)
	}
	assertPlistWellFormed(t, prof)
	for _, want := range []string{"<string>IKEv2</string>", "<string>jp.example.com</string>", "<string>alice-vpn</string>", "ExtendedAuthEnabled"} {
		if !strings.Contains(prof, want) {
			t.Fatalf("ikev2 profile missing %q", want)
		}
	}
	if strings.Contains(prof, "secret-1") {
		t.Fatal("profile must never embed the VPN password")
	}

	code, prof = c.req("GET", "/u/vpn/mobileconfig/l1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("l2tp profile: %d", code)
	}
	assertPlistWellFormed(t, prof)
	wantPSK := base64.StdEncoding.EncodeToString([]byte("psk-line-1"))
	if !strings.Contains(prof, "<string>L2TP</string>") || !strings.Contains(prof, wantPSK) {
		t.Fatal("l2tp profile missing type or shared secret")
	}
}

func TestMobileconfigSelfSignedPinning(t *testing.T) {
	s, base, alice := mobileconfigFixture(t)
	cert, err := s.issueSelfSigned("203.0.113.7")
	if err != nil {
		t.Fatal(err)
	}
	s.st.DB.Create(&store.Inbound{
		ID: "k2", NodeID: "n1", Tag: "ike-line", Core: model.CoreStrongswan, Port: 500, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoIKEv2, VPNPoolV4: "10.14.0.0/24", VPNSelfSigned: true}),
		Security: store.NewJSON(model.SecuritySpec{ServerName: "203.0.113.7", CertificateID: cert.ID}),
	})
	c := portalGameClient(t, base, s, alice)
	code, prof := c.req("GET", "/u/vpn/mobileconfig/k2", nil, false)
	if code != http.StatusOK {
		t.Fatalf("self-signed profile: %d", code)
	}
	assertPlistWellFormed(t, prof)
	if !strings.Contains(prof, "com.apple.security.root") || !strings.Contains(prof, "ServerCertificateIssuerCommonName") {
		t.Fatal("self-signed profile must embed the root payload and pin the issuer")
	}
}

func TestMobileconfigEntitlementGate(t *testing.T) {
	s, base, _ := mobileconfigFixture(t)
	bob := &store.User{ID: "mc-bob", Username: "bob", Email: "bob@example.com",
		UUID: "uuid-mc-bob", Password: "pw", SubToken: "subtok-mc-bob-00000001",
		VPNUsername: "bob-vpn", Status: "active"}
	if err := s.st.DB.Create(bob).Error; err != nil {
		t.Fatal(err)
	}
	c := portalGameClient(t, base, s, bob)
	code, _ := c.req("GET", "/u/vpn/mobileconfig/k1", nil, false)
	if code != http.StatusForbidden {
		t.Fatalf("unentitled user should get 403, got %d", code)
	}
}
