package panel

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Portal WireGuard section (design wireguard-mesh §7, batch 1):
// the /u/vpn page lists WG inbounds and devices for a user with NO
// VPN username (WireGuard needs none), downloads auto-issue the
// first key, the QR carries the config text itself, and device
// add / rename / revoke run over the portal endpoints.

func wgPortalFixture(t *testing.T) (*Server, string, *store.User) {
	t.Helper()
	s, srv, c := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	db := s.st.DB
	priv, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com",
		AgentFeatures: store.NewJSON([]string{model.VPNWireGuardFeature})})
	mkInbound := func(id, tag string, port int, pool string, full bool) {
		db.Create(&store.Inbound{
			ID: id, NodeID: "n1", Tag: tag, Core: model.CoreWireGuard, Port: port, Enabled: true,
			Protocol: store.NewJSON(model.ProtocolSpec{
				Type: model.ProtoWireGuard, VPNPoolV4: pool,
				WGServerPublicKey: pub, WGServerPrivateKey: s.st.Box.Seal(priv),
				WGFullTunnel: full,
			}),
			Security: store.NewJSON(model.SecuritySpec{}),
		})
	}
	mkInbound("w1", "wg-jp", 51820, "10.13.0.0/24", false)
	mkInbound("w2", "wg-full", 51821, "10.14.0.0/24", true)
	_, alice := c.do("POST", "/users", map[string]any{"username": "alice", "email": "alice@example.com", "nodeIds": []string{"n1"}})
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "email": "bob@example.com", "nodeIds": []string{"n1"}})
	// Bob announces his home LAN into w1; Alice's mesh config must
	// pick it up (announced subnets are mesh-wide).
	if err := db.Create(&store.WGStaticIP{
		UserID: bob["id"].(string), DeviceID: "", InboundID: "w1",
		Subnets: `["192.168.7.0/24"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	var u store.User
	if err := db.First(&u, "id = ?", alice["id"].(string)).Error; err != nil {
		t.Fatal(err)
	}
	if u.VPNUsername != "" {
		t.Fatal("fixture user must have no VPN username")
	}
	return s, srv.URL, &u
}

func TestWGPortalFlow(t *testing.T) {
	s, base, alice := wgPortalFixture(t)
	c := portalGameClient(t, base, s, alice)

	// The page is visible without a VPN username and carries the
	// WireGuard section with both inbounds.
	code, page := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "WireGuard") ||
		!strings.Contains(page, "/u/vpn/wg/w1") || !strings.Contains(page, "wg-dev-add") {
		t.Fatalf("vpn page: %d", code)
	}

	// First download auto-issues the default device key; the mesh
	// config carries the pool and Bob's announced subnet.
	code, conf := c.req("GET", "/u/vpn/wg/w1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("download: %d %s", code, conf)
	}
	for _, want := range []string{
		"[Interface]", "Address = 10.13.0.2/32", "Endpoint = jp.example.com:51820",
		"AllowedIPs = 10.13.0.0/24, 192.168.7.0/24", "PersistentKeepalive = 25",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("portal config missing %q:\n%s", want, conf)
		}
	}
	// ?mode=full overrides; w2's inbound default IS full tunnel,
	// and ?mode=mesh overrides it back.
	if code, conf := c.req("GET", "/u/vpn/wg/w1?mode=full", nil, false); code != 200 ||
		!strings.Contains(conf, "AllowedIPs = 0.0.0.0/0") {
		t.Fatalf("mode=full: %d\n%s", code, conf)
	}
	if code, conf := c.req("GET", "/u/vpn/wg/w2", nil, false); code != 200 ||
		!strings.Contains(conf, "AllowedIPs = 0.0.0.0/0") {
		t.Fatalf("w2 default full: %d\n%s", code, conf)
	}
	if code, conf := c.req("GET", "/u/vpn/wg/w2?mode=mesh", nil, false); code != 200 ||
		!strings.Contains(conf, "AllowedIPs = 10.14.0.0/24") {
		t.Fatalf("w2 mode=mesh: %d\n%s", code, conf)
	}

	// The QR encodes the config text itself.
	code, hdr, pngBytes := qrRaw(t, c, "/u/vpn/wg/w1/qr")
	if code != http.StatusOK || hdr.Get("Content-Type") != "image/png" {
		t.Fatalf("qr: %d %v", code, hdr)
	}
	if got := decodeQRSymbol(t, pngBytes); got != conf {
		t.Fatalf("QR content differs from the download:\n%q\nvs\n%q", got, conf)
	}

	// Device management: CSRF is enforced, then add / rename /
	// revoke over the portal endpoints.
	if code, _ := c.req("POST", "/u/vpn/wg/devices", map[string]any{"deviceName": "笔记本"}, false); code != http.StatusForbidden {
		t.Fatalf("add without csrf: %d, want 403", code)
	}
	code, body := c.req("POST", "/u/vpn/wg/devices", map[string]any{"deviceName": "笔记本"}, true)
	if code != http.StatusOK {
		t.Fatalf("add device: %d %s", code, body)
	}
	var keyRow store.UserWGKey
	if err := s.st.DB.Where("user_id = ? AND device_name = ?", alice.ID, "笔记本").First(&keyRow).Error; err != nil {
		t.Fatal(err)
	}
	deviceID := keyRow.DeviceID
	if deviceID == "" {
		t.Fatal("added device got the default DeviceID")
	}
	// Its config downloads per device.
	if code, conf := c.req("GET", "/u/vpn/wg/w1?deviceId="+deviceID, nil, false); code != 200 ||
		!strings.Contains(conf, "Address = 10.13.0.3/32") {
		t.Fatalf("device download: %d\n%s", code, conf)
	}
	// Rename is shared: the WG key row takes the new name.
	if code, body := c.req("POST", "/u/vpn/wg/devices/rename",
		map[string]any{"deviceId": deviceID, "deviceName": "台式机"}, true); code != 200 {
		t.Fatalf("rename: %d %s", code, body)
	}
	if err := s.st.DB.First(&keyRow, "user_id = ? AND device_id = ?", alice.ID, deviceID).Error; err != nil {
		t.Fatal(err)
	}
	if keyRow.DeviceName != "台式机" {
		t.Fatalf("renamed key row name = %q", keyRow.DeviceName)
	}
	// The page shows the device under its new name.
	if code, page := c.req("GET", "/u/vpn", nil, false); code != 200 || !strings.Contains(page, "台式机") {
		t.Fatalf("page after rename: %d", code)
	}
	// Revoke kills the device's downloads (no silent revival).
	if code, body := c.req("POST", "/u/vpn/wg/devices/revoke",
		map[string]any{"deviceId": deviceID}, true); code != 200 {
		t.Fatalf("revoke: %d %s", code, body)
	}
	if code, _ := c.req("GET", "/u/vpn/wg/w1?deviceId="+deviceID, nil, false); code != http.StatusNotFound {
		t.Fatalf("download after revoke: %d, want 404", code)
	}
	// A made-up device ID is a 404, not an auto-issue.
	if code, _ := c.req("GET", "/u/vpn/wg/w1?deviceId=deadbeef", nil, false); code != http.StatusNotFound {
		t.Fatalf("unknown device download: %d, want 404", code)
	}
}
