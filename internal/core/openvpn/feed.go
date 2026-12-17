package openvpn

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Metering feed (design openvpn-module batch 2): a persistent
// management connection per daemon delivering bytecount events and
// client connect / disconnect notifications, so per-user totals are
// credited from the daemon's own counters — including the final
// counters of a disconnecting client — rather than scraped from
// logs. When the feed is down, CollectTraffic falls back to status
// polling with its own baselines.

type finalEvent struct {
	cn       string
	cum      [2]uint64 // session totals at disconnect
	credited [2]uint64 // what bytecount deltas already credited
}

type meterState struct {
	mu         sync.Mutex
	live       bool
	cnOf       map[int]string
	cum        map[int][2]uint64
	credited   map[int][2]uint64
	finals     []finalEvent
	statusBase map[string][2]uint64
	// events buffers connect events captured from the feed's
	// ESTABLISHED notifications until DrainOVPNEvents takes them
	// (disconnect / auth_failed arrive via the hook logs instead —
	// see events.go). UserID / InboundID are resolved at drain
	// time against the instance's then-current user map.
	events []model.OVPNEvent
}

// maxBufferedEvents bounds the per-instance event buffer: a node
// whose agent stops draining (panel unreachable for days) must not
// grow memory without limit; the oldest events drop first.
const maxBufferedEvents = 1024

func (m *meterState) addEvent(ev model.OVPNEvent) {
	m.events = append(m.events, ev)
	if len(m.events) > maxBufferedEvents {
		m.events = m.events[len(m.events)-maxBufferedEvents:]
	}
}

func newMeterState() *meterState {
	return &meterState{
		cnOf:       map[int]string{},
		cum:        map[int][2]uint64{},
		credited:   map[int][2]uint64{},
		statusBase: map[string][2]uint64{},
	}
}

// feed is one instance's management event loop.
type feed struct {
	inst   *instance
	cancel context.CancelFunc
}

func (a *Adapter) startFeed(inst *instance) {
	if inst.meter == nil {
		inst.meter = newMeterState()
	}
	if inst.feedCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	inst.feedCancel = cancel
	go a.feedLoop(ctx, inst)
}

func (a *Adapter) stopFeed(inst *instance) {
	if inst.feedCancel != nil {
		inst.feedCancel()
		inst.feedCancel = nil
	}
}

func (a *Adapter) feedLoop(ctx context.Context, inst *instance) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if err := a.feedConn(ctx, inst); err != nil {
			inst.meter.mu.Lock()
			inst.meter.live = false
			// Re-baseline the status fallback so the switch between
			// sources never double counts.
			inst.meter.statusBase = map[string][2]uint64{}
			inst.meter.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 10*time.Second {
			backoff *= 2
		}
	}
}

// feedConn runs one management session until it breaks: it dials
// the instance's one management connection, subscribes to bytecount
// events, publishes the session for status polls and kills
// (statusFor / killFor), and lets the session pump route the async
// notifications to the metering handler. The connection is held for
// the session's whole life — the daemon serves no second client
// meanwhile, which is precisely why everything else must ride this
// connection instead of dialling.
func (a *Adapter) feedConn(ctx context.Context, inst *instance) error {
	h := &notifyHandler{m: inst.meter}
	sess, err := dialSession(inst.dir, h.handle)
	if err != nil {
		return err
	}
	inst.setSession(sess)
	defer func() {
		inst.setSession(nil)
		sess.close()
		inst.meter.mu.Lock()
		inst.meter.live = false
		inst.meter.mu.Unlock()
	}()
	if _, err := sess.command("bytecount 5", false); err != nil {
		return err
	}
	// Re-baseline metering on every (re)connect: while the feed was
	// down, CollectTraffic's status-polling fallback may already
	// have credited part of the outage window, and the bytecount
	// path — whose credited marks still predate the outage — would
	// credit that window a second time. One status read re-syncs
	// the marks to the daemon's current counters.
	rebaselineMeter(inst.meter, inst)
	inst.meter.mu.Lock()
	inst.meter.live = true
	inst.meter.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil
	case <-sess.done:
		return errors.New("openvpn mgmt: session closed")
	}
}

// notifyHandler consumes the asynchronous ">" notifications of one
// management session: per-client bytecount events plus the client
// connect / disconnect ENV blocks. Only the session pump calls it,
// always from the same goroutine, so the capture state needs no
// lock of its own; the meter state it writes is mutex-guarded.
type notifyHandler struct {
	m *meterState

	capCID    int
	capFinal  bool
	capEnv    map[string]string
	capturing bool
}

func (h *notifyHandler) handle(line string) {
	m := h.m
	switch {
	case strings.HasPrefix(line, ">BYTECOUNT_CLI:"):
		// Server mode reports per-client counters as
		// >BYTECOUNT_CLI:<cid>,<bytes_in>,<bytes_out>. (The plain
		// >BYTECOUNT: form is the point-to-point aggregate with no
		// client id; it cannot be attributed to a user and the
		// daemon never sends it in server mode — a parser keyed on
		// it meters nothing, which is how this feed originally
		// recorded zero traffic against a healthy daemon.)
		f := strings.Split(strings.TrimPrefix(line, ">BYTECOUNT_CLI:"), ",")
		if len(f) == 3 {
			cid, e1 := strconv.Atoi(f[0])
			inB, e2 := strconv.ParseUint(f[1], 10, 64)
			outB, e3 := strconv.ParseUint(f[2], 10, 64)
			if e1 == nil && e2 == nil && e3 == nil {
				m.mu.Lock()
				m.cum[cid] = [2]uint64{inB, outB}
				m.mu.Unlock()
			}
		}
	case strings.HasPrefix(line, ">CLIENT:ESTABLISHED,"):
		h.capCID, _ = strconv.Atoi(strings.Split(strings.TrimPrefix(line, ">CLIENT:ESTABLISHED,"), ",")[0])
		h.capFinal, h.capEnv, h.capturing = false, map[string]string{}, true
	case strings.HasPrefix(line, ">CLIENT:DISCONNECT,"):
		h.capCID, _ = strconv.Atoi(strings.Split(strings.TrimPrefix(line, ">CLIENT:DISCONNECT,"), ",")[0])
		h.capFinal, h.capEnv, h.capturing = true, map[string]string{}, true
	case strings.HasPrefix(line, ">CLIENT:ENV,"):
		if !h.capturing {
			return
		}
		kv := strings.TrimPrefix(line, ">CLIENT:ENV,")
		if kv == "END" {
			h.capturing = false
			cn := h.capEnv["common_name"]
			if cn == "" {
				return
			}
			m.mu.Lock()
			if h.capFinal {
				inB, _ := strconv.ParseUint(h.capEnv["bytes_in"], 10, 64)
				outB, _ := strconv.ParseUint(h.capEnv["bytes_out"], 10, 64)
				m.finals = append(m.finals, finalEvent{
					cn: cn, cum: [2]uint64{inB, outB}, credited: m.credited[h.capCID],
				})
				// No disconnect EVENT is recorded here: on the
				// real daemon this notification only fires with
				// --management-client-auth (deferred management
				// auth), which Polaris deliberately does not use —
				// disconnect events come from the client-disconnect
				// hook instead (events.go). The finals above stay
				// as a metering belt-and-braces for daemons that
				// do emit it.
				delete(m.cnOf, h.capCID)
				delete(m.cum, h.capCID)
				delete(m.credited, h.capCID)
			} else {
				m.cnOf[h.capCID] = cn
				m.addEvent(model.OVPNEvent{
					Kind: model.OVPNEventConnect, CN: cn,
					RemoteIP: h.capEnv["untrusted_ip"], VirtualIP: h.capEnv["ifconfig_pool_remote_ip"],
					At: time.Now().UTC(),
				})
			}
			m.mu.Unlock()
		} else if k, v, ok := strings.Cut(kv, "="); ok {
			h.capEnv[k] = v
		}
	}
}

// rebaselineMeter re-syncs one instance's bytecount marks from a
// fresh status read when the feed (re)connects. Connections the
// daemon still lists get cum and credited both set to the status
// counters (nothing before this instant is credited again, by
// either source); connections it no longer lists are dropped, so a
// stale cid cannot leak into a later connection reusing it. When
// the status read fails, existing entries are simply baselined at
// their last bytecount values — the double count is prevented
// either way, only the stale-entry cleanup is skipped.
func rebaselineMeter(m *meterState, inst *instance) {
	conns, err := statusFor(inst)
	applyRebaseline(m, conns, err)
}

func applyRebaseline(m *meterState, conns []mgmtClientConn, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		for cid, cur := range m.cum {
			m.credited[cid] = cur
		}
		return
	}
	byCN := map[string][2]uint64{}
	for _, cc := range conns {
		byCN[cc.CN] = [2]uint64{cc.BytesIn, cc.BytesOut}
	}
	for cid, cn := range m.cnOf {
		cur, ok := byCN[cn]
		if !ok {
			delete(m.cnOf, cid)
			delete(m.cum, cid)
			delete(m.credited, cid)
			continue
		}
		m.cum[cid] = cur
		m.credited[cid] = cur
	}
	// Bytecount may have raced ahead of ESTABLISHED for a cid whose
	// CN is not known yet: baseline it like the others.
	for cid, cur := range m.cum {
		if _, known := m.cnOf[cid]; !known {
			m.credited[cid] = cur
		}
	}
}

func pairDelta(prev, cur [2]uint64) (uint64, uint64) {
	d := func(p, c uint64) uint64 {
		if c >= p {
			return c - p
		}
		return c
	}
	return d(prev[0], cur[0]), d(prev[1], cur[1])
}

// collectInstance folds one instance's pending counters into add.
func (a *Adapter) collectInstance(ctx context.Context, inst *instance, add func(uid string, up, down uint64)) {
	if inst.meter == nil {
		return
	}
	m := inst.meter
	m.mu.Lock()
	for cid, cur := range m.cum {
		cn := m.cnOf[cid]
		if cn == "" {
			continue
		}
		prev, known := m.credited[cid]
		if !known {
			m.credited[cid] = cur // baseline only
			continue
		}
		up, down := pairDelta(prev, cur)
		m.credited[cid] = cur
		if uid := inst.users[cn]; uid != "" {
			add(uid, up, down)
		}
	}
	for _, fin := range m.finals {
		up, down := pairDelta(fin.credited, fin.cum)
		if uid := inst.users[fin.cn]; uid != "" {
			add(uid, up, down)
		}
	}
	m.finals = nil
	live := m.live
	m.mu.Unlock()

	if live {
		return
	}
	// Feed down: status polling fallback (the socket is free in
	// this state, so statusFor dials).
	conns, err := statusFor(inst)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cc := range conns {
		cur := [2]uint64{cc.BytesIn, cc.BytesOut}
		prev, known := m.statusBase[cc.CN]
		if !known {
			m.statusBase[cc.CN] = cur
			continue
		}
		up, down := pairDelta(prev, cur)
		m.statusBase[cc.CN] = cur
		if uid := inst.users[cc.CN]; uid != "" {
			add(uid, up, down)
		}
	}
}

// CollectTraffic returns per-user deltas across all instances. Each
// instance is one inbound's daemon, so its deltas keep that inbound's
// identity instead of being merged across inbounds.
func (a *Adapter) CollectTraffic(ctx context.Context) ([]model.TrafficDelta, error) {
	type key struct{ uid, inbound string }
	totals := map[key]*model.TrafficDelta{}
	add := func(uid, inbound string, up, down uint64) {
		if uid == "" || (up == 0 && down == 0) {
			return
		}
		k := key{uid, inbound}
		d := totals[k]
		if d == nil {
			d = &model.TrafficDelta{UserID: uid, InboundID: inbound}
			totals[k] = d
		}
		d.Up += int64(up)
		d.Down += int64(down)
	}
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	for _, in := range insts {
		inbound := in.inboundID
		a.collectInstance(ctx, in, func(uid string, up, down uint64) { add(uid, inbound, up, down) })
	}
	out := make([]model.TrafficDelta, 0, len(totals))
	for _, d := range totals {
		out = append(out, *d)
	}
	return out, nil
}

// RemoveUsers kills the named users' live sessions by common name
// (design D3): revocation and suspension take effect immediately,
// not at the next reconnect.
func (a *Adapter) RemoveUsers(ctx context.Context, _ string, ids []string) error {
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	var firstErr error
	for _, in := range insts {
		targets := map[string]bool{}
		for cn, uid := range in.users {
			for _, id := range ids {
				if uid == id {
					targets[cn] = true
				}
			}
		}
		if len(targets) == 0 {
			continue
		}
		for cn := range targets {
			lines, err := killFor(in, cn)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			// "ERROR: ... not found" means the session is already
			// gone, which is the desired end state.
			if len(lines) > 0 && strings.HasPrefix(lines[0], "ERROR") && !strings.Contains(lines[0], "not found") && firstErr == nil {
				firstErr = fmt.Errorf("openvpn kill %s: %s", cn, lines[0])
			}
		}
	}
	return firstErr
}
