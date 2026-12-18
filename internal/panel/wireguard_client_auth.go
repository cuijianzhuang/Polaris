package panel

import (
	_ "embed"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/sub"
	"github.com/cuijianzhuang/polaris/internal/uitheme"
)

// Browser authorization flow for the self-built client (design
// remote-desktop §4): the client opens this page in the system
// browser; the signed-in user approves the device and the panel
// issues a one-time authorization code (a WGRegCode of kind
// auth_code — same hash-only, 10-minute, single-use discipline as
// registration codes), delivered back to the client either by a
// loopback redirect or by copy-paste from the page. The client
// exchanges it at POST /wg-client/auth-exchange, which lands in
// exactly the registration pipeline; the token row records the
// issuance path. The code itself never appears in audit details
// or logs — issuance audits record only the event and the device.
//
//	GET  /u/wg-client/authorize           the approval page
//	POST /u/wg-client/authorize/confirm   issue the code (portal session + CSRF header)

// wgLoopbackRedirect validates a client-supplied code-delivery
// callback: loopback only, so the authorization page can never be
// turned into an open redirector that ships a live code to a
// third party. The host must be a loopback literal or localhost,
// the URL must carry no userinfo and no fragment (the code rides
// in the query, which this function leaves untouched).
func wgLoopbackRedirect(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" {
		return "", false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return u.String(), true
	}
	return "", false
}

// wgAuthorizeParams is what the client puts on the authorization
// URL: display metadata plus the delivery options. Everything is
// untrusted display input until the exchange binds it — the
// public key only becomes meaningful because the issued code is
// pinned to it (see the confirm handler).
type wgAuthorizeParams struct {
	DeviceName string
	Platform   string
	PublicKey  string
	Redirect   string // validated loopback URL; "" = paste mode
	State      string // client's opaque CSRF state, echoed on redirect
}

func wgAuthorizeParamsFrom(c *gin.Context) wgAuthorizeParams {
	q := c.Request.URL.Query()
	trunc := func(s string, n int) string {
		s = strings.TrimSpace(s)
		if r := []rune(s); len(r) > n {
			return string(r[:n])
		}
		return s
	}
	p := wgAuthorizeParams{
		DeviceName: trunc(q.Get("deviceName"), 128),
		Platform:   trunc(q.Get("platform"), 64),
		PublicKey:  strings.TrimSpace(q.Get("publicKey")),
		State:      trunc(q.Get("state"), 256),
	}
	// An invalid redirect is dropped at page level: the page then
	// offers paste mode. The confirm endpoint re-validates
	// strictly and refuses a bad one outright.
	if v, ok := wgLoopbackRedirect(q.Get("redirect")); ok {
		p.Redirect = v
	}
	return p
}

//go:embed assets/portal-wg-authorize.html
var wgAuthorizeHTML string

var wgAuthorizeTpl = template.Must(template.New("wgAuthorize").Funcs(template.FuncMap{
	"uiTokens": func() template.CSS { return template.CSS(uitheme.CSS) },
	"t":        sub.PortalText,
}).Parse(wgAuthorizeHTML))

// portalNextTarget resolves the user center's post-login landing
// page from the next query parameter. Only two in-portal targets
// are allowed — the shop, and the client authorization page with
// its device parameters (so a signed-out authorization visit can
// send the user to sign in and bring them straight back) —
// anything else falls back to the portal home, so the sign-in
// page can never become an open redirect.
func portalNextTarget(raw string) string {
	if raw == shopWebPath {
		return shopWebPath
	}
	if u, err := url.Parse(raw); err == nil && u.Scheme == "" && u.Host == "" &&
		u.Path == portalPath+"/wg-client/authorize" {
		return raw
	}
	return portalPath
}

// portalWGClientAuthorize is GET /u/wg-client/authorize: the
// approval page. Signed out, it renders the sign-in prompt whose
// sign-in link carries this page as the post-login target, so
// signing in returns here to finish the approval; signed in, it
// shows the device the client claims to be — name, platform and
// the public key's fingerprint — for the user to check before
// approving.
func (s *Server) portalWGClientAuthorize(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	params := wgAuthorizeParamsFrom(c)
	u := s.portalUser(c)
	data := map[string]any{
		"Lang":       portalLang(c),
		"Title":      s.subTitle(s.st.GetSetting("site_title", "Polaris")),
		"LoggedIn":   u != nil,
		"LoginURL":   portalPath + "/login?next=" + url.QueryEscape(c.Request.URL.RequestURI()),
		"DeviceName": params.DeviceName,
		"Platform":   params.Platform,
		"PublicKey":  params.PublicKey,
		"Redirect":   params.Redirect,
		"State":      params.State,
	}
	if u != nil {
		data["Username"] = u.Username
		switch {
		case params.PublicKey == "":
			// Keyless approval: the code is not pinned (the page
			// had no fingerprint to show), the exchange accepts
			// the key the client presents.
		case validWGKeyMaterial(params.PublicKey):
			data["Fingerprint"] = wgPubFingerprint(params.PublicKey)
		default:
			data["KeyInvalid"] = true
		}
	}
	var buf strings.Builder
	if err := wgAuthorizeTpl.Execute(&buf, data); err != nil {
		serverError(c, err)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(buf.String()))
}

// portalWGClientAuthorizeConfirm is POST
// /u/wg-client/authorize/confirm: the approval itself. Portal
// session + the portal CSRF header, like every portal write. It
// mints the authorization code — pinned to the approved public key
// when one was supplied — and answers with the code for paste
// mode and, when a loopback redirect was given and validates,
// the full redirect URL carrying code + state. The audit entry
// records the issuance and the device metadata, never the code.
func (s *Server) portalWGClientAuthorizeConfirm(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !portalWrite(c) {
		return
	}
	u := s.portalUser(c)
	if u == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录用户中心"})
		return
	}
	var req struct {
		DeviceName string `json:"deviceName"`
		Platform   string `json:"platform"`
		PublicKey  string `json:"publicKey"`
		Redirect   string `json:"redirect"`
		State      string `json:"state"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	req.DeviceName = strings.TrimSpace(req.DeviceName)
	req.Platform = strings.TrimSpace(req.Platform)
	if len([]rune(req.DeviceName)) > 128 || len([]rune(req.Platform)) > 64 {
		badRequest(c, fmt.Errorf("设备信息过长"))
		return
	}
	bindHash := ""
	if pk := strings.TrimSpace(req.PublicKey); pk != "" {
		if !validWGKeyMaterial(pk) {
			badRequest(c, fmt.Errorf("设备公钥不合法"))
			return
		}
		bindHash = hashToken(pk)
	}
	redirect := ""
	if strings.TrimSpace(req.Redirect) != "" {
		v, ok := wgLoopbackRedirect(req.Redirect)
		if !ok {
			badRequest(c, fmt.Errorf("回调地址必须是本机 loopback 地址（127.0.0.1 / localhost / ::1）"))
			return
		}
		redirect = v
	}
	code, row, err := s.mintWGCode(u.ID, wgCodeKindAuth, bindHash)
	if err != nil {
		serverError(c, err)
		return
	}
	detail := "客户端授权码（浏览器授权流）"
	if req.DeviceName != "" {
		detail += "，设备 " + req.DeviceName
	}
	if req.Platform != "" {
		detail += "，平台 " + req.Platform
	}
	if bindHash != "" {
		detail += "，公钥指纹 " + wgShortFingerprint(strings.TrimSpace(req.PublicKey))
	}
	s.audit(s.portalActorFor(c, u), "user.wg_auth_code_issue", u.Username, detail, clientIP(c.Request))
	out := gin.H{"code": code, "expiresAt": row.ExpiresAt}
	if redirect != "" {
		ru, _ := url.Parse(redirect)
		q := ru.Query()
		q.Set("code", code)
		if st := strings.TrimSpace(req.State); st != "" {
			q.Set("state", st)
		}
		ru.RawQuery = q.Encode()
		out["redirect"] = ru.String()
	}
	c.JSON(http.StatusOK, out)
}
