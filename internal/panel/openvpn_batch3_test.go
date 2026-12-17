package panel

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN batch 3: portal section, .ovpn assembly/download with
// first-use issuance, and CA rotation with parallel trust.

func ovpnBatch3Fixture(t *testing.T) (*Server, string, *store.User, []byte) {
	t.Helper()
	s, srv, c := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	serverKey, err := pki.TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com",
		AgentFeatures: store.NewJSON([]string{model.VPNOpenVPNFeature})})
	db.Create(&store.Inbound{
		ID: "o1", NodeID: "n1", Tag: "ovpn-jp", Core: model.CoreOpenVPN, Port: 1194, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{
			Type: model.ProtoOpenVPN, VPNPoolV4: "10.11.0.0/24",
			OVPNTLSServerKey: s.st.Box.Seal(string(serverKey)),
		}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	_, alice := c.do("POST", "/users", map[string]any{"username": "alice", "email": "alice@example.com", "nodeIds": []string{"n1"}})
	aliceID := alice["id"].(string)
	if code, out := c.do("PUT", "/users/"+aliceID, map[string]any{
		"username": "alice", "vpnUsername": "alice-vpn", "vpnPassword": "secret-1",
	}); code != 200 {
		t.Fatalf("set VPN credentials: %d %v", code, out)
	}
	var u store.User
	if err := db.First(&u, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	return s, srv.URL, &u, serverKey
}

func TestOVPNPortalDownloadAutoIssues(t *testing.T) {
	s, base, alice, serverKey := ovpnBatch3Fixture(t)
	c := portalGameClient(t, base, s, alice)

	code, body := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(body, "alice-vpn") || !strings.Contains(body, "OpenVPN") {
		t.Fatalf("vpn page: %d", code)
	}
	code, profile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("download: %d %s", code, profile)
	}
	for _, want := range []string{"<ca>", "<cert>", "<key>", "<tls-crypt-v2>", "remote jp.example.com 1194", "client\n"} {
		if !strings.Contains(profile, want) {
			t.Fatalf("profile missing %q", want)
		}
	}
	cert, err := s.activeOVPNCert(alice.ID)
	if err != nil || cert == nil {
		t.Fatalf("cert not auto-issued: %v", err)
	}
	// The wrapped client key in the profile must unwrap with the
	// inbound server key back to the stored Kc material.
	start := strings.Index(profile, "<tls-crypt-v2>") + len("<tls-crypt-v2>")
	end := strings.Index(profile, "</tls-crypt-v2>")
	kc, err := pki.UnwrapTLSCryptClientKey(serverKey, []byte(strings.TrimSpace(profile[start:end])))
	if err != nil {
		t.Fatalf("unwrap profile client key: %v", err)
	}
	if string(kc) != s.st.Box.MustOpen(cert.TLSCryptKeyEnc) {
		t.Fatal("profile client key does not match the stored Kc")
	}
	// Second download reuses the same certificate.
	code, profile2 := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK || profile2 != profile {
		t.Fatal("second download should return the identical profile")
	}
}

func TestOVPNPortalHiddenWithoutVPNIdentity(t *testing.T) {
	s, srv, c := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob"})
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", bob["id"].(string)).Error; err != nil {
		t.Fatal(err)
	}
	pc := portalGameClient(t, srv.URL, s, &u)
	code, _ := pc.req("GET", "/u/vpn", nil, false)
	if code != http.StatusFound {
		t.Fatalf("user without VPN identity should be redirected, got %d", code)
	}
}

func TestOVPNCAInfoAndRotation(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	code, info := c.do("GET", "/settings/vpn-ca", nil)
	if code != 200 || info["fingerprint"] == "" || info["previous"] != nil {
		t.Fatalf("ca info: %d %v", code, info)
	}
	if code, out := c.do("POST", "/settings/vpn-ca/rotate", nil); code != 200 {
		t.Fatalf("rotate: %d %v", code, out)
	}
	if bundle := s.ovpnTrustBundlePEM(); strings.Count(bundle, "BEGIN CERTIFICATE") != 2 {
		t.Fatalf("bundle should trust two CAs during rotation:\n%s", bundle)
	}
	if code, out := c.do("POST", "/settings/vpn-ca/rotate", nil); code == 200 {
		t.Fatalf("second rotation must be refused while a predecessor is trusted: %v", out)
	}
	// New issuance now comes from the new CA.
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("issue after rotation: %d %v", code, out)
	}
	cert, err := s.activeOVPNCert(aliceID)
	if err != nil || cert == nil {
		t.Fatalf("cert after rotation: %v", err)
	}
	ca, _, err := s.ovpnCA()
	if err != nil {
		t.Fatal(err)
	}
	if !certIssuedBy(cert.CertPEM, ca) {
		t.Fatal("post-rotation cert not issued by the new CA")
	}
	if crl, err := s.ovpnCRLCombined(); err != nil || !strings.Contains(crl, "BEGIN X509 CRL") {
		t.Fatalf("combined CRL: %v", err)
	}
	if code, out := c.do("DELETE", "/settings/vpn-ca/previous", nil); code != 200 {
		t.Fatalf("retire: %d %v", code, out)
	}
	if bundle := s.ovpnTrustBundlePEM(); strings.Count(bundle, "BEGIN CERTIFICATE") != 1 {
		t.Fatal("bundle should trust one CA after retirement")
	}
}

func TestOVPNStaticIPAllocationStable(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	// Enable static allocation on the fixture inbound.
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&in)
	m.Protocol.OVPNStaticIP = true
	in.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&in).Error; err != nil {
		t.Fatal(err)
	}
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	spec1 := specInbound(t, s, "o1")
	if len(spec1.Users) != 1 || spec1.Users[0].VPNStaticIP != "10.11.0.2" {
		t.Fatalf("first allocation = %+v", spec1.Users)
	}
	spec2 := specInbound(t, s, "o1")
	if spec2.Users[0].VPNStaticIP != "10.11.0.2" {
		t.Fatalf("allocation not stable: %q", spec2.Users[0].VPNStaticIP)
	}
	// A second user takes the next address.
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)
	if code, out := c.do("PUT", "/users/"+bobID, map[string]any{
		"username": "bob", "vpnUsername": "bob-vpn", "vpnPassword": "secret-2",
	}); code != 200 {
		t.Fatalf("bob credentials: %d %v", code, out)
	}
	if code, out := c.do("POST", "/users/"+bobID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("bob issue: %d %v", code, out)
	}
	spec3 := specInbound(t, s, "o1")
	got := map[string]string{}
	for _, u := range spec3.Users {
		got[u.VPNUsername] = u.VPNStaticIP
	}
	if got["alice-vpn"] != "10.11.0.2" || got["bob-vpn"] != "10.11.0.3" {
		t.Fatalf("allocations = %v", got)
	}
}

func TestOVPNStaticIPReleasedOnRevoke(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&in)
	m.Protocol.OVPNStaticIP = true
	in.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&in).Error; err != nil {
		t.Fatal(err)
	}
	issue := func(id string) {
		t.Helper()
		if code, out := c.do("POST", "/users/"+id+"/ovpn-cert", nil); code != 200 {
			t.Fatalf("issue %s: %d %v", id, code, out)
		}
	}
	alloc := func() map[string]string {
		spec := specInbound(t, s, "o1")
		got := map[string]string{}
		for _, u := range spec.Users {
			got[u.VPNUsername] = u.VPNStaticIP
		}
		return got
	}
	issue(aliceID)
	// Allocate alice's address in its own spec build, like
	// TestOVPNStaticIPAllocationStable: within one build the order
	// users are visited is the spec's, which is not an allocation
	// guarantee — the guarantee is lowest-free at first sight.
	if got := alloc(); got["alice-vpn"] != "10.11.0.2" {
		t.Fatalf("alice first allocation = %v", got)
	}
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)
	if code, out := c.do("PUT", "/users/"+bobID, map[string]any{
		"username": "bob", "vpnUsername": "bob-vpn", "vpnPassword": "secret-2",
	}); code != 200 {
		t.Fatalf("bob credentials: %d %v", code, out)
	}
	issue(bobID)
	if got := alloc(); got["alice-vpn"] != "10.11.0.2" || got["bob-vpn"] != "10.11.0.3" {
		t.Fatalf("allocations = %v", got)
	}

	// Revoking alice's device releases her pinned address...
	if code, out := c.do("DELETE", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("revoke: %d %v", code, out)
	}
	var n int64
	if err := s.st.DB.Model(&store.OVPNStaticIP{}).Where("user_id = ?", aliceID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("static rows after revoke = %d, want 0", n)
	}
	// ...so a fresh issue takes the lowest free address again
	// (.2, not .4), while bob keeps his.
	issue(aliceID)
	if got := alloc(); got["alice-vpn"] != "10.11.0.2" || got["bob-vpn"] != "10.11.0.3" {
		t.Fatalf("allocations after re-issue = %v", got)
	}

	// A deliberate reissue of the live device keeps its address.
	var alice store.User
	if err := s.st.DB.First(&alice, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.reissueOVPNCertForDevice(&alice, ""); err != nil {
		t.Fatal(err)
	}
	if got := alloc(); got["alice-vpn"] != "10.11.0.2" {
		t.Fatalf("allocations after live reissue = %v", got)
	}
}
