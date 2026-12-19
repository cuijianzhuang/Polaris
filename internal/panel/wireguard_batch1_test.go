package panel

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// WireGuard mesh batch 1 (design wireguard-mesh §6/§7): issuance
// API, shared device accounting with OpenVPN, .conf rendering in
// both AllowedIPs modes, the peer roster, and one-time links.

// wgBatch1Fixture builds a node with a routable host and one
// WireGuard inbound (pool 10.13.0.0/24, DNS, one pushed route) plus
// a user entitled through the node binding.
func wgBatch1Fixture(t *testing.T) (*Server, string, *apiClient, string, string) {
	t.Helper()
	s, srv, c := newAdminClient(t)
	db := s.st.DB
	priv, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com",
		AgentFeatures: store.NewJSON([]string{model.VPNWireGuardFeature})})
	db.Create(&store.Inbound{
		ID: "w1", NodeID: "n1", Tag: "wg-jp", Core: model.CoreWireGuard, Port: 51820, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{
			Type: model.ProtoWireGuard, VPNPoolV4: "10.13.0.0/24",
			VPNDNS:            []string{"1.1.1.1", "8.8.8.8"},
			WGRoutes:          []string{"10.9.0.0/24"},
			WGServerPublicKey: pub, WGServerPrivateKey: s.st.Box.Seal(priv),
		}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	_, alice := c.do("POST", "/users", map[string]any{"username": "alice", "email": "alice@example.com", "nodeIds": []string{"n1"}})
	return s, srv.URL, c, alice["id"].(string), pub
}

func wgAdminRaw(t *testing.T, c *apiClient, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", c.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestWGIssueLifecycleAndConfig(t *testing.T) {
	s, _, c, aliceID, serverPub := wgBatch1Fixture(t)

	// Issue the default device key.
	code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{})
	if code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	key := out["wgKey"].(map[string]any)
	if key["deviceId"] != "" || key["status"] != "active" || key["pubKey"] == "" || key["fingerprint"] == "" {
		t.Fatalf("issue view wrong: %v", key)
	}
	// A second issue for a live device is refused.
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{}); code != 400 {
		t.Fatalf("double issue: %d %v", code, out)
	}
	// GET reports the same state.
	code, out = c.do("GET", "/users/"+aliceID+"/wg-key", nil)
	if code != 200 || out["wgKey"] == nil || len(out["wgKeys"].([]any)) != 1 {
		t.Fatalf("get: %d %v", code, out)
	}

	// The stored private key matches the issued public key.
	var row store.UserWGKey
	if err := s.st.DB.First(&row, "user_id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	priv, err := s.st.Box.Open(row.PrivKeyEnc)
	if err != nil {
		t.Fatal(err)
	}
	if derived, err := wgPublicKey(priv); err != nil || derived != row.PubKey {
		t.Fatalf("stored material mismatch: %v %q vs %q", err, derived, row.PubKey)
	}

	// Mesh-mode config (inbound default): pool + pushed route,
	// pinned .2 address, DNS, MTU, PSK, endpoint, keepalive.
	code, conf := wgAdminRaw(t, c, "/wireguard/peers/download?userId="+aliceID+"&inboundId=w1")
	if code != 200 {
		t.Fatalf("download: %d %s", code, conf)
	}
	for _, want := range []string{
		"[Interface]", "PrivateKey = " + priv, "Address = 10.13.0.2/32",
		"DNS = 1.1.1.1, 8.8.8.8", "MTU = 1280",
		"[Peer]", "PublicKey = " + serverPub, "PresharedKey = ",
		"Endpoint = jp.example.com:51820",
		"AllowedIPs = 10.13.0.0/24, 10.9.0.0/24",
		"PersistentKeepalive = 25",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("mesh config missing %q:\n%s", want, conf)
		}
	}
	// Full-tunnel mode replaces the AllowedIPs set wholesale.
	code, conf = wgAdminRaw(t, c, "/wireguard/peers/download?userId="+aliceID+"&inboundId=w1&mode=full")
	if code != 200 || !strings.Contains(conf, "AllowedIPs = 0.0.0.0/0") {
		t.Fatalf("full config: %d\n%s", code, conf)
	}

	// Reissue rotates the key but keeps the pinned address.
	oldPub := row.PubKey
	code, out = c.do("POST", "/users/"+aliceID+"/wg-key/reissue", map[string]any{})
	if code != 200 {
		t.Fatalf("reissue: %d %v", code, out)
	}
	if out["wgKey"].(map[string]any)["pubKey"] == oldPub {
		t.Fatal("reissue did not rotate the key")
	}
	code, conf = wgAdminRaw(t, c, "/wireguard/peers/download?userId="+aliceID+"&inboundId=w1")
	if code != 200 || !strings.Contains(conf, "Address = 10.13.0.2/32") {
		t.Fatalf("address changed across reissue: %d\n%s", code, conf)
	}

	// Revoke releases the pinned address and kills downloads.
	code, out = c.do("DELETE", "/users/"+aliceID+"/wg-key", map[string]any{})
	if code != 200 || out["wgKey"].(map[string]any)["status"] != "revoked" {
		t.Fatalf("revoke: %d %v", code, out)
	}
	var n int64
	s.st.DB.Model(&store.WGStaticIP{}).Where("user_id = ?", aliceID).Count(&n)
	if n != 0 {
		t.Fatalf("pinned addresses not released on revoke: %d rows", n)
	}
	if code, _ := wgAdminRaw(t, c, "/wireguard/peers/download?userId="+aliceID+"&inboundId=w1"); code != 404 {
		t.Fatalf("download after revoke: %d, want 404", code)
	}
	// Reissue revives the revoked row with fresh material.
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key/reissue", map[string]any{}); code != 200 ||
		out["wgKey"].(map[string]any)["status"] != "active" {
		t.Fatalf("revive: %d %v", code, out)
	}
}

func TestWGKeyPurge(t *testing.T) {
	s, _, c, aliceID, _ := wgBatch1Fixture(t)
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{}); code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	// An active key cannot be purged — revoke first.
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key/delete", map[string]any{}); code != 400 {
		t.Fatalf("purge active: %d %v, want 400", code, out)
	}
	if code, out := c.do("DELETE", "/users/"+aliceID+"/wg-key", map[string]any{}); code != 200 {
		t.Fatalf("revoke: %d %v", code, out)
	}
	// Leftovers a client-driven revocation can leave behind: a
	// device token row and a still-pinned tunnel address.
	if err := s.st.DB.Create(&store.WGDeviceToken{
		ID: "tokpurge1", TokenHash: "hashpurge1", UserID: aliceID, DeviceID: "",
		CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Create(&store.WGStaticIP{
		UserID: aliceID, DeviceID: "", InboundID: "w1", IP: "10.13.0.9",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key/delete", map[string]any{}); code != 200 || out["deleted"] != true {
		t.Fatalf("purge: %d %v", code, out)
	}
	var n int64
	s.st.DB.Model(&store.UserWGKey{}).Where("user_id = ?", aliceID).Count(&n)
	if n != 0 {
		t.Fatalf("key row survived purge: %d", n)
	}
	s.st.DB.Model(&store.WGDeviceToken{}).Where("user_id = ?", aliceID).Count(&n)
	if n != 0 {
		t.Fatalf("token rows survived purge: %d", n)
	}
	s.st.DB.Model(&store.WGStaticIP{}).Where("user_id = ?", aliceID).Count(&n)
	if n != 0 {
		t.Fatalf("static IPs survived purge: %d", n)
	}
	// Purging a device with no key record is a clean refusal.
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key/delete", map[string]any{}); code != 400 {
		t.Fatalf("purge missing: %d %v, want 400", code, out)
	}
}

func TestWGDeviceCapSharedWithOpenVPN(t *testing.T) {
	s, _, c, aliceID, _ := wgBatch1Fixture(t)
	s.st.SetSetting(ovpnMaxDevicesSetting, "1")
	// Give alice a VPN username so the OpenVPN side can issue too.
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	u.VPNUsername = "alice-vpn"
	if err := s.st.DB.Save(&u).Error; err != nil {
		t.Fatal(err)
	}

	// One WG device fills the single shared slot.
	code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{"deviceName": "phone"})
	if code != 200 {
		t.Fatalf("wg issue named device: %d %v", code, out)
	}
	deviceID := out["wgKey"].(map[string]any)["deviceId"].(string)
	if deviceID == "" {
		t.Fatal("named device got the default DeviceID")
	}
	// A second WG device exceeds the cap.
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{"deviceName": "laptop"}); code != 400 ||
		!strings.Contains(out["error"].(string), "设备上限") {
		t.Fatalf("second wg device: %d %v", code, out)
	}
	// A new OpenVPN device also exceeds it (shared accounting).
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", map[string]any{"deviceName": "laptop"}); code != 400 {
		t.Fatalf("second ovpn device: %d %v", code, out)
	}
	// But an OpenVPN certificate for the SAME device consumes no
	// new slot.
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", map[string]any{"deviceId": deviceID}); code != 200 {
		t.Fatalf("ovpn cert for existing device: %d %v", code, out)
	}
	// And the count is one device, not two credentials.
	if n, err := s.ovpnDeviceCount(aliceID); err != nil || n != 1 {
		t.Fatalf("device count = %d, %v; want 1", n, err)
	}
}

func TestWGSharedRename(t *testing.T) {
	s, _, c, aliceID, _ := wgBatch1Fixture(t)
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	u.VPNUsername = "alice-vpn"
	if err := s.st.DB.Save(&u).Error; err != nil {
		t.Fatal(err)
	}
	if code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", map[string]any{}); code != 200 {
		t.Fatalf("ovpn issue: %d %v", code, out)
	}
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{}); code != 200 {
		t.Fatalf("wg issue: %d %v", code, out)
	}
	// Rename through the WG endpoint renames the certificate too.
	if code, out := c.do("PUT", "/users/"+aliceID+"/wg-key/device-name",
		map[string]any{"deviceId": "", "deviceName": "我的手机"}); code != 200 {
		t.Fatalf("wg rename: %d %v", code, out)
	}
	code, out := c.do("GET", "/users/"+aliceID+"/ovpn-cert", nil)
	if code != 200 {
		t.Fatalf("get ovpn: %d", code)
	}
	if got := out["ovpnCert"].(map[string]any)["deviceName"]; got != "我的手机" {
		t.Fatalf("cert name after WG rename = %v", got)
	}
	// And the other way around.
	if code, out := c.do("PUT", "/users/"+aliceID+"/ovpn-cert/device-name",
		map[string]any{"deviceId": "", "deviceName": "手机二号"}); code != 200 {
		t.Fatalf("ovpn rename: %d %v", code, out)
	}
	var key store.UserWGKey
	if err := s.st.DB.First(&key, "user_id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if key.DeviceName != "手机二号" {
		t.Fatalf("key name after OVPN rename = %q", key.DeviceName)
	}
	// Unknown device is an error on the WG endpoint too.
	if code, _ := c.do("PUT", "/users/"+aliceID+"/wg-key/device-name",
		map[string]any{"deviceId": "deadbeef", "deviceName": "x"}); code != 400 {
		t.Fatalf("rename unknown device: %d, want 400", code)
	}
}

func TestWGTokenLinkFlow(t *testing.T) {
	s, base, c, aliceID, _ := wgBatch1Fixture(t)
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{}); code != 200 {
		t.Fatalf("issue: %d %v", code, out)
	}
	code, out := c.do("POST", "/wireguard/peers/token-link",
		map[string]any{"userId": aliceID, "inboundId": "w1"})
	if code != 200 {
		t.Fatalf("token link: %d %v", code, out)
	}
	u, err := url.Parse(out["url"].(string))
	if err != nil || !strings.HasPrefix(u.Path, "/u/vpn/wg-dl/") {
		t.Fatalf("token url wrong: %v %q", err, out["url"])
	}
	// Anonymous download works exactly once and serves the config.
	resp, err := http.Get(base + u.Path)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "[Interface]") {
		t.Fatalf("token download: %d %s", resp.StatusCode, body)
	}
	var row store.WGProfileToken
	if err := s.st.DB.First(&row, "user_id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if row.UsedAt == nil || row.DeviceID != "" || row.PubKey == "" {
		t.Fatalf("token row wrong: %+v", row)
	}
	resp2, err := http.Get(base + u.Path)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 404 {
		t.Fatalf("second token download: %d, want 404", resp2.StatusCode)
	}
	// A fresh link dies when the key is reissued (material binding).
	code, out = c.do("POST", "/wireguard/peers/token-link",
		map[string]any{"userId": aliceID, "inboundId": "w1"})
	if code != 200 {
		t.Fatalf("token link 2: %d %v", code, out)
	}
	u2, _ := url.Parse(out["url"].(string))
	if code, _ := c.do("POST", "/users/"+aliceID+"/wg-key/reissue", map[string]any{}); code != 200 {
		t.Fatalf("reissue: %d", code)
	}
	resp3, err := http.Get(base + u2.Path)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != 404 {
		t.Fatalf("token download after reissue: %d, want 404", resp3.StatusCode)
	}
	// Unknown user / inbound are refused at mint time.
	if code, _ := c.do("POST", "/wireguard/peers/token-link",
		map[string]any{"userId": "nope", "inboundId": "w1"}); code != 404 {
		t.Fatalf("token link unknown user: %d, want 404", code)
	}
	if code, _ := c.do("POST", "/wireguard/peers/token-link",
		map[string]any{"userId": aliceID, "inboundId": "nope"}); code != 404 {
		t.Fatalf("token link unknown inbound: %d, want 404", code)
	}
}

func TestWGPeersRosterAndSummary(t *testing.T) {
	_, _, c, aliceID, _ := wgBatch1Fixture(t)
	if code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{}); code != 200 {
		t.Fatalf("issue default: %d %v", code, out)
	}
	code, out := c.do("POST", "/users/"+aliceID+"/wg-key", map[string]any{"deviceName": "笔记本"})
	if code != 200 {
		t.Fatalf("issue named: %d %v", code, out)
	}
	fp := out["wgKey"].(map[string]any)["fingerprint"].(string)

	code, out = c.do("GET", "/wireguard/peers", nil)
	if code != 200 || out["total"].(float64) != 2 || len(out["peers"].([]any)) != 2 {
		t.Fatalf("roster: %d %v", code, out)
	}
	// Search by fingerprint prefix narrows to the named device.
	code, out = c.do("GET", "/wireguard/peers?q="+fp[:8], nil)
	if code != 200 || out["total"].(float64) != 1 {
		t.Fatalf("roster q: %d %v", code, out)
	}
	row := out["peers"].([]any)[0].(map[string]any)
	if row["username"] != "alice" || row["deviceName"] != "笔记本" || row["inboundCount"].(float64) != 1 {
		t.Fatalf("roster row wrong: %v", row)
	}
	// Paging.
	code, out = c.do("GET", "/wireguard/peers?limit=1&offset=1", nil)
	if code != 200 || out["total"].(float64) != 2 || len(out["peers"].([]any)) != 1 {
		t.Fatalf("roster paging: %d %v", code, out)
	}
	// Summary.
	code, out = c.do("GET", "/wireguard/summary", nil)
	if code != 200 || out["inbounds"].(float64) != 1 || out["peers"].(float64) != 2 || out["devices"].(float64) != 2 {
		t.Fatalf("summary: %d %v", code, out)
	}
}
