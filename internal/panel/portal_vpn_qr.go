package panel

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	qrcode "github.com/skip2/go-qrcode"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// QR delivery of the OpenVPN profile (ovpn enhancement, one-time
// link scheme). The QR code no longer carries the profile itself —
// a real .ovpn is ~5.1 KB, far beyond one symbol, and the previous
// multi-symbol grid was unscannable in practice. Instead the code
// carries a one-time download URL: the portal session mints a token
// (only its SHA-256 is stored, bound to this user and inbound, five
// minute TTL, voided by reissue), the phone's browser opens the URL
// once and the token endpoint serves the same assembled profile as
// the session download, consuming the token in the same request.
// Whoever holds the URL holds a single-use, five-minute credential,
// so the page warns against sharing the code exactly as before.

const ovpnProfileTokenTTL = 5 * time.Minute

// ovpnQRSymbolPx is the pixel size of the rendered symbol. Modules
// are drawn at an integer scale (see ovpnQRSinglePNG), so the
// canvas is this value rounded down to a whole number of modules.
const ovpnQRSymbolPx = 600

// mintOVPNProfileToken stores a fresh one-time download token for
// (user, inbound, cert) and returns the plaintext (only the hash is
// kept). certID binds the token to one device certificate (batch
// 2): the token download serves exactly that certificate's
// profile, so every device's QR code downloads its own .ovpn; an
// empty certID keeps the pre-device default-device binding.
// Minting voids every still-unused token for the same triple —
// regenerating the QR code kills the previous code (other devices'
// codes survive) — and sweeps expired tokens opportunistically, so
// the table stays tiny without a dedicated scheduler.
func (s *Server) mintOVPNProfileToken(userID, inboundID, certID string) (string, time.Time, error) {
	tok := pki.Token(24) // 192 bits of crypto-random, base64url
	now := time.Now().UTC()
	expires := now.Add(ovpnProfileTokenTTL)
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ? AND inbound_id = ? AND cert_id = ? AND used_at IS NULL", userID, inboundID, certID).
			Delete(&store.OVPNProfileToken{}).Error; err != nil {
			return err
		}
		if err := tx.Where("expires_at < ?", now).Delete(&store.OVPNProfileToken{}).Error; err != nil {
			return err
		}
		return tx.Create(&store.OVPNProfileToken{
			ID: store.NewID(), TokenHash: hashToken(tok),
			UserID: userID, InboundID: inboundID, CertID: certID,
			CreatedAt: now, ExpiresAt: expires,
		}).Error
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return tok, expires, nil
}

// ovpnQRSinglePNG renders one QR symbol for content. Modules are
// drawn module by module at an integer scale: QRCode.Image(size)
// resamples with a fractional module pitch, which leaves modules
// uneven by a pixel and makes real decoders miss finder patterns
// at the symbol edge; integer modules decode reliably. Bitmap()
// includes the standard quiet-zone border.
func ovpnQRSinglePNG(content string) ([]byte, error) {
	qr, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return nil, err
	}
	bits := qr.Bitmap()
	n := len(bits)
	scale := max(1, ovpnQRSymbolPx/n)
	canvas := image.NewRGBA(image.Rect(0, 0, scale*n, scale*n))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	black := &image.Uniform{color.Black}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if bits[y][x] {
				dst := image.Rect(x*scale, y*scale, (x+1)*scale, (y+1)*scale)
				draw.Draw(canvas, dst, black, image.Point{}, draw.Src)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// portalVPNOVPNQR is GET /u/vpn/ovpn/:inboundID/qr: it mints a
// one-time download token for the signed-in user and returns a QR
// code of the token URL. Every request mints a fresh token (the
// page's "regenerate" simply reloads the image), voiding the
// previous unused one. The response is no-store: the URL in the
// code is a live credential until used or expired.
func (s *Server) portalVPNOVPNQR(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil {
		c.Redirect(http.StatusFound, portalPath)
		return
	}
	in, ok := s.ovpnInboundFor(c, u, c.Param("inboundID"))
	if !ok {
		return
	}
	// ?certId= binds the token to that device certificate, so the
	// code downloads that device's own profile; without it the
	// token stays bound to the default device (resolved at download
	// time, auto-issued on first use as before).
	certID := ""
	if v := c.Query("certId"); v != "" {
		cert, err := s.activeOVPNCertByID(u.ID, v)
		if err != nil {
			serverError(c, err)
			return
		}
		if cert == nil {
			c.String(http.StatusNotFound, "这台设备的证书已失效，请回用户中心刷新后重试")
			return
		}
		certID = cert.ID
	}
	tok, _, err := s.mintOVPNProfileToken(u.ID, in.ID, certID)
	if err != nil {
		serverError(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.ovpn_token_issue", u.Username, in.Tag, clientIP(c.Request))
	pngBytes, err := ovpnQRSinglePNG(s.portalURL() + "/vpn/ovpn-dl/" + tok)
	if err != nil {
		serverError(c, err)
		return
	}
	c.Data(http.StatusOK, "image/png", pngBytes)
}

// portalVPNDownloadByToken is GET /u/vpn/ovpn-dl/:token: the public
// half of the QR flow. It is deliberately not behind the portal
// session — the token is the credential. Unknown, expired and
// already-used tokens all get the same 404, so the endpoint cannot
// be used to probe which tokens ever existed. A valid token is
// consumed atomically before the profile is assembled, so even
// concurrent requests can only ever download once; the profile
// itself comes from the shared assembly path (ovpnProfileFor),
// which re-checks entitlement at download time.
func (s *Server) portalVPNDownloadByToken(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	fail := func() {
		c.String(http.StatusNotFound, "下载链接已失效，请回用户中心重新生成二维码")
	}
	var row store.OVPNProfileToken
	if err := s.st.DB.Where("token_hash = ?", hashToken(c.Param("token"))).First(&row).Error; err != nil {
		fail()
		return
	}
	now := time.Now().UTC()
	if row.UsedAt != nil || !now.Before(row.ExpiresAt) {
		fail()
		return
	}
	res := s.st.DB.Model(&store.OVPNProfileToken{}).
		Where("id = ? AND used_at IS NULL", row.ID).Update("used_at", now)
	if res.Error != nil {
		serverError(c, res.Error)
		return
	}
	if res.RowsAffected != 1 {
		fail()
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", row.UserID).Error; err != nil {
		fail()
		return
	}
	// A cert-bound token serves exactly that device certificate;
	// if it has since been revoked or replaced, the link is dead —
	// the same indistinguishable 404 as any other dead token.
	var in *store.Inbound
	var profile string
	var ok bool
	if row.CertID != "" {
		cert, err := s.activeOVPNCertByID(u.ID, row.CertID)
		if err != nil {
			serverError(c, err)
			return
		}
		if cert == nil {
			fail()
			return
		}
		in, profile, ok = s.ovpnProfileForCert(c, &u, row.InboundID, cert)
	} else {
		in, profile, ok = s.ovpnProfileFor(c, &u, row.InboundID)
	}
	if !ok {
		return
	}
	s.audit("user:"+u.Username, "user.ovpn_token_download", u.Username, in.Tag, clientIP(c.Request))
	c.Header("Content-Disposition", "attachment; filename=\""+ovpnFileName(in)+"\"")
	c.Data(http.StatusOK, "application/x-openvpn-profile", []byte(profile))
}
