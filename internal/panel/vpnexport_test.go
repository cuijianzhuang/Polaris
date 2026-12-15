package panel

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// VPN client-config export: format builders, the protocol matrix,
// and both serving surfaces (portal self-service + admin on-behalf).

func TestVPNExportFormatsMatrix(t *testing.T) {
	want := map[model.Protocol][]string{
		model.ProtoIKEv2:   {"mobileconfig", "sswan", "ps1", "txt"},
		model.ProtoL2TP:    {"mobileconfig", "ps1", "txt"},
		model.ProtoIPSec:   {"mobileconfig", "txt"},
		model.ProtoOpenVPN: {"ovpn"},
		model.ProtoVLESS:   nil,
	}
	for proto, formats := range want {
		got := vpnExportFormats(proto)
		if len(got) != len(formats) {
			t.Fatalf("%s: got %v, want %v", proto, got, formats)
		}
		for i := range formats {
			if got[i] != formats[i] {
				t.Fatalf("%s: got %v, want %v", proto, got, formats)
			}
		}
	}
	// XAUTH must never offer a .sswan: the strongSwan Android app
	// only speaks IKEv2 and refuses IKEv1/PSK profiles.
	for _, f := range vpnExportFormats(model.ProtoIPSec) {
		if f == "sswan" || f == "ps1" {
			t.Fatalf("ipsec must not offer %s", f)
		}
	}
}

func exportFixtureParams() mobileconfigParams {
	return mobileconfigParams{
		NodeName: "line-jp", Tag: "ike-jp", InboundID: "k1",
		Proto: model.ProtoIKEv2, Host: "jp.example.com", RemoteID: "jp.example.com",
		Port: 500, Username: "alice-vpn", Password: "secret-1",
		DNS: []string{"1.1.1.1", "8.8.8.8"},
	}
}

func TestBuildSSWAN(t *testing.T) {
	out, err := buildSSWAN(exportFixtureParams())
	if err != nil {
		t.Fatal(err)
	}
	var prof sswanProfile
	if err := json.Unmarshal([]byte(out), &prof); err != nil {
		t.Fatalf("sswan is not valid JSON: %v", err)
	}
	if prof.UUID == "" || prof.Name != "line-jp" || prof.Type != "ikev2-eap" {
		t.Fatalf("bad header: %+v", prof)
	}
	if prof.Remote.Addr != "jp.example.com" || prof.Remote.ID != "jp.example.com" || prof.Remote.Port != 0 {
		t.Fatalf("bad remote: %+v", prof.Remote)
	}
	if prof.Local.EAPID != "alice-vpn" || prof.Local.SharedSecret != "secret-1" {
		t.Fatalf("bad local: %+v", prof.Local)
	}
	if prof.IKEProposal != "aes256-sha256-modp2048" || prof.ESPProposal != "aes256gcm16-sha256-modp2048" {
		t.Fatalf("bad proposals: %q / %q", prof.IKEProposal, prof.ESPProposal)
	}
	if len(prof.DNSServers) != 2 {
		t.Fatalf("dns servers lost: %v", prof.DNSServers)
	}
	if prof.Remote.Cert != "" {
		t.Fatal("no cert should be embedded without a self-signed inbound")
	}

	// Self-signed inbound: the server cert is pinned in the profile.
	p := exportFixtureParams()
	p.SelfDER = []byte{0x30, 0x03, 0x02, 0x01, 0x05}
	out, err = buildSSWAN(p)
	if err != nil {
		t.Fatal(err)
	}
	prof = sswanProfile{}
	if err := json.Unmarshal([]byte(out), &prof); err != nil {
		t.Fatal(err)
	}
	if prof.Remote.Cert != base64.StdEncoding.EncodeToString(p.SelfDER) {
		t.Fatalf("self-signed cert not pinned: %q", prof.Remote.Cert)
	}

	// Non-IKEv2 protocols are rejected.
	p = exportFixtureParams()
	p.Proto = model.ProtoIPSec
	if _, err := buildSSWAN(p); err == nil {
		t.Fatal("sswan for ipsec must be rejected")
	}
}

func TestBuildWinPS1(t *testing.T) {
	out, err := buildWinPS1(exportFixtureParams())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Add-VpnConnection", "Ikev2", "jp.example.com",
		"Set-VpnConnectionIPsecConfiguration",
		"GCMAES256", "AES256", "SHA256", "Group14", "PFS2048",
		"EapConfigXmlStream",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("ikev2 ps1 missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "secret-1") {
		t.Fatal("ps1 must not embed the VPN password")
	}

	p := exportFixtureParams()
	p.Proto = model.ProtoL2TP
	p.PSK = "psk-line-1"
	out, err = buildWinPS1(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Add-VpnConnection", "L2tp", "-L2tpPsk 'psk-line-1'", "MSChapv2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("l2tp ps1 missing %q:\n%s", want, out)
		}
	}

	p.Proto = model.ProtoIPSec
	if _, err := buildWinPS1(p); err == nil {
		t.Fatal("ps1 for ipsec must be rejected (no native Windows XAUTH client)")
	}
}

func TestBuildParamsTXT(t *testing.T) {
	out := buildParamsTXT(exportFixtureParams())
	for _, want := range []string{"IKEv2", "jp.example.com", "远程 ID", "alice-vpn", "secret-1", "1.1.1.1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("ikev2 txt missing %q:\n%s", want, out)
		}
	}

	p := exportFixtureParams()
	p.Proto = model.ProtoL2TP
	p.PSK = "psk-line-1"
	out = buildParamsTXT(p)
	for _, want := range []string{"L2TP/IPsec", "psk-line-1", "alice-vpn", "secret-1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("l2tp txt missing %q:\n%s", want, out)
		}
	}

	p = exportFixtureParams()
	p.Proto = model.ProtoIPSec
	p.PSK = "psk-x"
	p.Group = "grp1"
	out = buildParamsTXT(p)
	for _, want := range []string{"IPsec (XAUTH)", "grp1", "psk-x", "alice-vpn", "secret-1", "IPSec Xauth PSK"} {
		if !strings.Contains(out, want) {
			t.Fatalf("ipsec txt missing %q:\n%s", want, out)
		}
	}
}

func TestMobileconfigStillHidesPassword(t *testing.T) {
	// The shared params now carry the recovered password for the
	// credential-file formats; the mobileconfig builder must keep
	// ignoring it.
	prof := buildMobileconfig(exportFixtureParams())
	if strings.Contains(prof, "secret-1") {
		t.Fatal("mobileconfig must never embed the VPN password")
	}
}

// --- endpoints ---

func vpnExportFixture(t *testing.T) (*Server, *httptest.Server, *apiClient, *store.User) {
	t.Helper()
	s, srv, c := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com",
		AgentFeatures: store.NewJSON([]string{model.VPNIKEv2Feature, model.VPNL2TPFeature})})
	db.Create(&store.Inbound{
		ID: "k1", NodeID: "n1", Tag: "ike-jp", Core: model.CoreStrongswan, Port: 500, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoIKEv2, VPNPoolV4: "10.12.0.0/24", VPNDNS: []string{"1.1.1.1"}}),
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
	return s, srv, c, &u
}

func TestPortalVPNExport(t *testing.T) {
	s, srv, _, alice := vpnExportFixture(t)
	c := portalGameClient(t, srv.URL, s, alice)

	code, body := c.req("GET", "/u/vpn/export/k1?format=sswan", nil, false)
	if code != http.StatusOK {
		t.Fatalf("sswan: %d %s", code, body)
	}
	var prof sswanProfile
	if err := json.Unmarshal([]byte(body), &prof); err != nil || prof.Local.SharedSecret != "secret-1" {
		t.Fatalf("sswan body: %v %+v", err, prof)
	}

	code, body = c.req("GET", "/u/vpn/export/k1?format=ps1", nil, false)
	if code != http.StatusOK || !strings.Contains(body, "Add-VpnConnection") || strings.Contains(body, "secret-1") {
		t.Fatalf("ps1: %d", code)
	}

	code, body = c.req("GET", "/u/vpn/export/l1?format=txt", nil, false)
	if code != http.StatusOK || !strings.Contains(body, "psk-line-1") || !strings.Contains(body, "secret-1") {
		t.Fatalf("l2tp txt: %d %s", code, body)
	}

	// The portal page links the extra formats.
	code, page := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "/u/vpn/export/k1?format=sswan") || !strings.Contains(page, "/u/vpn/export/l1?format=ps1") {
		t.Fatalf("vpn page lacks export links: %d", code)
	}

	// A format outside the protocol matrix is a 400.
	code, _ = c.req("GET", "/u/vpn/export/l1?format=sswan", nil, false)
	if code != http.StatusBadRequest {
		t.Fatalf("l2tp sswan should be 400, got %d", code)
	}
}

func TestPortalVPNExportEntitlementGate(t *testing.T) {
	s, srv, _, _ := vpnExportFixture(t)
	bob := &store.User{ID: "ve-bob", Username: "bob", Email: "bob@example.com",
		UUID: "uuid-ve-bob", Password: "pw", SubToken: "subtok-ve-bob-000000001",
		VPNUsername: "bob-vpn", Status: "active"}
	if err := s.st.DB.Create(bob).Error; err != nil {
		t.Fatal(err)
	}
	c := portalGameClient(t, srv.URL, s, bob)
	code, _ := c.req("GET", "/u/vpn/export/k1?format=txt", nil, false)
	if code != http.StatusForbidden {
		t.Fatalf("unentitled user should get 403, got %d", code)
	}
}

func adminRawGet(t *testing.T, c *apiClient, path string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", c.base+path, nil)
	req.Header.Set("Authorization", "Bearer "+c.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestAdminVPNExport(t *testing.T) {
	s, _, c, alice := vpnExportFixture(t)

	code, out := c.do("GET", "/inbounds/k1/vpn-export/users", nil)
	if code != http.StatusOK {
		t.Fatalf("users: %d %v", code, out)
	}
	users := out["users"].([]any)
	if len(users) != 1 || users[0].(map[string]any)["id"] != alice.ID {
		t.Fatalf("users list: %v", out)
	}
	formats := out["formats"].([]any)
	if len(formats) != 4 {
		t.Fatalf("ikev2 formats: %v", formats)
	}

	code, body := adminRawGet(t, c, "/inbounds/k1/vpn-export?userId="+alice.ID+"&format=txt")
	if code != http.StatusOK || !strings.Contains(body, "secret-1") || !strings.Contains(body, "alice-vpn") {
		t.Fatalf("admin txt: %d %s", code, body)
	}

	// Unknown user: 404. Existing but unentitled user: 403.
	code, _ = adminRawGet(t, c, "/inbounds/k1/vpn-export?userId=ghost&format=txt")
	if code != http.StatusNotFound {
		t.Fatalf("unknown user should be 404, got %d", code)
	}
	bob := &store.User{ID: "ve-bob2", Username: "bob2", Email: "bob2@example.com",
		UUID: "uuid-ve-bob2", Password: "pw", SubToken: "subtok-ve-bob2-00000001",
		VPNUsername: "bob2-vpn", Status: "active"}
	if err := s.st.DB.Create(bob).Error; err != nil {
		t.Fatal(err)
	}
	code, _ = adminRawGet(t, c, "/inbounds/k1/vpn-export?userId="+bob.ID+"&format=txt")
	if code != http.StatusForbidden {
		t.Fatalf("unentitled user should be 403, got %d", code)
	}
}
