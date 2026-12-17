package panel

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Custom client directives (ovpn enhancement: directives
// passthrough): the inbound's client append block rides every
// profile download path — the portal session download and the
// one-time-token (QR) download — because both funnel through
// assembleOVPN. With the block empty the profile carries no append
// marker and stays byte-identical to the plain assembly.

const ovpnClientExtraBlock = "# polaris: custom client directives\nverb 4\nmute 10\n"

func setOVPNClientExtra(t *testing.T, s *Server, extra string) {
	t.Helper()
	var in store.Inbound
	if err := s.st.DB.First(&in, "id = ?", "o1").Error; err != nil {
		t.Fatal(err)
	}
	m := s.toModelInbound(&in)
	m.Protocol.OVPNClientExtra = extra
	in.Protocol = store.NewJSON(m.Protocol)
	if err := s.st.DB.Save(&in).Error; err != nil {
		t.Fatal(err)
	}
}

func TestOVPNClientExtraRidesDownloads(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	c := portalGameClient(t, base, s, alice)
	anon := newShopClient(t, base)

	// Baseline: no append block, no marker.
	code, baseProfile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("baseline download: %d %s", code, baseProfile)
	}
	if strings.Contains(baseProfile, "custom client directives") {
		t.Fatalf("baseline profile carries the append marker:\n%s", baseProfile)
	}

	setOVPNClientExtra(t, s, "verb 4\nmute 10\n")

	// Portal session download carries the block, appended last.
	code, profile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("download: %d %s", code, profile)
	}
	if !strings.HasSuffix(profile, ovpnClientExtraBlock) {
		t.Fatalf("portal profile does not end with the append block:\n%s", profile)
	}
	// Everything before the marker is the baseline assembly (modulo
	// the time-dependent tls-crypt-v2 wrap).
	if stripTLSCryptV2(t, strings.TrimSuffix(profile, ovpnClientExtraBlock)) != stripTLSCryptV2(t, baseProfile) {
		t.Fatal("append block disturbed the assembled profile")
	}

	// One-time-token (QR) download carries it too.
	code, _, pngBytes := qrRaw(t, c, "/u/vpn/ovpn/o1/qr")
	if code != http.StatusOK {
		t.Fatalf("qr: %d", code)
	}
	raw := decodeQRSymbol(t, pngBytes)
	path := raw[strings.Index(raw, "/u/vpn/ovpn-dl/"):]
	code, _, dl := qrRaw(t, anon, path)
	if code != http.StatusOK || !strings.HasSuffix(string(dl), ovpnClientExtraBlock) {
		t.Fatalf("token download: %d, ends with append block: %v", code, strings.HasSuffix(string(dl), ovpnClientExtraBlock))
	}

	// Whitespace-only extra is the same as empty: byte-identical to
	// the baseline assembly (again modulo the tls-crypt-v2 wrap).
	setOVPNClientExtra(t, s, "  \n\n")
	code, wsProfile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("whitespace download: %d", code)
	}
	if stripTLSCryptV2(t, wsProfile) != stripTLSCryptV2(t, baseProfile) {
		t.Fatal("whitespace-only client extra changed the profile bytes")
	}
}

// Save-time rejection: a forbidden directive in either block fails
// inbound creation with a 400 naming the line, before anything is
// stored.
func TestOVPNDirectivesSaveRejected(t *testing.T) {
	_, c, _ := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	body := func(extra map[string]any) map[string]any {
		p := map[string]any{"type": "openvpn", "vpnPoolV4": "10.12.0.0/24"}
		for k, v := range extra {
			p[k] = v
		}
		return map[string]any{
			"nodeId": "n1", "tag": "ovpn-bad", "port": 1195, "core": "openvpn",
			"protocol": p, "transport": map[string]any{"type": "udp"},
			"security": map[string]any{"type": "none"}, "enabled": true,
		}
	}
	code, out := c.do("POST", "/inbounds", body(map[string]any{
		"ovpnServerDirectives": "verb 4\nmanagement 127.0.0.1 7505\n",
	}))
	msg := fmt.Sprint(out)
	if code != http.StatusBadRequest || !strings.Contains(msg, "management") || !strings.Contains(msg, "第 2 行") {
		t.Fatalf("server directives save: %d %v, want 400 naming management on line 2", code, out)
	}
	code, out = c.do("POST", "/inbounds", body(map[string]any{
		"ovpnClientExtra": "<ca>\nx\n</ca>\n",
	}))
	msg = fmt.Sprint(out)
	if code != http.StatusBadRequest || !strings.Contains(msg, "ca") {
		t.Fatalf("client extra save: %d %v, want 400 naming the <ca> block", code, out)
	}
}
