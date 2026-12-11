package panel

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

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

// gameCredential derives the Hysteria2 password of u's game shadow
// identity (design D3): an HMAC of the user id and the credential
// version under the panel secret, truncated. Nothing is stored — the
// version on the user row is the whole state, and bumping it rotates
// the password everywhere at once.
func gameCredential(secret, userID string, version int64) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(userID + ":game:" + strconv.FormatInt(version, 10)))
	return hex.EncodeToString(m.Sum(nil)[:16])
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
