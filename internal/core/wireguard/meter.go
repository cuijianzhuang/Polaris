package wireguard

import (
	"context"
	"sort"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Metering and sessions (design wireguard-mesh §5, batch 2). The
// kernel peer table is the only source: each peer carries
// cumulative receive / transmit counters and a last-handshake
// timestamp. There is no event feed (unlike OpenVPN's management
// interface), so CollectTraffic polls the counters on the agent's
// traffic cadence and books the difference against the baseline it
// keeps here. The baseline discipline is fixed:
//
//   - First sighting of a peer only pins the baseline; nothing is
//     booked (the counters may cover traffic from before this
//     agent started, which the panel never saw the start of).
//   - A counter that goes backwards (interface rebuilt, node
//     rebooted, peer re-created) is treated as reset to zero: the
//     current value itself is the delta since the reset.
//   - A peer that disappears was already booked up to the last
//     read — deltas are incremental, so there is nothing left to
//     settle; its baseline is simply dropped. If it reappears it
//     starts from a fresh baseline like any first sighting.

// wgOnlineWindow is how old a peer's latest handshake may be for
// the peer to count as online (design §5: 180s — WireGuard rekeys
// well inside that while traffic flows, and a silent peer's keys
// expire around it).
const wgOnlineWindow = 180 * time.Second

// peerBase is one peer's last-seen cumulative kernel counters.
type peerBase struct {
	rx uint64 // received from the peer (user upload)
	tx uint64 // transmitted to the peer (user download)
}

// counterDelta is the booked growth between two cumulative reads:
// plain subtraction, or the current value itself when the counter
// went backwards (reset to zero and regrown).
func counterDelta(cur, prev uint64) uint64 {
	if cur >= prev {
		return cur - prev
	}
	return cur
}

func (a *Adapter) instances() []*instance {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].iface < out[j].iface })
	return out
}

// CollectTraffic reads every interface's peer table and returns
// the per-user, per-inbound deltas since the previous call. A
// failed read of one interface skips that interface this round
// (its baselines stay pinned, so the next successful read books
// the whole interval — never a double count, never a loss).
func (a *Adapter) CollectTraffic(ctx context.Context) ([]model.TrafficDelta, error) {
	type key struct{ user, inbound string }
	acc := map[key]*model.TrafficDelta{}
	live := map[string]bool{}
	for _, inst := range a.instances() {
		live[inst.iface] = true
		states, err := a.ops.Peers(ctx, inst.iface)
		if err != nil {
			continue
		}
		a.mu.Lock()
		base := a.meter[inst.iface]
		if base == nil {
			base = map[string]peerBase{}
			a.meter[inst.iface] = base
		}
		seen := map[string]bool{}
		for _, st := range states {
			owner, ok := inst.owners[st.PublicKey]
			if !ok {
				continue // not a panel peer (or no longer in the spec)
			}
			seen[st.PublicKey] = true
			prev, known := base[st.PublicKey]
			base[st.PublicKey] = peerBase{rx: st.ReceiveBytes, tx: st.TransmitBytes}
			if !known {
				continue // first sighting: pin the baseline only
			}
			up := counterDelta(st.ReceiveBytes, prev.rx)
			down := counterDelta(st.TransmitBytes, prev.tx)
			if up == 0 && down == 0 {
				continue
			}
			k := key{owner.userID, inst.inboundID}
			d := acc[k]
			if d == nil {
				d = &model.TrafficDelta{UserID: owner.userID, InboundID: inst.inboundID}
				acc[k] = d
			}
			d.Up += int64(up)
			d.Down += int64(down)
		}
		// Peers gone from the table were booked up to the last
		// read; drop their baselines so a reappearing peer starts
		// from a fresh first-sighting baseline.
		for pub := range base {
			if !seen[pub] {
				delete(base, pub)
			}
		}
		a.mu.Unlock()
	}
	// Interfaces the spec no longer carries lose their baselines.
	a.mu.Lock()
	for iface := range a.meter {
		if !live[iface] {
			delete(a.meter, iface)
		}
	}
	a.mu.Unlock()
	out := make([]model.TrafficDelta, 0, len(acc))
	for _, d := range acc {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UserID != out[j].UserID {
			return out[i].UserID < out[j].UserID
		}
		return out[i].InboundID < out[j].InboundID
	})
	return out, nil
}

// peerOnline reports whether a peer state counts as online: it has
// handshaked at least once and the handshake is no older than
// wgOnlineWindow (a future timestamp from clock skew counts as
// fresh).
func peerOnline(st PeerState, now time.Time) bool {
	return !st.LastHandshake.IsZero() && now.Sub(st.LastHandshake) <= wgOnlineWindow
}

// OnlineIPs lists the tunnel addresses of the peers currently
// online, per user — the same online definition as the session
// rows, so the panel's online views agree.
func (a *Adapter) OnlineIPs(ctx context.Context) (map[string][]string, error) {
	now := time.Now()
	out := map[string][]string{}
	for _, inst := range a.instances() {
		states, err := a.ops.Peers(ctx, inst.iface)
		if err != nil {
			continue
		}
		for _, st := range states {
			owner, ok := inst.owners[st.PublicKey]
			if !ok || !peerOnline(st, now) {
				continue
			}
			out[owner.userID] = append(out[owner.userID], owner.virtualIP)
		}
	}
	for u := range out {
		sort.Strings(out[u])
	}
	return out, nil
}

// OnlineWGSessions implements core.WGSessionSource: one row per
// online peer, with the kernel's cumulative counters (the panel
// derives live rates from successive reports) and last handshake.
func (a *Adapter) OnlineWGSessions(ctx context.Context) ([]model.WGSession, error) {
	now := time.Now()
	var out []model.WGSession
	for _, inst := range a.instances() {
		states, err := a.ops.Peers(ctx, inst.iface)
		if err != nil {
			continue
		}
		for _, st := range states {
			owner, ok := inst.owners[st.PublicKey]
			if !ok || !peerOnline(st, now) {
				continue
			}
			out = append(out, model.WGSession{
				UserID:        owner.userID,
				InboundID:     inst.inboundID,
				PubKey:        st.PublicKey,
				VirtualIP:     owner.virtualIP,
				Endpoint:      st.Endpoint,
				BytesIn:       st.ReceiveBytes,
				BytesOut:      st.TransmitBytes,
				LastHandshake: st.LastHandshake.Unix(),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].InboundID != out[j].InboundID {
			return out[i].InboundID < out[j].InboundID
		}
		return out[i].PubKey < out[j].PubKey
	})
	return out, nil
}
