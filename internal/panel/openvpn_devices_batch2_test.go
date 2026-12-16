package panel

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// OpenVPN device dimension batch 2 (design openvpn-devices §8):
// portal device management (add / rename / per-device revoke /
// per-device download + QR), the cap error surfaced to the user,
// and the admin roster acting per certificate via certId.

func portalJSON(t *testing.T, body string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("portal JSON %q: %v", body, err)
	}
	return out
}

func TestOVPNPortalDeviceLifecycle(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	c := portalGameClient(t, base, s, alice)

	// No certificates yet: the page offers the empty state and the
	// add-device form.
	code, page := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "还没有设备证书") || !strings.Contains(page, "ovpn-dev-add") {
		t.Fatalf("vpn page without devices: %d", code)
	}

	// Add a named device.
	code, body := c.req("POST", "/u/vpn/ovpn/devices", map[string]any{"deviceName": "我的 iPhone"}, true)
	if code != http.StatusOK {
		t.Fatalf("add device: %d %s", code, body)
	}
	added := portalJSON(t, body)
	deviceID, _ := added["deviceId"].(string)
	certID, _ := added["certId"].(string)
	if !ovpnDeviceIDRe.MatchString(deviceID) || certID == "" {
		t.Fatalf("add device response = %v", added)
	}
	dev, err := s.activeOVPNCertForDevice(alice.ID, deviceID)
	if err != nil || dev == nil || dev.ID != certID {
		t.Fatalf("device cert lookup: %v %v", dev, err)
	}
	if cn := certCN(dev.CertPEM); cn != "alice-vpn~"+deviceID {
		t.Fatalf("device CN = %q", cn)
	}

	// The page lists the device with its name.
	code, page = c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "我的 iPhone") || !strings.Contains(page, "certId="+certID) {
		t.Fatalf("vpn page with device: %d", code)
	}

	// Per-device download serves THIS device's certificate.
	code, profile := c.req("GET", "/u/vpn/ovpn/o1?certId="+certID, nil, false)
	if code != http.StatusOK || !strings.Contains(profile, dev.CertPEM) {
		t.Fatalf("device download: %d (profile carries the device cert: %v)", code, strings.Contains(profile, dev.CertPEM))
	}
	// The default download still auto-issues the default device,
	// whose profile is a different certificate.
	code, defProfile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("default download: %d", code)
	}
	def, err := s.activeOVPNCert(alice.ID)
	if err != nil || def == nil || !strings.Contains(defProfile, def.CertPEM) || defProfile == profile {
		t.Fatalf("default auto-issue/download broken: %v", err)
	}

	// Rename changes only the display name: CN and cert row stay.
	code, body = c.req("POST", "/u/vpn/ovpn/devices/rename", map[string]any{"deviceId": deviceID, "deviceName": "家里路由器"}, true)
	if code != http.StatusOK {
		t.Fatalf("rename: %d %s", code, body)
	}
	dev2, err := s.activeOVPNCertForDevice(alice.ID, deviceID)
	if err != nil || dev2 == nil || dev2.DeviceName != "家里路由器" || dev2.CertPEM != dev.CertPEM {
		t.Fatalf("after rename: %+v %v", dev2, err)
	}

	// Cap: two live devices (default + named); cap 2 refuses a
	// third, and the refusal carries the cap wording for the UI.
	if err := s.st.SetSetting(ovpnMaxDevicesSetting, "2"); err != nil {
		t.Fatal(err)
	}
	code, body = c.req("POST", "/u/vpn/ovpn/devices", map[string]any{"deviceName": "第三台"}, true)
	if code != http.StatusBadRequest || !strings.Contains(body, "上限 2") {
		t.Fatalf("cap refusal: %d %s", code, body)
	}
	if err := s.st.SetSetting(ovpnMaxDevicesSetting, "5"); err != nil {
		t.Fatal(err)
	}

	// Revoke just this device by certId: it dies, the default lives.
	code, body = c.req("POST", "/u/vpn/ovpn/devices/revoke", map[string]any{"certId": certID}, true)
	if code != http.StatusOK {
		t.Fatalf("revoke device: %d %s", code, body)
	}
	if live, _ := s.activeOVPNCertForDevice(alice.ID, deviceID); live != nil {
		t.Fatal("device still live after revoke")
	}
	if live, _ := s.activeOVPNCert(alice.ID); live == nil {
		t.Fatal("default device must survive a per-device revoke")
	}
	// The page now shows the device as revoked, and its download
	// is gone (404) while the default download still works.
	code, page = c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "家里路由器") || !strings.Contains(page, "已吊销") {
		t.Fatalf("vpn page after revoke: %d", code)
	}
	if code, _ := c.req("GET", "/u/vpn/ovpn/o1?certId="+certID, nil, false); code != http.StatusNotFound {
		t.Fatalf("revoked device download: %d, want 404", code)
	}
	if code, _ := c.req("GET", "/u/vpn/ovpn/o1", nil, false); code != http.StatusOK {
		t.Fatalf("default download after device revoke: %d", code)
	}
	// CSRF: a device action without the portal header is refused.
	if code, _ := c.req("POST", "/u/vpn/ovpn/devices", map[string]any{"deviceName": "x"}, false); code != http.StatusForbidden {
		t.Fatalf("add without CSRF header: %d, want 403", code)
	}
}

func TestOVPNPortalDeviceQRDownloadsOwnCert(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	c := portalGameClient(t, base, s, alice)
	anon := newShopClient(t, base)

	code, body := c.req("POST", "/u/vpn/ovpn/devices", map[string]any{"deviceName": "手机"}, true)
	if code != http.StatusOK {
		t.Fatalf("add device: %d %s", code, body)
	}
	certID, _ := portalJSON(t, body)["certId"].(string)
	dev, err := s.activeOVPNCertByID(alice.ID, certID)
	if err != nil || dev == nil {
		t.Fatalf("device cert: %v %v", dev, err)
	}
	// The default device gets its own cert via the plain download.
	if code, _ := c.req("GET", "/u/vpn/ovpn/o1", nil, false); code != http.StatusOK {
		t.Fatalf("default download: %d", code)
	}

	// QR for the device: the minted token is bound to the device
	// certificate and the anonymous download serves its profile.
	code, _, pngBytes := qrRaw(t, c, "/u/vpn/ovpn/o1/qr?certId="+certID)
	if code != http.StatusOK {
		t.Fatalf("device qr: %d", code)
	}
	raw := decodeQRSymbol(t, pngBytes)
	path := raw[strings.Index(raw, "/u/vpn/ovpn-dl/"):]
	code, _, dl := qrRaw(t, anon, path)
	if code != http.StatusOK || !strings.Contains(string(dl), dev.CertPEM) {
		t.Fatalf("device token download: %d (own cert: %v)", code, strings.Contains(string(dl), dev.CertPEM))
	}
	var tokRow struct{ CertID string }
	if err := s.st.DB.Table("ovpn_profile_tokens").Where("user_id = ?", alice.ID).First(&tokRow).Error; err != nil {
		t.Fatal(err)
	}
	if tokRow.CertID != certID {
		t.Fatalf("token cert binding = %q, want %q", tokRow.CertID, certID)
	}
	// QR for an unknown certId is refused, not silently defaulted.
	if code, _ := c.req("GET", "/u/vpn/ovpn/o1/qr?certId=nope", nil, false); code != http.StatusNotFound {
		t.Fatalf("qr unknown certId: %d, want 404", code)
	}
}

func TestOVPNAdminRosterCertIDAndDrawerDevices(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)
	def, err := s.issueOVPNCert(alice)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := s.issueOVPNDeviceCert(alice, "笔记本")
	if err != nil {
		t.Fatal(err)
	}

	// Roster rows carry the cert row id and the device fields.
	code, rows := c.doList("GET", "/openvpn/certs")
	if code != http.StatusOK || len(rows) != 2 {
		t.Fatalf("roster: %d rows=%v", code, rows)
	}
	byDevice := map[string]map[string]any{}
	for _, r := range rows {
		m, _ := r.(map[string]any)
		d, _ := m["deviceId"].(string)
		byDevice[d] = m
	}
	if byDevice[""]["id"] != def.ID || byDevice[dev.DeviceID]["id"] != dev.ID ||
		byDevice[dev.DeviceID]["deviceName"] != "笔记本" {
		t.Fatalf("roster device fields: %v", byDevice)
	}

	// Drawer endpoint lists both devices with statuses.
	code, out := c.do("GET", "/users/"+aliceID+"/ovpn-cert", nil)
	if code != http.StatusOK {
		t.Fatalf("drawer certs: %d %v", code, out)
	}
	certs, _ := out["ovpnCerts"].([]any)
	if len(certs) != 2 {
		t.Fatalf("drawer ovpnCerts = %v", out["ovpnCerts"])
	}

	// Admin rename by deviceId.
	code, out = c.do("PUT", "/users/"+aliceID+"/ovpn-cert/device-name", map[string]any{"deviceId": dev.DeviceID, "deviceName": "工作笔记本"})
	if code != http.StatusOK {
		t.Fatalf("admin rename: %d %v", code, out)
	}
	if live, _ := s.activeOVPNCertForDevice(aliceID, dev.DeviceID); live == nil || live.DeviceName != "工作笔记本" {
		t.Fatalf("renamed device = %+v", live)
	}

	// Roster-style revoke by certId kills only that certificate:
	// the default device stays live and in the spec.
	code, out = c.do("DELETE", "/users/"+aliceID+"/ovpn-cert", map[string]any{"certId": dev.ID})
	if code != http.StatusOK {
		t.Fatalf("revoke by certId: %d %v", code, out)
	}
	if live, _ := s.activeOVPNCertForDevice(aliceID, dev.DeviceID); live != nil {
		t.Fatal("device still live after certId revoke")
	}
	if live, _ := s.activeOVPNCert(aliceID); live == nil {
		t.Fatal("default device must survive certId revoke of another device")
	}
	users := specInbound(t, s, "o1").Users
	if len(users) != 1 || users[0].VPNUsername != "alice-vpn" {
		t.Fatalf("spec users after certId revoke = %+v", users)
	}
	// Reissue by certId revives exactly that device (same CN).
	code, out = c.do("POST", "/users/"+aliceID+"/ovpn-cert/reissue", map[string]any{"certId": dev.ID})
	if code != http.StatusOK {
		t.Fatalf("reissue by certId: %d %v", code, out)
	}
	live, _ := s.activeOVPNCertForDevice(aliceID, dev.DeviceID)
	if live == nil || certCN(live.CertPEM) != "alice-vpn~"+dev.DeviceID {
		t.Fatalf("reissued device = %+v", live)
	}
}
