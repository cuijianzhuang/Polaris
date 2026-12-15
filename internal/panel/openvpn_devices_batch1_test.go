package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN device dimension batch 1 (design openvpn-devices §3–§6,
// §11): multi-device issuance with the cap, per-device reissue /
// revoke, spec expansion per device, per-device static IPs and the
// widened subnet-conflict scope.

func ovpnUser(t *testing.T, s *Server, id string) *store.User {
	t.Helper()
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return &u
}

func enableOVPNStaticIP(t *testing.T, s *Server) {
	t.Helper()
	var inb store.Inbound
	if err := s.st.DB.First(&inb, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&inb)
	m.Protocol.OVPNStaticIP = true
	inb.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&inb).Error; err != nil {
		t.Fatal(err)
	}
}

func TestOVPNMultiDeviceIssuanceAndCap(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)

	// Default device via the legacy no-parameter path.
	def, err := s.issueOVPNCert(alice)
	if err != nil {
		t.Fatal(err)
	}
	if def.DeviceID != "" || certCN(def.CertPEM) != "alice-vpn" {
		t.Fatalf("default cert: device=%q cn=%q", def.DeviceID, certCN(def.CertPEM))
	}
	// Default device double-issue is still refused (handler compat).
	if _, err := s.issueOVPNCert(alice); err == nil {
		t.Fatal("second default-device issue must be refused")
	}

	// A named device through the admin handler with deviceName.
	code, out := c.do("POST", "/users/"+aliceID+"/ovpn-cert", map[string]any{"deviceName": "我的 iPhone"})
	if code != 200 {
		t.Fatalf("issue device: %d %v", code, out)
	}
	certView, _ := out["ovpnCert"].(map[string]any)
	deviceID, _ := certView["deviceId"].(string)
	if !ovpnDeviceIDRe.MatchString(deviceID) {
		t.Fatalf("deviceId = %q, want 8 lowercase hex", deviceID)
	}
	if certView["deviceName"] != "我的 iPhone" {
		t.Fatalf("deviceName = %v", certView["deviceName"])
	}
	dev, err := s.activeOVPNCertForDevice(aliceID, deviceID)
	if err != nil || dev == nil {
		t.Fatalf("device cert lookup: %v %v", dev, err)
	}
	if cn := certCN(dev.CertPEM); cn != "alice-vpn~"+deviceID {
		t.Fatalf("device CN = %q", cn)
	}

	// CN -> (user, cert) table: both CNs resolve to alice, an
	// unknown CN resolves to nothing (fail-closed).
	cns, err := s.activeOVPNCNs()
	if err != nil {
		t.Fatal(err)
	}
	if len(cns) != 2 {
		t.Fatalf("activeOVPNCNs = %d entries, want 2", len(cns))
	}
	for cn, wantDevice := range map[string]string{"alice-vpn": "", "alice-vpn~" + deviceID: deviceID} {
		ref, ok := cns[cn]
		if !ok || ref.UserID != aliceID || ref.Cert.DeviceID != wantDevice {
			t.Fatalf("CN %q -> %+v (ok=%v)", cn, ref, ok)
		}
	}
	if _, ok := cns["alice-vpn~deadbeef"]; ok {
		t.Fatal("unknown CN must not resolve")
	}

	// Cap: default is 5 devices total. Two exist; three more pass,
	// the sixth device is refused with the cap in the message.
	for i := 0; i < 3; i++ {
		if _, err := s.issueOVPNDeviceCert(alice, ""); err != nil {
			t.Fatalf("device %d: %v", i+3, err)
		}
	}
	if n, err := s.ovpnDeviceCount(aliceID); err != nil || n != 5 {
		t.Fatalf("device count = %d, %v; want 5", n, err)
	}
	if _, err := s.issueOVPNDeviceCert(alice, ""); err == nil ||
		!strings.Contains(err.Error(), "上限 5") {
		t.Fatalf("6th device err = %v, want cap refusal", err)
	}
	// 0 = unlimited.
	if err := s.st.SetSetting(ovpnMaxDevicesSetting, "0"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.issueOVPNDeviceCert(alice, ""); err != nil {
		t.Fatalf("unlimited cap still refused: %v", err)
	}
	// Revoking one device frees a slot again under the cap
	// (6 live devices now, cap set to 6: full; revoke one -> room).
	if err := s.st.SetSetting(ovpnMaxDevicesSetting, "6"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.issueOVPNDeviceCert(alice, ""); err == nil {
		t.Fatal("issue at cap 6 with 6 live devices must be refused")
	}
	if _, err := s.revokeOVPNCertForDevice(alice, deviceID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.issueOVPNDeviceCert(alice, "replacement"); err != nil {
		t.Fatalf("issue after revoke refused: %v", err)
	}
}

func TestOVPNUsernameTildeRejected(t *testing.T) {
	if err := validateVPNUsername("alice~phone"); err == nil ||
		!strings.Contains(err.Error(), "~") {
		t.Fatalf("validateVPNUsername with ~: %v", err)
	}
	s, _, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)
	alice.VPNUsername = "alice~phone" // legacy row that predates the check
	if _, err := s.issueOVPNCert(alice); err == nil || !strings.Contains(err.Error(), "~") {
		t.Fatalf("issue with ~ username: %v", err)
	}
}

func TestOVPNDeviceReissueKeepsIdentityAndStaticIP(t *testing.T) {
	s, _, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	enableOVPNStaticIP(t, s)
	alice := ovpnUser(t, s, aliceID)

	def, err := s.issueOVPNCert(alice)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := s.issueOVPNDeviceCert(alice, "路由器")
	if err != nil {
		t.Fatal(err)
	}

	users := specInbound(t, s, "o1").Users
	if len(users) != 2 {
		t.Fatalf("spec users = %+v, want 2 device entries", users)
	}
	ipByCN := map[string]string{}
	for _, u := range users {
		if u.ID != aliceID {
			t.Fatalf("spec entry ID = %q, want the user ID %q (metering books to the user)", u.ID, aliceID)
		}
		ipByCN[u.VPNUsername] = u.VPNStaticIP
	}
	devCN := "alice-vpn~" + dev.DeviceID
	if ipByCN["alice-vpn"] == "" || ipByCN[devCN] == "" || ipByCN["alice-vpn"] == ipByCN[devCN] {
		t.Fatalf("static IPs by CN = %v, want two distinct pinned addresses", ipByCN)
	}

	// Reissue the device: same DeviceID, same CN, new serial, and
	// the pinned address survives (it hangs off (user, device,
	// inbound), not the cert row).
	newDev, err := s.reissueOVPNCertForDevice(alice, dev.DeviceID)
	if err != nil {
		t.Fatal(err)
	}
	if newDev.DeviceID != dev.DeviceID || newDev.Serial == dev.Serial ||
		certCN(newDev.CertPEM) != devCN || newDev.DeviceName != "路由器" {
		t.Fatalf("reissued device = %+v", newDev)
	}
	var old store.UserOVPNCert
	if err := s.st.DB.First(&old, "id = ?", dev.ID).Error; err != nil {
		t.Fatal(err)
	}
	if old.RevokedAt == nil {
		t.Fatal("old device cert not revoked by reissue")
	}
	users = specInbound(t, s, "o1").Users
	if len(users) != 2 {
		t.Fatalf("spec users after reissue = %+v", users)
	}
	for _, u := range users {
		if ipByCN[u.VPNUsername] != u.VPNStaticIP {
			t.Fatalf("static IP for %q changed across reissue: %q -> %q",
				u.VPNUsername, ipByCN[u.VPNUsername], u.VPNStaticIP)
		}
	}

	// Revoke by cert row ID hits exactly that certificate: the
	// default device goes, the named device keeps its spec entry.
	if _, err := s.revokeOVPNCertByID(alice, def.ID); err != nil {
		t.Fatal(err)
	}
	users = specInbound(t, s, "o1").Users
	if len(users) != 1 || users[0].VPNUsername != devCN {
		t.Fatalf("spec users after by-id revoke = %+v", users)
	}
	if _, err := s.revokeOVPNCertByID(alice, def.ID); err == nil {
		t.Fatal("revoking an already-revoked cert by ID must fail")
	}
	// And the surviving device can still be revoked by device.
	if _, err := s.revokeOVPNCertForDevice(alice, dev.DeviceID); err != nil {
		t.Fatal(err)
	}
	if users := specInbound(t, s, "o1").Users; len(users) != 0 {
		t.Fatalf("spec users after all revokes = %+v", users)
	}
}

func TestOVPNSpecExpansionPerDeviceFields(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)
	if _, err := s.issueOVPNCert(alice); err != nil {
		t.Fatal(err)
	}
	dev, err := s.issueOVPNDeviceCert(alice, "路由器")
	if err != nil {
		t.Fatal(err)
	}
	devCN := "alice-vpn~" + dev.DeviceID

	put := func(body map[string]any) int {
		code, out := c.do("PUT", "/users/"+aliceID+"/ovpn-client-net", body)
		if code != 200 {
			t.Fatalf("put net %v: %d %v", body, code, out)
		}
		return code
	}
	// Default device announces the home LAN; the named device
	// announces a different LAN and carries its own push DNS.
	put(map[string]any{"inboundId": "o1", "subnets": []string{"192.168.1.0/24"}})
	put(map[string]any{"inboundId": "o1", "deviceId": dev.DeviceID,
		"subnets": []string{"192.168.2.0/24"}, "pushDns": []string{"192.168.2.1"}})

	// certpass mode: the password stays user-level on both entries.
	var inb store.Inbound
	if err := s.st.DB.First(&inb, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&inb)
	m.Protocol.OVPNMode = "certpass"
	inb.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&inb).Error; err != nil {
		t.Fatal(err)
	}

	users := specInbound(t, s, "o1").Users
	if len(users) != 2 {
		t.Fatalf("spec users = %+v, want 2", users)
	}
	byCN := map[string]model.User{}
	for _, u := range users {
		byCN[u.VPNUsername] = u
		if u.VPNPassword != "secret-1" {
			t.Fatalf("entry %q password = %q, want the user-level password", u.VPNUsername, u.VPNPassword)
		}
	}
	if got := byCN["alice-vpn"]; len(got.OVPNSubnets) != 1 || got.OVPNSubnets[0] != "192.168.1.0/24" || len(got.OVPNPushDNS) != 0 {
		t.Fatalf("default device net = %+v", got)
	}
	if got := byCN[devCN]; len(got.OVPNSubnets) != 1 || got.OVPNSubnets[0] != "192.168.2.0/24" ||
		len(got.OVPNPushDNS) != 1 || got.OVPNPushDNS[0] != "192.168.2.1" {
		t.Fatalf("named device net = %+v", got)
	}
}

func TestOVPNClientNetCrossDeviceConflict(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)
	dev, err := s.issueOVPNDeviceCert(alice, "phone")
	if err != nil {
		t.Fatal(err)
	}
	put := func(body map[string]any) (int, map[string]any) {
		return c.do("PUT", "/users/"+aliceID+"/ovpn-client-net", body)
	}
	if code, out := put(map[string]any{"inboundId": "o1", "subnets": []string{"192.168.1.0/24"}}); code != 200 {
		t.Fatalf("put default: %d %v", code, out)
	}
	// The same user's OTHER device may not announce an overlapping
	// LAN (batch 1 widens the conflict scope across devices).
	if code, out := put(map[string]any{"inboundId": "o1", "deviceId": dev.DeviceID,
		"subnets": []string{"192.168.1.128/25"}}); code == 200 {
		t.Fatalf("cross-device overlapping subnet accepted: %v", out)
	}
	// A disjoint announcement for that device is fine.
	if code, out := put(map[string]any{"inboundId": "o1", "deviceId": dev.DeviceID,
		"subnets": []string{"192.168.9.0/24"}}); code != 200 {
		t.Fatalf("put device disjoint: %d %v", code, out)
	}
	// Rewriting the default device's own row with its own subnet
	// stays fine (the row being written is excluded).
	if code, out := put(map[string]any{"inboundId": "o1", "subnets": []string{"192.168.1.0/24"}}); code != 200 {
		t.Fatalf("rewrite own row: %d %v", code, out)
	}
	// And the device row may not move onto the default's subnet
	// either (direction is symmetric).
	if code, out := put(map[string]any{"inboundId": "o1", "deviceId": dev.DeviceID,
		"subnets": []string{"192.168.1.0/24"}}); code == 200 {
		t.Fatalf("device moving onto default subnet accepted: %v", out)
	}
}
