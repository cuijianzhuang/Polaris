package panel

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

// OpenVPN QR delivery (batch A3): the QR endpoint serves the same
// profile as the download, split over a grid of symbols — a real
// profile is ~5.1 KB and a single QR symbol caps at 2,953 bytes, so
// the tests decode every tile and require the concatenation, in
// reading order, to reproduce the downloaded .ovpn byte for byte.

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

func tryDecodeTile(img image.Image) (string, error) {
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

func decodeQRTile(t *testing.T, img image.Image) string {
	t.Helper()
	// gozxing is a much weaker decoder than a phone scanner (ML
	// Kit / AVFoundation): on some payloads its finder-pattern
	// detector mislocates a corner of the pristine symbol. The
	// symbol itself is standards-valid, so verify it the way a
	// resilient scanner would — extra quiet zone and rotations —
	// before declaring a tile unreadable.
	variants := []image.Image{img, padWhite(img, 90)}
	for k := 1; k <= 3; k++ {
		variants = append(variants, rotate90(img, k))
	}
	var lastErr error
	for _, v := range variants {
		txt, err := tryDecodeTile(v)
		if err == nil {
			return txt
		}
		lastErr = err
	}
	t.Fatalf("decode QR tile: %v", lastErr)
	return ""
}

// decodeOVPNQR decodes every tile of a QR grid PNG in reading order
// and returns the concatenated payload.
func decodeOVPNQR(t *testing.T, pngBytes []byte, wantTiles int) string {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("QR response is not a PNG: %v", err)
	}
	cols := int(math.Ceil(math.Sqrt(float64(wantTiles))))
	sub, ok := img.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if !ok {
		t.Fatal("decoded PNG has no SubImage")
	}
	var out strings.Builder
	for i := 0; i < wantTiles; i++ {
		rect := image.Rect((i%cols)*ovpnQRTilePx, (i/cols)*ovpnQRTilePx,
			(i%cols+1)*ovpnQRTilePx, (i/cols+1)*ovpnQRTilePx)
		out.WriteString(decodeQRTile(t, sub.SubImage(rect)))
	}
	return out.String()
}

func TestOVPNPortalQRMatchesDownload(t *testing.T) {
	s, base, alice, _ := ovpnBatch3Fixture(t)
	c := portalGameClient(t, base, s, alice)

	// The portal page offers the QR next to the download.
	code, page := c.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "/u/vpn/ovpn/o1/qr") || !strings.Contains(page, "二维码") {
		t.Fatalf("vpn page lacks QR entry: %d", code)
	}

	code, profile := c.req("GET", "/u/vpn/ovpn/o1", nil, false)
	if code != http.StatusOK {
		t.Fatalf("download: %d", code)
	}
	chunks := ovpnQRChunks(profile)
	if len(chunks) < 2 {
		t.Fatalf("real profile (%d bytes) should need multiple QR symbols, got %d chunk(s)", len(profile), len(chunks))
	}

	code, hdr, pngBytes := qrRaw(t, c, "/u/vpn/ovpn/o1/qr")
	if code != http.StatusOK {
		t.Fatalf("qr: %d %s", code, pngBytes)
	}
	if ct := hdr.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("qr content type = %q", ct)
	}
	if cc := hdr.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("qr cache control = %q, want no-store (the image carries a private key)", cc)
	}
	if got := decodeOVPNQR(t, pngBytes, len(chunks)); got != profile {
		t.Fatalf("QR payload does not reproduce the profile:\n got %d bytes\nwant %d bytes", len(got), len(profile))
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

func TestOVPNQRPNGTooLong(t *testing.T) {
	// Small payload: a single tile that decodes back to the input.
	pngBytes, err := ovpnQRPNG("client\ndev tun\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeOVPNQR(t, pngBytes, 1); got != "client\ndev tun\n" {
		t.Fatalf("single tile round trip = %q", got)
	}
	// Beyond the grid bound: an explicit error, never a broken PNG.
	if _, err := ovpnQRPNG(strings.Repeat("x", ovpnQRChunkBytes*ovpnQRMaxChunks+1)); err == nil {
		t.Fatal("oversized profile must be refused")
	}
}
