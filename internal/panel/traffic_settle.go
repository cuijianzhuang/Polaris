package panel

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// settle is settleTraffic plus whether it already ran the user limit
// enforcement. It returns early, without enforcing, when the inbox is empty,
// another instance drained it, or the transaction failed; callers that must
// still apply time-based expiry check the second result instead of running a
// second full scan of the users table on every tick.
func (s *Server) settle() (enforced bool, err error) {
	raw, err := s.traffic.Drain()
	if err != nil || len(raw) == 0 {
		return false, err
	}
	// Billing works per (node, user) exactly as before the inbound
	// dimension existed, so collapse the drained keys for it; the
	// per-inbound split survives in splits, keyed by the reporting
	// identity, for the hourly / daily rows.
	data := map[string]map[string][2]int64{}
	splits := map[string]map[string]map[string][2]int64{} // node -> reporting identity -> inbound -> raw [up, down]
	for nodeID, keys := range raw {
		users := map[string][2]int64{}
		byUser := map[string]map[string][2]int64{}
		for k, v := range keys {
			cur := users[k.UserID]
			cur[0] += v[0]
			cur[1] += v[1]
			users[k.UserID] = cur
			if isTagCounter(k.UserID) {
				continue
			}
			if _, isGame := gameIdentity(k.UserID); isGame {
				continue
			}
			m := byUser[k.UserID]
			if m == nil {
				m = map[string][2]int64{}
				byUser[k.UserID] = m
			}
			sv := m[k.InboundID]
			sv[0] += v[0]
			sv[1] += v[1]
			m[k.InboundID] = sv
		}
		data[nodeID] = users
		splits[nodeID] = byUser
	}
	now := time.Now().UTC()
	hour := now.UTC().Truncate(time.Hour)
	day := now.In(s.cfg.Location()).Format("2006-01-02")
	rates := map[string]float64{}
	var nodes []store.Node
	if res := s.st.DB.Select("id", "traffic_rate").Find(&nodes); res.Error != nil {
		return false, res.Error
	}
	for _, n := range nodes {
		rates[n.ID] = n.TrafficRate
	}
	perUser := map[string][2]int64{}
	quotas, err := s.loadNodeQuotas(data)
	if err != nil {
		return false, fmt.Errorf("load node quotas: %w", err)
	}
	// Plans may carry their own node rates (professional edition).
	prates := s.planRates()
	userPlan := map[string]string{}
	if len(prates) > 0 {
		var ids []string
		for _, users := range data {
			for uid := range users {
				if !isTagCounter(uid) {
					ids = append(ids, mainIdentity(uid))
				}
			}
		}
		var us []store.User
		if err := s.st.DB.Select("id", "plan_id").Where("id IN ? AND plan_id <> ''", ids).Find(&us).Error; err != nil {
			return false, fmt.Errorf("load user plans: %w", err)
		}
		for _, u := range us {
			userPlan[u.ID] = u.PlanID
		}
	}
	var quotaNodes []string // nodes where a user hit a cap or ran out of a pack
	fwdOwners, err := s.forwardOwners(data)
	if err != nil {
		return false, fmt.Errorf("load forward owners: %w", err)
	}
	// Game shadow identities in this round and their owners' billing
	// modes: the fold's #game branch books traffic-mode pools only. A
	// time-mode shadow's bytes are billed by its sessions (D6) — they
	// must simply never reach the main ledger.
	gameModes := map[string]string{}
	{
		var ids []string
		for _, users := range data {
			for uid := range users {
				if owner, ok := gameIdentity(uid); ok {
					ids = append(ids, owner)
				}
			}
		}
		if len(ids) > 0 {
			var us []store.User
			if err := s.st.DB.Select("id", "game_billing_mode").Where("id IN ?", ids).Find(&us).Error; err != nil {
				return false, fmt.Errorf("load game billing modes: %w", err)
			}
			for _, u := range us {
				gameModes[u.ID] = u.GameBillingMode
			}
		}
	}
	fwdAdd := map[string]int64{}  // user -> forwarded bytes charged
	gameAdd := map[string]int64{} // user -> game bytes charged this round (up+down: one pool)
	var gameCapped []Event        // game over-quota events, notified after commit
	err = s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := takeInbox(tx, raw); err != nil {
			return err
		}
		// Work out every row first, then write each table in a few batched
		// statements instead of several statements per user and node.
		var (
			tags     []store.TagTraffic
			tagDays  []store.TagTrafficDaily
			hourlies []store.TrafficHourly
			dailies  []store.TrafficDaily
			gameDays []store.GameTrafficDay
		)
		for _, nodeID := range sortedKeys(data) {
			users := data[nodeID]
			rate := rates[nodeID]
			if rate <= 0 {
				rate = 1
			}
			for _, uid := range sortedKeys(users) {
				v := users[uid]
				if isTagCounter(uid) {
					// Inbound / outbound totals: raw bytes, no multiplier.
					kind, tag, _ := strings.Cut(uid, ">>>")
					tags = append(tags, store.TagTraffic{NodeID: nodeID, Kind: kind, Tag: tag, Up: v[0], Down: v[1], UpdatedAt: now})
					tagDays = append(tagDays, store.TagTrafficDaily{NodeID: nodeID, Kind: kind, Tag: tag, Day: day, Up: v[0], Down: v[1]})
					if o, ok := fwdOwners[tag]; ok && kind == "inbound" {
						// A self-service forward: its own allowance, node rate x plan rate.
						fwdAdd[o.user] += int64(math.Round(float64(v[0]+v[1]) * rate * o.rate))
					}
					continue
				}
				if owner, isGame := gameIdentity(uid); isGame {
					// Game shadow identity (design game-acceleration
					// D5): tested before the share suffix path below —
					// the bytes belong to the game ledger only, never
					// to used_up / used_down or the traffic charts.
					// Only traffic-mode pools fold here; any other
					// mode's shadow is skipped, not stripped into the
					// main account.
					if gameModes[owner] != "traffic" {
						continue
					}
					rate := rate
					if r := prates[userPlan[owner]][nodeID]; r > 0 {
						rate = r
					}
					up := int64(math.Round(float64(v[0]) * rate))
					down := int64(math.Round(float64(v[1]) * rate))
					if up == 0 && down == 0 {
						continue
					}
					gameAdd[owner] += up + down
					gameDays = append(gameDays, store.GameTrafficDay{UserID: owner, Day: day, NodeID: nodeID, Up: up, Down: down})
					continue
				}
				// Share traffic arrives under the composite identity
				// "<user>#<share>" (design share-subscriptions D4). Batch 1
				// has no per-share ledger yet: strip the suffix so the bytes
				// land on the main account exactly like the main
				// subscription's own traffic — nothing lost, nothing split.
				rawUID := uid
				uid = mainIdentity(uid)
				rate := rate
				if r := prates[userPlan[uid]][nodeID]; r > 0 {
					rate = r
				}
				up := int64(math.Round(float64(v[0]) * rate))
				down := int64(math.Round(float64(v[1]) * rate))
				if up == 0 && down == 0 {
					continue
				}
				cu, cd := up, down // charged to the account quota
				if q := quotas[uid+"|"+nodeID]; q != nil {
					var flipped bool
					used0, extra0 := q.Used, q.ExtraUsed
					cu, cd, flipped = chargeNodeQuota(q, up, down)
					// Add the deltas: q was read before this transaction, and a
					// reset made since then must not be overwritten.
					if err := tx.Model(&store.UserNodeQuota{}).Where("user_id = ? AND node_id = ?", uid, nodeID).
						Updates(map[string]any{"used": gorm.Expr("used + ?", q.Used-used0), "extra_used": gorm.Expr("extra_used + ?", q.ExtraUsed-extra0), "updated_at": now}).Error; err != nil {
						return err
					}
					if flipped {
						quotaNodes = append(quotaNodes, nodeID)
					}
				}
				cur := perUser[uid]
				cur[0] += cu
				cur[1] += cd
				perUser[uid] = cur
				// One hourly / daily row per inbound this user's bytes
				// arrived on (a single "" row for unattributed cores,
				// exactly as before the dimension existed). Per-split
				// amounts are the raw counters scaled by the same rate;
				// the last split absorbs rounding so the splits always
				// sum to the aggregate row the billing above used.
				parts := splits[nodeID][rawUID]
				inbounds := sortedKeys(parts)
				if len(inbounds) == 0 {
					inbounds = []string{""}
					parts = map[string][2]int64{"": v}
				}
				var usedUp, usedDown, usedCU, usedCD int64
				for i, inbound := range inbounds {
					pv := parts[inbound]
					pUp := int64(math.Round(float64(pv[0]) * rate))
					pDown := int64(math.Round(float64(pv[1]) * rate))
					pCU, pCD := pUp, pDown
					if cu+cd > 0 && up+down > 0 {
						pCU = int64(math.Round(float64(cu) * float64(pv[0]+pv[1]) / float64(v[0]+v[1])))
						pCD = int64(math.Round(float64(cd) * float64(pv[0]+pv[1]) / float64(v[0]+v[1])))
					}
					if i == len(inbounds)-1 {
						pUp, pDown = up-usedUp, down-usedDown
						pCU, pCD = cu-usedCU, cd-usedCD
					}
					usedUp += pUp
					usedDown += pDown
					usedCU += pCU
					usedCD += pCD
					hourlies = append(hourlies, store.TrafficHourly{UserID: uid, NodeID: nodeID, Hour: hour, InboundID: inbound, Up: pUp, Down: pDown,
						RawRecorded: true, RawUp: pv[0], RawDown: pv[1], RecordedUp: pUp, RecordedDown: pDown, AccountUp: pCU, AccountDown: pCD, RateMin: rate, RateMax: rate})
					dailies = append(dailies, store.TrafficDaily{UserID: uid, NodeID: nodeID, Day: day, InboundID: inbound, Up: pUp, Down: pDown})
				}
			}
		}
		// Merge rows that share a conflict key before the batched upserts:
		// share identities strip to their main account above, so one batch
		// can hold two rows for the same (user, node, hour/day) key, and a
		// multi-row INSERT ... ON CONFLICT DO UPDATE must never see a key
		// twice (PostgreSQL SQLSTATE 21000; SQLite tolerates it). After the
		// merge each key occurs once, so "excluded" is this round's amount.
		hourlies = mergeHourly(hourlies)
		dailies = mergeDaily(dailies)
		if err := upsertAll(tx, tags, clause.OnConflict{
			Columns: []clause.Column{{Name: "node_id"}, {Name: "kind"}, {Name: "tag"}},
			DoUpdates: clause.Assignments(map[string]any{
				"up": gorm.Expr("tag_traffics.up + excluded.up"), "down": gorm.Expr("tag_traffics.down + excluded.down"), "updated_at": now,
			}),
		}); err != nil {
			return err
		}
		if err := upsertAll(tx, tagDays, clause.OnConflict{
			Columns: []clause.Column{{Name: "node_id"}, {Name: "kind"}, {Name: "tag"}, {Name: "day"}},
			DoUpdates: clause.Assignments(map[string]any{
				"up": gorm.Expr("tag_traffic_dailies.up + excluded.up"), "down": gorm.Expr("tag_traffic_dailies.down + excluded.down"),
			}),
		}); err != nil {
			return err
		}
		if err := upsertAll(tx, hourlies, clause.OnConflict{
			Columns: []clause.Column{{Name: "user_id"}, {Name: "node_id"}, {Name: "hour"}, {Name: "inbound_id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"up": gorm.Expr("traffic_hourlies.up + excluded.up"), "down": gorm.Expr("traffic_hourlies.down + excluded.down"),
				"raw_recorded": true,
				"raw_up":       gorm.Expr("traffic_hourlies.raw_up + excluded.raw_up"), "raw_down": gorm.Expr("traffic_hourlies.raw_down + excluded.raw_down"),
				"recorded_up": gorm.Expr("traffic_hourlies.recorded_up + excluded.recorded_up"), "recorded_down": gorm.Expr("traffic_hourlies.recorded_down + excluded.recorded_down"),
				"account_up": gorm.Expr("traffic_hourlies.account_up + excluded.account_up"), "account_down": gorm.Expr("traffic_hourlies.account_down + excluded.account_down"),
				"rate_min": gorm.Expr("CASE WHEN traffic_hourlies.raw_recorded = ? OR traffic_hourlies.rate_min > excluded.rate_min THEN excluded.rate_min ELSE traffic_hourlies.rate_min END", false),
				"rate_max": gorm.Expr("CASE WHEN traffic_hourlies.raw_recorded = ? OR traffic_hourlies.rate_max < excluded.rate_max THEN excluded.rate_max ELSE traffic_hourlies.rate_max END", false),
			}),
		}); err != nil {
			return err
		}
		if err := upsertAll(tx, dailies, clause.OnConflict{
			Columns: []clause.Column{{Name: "user_id"}, {Name: "node_id"}, {Name: "day"}, {Name: "inbound_id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"up": gorm.Expr("traffic_dailies.up + excluded.up"), "down": gorm.Expr("traffic_dailies.down + excluded.down"),
			}),
		}); err != nil {
			return err
		}
		// The game ledger (D5): per-day rows first (table-qualified
		// conflict columns, the #513/#560 lesson), then the pool itself.
		gameDays = mergeGameDays(gameDays)
		if err := upsertAll(tx, gameDays, clause.OnConflict{
			Columns: []clause.Column{{Name: "user_id"}, {Name: "day"}, {Name: "node_id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"up": gorm.Expr("game_traffic_days.up + excluded.up"), "down": gorm.Expr("game_traffic_days.down + excluded.down"),
			}),
		}); err != nil {
			return err
		}
		if len(gameAdd) > 0 {
			charged := make(map[string][]int64, len(gameAdd))
			for uid, b := range gameAdd {
				charged[uid] = []int64{b}
			}
			if err := addToUsers(tx, charged, []string{"game_used"}, nil); err != nil {
				return err
			}
			// Over-quota judgment (D5): a user whose pool this fold
			// filled is capped inside this same transaction — the
			// marker, the shared exhaustion stamp and the queued
			// event — so the next spec round drops the shadow
			// identity and refuses new connections. Plan A: stop is
			// the only over-quota action; connections already up are
			// never cut, they end on their own.
			var us []store.User
			if err := tx.Where("id IN ?", sortedKeys(gameAdd)).Find(&us).Error; err != nil {
				return err
			}
			for i := range us {
				u := &us[i] // game_used as just written by addToUsers above
				if u.GameBillingMode != "traffic" || u.GameUnlimited || u.GameTraffic <= 0 || u.GameCapped || u.GameUsed < u.GameTraffic {
					continue
				}
				res := tx.Model(&store.User{}).Where("id = ? AND game_capped = ?", u.ID, false).
					Updates(map[string]any{"game_capped": true, "game_exhausted_at": now})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					continue
				}
				u.GameCapped, u.GameExhaustedAt = true, &now
				e := Event{Kind: "user_game_capped", UserID: u.ID, Data: map[string]any{"user": userBrief(u)},
					Text: "⛔ 用户 " + u.Username + " 的游戏流量已用尽，游戏加速已暂停"}
				if err := s.queueBusinessEvent(tx, e); err != nil {
					return err
				}
				gameCapped = append(gameCapped, e)
			}
		}
		used := make(map[string][]int64, len(perUser))
		for uid, v := range perUser {
			used[uid] = []int64{v[0], v[1]}
		}
		if err := addToUsers(tx, used, []string{"used_up", "used_down"}, map[string]any{"online_at": now}); err != nil {
			return err
		}
		fwd := map[string][]int64{}
		for uid, b := range fwdAdd {
			if b > 0 {
				fwd[uid] = []int64{b}
			}
		}
		if err := addToUsers(tx, fwd, []string{"fwd_used"}, nil); err != nil {
			return err
		}
		// Start "valid N days from first use" periods.
		if len(perUser) > 0 {
			ids := make([]string, 0, len(perUser))
			for uid := range perUser {
				ids = append(ids, uid)
			}
			var fresh []store.User
			if err := tx.Where("id IN ? AND expire_at IS NULL AND expire_after_days > 0", ids).Find(&fresh).Error; err != nil {
				return fmt.Errorf("load first-use expiry: %w", err)
			}
			for _, u := range fresh {
				exp := now.AddDate(0, 0, u.ExpireAfterDays)
				if err := tx.Model(&store.User{}).Where("id = ?", u.ID).Updates(map[string]any{"expire_at": exp, "expire_after_days": 0}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if errors.Is(err, errInboxTaken) {
		return false, nil // another instance settled it; the rest waits for the next round
	}
	if err != nil {
		return false, err // the traffic stays in the inbox for the next settlement
	}
	if len(quotaNodes) > 0 {
		s.MarkDirty("node quota reached", quotaNodes...)
	}
	if len(gameCapped) > 0 {
		ids := make([]string, 0, len(gameCapped))
		for _, e := range gameCapped {
			ids = append(ids, e.UserID)
			s.notifyCommitted(e)
		}
		s.MarkDirty("game traffic exhausted", s.nodesForUsers(ids...)...)
	}
	if len(fwdAdd) > 0 {
		s.capForwards(fwdAdd)
	}
	// Enforce here so usage-based limits apply in the same round as the
	// settlement. This is intentionally NOT the only call: settleTraffic
	// returns early (without enforcing) when the inbox is empty, taken by
	// another instance, or the transaction fails, so the "settle" cron job
	// in startJobs enforces again to cover those paths. Removing either
	// call would leave time-based expiry unenforced on idle/failed rounds.
	s.enforceLimits()
	return true, nil
}

// mergeHourly folds rows sharing the (user, node, hour, inbound)
// conflict key into one, summing the additive counters and widening
// the rate range. First occurrence order is kept.
func mergeHourly(rows []store.TrafficHourly) []store.TrafficHourly {
	if len(rows) < 2 {
		return rows
	}
	type key struct {
		user, node string
		hour       time.Time
		inbound    string
	}
	pos := make(map[key]int, len(rows))
	out := rows[:0]
	for _, r := range rows {
		k := key{r.UserID, r.NodeID, r.Hour, r.InboundID}
		if i, ok := pos[k]; ok {
			m := &out[i]
			m.Up += r.Up
			m.Down += r.Down
			m.RawRecorded = m.RawRecorded || r.RawRecorded
			m.RawUp += r.RawUp
			m.RawDown += r.RawDown
			m.RecordedUp += r.RecordedUp
			m.RecordedDown += r.RecordedDown
			m.AccountUp += r.AccountUp
			m.AccountDown += r.AccountDown
			if r.RateMin < m.RateMin {
				m.RateMin = r.RateMin
			}
			if r.RateMax > m.RateMax {
				m.RateMax = r.RateMax
			}
			continue
		}
		pos[k] = len(out)
		out = append(out, r)
	}
	return out
}

// mergeDaily folds rows sharing the (user, node, day, inbound) conflict
// key into one, summing the counters. First occurrence order is kept.
func mergeDaily(rows []store.TrafficDaily) []store.TrafficDaily {
	if len(rows) < 2 {
		return rows
	}
	type key struct {
		user, node, day, inbound string
	}
	pos := make(map[key]int, len(rows))
	out := rows[:0]
	for _, r := range rows {
		k := key{r.UserID, r.NodeID, r.Day, r.InboundID}
		if i, ok := pos[k]; ok {
			out[i].Up += r.Up
			out[i].Down += r.Down
			continue
		}
		pos[k] = len(out)
		out = append(out, r)
	}
	return out
}

// mergeGameDays folds rows sharing the (user, day, node) conflict key
// into one, summing the counters — the same guard as mergeDaily: a
// multi-row upsert must never see a key twice (SQLSTATE 21000).
func mergeGameDays(rows []store.GameTrafficDay) []store.GameTrafficDay {
	if len(rows) < 2 {
		return rows
	}
	type key struct {
		user, day, node string
	}
	pos := make(map[key]int, len(rows))
	out := rows[:0]
	for _, r := range rows {
		k := key{r.UserID, r.Day, r.NodeID}
		if i, ok := pos[k]; ok {
			out[i].Up += r.Up
			out[i].Down += r.Down
			continue
		}
		pos[k] = len(out)
		out = append(out, r)
	}
	return out
}

// settleBatch is how many rows one batched statement writes.
const settleBatch = 500

// upsertAll inserts rows in batches, merging into existing rows on conflict.
func upsertAll[T any](tx *gorm.DB, rows []T, onConflict clause.OnConflict) error {
	if len(rows) == 0 {
		return nil
	}
	return tx.Clauses(onConflict).CreateInBatches(rows, settleBatch).Error
}

// addToUsers adds per-user amounts to integer columns of users (vals[id][i]
// goes to cols[i]) and sets set on the same rows, in one UPDATE per batch.
func addToUsers(tx *gorm.DB, vals map[string][]int64, cols []string, set map[string]any) error {
	setSQL, setArgs := "", []any{}
	for _, k := range sortedKeys(set) {
		setSQL += ", " + k + " = ?"
		setArgs = append(setArgs, set[k])
	}
	for i, c := range cols {
		setSQL += fmt.Sprintf(", %s = users.%s + v.column%d", c, c, i+2)
	}
	ids := sortedKeys(vals)
	for len(ids) > 0 {
		n := min(len(ids), settleBatch)
		chunk := ids[:n]
		ids = ids[n:]
		list, args := valuesList(chunk, func(id string) []int64 { return vals[id] })
		r := tx.Exec("UPDATE users SET updated_at = ?"+setSQL+" FROM (VALUES "+list+") AS v WHERE users.id = v.column1",
			append(append([]any{time.Now().UTC()}, setArgs...), args...)...)
		if r.Error != nil {
			return r.Error
		}
	}
	return nil
}

// valuesList builds "(?, CAST(? AS BIGINT), ...), ..." for a VALUES list of
// (id, amounts...) rows; the columns are column1 (id), column2, column3... in
// both SQLite and PostgreSQL. The casts keep PostgreSQL from reading the
// amounts as text.
func valuesList(ids []string, amounts func(string) []int64) (string, []any) {
	var sb strings.Builder
	var args []any
	for i, id := range ids {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("(?")
		args = append(args, id)
		for _, a := range amounts(id) {
			sb.WriteString(", CAST(? AS BIGINT)")
			args = append(args, a)
		}
		sb.WriteString(")")
	}
	return sb.String(), args
}

// sortedKeys returns m's keys in order, so batches are written in a stable
// order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
