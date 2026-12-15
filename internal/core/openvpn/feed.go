package openvpn

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"path/filepath"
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

// feedConn runs one management connection until it breaks.
func (a *Adapter) feedConn(ctx context.Context, inst *instance) error {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "unix", filepath.Join(inst.dir, "mgmt.sock"))
	if err != nil {
		return err
	}
	defer conn.Close()
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	r := bufio.NewReader(conn)
	if _, err := r.ReadString('\n'); err != nil { // banner
		return err
	}
	if _, err := fmt.Fprintf(conn, "bytecount 5\n"); err != nil {
		return err
	}
	inst.meter.mu.Lock()
	inst.meter.live = true
	inst.meter.mu.Unlock()

	// ENV capture for the client notification being read.
	var capCID int
	var capFinal bool
	var capEnv map[string]string
	capturing := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, ">BYTECOUNT:"):
			f := strings.Split(strings.TrimPrefix(line, ">BYTECOUNT:"), ",")
			if len(f) == 3 {
				cid, e1 := strconv.Atoi(f[0])
				inB, e2 := strconv.ParseUint(f[1], 10, 64)
				outB, e3 := strconv.ParseUint(f[2], 10, 64)
				if e1 == nil && e2 == nil && e3 == nil {
					inst.meter.mu.Lock()
					inst.meter.cum[cid] = [2]uint64{inB, outB}
					inst.meter.mu.Unlock()
				}
			}
		case strings.HasPrefix(line, ">CLIENT:ESTABLISHED,"):
			capCID, _ = strconv.Atoi(strings.Split(strings.TrimPrefix(line, ">CLIENT:ESTABLISHED,"), ",")[0])
			capFinal, capEnv, capturing = false, map[string]string{}, true
		case strings.HasPrefix(line, ">CLIENT:DISCONNECT,"):
			capCID, _ = strconv.Atoi(strings.Split(strings.TrimPrefix(line, ">CLIENT:DISCONNECT,"), ",")[0])
			capFinal, capEnv, capturing = true, map[string]string{}, true
		case strings.HasPrefix(line, ">CLIENT:ENV,"):
			if !capturing {
				continue
			}
			kv := strings.TrimPrefix(line, ">CLIENT:ENV,")
			if kv == "END" {
				capturing = false
				cn := capEnv["common_name"]
				if cn == "" {
					continue
				}
				inst.meter.mu.Lock()
				if capFinal {
					inB, _ := strconv.ParseUint(capEnv["bytes_in"], 10, 64)
					outB, _ := strconv.ParseUint(capEnv["bytes_out"], 10, 64)
					inst.meter.finals = append(inst.meter.finals, finalEvent{
						cn: cn, cum: [2]uint64{inB, outB}, credited: inst.meter.credited[capCID],
					})
					delete(inst.meter.cnOf, capCID)
					delete(inst.meter.cum, capCID)
					delete(inst.meter.credited, capCID)
				} else {
					inst.meter.cnOf[capCID] = cn
				}
				inst.meter.mu.Unlock()
			} else if k, v, ok := strings.Cut(kv, "="); ok {
				capEnv[k] = v
			}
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
	// Feed down: status polling fallback.
	c, err := dialMgmt(inst.dir)
	if err != nil {
		return
	}
	conns, err := c.status()
	c.close()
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
		c, err := dialMgmt(in.dir)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for cn := range targets {
			lines, err := c.command("kill "+cn, false)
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
		c.close()
	}
	return firstErr
}
