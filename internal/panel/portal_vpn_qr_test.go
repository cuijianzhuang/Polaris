package panel

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN QR delivery (one-time link scheme): the QR code carries
// only a one-time download URL — the token is stored hashed, bound
// to the user and inbound, lives five minutes and is consumed by
// the first download. The tests decode the served symbol and walk
// the whole flow over HTTP, including the anonymous token download.

// stripTLSCryptV2 removes the tls-crypt-v2 key block from an assembled
// profile. The wrap embeds the current Unix time (pki.WrapTLSCryptV2),
// so two assemblies of the same profile differ inside this block
// whenever they straddle a second boundary; everything outside it is
// deterministic. Both profiles must still carry the block.
func stripTLSCryptV2(t *testing.T, profile string) string {
	t.Helper()
	start := strings.Index(profile, "<tls-crypt-v2>")
	end := strings.Index(profile, "</tls-crypt-v2>")
	if start < 0 || end < 0 || end < start {
		t.Fatalf("profile lacks a tls-crypt-v2 block")
	}
	return profile[:start] + "<tls-crypt-v2>*</tls-crypt-v2>" + profile[end+len("</tls-crypt-v2>"):]
}

func qrRaw(t *testing.T, p *portalClient, path string) (int, http.Header, []byte) {
	t.Helper()
	r, _ := http.NewRequest("GET", p.base+path, nil)
	resp, err := p.hc.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

// padWhite returns img centred on a larger white canvas.
func padWhite(img image.Image, margin int) image.Image {
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx()+2*margin, b.Dy()+2*margin))
	draw.Draw(out, out.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(out, image.Rect(margin, margin, margin+b.Dx(), margin+b.Dy()), img, b.Min, draw.Src)
	return out
}

// rotate90 returns img rotated by k quarter turns clockwise.
func rotate90(img image.Image, k int) image.Image {
	for ; k > 0; k-- {
		b := img.Bounds()
		out := image.NewRGBA(image.Rect(0, 0, b.Dy(), b.Dx()))
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				out.Set(b.Dy()-1-y, x, img.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		img = out
	}
	return img
}

func tryDecodeQR(img image.Image) (string, error) {
	src := gozxing.NewLuminanceSourceFromImage(img)
	harder := map[gozxing.DecodeHintType]interface{}{
		gozxing.DecodeHintType_TRY_HARDER: true,
	}
	var lastErr error
	for _, attempt := range []struct {
		bin   gozxing.Binarizer
		hints map[gozxing.DecodeHintType]interface{}
	}{
		{gozxing.NewHybridBinarizer(src), nil},
		{gozxing.NewHybridBinarizer(src), harder},
		{gozxing.NewGlobalHistgramBinarizer(src), harder},
	} {
		bmp, err := gozxing.NewBinaryBitmap(attempt.bin)
		if err != nil {
			lastErr = err
			continue
		}
		res, err := qrcode.NewQRCodeReader().Decode(bmp, attempt.hints)
		if err == nil {
			return res.GetText(), nil
		}
		lastErr = err
	}
	return "", lastErr
}

// decodeQRSymbol decodes the single QR symbol in a PNG response.
// gozxing is a much weaker decoder than a phone scanner, so verify
// the way a resilient scanner would — extra quiet zone and
// rotations — before declaring the symbol unreadable.
func decodeQRSymbol(t *testing.T, pngBytes []byte) string {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("QR response is not a PNG: %v", err)
	}
	variants := []image.Image{img, padWhite(img, 90)}
	for k := 1; k <= 3; k++ {
		variants = append(variants, rotate90(img, k))
	}
	var lastErr error
	for _, v := range variants {
		txt, err := tryDecodeQR(v)
		if err == nil {
			return txt
		}
		lastErr = err
	}
	t.Fatalf("decode QR symbol: %v", lastErr)
	return ""
}

// mintQRPath runs the QR endpoint for alice's o1 inbound and
// returns the path of the one-time download URL the symbol carries.
func mintQRPath(t *testing.T, c *portalClient) string {
	t.Helper()
	code, hdr, pngBytes := qrRaw(t, c, "/u/vpn/ovpn/o1/qr")
	if code != http.StatusOK {
		t.Fatalf("qr: %d %s", code, pngBytes)
	}
	if ct := hdr.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("qr content type = %q", ct)
	}
	if cc := hdr.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("qr cache control = %q, want no-store (the code carries a live credential)", cc)
	}
	raw := decodeQRSymbol(t, pngBytes)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("QR payload is not a URL: %q", raw)
	}
	if !strings.HasPrefix(u.Path, "/u/vpn/ovpn-dl/") {
		t.Fatalf("QR payload path = %q, want a one-time download URL", u.Path)
	}
	if strings.Contains(raw, "BEGIN") || strings.Contains(raw, "<key>") {
		t.Fatal("QR payload must carry only the URL, never profile material")
	}
	return u.Path
}

func TestOVPNPortalQRTokenFlow(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	c := portalGameClient(t, base, s, alice)
	anon := newShopClient(t, base)

	// The portal page offers the QR next to the download.
	code, page := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "/u/vpn/ovpn/o1/qr") || !strings.Contains(page, "二维码") {
		t.Fatalf("vpn page lacks QR entry: %d", code)
	}

	code, profile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("download: %d", code)
	}

	// Mint through the QR endpoint and download anonymously: the
	// token is the only credential the phone needs.
	path := mintQRPath(t, c)
	code, hdr, body := qrRaw(t, anon, path)
	if code != http.StatusOK {
		t.Fatalf("token download: %d %s", code, body)
	}
	if string(body) != profile && stripTLSCryptV2(t, string(body)) != stripTLSCryptV2(t, profile) {
		t.Fatal("token download must serve the same profile as the session download")
	}
	if cd := hdr.Get("Content-Disposition"); !strings.Contains(cd, "ovpn-jp.ovpn") {
		t.Fatalf("token download disposition = %q", cd)
	}
	// The token row is consumed exactly once.
	var row store.OVPNProfileToken
	if err := s.st.DB.First(&row, "user_id = ?", alice.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.UsedAt == nil {
		t.Fatal("token not marked used after download")
	}
	if row.InboundID != "o1" || time.Until(row.ExpiresAt) > ovpnProfileTokenTTL {
		t.Fatalf("token binding/TTL wrong: %+v", row)
	}

	// Second use of the same link: refused, indistinguishable 404.
	if code, _, _ := qrRaw(t, anon, path); code != http.StatusNotFound {
		t.Fatalf("second token download: %d, want 404", code)
	}
	// A fabricated token gets the same 404.
	if code, _, _ := qrRaw(t, anon, "/u/vpn/ovpn-dl/AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"); code != http.StatusNotFound {
		t.Fatalf("fabricated token: %d, want 404", code)
	}
}

func TestOVPNPortalQRTokenExpiry(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	c := portalGameClient(t, base, s, alice)
	anon := newShopClient(t, base)

	path := mintQRPath(t, c)
	if err := s.st.DB.Model(&store.OVPNProfileToken{}).
		Where("used_at IS NULL").Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if code, _, _ := qrRaw(t, anon, path); code != http.StatusNotFound {
		t.Fatalf("expired token download: %d, want 404", code)
	}
}

func TestOVPNPortalQRReissueVoidsPrevious(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	c := portalGameClient(t, base, s, alice)
	anon := newShopClient(t, base)

	first := mintQRPath(t, c)
	second := mintQRPath(t, c)
	if first == second {
		t.Fatal("reissue must mint a fresh token")
	}
	if code, _, _ := qrRaw(t, anon, first); code != http.StatusNotFound {
		t.Fatalf("superseded token download: %d, want 404", code)
	}
	if code, _, _ := qrRaw(t, anon, second); code != http.StatusOK {
		t.Fatalf("fresh token download: %d", code)
	}
	// Only the fresh token's row survives for this user + inbound.
	var n int64
	if err := s.st.DB.Model(&store.OVPNProfileToken{}).Where("user_id = ?", alice.ID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("token rows for alice = %d, want 1 (reissue voids the unused one)", n)
	}
}

func TestOVPNPortalQRTokenBoundToUser(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)

	// A second entitled user, created the same way as alice.
	ac := &apiClient{t: t, base: base + s.cfg.APIBase()}
	code, out := ac.do("POST", "/auth/login", map[string]string{"username": "root", "password": "old-password"})
	if code != 200 {
		t.Fatalf("admin login: %d %v", code, out)
	}
	ac.tok = out["token"].(string)
	_, carol := ac.do("POST", "/users", map[string]any{"username": "carol", "email": "carol@example.com", "nodeIds": []string{"n1"}})
	carolID := carol["id"].(string)
	if code, out := ac.do("PUT", "/users/"+carolID, map[string]any{
		"username": "carol", "vpnUsername": "carol-vpn", "vpnPassword": "secret-3",
	}); code != 200 {
		t.Fatalf("carol credentials: %d %v", code, out)
	}
	var carolU store.User
	if err := s.st.DB.First(&carolU, "id = ?", carolID).Error; err != nil {
		t.Fatal(err)
	}
	cc := portalGameClient(t, base, s, &carolU)
	code, carolProfile := cc.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("carol download: %d", code)
	}

	// Alice's token serves alice's profile — never carol's.
	c := portalGameClient(t, base, s, alice)
	path := mintQRPath(t, c)
	anon := newShopClient(t, base)
	code, _, body := qrRaw(t, anon, path)
	if code != http.StatusOK {
		t.Fatalf("alice token download: %d", code)
	}
	code, aliceProfile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("alice download: %d", code)
	}
	if stripTLSCryptV2(t, string(body)) != stripTLSCryptV2(t, aliceProfile) {
		t.Fatal("token download does not serve the token owner's profile")
	}
	if stripTLSCryptV2(t, string(body)) == stripTLSCryptV2(t, carolProfile) {
		t.Fatal("alice's token served carol's profile")
	}
}

func TestOVPNPortalQRGateAndEntitlement(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)

	// Signed out: a redirect to the portal, never an image.
	anon := newShopClient(t, base)
	if code, hdr, _ := qrRaw(t, anon, "/u/vpn/ovpn/o1/qr"); code != http.StatusFound || hdr.Get("Content-Type") == "image/png" {
		t.Fatalf("anonymous qr: %d", code)
	}

	// Signed in but not served on the inbound: 403, no image. The
	// unentitled member is a direct DB copy of alice with fresh
	// identifiers — same VPN identity shape, no node assignment.
	bob := *alice
	bob.ID = "qr-bob"
	bob.Username = "qr-bob"
	bob.Email = "qr-bob@example.com"
	bob.UUID = "uuid-qr-bob"
	bob.SubToken = "subtok-qr-bob-00000001"
	bob.GameToken = ""
	bob.VPNUsername = "bob-vpn"
	if err := s.st.DB.Create(&bob).Error; err != nil {
		t.Fatal(err)
	}
	bc := portalGameClient(t, base, s, &bob)
	if code, _ := bc.req("GET", "/u/vpn/ovpn/o1/qr", nil, false); code != http.StatusForbidden {
		t.Fatalf("unentitled qr: %d", code)
	}
	// Unknown inbound: 404.
	ac := portalGameClient(t, base, s, alice)
	if code, _ := ac.req("GET", "/u/vpn/ovpn/nope/qr", nil, false); code != http.StatusNotFound {
		t.Fatalf("unknown inbound qr: %d", code)
	}
}

func TestOVPNQRSinglePNGRoundTrip(t *testing.T) {
	const payload = "https://panel.example.com/u/vpn/ovpn-dl/AbC_dEf-0123456789"
	pngBytes, err := ovpnQRSinglePNG(payload)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeQRSymbol(t, pngBytes); got != payload {
		t.Fatalf("single symbol round trip = %q", got)
	}
}
