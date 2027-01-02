package panel

import (
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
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
