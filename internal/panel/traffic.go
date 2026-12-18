package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// trafficInbox keeps acknowledged, unsettled traffic in the database
// (store.TrafficInbox), so it survives restarts and is shared by every
// panel instance on the same database.
type trafficInbox struct{ db *gorm.DB }

// trafficKey is one inbox / settlement identity: a user plus the
// inbound attribution its deltas carried ("" = unattributed).
type trafficKey struct {
	UserID    string
	InboundID string
}

// Add adds traffic to the inbox in its own transaction.
func (b *trafficInbox) Add(nodeID string, ds []model.TrafficDelta) error {
	return b.db.Transaction(func(tx *gorm.DB) error { return addInbox(tx, nodeID, ds) })
}

// addInbox adds traffic to the inbox inside tx.
func addInbox(tx *gorm.DB, nodeID string, ds []model.TrafficDelta) error {
	var rows []store.TrafficInbox
	for _, d := range model.MergeDeltas(ds) { // one row per (user, inbound): "excluded" is its amount
		if d.Up == 0 && d.Down == 0 {
			continue
		}
		rows = append(rows, store.TrafficInbox{NodeID: nodeID, UserID: d.UserID, InboundID: d.InboundID, Up: d.Up, Down: d.Down})
	}
	return upsertAll(tx, rows, clause.OnConflict{
		Columns: []clause.Column{{Name: "node_id"}, {Name: "user_id"}, {Name: "inbound_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"up": gorm.Expr("traffic_inboxes.up + excluded.up"), "down": gorm.Expr("traffic_inboxes.down + excluded.down"),
		}),
	})
}

// Drain reads node -> (user, inbound) -> [up, down] without removing
// anything; the settlement takes exactly these amounts out with
// takeInbox.
func (b *trafficInbox) Drain() (map[string]map[trafficKey][2]int64, error) {
	var rows []store.TrafficInbox
	if err := b.db.Where("up > 0 OR down > 0").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]map[trafficKey][2]int64{}
	for _, r := range rows {
		m := out[r.NodeID]
		if m == nil {
			m = map[trafficKey][2]int64{}
			out[r.NodeID] = m
		}
		m[trafficKey{UserID: r.UserID, InboundID: r.InboundID}] = [2]int64{r.Up, r.Down}
	}
	return out, nil
}

// errInboxTaken means another settlement already took part of a snapshot.
var errInboxTaken = errors.New("traffic inbox changed by another settlement")

// takeInbox subtracts a Drain snapshot inside the settlement transaction.
// Traffic added since the snapshot stays. If a row no longer holds its
// snapshot amount, another panel instance settled it first: the whole
// transaction must roll back.
func takeInbox(tx *gorm.DB, data map[string]map[trafficKey][2]int64) error {
	for _, nodeID := range sortedKeys(data) {
		users := data[nodeID]
		keys := make([]trafficKey, 0, len(users))
		for k := range users {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].UserID != keys[j].UserID {
				return keys[i].UserID < keys[j].UserID
			}
			return keys[i].InboundID < keys[j].InboundID
		})
		for len(keys) > 0 {
			n := min(len(keys), settleBatch)
			chunk := keys[:n]
			keys = keys[n:]
			var sb strings.Builder
			args := make([]any, 0, len(chunk)*4+1)
			for i, k := range chunk {
				if i > 0 {
					sb.WriteString(", ")
				}
				sb.WriteString("(?, ?, CAST(? AS BIGINT), CAST(? AS BIGINT))")
				v := users[k]
				args = append(args, k.UserID, k.InboundID, v[0], v[1])
			}
			args = append(args, nodeID)
			r := tx.Exec("UPDATE traffic_inboxes AS t SET up = t.up - v.column3, down = t.down - v.column4 FROM (VALUES "+sb.String()+") AS v"+
				" WHERE t.node_id = ? AND t.user_id = v.column1 AND t.inbound_id = v.column2 AND t.up >= v.column3 AND t.down >= v.column4", args...)
			if r.Error != nil {
				return r.Error
			}
			if r.RowsAffected != int64(len(chunk)) {
				return errInboxTaken // some row no longer holds its snapshot amount
			}
		}
	}
	return tx.Where("up = 0 AND down = 0").Delete(&store.TrafficInbox{}).Error
}

// ingestTraffic records an agent's batches and their traffic in one
// transaction and returns the accepted batch IDs (including repeats).
// Batches with a sequence number are deduplicated by the per-queue cursor,
// older agents' batches by ID.
func (s *Server) ingestTraffic(nodeID string, batches []*polarisv1.TrafficBatch, allowed map[string]bool) (accepted []string, dup int, err error) {
	var legacy []*polarisv1.TrafficBatch
	byEpoch := map[string][]*polarisv1.TrafficBatch{}
	for _, b := range batches {
		switch {
		case b.BatchId == "":
		case b.Seq > 0 && b.Epoch != "":
			byEpoch[b.Epoch] = append(byEpoch[b.Epoch], b)
		default:
			legacy = append(legacy, b)
		}
	}
	// Inbound attribution is accepted only for inbounds that actually
	// sit on this node: a node must not be able to attribute traffic
	// to another node's inbound. An unknown inbound id degrades to
	// unattributed — the bytes still bill the user, they just lose
	// the split.
	nodeInbounds := map[string]bool{}
	{
		// Loaded before the ingest transaction opens: deltas() runs
		// inside it, and a nested read on the single-connection SQLite
		// pool would deadlock.
		carries := false
		for _, b := range batches {
			for _, u := range b.Users {
				if u.InboundId != "" {
					carries = true
				}
			}
			for _, ev := range b.OvpnEvents {
				if ev != nil && ev.InboundId != "" {
					carries = true
				}
			}
		}
		if carries {
			var ins []store.Inbound
			if err := s.st.DB.Select("id").Where("node_id = ?", nodeID).Find(&ins).Error; err == nil {
				for _, in := range ins {
					nodeInbounds[in.ID] = true
				}
			}
		}
	}
	validInbound := func(id string) string {
		if id != "" && nodeInbounds[id] {
			return id
		}
		return ""
	}
	deltas := func(b *polarisv1.TrafficBatch) []model.TrafficDelta {
		ds := make([]model.TrafficDelta, 0, len(b.Users))
		for _, u := range b.Users {
			if model.IsDiagnosticCounter(u.UserId) {
				continue
			}
			if !allowed[u.UserId] && !isTagCounter(u.UserId) {
				continue // not a user of this node
			}
			if isTagCounter(u.UserId) && !validTagCounter(u.UserId) {
				continue // a tag the tag tables cannot store would fail the whole settlement
			}
			ds = append(ds, model.TrafficDelta{UserID: u.UserId, InboundID: validInbound(u.InboundId), Up: max(u.Up, 0), Down: max(u.Down, 0)})
		}
		return ds
	}
	// Session deltas are accepted only for identities this node is
	// known to serve (the same anti-spoofing gate as traffic deltas):
	// a node must not be able to mint billable sessions for users it
	// never carried.
	appendSessions := func(b *polarisv1.TrafficBatch, out []*polarisv1.GameSessionDelta) []*polarisv1.GameSessionDelta {
		for _, sd := range b.GameSessions {
			if sd != nil && allowed[sd.Identity] {
				out = append(out, sd)
			}
		}
		return out
	}
	// OpenVPN events are audit rows, not billing: an event whose CN
	// is not a user of this node is still recorded (a failed login
	// under an unknown name is exactly what the history is for), so
	// the anti-spoofing gate only strips the claimed user id — an
	// id this node does not serve is dropped, the CN / IP evidence
	// stays. The inbound id gets the same treatment as traffic
	// attribution: unknown inbound degrades to "".
	now := time.Now().UTC()
	appendOVPNEvents := func(b *polarisv1.TrafficBatch, out []store.OVPNEvent) []store.OVPNEvent {
		for _, ev := range b.OvpnEvents {
			if ev == nil || ev.Cn == "" {
				continue
			}
			switch ev.Kind {
			case model.OVPNEventConnect, model.OVPNEventDisconnect, model.OVPNEventAuthFailed, model.OVPNEventLocked:
			default:
				continue
			}
			at := time.Unix(ev.At, 0).UTC()
			if ev.At <= 0 || at.After(now.Add(time.Hour)) || at.Before(now.AddDate(0, 0, -31)) {
				at = now // a node clock too far off must not plant rows outside the retention window
			}
			uid := ev.UserId
			if !allowed[uid] {
				uid = ""
			}
			lockedUntil := time.Time{}
			if ev.LockedUntil > 0 {
				lockedUntil = time.Unix(ev.LockedUntil, 0).UTC()
			}
			out = append(out, store.OVPNEvent{
				ID: store.NewID(), NodeID: nodeID, InboundID: validInbound(ev.InboundId),
				UserID: uid, CN: truncateRunes(ev.Cn, 128), Kind: ev.Kind,
				RemoteIP: truncateRunes(ev.RemoteIp, 64), VirtualIP: truncateRunes(ev.VirtualIp, 64),
				BytesIn: int64(min(ev.BytesIn, uint64(math.MaxInt64))), BytesOut: int64(min(ev.BytesOut, uint64(math.MaxInt64))),
				LockedUntil: lockedUntil,
				At:          at, CreatedAt: now,
			})
		}
		return out
	}
	now = time.Now().UTC()
	var exhaustedUsers []string
	err = s.st.DB.Transaction(func(tx *gorm.DB) error {
		dup = 0
		var all []model.TrafficDelta
		var sessionDeltas []*polarisv1.GameSessionDelta
		var ovpnEvents []store.OVPNEvent
		for epoch, bs := range byEpoch {
			sort.Slice(bs, func(i, j int) bool { return bs[i].Seq < bs[j].Seq })
			var cur store.TrafficCursor
			found := true
			if err := tx.Where("node_id = ? AND epoch = ?", nodeID, epoch).Take(&cur).Error; errors.Is(err, gorm.ErrRecordNotFound) {
				found = false
			} else if err != nil {
				return err
			}
			last := cur.LastSeq
			for _, b := range bs {
				seq := int64(b.Seq)
				if seq <= last {
					dup++
					continue
				}
				last = seq
				all = append(all, deltas(b)...)
				sessionDeltas = appendSessions(b, sessionDeltas)
				ovpnEvents = appendOVPNEvents(b, ovpnEvents)
			}
			if last == cur.LastSeq && found {
				continue
			}
			// Conditional writes: a concurrent request for the same queue
			// that got here first makes this one fail and retry.
			if !found {
				r := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&store.TrafficCursor{NodeID: nodeID, Epoch: epoch, LastSeq: last, UpdatedAt: now})
				if r.Error != nil {
					return r.Error
				}
				if r.RowsAffected == 0 {
					return errors.New("traffic cursor created concurrently")
				}
				continue
			}
			r := tx.Model(&store.TrafficCursor{}).Where("node_id = ? AND epoch = ? AND last_seq = ?", nodeID, epoch, cur.LastSeq).
				Updates(map[string]any{"last_seq": last, "updated_at": now})
			if r.Error != nil {
				return r.Error
			}
			if r.RowsAffected == 0 {
				return errors.New("traffic cursor moved concurrently")
			}
		}
		for _, b := range legacy {
			r := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&store.TrafficBatchSeen{NodeID: nodeID, BatchID: b.BatchId, CreatedAt: now})
			if r.Error != nil {
				return r.Error
			}
			if r.RowsAffected == 0 {
				dup++
				continue
			}
			all = append(all, deltas(b)...)
			sessionDeltas = appendSessions(b, sessionDeltas)
			ovpnEvents = appendOVPNEvents(b, ovpnEvents)
		}
		if err := addInbox(tx, nodeID, all); err != nil {
			return err
		}
		// Game session deltas fold in the same transaction (D6):
		// the batch cursor above already guarantees exactly-once.
		exhausted, err := s.foldGameSessions(tx, nodeID, sessionDeltas, now)
		if err != nil {
			return err
		}
		exhaustedUsers = exhausted
		// OpenVPN events land in the same transaction: the batch
		// dedup above makes the insert exactly-once, and a failed
		// insert rolls the whole batch back so the agent retries.
		if len(ovpnEvents) > 0 {
			if err := tx.CreateInBatches(ovpnEvents, settleBatch).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	// A user whose time pool this fold exhausted loses the identity
	// on every node serving them, so new sessions are refused (plan
	// A: connections already up end on their own).
	for _, uid := range exhaustedUsers {
		s.MarkDirty("game time exhausted", s.nodesForUsers(uid)...)
	}
	for _, b := range batches {
		accepted = append(accepted, b.BatchId)
	}
	return accepted, dup, nil
}

// settleTraffic moves buffered traffic into users and traffic_hourly, applying
// each node's traffic multiplier, and marks active users online.
func (s *Server) settleTraffic() error {
	_, err := s.settle()
	return err
}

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

// handleOnlineIPs records source IPs and enforces ip_limit. Nodes report
// every 20 seconds, so a steady snapshot must not rewrite user rows: only a
// changed IP list is written, and online_at is refreshed in one batch.
func (s *Server) handleOnlineIPs(nodeID string, m *polarisv1.OnlineIPs) {
	banMinutes, _ := strconv.Atoi(s.st.GetSetting("ip_ban_minutes", "0"))
	trusted := parseNetList(s.st.GetSetting("ip_limit_trusted", ""))
	nodeIPs, err := s.ownNodeAddresses()
	if err != nil {
		return
	} // Do not risk banning clients with an incomplete exclusion set.
	allowed := s.nodeUsers(nodeID)
	// Collect first so the users table is read in one query instead of one
	// select per user on every report from every node.
	type report struct {
		id    string
		ips   []string
		seen  []string // ips minus the exclusions below: sighting material
		live  bool
		count int
	}
	var reports []report
	ids := make([]string, 0, len(m.Users))
	for _, u := range m.Users {
		if u == nil {
			continue
		}
		if !allowed[u.UserId] {
			continue // not a user of this node
		}
		ips := normalizedOnlineIPs(u.Ips)
		// Reject malformed nonempty reports without clearing a valid snapshot.
		if len(u.Ips) > 0 && len(ips) == 0 {
			continue
		}
		// Rich OpenVPN session rows ride this same report (newer
		// agents only); keep the latest set per node for the module
		// page's session view. A report without them (old agent)
		// leaves any previous rows to age out on the online window.
		if u.OvpnSessions != nil {
			rows := make([]ovpnRichSession, 0, len(u.OvpnSessions))
			for _, rs := range u.OvpnSessions {
				if rs == nil || rs.VirtualIp == "" {
					continue
				}
				row := ovpnRichSession{
					InboundID: rs.InboundId, CN: rs.Cn, VirtualIP: rs.VirtualIp,
					RealAddr: rs.RealAddr, BytesIn: rs.BytesIn, BytesOut: rs.BytesOut,
					LastSeen: time.Now(),
				}
				if rs.ConnectedSince > 0 {
					row.ConnectedSince = time.Unix(rs.ConnectedSince, 0)
				}
				rows = append(rows, row)
			}
			s.setOVPNSessions(u.UserId, nodeID, rows, time.Now())
		}
		// WireGuard peer session rows ride this same report too
		// (batch 2); same keep-latest-per-node handling.
		if u.WgSessions != nil {
			rows := make([]wgRichSession, 0, len(u.WgSessions))
			for _, rs := range u.WgSessions {
				if rs == nil || rs.PubKey == "" {
					continue
				}
				row := wgRichSession{
					InboundID: rs.InboundId, PubKey: rs.PubKey, VirtualIP: rs.VirtualIp,
					Endpoint: rs.Endpoint, BytesIn: rs.BytesIn, BytesOut: rs.BytesOut,
					LastSeen: time.Now(),
				}
				if rs.LastHandshake > 0 {
					row.LastHandshake = time.Unix(rs.LastHandshake, 0)
				}
				rows = append(rows, row)
			}
			s.setWGSessions(u.UserId, nodeID, rows, time.Now())
		}
		list := s.shared.setNodeIPs(u.UserId, nodeID, ips, time.Now())
		list = normalizedOnlineIPs(list)
		sort.Strings(list)
		counted := 0
		var seen []string
		for _, ip := range list {
			// A Cloudflare edge address is the CDN, not a device: cores that
			// cannot read the visitor's address report one per connection.
			// One of our own nodes is a relay hop or an origin fetch, likewise
			// not a device; counting it would charge the subscriber an extra
			// slot per chained path.
			if cf, _ := cloudflareOwned(ip); !trusted.contains(ip) && !cf && !nodeIPs.contains(ip) {
				counted++
				seen = append(seen, ip)
			}
		}
		reports = append(reports, report{id: u.UserId, ips: list, seen: seen, live: len(ips) > 0, count: counted})
		ids = append(ids, u.UserId)
	}
	if len(reports) == 0 {
		return
	}
	// Read in ID order, in chunks: one statement holds at most settleBatch
	// binds (SQLite's limit), and every multi-row write below then takes row
	// locks in the same order as settlement, so two nodes reporting the same
	// users at once cannot deadlock.
	slices.Sort(ids)
	byID := make(map[string]*store.User, len(ids))
	for start := 0; start < len(ids); start += settleBatch {
		var users []store.User
		if err := s.st.DB.Where("id IN ?", ids[start:min(start+settleBatch, len(ids))]).Find(&users).Error; err != nil {
			return
		}
		for i := range users {
			byID[users[i].ID] = &users[i]
		}
	}
	now := time.Now().UTC()
	// online_at only needs one statement for the whole report, and the IP
	// snapshot only changes when a device connects or disconnects: a steady
	// node report must not rewrite every user row every 20 seconds.
	var live, changed []string
	ipsByUser := map[string][]string{}
	for _, r := range reports {
		user := byID[r.id]
		if user == nil {
			continue
		}
		if !slices.Equal(user.OnlineIPs.V, r.ips) {
			// Stored lists are already normalized and sorted, so this compares
			// the exact value. A NULL column and an empty report both read as
			// empty: only the first (visible) form is ever written.
			changed = append(changed, user.ID)
			ipsByUser[user.ID] = r.ips
		}
		if r.live {
			live = append(live, user.ID)
		}
		if len(r.seen) > 0 {
			s.recordIPSightings(user.ID, r.seen, now)
		}
		if user.IPLimit > 0 && r.count > user.IPLimit {
			if s.alertOnce("ip:"+user.ID, 10*time.Minute) {
				s.audit("system", "user.ip_limit", user.Username, fmt.Sprintf("%d IPs > limit %d: %s", r.count, user.IPLimit, strings.Join(r.ips, ", ")), "")
				s.notify(Event{Kind: "ip_limit", UserID: user.ID, Text: fmt.Sprintf("🚨 用户 %s 同时在线 IP %d 个（不含受信任地址），超过限制 %d", user.Username, r.count, user.IPLimit)})
			}
			if banMinutes > 0 && user.BannedUntil == nil {
				until := now.Add(time.Duration(banMinutes) * time.Minute)
				s.st.DB.Model(&store.User{}).Where("id = ?", user.ID).Update("banned_until", until)
				s.MarkDirty("ip limit ban", s.nodesForUsers(user.ID)...)
			}
		}
	}
	// Write the snapshots after the loop and in ID order. Each chunk also keeps
	// the statement under SQLite's bind limit when many devices change at once.
	for start := 0; start < len(changed); start += settleBatch {
		batch := changed[start:min(start+settleBatch, len(changed))]
		var sb strings.Builder
		sb.WriteString("CASE id")
		args := make([]any, 0, 2*len(batch))
		for _, id := range batch {
			sb.WriteString(" WHEN ? THEN ?")
			// Bind the JSON text directly: the CASE result is assigned to a
			// TEXT column, and the snapshot is always a JSON array.
			args = append(args, id, string(marshalOnlineIPs(ipsByUser[id])))
		}
		sb.WriteString(" END")
		s.warnWrite("online ips", s.st.DB.Model(&store.User{}).Where("id IN ?", batch).
			Update("online_ips", gorm.Expr(sb.String(), args...)).Error)
	}
	// One statement per chunk instead of one per user. Keep the parameter count
	// under SQLite's bind limit, as settlement batches do.
	for start := 0; start < len(live); start += settleBatch {
		batch := live[start:min(start+settleBatch, len(live))]
		s.warnWrite("online timeout", s.st.DB.Model(&store.User{}).Where("id IN ?", batch).Update("online_at", now).Error)
	}
}

// marshalOnlineIPs encodes a snapshot as the JSON text store.JSON writes.
func marshalOnlineIPs(ips []string) []byte {
	if ips == nil {
		ips = []string{}
	}
	b, err := json.Marshal(ips)
	if err != nil {
		return []byte("[]") // cannot happen for []string, but never write NULL
	}
	return b
}

// alertOnce reports whether an alert for key may fire now (once per every,
// across panel instances when Redis is configured).
func (s *Server) alertOnce(key string, every time.Duration) bool {
	return s.shared.once(key, every)
}

// onlineIPWindow is how long a reported source IP counts as online. Agents
// report every 20 seconds and only list users that have connections, so an
// IP that stops being reported is gone after three missed reports.
const onlineIPWindow = 75 * time.Second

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

// netList is a set of IPs / CIDRs (trusted addresses exempt from ip_limit,
// e.g. a home or office egress shared by several devices).
type netList []netip.Prefix

func parseNetList(s string) netList {
	var out netList
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == ' ' || r == '\r' }) {
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(f); err == nil {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

func (l netList) contains(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range l {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// isTagCounter reports a per-inbound / per-outbound counter in a traffic
// delta (see core.TagPrefixInbound).
func isTagCounter(id string) bool {
	return strings.HasPrefix(id, core.TagPrefixInbound) || strings.HasPrefix(id, core.TagPrefixOutbound)
}

// maxCounterTag matches the size of the tag column in tag_traffics and
// tag_traffic_dailies.
const maxCounterTag = 128

// validTagCounter accepts "inbound>>>tag" / "outbound>>>tag" counters whose
// tag is non-empty, valid UTF-8 and fits the tag column.
func validTagCounter(id string) bool {
	_, tag, ok := strings.Cut(id, ">>>")
	return ok && tag != "" && len([]rune(tag)) <= maxCounterTag && utf8.ValidString(tag)
}

// realUsers keeps the rows of real users: chain service accounts carry
// traffic another node already counted for its user (a hop through this
// node), so totals and rankings would count it twice. Per-node views keep
// them, since the hop is load on that node.
func realUsers(q *gorm.DB) *gorm.DB {
	return q.Where("user_id NOT IN (SELECT id FROM users WHERE is_service = ?)", true)
}

// packLimit is a quota without the traffic packs that expire with the
// period (never below what is left without them, nor unlimited by mistake).
func packLimit(limit, extra int64) int64 {
	if extra <= 0 || limit <= extra {
		return limit
	}
	return limit - extra
}
