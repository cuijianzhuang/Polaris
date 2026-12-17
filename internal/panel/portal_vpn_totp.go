package panel

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	qrcode "github.com/skip2/go-qrcode"

	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/vpntotp"
)

// OpenVPN TOTP second factor, portal side (ovpn-totp): the user
// binds an authenticator seed to their VPN identity from /u/vpn.
// Binding is a two-step proof: setup generates a PENDING seed
// (shown as QR + manual key) that authenticates nothing; only a
// correct code from the authenticator promotes it to the active
// seed, and that promotion is the moment any previous seed stops
// working (reset = setup + enable again). Unbinding demands a
// current code from the active seed, so a hijacked portal session
// alone cannot strip the second factor.
//
// There is deliberately no admin-side reset: an admin who loses a
// user's seed for them would be a standing bypass. A user who lost
// their authenticator asks the admin to turn the inbound's TOTP
// requirement off (or clear the user's VPN credentials); the docs
// say exactly that.

type portalTOTPReq struct {
	Code string `json:"code"`
}

// portalTOTPUser is the shared gate of the TOTP action endpoints:
// CSRF header, signed-in portal user, VPN identity set — the same
// gate the OpenVPN device endpoints use.
func (s *Server) portalTOTPUser(c *gin.Context) *store.User {
	return s.portalOVPNDeviceUser(c)
}

// portalTOTPSetup is POST /u/vpn/totp/setup: mint a fresh pending
// seed (replacing any previous pending one; the ACTIVE seed, if
// any, keeps working until the new one is proven). The response
// carries the secret and the otpauth URL for manual entry; the QR
// image is served by portalTOTPQR.
func (s *Server) portalTOTPSetup(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalTOTPUser(c)
	if u == nil {
		return
	}
	secret, err := vpntotp.GenerateSecret()
	if err != nil {
		serverError(c, err)
		return
	}
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", u.ID).
		Update("vpn_totp_pending_enc", s.st.Box.Seal(secret)).Error; err != nil {
		serverError(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.ovpn_totp_setup", u.Username, "生成了待验证的 TOTP 种子", clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{
		"ok":         true,
		"secret":     secret,
		"otpauthUrl": s.vpnTOTPAuthURL(u, secret),
		"qrUrl":      portalPath + "/vpn/totp/qr",
	})
}

// vpnTOTPAuthURL builds the otpauth:// URI for one seed: issuer is
// the site title (as with the admin TOTP), account is the VPN
// username — the identity the code will be typed for.
func (s *Server) vpnTOTPAuthURL(u *store.User, secret string) string {
	return vpntotp.OTPAuthURL(s.st.GetSetting("site_title", "Polaris"), u.VPNUsername, secret)
}

// portalTOTPQR is GET /u/vpn/totp/qr: the pending seed as a QR
// image. Session-gated like every /u page and never cached — the
// QR is the seed, in full.
func (s *Server) portalTOTPQR(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalUser(c)
	if u == nil || u.VPNTOTPPendingEnc == "" {
		c.String(http.StatusNotFound, "没有待绑定的 TOTP 种子，请先在 VPN 页生成")
		return
	}
	secret := s.st.Box.MustOpen(u.VPNTOTPPendingEnc)
	png, err := qrcode.Encode(s.vpnTOTPAuthURL(u, secret), qrcode.Medium, 320)
	if err != nil {
		serverError(c, err)
		return
	}
	c.Data(http.StatusOK, "image/png", png)
}

// portalTOTPEnable is POST /u/vpn/totp/enable {code}: prove the
// pending seed with a current code and promote it. Until this
// succeeds the binding does not exist as far as authentication is
// concerned; on success the pending seed becomes the active seed
// in the same write, so a reset takes the old seed out of service
// at exactly this moment.
func (s *Server) portalTOTPEnable(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalTOTPUser(c)
	if u == nil {
		return
	}
	var req portalTOTPReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if u.VPNTOTPPendingEnc == "" {
		badRequest(c, fmt.Errorf("还没有生成 TOTP 种子，请先点「生成二维码」"))
		return
	}
	secret := s.st.Box.MustOpen(u.VPNTOTPPendingEnc)
	if !vpntotp.Validate(secret, strings.TrimSpace(req.Code), time.Now()) {
		badRequest(c, fmt.Errorf("动态码不正确或已过期，请对照认证器重新输入"))
		return
	}
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", u.ID).Updates(map[string]any{
		"vpn_totp_secret_enc":  u.VPNTOTPPendingEnc,
		"vpn_totp_pending_enc": "",
		"vpn_totp_enabled":     true,
	}).Error; err != nil {
		serverError(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.ovpn_totp_enable", u.Username, "TOTP 二次验证已绑定生效", clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// portalTOTPDisable is POST /u/vpn/totp/disable {code}: unbind.
// Requires a current code from the active seed; clears the active
// and pending seeds together.
func (s *Server) portalTOTPDisable(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalTOTPUser(c)
	if u == nil {
		return
	}
	var req portalTOTPReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if !u.VPNTOTPEnabled || u.VPNTOTPSecretEnc == "" {
		badRequest(c, fmt.Errorf("当前没有已绑定的 TOTP"))
		return
	}
	secret := s.st.Box.MustOpen(u.VPNTOTPSecretEnc)
	if !vpntotp.Validate(secret, strings.TrimSpace(req.Code), time.Now()) {
		badRequest(c, fmt.Errorf("动态码不正确或已过期，请对照认证器重新输入"))
		return
	}
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", u.ID).Updates(map[string]any{
		"vpn_totp_secret_enc":  "",
		"vpn_totp_pending_enc": "",
		"vpn_totp_enabled":     false,
	}).Error; err != nil {
		serverError(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.ovpn_totp_disable", u.Username, "解绑了 TOTP 二次验证", clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
