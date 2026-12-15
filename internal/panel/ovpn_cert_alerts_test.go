package panel

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

func ovpnAlertSetup(t *testing.T) (*Server, chan Event) {
	t.Helper()
	s := newTestServer(t)
	events := make(chan Event, 32)
	s.sinks = append(s.sinks, events)
	return s, events
}

func putUserCert(t *testing.T, s *Server, id, userID string, expiresAt time.Time, revoked bool) {
	t.Helper()
	cert := store.UserOVPNCert{ID: id, UserID: userID, Serial: "01", IssuedAt: expiresAt.AddDate(-2, 0, 0), ExpiresAt: expiresAt}
	if revoked {
		rt := expiresAt.AddDate(0, -1, 0)
		cert.RevokedAt = &rt
	}
	if err := s.st.DB.Create(&cert).Error; err != nil {
		t.Fatal(err)
	}
}

// selfSignedCAPEM builds a CA certificate PEM with a chosen expiry;
// the scan only parses the PEM, so no panel key material is involved.
func selfSignedCAPEM(t *testing.T, notAfter time.Time) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test ca"},
		NotBefore:             notAfter.AddDate(-10, 0, 0),
		NotAfter:              notAfter,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestOVPNCertAlertTierBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		left time.Duration
		want int
	}{
		{-time.Hour, 0}, // already expired
		{0, 0},          // expires exactly now
		{time.Hour, 7},  // inside the last week
		{7 * 24 * time.Hour, 7},
		{7*24*time.Hour + time.Hour, 30},
		{30 * 24 * time.Hour, 30},
		{30*24*time.Hour + time.Hour, 0},
		{90 * 24 * time.Hour, 0},
	}
	for _, tc := range cases {
		if got := ovpnCertAlertTier(now.Add(tc.left), now); got != tc.want {
			t.Fatalf("tier(left=%v) = %d, want %d", tc.left, got, tc.want)
		}
	}
}

func TestOVPNCertAlertUserCertTiersAndDedup(t *testing.T) {
	s, events := ovpnAlertSetup(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if err := s.st.DB.Create(&store.User{ID: "u1", Username: "alice", VPNUsername: "alice_vpn"}).Error; err != nil {
		t.Fatal(err)
	}
	exp := now.Add(20 * 24 * time.Hour)
	putUserCert(t, s, "c1", "u1", exp, false)

	s.checkOVPNCertAlertsAt(now)
	got := drainEvents(events)
	if len(got) != 1 || got[0].Kind != "ovpn_cert_expiry" || got[0].ResourceID != "user:c1" {
		t.Fatalf("want one tier-30 user cert event, got %+v", got)
	}
	if !strings.Contains(got[0].Text, "alice") || !strings.Contains(got[0].Text, "alice_vpn") ||
		!strings.Contains(got[0].Text, exp.Format("2006-01-02")) || !strings.Contains(got[0].Text, "剩余 20 天") ||
		!strings.Contains(got[0].Text, "重签") {
		t.Fatalf("text missing subject/expiry/days/guidance: %q", got[0].Text)
	}
	if got[0].Data["tier_days"] != 30 {
		t.Fatalf("tier_days = %v, want 30", got[0].Data["tier_days"])
	}

	// Same scan again: the dedup row must suppress a repeat.
	s.checkOVPNCertAlertsAt(now)
	if got := drainEvents(events); len(got) != 0 {
		t.Fatalf("duplicate alert on rescan: %+v", got)
	}

	// Fourteen days later the certificate enters the 7-day tier: one
	// more warning, then silence again.
	later := now.Add(14 * 24 * time.Hour)
	s.checkOVPNCertAlertsAt(later)
	got = drainEvents(events)
	if len(got) != 1 || got[0].Data["tier_days"] != 7 {
		t.Fatalf("want one tier-7 event, got %+v", got)
	}
	s.checkOVPNCertAlertsAt(later)
	if got := drainEvents(events); len(got) != 0 {
		t.Fatalf("duplicate tier-7 alert: %+v", got)
	}

	// A reissue (new expiry, same row identity) warns on its own
	// schedule instead of being suppressed by the old rows.
	newExp := later.Add(25 * 24 * time.Hour)
	if err := s.st.DB.Model(&store.UserOVPNCert{}).Where("id = ?", "c1").Update("expires_at", newExp).Error; err != nil {
		t.Fatal(err)
	}
	s.checkOVPNCertAlertsAt(later)
	got = drainEvents(events)
	if len(got) != 1 || got[0].Data["tier_days"] != 30 {
		t.Fatalf("want a fresh tier-30 event after reissue, got %+v", got)
	}
}

func TestOVPNCertAlertSkipsRevokedExpiredAndFar(t *testing.T) {
	s, events := ovpnAlertSetup(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if err := s.st.DB.Create(&store.User{ID: "u1", Username: "bob"}).Error; err != nil {
		t.Fatal(err)
	}
	putUserCert(t, s, "revoked", "u1", now.Add(5*24*time.Hour), true)
	putUserCert(t, s, "expired", "u1", now.Add(-time.Hour), false)
	putUserCert(t, s, "far", "u1", now.Add(60*24*time.Hour), false)
	s.checkOVPNCertAlertsAt(now)
	if got := drainEvents(events); len(got) != 0 {
		t.Fatalf("revoked/expired/far certificates alerted: %+v", got)
	}
	var count int64
	s.st.DB.Model(&store.OVPNCertAlert{}).Count(&count)
	if count != 0 {
		t.Fatalf("dedup rows written for skipped certs: %d", count)
	}
}

func TestOVPNCertAlertCoversCAAndServerCerts(t *testing.T) {
	s, events := ovpnAlertSetup(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	caExp := now.Add(5 * 24 * time.Hour)
	prevExp := now.Add(20 * 24 * time.Hour)
	for id, exp := range map[string]time.Time{ovpnCAID: caExp, ovpnCAPreviousID: prevExp} {
		if err := s.st.DB.Create(&store.VPNCa{ID: id, CertPEM: selfSignedCAPEM(t, exp), CreatedAt: now.AddDate(-9, 0, 0)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.st.DB.Create(&store.Inbound{ID: "in1", Tag: "ovpn-hk"}).Error; err != nil {
		t.Fatal(err)
	}
	srvExp := now.Add(10 * 24 * time.Hour)
	if err := s.st.DB.Create(&store.OVPNServerCert{InboundID: "in1", Serial: "02", ExpiresAt: srvExp}).Error; err != nil {
		t.Fatal(err)
	}

	s.checkOVPNCertAlertsAt(now)
	got := drainEvents(events)
	byResource := map[string]Event{}
	for _, e := range got {
		byResource[e.ResourceID] = e
	}
	if len(got) != 3 {
		t.Fatalf("want CA + previous CA + server cert events, got %+v", got)
	}
	if e, ok := byResource["ca:default"]; !ok || e.Data["tier_days"] != 7 || !strings.Contains(e.Text, "OpenVPN CA") || !strings.Contains(e.Text, "轮换 CA") {
		t.Fatalf("signing CA event wrong: %+v", e)
	}
	if e, ok := byResource["ca:previous"]; !ok || e.Data["tier_days"] != 30 || !strings.Contains(e.Text, "旧 CA") || !strings.Contains(e.Text, "退役") {
		t.Fatalf("previous CA event wrong: %+v", e)
	}
	if e, ok := byResource["server:in1"]; !ok || e.Data["tier_days"] != 30 || !strings.Contains(e.Text, "ovpn-hk") {
		t.Fatalf("server cert event wrong: %+v", e)
	}
	// And none of them repeat.
	s.checkOVPNCertAlertsAt(now)
	if got := drainEvents(events); len(got) != 0 {
		t.Fatalf("duplicate CA/server alerts: %+v", got)
	}
}

func TestOVPNCertAlertDisabled(t *testing.T) {
	s, events := ovpnAlertSetup(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if err := s.st.DB.Create(&store.User{ID: "u1", Username: "carol"}).Error; err != nil {
		t.Fatal(err)
	}
	putUserCert(t, s, "c1", "u1", now.Add(3*24*time.Hour), false)
	s.st.SetSetting("ovpn_cert_alert_enabled", "false")
	s.checkOVPNCertAlertsAt(now)
	if got := drainEvents(events); len(got) != 0 {
		t.Fatalf("alerted while disabled: %+v", got)
	}
	s.st.SetSetting("ovpn_cert_alert_enabled", "true")
	s.checkOVPNCertAlertsAt(now)
	if got := drainEvents(events); len(got) != 1 {
		t.Fatalf("want one alert after re-enabling, got %+v", got)
	}
}

func TestOVPNCertAlertSettingsValidation(t *testing.T) {
	_, _, c := newAdminClient(t)
	if code, out := c.do("PUT", "/settings", map[string]string{"ovpn_cert_alert_enabled": "yes"}); code != 400 {
		t.Fatalf("PUT invalid switch = %d (%v), want 400", code, out)
	}
	if code, out := c.do("PUT", "/settings", map[string]string{"ovpn_cert_alert_enabled": "false"}); code != 200 {
		t.Fatalf("PUT valid switch = %d (%v), want 200", code, out)
	}
}
