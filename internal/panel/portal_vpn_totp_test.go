package panel

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/vpntotp"
)

// OpenVPN TOTP (ovpn-totp): portal binding must not take effect
// before a code verifies, the spec must carry the seed only for a
// bound user on a TOTP-required inbound, and the portal must call
// out a required-but-unbound user explicitly.

func totpFixture(t *testing.T) (*Server, string, *store.User) {
	t.Helper()
	s, base, alice, _ := ovpnBatch3Fixture(t)
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&in)
	m.Protocol.OVPNMode = "certpass"
	m.Protocol.OVPNTOTPRequired = true
	in.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&in).Error; err != nil {
		t.Fatal(err)
	}
	return s, base, alice
}

func reloadUser(t *testing.T, s *Server, id string) *store.User {
	t.Helper()
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return &u
}

func TestVPNTOTPBindFlow(t *testing.T) {
	s, base, alice := totpFixture(t)
	c := portalGameClient(t, base, s, alice)

	// The page must name the problem before binding: a required
	// inbound + no seed = refused at connect time.
	code, page := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "还没绑定") || !strings.Contains(page, "要求 TOTP 二次验证") {
		t.Fatalf("vpn page should warn the unbound user: %d", code)
	}

	// Setup mints a pending seed only: nothing is enabled yet.
	code, body := c.req("POST", "/u/vpn/totp/setup", map[string]any{}, true)
	if code != http.StatusOK {
		t.Fatalf("setup: %d %s", code, body)
	}
	var setup struct {
		Secret     string `json:"secret"`
		OTPAuthURL string `json:"otpauthUrl"`
	}
	if err := json.Unmarshal([]byte(body), &setup); err != nil || setup.Secret == "" {
		t.Fatalf("setup body: %v %s", err, body)
	}
	if !strings.HasPrefix(setup.OTPAuthURL, "otpauth://totp/") || !strings.Contains(setup.OTPAuthURL, "secret="+setup.Secret) {
		t.Fatalf("otpauth URL: %s", setup.OTPAuthURL)
	}
	u := reloadUser(t, s, alice.ID)
	if u.VPNTOTPEnabled || u.VPNTOTPSecretEnc != "" || u.VPNTOTPPendingEnc == "" {
		t.Fatal("pending seed must not be active before verification")
	}
	if s.st.Box.MustOpen(u.VPNTOTPPendingEnc) != setup.Secret {
		t.Fatal("pending seed stored sealed does not match the shown secret")
	}

	// A wrong code changes nothing.
	good, err := vpntotp.Code(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	wrong := "000000"
	if wrong == good {
		wrong = "111111"
	}
	if code, body := c.req("POST", "/u/vpn/totp/enable", map[string]any{"code": wrong}, true); code != http.StatusBadRequest {
		t.Fatalf("enable with wrong code: %d %s", code, body)
	}
	u = reloadUser(t, s, alice.ID)
	if u.VPNTOTPEnabled || u.VPNTOTPSecretEnc != "" {
		t.Fatal("failed verification must not activate the seed")
	}

	// The right code promotes pending -> active atomically.
	if code, body := c.req("POST", "/u/vpn/totp/enable", map[string]any{"code": good}, true); code != http.StatusOK {
		t.Fatalf("enable: %d %s", code, body)
	}
	u = reloadUser(t, s, alice.ID)
	if !u.VPNTOTPEnabled || u.VPNTOTPPendingEnc != "" || s.st.Box.MustOpen(u.VPNTOTPSecretEnc) != setup.Secret {
		t.Fatal("verified seed must be active with the pending slot cleared")
	}

	// The warning is gone once bound.
	code, page = c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || strings.Contains(page, "还没绑定") {
		t.Fatalf("bound user must not see the unbound warning: %d", code)
	}

	// Reset: a new setup + verify replaces the seed; the old one is
	// out of service from that moment.
	code, body = c.req("POST", "/u/vpn/totp/setup", map[string]any{}, true)
	if code != http.StatusOK {
		t.Fatalf("re-setup: %d %s", code, body)
	}
	var setup2 struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal([]byte(body), &setup2); err != nil || setup2.Secret == "" || setup2.Secret == setup.Secret {
		t.Fatalf("re-setup body: %v %s", err, body)
	}
	u = reloadUser(t, s, alice.ID)
	if s.st.Box.MustOpen(u.VPNTOTPSecretEnc) != setup.Secret {
		t.Fatal("active seed must keep working until the replacement verifies")
	}
	code2, err := vpntotp.Code(setup2.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if code, body := c.req("POST", "/u/vpn/totp/enable", map[string]any{"code": code2}, true); code != http.StatusOK {
		t.Fatalf("re-enable: %d %s", code, body)
	}
	u = reloadUser(t, s, alice.ID)
	if s.st.Box.MustOpen(u.VPNTOTPSecretEnc) != setup2.Secret {
		t.Fatal("reset must replace the active seed")
	}

	// Unbind needs a code from the active seed.
	if code, _ := c.req("POST", "/u/vpn/totp/disable", map[string]any{"code": wrong}, true); code != http.StatusBadRequest {
		t.Fatalf("disable with wrong code: %d", code)
	}
	now2, err := vpntotp.Code(setup2.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if code, body := c.req("POST", "/u/vpn/totp/disable", map[string]any{"code": now2}, true); code != http.StatusOK {
		t.Fatalf("disable: %d %s", code, body)
	}
	u = reloadUser(t, s, alice.ID)
	if u.VPNTOTPEnabled || u.VPNTOTPSecretEnc != "" || u.VPNTOTPPendingEnc != "" {
		t.Fatal("disable must clear every seed field")
	}
}

func TestVPNTOTPSpecCarriesSeedOnlyWhenBoundAndRequired(t *testing.T) {
	s, _, alice := totpFixture(t)
	if _, err := s.issueOVPNCert(alice); err != nil {
		t.Fatalf("issue cert: %v", err)
	}
	// Unbound: served (so the helper can refuse her by marker) but
	// no seed in the spec.
	in := specInbound(t, s, "o1")
	if len(in.Users) != 1 || in.Users[0].VPNTOTPSecret != "" {
		t.Fatalf("unbound spec users = %+v", in.Users)
	}
	// Bind directly at the store layer.
	secret, err := vpntotp.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", alice.ID).Updates(map[string]any{
		"vpn_totp_secret_enc": s.st.Box.Seal(secret), "vpn_totp_enabled": true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	in = specInbound(t, s, "o1")
	if len(in.Users) != 1 || in.Users[0].VPNTOTPSecret != secret {
		t.Fatalf("bound spec users = %+v, want the seed", in.Users)
	}
	// Switch off: the seed must stop flowing even though the user
	// is still bound.
	var inb store.Inbound
	if err := s.st.DB.First(&inb, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&inb)
	m.Protocol.OVPNTOTPRequired = false
	inb.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&inb).Error; err != nil {
		t.Fatal(err)
	}
	in = specInbound(t, s, "o1")
	if len(in.Users) != 1 || in.Users[0].VPNTOTPSecret != "" {
		t.Fatalf("switch-off spec users = %+v, want no seed", in.Users)
	}
}

var _ = model.ProtoOpenVPN
