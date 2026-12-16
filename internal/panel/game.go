package panel

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Game acceleration (design docs/design/game-acceleration.md), batch 1:
// the entitlement side — validation, the independent reset judgment,
// direct grants, the game token / credential version, and the master
// switch. Spec delivery (batch 2), the portal page (batch 3) and the
// two metering lines (batches 4/5) build on these pieces.

// gameAccelEnabled is the master switch for the whole game acceleration
// service (admin settings). Default off: the feature ships dark and an
// admin turns it on once nodes and plans are ready. While off, later
// batches hide the portal section and stop serving game identities.
func (s *Server) gameAccelEnabled() bool {
	return s.st.GetSetting("game_accel_enabled", "false") == "true"
}

// validGameEntitlement checks a game entitlement's own consistency. The
// quota semantics are D4's, deliberately unlike the account's: in the
// active billing mode a zero quota means "no quota", not "unlimited" —
// unlimited is GameUnlimited's job — so a mode with neither is a plan
// that could never serve and is rejected here instead of at runtime.
func validGameEntitlement(e *store.GameEntitlement) error {
	switch e.GameBillingMode {
	case "", "time", "traffic":
	default:
		return fmt.Errorf("未知的游戏计费模式 %q", e.GameBillingMode)
	}
	switch {
	case e.GameDevices < 0:
		return errors.New("游戏设备数不能为负")
	case e.GameTraffic < 0 || e.GameTimeLimitSec < 0:
		return errors.New("游戏流量和时长额度不能为负")
	case e.GameBillingMode == "traffic" && !e.GameUnlimited && e.GameTraffic == 0:
		return errors.New("流量模式需要填写流量额度，或勾选不限量")
	case e.GameBillingMode == "time" && !e.GameUnlimited && e.GameTimeLimitSec == 0:
		return errors.New("计时模式需要填写时长额度，或勾选不限量")
	}
	for _, k := range e.GameServices.V {
		if k == "" {
			return errors.New("游戏 / 区服键不能为空")
		}
	}
	return nil
}

// gameExhausted reports whether u's game entitlement has run out on its
// own terms: its own expiry passed, the traffic pool used up (or the
// fold's capped marker set), or the time pool used up. It deliberately
// never looks at the account's traffic or status — that independence
// is the D4 reset judgment's whole point.
func gameExhausted(u *store.User, now time.Time) bool {
	if u.GameBillingMode == "" {
		return false
	}
	if u.GameExpireAt != nil && now.After(*u.GameExpireAt) {
		return true
	}
	if u.GameUnlimited {
		return false
	}
	switch u.GameBillingMode {
	case "traffic":
		return u.GameCapped || (u.GameTraffic > 0 && u.GameUsed >= u.GameTraffic)
	case "time":
		return u.GameTimeLimitSec > 0 && u.GameTimeUsedSec >= u.GameTimeLimitSec
	}
	return false
}

// gameResetOnApply decides whether applying a plan restarts u's game
// period (D4's independent reset judgment, plan-application side):
// anything but a renewal of the plan the user is already on starts a
// fresh game period; a renewal restarts it only when the game
// entitlement itself ran out — an active account with traffic to spare
// must still get its exhausted game quota back on renewal.
func gameResetOnApply(u *store.User, renewSamePlan bool, now time.Time) bool {
	return !renewSamePlan || gameExhausted(u, now)
}

// clearGameUsage zeroes the game counters and markers on u in memory;
// callers persist the same columns.
func clearGameUsage(u *store.User, now time.Time) {
	u.GameUsed, u.GameTimeUsedSec, u.GameCapped, u.GameExhaustedAt, u.GameLastResetAt = 0, 0, false, nil, &now
}

// gameUsageCleared is the column form of clearGameUsage for map updates.
func gameUsageCleared(now time.Time) map[string]any {
	return map[string]any{"game_used": 0, "game_time_used_sec": 0, "game_capped": false,
		"game_exhausted_at": nil, "game_last_reset_at": now}
}

// --- direct grants ---

// userGameReq is the direct-grant game entitlement group of an
// updateUser request. A nil group leaves the entitlement untouched;
// inside the group a nil field keeps its current value, except
// ExpireAt: absent = unchanged, null = follow the account expiry, a
// value = set.
type userGameReq struct {
	BillingMode  *string     `json:"billingMode"`
	Devices      *int        `json:"devices"`
	Services     *[]string   `json:"services"`
	Traffic      *int64      `json:"traffic"`      // bytes per period (traffic mode)
	TimeLimitSec *int64      `json:"timeLimitSec"` // total seconds (time mode)
	Unlimited    *bool       `json:"unlimited"`
	ResetDay     *int        `json:"resetDay"` // 0 = follow the account cycle, 1–28 = own day
	ExpireAt     **time.Time `json:"expireAt"`
	Convert      bool        `json:"convert"` // take a plan-managed entitlement over as a direct grant
}

// applyGameGrant validates a direct grant and applies it to u in
// memory, returning an audit detail. A plan-managed entitlement
// (GameSource "plan") is read-only here: the admin must convert it
// first, which copies the current values into a grant detached from
// the plan. Granting no billing mode revokes: the source clears with
// the entitlement. Usage counters survive a grant (clearing them is
// the separate reset action), but stale exhaustion markers lift when
// the new terms are no longer exhausted.
func applyGameGrant(u *store.User, req *userGameReq) (string, error) {
	if u.GameSource == "plan" && !req.Convert {
		return "", errors.New("该用户的游戏权益由套餐管理，请先转为直授")
	}
	ent := u.GameEntitlement
	if req.BillingMode != nil {
		ent.GameBillingMode = *req.BillingMode
	}
	if req.Devices != nil {
		ent.GameDevices = *req.Devices
	}
	if req.Services != nil {
		ent.GameServices = store.NewJSON(slices.Clone(*req.Services))
	}
	if req.Traffic != nil {
		ent.GameTraffic = *req.Traffic
	}
	if req.TimeLimitSec != nil {
		ent.GameTimeLimitSec = *req.TimeLimitSec
	}
	if req.Unlimited != nil {
		ent.GameUnlimited = *req.Unlimited
	}
	if err := validGameEntitlement(&ent); err != nil {
		return "", err
	}
	resetDay := u.GameResetDay
	if req.ResetDay != nil {
		if *req.ResetDay < 0 || *req.ResetDay > 28 {
			return "", errors.New("游戏重置日应为 0（跟随账号周期）或 1–28")
		}
		resetDay = *req.ResetDay
	}
	prev := u.GameSource
	u.GameEntitlement = ent
	u.GameResetDay = resetDay
	if ent.GameBillingMode != "" && u.GameToken == "" {
		u.GameToken = pki.Token(32) // first grant issues the token; the caller's save persists it
	}
	if req.ExpireAt != nil {
		u.GameExpireAt = *req.ExpireAt
	}
	if ent.GameBillingMode == "" {
		u.GameSource = ""
	} else {
		u.GameSource = "grant"
	}
	// Judge the new terms on quota and expiry alone: the stale capped
	// marker is itself an exhaustion input and would pin it forever.
	probe := *u
	probe.GameCapped = false
	if !gameExhausted(&probe, time.Now()) {
		u.GameCapped, u.GameExhaustedAt = false, nil
	}
	detail := fmt.Sprintf("来源 %s → %s：模式 %s，流量 %d 字节，时长 %d 秒，不限量 %v，设备 %d，重置日 %d",
		orDefault(prev, "无"), orDefault(u.GameSource, "无"), orDefault(ent.GameBillingMode, "无"),
		ent.GameTraffic, ent.GameTimeLimitSec, ent.GameUnlimited, ent.GameDevices, resetDay)
	if u.GameExpireAt != nil {
		detail += "，游戏到期 " + u.GameExpireAt.Format("2006-01-02")
	}
	return detail, nil
}

// --- game token & credential version ---

// gameCredential derives the credential (the protocol password) of
// u's game shadow identity (design D3): an HMAC of the user id and
// the credential version under the panel secret, truncated. Nothing
// is stored — the version on the user row is the whole state, and
// bumping it rotates the credential everywhere at once. Protocols
// whose server identity is a UUID (TUIC) keep the user's UUID and
// authenticate with this value as their password half.
func gameCredential(secret, userID string, version int64) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(userID + ":game:" + strconv.FormatInt(version, 10)))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// gameSSSeed derives the game shadow's Shadowsocks seed (§11 batch
// 2). A user's SS key derives from their SSSeed, which rotates only
// with the main credentials — left as-is, a Shadowsocks game config
// would survive a game-token reset that is documented to kill it.
// The shadow therefore carries its own seed, derived from the same
// credential version as gameCredential (the share shadows set the
// precedent: an identity-scoped CredSSSeed), so both sides — spec
// delivery and the client config — derive the same SS key, and
// rotating the game credential rotates it too. The distinct context
// string keeps the seed material separate from the password's.
func gameSSSeed(secret, userID string, version int64) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(userID + ":game-ss:" + strconv.FormatInt(version, 10)))
	return hex.EncodeToString(m.Sum(nil))
}

// rotateGameCredential bumps u's game credential version and persists
// it inside tx. Resetting the game token and resetting the main
// credentials both call it (D3): the derived password changes, so game
// configs downloaded earlier stop authenticating.
func rotateGameCredential(tx *gorm.DB, u *store.User) error {
	u.GameCredentialVersion++
	return tx.Model(&store.User{}).Where("id = ?", u.ID).Update("game_credential_version", u.GameCredentialVersion).Error
}

// resetGameToken gives u a fresh game token and rotates the game
// credential, then marks its nodes dirty so the new user set is pushed
// (the game user set itself is assembled from batch 2 on; the dirty
// mark is the same one every credential change uses).
func (s *Server) resetGameToken(u *store.User) error {
	u.GameToken = pki.Token(32)
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&store.User{}).Where("id = ?", u.ID).Update("game_token", u.GameToken).Error; err != nil {
			return err
		}
		if err := rotateGameCredential(tx, u); err != nil {
			return err
		}
		return s.queueUserEvent(tx, "user.game_token_reset", u, nil)
	})
	if err != nil {
		return err
	}
	s.MarkDirty("game credentials reset", s.nodesForUsers(u.ID)...)
	s.wakeBusinessEvents()
	return nil
}

// ensureGameToken gives u a game token when it has none. The token
// is born on first need — a grant, a plan application, the first
// portal view — not only on reset: resetGameToken is the rotation
// path, and before this helper existed an entitled user who had
// never reset saw a config link with an empty token (a 404). First
// issuance rotates nothing and queues no event: no config was ever
// handed out under an empty token.
func (s *Server) ensureGameToken(u *store.User) error {
	if u.GameToken != "" {
		return nil
	}
	u.GameToken = pki.Token(32)
	return s.st.DB.Model(&store.User{}).Where("id = ?", u.ID).Update("game_token", u.GameToken).Error
}

// resetUserGameToken is POST /users/:id/reset-game-token: the game
// config link and every config already downloaded from it stop working
// at once; the subscription token and node credentials are untouched.
func (s *Server) resetUserGameToken(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	if err := s.resetGameToken(&u); err != nil {
		serverError(c, err)
		return
	}
	s.auditCtx(c, "user.reset_game_token", u.Username, "")
	c.JSON(http.StatusOK, gin.H{"gameToken": u.GameToken})
}

// --- batch 2: node role, spec delivery, service catalogue ---

// nodeGameRow reads a node's game role (nil when it has none).
func (s *Server) nodeGameRow(nodeID string) *store.NodeGame {
	var row store.NodeGame
	if err := s.st.DB.First(&row, "node_id = ?", nodeID).Error; err != nil {
		return nil
	}
	return &row
}

// gameCatalog returns the effective game / region directory: the
// built-in catalogue (model.GameServices) extended and overridden by
// the admin-maintained game_custom_services setting (same JSON shape,
// keyed replace). Entries failing validation are skipped on read —
// the settings write path (batch 6) validates strictly, this is the
// defensive side.
// removedBuiltinKeys reads the game_removed_builtins setting: the
// built-in keys the admin deleted from the settings page. A custom
// entry with the same key still applies — the tombstone only ever
// removes the built-in itself.
func (s *Server) removedBuiltinKeys() map[string]bool {
	out := map[string]bool{}
	raw := strings.TrimSpace(s.st.GetSetting("game_removed_builtins", ""))
	if raw == "" {
		return out
	}
	var keys []string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		s.log.Warn("game_removed_builtins setting is not valid JSON, ignoring", "err", err)
		return out
	}
	for _, k := range keys {
		out[k] = true
	}
	return out
}

func (s *Server) gameCatalog() []model.GameService {
	removed := s.removedBuiltinKeys()
	out := []model.GameService{}
	for _, svc := range model.GameServices {
		if !removed[svc.Key] {
			out = append(out, svc)
		}
	}
	raw := strings.TrimSpace(s.st.GetSetting("game_custom_services", ""))
	if raw == "" {
		return out
	}
	var custom []model.GameService
	if err := json.Unmarshal([]byte(raw), &custom); err != nil {
		s.log.Warn("game_custom_services setting is not valid JSON, ignoring", "err", err)
		return out
	}
	for _, svc := range custom {
		if err := model.ValidateGameService(svc); err != nil {
			s.log.Warn("skipping invalid custom game service", "key", svc.Key, "err", err)
			continue
		}
		replaced := false
		for i := range out {
			if out[i].Key == svc.Key {
				out[i] = svc
				replaced = true
				break
			}
		}
		if !replaced {
			out = append(out, svc)
		}
	}
	return out
}

// gameServiceByKey resolves a service key against the effective
// catalogue (built-ins + custom).
func (s *Server) gameServiceByKey(key string) (model.GameService, bool) {
	for _, svc := range s.gameCatalog() {
		if svc.Key == key {
			return svc, true
		}
	}
	return model.GameService{}, false
}

// gameCovers reports whether a node serving nodeServices can carry a
// user entitled to userServices. An empty list on either side means
// "unrestricted" (D3): the entitlement covers every service, the node
// serves the whole catalogue.
func gameCovers(userServices, nodeServices []string) bool {
	if len(userServices) == 0 || len(nodeServices) == 0 {
		return true
	}
	for _, k := range userServices {
		if contains(nodeServices, k) {
			return true
		}
	}
	return false
}

// gameUserServed is the entitlement side of D3's served judgment.
// Traffic mode is served on any game node. Time mode is served only
// where game sessions can actually be metered: the node whose agent
// has advertised game-time-v1 AND a game inbound protocol with a
// session source (batch 4, §11) — the panel is fail-closed: without
// session metering for that protocol, a time user's connections
// could never be billed, so the identity is never pushed there (D6).
// The account gate mirrors inboundUsers (not
// disabled / expired / banned, not a service account); the game side
// then judges the entitlement on its own terms via gameExhausted — an
// account that is "limited" on its main traffic keeps its game
// service, the pools are independent (D4).
func gameUserServed(u *store.User, node *store.Node, proto model.Protocol, now time.Time) bool {
	switch u.GameBillingMode {
	case "traffic":
	case "time":
		if node == nil || !contains(node.AgentFeatures.V, model.GameTimeFeature) ||
			!model.GameSessionProtocolSupported(proto) {
			return false
		}
	default:
		return false
	}
	if u.Status != "active" && u.Status != "limited" {
		return false
	}
	if u.BannedUntil != nil && u.BannedUntil.After(now) {
		return false
	}
	if u.ExpireAt != nil && now.After(*u.ExpireAt) {
		return false // entitlement expiry takes the earlier of the two (D3)
	}
	return !gameExhausted(u, now)
}

// gameSpecUsers assembles the game inbound's user set for one node
// (D3): shadow identities "<user>#game" with the derived credential,
// for every traffic-mode user whose entitlement is live and whose
// services the node covers. It returns at most one entry (a node has
// at most one game inbound in v1), keyed by inbound id; no entry means
// the inbound keeps its ordinary grant-based user set. The game
// inbound never carries share shadows — BuildSpec substitutes this set
// for the inbound's whole list.
func (s *Server) gameSpecUsers(node *store.Node, ins []store.Inbound) (map[string][]store.User, error) {
	out := map[string][]store.User{}
	if !s.gameAccelEnabled() {
		return out, nil
	}
	ng := s.nodeGameRow(node.ID)
	if ng == nil || !ng.Enabled || ng.Disabled || ng.InboundID == "" {
		return out, nil
	}
	var in *store.Inbound
	for i := range ins {
		if ins[i].ID == ng.InboundID {
			in = &ins[i]
			break
		}
	}
	if in == nil || !in.Enabled || !model.GameProtocolSupported(in.Protocol.V.Type) {
		return out, nil // stale role row: serve nobody rather than guess
	}
	var candidates []store.User
	if err := s.st.DB.Where("game_billing_mode <> '' AND is_service = ?", false).Find(&candidates).Error; err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for i := range candidates {
		u := &candidates[i]
		if !gameUserServed(u, node, in.Protocol.V.Type, now) || !gameCovers(u.GameServices.V, ng.Services.V) {
			continue
		}
		shadow := *u
		shadow.ID = shareIdentity(u.ID, "game")
		shadow.Password = gameCredential(s.cfg.SecretKey, u.ID, u.GameCredentialVersion)
		shadow.SSSeed = gameSSSeed(s.cfg.SecretKey, u.ID, u.GameCredentialVersion)
		out[ng.InboundID] = append(out[ng.InboundID], shadow)
	}
	return out, nil
}

// --- node game role API (GET/PUT /nodes/:id/game) ---

type gameServiceOption struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type nodeGameView struct {
	NodeID    string              `json:"nodeId"`
	Enabled   bool                `json:"enabled"`
	LineType  string              `json:"lineType"`
	InboundID string              `json:"inboundId"`
	Services  []string            `json:"services"`
	Disabled  bool                `json:"disabled"`
	Region    string              `json:"region"`
	Flag      string              `json:"flag"`
	Catalog   []gameServiceOption `json:"catalog"`
}

func (s *Server) gameViewFor(node *store.Node) nodeGameView {
	v := nodeGameView{NodeID: node.ID, Services: []string{}, Region: node.Region, Flag: node.Flag, Catalog: []gameServiceOption{}}
	if row := s.nodeGameRow(node.ID); row != nil {
		v.Enabled, v.LineType, v.InboundID, v.Disabled = row.Enabled, row.LineType, row.InboundID, row.Disabled
		if row.Services.V != nil {
			v.Services = row.Services.V
		}
	}
	for _, svc := range s.gameCatalog() {
		v.Catalog = append(v.Catalog, gameServiceOption{Key: svc.Key, Name: svc.Name})
	}
	return v
}

func (s *Server) getNodeGame(c *gin.Context) {
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, s.gameViewFor(&node))
}

type gameRoleReq struct {
	Enabled   *bool     `json:"enabled"`
	LineType  *string   `json:"lineType"`
	InboundID *string   `json:"inboundId"`
	Services  *[]string `json:"services"`
	Disabled  *bool     `json:"disabled"`
}

var gameLineTypes = []string{"iplc", "iepl", "ix", "bgp"}

// gameProtocolList renders model.GameProtocols for error messages,
// so the text admins see always matches the enforced set.
func gameProtocolList() string {
	names := make([]string, len(model.GameProtocols))
	for i, p := range model.GameProtocols {
		names[i] = string(p)
	}
	return strings.Join(names, " / ")
}

// putNodeGame saves a node's game role (D1). Marking a node as a game
// node is validated up front — the node must be online and InboundID
// must point at one of its own enabled game-protocol inbounds
// (model.GameProtocols, §11) — and fails
// loudly rather than silently degrading at spec time.
func (s *Server) putNodeGame(c *gin.Context) {
	nodeID := c.Param("id")
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", nodeID).Error; err != nil {
		dbError(c, err)
		return
	}
	var req gameRoleReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	next := store.NodeGame{NodeID: nodeID}
	if row := s.nodeGameRow(nodeID); row != nil {
		next = *row
	}
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.LineType != nil {
		next.LineType = *req.LineType
	}
	if req.InboundID != nil {
		next.InboundID = *req.InboundID
	}
	if req.Services != nil {
		next.Services = store.NewJSON(slices.Clone(*req.Services))
	}
	if req.Disabled != nil {
		next.Disabled = *req.Disabled
	}
	if next.LineType != "" && !contains(gameLineTypes, next.LineType) {
		badRequest(c, fmt.Errorf("未知线路类型 %q", next.LineType))
		return
	}
	for _, k := range next.Services.V {
		if _, ok := s.gameServiceByKey(k); !ok {
			badRequest(c, fmt.Errorf("未知游戏 / 区服键 %q", k))
			return
		}
	}
	if next.Enabled {
		if node.Status != "online" {
			badRequest(c, fmt.Errorf("节点不在线，不能标记为游戏节点"))
			return
		}
		var in store.Inbound
		if err := s.st.DB.First(&in, "id = ? AND node_id = ?", next.InboundID, nodeID).Error; err != nil {
			badRequest(c, fmt.Errorf("游戏入站不存在或不属于该节点"))
			return
		}
		if !in.Enabled || !model.GameProtocolSupported(in.Protocol.V.Type) {
			badRequest(c, fmt.Errorf("游戏入站必须是已启用的游戏加速协议入站（当前支持：%s）", gameProtocolList()))
			return
		}
		if in.Protocol.V.Type == model.ProtoShadowsocks && model.SS2022KeyLen(in.Protocol.V.Method) == 0 {
			badRequest(c, fmt.Errorf("Shadowsocks 游戏入站必须使用 2022 系列加密（多用户密钥的需要）"))
			return
		}
	}
	if err := s.st.DB.Save(&next).Error; err != nil {
		dbError(c, err)
		return
	}
	s.MarkDirty("game role updated", nodeID)
	s.auditCtx(c, "game.update", node.Name, fmt.Sprintf("enabled=%v line=%s inbound=%s services=%v disabled=%v",
		next.Enabled, next.LineType, next.InboundID, next.Services.V, next.Disabled))
	c.JSON(http.StatusOK, s.gameViewFor(&node))
}

// --- batch 6: custom directory maintenance, catalogue & usage APIs ---

// validateGameCustomServices checks the game_custom_services setting
// at save time and returns the normalized JSON to store. The custom
// directory is replaced whole on every save, so a bad entry fails the
// save outright instead of being silently dropped at read time (the
// gameCatalog read path stays defensive for rows written any other
// way).
func validateGameCustomServices(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	var list []model.GameService
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return "", fmt.Errorf("自定义游戏目录不是合法 JSON")
	}
	seen := map[string]bool{}
	for i := range list {
		svc := &list[i]
		if svc.ProcessNames == nil {
			svc.ProcessNames = []string{}
		}
		if svc.DomainSuffixes == nil {
			svc.DomainSuffixes = []string{}
		}
		if err := model.ValidateGameService(*svc); err != nil {
			return "", err
		}
		if seen[svc.Key] {
			return "", fmt.Errorf("游戏键 %q 重复", svc.Key)
		}
		seen[svc.Key] = true
	}
	if len(list) == 0 {
		return "", nil
	}
	b, err := json.Marshal(list)
	return string(b), err
}

// validateGameRemovedBuiltins normalizes the game_removed_builtins
// setting: a JSON array of built-in keys, deduplicated. Unknown keys
// are rejected — a tombstone for a key that is not (or no longer) a
// built-in would silently do nothing and confuse the editor.
func validateGameRemovedBuiltins(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	var keys []string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		return "", fmt.Errorf("已删除内置目录不是合法 JSON 数组")
	}
	builtin := map[string]bool{}
	for _, svc := range model.GameServices {
		builtin[svc.Key] = true
	}
	seen := map[string]bool{}
	out := []string{}
	for _, k := range keys {
		if !builtin[k] {
			return "", fmt.Errorf("游戏键 %q 不是内置条目，不能删除", k)
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return "", nil
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// customGameServices reads the stored custom directory in its saved
// form (invalid entries skipped, matching gameCatalog's read path).
func (s *Server) customGameServices() []model.GameService {
	out := []model.GameService{}
	raw := strings.TrimSpace(s.st.GetSetting("game_custom_services", ""))
	if raw == "" {
		return out
	}
	var list []model.GameService
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return out
	}
	for _, svc := range list {
		if err := model.ValidateGameService(svc); err == nil {
			out = append(out, svc)
		}
	}
	return out
}

// getGameCatalog is GET /game/catalog: the built-in directory
// (read-only reference for the settings page) and the admin-maintained
// custom entries, for the settings editor and the service pickers in
// the plan / user / node forms.
func (s *Server) getGameCatalog(c *gin.Context) {
	removed := []string{}
	for k := range s.removedBuiltinKeys() {
		removed = append(removed, k)
	}
	slices.Sort(removed)
	c.JSON(http.StatusOK, gin.H{"builtin": model.GameServices, "custom": s.customGameServices(), "removed": removed})
}

type gameTrafficDayView struct {
	store.GameTrafficDay
	NodeName string `json:"nodeName"`
}

type gameSessionView struct {
	store.GameSession
	NodeName string `json:"nodeName"`
}

// getUserGameUsage is GET /users/:id/game-usage: one user's game
// metering in both calibres — the last 30 days of the GameTrafficDay
// ledger (traffic mode) and the most recent GameSession rows (time
// mode) — next to the period counters the user row itself carries.
func (s *Server) getUserGameUsage(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	since := time.Now().AddDate(0, 0, -30).Format("2006-01-02")
	var days []store.GameTrafficDay
	s.st.DB.Where("user_id = ? AND day >= ?", u.ID, since).Order("day desc, node_id").Find(&days)
	var sessions []store.GameSession
	s.st.DB.Where("user_id = ?", u.ID).Order("started_at desc").Limit(20).Find(&sessions)
	var openSessions int64
	s.st.DB.Model(&store.GameSession{}).Where("user_id = ? AND state = ?", u.ID, "open").Count(&openSessions)
	names := map[string]string{}
	ids := map[string]bool{}
	for _, d := range days {
		ids[d.NodeID] = true
	}
	for _, r := range sessions {
		ids[r.NodeID] = true
	}
	if len(ids) > 0 {
		var nodes []store.Node
		s.st.DB.Select("id", "name").Where("id IN ?", slices.Collect(maps.Keys(ids))).Find(&nodes)
		for _, n := range nodes {
			names[n.ID] = n.Name
		}
	}
	dayViews := make([]gameTrafficDayView, 0, len(days))
	for _, d := range days {
		dayViews = append(dayViews, gameTrafficDayView{GameTrafficDay: d, NodeName: names[d.NodeID]})
	}
	sessionViews := make([]gameSessionView, 0, len(sessions))
	for _, r := range sessions {
		sessionViews = append(sessionViews, gameSessionView{GameSession: r, NodeName: names[r.NodeID]})
	}
	c.JSON(http.StatusOK, gin.H{
		"trafficDays": dayViews, "sessions": sessionViews, "openSessions": openSessions,
	})
}

// resetUserGameUsage is POST /users/:id/reset-game-usage: the admin
// clears the game counters (traffic and time pools alike) and the
// exhaustion markers, so service resumes on the next spec round.
func (s *Server) resetUserGameUsage(c *gin.Context) {
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	now := time.Now().UTC()
	if err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&store.User{}).Where("id = ?", u.ID).Updates(gameUsageCleared(now)).Error; err != nil {
			return err
		}
		return s.queueUserEvent(tx, "user.game_usage_reset", &u, nil)
	}); err != nil {
		dbError(c, err)
		return
	}
	s.MarkDirty("game usage reset", s.nodesForUsers(u.ID)...)
	s.auditCtx(c, "user.reset_game_usage", u.Username, "")
	s.wakeBusinessEvents()
	c.Status(http.StatusNoContent)
}
