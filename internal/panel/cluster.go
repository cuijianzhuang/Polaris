package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/store"
	"google.golang.org/protobuf/encoding/protojson"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Several panel instances may share one PostgreSQL database. One of them,
// the leader, holds a lease in the database and runs everything that must
// happen once: scheduled jobs and Telegram polling. The others serve the
// admin UI, subscriptions and agents. When the leader stops renewing, another
// instance takes over within leaseTTL.

const (
	leaseName         = "leader"
	stepdownLeaseName = "leader-stepdown"
	leaseTTL          = 15 * time.Second
	leaseRenew        = 5 * time.Second
	// stepdownTTL is how long a leadership takeover request stays valid.
	stepdownTTL = 30 * time.Second
	// stepdownCooldown keeps a yielding instance out of the lease race for
	// one TTL, so the requester's next round — not the yielder's — claims
	// the lease it just freed.
	stepdownCooldown = leaseTTL
	// leaseQueryTimeout bounds every lease statement. tryLease runs
	// synchronously in New, before the panel listens: an unbounded
	// INSERT ... ON CONFLICT waits indefinitely on a peer's uncommitted
	// row (speculative-insertion wait), and the panel then never opens
	// its port while looking alive to systemd. A timed-out round simply
	// reports "not leader" and the next tick retries.
	leaseQueryTimeout = 3 * time.Second
)

// leaseDB returns the store DB bound to a short deadline for lease
// statements; the caller must invoke the cancel func. The parent is
// deliberately Background, not ctxBG: runLease releases the lease after
// the root ctx is already cancelled, and that write must still go out.
func (s *Server) leaseDB() (*gorm.DB, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), leaseQueryTimeout)
	return s.st.DB.WithContext(ctx), cancel
}

// isLeader reports whether this instance runs the cluster-wide work. A
// SQLite panel is always alone, so always the leader.
func (s *Server) isLeader() bool { return s.leader.Load() }

// tryLease takes or renews the leader lease and reports whether this
// instance holds it. Times come from the database, so instances with
// skewed clocks agree.
func (s *Server) tryLease() bool {
	if s.st.DB.Dialector.Name() != "postgres" {
		return true
	}
	if s.inStepdownCooldown(time.Now()) {
		return false
	}
	db, cancel := s.leaseDB()
	defer cancel()
	if err := db.Exec("INSERT INTO cluster_leases (name, holder, expires_at) VALUES (?, '', now()) ON CONFLICT (name) DO NOTHING", leaseName).Error; err != nil {
		s.log.Warn("leader lease seed failed", "err", err)
		return false
	}
	r := db.Exec("UPDATE cluster_leases SET holder = ?, expires_at = now() + make_interval(secs => ?) WHERE name = ? AND (holder = ? OR expires_at < now())",
		s.procID, leaseTTL.Seconds(), leaseName, s.procID)
	return r.Error == nil && r.RowsAffected == 1
}

// updateLease runs one lease round and logs leadership changes.
func (s *Server) updateLease() {
	s.honorStepdown()
	now := s.tryLease()
	if was := s.leader.Swap(now); was != now {
		if now {
			s.log.Info("this instance is now the leader (runs scheduled jobs and the Telegram bot)", "instance", s.procID)
			s.onLeader()
		} else {
			s.log.Warn("leader lease lost; another instance runs scheduled jobs now", "instance", s.procID)
		}
	}
}

// onLeader runs once each time this instance becomes the leader.
func (s *Server) onLeader() {
	s.requeueStaleWebhooks()
	// Unfinished staged upgrades are reconciled against the state
	// nodes actually report, so a restart never leaves one wedged.
	s.reconcileRollouts()
}

// runLease keeps the lease renewed until ctx ends, then releases it so
// another instance takes over at once.
func (s *Server) runLease(ctx context.Context) {
	t := time.NewTicker(leaseRenew)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if s.isLeader() && s.st.DB.Dialector.Name() == "postgres" {
				db, cancel := s.leaseDB()
				db.Exec("UPDATE cluster_leases SET expires_at = now() WHERE name = ? AND holder = ?", leaseName, s.procID)
				cancel()
			}
			s.leader.Store(false)
			s.memberLeave()
			return
		case <-t.C:
			s.updateLease()
			s.memberTouch()
		}
	}
}

// shouldStepDown decides whether the current leader yields to a takeover
// request (see haTakeLeader): the request must exist, still be live, and
// name another instance as the requester. It is a pure function of the
// request row so the handover rules are testable without a cluster.
func shouldStepDown(holder string, expiresAt time.Time, self string, now time.Time, leader bool) bool {
	if !leader || holder == "" || holder == self {
		return false
	}
	return expiresAt.After(now)
}

// inStepdownCooldown reports whether tryLease must stay out of the race:
// this instance yielded recently and the requester has not claimed the
// freed lease yet.
func (s *Server) inStepdownCooldown(now time.Time) bool {
	until := s.stepdownUntil.Load()
	return until > 0 && now.UnixNano() < until
}

// honorStepdown yields the lease when another instance has asked to take
// over. It runs at the top of each lease round, before the renewal: the
// leader expires its own lease row at once, consumes the request and sits
// out one TTL. The requester claims the freed lease on its own round, so
// the handover completes within a couple of ticks without either side
// restarting. The request names who wants the lease, not who must give it
// up, so a leader that was not the intended target honors it the same way.
func (s *Server) honorStepdown() {
	if !s.isLeader() || s.st.DB.Dialector.Name() != "postgres" {
		return
	}
	db, cancel := s.leaseDB()
	defer cancel()
	var row store.ClusterLease
	if err := db.Where("name = ?", stepdownLeaseName).First(&row).Error; err != nil {
		return
	}
	// Times come from the database, as in tryLease, so instances with
	// skewed clocks agree on whether the request is still live.
	var now time.Time
	if err := db.Raw("SELECT now()").Scan(&now).Error; err != nil {
		return
	}
	if !shouldStepDown(row.Holder, row.ExpiresAt, s.procID, now, true) {
		return
	}
	db.Exec("UPDATE cluster_leases SET expires_at = now() WHERE name = ? AND holder = ?", leaseName, s.procID)
	db.Exec("DELETE FROM cluster_leases WHERE name = ? AND holder = ?", stepdownLeaseName, row.Holder)
	s.stepdownUntil.Store(time.Now().Add(stepdownCooldown).UnixNano())
	s.leader.Store(false)
	s.log.Info("leader lease yielded on request; the requesting instance takes over", "instance", s.procID, "to", row.Holder)
}

// requestLeaderTakeover records this instance's wish to lead as a
// short-lived row in cluster_leases naming this process. Whoever leads
// honors it on their next lease round (see honorStepdown); the row
// expires on its own, so a request nobody honors leaves nothing behind.
func (s *Server) requestLeaderTakeover() error {
	db, cancel := s.leaseDB()
	defer cancel()
	return db.Exec("INSERT INTO cluster_leases (name, holder, expires_at) VALUES (?, ?, now() + make_interval(secs => ?)) "+
		"ON CONFLICT (name) DO UPDATE SET holder = EXCLUDED.holder, expires_at = EXCLUDED.expires_at",
		stepdownLeaseName, s.procID, stepdownTTL.Seconds()).Error
}

// --- agents connected to other instances ---

// clusterHub implements hubRemote over the cluster bus and agent_presences.
type clusterHub struct {
	s   *Server
	bus *clusterBus

	mu      sync.Mutex
	waiting map[string]chan cmdResult // forwarded commands by id
	seenAt  time.Time                 // presence cache
	present map[string]bool           // nodes with a live stream on another instance
}

type specNotice struct {
	Node string `json:"node"`
	Rev  int64  `json:"rev"`
}

type cmdRequest struct {
	ID      string            `json:"id"`
	Node    string            `json:"node"`
	Kind    string            `json:"kind"`
	Args    map[string]string `json:"args,omitempty"`
	Timeout time.Duration     `json:"timeout"`
}

type cmdResult struct {
	ID     string          `json:"id"`
	To     string          `json:"to"`
	Result json.RawMessage `json:"result,omitempty"` // protojson CommandResult
	Error  string          `json:"error,omitempty"`
}

// presenceTTL: an instance that stops refreshing a presence row (crash) no
// longer counts as holding the node after this long. Agents send heartbeats
// every few seconds; rows are refreshed every presenceTouch.
const (
	presenceTTL   = 45 * time.Second
	presenceTouch = 15 * time.Second
)

func newClusterHub(s *Server, bus *clusterBus) *clusterHub {
	c := &clusterHub{s: s, bus: bus, waiting: map[string]chan cmdResult{}}
	bus.subscribe("spec", func(_ string, data []byte) {
		var n specNotice
		if json.Unmarshal(data, &n) == nil && s.hub.Local(n.Node) {
			s.hub.notifyLocal(n.Node, n.Rev)
		}
	})
	bus.subscribe("kick", func(from string, data []byte) {
		var node string
		if from != s.procID && json.Unmarshal(data, &node) == nil {
			s.hub.mu.Lock()
			if conn, ok := s.hub.conns[node]; ok {
				delete(s.hub.conns, node)
				close(conn.done)
			}
			s.hub.mu.Unlock()
		}
	})
	bus.subscribe("cmd", func(from string, data []byte) {
		var r cmdRequest
		if json.Unmarshal(data, &r) != nil || !s.hub.Local(r.Node) {
			return
		}
		res := cmdResult{ID: r.ID, To: from}
		out, err := s.hub.commandLocal(s.ctxBG(), r.Node, r.Kind, r.Args, r.Timeout)
		if err != nil {
			res.Error = err.Error()
		} else {
			res.Result, _ = protojson.Marshal(out)
		}
		_ = bus.publish("cmd-result", res)
	})
	bus.subscribe("cmd-result", func(_ string, data []byte) {
		var r cmdResult
		if json.Unmarshal(data, &r) != nil || r.To != s.procID {
			return
		}
		c.mu.Lock()
		ch := c.waiting[r.ID]
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- r:
			default:
			}
		}
	})
	return c
}

func (c *clusterHub) online(nodeID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.seenAt) > 2*time.Second {
		var rows []store.AgentPresence
		c.s.st.DB.Where("instance_id <> ? AND seen_at > ?", c.s.procID, time.Now().UTC().Add(-presenceTTL)).Find(&rows)
		c.present = map[string]bool{}
		for _, r := range rows {
			c.present[r.NodeID] = true
		}
		c.seenAt = time.Now()
	}
	return c.present[nodeID]
}

func (c *clusterHub) notifySpec(nodeID string, rev int64) {
	_ = c.bus.publish("spec", specNotice{Node: nodeID, Rev: rev})
}

func (c *clusterHub) kick(nodeID string) {
	_ = c.bus.publish("kick", nodeID)
}

func (c *clusterHub) command(ctx context.Context, nodeID, kind string, args map[string]string, timeout time.Duration) (*polarisv1.CommandResult, error) {
	id := store.NewID()
	ch := make(chan cmdResult, 1)
	c.mu.Lock()
	c.waiting[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
	}()
	if err := c.bus.publish("cmd", cmdRequest{ID: id, Node: nodeID, Kind: kind, Args: args, Timeout: timeout}); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second) // the holder waits timeout for the agent
	defer cancel()
	select {
	case r := <-ch:
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
		var out polarisv1.CommandResult
		if err := protojson.Unmarshal(r.Result, &out); err != nil {
			return nil, err
		}
		return &out, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", errAgentNoAnswer, ctx.Err())
	}
}

// presenceUp records that this instance holds the node's stream.
func (s *Server) presenceUp(nodeID string) {
	if s.hub.remote == nil {
		return
	}
	s.warnWrite("agent presence", s.st.DB.Clauses(clause.OnConflict{UpdateAll: true}).Create(&store.AgentPresence{NodeID: nodeID, InstanceID: s.procID, SeenAt: time.Now().UTC()}).Error)
}

// presenceTouch refreshes the row on heartbeats, at most every presenceTouch.
func (s *Server) presenceTouch(nodeID string) {
	if s.hub.remote == nil {
		return
	}
	s.presMu.Lock()
	due := time.Since(s.presAt[nodeID]) >= presenceTouch
	if due {
		s.presAt[nodeID] = time.Now()
	}
	s.presMu.Unlock()
	if due {
		s.warnWrite("agent presence", s.st.DB.Clauses(clause.OnConflict{UpdateAll: true}).Create(&store.AgentPresence{NodeID: nodeID, InstanceID: s.procID, SeenAt: time.Now().UTC()}).Error)
	}
}

// presenceDown drops this instance's row once the node's stream is gone
// from it (a newer stream on another instance keeps its own row).
func (s *Server) presenceDown(nodeID string) {
	if s.hub.remote == nil || s.hub.Local(nodeID) {
		return
	}
	s.presMu.Lock()
	delete(s.presAt, nodeID)
	s.presMu.Unlock()
	s.st.DB.Where("node_id = ? AND instance_id = ?", nodeID, s.procID).Delete(&store.AgentPresence{})
}

// shareNodeChanges tells the other instances, at most every 2 seconds, that
// the node list changed here (their admin pages refresh from the database).
func (s *Server) shareNodeChanges(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if s.rtShare.Swap(false) {
				_ = s.bus.publish("nodes", nil)
			}
		}
	}
}

// shareHeartbeatState stores what only the instance holding a node's stream
// knows (install progress, users under a speed limit) for the others, at most
// every 5 seconds per node unless force (a progress step finished or failed).
func (s *Server) shareHeartbeatState(nodeID, kind string, v any, force bool) {
	if s.hub.remote == nil {
		return
	}
	k := kind + ":" + nodeID
	s.presMu.Lock()
	due := force || time.Since(s.shareAt[k]) >= 5*time.Second
	if due {
		s.shareAt[k] = time.Now()
	}
	s.presMu.Unlock()
	if due {
		_ = s.eph.put("hb:"+k, v, 15*time.Minute)
	}
}

// remoteHeartbeatState reads what another instance shared for a node.
func (s *Server) remoteHeartbeatState(nodeID, kind string, v any) bool {
	if s.hub.remote == nil || s.hub.Local(nodeID) {
		return false
	}
	return s.eph.get("hb:"+kind+":"+nodeID, v)
}
