package agent

import (
	"sort"
	"strings"
	"sync"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Game session metering (design game-acceleration D6). The bookkeeping
// lives in the agent, one layer above the cores, because a session is
// a property of an identity on this node, not of one core process:
//
//   - Session opens are authoritative from the core's authentication
//     callbacks (core.GameSessionSource): every connection that gets
//     established authenticated once, so a connection that lives and
//     dies between two online polls still opens — and bills — a
//     session. Short sessions are never missed.
//   - The core's /online connection counts only calibrate: they set
//     the live connection count (the weighting) and close a session
//     when the count reaches zero. A count for an identity with no
//     session and no auth events opens one too — that is the
//     agent-restart case, where connections predate the bookkeeper.
//   - Accrual uses monotonic clock readings (time.Time differences),
//     weighted by the live connection count: two parallel connections
//     accrue two seconds per wall second.
//   - A session's id is unique per node across agent restarts
//     (node id + random id): a restarted agent's sessions never
//     collide with the panel's rows for the previous process, whose
//     unreported tail the panel closes as agent_lost.
//
// Deltas are cumulative running totals (see the GameSessionDelta
// proto comment), emitted on the traffic-collection cadence and
// riding the persistent traffic queue, so the panel's batch-level
// deduplication covers them exactly once.

type gameSession struct {
	id       string
	identity string
	conns    int
	peak     int
	accrued  float64 // connection-weighted seconds, monotonic-clock based
	lastTick time.Time
	seq      uint64
	emitted  int64 // cumulative seconds last emitted
	closed   bool
}

type gameSessions struct {
	mu     sync.Mutex
	nodeID string
	open   map[string]*gameSession // identity -> session
	done   []*gameSession          // closed, final delta not yet emitted
}

func newGameSessions(nodeID string) *gameSessions {
	return &gameSessions{nodeID: nodeID, open: map[string]*gameSession{}}
}

func isGameIdentity(id string) bool {
	return strings.HasSuffix(id, "#game")
}

// gameTimeSupported reports whether this build may advertise
// game-time-v1: session metering feeds exclusively on the hysteria
// core's auth callbacks and /online counts, so without that core
// compiled in the capability would be a lie (design §3: the agent
// advertises a gated feature only when the gate condition actually
// holds).
func gameTimeSupported() bool {
	return gameTimeCorePresent(core.Types())
}

// gameTimeCorePresent is the pure gate predicate, split out for tests.
func gameTimeCorePresent(types []model.CoreType) bool {
	for _, t := range types {
		if t == model.CoreHysteria {
			return true
		}
	}
	return false
}

func (g *gameSessions) openLocked(identity string, now time.Time) *gameSession {
	s := &gameSession{
		id:       g.nodeID + "-" + store.NewID(),
		identity: identity,
		conns:    1,
		peak:     1,
		lastTick: now,
	}
	g.open[identity] = s
	return s
}

func (g *gameSessions) accrueLocked(now time.Time) {
	for _, s := range g.open {
		if now.After(s.lastTick) {
			w := s.conns
			if w < 1 {
				w = 1
			}
			s.accrued += now.Sub(s.lastTick).Seconds() * float64(w)
			s.lastTick = now
		}
	}
}

func (g *gameSessions) closeLocked(s *gameSession) {
	if s.accrued < 1 {
		// The connection demonstrably existed; at the panel's
		// per-session minute granularity it bills the minimum unit
		// like every other session.
		s.accrued = 1
	}
	s.closed = true
	delete(g.open, s.identity)
	g.done = append(g.done, s)
}

// observe folds one round of core signals into the bookkeeping:
// events are auth-callback counts since the last round, counts the
// live connection counts (meaningful only when countsOK — a failed
// /online fetch skips calibration entirely rather than closing
// sessions on missing evidence).
func (g *gameSessions) observe(events, counts map[string]int, countsOK bool, now time.Time) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.accrueLocked(now)
	// Sessions open at the start of this round are the only ones
	// calibration may close: a session opened by this round's events
	// may legitimately be missing from a counts snapshot taken an
	// instant earlier, and closing it now would split one connection
	// into two sessions at the next round.
	preExisting := make(map[string]bool, len(g.open))
	for id := range g.open {
		preExisting[id] = true
	}
	for id, n := range events {
		if n <= 0 || !isGameIdentity(id) {
			continue
		}
		s := g.open[id]
		if s == nil {
			s = g.openLocked(id, now)
			s.conns = n
		} else {
			s.conns += n
		}
		if s.conns > s.peak {
			s.peak = s.conns
		}
	}
	if !countsOK {
		return
	}
	for id, c := range counts {
		if c <= 0 || !isGameIdentity(id) {
			continue
		}
		s := g.open[id]
		if s == nil {
			// Connected before the bookkeeper existed (agent
			// restart): start metering from now under a fresh
			// session id.
			s = g.openLocked(id, now)
		}
		s.conns = c
		if c > s.peak {
			s.peak = c
		}
	}
	for id, s := range g.open {
		if preExisting[id] && counts[id] <= 0 {
			g.closeLocked(s)
		}
	}
}

// deltas returns the session deltas to attach to the next traffic
// batch: one per open session whose cumulative whole seconds advanced
// since its last emitted delta, plus the final delta of every session
// closed since. Closed sessions are dropped after their final delta.
func (g *gameSessions) deltas(now time.Time) []*polarisv1.GameSessionDelta {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.accrueLocked(now)
	var out []*polarisv1.GameSessionDelta
	emit := func(s *gameSession, force bool) {
		cum := int64(s.accrued)
		if !force && cum <= s.emitted {
			return
		}
		s.seq++
		s.emitted = cum
		out = append(out, &polarisv1.GameSessionDelta{
			SessionId:   s.id,
			Identity:    s.identity,
			Seconds:     cum,
			Conns:       int32(s.conns),
			PeakConns:   int32(s.peak),
			Closed:      s.closed,
			CollectedAt: now.Unix(),
			Seq:         s.seq,
		})
	}
	for _, s := range g.open {
		emit(s, false)
	}
	for _, s := range g.done {
		emit(s, true)
	}
	g.done = nil
	sort.Slice(out, func(i, j int) bool { return out[i].SessionId < out[j].SessionId })
	return out
}
