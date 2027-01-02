package panel

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/cuijianzhuang/polaris/internal/store"
)

type fwdOwner struct {
	user string
	rate float64
}

// forwardOwners maps the traffic tags of self-service forwards in data
// ("fwd-<rule id>") to their owner and plan rate.
func (s *Server) forwardOwners(data map[string]map[string][2]int64) (map[string]fwdOwner, error) {
	var ids []string
	for _, users := range data {
		for uid := range users {
			if kind, tag, ok := strings.Cut(uid, ">>>"); ok && kind == "inbound" && strings.HasPrefix(tag, "fwd-") {
				ids = append(ids, strings.TrimPrefix(tag, "fwd-"))
			}
		}
	}
	out := map[string]fwdOwner{}
	if len(ids) == 0 {
		return out, nil
	}
	var rs []store.ForwardRule
	if err := s.st.DB.Select("id", "user_id").Where("id IN ? AND user_id <> ''", ids).Find(&rs).Error; err != nil {
		return nil, err
	}
	if len(rs) == 0 {
		return out, nil
	}
	uids := make([]string, 0, len(rs))
	for _, r := range rs {
		uids = append(uids, r.UserID)
	}
	var us []store.User
	if err := s.st.DB.Select("id", "fwd_rate").Where("id IN ?", uids).Find(&us).Error; err != nil {
		return nil, err
	}
	rates := map[string]float64{}
	for _, u := range us {
		rates[u.ID] = fwdRate(u.ForwardEntitlement)
	}
	for _, r := range rs {
		if rt, ok := rates[r.UserID]; ok {
			out["fwd-"+r.ID] = fwdOwner{user: r.UserID, rate: rt}
		}
	}
	return out, nil
}

// capForwards withholds the forwards of users who just used up their
// forwarding allowance.
func (s *Server) capForwards(charged map[string]int64) {
	ids := make([]string, 0, len(charged))
	for id := range charged {
		ids = append(ids, id)
	}
	var us []store.User
	s.st.DB.Select("id", "username").Where("id IN ? AND fwd_traffic > 0 AND fwd_used >= fwd_traffic AND fwd_capped = ?", ids, false).Find(&us)
	var capped []string
	for _, u := range us {
		if s.st.DB.Model(&store.User{}).Where("id = ? AND fwd_capped = ?", u.ID, false).Update("fwd_capped", true).RowsAffected == 1 {
			capped = append(capped, u.ID)
			s.notify(Event{Kind: "user_forward_capped", UserID: u.ID, Text: "⛔ 用户 " + u.Username + " 的转发流量已用尽，转发已暂停"})
		}
	}
	if len(capped) > 0 {
		s.MarkDirty("forward allowance used up", s.userForwardNodes(capped...)...)
	}
}

// enforceLimits moves users between active / limited / expired and lifts
// temporary IP bans, rebuilding the specs of every affected node.
func (s *Server) enforceLimits() {
	now := time.Now().UTC()
	// SQLite stores times as text, including their UTC offsets. Comparing
	// those strings can miss already-expired rows written in another zone.
	// PostgreSQL compares timestamp instants natively.
	expired, banExpired := "expire_at < ?", "banned_until < ?"
	if s.st.DB.Dialector.Name() == "sqlite" {
		expired = "julianday(expire_at) <= julianday(?)" // include rounding ties; computeStatus checks the exact instant
		banExpired = "julianday(banned_until) < julianday(?)"
	}
	var changed []string
	// Keep all limited/expired accounts: quota resets and purchases can make
	// them active again. Active accounts only need work after expiry or when
	// their traffic is exhausted. Renewal/fallback both require expiry, so
	// that same branch includes them without loading every healthy plan user.
	var users []store.User
	if err := s.st.DB.Where("status IN ? AND is_service = ?", []string{"active", "limited", "expired"}, false).
		Where("status <> ? OR "+expired+" OR (traffic_limit > 0 AND COALESCE(used_up, 0) + COALESCE(used_down, 0) >= traffic_limit)", "active", now).
		Find(&users).Error; err != nil {
		s.log.Warn("could not read user limit candidates", "err", err)
		users = nil // do not act on a partial result; still run the ban sweep
	}
	for _, u := range users {
		if s.autoRenew(&u, now) || s.planFallback(&u, now) {
			changed = append(changed, u.ID)
		}
		want := computeStatus(&u, now)
		if want != u.Status {
			e := Event{UserID: u.ID}
			switch want {
			case "limited":
				e.Kind, e.Text = "user_limited", "⛔ 用户 "+u.Username+" 流量已用尽，已暂停服务"
			case "expired":
				e.Kind, e.Text = "user_expired", "⌛ 用户 "+u.Username+" 已到期，已暂停服务"
			case "active":
				e.Kind, e.Text = "user_active", "✅ 用户 "+u.Username+" 已恢复服务"
			}
			updated := false
			err := s.st.DB.Transaction(func(tx *gorm.DB) error {
				res := tx.Model(&store.User{}).Where("id = ? AND status = ?", u.ID, u.Status).Update("status", want)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					return nil
				}
				updated = true
				snapshot := u
				snapshot.Status = want
				e.Data = map[string]any{"user": userBrief(&snapshot)}
				return s.queueBusinessEvent(tx, e)
			})
			if err != nil {
				s.log.Error("user status and event transaction failed", "user", u.ID, "err", err)
				continue
			}
			if !updated {
				continue
			}
			changed = append(changed, u.ID)
			s.audit("system", "user.status", u.Username, u.Status+" -> "+want, "")
			s.notifyCommitted(e)
		}
	}
	// Lift expired temporary bans in batches: one statement per chunk keeps
	// a wave of bans (an ip_limit rule across many accounts) from turning
	// into one write per user on a single tick.
	var unban []store.User
	if err := s.st.DB.Select("id").Where("banned_until IS NOT NULL AND "+banExpired, now).Order("id").Find(&unban).Error; err != nil {
		s.log.Warn("could not read expired IP bans", "err", err)
		unban = nil
	}
	for start := 0; start < len(unban); start += settleBatch {
		batch := unban[start:min(start+settleBatch, len(unban))]
		ids := make([]string, len(batch))
		for i := range batch {
			ids[i] = batch[i].ID
		}
		res := s.st.DB.Model(&store.User{}).Where("id IN ? AND banned_until IS NOT NULL AND "+banExpired, ids, now).Update("banned_until", nil)
		if res.Error != nil {
			s.log.Warn("could not lift expired IP bans", "users", len(ids), "err", res.Error)
			continue
		}
		changed = append(changed, ids...)
	}
	if len(changed) > 0 {
		s.MarkDirty("user status changed", s.nodesForUsers(changed...)...)
	}
	// Shares carry their own expiry (design share-subscriptions §7): their
	// served-ness is computed, so the sweep only pushes fresh specs when a
	// share's expiry passes.
	s.sweepShareExpiries(now)
}

// autoRenew extends an expired account with a renewal plan: expiry moves on
// by RenewDays (past now) and traffic starts over. It reports a change.
func (s *Server) autoRenew(u *store.User, now time.Time) bool {
	due := func(u *store.User) bool {
		return u.RenewDays > 0 && u.ExpireAt != nil && now.After(*u.ExpireAt) && (u.RenewMax <= 0 || u.RenewCount < u.RenewMax)
	}
	if !due(u) {
		return false
	}
	var exp time.Time
	renewed := false
	// u was read before; re-read it locked, so a purchase or an admin edit
	// made since is neither lost nor renewed on top of.
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(u, "id = ?", u.ID).Error; err != nil {
			return err
		}
		if !due(u) {
			return nil
		}
		exp = *u.ExpireAt
		for !exp.After(now) {
			exp = exp.AddDate(0, 0, u.RenewDays)
		}
		u.ExpireAt, u.UsedUp, u.UsedDown, u.RenewCount, u.LastResetAt = &exp, 0, 0, u.RenewCount+1, &now
		u.WarnedUsage, u.WarnedExpire = false, nil
		u.TrafficLimit, u.ExtraTraffic = packLimit(u.TrafficLimit, u.ExtraTraffic), 0
		renewed = true
		if err := tx.Model(&store.User{}).Where("id = ?", u.ID).Updates(map[string]any{"expire_at": exp, "used_up": 0, "used_down": 0,
			"renew_count": u.RenewCount, "last_reset_at": now, "warned_usage": false, "warned_expire": nil,
			"traffic_limit": u.TrafficLimit, "extra_traffic": 0, "fwd_used": 0, "fwd_capped": false}).Error; err != nil {
			return err
		}
		return s.queueBusinessEvent(tx, Event{Kind: "user_renewed", UserID: u.ID, Data: map[string]any{"user": userBrief(u)}, Text: "🔄 用户 " + u.Username + " 已自动续期至 " + exp.Format("2006-01-02")})
	})
	if err != nil || !renewed {
		return false
	}
	s.resetNodeUsage(u.ID)
	s.audit("system", "user.renew", u.Username, fmt.Sprintf("+%d 天，至 %s（第 %d 次）", u.RenewDays, exp.Format("2006-01-02"), u.RenewCount), "")
	s.notifyCommitted(Event{Kind: "user_renewed", UserID: u.ID, Text: "🔄 用户 " + u.Username + " 已自动续期至 " + exp.Format("2006-01-02")})
	return true
}

// weeklyBoundary is the most recent start (00:00) of the given ISO weekday
// (1 = Monday … 7 = Sunday; others mean Monday).
func weeklyBoundary(now time.Time, weekday int) time.Time {
	if weekday < 1 || weekday > 7 {
		weekday = 1
	}
	want := time.Weekday(weekday % 7)
	d := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for d.Weekday() != want {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

// computeStatus derives a user's status from quota and expiry. Disabled is
// sticky and only changed by an admin.
func computeStatus(u *store.User, now time.Time) string {
	if u.Status == "disabled" {
		return "disabled"
	}
	if u.ExpireAt != nil && now.After(*u.ExpireAt) {
		return "expired"
	}
	if u.TrafficLimit > 0 && u.Used() >= u.TrafficLimit {
		return "limited"
	}
	return "active"
}

// resetTrafficCycles applies monthly / rolling reset policies.
func (s *Server) resetTrafficCycles() {
	now := time.Now()
	var users []store.User
	s.st.DB.Where("reset_policy IN ?", []string{"daily", "weekly", "monthly", "cycle"}).Find(&users)
	var changed, cappedNodes []string
	for _, u := range users {
		last := u.CreatedAt
		if u.LastResetAt != nil {
			last = *u.LastResetAt
		}
		due, resetAt := false, now
		switch u.ResetPolicy {
		case "daily":
			due = last.Before(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()))
		case "weekly":
			due = last.Before(weeklyBoundary(now, u.ResetDay))
		case "monthly":
			boundary := monthlyBoundary(now, u.ResetDay, 0)
			if now.Before(boundary) {
				boundary = monthlyBoundary(now, u.ResetDay, -1)
			}
			due = last.Before(boundary)
		case "cycle":
			days := u.ResetDay
			if days < 1 {
				days = 30
			}
			period := time.Duration(days) * 24 * time.Hour
			due = now.Sub(last) >= period
			if due {
				// Stay on the cycle's boundary: the check runs periodically,
				// and stamping "now" would push every later cycle back.
				resetAt = last.Add(now.Sub(last) / period * period)
			}
		}
		if due {
			// A new period: traffic packs bought for the last one expire.
			upd := map[string]any{"used_up": 0, "used_down": 0, "last_reset_at": resetAt,
				"traffic_limit": packLimit(u.TrafficLimit, u.ExtraTraffic), "extra_traffic": 0}
			if u.FwdResetDay == 0 {
				// The forwarding quota follows the account cycle; a quota
				// with its own reset day belongs to the independent
				// branch below, so the two never clear it twice.
				upd["fwd_used"], upd["fwd_capped"] = 0, false
			}
			if u.GameResetDay == 0 {
				// The game quota follows the account cycle on the same
				// terms (D4: both pools clear at the periodic reset);
				// its own reset day belongs to the branch below.
				upd["game_used"], upd["game_time_used_sec"], upd["game_capped"], upd["game_exhausted_at"], upd["game_last_reset_at"] = 0, 0, false, nil, resetAt
			}
			s.st.DB.Model(&store.User{}).Where("id = ?", u.ID).Updates(upd)
			if u.FwdResetDay == 0 && u.FwdCapped {
				cappedNodes = append(cappedNodes, s.userForwardNodes(u.ID)...) // their forwards come back
			}
			if u.GameResetDay == 0 && u.GameCapped {
				cappedNodes = append(cappedNodes, s.nodesForUsers(u.ID)...) // game service resumes
			}
			capped, _ := s.nodeAccess(u.ID)
			s.resetNodeUsage(u.ID)
			for nodeID := range capped { // the cap lifts: those nodes take the user back
				cappedNodes = append(cappedNodes, nodeID)
			}
			s.audit("system", "user.reset_traffic", u.Username, u.ResetPolicy, "")
			if u.Status == "limited" {
				changed = append(changed, u.ID)
			}
		}
	}
	// Forwarding quotas with their own reset day (FwdResetDay > 0) cycle
	// independently of the account: a user with no reset policy at all
	// still gets a monthly forwarding reset, and only the forwarding
	// counters clear.
	var fus []store.User
	s.st.DB.Where("fwd_reset_day > 0").Find(&fus)
	for _, u := range fus {
		last := u.CreatedAt
		if u.FwdLastResetAt != nil {
			last = *u.FwdLastResetAt
		}
		boundary := monthlyBoundary(now, u.FwdResetDay, 0)
		if now.Before(boundary) {
			boundary = monthlyBoundary(now, u.FwdResetDay, -1)
		}
		if !last.Before(boundary) {
			continue
		}
		s.st.DB.Model(&store.User{}).Where("id = ?", u.ID).Updates(map[string]any{
			"fwd_used": 0, "fwd_capped": false, "fwd_last_reset_at": now})
		if u.FwdCapped {
			cappedNodes = append(cappedNodes, s.userForwardNodes(u.ID)...) // their forwards come back
		}
		s.audit("system", "user.reset_forward_traffic", u.Username, fmt.Sprintf("每月 %d 日", u.FwdResetDay), "")
	}
	// Game quotas with their own reset day (GameResetDay > 0) cycle
	// independently of the account, on the same terms as forwarding's
	// above: both game pools clear, the account's counters never do.
	var gus []store.User
	s.st.DB.Where("game_reset_day > 0").Find(&gus)
	for _, u := range gus {
		last := u.CreatedAt
		if u.GameLastResetAt != nil {
			last = *u.GameLastResetAt
		}
		boundary := monthlyBoundary(now, u.GameResetDay, 0)
		if now.Before(boundary) {
			boundary = monthlyBoundary(now, u.GameResetDay, -1)
		}
		if !last.Before(boundary) {
			continue
		}
		s.st.DB.Model(&store.User{}).Where("id = ?", u.ID).Updates(map[string]any{
			"game_used": 0, "game_time_used_sec": 0, "game_capped": false, "game_exhausted_at": nil, "game_last_reset_at": now})
		if u.GameCapped {
			cappedNodes = append(cappedNodes, s.nodesForUsers(u.ID)...) // game service resumes
		}
		s.audit("system", "user.reset_game_usage", u.Username, fmt.Sprintf("每月 %d 日", u.GameResetDay), "")
	}
	if len(cappedNodes) > 0 {
		s.MarkDirty("node quota reset", cappedNodes...)
	}
	if len(changed) > 0 {
		s.enforceLimits()
	}
}

// monthlyBoundary is the reset instant for "day of month" in the month
// offset from now's; days past the month's end mean its last day.
func monthlyBoundary(now time.Time, day, offset int) time.Time {
	if day < 1 {
		day = 1
	}
	first := time.Date(now.Year(), now.Month()+time.Month(offset), 1, 0, 0, 0, 0, now.Location())
	if last := first.AddDate(0, 1, -1).Day(); day > last {
		day = last
	}
	return first.AddDate(0, 0, day-1)
}

// packLimit is a quota without the traffic packs that expire with the
// period (never below what is left without them, nor unlimited by mistake).
func packLimit(limit, extra int64) int64 {
	if extra <= 0 || limit <= extra {
		return limit
	}
	return limit - extra
}
