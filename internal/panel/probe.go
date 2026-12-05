package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Server probe: every node measures the TCP connect time to a few targets
// (by default one China Telecom, Unicom and Mobile endpoint) every 10
// seconds, through the agent's existing "probe" command, so older agents
// take part too. Each tick samples the target probeLossSamples times in a
// row, so a slot's loss rate is a real percentage instead of one binary
// ok/fail per tick. Results are folded into 5-minute slots and kept 7 days.

const (
	latencySlot   = 5 * time.Minute
	latencyKeep   = 7 * 24 * time.Hour
	probeParallel = 32
	// probeLossSamples is the number of rapid dials per tick per target.
	// Five samples make one tick's loss 0/20/40/60/80/100% and a 5-minute
	// slot hold ~150 samples instead of ~30.
	probeLossSamples = 5
)

// defaultProbeTargets are seeded once. The zstatic endpoints are province
// level carrier addresses meant for TCP pings ({prov}-{ct|cu|cm}-v4…:80).
var defaultProbeTargets = []store.ProbeTarget{
	{Name: "上海电信", Carrier: "ct", Addr: "sh-ct-v4.ip.zstaticcdn.com:80"},
	{Name: "上海联通", Carrier: "cu", Addr: "sh-cu-v4.ip.zstaticcdn.com:80"},
	{Name: "上海移动", Carrier: "cm", Addr: "sh-cm-v4.ip.zstaticcdn.com:80"},
}

var probeCarriers = map[string]bool{"ct": true, "cu": true, "cm": true, "": true}

func (s *Server) probeEnabled() bool { return s.st.GetSetting("probe_enabled", "true") == "true" }

// seedProbeTargets adds the defaults the first time (not again after the
// admin deletes them).
func (s *Server) seedProbeTargets() {
	if s.st.GetSetting("probe_seeded", "") != "" {
		return
	}
	var n int64
	s.st.DB.Model(&store.ProbeTarget{}).Count(&n)
	if n == 0 {
		for i, t := range defaultProbeTargets {
			t.ID, t.SortOrder, t.Enabled = store.NewID(), i, true
			s.st.DB.Create(&t)
		}
	}
	_ = s.st.SetSetting("probe_seeded", "1")
}

func (s *Server) latencyTargets(enabledOnly bool) []store.ProbeTarget {
	var ts []store.ProbeTarget
	q := s.st.DB.Order("sort_order, created_at")
	if enabledOnly {
		q = q.Where("enabled = ?", true)
	}
	q.Find(&ts)
	return nonNil(ts)
}

// runProbes is the 10-second job (leader). Slow rounds may span several ticks;
// the busy guard and deadline keep those rounds from overlapping.
func (s *Server) runLatencyProbes() {
	if !s.probeEnabled() || !s.probeBusy.CompareAndSwap(false, true) {
		return
	}
	defer s.probeBusy.Store(false)
	s.seedProbeTargets()
	ts := s.latencyTargets(true)
	var nodes []store.Node
	if err := s.st.DB.Where("status IN ?", []string{"online", "syncing", "error"}).Find(&nodes).Error; err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctxBG(), 25*time.Second)
	defer cancel()
	sem := make(chan struct{}, probeParallel)
	var wg sync.WaitGroup
	for _, n := range nodes {
		id := n.ID
		if !s.hub.Online(id) {
			continue
		}
		for _, t := range nodeProbeTargets(&n, ts) {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				wg.Wait()
				return
			}
			wg.Add(1)
			go func(nodeID string, t store.ProbeTarget) {
				defer func() { <-sem; wg.Done() }()
				sample := s.probeOnce(ctx, nodeID, t.Addr, probeLossSamples)
				if ctx.Err() != nil && sample.Lost == sample.Sent {
					return // the job ran out of time: not the target's fault
				}
				if err := s.recordNodeProbe(nodeID, t, sample, time.Now().UTC()); err != nil {
					slog.Warn("record node probe", "node", nodeID, "error", err)
				}
			}(id, t)
		}
	}
	wg.Wait()
}

// probeSample is one tick's loss sample from an agent: several rapid dials
// against one target, folded into one count.
type probeSample struct {
	Sent int
	Lost int
	Ms   float64 // mean of the successful attempts, 0 when all lost
	Min  float64 // fastest successful attempt, 0 when all lost
	Max  float64 // slowest successful attempt, 0 when all lost
}

// singleSample converts the historical one-dial result.
func singleSample(ms float64, ok bool) probeSample {
	if !ok {
		return probeSample{Sent: 1, Lost: 1}
	}
	ms = max(ms, 0.1) // 0 means < 1 ms; the UI reads 0 as "failed"
	return probeSample{Sent: 1, Ms: ms, Min: ms, Max: ms}
}

// parseProbeOutput reads an agent probe result: a JSON loss sample from a
// new agent, or a plain millisecond integer from an older one. Anything
// else counts as one failed dial.
func parseProbeOutput(out string) probeSample {
	var js struct {
		Sent int     `json:"sent"`
		Lost int     `json:"lost"`
		Ms   float64 `json:"ms"`
		Min  float64 `json:"min"`
		Max  float64 `json:"max"`
	}
	if err := json.Unmarshal([]byte(out), &js); err == nil && js.Sent > 0 && js.Lost >= 0 && js.Lost <= js.Sent &&
		js.Ms >= 0 && js.Min >= 0 && js.Max >= 0 && !math.IsNaN(js.Ms) && !math.IsNaN(js.Min) && !math.IsNaN(js.Max) {
		if ok := js.Sent - js.Lost; ok > 0 {
			// Normalise against a sloppy agent: keep the mean inside
			// [min, max] and off zero so it never reads as a failure.
			js.Min = max(js.Min, 0.1)
			js.Max = max(js.Max, js.Min)
			js.Ms = min(max(js.Ms, js.Min), js.Max)
		} else {
			js.Ms, js.Min, js.Max = 0, 0, 0
		}
		return probeSample{Sent: js.Sent, Lost: js.Lost, Ms: js.Ms, Min: js.Min, Max: js.Max}
	}
	if ms, err := strconv.ParseFloat(strings.TrimSpace(out), 64); err == nil && !math.IsNaN(ms) && !math.IsInf(ms, 0) && ms >= 0 {
		return singleSample(ms, true)
	}
	return probeSample{Sent: 1, Lost: 1}
}

func (s *Server) probeOnce(ctx context.Context, nodeID, addr string, count int) probeSample {
	res, err := s.hub.Command(ctx, nodeID, "probe", map[string]string{"tcp": addr, "count": strconv.Itoa(count)}, 15*time.Second)
	if err != nil || !res.Ok {
		return probeSample{Sent: 1, Lost: 1}
	}
	return parseProbeOutput(res.Output)
}

// recordLatency folds one probe into its slot.
func (s *Server) recordLatency(nodeID, targetID string, ms float64, ok bool, now time.Time) {
	_ = recordLatencyDB(s.st.DB, nodeID, targetID, singleSample(ms, ok), now)
}

func recordLatencyDB(db *gorm.DB, nodeID, targetID string, sample probeSample, now time.Time) error {
	at := now.UTC().Truncate(latencySlot)
	ok := sample.Sent - sample.Lost
	var m store.NodeLatency
	err := db.First(&m, "node_id = ? AND target_id = ? AND at = ?", nodeID, targetID, at).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		m = store.NodeLatency{NodeID: nodeID, TargetID: targetID, At: at, Sent: sample.Sent, Lost: sample.Lost, LastAt: now}
		if ok > 0 {
			m.SumMs, m.MinMs, m.MaxMs, m.LastMs = sample.Ms*float64(ok), sample.Min, sample.Max, sample.Ms
		}
		if err := db.Create(&m).Error; err != nil {
			return err
		}
		return nil
	}
	upd := map[string]any{"sent": m.Sent + sample.Sent, "lost": m.Lost + sample.Lost, "last_at": now, "last_ms": 0.0}
	if ok > 0 {
		upd["sum_ms"], upd["last_ms"] = m.SumMs+sample.Ms*float64(ok), sample.Ms
		if m.Sent == m.Lost { // first success in the slot
			upd["min_ms"] = sample.Min
		} else if sample.Min < m.MinMs {
			upd["min_ms"] = sample.Min
		}
		if sample.Max > m.MaxMs {
			upd["max_ms"] = sample.Max
		}
	}
	return db.Model(&store.NodeLatency{}).Where("node_id = ? AND target_id = ? AND at = ?", nodeID, targetID, at).Updates(upd).Error
}

// latencyPoint is a slot as the UI draws it.
type latencyPoint struct {
	T      time.Time `json:"t"`
	Target string    `json:"target"`
	Avg    *float64  `json:"avg"` // nil: every probe failed
	Min    float64   `json:"min"`
	Max    float64   `json:"max"`
	Loss   float64   `json:"loss"` // percent
	Sent   int       `json:"sent"`
	Lost   int       `json:"lost"`
}

func pointOf(m *store.NodeLatency) latencyPoint {
	p := latencyPoint{T: m.At, Target: m.TargetID, Min: m.MinMs, Max: m.MaxMs, Sent: m.Sent, Lost: m.Lost}
	if ok := m.Sent - m.Lost; ok > 0 {
		v := m.SumMs / float64(ok)
		p.Avg = &v
	}
	if m.Sent > 0 {
		p.Loss = 100 * float64(m.Lost) / float64(m.Sent)
	}
	return p
}

// latencyNow is a node's current figure for one target.
type latencyNow struct {
	Ms         float64    `json:"ms"`   // last probe, 0 = it failed
	Avg        *float64   `json:"avg"`  // last hour
	Loss       float64    `json:"loss"` // last hour, percent
	At         time.Time  `json:"at"`
	Spark      []*float64 `json:"spark"`     // 5-minute averages, oldest first, last 2 hours
	SparkLoss  []*float64 `json:"sparkLoss"` // nil = no sample, 100 = every connection failed
	SparkStart time.Time  `json:"sparkStart"`
}

// latencySummary: node id -> target id -> current figures. Probes older
// than 3 minutes are dropped (the node went away).
func (s *Server) latencySummary(nodeIDs []string, now time.Time) map[string]map[string]*latencyNow {
	out := map[string]map[string]*latencyNow{}
	if len(nodeIDs) == 0 {
		return out
	}
	var nodes []store.Node
	if err := s.st.DB.Where("id IN ?", nodeIDs).Find(&nodes).Error; err != nil {
		return out
	}
	return s.latencySummaryForNodes(nodes, s.latencyTargets(true), now)
}

// Reuse the overview's node and target snapshot. Reading either again costs
// extra queries and can mix target policies from different instants.
func (s *Server) latencySummaryForNodes(nodes []store.Node, global []store.ProbeTarget, now time.Time) map[string]map[string]*latencyNow {
	out := map[string]map[string]*latencyNow{}
	if len(nodes) == 0 {
		return out
	}
	nodeIDs := make([]string, len(nodes))
	for i := range nodes {
		nodeIDs[i] = nodes[i].ID
	}
	allowed := map[string]map[string]bool{}
	for _, n := range nodes {
		allowed[n.ID] = map[string]bool{}
		for _, t := range nodeProbeTargets(&n, global) {
			allowed[n.ID][t.ID] = true
		}
	}
	from := now.UTC().Add(-2 * time.Hour).Truncate(latencySlot)
	var ms []store.NodeLatency
	s.st.DB.Where("node_id IN ? AND at >= ?", nodeIDs, from).Order("at").Find(&ms)
	const slots = int(2*time.Hour/latencySlot) + 1
	type acc struct {
		sent, lost int
		sum        float64
	}
	hour := map[string]*acc{}
	for i := range ms {
		m := &ms[i]
		if !allowed[m.NodeID][m.TargetID] {
			continue
		}
		if out[m.NodeID] == nil {
			out[m.NodeID] = map[string]*latencyNow{}
		}
		cur := out[m.NodeID][m.TargetID]
		if cur == nil {
			cur = &latencyNow{Spark: make([]*float64, slots), SparkLoss: make([]*float64, slots), SparkStart: from}
			out[m.NodeID][m.TargetID] = cur
		}
		if i := int(m.At.Sub(from) / latencySlot); i >= 0 && i < slots {
			cur.Spark[i] = pointOf(m).Avg
			if m.Sent > 0 {
				loss := pointOf(m).Loss
				cur.SparkLoss[i] = &loss
			}
		}
		if now.Sub(m.LastAt) < 3*time.Minute && m.LastAt.After(cur.At) {
			cur.Ms, cur.At = m.LastMs, m.LastAt
		}
		if m.At.After(now.Add(-time.Hour)) {
			k := m.NodeID + "|" + m.TargetID
			if hour[k] == nil {
				hour[k] = &acc{}
			}
			hour[k].sent += m.Sent
			hour[k].lost += m.Lost
			hour[k].sum += m.SumMs
		}
	}
	for k, a := range hour {
		node, target, _ := strings.Cut(k, "|")
		cur := out[node][target]
		if ok := a.sent - a.lost; ok > 0 {
			v := a.sum / float64(ok)
			cur.Avg = &v
		}
		if a.sent > 0 {
			cur.Loss = 100 * float64(a.lost) / float64(a.sent)
		}
	}
	return out
}

// probeNode is one node on the probe pages.
type probeNode struct {
	ID             string                 `json:"id"`
	Name           string                 `json:"name"`
	Region         string                 `json:"region"`
	Flag           string                 `json:"flag"`
	Online         bool                   `json:"online"`
	Status         string                 `json:"status"`
	CPU            float64                `json:"cpu"`
	Mem            float64                `json:"mem"`
	RxBps          uint64                 `json:"rxBps"`
	TxBps          uint64                 `json:"txBps"`
	Uptime         uint64                 `json:"uptime"`
	Load1          float64                `json:"load1"`
	NetUsed        int64                  `json:"netUsed"`
	NetLimit       int64                  `json:"netLimit"`
	LastSeen       *time.Time             `json:"lastSeen"`
	TelemetryFresh bool                   `json:"telemetryFresh"`
	ProbeTargets   []probeTargetView      `json:"probeTargets"`
	NetRx          int64                  `json:"netRx,omitempty"`
	NetTx          int64                  `json:"netTx,omitempty"`
	Hidden         bool                   `json:"hidden,omitempty"`
	Address        string                 `json:"address,omitempty"`
	Version        string                 `json:"agentVersion,omitempty"`
	Latency        map[string]*latencyNow `json:"latency"`
	// Machine facts for the probe cards (zero until the agent reports them).
	Disk      float64 `json:"disk"`
	MemTotal  uint64  `json:"memTotal,omitempty"`
	DiskTotal uint64  `json:"diskTotal,omitempty"`
	Cores     uint32  `json:"cores,omitempty"`
	OS        string  `json:"os,omitempty"`
	Arch      string  `json:"arch,omitempty"`
	IPv4      bool    `json:"ipv4"`
	IPv6      bool    `json:"ipv6"`
	// Hosting cost: admins always; the public page only with status_show_cost.
	Price    string     `json:"price,omitempty"`
	ExpireAt *time.Time `json:"expireAt,omitempty"`
	// Probe metrics from newer agents. Load5/Load15 are pointers so an old
	// agent (both zero) omits them entirely and the UI can degrade; Swap
	// follows SwapTotal the same way. Processes and connection counts are
	// admin-only: never set on the public page.
	Load5     *float64  `json:"load5,omitempty"`
	Load15    *float64  `json:"load15,omitempty"`
	Swap      *float64  `json:"swap,omitempty"`
	SwapTotal uint64    `json:"swapTotal,omitempty"`
	Processes uint32    `json:"processes,omitempty"`
	TCPConns  uint32    `json:"tcpConns,omitempty"`
	UDPConns  uint32    `json:"udpConns,omitempty"`
	ResSpark  *resSpark `json:"resSpark,omitempty"`
}

// resSpark is a node's resource history over the last 2 hours in 5-minute
// slots (25 points, oldest first; nil = no sample in that slot), aligned
// like the latency sparks.
type resSpark struct {
	Start       time.Time  `json:"start"`
	SlotSeconds int        `json:"slotSeconds"`
	CPU         []*float64 `json:"cpu"`
	Mem         []*float64 `json:"mem"`
	Rx          []*float64 `json:"rx"`
	Tx          []*float64 `json:"tx"`
}

// resSparksForNodes loads every node's resource spark in one query.
func (s *Server) resSparksForNodes(ids []string, now time.Time) map[string]*resSpark {
	out := map[string]*resSpark{}
	if len(ids) == 0 {
		return out
	}
	from := now.UTC().Add(-2 * time.Hour).Truncate(metricSlot)
	var ms []store.NodeMetric
	s.st.DB.Where("node_id IN ? AND at >= ?", ids, from).Order("at").Find(&ms)
	const slots = int(2*time.Hour/metricSlot) + 1
	for i := range ms {
		m := &ms[i]
		sp := out[m.NodeID]
		if sp == nil {
			sp = &resSpark{Start: from, SlotSeconds: int(metricSlot.Seconds()),
				CPU: make([]*float64, slots), Mem: make([]*float64, slots), Rx: make([]*float64, slots), Tx: make([]*float64, slots)}
			out[m.NodeID] = sp
		}
		idx := int(m.At.Sub(from) / metricSlot)
		if idx < 0 || idx >= slots {
			continue
		}
		cpu, mem, rx, tx := m.CPU, m.Mem, float64(m.RxBps), float64(m.TxBps)
		sp.CPU[idx], sp.Mem[idx], sp.Rx[idx], sp.Tx[idx] = &cpu, &mem, &rx, &tx
	}
	return out
}

type probeTargetView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Carrier string `json:"carrier"`
}

// probeOverview builds the page data; public leaves out addresses, versions
// and hidden nodes.
func (s *Server) probeOverview(public bool) gin.H {
	now := time.Now()
	var ns []store.Node
	q := s.st.DB.Where("revoked = ?", false).Order("sort_order, name")
	if public {
		// Nodes upgraded from the first probe release can have NULL here.
		// Match the admin switch: only an explicit true hides the node.
		q = q.Where("status_hidden = ? OR status_hidden IS NULL", false)
		// User-owned nodes are somebody else's machines: never public,
		// even if an admin unhid one here by accident (the service view
		// excludes them the same way).
		q = q.Where("owner_id = ? OR owner_id IS NULL", "")
	}
	if err := q.Find(&ns).Error; err != nil {
		return nil
	}
	ids := make([]string, len(ns))
	for i := range ns {
		ids[i] = ns[i].ID
	}
	globalTargets := s.latencyTargets(true)
	lat := s.latencySummaryForNodes(ns, globalTargets, now)
	res := s.resSparksForNodes(ids, now)
	showTraffic := s.st.GetSetting("status_show_traffic", "false") == "true"
	showCost := !public || s.st.GetSetting("status_show_cost", "false") == "true"
	costs := map[string]store.NodeCost{}
	if showCost {
		var cs []store.NodeCost
		s.st.DB.Where("node_id IN ?", ids).Find(&cs)
		for _, c := range cs {
			costs[c.NodeID] = c
		}
	}
	nodes := make([]probeNode, 0, len(ns))
	for i := range ns {
		n := &ns[i]
		sys := n.System.V
		online := n.Status == "online" || n.Status == "syncing" || n.Status == "error"
		p := probeNode{ID: n.ID, Name: n.Name, Region: n.Region, Flag: n.Flag, Online: online, Status: n.Status, LastSeen: n.LastSeen,
			NetUsed: netUsed(n), NetLimit: n.NetLimit, Latency: lat[n.ID]}
		p.TelemetryFresh = online && n.LastSeen != nil && now.Sub(*n.LastSeen) <= 90*time.Second && !n.LastSeen.After(now.Add(time.Minute))
		p.ProbeTargets = []probeTargetView{}
		for _, target := range nodeProbeTargets(n, globalTargets) {
			p.ProbeTargets = append(p.ProbeTargets, probeTargetView{ID: target.ID, Name: target.Name, Carrier: target.Carrier})
		}
		if !public || showTraffic {
			p.NetRx, p.NetTx = n.NetRx, n.NetTx
		}
		if online {
			p.CPU, p.Mem, p.RxBps, p.TxBps, p.Uptime, p.Load1 = sys.CPU, sys.Mem, sys.RxBps, sys.TxBps, sys.Uptime, sys.Load1
			p.Disk = sys.Disk
			if sys.Load5 > 0 || sys.Load15 > 0 {
				p.Load5, p.Load15 = &sys.Load5, &sys.Load15
			}
			if sys.SwapTotal > 0 {
				p.Swap, p.SwapTotal = &sys.Swap, sys.SwapTotal
			}
			if !public {
				p.Processes, p.TCPConns, p.UDPConns = sys.Processes, sys.TCPConns, sys.UDPConns
			}
		}
		p.ResSpark = res[n.ID]
		p.MemTotal, p.DiskTotal, p.Cores, p.OS, p.Arch = sys.MemTotal, sys.DiskTotal, sys.Cores, sys.OS, n.Arch
		p.IPv4, p.IPv6 = n.PublicIPv4 != "", n.PublicIPv6 != ""
		if c, ok := costs[n.ID]; ok {
			p.ExpireAt = c.ExpireAt
			if c.Amount > 0 {
				p.Price = strings.TrimSpace(fmt.Sprintf("%s%g/%s", currencySign(c.Currency), c.Amount, cycleLabel(c.Cycle)))
			}
		}
		if p.Latency == nil {
			p.Latency = map[string]*latencyNow{}
		}
		if public && !showTraffic {
			p.NetUsed, p.NetLimit = 0, 0
		}
		if !public {
			p.Hidden, p.Address, p.Version = n.StatusHidden, nodeHost(n), n.AgentVersion
		}
		nodes = append(nodes, p)
	}
	tv := make([]probeTargetView, 0, len(globalTargets))
	seenTargets := map[string]bool{}
	for _, n := range ns {
		for _, t := range nodeProbeTargets(&n, globalTargets) {
			if !seenTargets[t.ID] {
				tv = append(tv, probeTargetView{ID: t.ID, Name: t.Name, Carrier: t.Carrier})
				seenTargets[t.ID] = true
			}
		}
	}
	return gin.H{"nodes": nodes, "targets": tv, "at": now, "probeEnabled": s.probeEnabled(), "showTraffic": !public || showTraffic}
}

// --- admin API ---

// probePage: GET /probe.
func (s *Server) probePage(c *gin.Context) {
	s.seedProbeTargets()
	out := s.probeOverview(false)
	if out == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "暂时无法读取节点状态"})
		return
	}
	out["statusPage"] = s.statusPageEnabled()
	out["statusUrl"] = s.subBase() + statusPath
	c.JSON(http.StatusOK, out)
}

// nodeLatency: GET /nodes/:id/latency?hours=24 (up to 7 days).
func (s *Server) nodeLatency(c *gin.Context) {
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	targets := nodeProbeTargets(&n, s.latencyTargets(true))
	ids := []string{}
	for _, t := range targets {
		ids = append(ids, t.ID)
	}
	hours, _ := strconv.Atoi(c.DefaultQuery("hours", "24"))
	hours = min(max(hours, 1), 168)
	var ms []store.NodeLatency
	s.st.DB.Where("node_id = ? AND target_id IN ? AND at >= ?", c.Param("id"), ids, time.Now().Add(-time.Duration(hours)*time.Hour).UTC()).Order("at").Find(&ms)
	pts := make([]latencyPoint, len(ms))
	for i := range ms {
		pts[i] = pointOf(&ms[i])
	}
	c.JSON(http.StatusOK, gin.H{"slotSeconds": int(latencySlot.Seconds()), "targets": nonNil(targets), "points": pts})
}

type probeTargetReq struct {
	Name      string `json:"name"`
	Carrier   string `json:"carrier"`
	Addr      string `json:"addr"`
	SortOrder int    `json:"sortOrder"`
	Enabled   *bool  `json:"enabled"`
}

func (r *probeTargetReq) check() error {
	r.Name, r.Addr, r.Carrier = strings.TrimSpace(r.Name), strings.TrimSpace(r.Addr), strings.ToLower(strings.TrimSpace(r.Carrier))
	if r.Name == "" || len(r.Name) > 64 {
		return errors.New("请填写名称（不超过 64 个字符）")
	}
	if !probeCarriers[r.Carrier] {
		return errors.New("运营商只能是 ct（电信）、cu（联通）、cm（移动）或留空")
	}
	host, port, err := net.SplitHostPort(r.Addr)
	if err != nil || host == "" || len(r.Addr) > 255 {
		return errors.New("地址格式为 主机:端口，例如 sh-ct-v4.ip.zstaticcdn.com:80")
	}
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return errors.New("端口应在 1–65535 之间")
	}
	return nil
}

// listProbeTargets: GET /probe/targets.
func (s *Server) listProbeTargets(c *gin.Context) {
	s.seedProbeTargets()
	c.JSON(http.StatusOK, s.latencyTargets(false))
}

// createProbeTarget: POST /probe/targets.
func (s *Server) createProbeTarget(c *gin.Context) {
	var r probeTargetReq
	if err := c.ShouldBindJSON(&r); err != nil {
		badRequest(c, err)
		return
	}
	if err := r.check(); err != nil {
		badRequest(c, err)
		return
	}
	var n int64
	s.st.DB.Model(&store.ProbeTarget{}).Count(&n)
	if n >= 20 {
		badRequest(c, errors.New("最多 20 个探测目标"))
		return
	}
	t := store.ProbeTarget{ID: store.NewID(), Name: r.Name, Carrier: r.Carrier, Addr: r.Addr, SortOrder: r.SortOrder, Enabled: r.Enabled == nil || *r.Enabled}
	if err := s.st.DB.Create(&t).Error; err != nil {
		dbError(c, err)
		return
	}
	s.auditCtx(c, "probe.target.create", t.Name, t.Addr)
	c.JSON(http.StatusOK, t)
}

// updateProbeTarget: PUT /probe/targets/:id.
func (s *Server) updateProbeTarget(c *gin.Context) {
	var t store.ProbeTarget
	if err := s.st.DB.First(&t, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	var r probeTargetReq
	if err := c.ShouldBindJSON(&r); err != nil {
		badRequest(c, err)
		return
	}
	if err := r.check(); err != nil {
		badRequest(c, err)
		return
	}
	upd := map[string]any{"name": r.Name, "carrier": r.Carrier, "addr": r.Addr, "sort_order": r.SortOrder}
	if r.Enabled != nil {
		upd["enabled"] = *r.Enabled
	}
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		// Serialize address changes with in-flight sample recording.
		if err := tx.Model(&store.ProbeTarget{}).Where("id = ?", t.ID).UpdateColumn("id", gorm.Expr("id")).Error; err != nil {
			return err
		}
		var current store.ProbeTarget
		if err := tx.First(&current, "id = ?", t.ID).Error; err != nil {
			return err
		}
		oldAddr := current.Addr
		if err := tx.Model(&current).Updates(upd).Error; err != nil {
			return err
		}
		if oldAddr != r.Addr {
			return tx.Where("target_id = ?", t.ID).Delete(&store.NodeLatency{}).Error
		}
		return nil
	})
	if err != nil {
		dbError(c, err)
		return
	}
	s.statusCache.Store(nil)
	s.svcCache.Store(nil)
	s.auditCtx(c, "probe.target.update", r.Name, r.Addr)
	s.st.DB.First(&t, "id = ?", t.ID)
	c.JSON(http.StatusOK, t)
}

// deleteProbeTarget: DELETE /probe/targets/:id.
func (s *Server) deleteProbeTarget(c *gin.Context) {
	var t store.ProbeTarget
	if err := s.st.DB.First(&t, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	err := s.st.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&store.ProbeTarget{}).Where("id = ?", t.ID).UpdateColumn("id", gorm.Expr("id")).Error; err != nil {
			return err
		}
		if err := tx.Delete(&t).Error; err != nil {
			return err
		}
		return tx.Where("target_id = ?", t.ID).Delete(&store.NodeLatency{}).Error
	})
	if err != nil {
		dbError(c, err)
		return
	}
	s.statusCache.Store(nil)
	s.svcCache.Store(nil)
	s.auditCtx(c, "probe.target.delete", t.Name, t.Addr)
	c.Status(http.StatusNoContent)
}

// testProbeTarget: POST /probe/targets/test {addr, nodeId}: one probe now.
func (s *Server) testProbeTarget(c *gin.Context) {
	var r struct {
		Addr   string `json:"addr"`
		NodeID string `json:"nodeId"`
	}
	if err := c.ShouldBindJSON(&r); err != nil {
		badRequest(c, err)
		return
	}
	req := probeTargetReq{Name: "test", Addr: r.Addr}
	if err := req.check(); err != nil {
		badRequest(c, err)
		return
	}
	res, err := s.hub.Command(c.Request.Context(), r.NodeID, "probe", map[string]string{"tcp": req.Addr}, 15*time.Second)
	switch {
	case err != nil:
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": err.Error()})
	case !res.Ok:
		c.JSON(http.StatusOK, gin.H{"ok": false, "error": res.Error})
	default:
		ms, _ := strconv.Atoi(res.Output)
		c.JSON(http.StatusOK, gin.H{"ok": true, "ms": ms})
	}
}

// setNodeStatusHidden: PUT /probe/nodes/:id {hidden}.
func (s *Server) setNodeStatusHidden(c *gin.Context) {
	var r struct {
		Hidden bool `json:"hidden"`
	}
	if err := c.ShouldBindJSON(&r); err != nil {
		badRequest(c, err)
		return
	}
	res := s.st.DB.Model(&store.Node{}).Where("id = ?", c.Param("id")).Update("status_hidden", r.Hidden)
	if res.Error != nil {
		dbError(c, res.Error)
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "节点不存在"})
		return
	}
	s.statusCache.Store(nil)
	s.svcCache.Store(nil)
	c.Status(http.StatusNoContent)
}

func currencySign(c string) string {
	switch strings.ToUpper(c) {
	case "CNY", "RMB":
		return "¥"
	case "USD":
		return "$"
	case "EUR":
		return "€"
	case "GBP":
		return "£"
	case "JPY":
		return "¥"
	case "HKD":
		return "HK$"
	}
	return strings.ToUpper(c) + " "
}

func cycleLabel(c string) string {
	return map[string]string{"month": "月", "quarter": "季", "halfyear": "半年", "year": "年", "once": "永久"}[c]
}
