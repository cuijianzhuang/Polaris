package panel

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// WireGuard self-built-client control plane (design
// wireguard-p2p-client §5, batch C0 — panel side only; the desktop
// daemon is C1+ in its own repo). The panel is signalling only:
// it brokers registration codes, device tokens and endpoint
// candidates, and never touches data-plane traffic.
//
//	POST /wg-client/register      registration code -> device token
//	POST /wg-client/auth-exchange authorization code -> device token
//	GET  /wg-client/inbounds      the device's entitled WG inbounds
//	POST /wg-client/endpoints     endpoint-candidate report (heartbeat)
//	GET  /wg-client/peers         peer sync (long-poll / versioned)
//	POST /wg-client/reregister    rotate the device keypair in place
//	POST /wg-client/logout        revoke this device token
//	GET  /wg-client/subscription  the owner's sing-box subscription
//	GET  /wg-client/me            the owner's account, plan and entitlements
//
// Everything except register is authenticated by the device token
// (Bearer), which is scoped to exactly one (user, device) and is
// NOT a panel or portal credential.

// --- Endpoint store ------------------------------------------------

// wgEndpointTTL is how long a reported endpoint set stays
// distributable without a refresh (design §5: 120s; the client
// reports every ~30s and on network changes).
const wgEndpointTTL = 120 * time.Second

// wgEndpointCandidate is one reachable-address candidate of a
// device: a public NAT mapping observed through a reflector
// (Kind "public") or one of the device's LAN addresses (Kind
// "lan", for same-LAN direct tries).
type wgEndpointCandidate struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	Kind string `json:"kind"`
}

// wgEndpointReport is one device's latest endpoint state on one
// inbound, as reported by its client.
type wgEndpointReport struct {
	Candidates []wgEndpointCandidate
	NATType    string // "cone" | "symmetric" | "unknown" (client-assessed, design §6)
	UpdatedAt  time.Time
}

// wgEndpointStore is the volatile endpoint registry. Endpoints are
// deliberately NOT database rows and NOT ledger data: they are
// half-sensitive (they expose a user's public IP and LAN shape),
// short-lived, and worthless after two minutes.
//
// The shipped implementation is per-instance memory. Consequence
// under HA / load balancing, stated plainly: a report landing on
// instance A is invisible to a peer sync served by instance B, so
// the sync simply returns no endpoints and clients stay on hub
// relay — a safe degradation (never wrong data, just no direct
// connection), which is why the interface is shaped so a shared
// (Redis) implementation can replace the memory one without
// touching the handlers.
type wgEndpointStore interface {
	Report(inboundID, userID, deviceID string, rep wgEndpointReport)
	Get(inboundID, userID, deviceID string) (wgEndpointReport, bool)
	Forget(userID, deviceID string)
	Version(inboundID string) int64
}

type memWGEndpointStore struct {
	mu       sync.Mutex
	byIn     map[string]map[string]*wgEndpointReport // inbound -> user\x00device -> report
	versions map[string]int64
}

func newMemWGEndpointStore() *memWGEndpointStore {
	return &memWGEndpointStore{
		byIn:     map[string]map[string]*wgEndpointReport{},
		versions: map[string]int64{},
	}
}

func wgEndpointKey(userID, deviceID string) string { return userID + "\x00" + deviceID }

func (m *memWGEndpointStore) Report(inboundID, userID, deviceID string, rep wgEndpointReport) {
	m.mu.Lock()
	defer m.mu.Unlock()
	byDev := m.byIn[inboundID]
	if byDev == nil {
		byDev = map[string]*wgEndpointReport{}
		m.byIn[inboundID] = byDev
	}
	r := rep
	byDev[wgEndpointKey(userID, deviceID)] = &r
	m.versions[inboundID]++
	// Opportunistic sweep so a long-quiet inbound does not pin
	// stale reports forever.
	now := time.Now()
	for k, v := range byDev {
		if now.Sub(v.UpdatedAt) > wgEndpointTTL {
			delete(byDev, k)
		}
	}
}

func (m *memWGEndpointStore) Get(inboundID, userID, deviceID string) (wgEndpointReport, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	byDev := m.byIn[inboundID]
	if byDev == nil {
		return wgEndpointReport{}, false
	}
	rep, ok := byDev[wgEndpointKey(userID, deviceID)]
	if !ok {
		return wgEndpointReport{}, false
	}
	if time.Since(rep.UpdatedAt) > wgEndpointTTL {
		delete(byDev, wgEndpointKey(userID, deviceID))
		m.versions[inboundID]++
		return wgEndpointReport{}, false
	}
	return *rep, true
}

func (m *memWGEndpointStore) Forget(userID, deviceID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for in, byDev := range m.byIn {
		if _, ok := byDev[wgEndpointKey(userID, deviceID)]; ok {
			delete(byDev, wgEndpointKey(userID, deviceID))
			m.versions[in]++
		}
	}
}

func (m *memWGEndpointStore) Version(inboundID string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.versions[inboundID]
}

// wgEndpoints returns the server's endpoint store, creating the
// in-memory implementation on first use.
func (s *Server) wgEndpoints() wgEndpointStore {
	s.wgEPMu.Lock()
	defer s.wgEPMu.Unlock()
	if s.wgEP == nil {
		s.wgEP = newMemWGEndpointStore()
	}
	return s.wgEP
}

// --- Registration codes & device tokens ----------------------------

// wgRegCodeTTL is the registration code's lifetime (design §5 D4:
// short-lived, single-use).
const wgRegCodeTTL = 10 * time.Minute

// wgRegCodeAlphabet avoids visually ambiguous characters: the
// code is typed by a human into the desktop client.
const wgRegCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

func wgRegCodePlain() (string, error) {
	var b strings.Builder
	for i := 0; i < 8; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(wgRegCodeAlphabet))))
		if err != nil {
			return "", err
		}
		if i == 4 {
			b.WriteByte('-')
		}
		b.WriteByte(wgRegCodeAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// normalizeWGRegCode folds a typed code to its stored form: the
// hash is taken over the dash-free uppercase code, so users may
// type it with or without the grouping dash.
func normalizeWGRegCode(code string) string {
	return strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(code)), "-", "")
}

// One-time code kinds sharing the WGRegCode table: registration
// codes (the fallback path, design wireguard-p2p-client §5) and
// authorization codes (the browser authorization flow, design
// remote-desktop §4). The same strings are recorded on the device
// token's IssuedVia — the two paths share one table and one set of
// semantics; the kind is provenance, nothing more.
const (
	wgCodeKindReg  = "reg_code"
	wgCodeKindAuth = "auth_code"
)

// wgCodeKindOf resolves a code row's effective kind; rows minted
// before the column existed are registration codes.
func wgCodeKindOf(row *store.WGRegCode) string {
	if row.Kind == wgCodeKindAuth {
		return wgCodeKindAuth
	}
	return wgCodeKindReg
}

// mintWGRegCode issues a fresh registration code for the user.
func (s *Server) mintWGRegCode(userID string) (string, *store.WGRegCode, error) {
	return s.mintWGCode(userID, wgCodeKindReg, "")
}

// mintWGCode issues a fresh one-time code of the given kind for
// the user, voiding their previous unused codes OF THE SAME KIND
// (at most one live code per user per kind, the WGProfileToken
// discipline). bindPubHash pins an authorization code to the
// public key the user approved; it stays empty for registration
// codes. The plaintext is returned exactly once; only its hash is
// stored.
func (s *Server) mintWGCode(userID, kind, bindPubHash string) (string, *store.WGRegCode, error) {
	code, err := wgRegCodePlain()
	if err != nil {
		return "", nil, err
	}
	now := time.Now().UTC()
	row := &store.WGRegCode{
		ID: store.NewID(), CodeHash: hashToken(normalizeWGRegCode(code)),
		UserID: userID, Kind: kind, BindPubHash: bindPubHash,
		CreatedAt: now, ExpiresAt: now.Add(wgRegCodeTTL),
	}
	err = s.st.DB.Transaction(func(tx *gorm.DB) error {
		q := tx.Where("user_id = ? AND used_at IS NULL", userID)
		if kind == wgCodeKindAuth {
			q = q.Where("kind = ?", wgCodeKindAuth)
		} else {
			q = q.Where("kind IN ?", []string{"", wgCodeKindReg})
		}
		if err := q.Delete(&store.WGRegCode{}).Error; err != nil {
			return err
		}
		return tx.Create(row).Error
	})
	if err != nil {
		return "", nil, err
	}
	s.st.DB.Where("expires_at < ?", now).Delete(&store.WGRegCode{})
	return code, row, nil
}

// issueWGRegCodeHandler is POST /users/:id/wg-key/register-code:
// an admin mints a registration code for the user (the portal has
// the self-service twin below).
func (s *Server) issueWGRegCodeHandler(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	code, row, err := s.mintWGRegCode(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	s.auditCtx(c, "user.wg_reg_code_issue", u.Username, "自研客户端登记码（10 分钟有效、一次作废）")
	c.JSON(http.StatusOK, gin.H{"code": code, "expiresAt": row.ExpiresAt})
}

// portalWGRegisterCode is POST /u/vpn/wg/register-code: the signed-in
// user mints their own registration code for the desktop client.
func (s *Server) portalWGRegisterCode(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := s.portalWGDeviceUser(c)
	if u == nil {
		return
	}
	code, row, err := s.mintWGRegCode(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	s.audit(s.portalActorFor(c, u), "user.wg_reg_code_issue", u.Username,
		"自研客户端登记码（10 分钟有效、一次作废）", clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"code": code, "expiresAt": row.ExpiresAt})
}

// validWGKeyMaterial reports whether s is a canonical WireGuard
// key text (standard base64 of exactly 32 bytes).
func validWGKeyMaterial(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(b) == 32 && base64.StdEncoding.EncodeToString(b) == s
}

// wgClientAuth authenticates a control-plane request by its device
// token and writes the refusal itself when it fails. On success it
// returns the token row, the owning user and the device's key row
// (any state — handlers decide what a revoked key means to them).
//
// Refusal shapes: an unknown token is a plain 401; a token revoked
// because its device key was revoked answers 403 device_revoked,
// which is the revocation marker the design (§5) promises the
// client on its next sync; a token revoked on its own (logout)
// answers 401.
func (s *Server) wgClientAuth(c *gin.Context) (*store.WGDeviceToken, *store.User, *store.UserWGKey) {
	auth := c.GetHeader("Authorization")
	plain := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	if plain == "" || plain == auth {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "device token required"})
		return nil, nil, nil
	}
	var tok store.WGDeviceToken
	if err := s.st.DB.Where("token_hash = ?", hashToken(plain)).First(&tok).Error; err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid device token"})
		return nil, nil, nil
	}
	key, err := s.wgKeyRow(tok.UserID, tok.DeviceID)
	if err != nil {
		serverError(c, err)
		return nil, nil, nil
	}
	if tok.RevokedAt != nil {
		if key != nil && key.RevokedAt != nil {
			c.JSON(http.StatusForbidden, gin.H{"error": "device_revoked", "code": "device_revoked"})
		} else {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "device token revoked"})
		}
		return nil, nil, nil
	}
	if key == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid device token"})
		return nil, nil, nil
	}
	if !s.wgClientLimit.Allow("dev:" + tok.ID) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate limited"})
		return nil, nil, nil
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", tok.UserID).Error; err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid device token"})
		return nil, nil, nil
	}
	// Throttled last-used touch: at most one write per 5 minutes
	// per token, so the report cadence does not hammer the table.
	now := time.Now().UTC()
	if tok.LastUsedAt == nil || now.Sub(*tok.LastUsedAt) > 5*time.Minute {
		s.st.DB.Model(&store.WGDeviceToken{}).Where("id = ?", tok.ID).Update("last_used_at", now)
	}
	return &tok, &u, key
}

// wgClientEnrollReq is the exchange payload shared by the
// registration-code and authorization-code endpoints: the client's
// self-generated key material plus display metadata. The client's
// private key is never seen here (design §4, D3).
type wgClientEnrollReq struct {
	Code         string `json:"code"`
	PublicKey    string `json:"publicKey"`
	PresharedKey string `json:"presharedKey"`
	DeviceName   string `json:"deviceName"`
	Platform     string `json:"platform"`
}

// bindWGClientEnrollReq parses and validates the shared exchange
// payload, writing the refusal itself on failure.
func (s *Server) bindWGClientEnrollReq(c *gin.Context) *wgClientEnrollReq {
	var req wgClientEnrollReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return nil
	}
	if !validWGKeyMaterial(req.PublicKey) || !validWGKeyMaterial(req.PresharedKey) {
		badRequest(c, fmt.Errorf("publicKey / presharedKey 不是合法的 WireGuard 密钥（base64 编码的 32 字节）"))
		return nil
	}
	req.DeviceName = strings.TrimSpace(req.DeviceName)
	if len([]rune(req.DeviceName)) > 128 {
		badRequest(c, fmt.Errorf("设备名过长（最多 128 个字符）"))
		return nil
	}
	req.Platform = strings.TrimSpace(req.Platform)
	if len([]rune(req.Platform)) > 64 {
		badRequest(c, fmt.Errorf("平台标识过长（最多 64 个字符）"))
		return nil
	}
	return &req
}

// wgClientCodeUser resolves a one-time code of the expected kind
// to its owning user. Every failure mode — unknown, spent,
// expired, wrong kind, bound-key mismatch, gone user — gets the
// single generic refusal, so the exchange endpoints are not an
// oracle for which codes exist.
func (s *Server) wgClientCodeUser(c *gin.Context, req *wgClientEnrollReq, kind, label string) (*store.WGRegCode, *store.User) {
	invalid := func() (*store.WGRegCode, *store.User) {
		badRequest(c, fmt.Errorf("%s无效或已过期", label))
		return nil, nil
	}
	var codeRow store.WGRegCode
	if err := s.st.DB.Where("code_hash = ?", hashToken(normalizeWGRegCode(req.Code))).
		First(&codeRow).Error; err != nil {
		return invalid()
	}
	if wgCodeKindOf(&codeRow) != kind || codeRow.UsedAt != nil ||
		!time.Now().UTC().Before(codeRow.ExpiresAt) {
		return invalid()
	}
	// An authorization code is pinned to the public key the user
	// approved on the authorization page: presenting a different
	// key is indistinguishable from a stolen code, and fails the
	// same generic way (the code itself is NOT spent by the try).
	if codeRow.BindPubHash != "" && hashToken(req.PublicKey) != codeRow.BindPubHash {
		return invalid()
	}
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", codeRow.UserID).Error; err != nil {
		return invalid()
	}
	return &codeRow, &u
}

// spendWGCode atomically marks a one-time code used; false means
// the spend was lost (already spent, or a storage error) and the
// enrolment must abort — a code that lost the race is spent
// either way, and the user mints a fresh one.
func (s *Server) spendWGCode(codeRow *store.WGRegCode) bool {
	res := s.st.DB.Model(&store.WGRegCode{}).
		Where("id = ? AND used_at IS NULL", codeRow.ID).Update("used_at", time.Now().UTC())
	return res.Error == nil && res.RowsAffected == 1
}

// enrollWGClientDevice is the shared tail of both code exchanges:
// duplicate-key refusal, device-id allocation, the device cap, the
// atomic code spend (spend runs at exactly the point the code is
// consumed — before anything is created), the key row + device
// token creation, audit and the response. Registration codes and
// authorization codes land in the same rows with the same
// semantics; via only records the path on the token row.
func (s *Server) enrollWGClientDevice(c *gin.Context, u *store.User, req *wgClientEnrollReq, via, invalidMsg, detailPrefix string, spend func() bool) {
	// A public key identifies a live device across the whole
	// panel: a second live registration of the same key would make
	// peer attribution ambiguous, so it is refused (a revoked
	// row's key may be re-registered as a new device).
	var dup int64
	if err := s.st.DB.Model(&store.UserWGKey{}).
		Where("pub_key = ? AND revoked_at IS NULL", req.PublicKey).Count(&dup).Error; err != nil {
		serverError(c, err)
		return
	}
	if dup > 0 {
		badRequest(c, fmt.Errorf("该公钥已登记为其他有效设备"))
		return
	}
	deviceID, err := s.newWGDeviceID(u.ID)
	if err != nil {
		serverError(c, err)
		return
	}
	if err := s.checkDeviceCapForNew(u.ID, deviceID); err != nil {
		badRequest(c, err)
		return
	}
	if !spend() {
		badRequest(c, fmt.Errorf("%s", invalidMsg))
		return
	}
	now := time.Now().UTC()
	keyRow := &store.UserWGKey{
		UserID: u.ID, DeviceID: deviceID, DeviceName: req.DeviceName,
		PubKey: req.PublicKey, PskEnc: s.st.Box.Seal(req.PresharedKey),
		KeySource: wgKeySourceClient, CreatedAt: now,
	}
	var plain string
	err = s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(keyRow).Error; err != nil {
			return err
		}
		var terr error
		plain, _, terr = s.mintWGDeviceTokenTx(tx, u.ID, deviceID, via)
		return terr
	})
	if err != nil {
		serverError(c, err)
		return
	}
	detail := detailPrefix + "，设备 " + deviceID + "，公钥指纹 " + wgShortFingerprint(req.PublicKey)
	if req.Platform != "" {
		detail += "，平台 " + req.Platform
	}
	s.audit("wg-client", "user.wg_client_register", u.Username, detail, clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{
		"deviceToken": plain, "userId": u.ID, "username": u.Username,
		"deviceId": deviceID, "publicKey": req.PublicKey,
		"fingerprint": wgPubFingerprint(req.PublicKey),
	})
}

// wgClientRegister is POST /wg-client/register (public; the code
// is the credential): exchange a registration code + the client's
// self-generated public key and PSK for a device token.
func (s *Server) wgClientRegister(c *gin.Context) {
	if !s.wgRegLimit.Allow("ip:" + clientIP(c.Request)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate limited"})
		return
	}
	req := s.bindWGClientEnrollReq(c)
	if req == nil {
		return
	}
	codeRow, u := s.wgClientCodeUser(c, req, wgCodeKindReg, "登记码")
	if u == nil {
		return
	}
	s.enrollWGClientDevice(c, u, req, wgCodeKindReg, "登记码无效或已过期", "自研客户端登记",
		func() bool { return s.spendWGCode(codeRow) })
}

// wgClientAuthExchange is POST /wg-client/auth-exchange (public;
// the code is the credential): the browser authorization flow's
// exchange (design remote-desktop §4). The authorization code was
// issued to the signed-in user on the authorization page, so the
// device lands on that user's account; everything else — response
// shape, key row, token, cap, audit — is the registration
// pipeline, with the token row recording the auth_code path.
func (s *Server) wgClientAuthExchange(c *gin.Context) {
	if !s.wgRegLimit.Allow("ip:" + clientIP(c.Request)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate limited"})
		return
	}
	req := s.bindWGClientEnrollReq(c)
	if req == nil {
		return
	}
	codeRow, u := s.wgClientCodeUser(c, req, wgCodeKindAuth, "授权码")
	if u == nil {
		return
	}
	s.enrollWGClientDevice(c, u, req, wgCodeKindAuth, "授权码无效或已过期", "自研客户端登记（浏览器授权流）",
		func() bool { return s.spendWGCode(codeRow) })
}

// mintWGDeviceTokenTx creates a device token row for (user,
// device) inside a transaction and returns the plaintext exactly
// once; only its hash is stored. via is the issuance path
// (wgCodeKindReg / wgCodeKindAuth), kept as audit metadata.
func (s *Server) mintWGDeviceTokenTx(tx *gorm.DB, userID, deviceID, via string) (string, *store.WGDeviceToken, error) {
	plain := "wgdt_" + pki.Token(32)
	row := &store.WGDeviceToken{
		ID: store.NewID(), TokenHash: hashToken(plain),
		UserID: userID, DeviceID: deviceID, IssuedVia: via,
		CreatedAt: time.Now().UTC(),
	}
	if err := tx.Create(row).Error; err != nil {
		return "", nil, err
	}
	return plain, row, nil
}

// --- Control-plane data endpoints ----------------------------------

// wgEntitledInbound resolves one WireGuard inbound and the user's
// entitlement to it for the control plane: any failure (unknown,
// non-WG, disabled, unentitled) returns nil — callers answer with
// an empty set rather than an error, so the API leaks no map of
// what exists (design §5, D5).
func (s *Server) wgEntitledInbound(u *store.User, inboundID string) *store.Inbound {
	var row store.Inbound
	if err := s.st.DB.First(&row, "id = ?", inboundID).Error; err != nil {
		return nil
	}
	if row.Core != model.CoreWireGuard || !row.Enabled {
		return nil
	}
	byInbound, err := s.inboundUsers([]string{row.ID})
	if err != nil {
		return nil
	}
	for _, entitled := range byInbound[row.ID] {
		if entitled.ID == u.ID {
			return &row
		}
	}
	return nil
}

// wgHubView is the hub (server) block of a control-plane response:
// everything a client needs to build its hub peer entry.
func (s *Server) wgHubView(in *store.Inbound) gin.H {
	m := s.toModelInbound(in)
	var node store.Node
	_ = s.st.DB.First(&node, "id = ?", in.NodeID).Error
	return gin.H{
		"serverPublicKey": m.Protocol.WGServerPublicKey,
		"host":            nodeHost(&node),
		"port":            m.Port,
		"pool":            m.Protocol.VPNPoolV4,
		"mtu":             m.Protocol.EffectiveWGMTU(),
		"dns":             m.Protocol.VPNDNS,
		"routes":          m.Protocol.WGRoutes,
		"fullTunnel":      m.Protocol.WGFullTunnel,
		"clientToClient":  m.Protocol.WGClientToClient,
		"allowDirect":     m.Protocol.WGAllowDirect,
	}
}

// wgClientInbounds is GET /wg-client/inbounds: every WireGuard
// inbound the device's user is entitled to, with the hub block and
// the device's own pinned address (allocated on first sight, the
// same read-allocates pattern as config rendering and spec
// building).
func (s *Server) wgClientInbounds(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		c.JSON(http.StatusOK, gin.H{"revoked": true, "inbounds": []gin.H{}})
		return
	}
	var ins []store.Inbound
	if err := s.st.DB.Where("enabled = ? AND core = ?", true, model.CoreWireGuard).
		Order("port").Find(&ins).Error; err != nil {
		serverError(c, err)
		return
	}
	ids := make([]string, len(ins))
	for i := range ins {
		ids[i] = ins[i].ID
	}
	byInbound, err := s.inboundUsers(ids)
	if err != nil {
		serverError(c, err)
		return
	}
	out := make([]gin.H, 0, len(ins))
	for i := range ins {
		in := &ins[i]
		mine := false
		for _, x := range byInbound[in.ID] {
			if x.ID == u.ID {
				mine = true
				break
			}
		}
		if !mine {
			continue
		}
		addr, err := s.wgStaticIPFor(u.ID, key.DeviceID, in.ID, in.Protocol.V.VPNPoolV4)
		if err != nil {
			serverError(c, err)
			return
		}
		var row store.WGStaticIP
		_ = s.st.DB.First(&row, "user_id = ? AND device_id = ? AND inbound_id = ?",
			u.ID, key.DeviceID, in.ID).Error
		out = append(out, gin.H{
			"inboundId": in.ID, "tag": in.Tag,
			"hub": s.wgHubView(in),
			"self": gin.H{
				"address": addr, "subnets": wgSubnetList(row),
				"publicKey": key.PubKey, "deviceName": key.DeviceName,
			},
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"revoked": false, "userId": u.ID, "deviceId": key.DeviceID,
		"inbounds": out,
	})
}

// wgClientReportEndpoints is POST /wg-client/endpoints: the
// client's periodic (~30s) endpoint report, which doubles as its
// control-plane heartbeat. The report is stored per inbound with
// the server clock; a report for an inbound the device cannot use
// gets the same 404 as an unknown one.
func (s *Server) wgClientReportEndpoints(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "device_revoked", "code": "device_revoked"})
		return
	}
	var req struct {
		InboundID  string `json:"inboundId"`
		NATType    string `json:"natType"`
		Candidates []struct {
			Host string `json:"host"`
			Port int    `json:"port"`
			Kind string `json:"kind"`
		} `json:"candidates"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	in := s.wgEntitledInbound(u, req.InboundID)
	if in == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "inbound not found"})
		return
	}
	if len(req.Candidates) > 8 {
		badRequest(c, fmt.Errorf("候选端点过多（最多 8 个）"))
		return
	}
	cands := make([]wgEndpointCandidate, 0, len(req.Candidates))
	for _, cand := range req.Candidates {
		ip := net.ParseIP(strings.TrimSpace(cand.Host))
		if ip == nil || cand.Port < 1 || cand.Port > 65535 {
			badRequest(c, fmt.Errorf("端点候选 %q:%d 不合法", cand.Host, cand.Port))
			return
		}
		kind := "public"
		if cand.Kind == "lan" {
			kind = "lan"
		}
		cands = append(cands, wgEndpointCandidate{Host: ip.String(), Port: cand.Port, Kind: kind})
	}
	nat := req.NATType
	if nat != "cone" && nat != "symmetric" {
		nat = "unknown"
	}
	s.wgEndpoints().Report(in.ID, u.ID, key.DeviceID, wgEndpointReport{
		Candidates: cands, NATType: nat, UpdatedAt: time.Now(),
	})
	c.JSON(http.StatusOK, gin.H{"ok": true, "ttlSeconds": int(wgEndpointTTL / time.Second)})
}

// wgPairPSK returns the pairwise preshared key for the direct link
// between two devices on one inbound, brokering (and persisting)
// it on first use. The pair is keyed by device identity, not by
// public key, so a client-side key rotation keeps the pair key.
// The value is only ever handed to the two parties of the pair.
func (s *Server) wgPairPSK(inboundID, aUID, aDev, bUID, bDev string) (string, error) {
	loU, loD, hiU, hiD := aUID, aDev, bUID, bDev
	if hiU < loU || (hiU == loU && hiD < loD) {
		loU, loD, hiU, hiD = hiU, hiD, loU, loD
	}
	var row store.WGPeerPSK
	err := s.st.DB.Where("inbound_id = ? AND lo_user_id = ? AND lo_device_id = ? AND hi_user_id = ? AND hi_device_id = ?",
		inboundID, loU, loD, hiU, hiD).First(&row).Error
	if err == nil {
		return s.st.Box.Open(row.PskEnc)
	}
	if err != gorm.ErrRecordNotFound {
		return "", err
	}
	psk, err := wgPresharedKey()
	if err != nil {
		return "", err
	}
	row = store.WGPeerPSK{
		InboundID: inboundID, LoUserID: loU, LoDeviceID: loD,
		HiUserID: hiU, HiDeviceID: hiD,
		PskEnc: s.st.Box.Seal(psk), CreatedAt: time.Now(),
	}
	if err := s.st.DB.Create(&row).Error; err != nil {
		// Lost a race: whoever won owns the pair key; re-read it.
		if err2 := s.st.DB.Where("inbound_id = ? AND lo_user_id = ? AND lo_device_id = ? AND hi_user_id = ? AND hi_device_id = ?",
			inboundID, loU, loD, hiU, hiD).First(&row).Error; err2 == nil {
			return s.st.Box.Open(row.PskEnc)
		}
		return "", err
	}
	return psk, nil
}

// wgSyncSnapshot builds the full peer-sync payload for one device
// on one inbound plus the version stamp over it. The distribution
// scope is exactly the data-plane authorisation scope (design §5,
// D5): the peer set is the devices the hub would let this device
// reach — gated by the inbound's client-to-client switch — and
// endpoint candidates plus pairwise PSKs ride along only while
// the inbound allows direct connections (design §8). Anything
// outside that scope is an empty set, never an error with clues.
func (s *Server) wgSyncSnapshot(u *store.User, key *store.UserWGKey, in *store.Inbound) (gin.H, string, error) {
	m := s.toModelInbound(in)
	selfAddr, err := s.wgStaticIPFor(u.ID, key.DeviceID, in.ID, m.Protocol.VPNPoolV4)
	if err != nil {
		return nil, "", err
	}
	var selfRow store.WGStaticIP
	_ = s.st.DB.First(&selfRow, "user_id = ? AND device_id = ? AND inbound_id = ?",
		u.ID, key.DeviceID, in.ID).Error

	peers := make([]gin.H, 0)
	var versionParts []string
	if m.Protocol.WGClientToClient {
		byInbound, err := s.inboundUsers([]string{in.ID})
		if err != nil {
			return nil, "", err
		}
		type peerEnt struct {
			user store.User
			key  store.UserWGKey
		}
		var ents []peerEnt
		for _, pu := range byInbound[in.ID] {
			keys, err := s.activeWGKeys(pu.ID)
			if err != nil {
				return nil, "", err
			}
			for _, k := range keys {
				if pu.ID == u.ID && k.DeviceID == key.DeviceID {
					continue // never sync a device to itself
				}
				ents = append(ents, peerEnt{user: pu, key: k})
			}
		}
		sort.Slice(ents, func(i, j int) bool { return ents[i].key.PubKey < ents[j].key.PubKey })
		for _, e := range ents {
			addr, err := s.wgStaticIPFor(e.user.ID, e.key.DeviceID, in.ID, m.Protocol.VPNPoolV4)
			if err != nil {
				return nil, "", err
			}
			var row store.WGStaticIP
			_ = s.st.DB.First(&row, "user_id = ? AND device_id = ? AND inbound_id = ?",
				e.user.ID, e.key.DeviceID, in.ID).Error
			subnets := wgSubnetList(row)
			pv := gin.H{
				"userId": e.user.ID, "username": e.user.Username,
				"deviceId": e.key.DeviceID, "deviceName": e.key.DeviceName,
				"publicKey": e.key.PubKey, "keySource": wgKeySourceOf(&e.key),
				"address": addr, "subnets": subnets,
			}
			epPart := ""
			if m.Protocol.WGAllowDirect {
				if rep, fresh := s.wgEndpoints().Get(in.ID, e.user.ID, e.key.DeviceID); fresh {
					cands := make([]gin.H, 0, len(rep.Candidates))
					for _, cand := range rep.Candidates {
						cands = append(cands, gin.H{"host": cand.Host, "port": cand.Port, "kind": cand.Kind})
					}
					pv["endpoints"] = cands
					pv["natType"] = rep.NATType
					pv["endpointAgeSeconds"] = int(time.Since(rep.UpdatedAt) / time.Second)
					epPart = rep.UpdatedAt.Format(time.RFC3339Nano)
				}
				// Pairwise PSKs exist only between two self-built
				// clients: an official-client device has no peer
				// entry for anyone but the hub, so there is no
				// direct link to key.
				if wgKeySourceOf(&e.key) == wgKeySourceClient {
					psk, err := s.wgPairPSK(in.ID, u.ID, key.DeviceID, e.user.ID, e.key.DeviceID)
					if err != nil {
						return nil, "", err
					}
					pv["presharedKey"] = psk
					epPart += "|psk"
				}
			}
			versionParts = append(versionParts, e.key.PubKey+"@"+addr+"@"+strings.Join(subnets, ",")+"@"+epPart)
			peers = append(peers, pv)
		}
	}
	versionParts = append([]string{
		in.ID, strconv.FormatBool(m.Protocol.WGAllowDirect),
		strconv.FormatBool(m.Protocol.WGClientToClient), selfAddr,
	}, versionParts...)
	version := hashToken(strings.Join(versionParts, "|"))
	payload := gin.H{
		"inboundId": in.ID, "tag": in.Tag, "revoked": false,
		"allowDirect": m.Protocol.WGAllowDirect,
		"hub":         s.wgHubView(in),
		"self": gin.H{
			"address": selfAddr, "subnets": wgSubnetList(selfRow),
			"publicKey": key.PubKey, "deviceName": key.DeviceName,
		},
		"peers":   peers,
		"version": version,
	}
	return payload, version, nil
}

// wgClientPeers is GET /wg-client/peers?inboundId=&since=&wait=:
// peer sync with long-poll semantics. The client passes the last
// version it saw; when nothing changed and wait > 0 the request
// holds (up to 25s) until the visible set changes — a revocation
// or a fresh endpoint report both count — then answers with the
// new snapshot, or with changed=false at the deadline.
func (s *Server) wgClientPeers(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	inboundID := c.Query("inboundId")
	if key.RevokedAt != nil {
		c.JSON(http.StatusOK, gin.H{"inboundId": inboundID, "revoked": true, "peers": []gin.H{}})
		return
	}
	in := s.wgEntitledInbound(u, inboundID)
	if in == nil {
		// Unknown / unentitled: an empty set, no clues (D5).
		c.JSON(http.StatusOK, gin.H{"inboundId": inboundID, "revoked": false, "peers": []gin.H{}})
		return
	}
	since := c.Query("since")
	wait, _ := strconv.Atoi(c.Query("wait"))
	if wait < 0 {
		wait = 0
	}
	if wait > 25 {
		wait = 25
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		payload, version, err := s.wgSyncSnapshot(u, key, in)
		if err != nil {
			serverError(c, err)
			return
		}
		changed := version != since
		if !changed && wait > 0 && time.Now().Before(deadline) {
			select {
			case <-c.Request.Context().Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		payload["changed"] = changed
		c.JSON(http.StatusOK, payload)
		return
	}
}

// wgClientReregister is POST /wg-client/reregister: the self-built
// device rotates its keypair locally and registers the new public
// key (design §4). The row is updated in place — same DeviceID,
// same pinned addresses; the old public key stops being valid the
// moment this succeeds. The device token survives (it is the
// device's identity credential, independent of the WG keypair).
func (s *Server) wgClientReregister(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "device_revoked", "code": "device_revoked"})
		return
	}
	var req struct {
		PublicKey    string `json:"publicKey"`
		PresharedKey string `json:"presharedKey"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	if !validWGKeyMaterial(req.PublicKey) || !validWGKeyMaterial(req.PresharedKey) {
		badRequest(c, fmt.Errorf("publicKey / presharedKey 不是合法的 WireGuard 密钥（base64 编码的 32 字节）"))
		return
	}
	if req.PublicKey != key.PubKey {
		var dup int64
		if err := s.st.DB.Model(&store.UserWGKey{}).
			Where("pub_key = ? AND revoked_at IS NULL", req.PublicKey).Count(&dup).Error; err != nil {
			serverError(c, err)
			return
		}
		if dup > 0 {
			badRequest(c, fmt.Errorf("该公钥已登记为其他有效设备"))
			return
		}
	}
	res := s.st.DB.Model(&store.UserWGKey{}).
		Where("user_id = ? AND device_id = ?", u.ID, key.DeviceID).
		Updates(map[string]any{
			"pub_key": req.PublicKey, "psk_enc": s.st.Box.Seal(req.PresharedKey),
			"created_at": time.Now(),
		})
	if res.Error != nil {
		serverError(c, res.Error)
		return
	}
	s.audit("wg-client", "user.wg_client_reregister", u.Username,
		"自研客户端重登记，设备 "+key.DeviceID+"，新公钥指纹 "+wgShortFingerprint(req.PublicKey), clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true, "fingerprint": wgPubFingerprint(req.PublicKey)})
}

// wgClientSubscription is GET /wg-client/subscription: the proxy
// module's configuration pull over the device token (design
// polaris-client-plan §5). It renders the device owner's own
// subscription through the panel's existing sing-box exit
// (serveNodes with the format pinned), so the subscription-userinfo
// header and the node pipeline are exactly the /sub ones — what
// changes is only the credential: a revoked device loses proxy
// access with the same token that loses the mesh, instead of a
// bearer URL that would outlive it. The /sub link path stays for
// external clients. No entitlement is a machine-readable refusal,
// not the link path's placeholder node: the client must be able
// to tell "no subscription" apart from a configuration.
// dropSnellForClient removes snell nodes for the wg-client
// subscription exit (see wgClientSubscription).
func dropSnellForClient(nodes []sub.Node) ([]sub.Node, int) {
	kept := nodes[:0]
	dropped := 0
	for _, n := range nodes {
		if string(n.Protocol) == "snell" {
			dropped++
			continue
		}
		kept = append(kept, n)
	}
	return kept, dropped
}

func (s *Server) wgClientSubscription(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "device_revoked", "code": "device_revoked"})
		return
	}
	if !s.servedUser(u) {
		c.JSON(http.StatusForbidden, gin.H{"error": "no active subscription", "code": "no_subscription"})
		return
	}
	nodes, err := s.subNodesFor(u, s.subCarrier(c.Request, u), s.subRegion(c.Request, u))
	if err != nil {
		serverError(c, err)
		return
	}
	// The same post-processing as serveUserSubscription: the
	// optional operator chain, then plan view groups.
	if s.st.GetSetting("sub_apply_ops_users", "false") == "true" {
		if out, err := sub.ApplyChain(nodes, s.globalOperators()); err == nil {
			nodes = out
		}
	}
	if out, err := s.applyPlanViewGroups(u, nodes); err == nil {
		nodes = out
	} else {
		s.log.Warn("view group pipeline failed, serving unprocessed nodes", "err", err)
	}
	// The unified client runs stock sing-box, which has no Snell
	// outbound: a single snell node in the rendered config makes
	// sing-box refuse to start, taking every other node down with
	// it. Drop snell nodes on this exit only — the generic /sub
	// sing-box rendering keeps them for clients that support it.
	var dropped int
	nodes, dropped = dropSnellForClient(nodes)
	if dropped > 0 {
		s.log.Info("wg-client subscription: dropped snell nodes (unsupported by stock sing-box)", "user", u.Username, "dropped", dropped)
	}
	if len(nodes) == 0 {
		c.JSON(http.StatusForbidden, gin.H{"error": "no nodes available", "code": "no_nodes"})
		return
	}
	info := sub.Info{Title: s.st.GetSetting("site_title", "Polaris"), Username: u.Username,
		Upload: u.UsedUp, Download: u.UsedDown, Total: u.TrafficLimit,
		Expire: u.ExpireAt, URL: s.subURL(u.SubToken)}
	// The device-token exit is sing-box only: pin the format the
	// renderer would otherwise sniff from the query / UA.
	q := c.Request.URL.Query()
	q.Set("format", "singbox")
	c.Request.URL.RawQuery = q.Encode()
	s.serveNodes(c, nodes, info, nil, s.converterFor(nil), s.renderOptsFor(nil), "/sub/"+u.SubToken, u)
}

// wgClientMe is GET /wg-client/me: the account summary the client
// renders for its signed-in user — identity, account expiry, the
// current plan (traffic used / limit / expiry / speed note) and
// the entitlements the client gates features on. The plan block is
// assembled exactly like the portal dashboard's (the same sub.Info
// fields through pageExtras), so the client and the user center
// never disagree about what a plan says. A user with no plan gets
// the zero block: the client reads "no plan" from name == "".
func (s *Server) wgClientMe(c *gin.Context) {
	_, u, key := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if key.RevokedAt != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "device_revoked", "code": "device_revoked"})
		return
	}
	now := time.Now().UTC()
	unixOr0 := func(t *time.Time) int64 {
		if t == nil {
			return 0
		}
		return t.Unix()
	}
	info := sub.Info{Username: u.Username, Upload: u.UsedUp, Download: u.UsedDown,
		Total: u.TrafficLimit, Expire: u.ExpireAt, URL: s.subURL(u.SubToken)}
	s.pageExtras(&info, u, nil)
	// The user's own counters ride along even without a plan group:
	// an account whose limits were granted directly (or whose plan
	// comes from a bound subscription) still has usage, a traffic
	// limit and an expiry, and the portal info page shows them — the
	// client must not zero them just because PlanName is empty.
	plan := gin.H{
		"name": info.PlanName, "next": info.PlanNext, "status": info.Status,
		"speedNote":   info.SpeedNote,
		"uploadBytes": info.Upload, "downloadBytes": info.Download,
		"totalBytes": info.Total, "expiresAt": unixOr0(info.Expire),
	}
	rdAllowed := userRDAllowed(u, now)
	maxSessions := 0
	if rdAllowed {
		maxSessions = rdMaxSessions(u)
	}
	c.JSON(http.StatusOK, gin.H{
		"userId": u.ID, "username": u.Username,
		"accountExpiresAt": unixOr0(u.ExpireAt),
		"plan":             plan,
		"entitlements": gin.H{
			"remoteDesktop":            rdAllowed,
			"remoteDesktopMaxSessions": maxSessions,
		},
		"serverTime": now.Unix(),
	})
}

// wgClientLogout is POST /wg-client/logout: logging out retires
// the device — its key is revoked (tokens and pinned addresses go
// with it) so it stops occupying a device-cap slot. Keeping the
// key live meant every login/logout cycle minted a new device
// that counted forever, until the cap blocked fresh logins.
func (s *Server) wgClientLogout(c *gin.Context) {
	tok, u, _ := s.wgClientAuth(c)
	if u == nil {
		return
	}
	if _, err := s.revokeWGKeyAndRelease(u.ID, tok.DeviceID); err != nil {
		// No live key (already retired): still revoke the token.
		now := time.Now().UTC()
		if err := s.st.DB.Model(&store.WGDeviceToken{}).
			Where("id = ? AND revoked_at IS NULL", tok.ID).Update("revoked_at", now).Error; err != nil {
			serverError(c, err)
			return
		}
	}
	s.audit("wg-client", "user.wg_client_logout", u.Username,
		"自研客户端登出，设备 "+tok.DeviceID, clientIP(c.Request))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
