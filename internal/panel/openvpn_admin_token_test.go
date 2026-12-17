package panel

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Admin-issued one-time OpenVPN download links: a full administrator
// mints the same token the portal QR flow mints (same endpoint,
// same TTL, same one-shot consumption), the mint is audited, and
// the entitlement / role gates match the self-service issue.

func ovpnAdminAPIClient(t *testing.T, s *Server, base string) *apiClient {
	t.Helper()
	ac := &apiClient{t: t, base: base + s.cfg.APIBase()}
	code, out := ac.do("POST", "/auth/login", map[string]string{"username": "root", "password": "old-password"})
	if code != 200 {
		t.Fatalf("admin login: %d %v", code, out)
	}
	ac.tok = out["token"].(string)
	// Re-verify like newAdminClient does, so sudo-gated helpers
	// (staffLogin creating staff accounts) work from this client.
	if code, out := ac.do("POST", "/auth/sudo", map[string]string{"password": "old-password"}); code != 200 {
		t.Fatalf("sudo: %d %v", code, out)
	}
	return ac
}

// mintAdminLink issues one admin link for (userID, inboundID) and
// returns the download path carried by the returned URL.
func mintAdminLink(t *testing.T, ac *apiClient, userID, inboundID, certID string) string {
	t.Helper()
	body := map[string]any{"userId": userID, "inboundId": inboundID}
	if certID != "" {
		body["certId"] = certID
	}
	code, out := ac.do("POST", "/openvpn/certs/token-link", body)
	if code != 200 {
		t.Fatalf("admin token link: %d %v", code, out)
	}
	raw, _ := out["url"].(string)
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(u.Path, "/u/vpn/ovpn-dl/") {
		t.Fatalf("admin link url = %q, want a one-time download URL", raw)
	}
	if out["inboundTag"] != "ovpn-jp" || out["expiresAt"] == "" {
		t.Fatalf("admin link response = %v", out)
	}
	return u.Path
}

func TestOVPNAdminTokenLinkFlowAndAudit(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	ac := ovpnAdminAPIClient(t, s, base)
	anon := newShopClient(t, base)

	// The session download is the byte reference the token download
	// must match (the shared assembly path).
	c := portalGameClient(t, base, s, alice)
	code, profile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("session download: %d", code)
	}

	path := mintAdminLink(t, ac, alice.ID, "o1", "")

	// The mint is audited with the acting admin, the target user
	// and the inbound.
	var issue store.AuditLog
	if err := s.st.DB.Where("action = ?", "user.ovpn_token_issue_admin").First(&issue).Error; err != nil {
		t.Fatal(err)
	}
	if issue.Admin != "root" || issue.Target != "alice" || !strings.Contains(issue.Detail, "ovpn-jp") || issue.IP == "" {
		t.Fatalf("issue audit = %+v", issue)
	}

	// Anonymous download with the link serves alice's profile once.
	code, hdr, body := qrRaw(t, anon, path)
	if code != http.StatusOK {
		t.Fatalf("token download: %d %s", code, body)
	}
	if string(body) != profile && stripTLSCryptV2(t, string(body)) != stripTLSCryptV2(t, profile) {
		t.Fatal("admin link must serve the same profile as the session download")
	}
	if cd := hdr.Get("Content-Disposition"); !strings.Contains(cd, "ovpn-jp.ovpn") {
		t.Fatalf("token download disposition = %q", cd)
	}
	// Consumption is audited by the shared download path.
	var dl store.AuditLog
	if err := s.st.DB.Where("action = ?", "user.ovpn_token_download").First(&dl).Error; err != nil {
		t.Fatal(err)
	}
	if dl.Target != "alice" || !strings.Contains(dl.Detail, "ovpn-jp") {
		t.Fatalf("download audit = %+v", dl)
	}
	// Second use of the same link: refused, indistinguishable 404.
	if code, _, _ := qrRaw(t, anon, path); code != http.StatusNotFound {
		t.Fatalf("second token download: %d, want 404", code)
	}
}

func TestOVPNAdminTokenLinkReissueVoidsPrevious(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	ac := ovpnAdminAPIClient(t, s, base)
	anon := newShopClient(t, base)

	first := mintAdminLink(t, ac, alice.ID, "o1", "")
	second := mintAdminLink(t, ac, alice.ID, "o1", "")
	if first == second {
		t.Fatal("reissue must mint a fresh token")
	}
	if code, _, _ := qrRaw(t, anon, first); code != http.StatusNotFound {
		t.Fatalf("superseded admin link: %d, want 404", code)
	}
	if code, _, _ := qrRaw(t, anon, second); code != http.StatusOK {
		t.Fatalf("fresh admin link: %d", code)
	}
	var n int64
	if err := s.st.DB.Model(&store.OVPNProfileToken{}).Where("user_id = ?", alice.ID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("token rows for alice = %d, want 1 (reissue voids the unused one)", n)
	}
}

func TestOVPNAdminTokenLinkEntitlementAndTargets(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	ac := ovpnAdminAPIClient(t, s, base)

	// A user with no grant on the inbound: 403, and no token row is
	// left behind for them.
	bob := *alice
	bob.ID = "adm-bob"
	bob.Username = "adm-bob"
	bob.Email = "adm-bob@example.com"
	bob.UUID = "uuid-adm-bob"
	bob.SubToken = "subtok-adm-bob-00000001"
	bob.GameToken = ""
	bob.VPNUsername = "bob-vpn"
	if err := s.st.DB.Create(&bob).Error; err != nil {
		t.Fatal(err)
	}
	if code, out := ac.do("POST", "/openvpn/certs/token-link", map[string]any{"userId": bob.ID, "inboundId": "o1"}); code != http.StatusForbidden {
		t.Fatalf("unentitled admin link: %d %v, want 403", code, out)
	}
	var n int64
	if err := s.st.DB.Model(&store.OVPNProfileToken{}).Where("user_id = ?", bob.ID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("unentitled mint left %d token rows", n)
	}

	// Unknown user / unknown inbound: 404. Missing fields: 400.
	if code, _ := ac.do("POST", "/openvpn/certs/token-link", map[string]any{"userId": "nope", "inboundId": "o1"}); code != http.StatusNotFound {
		t.Fatalf("unknown user: %d, want 404", code)
	}
	if code, _ := ac.do("POST", "/openvpn/certs/token-link", map[string]any{"userId": alice.ID, "inboundId": "nope"}); code != http.StatusNotFound {
		t.Fatalf("unknown inbound: %d, want 404", code)
	}
	if code, _ := ac.do("POST", "/openvpn/certs/token-link", map[string]any{"userId": alice.ID}); code != http.StatusBadRequest {
		t.Fatalf("missing inboundId: %d, want 400", code)
	}
	// An unknown certificate id cannot bind a link.
	if code, _ := ac.do("POST", "/openvpn/certs/token-link", map[string]any{"userId": alice.ID, "inboundId": "o1", "certId": "nope"}); code != http.StatusNotFound {
		t.Fatalf("unknown certId: %d, want 404", code)
	}
}

func TestOVPNAdminTokenLinkCertBound(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	ac := ovpnAdminAPIClient(t, s, base)
	anon := newShopClient(t, base)

	code, out := ac.do("POST", "/users/"+alice.ID+"/ovpn-cert", nil)
	if code != 200 {
		t.Fatalf("issue cert: %d %v", code, out)
	}
	certID := out["ovpnCert"].(map[string]any)["id"].(string)

	path := mintAdminLink(t, ac, alice.ID, "o1", certID)
	if code, _, body := qrRaw(t, anon, path); code != http.StatusOK || !strings.Contains(string(body), "<cert>") {
		t.Fatalf("cert-bound download: %d", code)
	}
	var row store.OVPNProfileToken
	if err := s.st.DB.First(&row, "user_id = ?", alice.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.CertID != certID || row.UsedAt == nil {
		t.Fatalf("token row = %+v, want cert-bound and consumed", row)
	}
}

func TestOVPNAdminTokenLinkForbiddenForNonAdmins(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	owner := ovpnAdminAPIClient(t, s, base)
	body := map[string]any{"userId": alice.ID, "inboundId": "o1"}

	// Anonymous: no session at all.
	anon := &apiClient{t: t, base: base + s.cfg.APIBase()}
	if code, _ := anon.do("POST", "/openvpn/certs/token-link", body); code != http.StatusUnauthorized {
		t.Fatalf("anonymous mint: %d, want 401", code)
	}
	// A read-only staff role is rejected by the role guard, like
	// the other roster mutations.
	viewer, _ := staffLogin(t, owner, "staff-viewer", "viewer", []string{"n1"})
	if code, _ := viewer.do("POST", "/openvpn/certs/token-link", body); code != http.StatusForbidden {
		t.Fatalf("viewer mint: %d, want 403", code)
	}
	var n int64
	if err := s.st.DB.Model(&store.OVPNProfileToken{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rejected mints left %d token rows", n)
	}
}
