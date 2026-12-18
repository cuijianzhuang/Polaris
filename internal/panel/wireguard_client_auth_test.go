package panel

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Browser authorization flow + device-token subscription (design
// remote-desktop §4, polaris-client-plan §5): the authorization
// page and its confirm endpoint, the auth-code exchange landing in
// the registration pipeline, cross-kind code refusal, the public
// key binding, loopback redirect validation, and the sing-box
// subscription served over the device token.

// wgAuthFixture is the C0 fixture plus the portal enabled and a
// proxy (VLESS) inbound on the same node — the WG inbound is a
// service inbound and never appears in subscriptions, so the
// subscription endpoint needs a proxy inbound to render. Alice's
// node grant covers both (node access is evaluated dynamically).
func wgAuthFixture(t *testing.T) (*Server, string, *apiClient, string, string, string) {
	t.Helper()
	s, base, c, aliceID, bobID, carolID := wgClientFixture(t)
	s.st.SetSetting("portal_enabled", "true")
	s.st.DB.Create(&store.Inbound{ID: "px1", NodeID: "n1", Tag: "vless-jp", Core: model.CoreXray, Port: 443, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{Type: model.ProtoVLESS}),
		Security: store.NewJSON(model.SecuritySpec{})})
	return s, base, c, aliceID, bobID, carolID
}

func wgAuthUser(t *testing.T, s *Server, id string) *store.User {
	t.Helper()
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return &u
}

// wgAuthorizeConfirm runs the confirm endpoint for a portal user
// and returns status + decoded body.
func wgAuthorizeConfirm(t *testing.T, pc *portalClient, body map[string]any, csrf bool) (int, map[string]any) {
	t.Helper()
	code, raw := pc.req("POST", "/u/wg-client/authorize/confirm", body, csrf)
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return code, out
}

// wgExchange runs an exchange endpoint anonymously, as the client
// would.
func wgExchange(t *testing.T, c *apiClient, path, code, pub, psk string) (int, map[string]any) {
	t.Helper()
	return wgDevDo(t, c.base, "", "POST", path, map[string]any{
		"code": code, "publicKey": pub, "presharedKey": psk,
		"deviceName": "家里电脑", "platform": "windows",
	})
}

func TestWGClientAuthExchangeFlow(t *testing.T) {
	s, base, c, aliceID, _, _ := wgAuthFixture(t)
	alice := wgAuthUser(t, s, aliceID)
	anon := newShopClient(t, base)
	pc := portalGameClient(t, base, s, alice)

	_, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	psk, err := wgPresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	fp := wgPubFingerprint(pub)

	// Signed out: the page is the sign-in prompt, no approval UI,
	// and its sign-in link carries this page as the post-login
	// target so signing in returns here to finish the approval.
	code, page := anon.req("GET", "/u/wg-client/authorize?deviceName=x", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "/u/login?next=%2Fu%2Fwg-client%2Fauthorize%3FdeviceName%3Dx") || strings.Contains(page, "wg-confirm") {
		t.Fatalf("signed-out authorize page: %d, has confirm=%v", code, strings.Contains(page, "wg-confirm"))
	}

	// Signed in: the page shows the device and the fingerprint to
	// check, and carries the validated loopback redirect.
	q := url.Values{}
	q.Set("deviceName", "家里电脑")
	q.Set("platform", "windows")
	q.Set("publicKey", pub)
	q.Set("redirect", "http://127.0.0.1:54321/callback")
	q.Set("state", "xyz")
	authURL := "/u/wg-client/authorize?" + q.Encode()
	code, page = pc.req("GET", authURL, nil, false)
	if code != http.StatusOK || !strings.Contains(page, fp) || !strings.Contains(page, "wg-confirm") {
		t.Fatalf("authorize page: %d, fingerprint shown=%v", code, strings.Contains(page, fp))
	}
	if !strings.Contains(page, "127.0.0.1:54321") {
		t.Fatalf("authorize page lost the loopback redirect:\n%s", page)
	}

	// Confirm without the CSRF header is refused.
	if code, _ := wgAuthorizeConfirm(t, pc, map[string]any{
		"deviceName": "家里电脑", "platform": "windows", "publicKey": pub,
	}, false); code != http.StatusForbidden {
		t.Fatalf("confirm without CSRF header: %d, want 403", code)
	}

	// Confirm: the code comes back with the loopback redirect
	// carrying code + state.
	code, out := wgAuthorizeConfirm(t, pc, map[string]any{
		"deviceName": "家里电脑", "platform": "windows", "publicKey": pub,
		"redirect": "http://127.0.0.1:54321/callback", "state": "xyz",
	}, true)
	if code != http.StatusOK || out["code"] == nil || out["code"] == "" {
		t.Fatalf("confirm: %d %v", code, out)
	}
	authCode := out["code"].(string)
	redir, _ := out["redirect"].(string)
	if !strings.HasPrefix(redir, "http://127.0.0.1:54321/callback?") ||
		!strings.Contains(redir, "code="+authCode) || !strings.Contains(redir, "state=xyz") {
		t.Fatalf("redirect wrong: %q", redir)
	}
	// The stored row is an auth code pinned to the approved key;
	// only its hash is kept.
	var codeRow store.WGRegCode
	if err := s.st.DB.First(&codeRow, "user_id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if wgCodeKindOf(&codeRow) != wgCodeKindAuth || codeRow.CodeHash != hashToken(normalizeWGRegCode(authCode)) ||
		codeRow.BindPubHash != hashToken(pub) {
		t.Fatalf("auth code row wrong: %+v", codeRow)
	}

	// Exchange: same response shape as register, and the token
	// works on the control plane.
	code, out = wgExchange(t, c, "/wg-client/auth-exchange", authCode, pub, psk)
	if code != http.StatusOK || out["deviceToken"] == nil || out["deviceId"] == nil {
		t.Fatalf("auth exchange: %d %v", code, out)
	}
	tok := out["deviceToken"].(string)
	deviceID := out["deviceId"].(string)
	if code, out := wgDevDo(t, c.base, tok, "GET", "/wg-client/inbounds", nil); code != http.StatusOK ||
		out["revoked"] != false {
		t.Fatalf("inbounds with auth token: %d %v", code, out)
	}
	// The token row records the issuance path; the key row is a
	// client-source key, exactly like the registration path.
	var tokRow store.WGDeviceToken
	if err := s.st.DB.First(&tokRow, "user_id = ? AND device_id = ?", aliceID, deviceID).Error; err != nil {
		t.Fatal(err)
	}
	if tokRow.IssuedVia != wgCodeKindAuth {
		t.Fatalf("token issuedVia = %q, want %q", tokRow.IssuedVia, wgCodeKindAuth)
	}
	var keyRow store.UserWGKey
	if err := s.st.DB.First(&keyRow, "user_id = ? AND device_id = ?", aliceID, deviceID).Error; err != nil {
		t.Fatal(err)
	}
	if keyRow.KeySource != wgKeySourceClient || keyRow.PubKey != pub {
		t.Fatalf("key row wrong: %+v", keyRow)
	}

	// The code is single-use.
	if code, out := wgExchange(t, c, "/wg-client/auth-exchange", authCode, pub, psk); code != http.StatusBadRequest {
		t.Fatalf("replayed auth code: %d %v, want 400", code, out)
	}
}

func TestWGClientCodeKindIsolation(t *testing.T) {
	s, base, c, aliceID, _, _ := wgAuthFixture(t)
	alice := wgAuthUser(t, s, aliceID)
	pc := portalGameClient(t, base, s, alice)

	_, pub, _ := wgKeyPair()
	psk, _ := wgPresharedKey()

	// A registration code is refused at the auth exchange...
	_, mintOut := c.do("POST", "/users/"+aliceID+"/wg-key/register-code", map[string]any{})
	regCode := mintOut["code"].(string)
	if code, out := wgExchange(t, c, "/wg-client/auth-exchange", regCode, pub, psk); code != http.StatusBadRequest {
		t.Fatalf("reg code at auth-exchange: %d %v, want 400", code, out)
	}
	// ...and still works at register (the refusal did not spend it).
	if code, out := wgExchange(t, c, "/wg-client/register", regCode, pub, psk); code != http.StatusOK {
		t.Fatalf("reg code at register after refusal: %d %v", code, out)
	}
	var tokRow store.WGDeviceToken
	if err := s.st.DB.First(&tokRow, "user_id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if tokRow.IssuedVia != wgCodeKindReg {
		t.Fatalf("register token issuedVia = %q, want %q", tokRow.IssuedVia, wgCodeKindReg)
	}

	// An authorization code is refused at register...
	_, pub2, _ := wgKeyPair()
	code, out := wgAuthorizeConfirm(t, pc, map[string]any{
		"deviceName": "笔记本", "platform": "darwin", "publicKey": pub2,
	}, true)
	if code != http.StatusOK {
		t.Fatalf("confirm: %d %v", code, out)
	}
	authCode := out["code"].(string)
	if code, out := wgExchange(t, c, "/wg-client/register", authCode, pub2, psk); code != http.StatusBadRequest {
		t.Fatalf("auth code at register: %d %v, want 400", code, out)
	}
	// ...and still works at the auth exchange.
	if code, out := wgExchange(t, c, "/wg-client/auth-exchange", authCode, pub2, psk); code != http.StatusOK {
		t.Fatalf("auth code at auth-exchange after refusal: %d %v", code, out)
	}
}

func TestWGClientAuthExchangeRejections(t *testing.T) {
	s, base, c, aliceID, bobID, _ := wgAuthFixture(t)
	alice := wgAuthUser(t, s, aliceID)
	pc := portalGameClient(t, base, s, alice)

	_, pubA, _ := wgKeyPair()
	_, pubB, _ := wgKeyPair()
	psk, _ := wgPresharedKey()
	mint := func() string {
		code, out := wgAuthorizeConfirm(t, pc, map[string]any{
			"deviceName": "台式机", "platform": "linux", "publicKey": pubA,
		}, true)
		if code != http.StatusOK {
			t.Fatalf("confirm: %d %v", code, out)
		}
		return out["code"].(string)
	}

	// Unknown code.
	if code, _ := wgExchange(t, c, "/wg-client/auth-exchange", "ZZZZ-ZZZZ", pubA, psk); code != http.StatusBadRequest {
		t.Fatalf("unknown code: %d, want 400", code)
	}

	// The key binding: another device presenting the code with a
	// different public key is refused, and the failed try does not
	// spend the code — the approved key still exchanges.
	authCode := mint()
	if code, out := wgExchange(t, c, "/wg-client/auth-exchange", authCode, pubB, psk); code != http.StatusBadRequest {
		t.Fatalf("auth code with wrong key: %d %v, want 400", code, out)
	}
	if code, out := wgExchange(t, c, "/wg-client/auth-exchange", authCode, pubA, psk); code != http.StatusOK {
		t.Fatalf("auth code with approved key after wrong-key try: %d %v", code, out)
	}

	// Expired code: age the fresh one past its TTL in the store.
	authCode = mint()
	if err := s.st.DB.Model(&store.WGRegCode{}).
		Where("code_hash = ?", hashToken(normalizeWGRegCode(authCode))).
		Update("expires_at", time.Now().UTC().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	_, pubC, _ := wgKeyPair()
	if code, out := wgExchange(t, c, "/wg-client/auth-exchange", authCode, pubC, psk); code != http.StatusBadRequest {
		t.Fatalf("expired auth code: %d %v, want 400", code, out)
	}

	// A code minted for alice cannot be hijacked by bob's client:
	// the exchange always lands the device on the code's owner, so
	// bob ends up with no device from alice's code.
	authCode = mint()
	_, pubD, _ := wgKeyPair()
	if code, out := wgExchange(t, c, "/wg-client/auth-exchange", authCode, pubD, psk); code != http.StatusBadRequest {
		// pubD is not the bound key, so this is the binding refusal;
		// either way bob owns nothing new.
		t.Fatalf("alice code with unbound key: %d %v, want 400", code, out)
	}
	var bobKeys int64
	s.st.DB.Model(&store.UserWGKey{}).Where("user_id = ?", bobID).Count(&bobKeys)
	if bobKeys != 0 {
		t.Fatalf("bob gained %d key rows from alice's code", bobKeys)
	}
}

func TestWGLoopbackRedirectValidation(t *testing.T) {
	ok := []string{
		"http://127.0.0.1:54321/callback",
		"http://localhost:9000",
		"http://[::1]:8080/cb?x=1",
		"https://127.0.0.1:8443/cb",
	}
	for _, raw := range ok {
		if _, good := wgLoopbackRedirect(raw); !good {
			t.Errorf("wgLoopbackRedirect(%q) refused, want ok", raw)
		}
	}
	bad := []string{
		"",
		"http://example.com/cb",
		"http://127.0.0.1.evil.com/cb",
		"http://user@127.0.0.1:8080/cb",
		"http://127.0.0.1:8080/cb#frag",
		"javascript:alert(1)",
		"//127.0.0.1/cb",
		"ftp://127.0.0.1/cb",
		"http://0.0.0.0:8080/cb",
	}
	for _, raw := range bad {
		if v, good := wgLoopbackRedirect(raw); good {
			t.Errorf("wgLoopbackRedirect(%q) = %q, want refusal", raw, v)
		}
	}
}

func TestWGAuthorizeConfirmRejectsBadRedirect(t *testing.T) {
	s, base, _, aliceID, _, _ := wgAuthFixture(t)
	alice := wgAuthUser(t, s, aliceID)
	pc := portalGameClient(t, base, s, alice)
	if code, out := wgAuthorizeConfirm(t, pc, map[string]any{
		"deviceName": "x", "redirect": "https://evil.example.com/cb",
	}, true); code != http.StatusBadRequest {
		t.Fatalf("confirm with remote redirect: %d %v, want 400", code, out)
	}
	// No code was minted by the refused confirm.
	var n int64
	s.st.DB.Model(&store.WGRegCode{}).Where("user_id = ? AND kind = ?", aliceID, wgCodeKindAuth).Count(&n)
	if n != 0 {
		t.Fatalf("refused confirm minted %d auth codes", n)
	}
	// Paste mode: no redirect at all answers with the bare code.
	if code, out := wgAuthorizeConfirm(t, pc, map[string]any{"deviceName": "x"}, true); code != http.StatusOK ||
		out["code"] == nil || out["redirect"] != nil {
		t.Fatalf("paste-mode confirm: %d %v", code, out)
	}
}

func TestWGClientSubscription(t *testing.T) {
	s, _, c, aliceID, _, carolID := wgAuthFixture(t)

	// Anonymous and bad tokens are refused by the device auth.
	if code, _ := wgDevDo(t, c.base, "", "GET", "/wg-client/subscription", nil); code != http.StatusUnauthorized {
		t.Fatalf("subscription without token: %d, want 401", code)
	}

	// Entitled user: the sing-box config renders and parses, and
	// the profile headers ride along like the /sub exit's.
	tok, deviceID, _ := wgRegisterDevice(t, c, aliceID, "家里电脑")
	status, headers, body := wgRawDo(t, c.base, tok, "GET", "/wg-client/subscription")
	if status != http.StatusOK {
		t.Fatalf("subscription: %d %s", status, body)
	}
	var cfg struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(body, &cfg); err != nil || len(cfg.Outbounds) == 0 {
		t.Fatalf("subscription body not a sing-box config: err=%v body=%s", err, body)
	}
	found := false
	for _, ob := range cfg.Outbounds {
		if ob["server"] == "jp.example.com" {
			found = true
		}
	}
	if !found {
		t.Fatalf("subscription lacks the entitled node: %s", body)
	}
	if headers.Get("subscription-userinfo") == "" {
		t.Fatalf("subscription-userinfo header missing: %v", headers)
	}

	// Unentitled user (no node grants): a machine-readable refusal.
	carolTok, _, _ := wgRegisterDevice(t, c, carolID, "carol-pc")
	if code, out := wgDevDo(t, c.base, carolTok, "GET", "/wg-client/subscription", nil); code != http.StatusForbidden ||
		out["code"] != "no_nodes" {
		t.Fatalf("unentitled subscription: %d %v, want 403 no_nodes", code, out)
	}

	// Disabled account: no valid subscription at all.
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", carolID).Update("status", "disabled").Error; err != nil {
		t.Fatal(err)
	}
	if code, out := wgDevDo(t, c.base, carolTok, "GET", "/wg-client/subscription", nil); code != http.StatusForbidden ||
		out["code"] != "no_subscription" {
		t.Fatalf("disabled subscription: %d %v, want 403 no_subscription", code, out)
	}

	// Revoked device key (token row untouched): the handler-level
	// device_revoked refusal, same shape as the other endpoints.
	if err := s.st.DB.Model(&store.UserWGKey{}).
		Where("user_id = ? AND device_id = ?", aliceID, deviceID).
		Update("revoked_at", time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	if code, out := wgDevDo(t, c.base, tok, "GET", "/wg-client/subscription", nil); code != http.StatusForbidden ||
		out["code"] != "device_revoked" {
		t.Fatalf("revoked-device subscription: %d %v, want 403 device_revoked", code, out)
	}
}

// wgRawDo is wgDevDo with headers and raw body, for the
// subscription endpoint whose payload is a config, not an
// envelope.
func wgRawDo(t *testing.T, base, token, method, path string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body
}

// The post-login target whitelist: the shop and the client
// authorization page (with its device parameters) are the only
// next values honored; everything else — above all absolute and
// protocol-relative URLs — falls back to the portal home so the
// sign-in page can never become an open redirect.
func TestPortalNextTarget(t *testing.T) {
	auth := "/u/wg-client/authorize?deviceName=pc&platform=windows&state=xyz"
	cases := map[string]string{
		"":                       "/u",
		shopWebPath:              shopWebPath,
		auth:                     auth,
		"/u/wg-client/authorize": "/u/wg-client/authorize",
		"https://evil.example/u/wg-client/authorize": "/u",
		"//evil.example/u/wg-client/authorize":       "/u",
		"/u/wg-client/authorize/confirm":             "/u",
		"/u/subscription":                            "/u",
		"/admin":                                     "/u",
	}
	for in, want := range cases {
		if got := portalNextTarget(in); got != want {
			t.Errorf("portalNextTarget(%q) = %q, want %q", in, got, want)
		}
	}
}
