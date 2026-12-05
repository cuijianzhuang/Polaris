package core

import (
	"hash/fnv"
	"sort"
	"sync"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// DestStatsSource is implemented by adapters that can observe individual
// connections and therefore feed destination-shape aggregation (batch 1:
// mihomo via its /connections sampling). The agent drains finished hour
// buckets through it and advertises the capability in CoreState.
type DestStatsSource interface {
	// CollectDestStats returns and drops every hour bucket finished
	// before now.
	CollectDestStats(now time.Time) []model.DestHourStat
	// DestStatsEnabled reports whether aggregation is live on this
	// adapter, for the CoreState capability bit.
	DestStatsEnabled() bool
}

// destSetCap bounds one (user, hour) dedup set: 4096 hashes × 8B ≈ 32KB
// per user-hour. Past the cap the set stops growing and the bucket is
// marked saturated, so the distinct count becomes a lower bound — the
// panel's thresholds are calibrated with that floor semantics in mind.
const destSetCap = 4096

type destBucketKey struct {
	user string
	hour int64 // unix seconds, UTC hour boundary
}

type destBucket struct {
	dst       map[uint64]struct{}
	saturated bool
	conns     int64
	udp       int64
}

// DestAggregator accumulates per-(user, UTC hour) connection-shape
// counts on the node: how many distinct destinations a user's new
// connections fanned out to, split by UDP. Callers feed it one
// observation per *new* connection (they own connection identity /
// dedup); the aggregator owns hour bucketing and the destination dedup
// set. Buckets live in memory only: an agent restart loses the current
// hour, which the panel-side persistence check tolerates (a missing
// hour simply does not count toward the sustained-shape threshold).
type DestAggregator struct {
	mu      sync.Mutex
	buckets map[destBucketKey]*destBucket
	approx  bool
}

func NewDestAggregator() *DestAggregator {
	return &DestAggregator{buckets: map[destBucketKey]*destBucket{}}
}

// MarkApprox flags every bucket this aggregator produces as
// approximately attributed (batch 2: a source that cannot name the user
// on a connection and credits by unique source-IP ownership instead).
// Call once at construction; the panel keeps the weaker evidence
// labelled as such.
func (a *DestAggregator) MarkApprox() { a.approx = true }

func hashDst(dst string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(dst))
	return h.Sum64()
}

// Observe records one new connection by userID to dst (an IP literal, or
// a hostname when the core reports no IP — it is hashed either way and
// never stored). An empty dst still counts the connection itself.
func (a *DestAggregator) Observe(userID, dst string, udp bool, now time.Time) {
	if userID == "" {
		return
	}
	key := destBucketKey{user: userID, hour: now.UTC().Truncate(time.Hour).Unix()}
	a.mu.Lock()
	defer a.mu.Unlock()
	b := a.buckets[key]
	if b == nil {
		b = &destBucket{dst: map[uint64]struct{}{}}
		a.buckets[key] = b
	}
	b.conns++
	if udp {
		b.udp++
	}
	if dst == "" {
		return
	}
	h := hashDst(dst)
	if _, ok := b.dst[h]; ok {
		return
	}
	if len(b.dst) >= destSetCap {
		b.saturated = true
		return
	}
	b.dst[h] = struct{}{}
}

// Drain returns the aggregates for every bucket whose hour has finished
// before now (hour start strictly before the current hour) and drops
// them, sorted by (hour, user) for deterministic delivery. The current
// hour's bucket stays: it is still accumulating.
func (a *DestAggregator) Drain(now time.Time) []model.DestHourStat {
	cur := now.UTC().Truncate(time.Hour).Unix()
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []model.DestHourStat
	for k, b := range a.buckets {
		if k.hour >= cur {
			continue
		}
		out = append(out, model.DestHourStat{
			UserID:         k.user,
			HourStart:      k.hour,
			DistinctDstIPs: int64(len(b.dst)),
			Connections:    b.conns,
			UDPConnections: b.udp,
			Saturated:      b.saturated,
			Approx:         a.approx,
		})
		delete(a.buckets, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].HourStart != out[j].HourStart {
			return out[i].HourStart < out[j].HourStart
		}
		return out[i].UserID < out[j].UserID
	})
	return out
}
