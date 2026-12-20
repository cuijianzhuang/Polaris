package panel

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// WireGuard self-built-client control plane (design
// wireguard-p2p-client §5, batch C0): registration-code exchange,
// device-token auth, endpoint reporting with TTL, peer sync scoped
// to the data-plane authorisation set, direct-connection gating,
// pairwise PSKs, revocation linkage and key rotation.

// wgClientFixture builds the batch-1 fixture shape (node + WG
// inbound on 10.13.0.0/24) with client-to-client enabled, plus two
// entitled users (alice, bob) and one unentitled user (carol).
func wgClientFixture(t *testing.T) (*Server, string, *apiClient, string, string, string) {
	t.Helper()
	s, srv, c := newAdminClient(t)
	db := s.st.DB
	priv, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	db.Create(&store.Node{ID: "n1", Name: "line-jp", Domain: "jp.example.com",
		AgentFeatures: store.NewJSON([]string{model.VPNWireGuardFeature})})
	db.Create(&store.Inbound{
		ID: "w1", NodeID: "n1", Tag: "wg-jp", Core: model.CoreWireGuard, Port: 51820, Enabled: true,
		Protocol: store.NewJSON(model.ProtocolSpec{
			Type: model.ProtoWireGuard, VPNPoolV4: "10.13.0.0/24",
			WGServerPublicKey: pub, WGServerPrivateKey: s.st.Box.Seal(priv),
			WGClientToClient: true,
		}),
		Security: store.NewJSON(model.SecuritySpec{}),
	})
	_, alice := c.do("POST", "/users", map[string]any{"username": "alice", "email": "alice@example.com", "nodeIds": []string{"n1"}})
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "email": "bob@example.com", "nodeIds": []string{"n1"}})
	_, carol := c.do("POST", "/users", map[string]any{"username": "carol", "email": "carol@example.com"})
	return s, srv.URL, c, alice["id"].(string), bob["id"].(string), carol["id"].(string)
}

// wgDevDo calls a control-plane endpoint with a device token (""
// = anonymous) and decodes the JSON body.
func wgDevDo(t *testing.T, base, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// wgRegisterDevice mints a registration code for the user through
// the admin endpoint and exchanges it (anonymously, as the client
// would) for a device token. Returns token, deviceID, public key.
func wgRegisterDevice(t *testing.T, c *apiClient, userID, deviceName string) (string, string, string) {
	t.Helper()
	code, out := c.do("POST", "/users/"+userID+"/wg-key/register-code", map[string]any{})
	if code != 200 {
		t.Fatalf("mint reg code: %d %v", code, out)
	}
	regCode := out["code"].(string)
	priv, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	_ = priv // the private key never leaves the "device" in real life either
	psk, err := wgPresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	code, out = wgDevDo(t, c.base, "", "POST", "/wg-client/register", map[string]any{
		"code": regCode, "publicKey": pub, "presharedKey": psk,
		"deviceName": deviceName, "platform": "windows",
	})
	if code != 200 {
		t.Fatalf("register: %d %v", code, out)
	}
	return out["deviceToken"].(string), out["deviceId"].(string), pub
}

func TestWGClientRegisterFlow(t *testing.T) {
	s, _, c, aliceID, _, _ := wgClientFixture(t)

	tok, deviceID, pub := wgRegisterDevice(t, c, aliceID, "我的电脑")
	if !strings.HasPrefix(tok, "wgdt_") || deviceID == "" {
		t.Fatalf("register result wrong: tok=%q device=%q", tok, deviceID)
	}
	// The stored row is a client-source key with no private key,
	// and the uploaded PSK round-trips through the seal.
	var row store.UserWGKey
	if err := s.st.DB.First(&row, "user_id = ? AND device_id = ?", aliceID, deviceID).Error; err != nil {
		t.Fatal(err)
	}
	if row.KeySource != wgKeySourceClient || row.PrivKeyEnc != "" || row.PubKey != pub {
		t.Fatalf("registered row wrong: %+v", row)
	}
	if psk, err := s.st.Box.Open(row.PskEnc); err != nil || psk == "" {
		t.Fatalf("stored psk: %v", err)
	}
	// The token row stores only the hash.
	var tokRow store.WGDeviceToken
	if err := s.st.DB.First(&tokRow, "user_id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if tokRow.TokenHash == tok || tokRow.TokenHash != hashToken(tok) {
		t.Fatalf("token stored in plaintext or mismatched: %+v", tokRow)
	}

	// The code is single-use: a second exchange is refused.
	_, pub2, _ := wgKeyPair()
	psk2, _ := wgPresharedKey()
	code, out := c.do("POST", "/users/"+aliceID+"/wg-key/register-code", map[string]any{})
	if code != 200 {
		t.Fatalf("mint 2: %d %v", code, out)
	}
	// (the fresh code voided nothing usable; the spent one is gone)
	spent := out["code"].(string)
	if code, out := wgDevDo(t, c.base, "", "POST", "/wg-client/register", map[string]any{
		"code": spent, "publicKey": pub2, "presharedKey": psk2,
	}); code != 200 {
		t.Fatalf("fresh code register: %d %v", code, out)
	}
	// Replaying the now-spent code fails.
	if code, out := wgDevDo(t, c.base, "", "POST", "/wg-client/register", map[string]any{
		"code": spent, "publicKey": pub2, "presharedKey": psk2,
	}); code != 400 {
		t.Fatalf("spent code replay: %d %v", code, out)
	}
	// Garbage code and bad key material are refused too.
	if code, _ := wgDevDo(t, c.base, "", "POST", "/wg-client/register", map[string]any{
		"code": "XXXX-XXXX", "publicKey": pub2, "presharedKey": psk2,
	}); code != 400 {
		t.Fatalf("garbage code: %d", code)
	}
	code, out = c.do("POST", "/users/"+aliceID+"/wg-key/register-code", map[string]any{})
	fresh := out["code"].(string)
	if code, _ := wgDevDo(t, c.base, "", "POST", "/wg-client/register", map[string]any{
		"code": fresh, "publicKey": "not-a-key", "presharedKey": psk2,
	}); code != 400 {
		t.Fatalf("bad pubkey: %d", code)
	}

	// Inbounds over the device token: w1 with a pinned address.
	code, out = wgDevDo(t, c.base, tok, "GET", "/wg-client/inbounds", nil)
	if code != 200 {
		t.Fatalf("inbounds: %d %v", code, out)
	}
	ins := out["inbounds"].([]any)
	if len(ins) != 1 {
		t.Fatalf("inbounds: %v", out)
	}
	self := ins[0].(map[string]any)["self"].(map[string]any)
	if self["address"] != "10.13.0.2" || self["publicKey"] != pub {
		t.Fatalf("self block wrong: %v", self)
	}
	hub := ins[0].(map[string]any)["hub"].(map[string]any)
	if hub["allowDirect"] != false || hub["clientToClient"] != true || hub["port"].(float64) != 51820 {
		t.Fatalf("hub block wrong: %v", hub)
	}
	// No token / wrong token are refused.
	if code, _ := wgDevDo(t, c.base, "", "GET", "/wg-client/inbounds", nil); code != 401 {
		t.Fatalf("anonymous inbounds: %d", code)
	}
	if code, _ := wgDevDo(t, c.base, "wgdt_bogus", "GET", "/wg-client/inbounds", nil); code != 401 {
		t.Fatalf("bogus token inbounds: %d", code)
	}

	// A client-source device has NO downloadable config, on any
	// path: admin direct download and token-link minting both fail.
	if code, _ := wgAdminRaw(t, c, "/wireguard/peers/download?userId="+aliceID+"&inboundId=w1&deviceId="+deviceID); code != 400 {
		t.Fatalf("admin download of client device: %d, want 400", code)
	}
	if code, _ := c.do("POST", "/wireguard/peers/token-link",
		map[string]any{"userId": aliceID, "inboundId": "w1", "deviceId": deviceID}); code != 400 {
		t.Fatalf("token link for client device: %d, want 400", code)
	}
	// Panel-side reissue of a client device is refused as well.
	if code, _ := c.do("POST", "/users/"+aliceID+"/wg-key/reissue",
		map[string]any{"deviceId": deviceID}); code != 400 {
		t.Fatalf("panel reissue of client device: %d, want 400", code)
	}
	// The roster marks the credential source.
	code, out = c.do("GET", "/users/"+aliceID+"/wg-key", nil)
	if code != 200 {
		t.Fatalf("get wg-key: %d", code)
	}
	found := false
	for _, kv := range out["wgKeys"].([]any) {
		km := kv.(map[string]any)
		if km["deviceId"] == deviceID {
			found = km["keySource"] == "client"
		}
	}
	if !found {
		t.Fatalf("roster keySource missing: %v", out)
	}
}

func TestWGClientPeerSyncDirectGating(t *testing.T) {
	s, _, c, aliceID, bobID, carolID := wgClientFixture(t)
	aliceTok, aliceDev, _ := wgRegisterDevice(t, c, aliceID, "alice-pc")
	bobTok, bobDev, bobPub := wgRegisterDevice(t, c, bobID, "bob-pc")
	carolTok, _, _ := wgRegisterDevice(t, c, carolID, "carol-pc")

	report := map[string]any{
		"inboundId": "w1", "natType": "cone",
		"candidates": []map[string]any{
			{"host": "203.0.113.7", "port": 51820, "kind": "public"},
			{"host": "192.168.1.20", "port": 51820, "kind": "lan"},
		},
	}
	if code, out := wgDevDo(t, c.base, bobTok, "POST", "/wg-client/endpoints", report); code != 200 {
		t.Fatalf("bob report: %d %v", code, out)
	}
	// Carol is not entitled to w1: her report is a plain 404 and
	// her sync is an empty set (no clues, design D5).
	if code, _ := wgDevDo(t, c.base, carolTok, "POST", "/wg-client/endpoints", report); code != 404 {
		t.Fatalf("carol report: %d, want 404", code)
	}
	code, out := wgDevDo(t, c.base, carolTok, "GET", "/wg-client/peers?inboundId=w1", nil)
	if code != 200 || len(out["peers"].([]any)) != 0 {
		t.Fatalf("carol sync: %d %v", code, out)
	}

	// Direct OFF (the default): alice sees bob as a peer (mesh
	// membership) but with NO endpoints and NO pairwise PSK.
	code, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/peers?inboundId=w1", nil)
	if code != 200 {
		t.Fatalf("alice sync: %d %v", code, out)
	}
	peers := out["peers"].([]any)
	if len(peers) != 1 {
		t.Fatalf("alice peers: %v", out)
	}
	bobPeer := peers[0].(map[string]any)
	if bobPeer["publicKey"] != bobPub || bobPeer["address"] == "" {
		t.Fatalf("bob peer wrong: %v", bobPeer)
	}
	if _, ok := bobPeer["endpoints"]; ok {
		t.Fatalf("endpoints leaked while direct is off: %v", bobPeer)
	}
	if _, ok := bobPeer["presharedKey"]; ok {
		t.Fatalf("pairwise psk leaked while direct is off: %v", bobPeer)
	}
	if out["allowDirect"] != false || out["changed"] != true {
		t.Fatalf("sync meta wrong: %v", out)
	}
	version := out["version"].(string)

	// Flip the inbound's direct switch on.
	var inRow store.Inbound
	if err := s.st.DB.First(&inRow, "id = ?", "w1").Error; err != nil {
		t.Fatal(err)
	}
	p := inRow.Protocol.V
	p.WGAllowDirect = true
	inRow.Protocol = store.NewJSON(p)
	if err := s.st.DB.Save(&inRow).Error; err != nil {
		t.Fatal(err)
	}

	// Now alice's sync carries bob's fresh endpoints, NAT type and
	// the pairwise PSK; bob's sync carries the SAME pairwise PSK
	// (it is the pair's shared secret, brokered to both parties).
	code, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/peers?inboundId=w1", nil)
	if code != 200 {
		t.Fatalf("alice sync direct: %d %v", code, out)
	}
	bobPeer = out["peers"].([]any)[0].(map[string]any)
	eps := bobPeer["endpoints"].([]any)
	if len(eps) != 2 || bobPeer["natType"] != "cone" {
		t.Fatalf("bob endpoints wrong: %v", bobPeer)
	}
	aliceSidePSK := bobPeer["presharedKey"].(string)
	if !validWGKeyMaterial(aliceSidePSK) {
		t.Fatalf("pairwise psk malformed: %q", aliceSidePSK)
	}
	code, out = wgDevDo(t, c.base, bobTok, "GET", "/wg-client/peers?inboundId=w1", nil)
	if code != 200 {
		t.Fatalf("bob sync direct: %d %v", code, out)
	}
	alicePeer := out["peers"].([]any)[0].(map[string]any)
	if alicePeer["presharedKey"] != aliceSidePSK {
		t.Fatalf("pairwise psk differs by side: %q vs %q", alicePeer["presharedKey"], aliceSidePSK)
	}
	// Alice never reported endpoints: bob sees her without any.
	if _, ok := alicePeer["endpoints"]; ok {
		t.Fatalf("alice has endpoints without reporting: %v", alicePeer)
	}
	_ = aliceDev
	_ = bobDev

	// Version stability + long-poll: same version, wait=1 answers
	// changed=false after the hold; a fresh report moves it.
	code, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/peers?inboundId=w1&since="+version, nil)
	if code != 200 || out["version"] == version {
		t.Fatalf("version did not move after direct on: %d %v", code, out)
	}
	v2 := out["version"].(string)
	start := time.Now()
	code, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/peers?inboundId=w1&wait=1&since="+v2, nil)
	if code != 200 || out["changed"] != false {
		t.Fatalf("long-poll unchanged: %d %v", code, out)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatalf("long-poll did not hold: %v", time.Since(start))
	}
	if code, _ := wgDevDo(t, c.base, bobTok, "POST", "/wg-client/endpoints", report); code != 200 {
		t.Fatalf("bob re-report: %d", code)
	}
	code, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/peers?inboundId=w1&since="+v2, nil)
	if code != 200 || out["changed"] != true {
		t.Fatalf("version after re-report: %d %v", code, out)
	}

	// TTL: backdate bob's stored report past 120s and the
	// endpoints vanish from alice's sync (the PSK stays — it is
	// not endpoint data).
	storeImpl := s.wgEndpoints().(*memWGEndpointStore)
	storeImpl.mu.Lock()
	for _, byDev := range storeImpl.byIn {
		for _, rep := range byDev {
			rep.UpdatedAt = time.Now().Add(-wgEndpointTTL - time.Second)
		}
	}
	storeImpl.mu.Unlock()
	code, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/peers?inboundId=w1", nil)
	if code != 200 {
		t.Fatalf("alice sync after ttl: %d", code)
	}
	bobPeer = out["peers"].([]any)[0].(map[string]any)
	if _, ok := bobPeer["endpoints"]; ok {
		t.Fatalf("stale endpoints still distributed: %v", bobPeer)
	}
}

func TestWGClientRevocationAndLogout(t *testing.T) {
	s, _, c, aliceID, bobID, _ := wgClientFixture(t)
	aliceTok, aliceDev, _ := wgRegisterDevice(t, c, aliceID, "alice-pc")
	bobTok, bobDev, _ := wgRegisterDevice(t, c, bobID, "bob-pc")

	// Admin revokes alice's key: her tokens die with it and the
	// control plane answers with the revocation marker.
	if code, out := c.do("DELETE", "/users/"+aliceID+"/wg-key", map[string]any{"deviceId": aliceDev}); code != 200 {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if code, out := wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/peers?inboundId=w1", nil); code != 403 ||
		out["code"] != "device_revoked" {
		t.Fatalf("sync after revoke: %d %v", code, out)
	}
	if code, out := wgDevDo(t, c.base, aliceTok, "POST", "/wg-client/endpoints",
		map[string]any{"inboundId": "w1", "candidates": []any{}}); code != 403 || out["code"] != "device_revoked" {
		t.Fatalf("report after revoke: %d %v", code, out)
	}
	// Bob no longer sees alice in his peer set.
	code, out := wgDevDo(t, c.base, bobTok, "GET", "/wg-client/peers?inboundId=w1", nil)
	if code != 200 || len(out["peers"].([]any)) != 0 {
		t.Fatalf("bob sync after alice revoke: %d %v", code, out)
	}

	// Bob logs out: the device retires — token and key both die,
	// and it stops occupying a device-cap slot.
	if code, out := wgDevDo(t, c.base, bobTok, "POST", "/wg-client/logout", nil); code != 200 {
		t.Fatalf("logout: %d %v", code, out)
	}
	if code, out := wgDevDo(t, c.base, bobTok, "GET", "/wg-client/inbounds", nil); code != 403 ||
		out["code"] != "device_revoked" {
		t.Fatalf("inbounds after logout: %d %v, want 403 device_revoked", code, out)
	}
	var bobKey store.UserWGKey
	if err := s.st.DB.First(&bobKey, "user_id = ? AND device_id = ?", bobID, bobDev).Error; err != nil {
		t.Fatal(err)
	}
	if bobKey.RevokedAt == nil {
		t.Fatal("logout must revoke the key so the device frees its cap slot")
	}
	if set, err := s.deviceIDSet(bobID); err != nil || set[bobDev] {
		t.Fatalf("logged-out device still counted: %v %v", set, err)
	}
}

// TestWGClientMe pins the /wg-client/me contract the desktop
// client consumes: identity + account expiry, the plan block in
// the portal dashboard's own assembly (zero block when the user
// has no plan), the remote-desktop entitlement pair, and the
// control plane's usual refusals (no token → 401, revoked device
// → 403 device_revoked).
func TestWGClientMe(t *testing.T) {
	s, _, c, aliceID, bobID, _ := wgClientFixture(t)
	aliceTok, aliceDev, _ := wgRegisterDevice(t, c, aliceID, "alice-pc")
	bobTok, _, _ := wgRegisterDevice(t, c, bobID, "bob-pc")

	if code, out := wgDevDo(t, c.base, "", "GET", "/wg-client/me", nil); code != http.StatusUnauthorized {
		t.Fatalf("me without token: %d %v", code, out)
	}
	if code, out := wgDevDo(t, c.base, "not-a-token", "GET", "/wg-client/me", nil); code != http.StatusUnauthorized {
		t.Fatalf("me with bad token: %d %v", code, out)
	}

	// No plan, no RD grant: identity only, zero plan block.
	code, out := wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/me", nil)
	if code != http.StatusOK {
		t.Fatalf("me: %d %v", code, out)
	}
	if out["userId"] != aliceID || out["username"] != "alice" {
		t.Fatalf("identity: %v", out)
	}
	if out["accountExpiresAt"] != float64(0) || out["serverTime"] == float64(0) {
		t.Fatalf("expiry/serverTime: %v", out)
	}
	plan := out["plan"].(map[string]any)
	if plan["name"] != "" || plan["totalBytes"] != float64(0) {
		t.Fatalf("no-plan block should be zero: %v", plan)
	}
	if plan["status"] == "" {
		t.Fatalf("account status rides along without a plan: %v", plan)
	}
	ent := out["entitlements"].(map[string]any)
	if ent["remoteDesktop"] != false || ent["remoteDesktopMaxSessions"] != float64(0) {
		t.Fatalf("entitlements without grant: %v", ent)
	}

	// Direct RD grant (the admin user drawer's path): the pair
	// flips to the granted cap.
	if code, out := c.do("PUT", "/users/"+aliceID, map[string]any{"username": "alice",
		"rd": map[string]any{"enabled": true, "maxSessions": 4}}); code != http.StatusOK {
		t.Fatalf("rd grant: %d %v", code, out)
	}
	_, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/me", nil)
	ent = out["entitlements"].(map[string]any)
	if ent["remoteDesktop"] != true || ent["remoteDesktopMaxSessions"] != float64(4) {
		t.Fatalf("entitlements after grant: %v", ent)
	}
	// Bob never got a grant.
	_, out = wgDevDo(t, c.base, bobTok, "GET", "/wg-client/me", nil)
	if ent := out["entitlements"].(map[string]any); ent["remoteDesktop"] != false ||
		ent["remoteDesktopMaxSessions"] != float64(0) {
		t.Fatalf("bob entitlements: %v", ent)
	}

	// Direct counters without a plan group (limits granted on the
	// user row itself): usage, limit and expiry still surface —
	// only the plan name stays empty.
	exp0 := time.Now().Add(10 * 24 * time.Hour).UTC().Truncate(time.Second)
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", aliceID).Updates(map[string]any{
		"traffic_limit": int64(50) << 30,
		"used_up":       int64(3) << 30, "used_down": int64(4) << 30, "expire_at": exp0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	_, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/me", nil)
	plan = out["plan"].(map[string]any)
	if plan["name"] != "" || plan["totalBytes"] != float64(int64(50)<<30) ||
		plan["uploadBytes"] != float64(int64(3)<<30) || plan["downloadBytes"] != float64(int64(4)<<30) ||
		plan["expiresAt"] != float64(exp0.Unix()) {
		t.Fatalf("direct counters without plan: %v", plan)
	}

	// A plan on the user row (as applyPlan materialises it): the
	// block mirrors the portal dashboard's numbers.
	s.st.DB.Create(&store.Group{ID: "p1", Name: "专业版月付", Plan: true})
	exp := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", aliceID).Updates(map[string]any{
		"plan_id": "p1", "traffic_limit": int64(100) << 30,
		"used_up": int64(1) << 30, "used_down": int64(2) << 30, "expire_at": exp,
	}).Error; err != nil {
		t.Fatal(err)
	}
	_, out = wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/me", nil)
	plan = out["plan"].(map[string]any)
	if plan["name"] != "专业版月付" || plan["status"] != "active" ||
		plan["uploadBytes"] != float64(int64(1)<<30) || plan["downloadBytes"] != float64(int64(2)<<30) ||
		plan["totalBytes"] != float64(int64(100)<<30) || plan["expiresAt"] != float64(exp.Unix()) {
		t.Fatalf("plan block: %v", plan)
	}
	if out["accountExpiresAt"] != float64(exp.Unix()) {
		t.Fatalf("accountExpiresAt: %v", out["accountExpiresAt"])
	}

	// Revoking the device turns /me away like every other
	// control-plane read.
	if code, out := c.do("DELETE", "/users/"+aliceID+"/wg-key", map[string]any{"deviceId": aliceDev}); code != http.StatusOK {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if code, out := wgDevDo(t, c.base, aliceTok, "GET", "/wg-client/me", nil); code != http.StatusForbidden ||
		out["code"] != "device_revoked" {
		t.Fatalf("me after revoke: %d %v", code, out)
	}
}

func TestWGClientReregister(t *testing.T) {
	s, _, c, aliceID, _, _ := wgClientFixture(t)
	tok, deviceID, oldPub := wgRegisterDevice(t, c, aliceID, "alice-pc")

	_, newPub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	newPSK, err := wgPresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	code, out := wgDevDo(t, c.base, tok, "POST", "/wg-client/reregister", map[string]any{
		"publicKey": newPub, "presharedKey": newPSK,
	})
	if code != 200 {
		t.Fatalf("reregister: %d %v", code, out)
	}
	var row store.UserWGKey
	if err := s.st.DB.First(&row, "user_id = ? AND device_id = ?", aliceID, deviceID).Error; err != nil {
		t.Fatal(err)
	}
	if row.PubKey != newPub || row.PubKey == oldPub || wgKeySourceOf(&row) != wgKeySourceClient {
		t.Fatalf("row after reregister: %+v", row)
	}
	if psk, err := s.st.Box.Open(row.PskEnc); err != nil || psk != newPSK {
		t.Fatalf("psk after reregister: %v", err)
	}
	// The same token keeps working and now presents the new key.
	code, out = wgDevDo(t, c.base, tok, "GET", "/wg-client/inbounds", nil)
	if code != 200 {
		t.Fatalf("inbounds after reregister: %d %v", code, out)
	}
	self := out["inbounds"].([]any)[0].(map[string]any)["self"].(map[string]any)
	if self["publicKey"] != newPub {
		t.Fatalf("self key after reregister: %v", self)
	}
}

func TestWGEndpointStoreTTL(t *testing.T) {
	st := newMemWGEndpointStore()
	rep := wgEndpointReport{
		Candidates: []wgEndpointCandidate{{Host: "203.0.113.9", Port: 51820, Kind: "public"}},
		NATType:    "cone", UpdatedAt: time.Now(),
	}
	st.Report("w1", "u1", "d1", rep)
	if _, ok := st.Get("w1", "u1", "d1"); !ok {
		t.Fatal("fresh report not returned")
	}
	v := st.Version("w1")
	rep.UpdatedAt = time.Now().Add(-wgEndpointTTL - time.Second)
	st.Report("w1", "u1", "d1", rep)
	if _, ok := st.Get("w1", "u1", "d1"); ok {
		t.Fatal("stale report still returned")
	}
	if st.Version("w1") <= v {
		t.Fatal("version did not advance")
	}
	st.Report("w1", "u1", "d1", wgEndpointReport{UpdatedAt: time.Now()})
	st.Forget("u1", "d1")
	if _, ok := st.Get("w1", "u1", "d1"); ok {
		t.Fatal("forgotten report still returned")
	}
}

func TestWGPortalRegisterCode(t *testing.T) {
	s, base, alice := wgPortalFixture(t)
	pc := portalGameClient(t, base, s, alice)
	code, body := pc.req("POST", "/u/vpn/wg/register-code", map[string]any{}, true)
	if code != http.StatusOK {
		t.Fatalf("portal mint: %d %s", code, body)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil || out["code"] == "" {
		t.Fatalf("portal mint body: %v %s", err, body)
	}
	// The portal-minted code exchanges for a device token.
	_, pub, err := wgKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	psk, err := wgPresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	apiBase := base + s.cfg.APIBase()
	code2, out2 := wgDevDo(t, apiBase, "", "POST", "/wg-client/register", map[string]any{
		"code": out["code"], "publicKey": pub, "presharedKey": psk, "deviceName": "门户登记的电脑",
	})
	if code2 != 200 || out2["deviceToken"] == "" {
		t.Fatalf("register with portal code: %d %v", code2, out2)
	}
	// The VPN page carries the self-built-client section.
	code, page := pc.req("GET", "/u/vpn", nil, false)
	if code != http.StatusOK || !strings.Contains(page, "wg-reg-code") {
		t.Fatalf("vpn page lacks register-code UI: %d", code)
	}
}

func TestDropSnellForClient(t *testing.T) {
	nodes := []sub.Node{
		{Name: "snell-1", Protocol: "snell"},
		{Name: "vless-1", Protocol: "vless"},
		{Name: "snell-2", Protocol: "snell"},
		{Name: "hy2-1", Protocol: "hysteria2"},
	}
	kept, dropped := dropSnellForClient(nodes)
	if dropped != 2 || len(kept) != 2 {
		t.Fatalf("dropped=%d kept=%d, want 2/2", dropped, len(kept))
	}
	for _, n := range kept {
		if string(n.Protocol) == "snell" {
			t.Fatalf("snell node survived: %v", n.Name)
		}
	}
	kept, dropped = dropSnellForClient(nil)
	if dropped != 0 || len(kept) != 0 {
		t.Fatalf("empty input: dropped=%d kept=%d", dropped, len(kept))
	}
}
