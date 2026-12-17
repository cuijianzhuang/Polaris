package panel

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN page operations batch 2: administrator direct profile
// download (same assembly path as self-service, audited, owner
// only), the redacted technical-support bundle, and the summary
// strip aggregation.

// ovpnRawGet performs an authenticated raw GET against the API base
// of an apiClient and returns status, headers and body bytes.
func ovpnRawGet(t *testing.T, ac *apiClient, path string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest("GET", ac.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ac.tok != "" {
		req.Header.Set("Authorization", "Bearer "+ac.tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, b
}

func ovpnDownloadPath(userID, inboundID, certID string) string {
	q := url.Values{"userId": {userID}, "inboundId": {inboundID}}
	if certID != "" {
		q.Set("certId", certID)
	}
	return "/openvpn/certs/download?" + q.Encode()
}

func TestOVPNAdminProfileDownloadMatchesSelfService(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	ac := ovpnAdminAPIClient(t, s, base)

	code, out := ac.do("POST", "/users/"+alice.ID+"/ovpn-cert", nil)
	if code != 200 {
		t.Fatalf("issue cert: %d %v", code, out)
	}
	certID := out["ovpnCert"].(map[string]any)["id"].(string)

	// The self-service download of the same device certificate is
	// the byte reference (modulo the tls-crypt-v2 wrap, which is
	// re-wrapped per assembly — the #692 normalisation).
	pc := portalGameClient(t, base, s, alice)
	code, profile := pc.req("GET", "/u/vpn/ovpn/o1?certId="+certID, nil, false)
	if code != http.StatusOK {
		t.Fatalf("session download: %d", code)
	}

	code, hdr, body := ovpnRawGet(t, ac, ovpnDownloadPath(alice.ID, "o1", certID))
	if code != http.StatusOK {
		t.Fatalf("admin download: %d %s", code, body)
	}
	if string(body) != profile && stripTLSCryptV2(t, string(body)) != stripTLSCryptV2(t, profile) {
		t.Fatal("admin download must serve the same profile as the self-service download")
	}
	if cd := hdr.Get("Content-Disposition"); !strings.Contains(cd, "ovpn-jp.ovpn") {
		t.Fatalf("admin download disposition = %q", cd)
	}

	// The download is audited with the acting admin, the target
	// user, the certificate and the inbound.
	var row store.AuditLog
	if err := s.st.DB.Where("action = ?", "user.ovpn_profile_download_admin").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Admin != "root" || row.Target != "alice" ||
		!strings.Contains(row.Detail, "ovpn-jp") || !strings.Contains(row.Detail, certID) {
		t.Fatalf("download audit = %+v", row)
	}

	// Without certId the default device is served, same as the
	// portal's plain download.
	if code, _, _ := ovpnRawGet(t, ac, ovpnDownloadPath(alice.ID, "o1", "")); code != http.StatusOK {
		t.Fatalf("admin default-device download: %d", code)
	}
}

func TestOVPNAdminProfileDownloadGates(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	ac := ovpnAdminAPIClient(t, s, base)
	path := ovpnDownloadPath(alice.ID, "o1", "")

	// Anonymous: no session at all.
	anon := &apiClient{t: t, base: base + s.cfg.APIBase()}
	if code, _, _ := ovpnRawGet(t, anon, path); code != http.StatusUnauthorized {
		t.Fatalf("anonymous download: %d, want 401", code)
	}
	// A read-only staff role is rejected by the role guard, like
	// the other roster endpoints.
	viewer, _ := staffLogin(t, ac, "staff-viewer", "viewer", []string{"n1"})
	if code, _, _ := ovpnRawGet(t, viewer, path); code != http.StatusForbidden {
		t.Fatalf("viewer download: %d, want 403", code)
	}
	// A user with no grant on the inbound: 403 from the shared
	// entitlement gate.
	bob := *alice
	bob.ID = "dl-bob"
	bob.Username = "dl-bob"
	bob.Email = "dl-bob@example.com"
	bob.UUID = "uuid-dl-bob"
	bob.SubToken = "subtok-dl-bob-0000000001"
	bob.GameToken = ""
	bob.VPNUsername = "bob-vpn"
	if err := s.st.DB.Create(&bob).Error; err != nil {
		t.Fatal(err)
	}
	if code, _, _ := ovpnRawGet(t, ac, ovpnDownloadPath(bob.ID, "o1", "")); code != http.StatusForbidden {
		t.Fatalf("unentitled download: %d, want 403", code)
	}
	// Unknown user / unknown certificate: 404.
	if code, _, _ := ovpnRawGet(t, ac, ovpnDownloadPath("nope", "o1", "")); code != http.StatusNotFound {
		t.Fatalf("unknown user download: %d, want 404", code)
	}
	if code, _, _ := ovpnRawGet(t, ac, ovpnDownloadPath(alice.ID, "o1", "nope")); code != http.StatusNotFound {
		t.Fatalf("unknown cert download: %d, want 404", code)
	}
	// None of the rejected attempts may be audited as a download.
	var n int64
	if err := s.st.DB.Model(&store.AuditLog{}).Where("action = ?", "user.ovpn_profile_download_admin").Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rejected downloads left %d audit rows", n)
	}
}

func TestOVPNSupportBundleRedaction(t *testing.T) {
	s, base, alice, serverKey := ovpnBatch3Fixture(t)
	ac := ovpnAdminAPIClient(t, s, base)

	code, out := ac.do("POST", "/users/"+alice.ID+"/ovpn-cert", nil)
	if code != 200 {
		t.Fatalf("issue cert: %d %v", code, out)
	}
	cert, err := s.activeOVPNCert(alice.ID)
	if err != nil || cert == nil {
		t.Fatalf("active cert: %v", err)
	}
	// Plant a TOTP seed on the user (sealed at rest, like the real
	// binding flow stores it).
	const totpSeed = "JBSWY3DPEHPK3PXQ"
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", alice.ID).
		Update("VPNTOTPSecretEnc", s.st.Box.Seal(totpSeed)).Error; err != nil {
		t.Fatal(err)
	}
	// The sealed tls-crypt server key as stored on the inbound.
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	sealedServerKey := s.toModelInbound(&in).Protocol.OVPNTLSServerKey
	if sealedServerKey == "" {
		t.Fatal("fixture inbound has no sealed server key")
	}
	clientKeyPEM := s.st.Box.MustOpen(cert.KeyEnc)
	kcPlain := s.st.Box.MustOpen(cert.TLSCryptKeyEnc)

	data, err := s.buildOVPNSupportBundle(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("build bundle: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("bundle is not a zip: %v", err)
	}
	var all strings.Builder
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
		all.WriteString("\n")
		if f.Name == "certificates.csv" && !strings.Contains(string(b), cert.Serial) {
			t.Fatalf("certificates.csv lacks the issued serial:\n%s", b)
		}
	}
	for _, want := range []string{"README.txt", "summary.txt", "inbounds.txt", "cores.txt", "certificates.csv", "events.txt"} {
		if !names[want] {
			t.Fatalf("bundle lacks %s (has %v)", want, names)
		}
	}
	joined := all.String()
	forbidden := map[string]string{
		"private key block":    "PRIVATE KEY-----",
		"client private key":   strings.TrimSpace(clientKeyPEM)[40:80],
		"tls-crypt Kc plain":   strings.TrimSpace(kcPlain)[:16],
		"tls server key plain": string(serverKey)[:24],
		"tls server key seal":  sealedServerKey[:24],
		"vpn password":         "secret-1",
		"totp seed":            totpSeed,
		"subscription token":   alice.SubToken,
	}
	for label, needle := range forbidden {
		if strings.Contains(joined, needle) {
			t.Fatalf("support bundle leaks %s", label)
		}
	}
	// The summary carries the panel version and the node roster.
	if !strings.Contains(joined, "panelVersion: "+Version) || !strings.Contains(joined, "line-jp") {
		t.Fatalf("bundle summary incomplete:\n%s", joined)
	}

	// The HTTP endpoint serves the same zip and audits generation.
	code, hdr, body := ovpnRawGet(t, ac, "/openvpn/support-bundle")
	if code != http.StatusOK {
		t.Fatalf("support bundle endpoint: %d %s", code, body)
	}
	if ct := hdr.Get("Content-Type"); !strings.Contains(ct, "application/zip") {
		t.Fatalf("support bundle content type = %q", ct)
	}
	if _, err := zip.NewReader(bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("endpoint bundle is not a zip: %v", err)
	}
	var audit store.AuditLog
	if err := s.st.DB.Where("action = ?", "openvpn.support_bundle").First(&audit).Error; err != nil {
		t.Fatal(err)
	}
	if audit.Admin != "root" {
		t.Fatalf("bundle audit = %+v", audit)
	}
	// A read-only staff role cannot generate a bundle.
	viewer, _ := staffLogin(t, ac, "staff-viewer", "viewer", []string{"n1"})
	if code, _, _ := ovpnRawGet(t, viewer, "/openvpn/support-bundle"); code != http.StatusForbidden {
		t.Fatalf("viewer bundle: %d, want 403", code)
	}
}

func TestOVPNSummaryCounts(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	ac := ovpnAdminAPIClient(t, s, base)

	code, out := ac.do("GET", "/openvpn/summary", nil)
	if code != 200 {
		t.Fatalf("summary: %d %v", code, out)
	}
	if out["nodes"] != float64(1) || out["sessions"] != float64(0) || out["certs"] != float64(0) || out["expiring"] != float64(0) {
		t.Fatalf("empty summary = %v", out)
	}

	if code, out := ac.do("POST", "/users/"+alice.ID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("issue cert: %d %v", code, out)
	}
	code, out = ac.do("GET", "/openvpn/summary", nil)
	if code != 200 || out["certs"] != float64(1) || out["expiring"] != float64(0) {
		t.Fatalf("summary after issue: %d %v", code, out)
	}

	// Move the certificate into the 30-day warning window: the
	// summary's expiring count follows the roster predicate.
	if err := s.st.DB.Model(&store.UserOVPNCert{}).Where("user_id = ?", alice.ID).
		Update("expires_at", time.Now().AddDate(0, 0, 10)).Error; err != nil {
		t.Fatal(err)
	}
	code, out = ac.do("GET", "/openvpn/summary", nil)
	if code != 200 || out["expiring"] != float64(1) {
		t.Fatalf("summary expiring: %d %v", code, out)
	}
}
