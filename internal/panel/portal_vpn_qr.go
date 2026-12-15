package panel

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"net/http"

	"github.com/gin-gonic/gin"
	qrcode "github.com/skip2/go-qrcode"
)

// QR delivery of the OpenVPN profile (ovpn enhancement batch A3).
//
// A single QR symbol tops out at 2,953 bytes (version 40, error
// correction level L, byte mode), while a real assembled .ovpn —
// RSA CA + client certificate + private key + tls-crypt-v2 key —
// measures about 5.1 KB, so one symbol can never hold it. The QR
// endpoint therefore renders the profile as a grid of symbols in
// reading order (left to right, top to bottom); each symbol carries
// one raw chunk of the profile text and concatenating the scanned
// chunks in order reproduces the .ovpn byte for byte. The chunks
// carry no headers or framing, so the scanned result is exactly the
// file the download endpoint serves.
//
// The QR image is exactly as sensitive as the .ovpn itself (it
// contains the private key): the endpoint sits behind the portal
// session, answers no-store, and the panel's gin stack has no
// response-body logger, so profile material never lands in logs.

const (
	// ovpnQRChunkBytes keeps every symbol at a moderate version
	// (~600 bytes of byte-mode data, version ~16) so phone cameras
	// can scan it off a screen reliably. Denser symbols (1 KB+ per
	// chunk, version 21+) measurably defeat even software decoders
	// on a sizeable share of random payloads.
	ovpnQRChunkBytes = 600
	// ovpnQRMaxChunks bounds the grid at 12 symbols (up to 4x3);
	// a profile beyond that is refused with a clear message
	// instead of an unscannable wall of codes.
	ovpnQRMaxChunks = 12
	// ovpnQRTilePx is the grid cell size of one symbol. The symbol
	// itself is drawn on at most ovpnQRSymbolPx of it, centred: the
	// remaining margin is extra quiet zone, which isolates each
	// symbol from its grid neighbours — decoders (and phone
	// cameras aiming at one symbol of the grid) otherwise lock
	// onto the neighbouring symbol's modules at the cell edge.
	ovpnQRTilePx   = 720
	ovpnQRSymbolPx = 600
)

// ovpnQRChunks splits profile into QR-sized raw chunks in order.
func ovpnQRChunks(profile string) []string {
	var chunks []string
	for rest := profile; len(rest) > 0; {
		n := min(ovpnQRChunkBytes, len(rest))
		chunks = append(chunks, rest[:n])
		rest = rest[n:]
	}
	return chunks
}

// ovpnQRPNG renders profile as one PNG holding the chunk symbols in
// a near-square grid, in reading order.
func ovpnQRPNG(profile string) ([]byte, error) {
	chunks := ovpnQRChunks(profile)
	if len(chunks) == 0 {
		return nil, fmt.Errorf("配置内容为空")
	}
	if len(chunks) > ovpnQRMaxChunks {
		return nil, fmt.Errorf("配置内容过长（%d 字节），二维码装不下", len(profile))
	}
	cols := int(math.Ceil(math.Sqrt(float64(len(chunks)))))
	rows := (len(chunks) + cols - 1) / cols
	canvas := image.NewRGBA(image.Rect(0, 0, cols*ovpnQRTilePx, rows*ovpnQRTilePx))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	black := &image.Uniform{color.Black}
	for i, chunk := range chunks {
		qr, err := qrcode.New(chunk, qrcode.Low)
		if err != nil {
			return nil, err
		}
		// Draw the symbol module by module at an integer scale,
		// centred in its cell. QRCode.Image(size) resamples with a
		// fractional module pitch, which leaves modules uneven by a
		// pixel and makes real decoders miss finder patterns at the
		// symbol edge; integer modules decode reliably. Bitmap()
		// includes the standard quiet-zone border.
		bits := qr.Bitmap()
		n := len(bits)
		scale := max(1, ovpnQRSymbolPx/n)
		off := (ovpnQRTilePx - scale*n) / 2
		ox, oy := (i%cols)*ovpnQRTilePx+off, (i/cols)*ovpnQRTilePx+off
		for y := 0; y < n; y++ {
			for x := 0; x < n; x++ {
				if bits[y][x] {
					dst := image.Rect(ox+x*scale, oy+y*scale, ox+(x+1)*scale, oy+(y+1)*scale)
					draw.Draw(canvas, dst, black, image.Point{}, draw.Src)
				}
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// portalVPNOVPNQR is GET /u/vpn/ovpn/:inboundID/qr: the same profile
// as the download, rendered as QR symbols for phone import. When the
// profile exceeds the grid bound it answers 422 with a plain
// message (the page turns that into a "use the download" hint)
// rather than a broken image.
func (s *Server) portalVPNOVPNQR(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	_, _, profile, ok := s.portalOVPNProfile(c)
	if !ok {
		return
	}
	pngBytes, err := ovpnQRPNG(profile)
	if err != nil {
		c.String(http.StatusUnprocessableEntity, "二维码生成失败：%s，请改用下载 .ovpn 文件导入", err)
		return
	}
	c.Data(http.StatusOK, "image/png", pngBytes)
}
