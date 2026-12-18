// Package agent runs on every node: it keeps a stream to the panel, converges
// the host onto the desired NodeSpec, supervises cores and reports traffic.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cuijianzhuang/polaris/internal/realityscan"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/api/gen/polaris/v1/polarisv1connect"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"

	_ "github.com/cuijianzhuang/polaris/internal/core/caddy"
	_ "github.com/cuijianzhuang/polaris/internal/core/cloudflared"
	_ "github.com/cuijianzhuang/polaris/internal/core/forwarder"
	_ "github.com/cuijianzhuang/polaris/internal/core/gost"
	_ "github.com/cuijianzhuang/polaris/internal/core/hysteria"
	_ "github.com/cuijianzhuang/polaris/internal/core/mihomo"
	_ "github.com/cuijianzhuang/polaris/internal/core/openvpn"
	_ "github.com/cuijianzhuang/polaris/internal/core/singbox"
	_ "github.com/cuijianzhuang/polaris/internal/core/strongswan"
	_ "github.com/cuijianzhuang/polaris/internal/core/wireguard"
	_ "github.com/cuijianzhuang/polaris/internal/core/xray"
)

// Version is set at build time.
var Version = "dev"

// Config configures the agent.
type Config struct {
	PanelURL   string // https://panel:9443
	DataDir    string // /var/lib/polaris
	AuthListen string // loopback address for core auth callbacks
	Mirror     string // optional GitHub download mirror
	// APIPortBase is the first loopback port for core management APIs
	// (xray = base, sing-box = base+1, hysteria = base+2). Default 10085.
	APIPortBase int
	// Intervals (defaults: 2s heartbeat, 10s traffic, 20s online IPs).
	Heartbeat time.Duration
	Traffic   time.Duration
	OnlineIPs time.Duration
	// AllowUnverified permits core installs when no digest is published.
	AllowUnverified bool
	// DisableIPDetect turns off public IP discovery (DDNS); IPEcho overrides the echo services.
	DisableIPDetect  bool
	IPEcho4, IPEcho6 []string
	// ToolPath is where the `polaris` management script is kept in step
	// with the panel (empty: never touched). Skipped on the panel host.
	ToolPath string
	// Supervised enables locally confirmed upgrades under the service parent.
	Supervised       bool
	UpdateExecutable string
}

// Agent is the node daemon.
type Agent struct {
	cfg Config
	id  *Identity
	log *slog.Logger

	toolOnce sync.Once // refresh the polaris tool once per process
	progress progressTracker

	collectWarnMu sync.Mutex
	collectWarned map[string]time.Time // last warning per core type

	confirmNoteMu sync.Mutex
	confirmNote   string // last reported upgrade-confirmation blocker
	client        polarisv1connect.AgentServiceClient
	installer     *Installer
	// specFetcher pulls a spec revision from the panel; nil means fetchSpec.
	// A field so tests can stand in for the panel.
	specFetcher func(ctx context.Context, rev int64) (*model.NodeSpec, error)
	sys         sysSampler
	ips         *ipDetector

	applyMu            sync.Mutex
	diagnosticMu       sync.Mutex
	diagnosticID       string
	diagnosticCancel   context.CancelFunc
	diagnosticDone     chan struct{}
	diagnosticCanceled map[string]time.Time
	current            *model.NodeSpec
	// rev mirrors current.Rev for heartbeats, which must never wait for an
	// apply (installing a core can take minutes).
	rev   atomic.Int64
	cores map[model.CoreType]*managed // written under applyMu and coresMu
	idle  map[model.CoreType]idleCore // wanted cores without an adapter (coresMu)
	// coresMu lets heartbeats, online-IP reports and auth callbacks read
	// the cores without waiting for an apply to finish.
	coresMu sync.RWMutex

	queueMu sync.Mutex
	queue   []*polarisv1.TrafficBatch
	// epoch and nextSeq number the batches so the panel can drop repeats
	// for good (see TrafficBatch.seq). Saved with the queue.
	epoch        string
	nextSeq      uint64
	queueDropped uint64 // discarded batches during this process lifetime
	queueDirty   bool   // memory differs from the durable queue; never upload until persisted
	queueWarnAt  time.Time
	flushMu      sync.Mutex // one upload at a time; queueMu is not held over the network

	sendMu  sync.Mutex
	stream  *connect.BidiStreamForClient[polarisv1.AgentMessage, polarisv1.PanelMessage]
	wantRev chan int64

	acme   acmeHTTP       // ACME HTTP-01 challenge server (panel-driven)
	fw     *firewall      // host firewall rules for the spec's ports
	sh     *shaper        // tc bandwidth caps for the spec's limited ports
	lim    *limiter       // per-user speed limits (cores detour limited users here)
	mux    *muxManager    // SNI mux listeners (spec.Muxes), agent-internal
	unlock *unlockManager // DNS-unlock backend (spec.Unlock), agent-internal
	game   *gameSessions  // game-acceleration session bookkeeping (D6); nil in tests that build Agent literals

	updateMu  sync.Mutex // only one staged binary/upgrade journal at a time
	restartMu sync.Mutex
	restart   bool // set by a self-update: Run returns ErrRestart
	cancel    context.CancelFunc
}

// New creates an agent from saved credentials.
func New(cfg Config, log *slog.Logger) (*Agent, error) {
	if cfg.AuthListen == "" {
		cfg.AuthListen = "127.0.0.1:10090"
	}
	if cfg.APIPortBase == 0 {
		cfg.APIPortBase = 10085
	}
	if cfg.Heartbeat == 0 {
		cfg.Heartbeat = 2 * time.Second
	}
	if cfg.Traffic == 0 {
		cfg.Traffic = 10 * time.Second
	}
	if cfg.OnlineIPs == 0 {
		cfg.OnlineIPs = 20 * time.Second
	}
	a := &Agent{cfg: cfg, log: log, cores: map[model.CoreType]*managed{}, wantRev: make(chan int64, 1)}
	id, err := LoadIdentity(a.idDir())
	if err != nil {
		return nil, fmt.Errorf("not enrolled (run with --token first): %w", err)
	}
	a.id = id
	a.game = newGameSessions(id.NodeID)
	a.client = polarisv1connect.NewAgentServiceClient(httpClient(id.tlsConfig()), cfg.PanelURL, connect.WithGRPC())
	a.fw = newFirewall(cfg.DataDir)
	a.sh = newShaper(cfg.DataDir)
	a.lim = newLimiter(cfg.DataDir, log)
	a.mux = newMuxManager(log)
	a.unlock = newUnlockManager(log)
	a.installer = &Installer{Dir: filepath.Join(cfg.DataDir, "cores"), Mirror: cfg.Mirror, AllowUnverified: cfg.AllowUnverified}
	a.progress.send = func(p *polarisv1.Progress) {
		_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_Progress{Progress: p}})
	}
	a.installer.progress = &a.progress
	relay := httpClient(id.tlsConfig())
	a.installer.Relay = func(ctx context.Context, u string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.PanelURL, "/")+"/agent/core?u="+url.QueryEscape(u), nil)
		if err != nil {
			return nil, err
		}
		return relay.Do(req)
	}
	if !cfg.DisableIPDetect {
		a.ips = newIPDetector(cfg.IPEcho4, cfg.IPEcho6, 0)
	}
	if err := a.loadQueue(); err != nil {
		return nil, fmt.Errorf("load traffic queue: %w", err)
	}
	return a, nil
}

// Run blocks until ctx is cancelled. After a self-update it stops the cores
// and returns ErrRestart.
func (a *Agent) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.restartMu.Lock()
	a.cancel = cancel
	a.restartMu.Unlock()
	a.log.Info("agent starting", "node", a.id.NodeID, "panel", a.cfg.PanelURL, "version", Version)
	// Serve immediately from the last applied spec, even if the panel is down.
	if spec := a.loadSpec(); spec != nil {
		if r := a.Apply(ctx, spec); !r.ok {
			a.log.Error("restore last spec", "err", r.err)
		}
	}
	go a.serveAuth(ctx)
	go a.trafficLoop(ctx)
	go a.reconcileLoop(ctx)
	if a.ips != nil {
		go a.ips.Run(ctx)
	}

	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := a.session(ctx)
		if ctx.Err() != nil {
			break
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		wait := jitter(backoff)
		if e := fmt.Sprint(err); strings.Contains(e, "GOAWAY") && strings.Contains(e, "NO_ERROR") {
			// The panel closed the stream on purpose (restart or upgrade).
			a.log.Info("panel restarted, reconnecting", "in", wait)
		} else {
			a.log.Warn("panel stream closed, reconnecting", "err", err, "in", wait)
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
		if backoff < 60*time.Second {
			backoff *= 2
		}
	}
	a.shutdown()
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	if a.restart {
		return ErrRestart
	}
	return nil
}

func (a *Agent) shutdown() {
	a.acme.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a.collect(ctx)
	a.flushTraffic(ctx)
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	for _, m := range a.cores {
		_ = m.adapter.Stop(ctx)
	}
}

// session runs one bidi stream until it breaks.
func (a *Agent) session(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := a.client.Connect(ctx)
	a.sendMu.Lock()
	a.stream = stream
	a.sendMu.Unlock()
	defer func() {
		a.sendMu.Lock()
		a.stream = nil
		a.sendMu.Unlock()
	}()
	// Receive does not observe ctx on its own: close both halves on cancel.
	go func() {
		<-ctx.Done()
		_ = stream.CloseRequest()
		_ = stream.CloseResponse()
	}()
	if err := a.sendHeartbeat(); err != nil {
		return err
	}
	a.reportUpgradeResult()
	a.toolOnce.Do(func() { go a.syncTool(ctx) })
	if p := a.progress.snapshot(); p != nil { // an activity outlived the last stream
		_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_Progress{Progress: p}})
	}
	go func() {
		t := time.NewTicker(a.cfg.Heartbeat)
		defer t.Stop()
		revT := time.NewTicker(time.Minute)
		defer revT.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := a.sendHeartbeat(); err != nil {
					cancel()
					return
				}
			case <-revT.C:
				a.requestRev(0) // safety net: converge even if a push was missed
			}
		}
	}()
	go a.onlineIPsLoop(ctx)
	go a.destStatsLoop(ctx)
	for {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		switch m := msg.Msg.(type) {
		case *polarisv1.PanelMessage_SpecChanged:
			a.requestRev(m.SpecChanged.Rev)
		case *polarisv1.PanelMessage_Command:
			go a.handleCommand(ctx, m.Command)
		}
	}
}

func (a *Agent) send(m *polarisv1.AgentMessage) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	if a.stream == nil {
		return errors.New("not connected")
	}
	return a.stream.Send(m)
}

func (a *Agent) appliedRev() int64 { return a.rev.Load() }

// coresDir is the installer's core directory, or "" before the
// installer exists (feature probes on a bare Agent in tests).
func (a *Agent) coresDir() string {
	if a.installer == nil {
		return ""
	}
	return a.installer.Dir
}

// featureSet lists the agent-level features this build advertises, derived
// from the single table in model.AgentFeatures so the panel allowlist and the
// agent advertisement stay in sync. Gated features are skipped on builds that
// cannot satisfy them.
func (a *Agent) featureSet() []string {
	linux := runtime.GOOS == "linux"
	parentBound := core.ParentBoundSupported()
	out := make([]string, 0, len(model.AgentFeatures))
	for _, f := range model.AgentFeatures {
		switch f {
		case model.AgentRollbackFeature:
			if !(a.cfg.Supervised && linux) {
				continue
			}
		case model.RouteTraceFeature, model.RouteTraceToolFeature:
			if !linux {
				continue
			}
		case model.ManagedTunnelFeature, model.RemoteTunnelFeature, model.RelayBusinessFeature, model.SingboxRelayBusinessFeature, model.ExtendedRelayBusinessFeature:
			if !parentBound {
				continue
			}
		case model.GameTimeFeature:
			// Advertised only when the metering code can actually
			// run: session bookkeeping feeds on the hysteria core's
			// auth callbacks and /online counts (design §3).
			if !gameTimeSupported() {
				continue
			}
		case model.VPNIKEv2Feature:
			// Advertised only when a usable strongSwan is present:
			// a self-built version directory, or the node's system
			// packages during coexistence (design vpn-binary-
			// distribution §5).
			if !vpnIKEv2Supported(a.coresDir()) {
				continue
			}
		case model.VPNL2TPFeature:
			// Advertised only when strongSwan plus the xl2tpd / pppd
			// pair are installed (design vpn-protocols batch 3).
			if !vpnL2TPSupported(a.coresDir()) {
				continue
			}
		case model.VPNOpenVPNFeature:
			// Advertised only when a usable openvpn (>= 2.5) and a
			// tun device are present: a self-built version directory,
			// or the node's system package during coexistence
			// (design openvpn-module D9, vpn-binary-distribution §5).
			if !vpnOpenVPNSupported(a.coresDir()) {
				continue
			}
		case model.VPNOpenVPNDCOFeature:
			// Advertised only when the DCO kernel module is loaded
			// on the node; the panel holds DCO inbounds back from
			// nodes without it (fail-closed).
			if !vpnOpenVPNDCOSupported() {
				continue
			}
		case model.VPNWireGuardFeature:
			// Advertised only when a WireGuard data plane exists:
			// the kernel module, or wireguard-go plus a tun device
			// (design wireguard-mesh §3).
			if !vpnWireGuardSupported(a.coresDir()) {
				continue
			}
		}
		out = append(out, f)
	}
	return out
}

func (a *Agent) sendHeartbeat() error {
	hb := &polarisv1.Heartbeat{AppliedRev: a.appliedRev(), AgentVersion: a.reportedVersion(), System: a.sys.Sample(), Arch: runtime.GOARCH, TrafficQueue: a.trafficQueueStatus()}
	if a.ips != nil {
		hb.PublicIpv4, hb.PublicIpv6 = a.ips.Cached()
	}
	for t, m := range a.coreSnapshot() {
		st := m.adapter.Health(context.Background())
		ver := m.spec.Version
		if a.installer.fellBackToSystem(t, ver, m.binDir) {
			// The spec asks for a pinned self-built VPN version but
			// the coexistence fallback is serving the node's system
			// packages: report what is actually running so the
			// panel's version column stays truthful (design
			// vpn-binary-distribution batch 4).
			ver = "system"
		}
		cs := &polarisv1.CoreState{Type: string(t), Version: ver, Running: st.Running, Pid: int32(st.PID),
			Error: st.Error, Inbounds: int32(st.Inbounds), InstalledVersions: a.installer.Installed(t)}
		if r, ok := m.adapter.(interface{ PerUserTraffic() bool }); ok {
			cs.NoUserTraffic = !r.PerUserTraffic()
		}
		if src, ok := m.adapter.(core.DestStatsSource); ok && src.DestStatsEnabled() {
			cs.DestStats = true
		}
		m.meterMu.Lock()
		meter := m.meter
		m.meterMu.Unlock()
		if reporter, ok := m.adapter.(interface{ TrafficMeterStatus() model.TrafficMeter }); ok {
			meter = reporter.TrafficMeterStatus()
		} else {
			if meter.Mode == "" {
				meter.Mode = "kernel_counter"
			}
			meter.IntervalSeconds = int(a.cfg.Traffic / time.Second)
			if cs.NoUserTraffic {
				meter.Mode = "unavailable"
			}
			if m.spec.Type == model.CoreGost || m.spec.Type == model.CoreCaddy || m.spec.Type == model.CoreCloudflared {
				meter.Mode = "unavailable"
			}
		}
		cs.TrafficMeter = &polarisv1.TrafficMeter{Mode: meter.Mode, IntervalSeconds: int32(meter.IntervalSeconds), ConsecutiveFailures: int32(meter.ConsecutiveFailures)}
		if meter.LastSuccess != nil {
			cs.TrafficMeter.LastSuccess = meter.LastSuccess.Unix()
		}
		if meter.LastAttempt != nil {
			cs.TrafficMeter.LastAttempt = meter.LastAttempt.Unix()
		}

		if !st.StartedAt.IsZero() {
			cs.StartedAt = st.StartedAt.Unix()
		}
		hb.Cores = append(hb.Cores, cs)
	}
	if a.lim != nil {
		for _, st := range a.lim.stats() {
			hb.Limited = append(hb.Limited, &polarisv1.LimitedUser{UserId: st.User, UpKbps: int32(st.UpKbps),
				DownKbps: int32(st.DownKbps), UpBps: st.UpBps, DownBps: st.DownBps})
		}
	}
	a.coresMu.RLock()
	for t, ic := range a.idle {
		if _, ok := a.cores[t]; !ok {
			hb.Cores = append(hb.Cores, &polarisv1.CoreState{Type: string(t), Version: ic.version, Error: ic.err,
				InstalledVersions: a.installer.Installed(t)})
		}
	}
	a.coresMu.RUnlock()
	return a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_Heartbeat{Heartbeat: hb}})
}

// requestRev asks the reconcile loop for a revision without ever blocking
// (it runs on the stream and heartbeat goroutines): a pending request is
// replaced by the newer one.
func (a *Agent) requestRev(rev int64) {
	for {
		select {
		case a.wantRev <- rev:
			return
		default:
		}
		select {
		case <-a.wantRev:
		default:
		}
	}
}

// coreSnapshot copies the core map for readers outside an apply.
func (a *Agent) coreSnapshot() map[model.CoreType]*managed {
	a.coresMu.RLock()
	defer a.coresMu.RUnlock()
	out := make(map[model.CoreType]*managed, len(a.cores))
	for t, m := range a.cores {
		out[t] = m
	}
	return out
}

// setCore replaces (m != nil) or removes a core. Called with applyMu held.
func (a *Agent) setCore(t model.CoreType, m *managed) {
	a.coresMu.Lock()
	defer a.coresMu.Unlock()
	if m == nil {
		delete(a.cores, t)
	} else {
		a.cores[t] = m
	}
}

// installRetry are the pauses before retrying a failed core download.
var installRetry = []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}

// fetchSpec pulls one spec revision from the panel (rev 0 = the panel's
// current revision).
func (a *Agent) fetchSpec(ctx context.Context, rev int64) (*model.NodeSpec, error) {
	req := connect.NewRequest(&polarisv1.GetSpecRequest{Rev: rev})
	req.Header().Set("X-Polaris-Agent-Features", strings.Join(a.featureSet(), ","))
	resp, err := a.client.GetSpec(ctx, req)
	if err != nil {
		return nil, err
	}
	var delivery struct {
		Credentials map[string]json.RawMessage `json:"tunnelCredentials"`
	}
	if err := json.Unmarshal(resp.Msg.SpecJson, &delivery); err != nil {
		return nil, errors.New("decode tunnel delivery")
	}
	var spec model.NodeSpec
	if err := json.Unmarshal(resp.Msg.SpecJson, &spec); err != nil {
		return nil, fmt.Errorf("decode spec: %w", err)
	}
	spec.Rev = resp.Msg.Rev
	spec.TunnelCredentials = delivery.Credentials
	return &spec, nil
}

// reconcileLoop pulls and applies specs as revisions are announced.
func (a *Agent) reconcileLoop(ctx context.Context) {
	failed := int64(-1)
	// A revision that failed only because a core could not be downloaded is
	// retried with growing pauses (network trouble passes); others wait for
	// a new revision.
	var retryAt time.Time
	attempts := 0
	var retry *time.Timer
	for {
		var rev int64
		select {
		case <-ctx.Done():
			return
		case rev = <-a.wantRev:
		}
		if rev != 0 && rev == a.appliedRev() && !a.upgradePending() {
			continue
		}
		if rev != 0 && rev < a.appliedRev() {
			// A late notice (or a retry) for an older revision: ask for the
			// panel's current one instead of rolling the node back. Still
			// asked, not dropped: a panel restored from backup can be behind.
			rev = 0
		}
		specPtr, err := a.fetchSpec(ctx, rev)
		if err != nil {
			a.log.Error("fetch spec", "rev", rev, "err", err)
			continue
		}
		spec := *specPtr
		if spec.Rev == a.appliedRev() {
			a.confirmUpgrade()
			continue
		}
		if spec.Rev == failed && (retryAt.IsZero() || time.Now().Before(retryAt)) {
			continue // do not retry a revision that already failed; wait for a new one
		}
		end := a.progress.begin(spec.Rev, "应用配置")
		r := a.Apply(ctx, &spec)
		end(r.err)
		res := &polarisv1.ApplyResult{Rev: spec.Rev, Ok: r.ok, Method: r.method, RolledBack: r.rolledBack}
		if r.err != nil {
			res.Error = r.err.Error()
			if failed != spec.Rev {
				attempts = 0
			}
			failed, retryAt = spec.Rev, time.Time{}
			if (r.installFailed && attempts < len(installRetry)) || r.retryable {
				d := installRetry[min(attempts, len(installRetry)-1)]
				if r.retryable {
					d = min(d, 2*time.Minute)
				}
				attempts++
				retryAt = time.Now().Add(d - time.Second)
				res.Error += fmt.Sprintf("（%s 后自动重试）", d)
				if retry != nil {
					retry.Stop()
				}
				// The retry asks for the current revision (0): a newer one may
				// have been applied by the time it fires.
				retry = time.AfterFunc(d, func() {
					select {
					case a.wantRev <- 0:
					default:
					}
				})
			}
			a.log.Error("apply spec", "rev", spec.Rev, "err", r.err, "rolled_back", r.rolledBack)
		} else {
			a.log.Info("applied spec", "rev", spec.Rev, "method", r.method)
		}
		_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_ApplyResult{ApplyResult: res}})
		_ = a.sendHeartbeat()
		if r.ok {
			a.confirmUpgrade()
		}
	}
}

// --- traffic ---

func (a *Agent) queuePath() string { return filepath.Join(a.idDir(), "traffic-queue.json") }

// trafficQueue is the on-disk form of the traffic queue. Older agents
// wrote a bare array of batches.
type trafficQueue struct {
	Epoch   string                    `json:"epoch"`
	NextSeq uint64                    `json:"nextSeq"`
	Batches []*polarisv1.TrafficBatch `json:"batches"`
}

func (a *Agent) loadQueue() error {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	a.queue, a.epoch, a.nextSeq = nil, "", 0
	b, err := os.ReadFile(a.queuePath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		var q trafficQueue
		if json.Unmarshal(b, &q) == nil && q.Epoch != "" && q.NextSeq > 0 {
			a.queue, a.epoch, a.nextSeq = q.Batches, q.Epoch, q.NextSeq
			for _, batch := range a.queue {
				if batch == nil || (batch.Epoch == a.epoch && batch.Seq >= a.nextSeq) {
					return errors.New("invalid traffic queue sequence")
				}
			}
		} else {
			var old []*polarisv1.TrafficBatch
			if err := json.Unmarshal(b, &old); err != nil {
				return fmt.Errorf("invalid traffic queue: %w", err)
			}
			for _, batch := range old {
				if batch == nil || batch.Seq != 0 || batch.Epoch != "" {
					return errors.New("invalid legacy traffic queue")
				}
			}
			a.queue = old
		}
	}
	if a.epoch == "" {
		a.epoch, a.nextSeq = store.NewID(), 1
		return a.saveQueue()
	}
	return nil
}

// saveQueue requires queueMu. Failed writes keep the batch and sequence in
// memory, stop uploads, and are retried before the next regular collection.
func (a *Agent) saveQueue() error {
	a.queueDirty = true
	b, err := json.Marshal(trafficQueue{Epoch: a.epoch, NextSeq: a.nextSeq, Batches: a.queue})
	if err == nil {
		err = core.AtomicWriteDurable(a.queuePath(), b, 0o600)
	}
	if err != nil {
		if a.log != nil && time.Since(a.queueWarnAt) >= time.Minute {
			a.log.Error("cannot persist traffic queue; uploads and periodic collection paused; unpersisted traffic is at risk on restart", "err", err, "batches", len(a.queue))
			a.queueWarnAt = time.Now()
		}
		return err
	}
	if !a.queueWarnAt.IsZero() && a.log != nil {
		a.log.Info("traffic queue persistence recovered")
		a.queueWarnAt = time.Time{}
	}
	a.queueDirty = false
	return nil
}
func (a *Agent) retryQueue() bool {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	return !a.queueDirty || a.saveQueue() == nil
}

// trafficLoop collects every interval and uploads; batches survive restarts
// and panel outages on disk until the panel acknowledges them.
func (a *Agent) trafficLoop(ctx context.Context) {
	t := time.NewTicker(a.cfg.Traffic)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.collect(ctx)
			a.flushTraffic(ctx)
		}
	}
}

func (a *Agent) collect(ctx context.Context) {
	if !a.retryQueue() {
		return
	}
	a.applyMu.Lock()
	ms := make([]*managed, 0, len(a.cores))
	for _, m := range a.cores {
		ms = append(ms, m)
	}
	a.collectFrom(ctx, ms...)
	a.applyMu.Unlock()
}

// collectFrom reads and queues the counters of some cores. Called with
// applyMu held, also right before a core is stopped or reloaded: counters
// live in core memory and would otherwise be lost.
func (a *Agent) collectFrom(ctx context.Context, ms ...*managed) {
	var all [][]model.TrafficDelta
	for _, m := range ms {
		ds, err := m.adapter.CollectTraffic(ctx)
		now := time.Now().UTC()
		m.meterMu.Lock()
		m.meter.LastAttempt = &now
		if err == nil {
			m.meter.LastSuccess = &now
			m.meter.Mode = "kernel_counter"
			m.meter.ConsecutiveFailures = 0
		} else {
			m.meter.ConsecutiveFailures++
			if errors.Is(err, core.ErrNotSupported) {
				m.meter.Mode = "unavailable"
			}
		}
		m.meterMu.Unlock()
		if err != nil {
			if !errors.Is(err, core.ErrNotSupported) {
				a.warnCollect(string(m.spec.Type), err)
			}
			continue
		}
		all = append(all, ds)
	}
	merged := model.MergeDeltas(all...)
	kept := merged[:0]
	for _, d := range merged {
		if !model.IsLimiterCounter(d.UserID) && !model.IsDiagnosticCounter(d.UserID) {
			kept = append(kept, d)
		}
	}
	merged = kept
	// Game session deltas ride the same batch: a batch is queued when
	// either side has something to say, so session metering keeps
	// flowing on nodes whose game inbounds carry no counted traffic
	// deltas this round.
	sessionDeltas := a.game.deltas(time.Now())
	// OpenVPN connection / auth events ride the same batch for the
	// same reason: the durable queue is what guarantees the panel's
	// audit history survives a dropped stream, and an event-only
	// round (a failed login meters no traffic) must still queue one.
	var ovpnEvents []*polarisv1.OVPNEvent
	for _, m := range ms {
		src, ok := m.adapter.(core.OVPNEventSource)
		if !ok {
			continue
		}
		for _, ev := range src.DrainOVPNEvents() {
			lockedUntil := int64(0)
			if !ev.LockedUntil.IsZero() {
				lockedUntil = ev.LockedUntil.Unix()
			}
			ovpnEvents = append(ovpnEvents, &polarisv1.OVPNEvent{
				InboundId: ev.InboundID, Kind: ev.Kind, UserId: ev.UserID, Cn: ev.CN,
				RemoteIp: ev.RemoteIP, VirtualIp: ev.VirtualIP,
				BytesIn: ev.BytesIn, BytesOut: ev.BytesOut, At: ev.At.Unix(),
				LockedUntil: lockedUntil,
			})
		}
	}
	if len(merged) == 0 && len(sessionDeltas) == 0 && len(ovpnEvents) == 0 {
		return
	}
	b := &polarisv1.TrafficBatch{BatchId: store.NewID(), CollectedAt: time.Now().Unix()}
	for _, d := range merged {
		b.Users = append(b.Users, &polarisv1.UserTraffic{UserId: d.UserID, InboundId: d.InboundID, Up: d.Up, Down: d.Down})
	}
	b.GameSessions = sessionDeltas
	b.OvpnEvents = ovpnEvents
	a.queueMu.Lock()
	if a.epoch == "" { // loadQueue not run (tests); start an epoch now
		a.epoch, a.nextSeq = store.NewID(), 1
	}
	b.Epoch, b.Seq = a.epoch, a.nextSeq
	a.nextSeq++
	a.queue = append(a.queue, b)
	if len(a.queue) > 50000 { // ~5 days at 10s; drop oldest beyond that
		a.queueDropped += uint64(len(a.queue) - 50000)
		if a.log != nil {
			a.log.Error("traffic queue capacity exceeded; dropping oldest unconfirmed batches", "dropped", len(a.queue)-50000)
		}
		a.queue = a.queue[len(a.queue)-50000:]
	}
	_ = a.saveQueue()
	a.queueMu.Unlock()
}

// warnCollect logs a traffic collection failure at most every 10 minutes
// per core: lost counters are silent otherwise, and user traffic goes missing.
func (a *Agent) warnCollect(coreType string, err error) {
	a.collectWarnMu.Lock()
	defer a.collectWarnMu.Unlock()
	if a.collectWarned == nil {
		a.collectWarned = map[string]time.Time{}
	}
	if time.Since(a.collectWarned[coreType]) < 10*time.Minute {
		a.log.Debug("collect traffic", "core", coreType, "err", err)
		return
	}
	a.collectWarned[coreType] = time.Now()
	a.log.Warn("collect traffic failed; user traffic from this core is not counted", "core", coreType, "err", err)
}

// flushTraffic uploads queued batches until the queue is empty or the
// panel stops accepting. The queue lock is not held during the call, so
// collection and core reloads never wait on a slow panel.
func (a *Agent) flushTraffic(ctx context.Context) {
	a.flushMu.Lock()
	defer a.flushMu.Unlock()
	for {
		a.queueMu.Lock()
		if a.queueDirty && a.saveQueue() != nil {
			a.queueMu.Unlock()
			return
		}
		n := len(a.queue)
		if n > 200 {
			n = 200
		}
		chunk := append([]*polarisv1.TrafficBatch(nil), a.queue[:n]...)
		a.queueMu.Unlock()
		if n == 0 {
			return
		}
		resp, err := a.client.ReportTraffic(ctx, connect.NewRequest(&polarisv1.ReportTrafficRequest{Batches: chunk}))
		if err != nil {
			return
		}
		ok := map[string]bool{}
		for _, id := range resp.Msg.AcceptedBatchIds {
			ok[id] = true
		}
		a.queueMu.Lock()
		rest := a.queue[:0:0]
		for _, b := range a.queue {
			if !ok[b.BatchId] {
				rest = append(rest, b)
			}
		}
		removed := len(rest) != len(a.queue)
		if removed {
			a.queue = rest
			if a.saveQueue() != nil {
				a.queueMu.Unlock()
				return
			}
		}
		a.queueMu.Unlock()
		if !removed {
			return
		}
	}
}

// Slow per-user core queries must not occupy the resource heartbeat loop.
// Run them sequentially, so even a slow core cannot spawn overlapping scans.
func (a *Agent) onlineIPsLoop(ctx context.Context) {
	t := time.NewTicker(a.cfg.OnlineIPs)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.sendOnlineIPs(ctx)
		}
	}
}

func (a *Agent) sendOnlineIPs(ctx context.Context) {
	// Game session observation runs on this loop's cadence and must
	// not be skipped when nobody has online IPs to report: auth
	// events are drained (and would otherwise pile up in the core)
	// and calibrations close sessions even on an otherwise quiet
	// node.
	var events, counts map[string]int
	countsOK := false
	for _, m := range a.coreSnapshot() {
		src, ok := m.adapter.(core.GameSessionSource)
		if !ok {
			continue
		}
		for u, n := range src.DrainGameAuthEvents() {
			if events == nil {
				events = map[string]int{}
			}
			events[u] += n
		}
		if c, err := src.GameOnlineCounts(ctx); err == nil {
			countsOK = true
			for u, n := range c {
				if counts == nil {
					counts = map[string]int{}
				}
				counts[u] += n
			}
		}
	}
	if a.game != nil && (events != nil || countsOK) {
		a.game.observe(events, counts, countsOK, time.Now())
	}
	// Rich OpenVPN session rows ride the same report: the adapter's
	// management status already knows each tunnel IP's real address,
	// byte counters and connect time, which the plain IP list drops.
	ovpnSessions := map[string][]*polarisv1.OVPNSession{}
	for _, m := range a.coreSnapshot() {
		src, ok := m.adapter.(core.OVPNSessionSource)
		if !ok {
			continue
		}
		sessions, err := src.OnlineSessions(ctx)
		if err != nil {
			continue
		}
		for _, s := range sessions {
			if strings.HasSuffix(s.UserID, model.LimitAlias) || model.IsDiagnosticCounter(s.UserID) {
				continue
			}
			ovpnSessions[s.UserID] = append(ovpnSessions[s.UserID], &polarisv1.OVPNSession{
				InboundId: s.InboundID, Cn: s.CN, VirtualIp: s.VirtualIP, RealAddr: s.RealAddr,
				BytesIn: s.BytesIn, BytesOut: s.BytesOut, ConnectedSince: s.ConnectedSince,
			})
		}
	}
	// WireGuard peer session rows ride the same report too: the
	// kernel peer table knows each peer's endpoint, counters and
	// last handshake.
	wgSessions := map[string][]*polarisv1.WGSession{}
	for _, m := range a.coreSnapshot() {
		src, ok := m.adapter.(core.WGSessionSource)
		if !ok {
			continue
		}
		sessions, err := src.OnlineWGSessions(ctx)
		if err != nil {
			continue
		}
		for _, s := range sessions {
			if strings.HasSuffix(s.UserID, model.LimitAlias) || model.IsDiagnosticCounter(s.UserID) {
				continue
			}
			wgSessions[s.UserID] = append(wgSessions[s.UserID], &polarisv1.WGSession{
				InboundId: s.InboundID, PubKey: s.PubKey, VirtualIp: s.VirtualIP, Endpoint: s.Endpoint,
				BytesIn: s.BytesIn, BytesOut: s.BytesOut, LastHandshake: s.LastHandshake,
			})
		}
	}
	merged := map[string]map[string]bool{}
	for _, m := range a.coreSnapshot() {
		ips, err := m.adapter.OnlineIPs(ctx)
		if err != nil {
			continue
		}
		for u, list := range ips {
			if strings.HasSuffix(u, model.LimitAlias) || model.IsDiagnosticCounter(u) {
				continue // the limiter's own loopback connections
			}
			if merged[u] == nil {
				merged[u] = map[string]bool{}
			}
			for _, ip := range list {
				merged[u][ip] = true
			}
		}
	}
	if len(merged) == 0 && len(ovpnSessions) == 0 && len(wgSessions) == 0 {
		return
	}
	msg := &polarisv1.OnlineIPs{}
	users := map[string]bool{}
	for u := range merged {
		users[u] = true
	}
	for u := range ovpnSessions {
		users[u] = true
	}
	for u := range wgSessions {
		users[u] = true
	}
	for u := range users {
		x := &polarisv1.UserIPs{UserId: u, Connections: int32(counts[u]), OvpnSessions: ovpnSessions[u], WgSessions: wgSessions[u]}
		for ip := range merged[u] {
			x.Ips = append(x.Ips, ip)
		}
		msg.Users = append(msg.Users, x)
	}
	_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_OnlineIps{OnlineIps: msg}})
}

// Destination-shape aggregates close on the hour; a one-minute loop is
// plenty to ship the finished buckets. They ride the Connect stream, not
// the traffic queue: a bucket lost to a disconnect is one missing hour
// in a 24-hour persistence check, not a billing error.
func (a *Agent) destStatsLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.sendDestStats()
		}
	}
}

func (a *Agent) sendDestStats() {
	now := time.Now().UTC()
	byHour := map[int64][]*polarisv1.UserDestStat{}
	for _, m := range a.coreSnapshot() {
		src, ok := m.adapter.(core.DestStatsSource)
		if !ok {
			continue
		}
		for _, st := range src.CollectDestStats(now) {
			if strings.HasSuffix(st.UserID, model.LimitAlias) || model.IsDiagnosticCounter(st.UserID) {
				continue // the limiter's own loopback connections, as in sendOnlineIPs
			}
			byHour[st.HourStart] = append(byHour[st.HourStart], &polarisv1.UserDestStat{
				UserId: st.UserID, DistinctDstIps: st.DistinctDstIPs, Connections: st.Connections,
				UdpConnections: st.UDPConnections, DstSaturated: st.Saturated, Approx: st.Approx,
			})
		}
	}
	for hour, users := range byHour {
		msg := &polarisv1.DestStats{HourStart: hour, Users: users}
		_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_DestStats{DestStats: msg}})
	}
}

// --- commands (structured only; no arbitrary execution) ---

func (a *Agent) handleCommand(ctx context.Context, c *polarisv1.Command) {
	res := &polarisv1.CommandResult{Id: c.Id, Ok: true}
	fail := func(err error) { res.Ok, res.Error = false, err.Error() }
	switch c.Kind {
	case "restart_core":
		if err := a.restartCore(ctx, model.CoreType(c.Args["type"])); err != nil {
			fail(err)
		}
	case "rollback_core":
		out, err := a.rollbackCore(ctx, model.CoreType(c.Args["type"]), c.Args["version"])
		res.Output = out
		if err != nil {
			fail(err)
		}
	case "reboot_host":
		// Ack-first: scheduleHostReboot only arranges the reboot (it
		// fires hostRebootDelay later, from its own goroutine), so the
		// result sent below means "scheduled", not "rebooted".
		a.scheduleHostReboot()
		res.Output = "reboot scheduled"
	case "geodata_update":
		out, err := a.updateGeodata(ctx, c.Args)
		res.Output = out
		if err != nil {
			fail(err)
		}
	case "busy_ports":
		t, u := busyPorts()
		b, _ := json.Marshal(map[string][]int{"tcp": t, "udp": u})
		res.Output = string(b)
	case "reality_scan", "reality_scan_v2":
		var rs []realityscan.Result
		var err error
		if input := c.Args["candidates"]; input != "" {
			var candidates []realityscan.Candidate
			err = json.Unmarshal([]byte(input), &candidates)
			if err == nil {
				rs, err = realityscan.ScanCandidates(ctx, candidates)
			}
		} else {
			rs, err = realityscan.Scan(ctx, c.Args["target"])
		}
		if err != nil {
			fail(err)
			break
		}
		b, _ := json.Marshal(rs)
		res.Output = string(b)
	case "ovpn_kill_session":
		// Panel-initiated single-session disconnect (module page):
		// locate the openvpn adapter and kill exactly the one
		// (inbound, CN) session. A session that is already gone is
		// an error, not a success — the panel reports it as such.
		m := a.coreSnapshot()[model.CoreOpenVPN]
		if m == nil {
			fail(errors.New("openvpn core is not running on this node"))
			break
		}
		src, ok := m.adapter.(core.OVPNSessionSource)
		if !ok {
			fail(errors.New("openvpn adapter does not support session kill"))
			break
		}
		if err := src.KillOVPNSession(ctx, c.Args["inbound_id"], c.Args["cn"]); err != nil {
			fail(err)
		}
	case "core_logs":
		m := a.coreSnapshot()[model.CoreType(c.Args["type"])]
		n, _ := strconv.Atoi(c.Args["lines"])
		if n <= 0 || n > 2000 {
			n = 200
		}
		if m == nil {
			// No adapter, so no log buffer; the recorded start failure is
			// the useful output (the panel shows it in the log pane).
			if e := a.idleError(model.CoreType(c.Args["type"])); e != "" {
				res.Output = "core is not running; last start error: " + e
			} else {
				fail(errors.New("core is not running on this node"))
			}
			break
		}
		if l, ok := m.adapter.(interface{ Logs(int) []string }); ok {
			res.Output = strings.Join(l.Logs(n), "\n")
		}
	case "acme_http":
		if err := a.handleACMEHTTP(c.Args); err != nil {
			fail(err)
		}
	case "upgrade_agent":
		a.syncTool(ctx)
		out, err := a.selfUpdate(ctx, c.Args)
		if err != nil {
			fail(err)
			break
		}
		res.Output = out
		if !strings.HasPrefix(out, "already") {
			a.log.Info("agent binary updated, restarting", "change", out)
			_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_CommandResult{CommandResult: res}})
			time.Sleep(300 * time.Millisecond) // let the result reach the panel
			a.requestRestart()
			return
		}
	case model.RouteTraceToolFeature:
		out, err := routeToolCommand(ctx, c.Args["operation"])
		if err != nil {
			fail(err)
		} else {
			res.Output = out
		}
	case model.RouteTraceFeature:
		out, err := routeTraceCommand(ctx, c.Args["request"])
		if err != nil {
			fail(err)
		} else {
			res.Output = out
		}
	case model.UnlockStatusFeature:
		if a.unlock == nil {
			fail(fmt.Errorf("unlock not initialized"))
		} else if b, err := json.Marshal(a.unlock.status()); err != nil {
			fail(err)
		} else {
			res.Output = string(b)
		}
	case model.MediaCheckFeature:
		out, err := mediaCheckCommand(ctx, c.Args)
		if err != nil {
			fail(err)
		} else {
			res.Output = out
		}
	case "probe":
		out, err := probe(ctx, c.Args)
		if err != nil {
			fail(err)
		} else {
			res.Output = out
		}
	case model.RelayBusinessFeature + "/cancel":
		if err := a.cancelRelayDiagnostic(ctx, c.Args["id"]); err != nil {
			fail(err)
		}
	case model.RelayBusinessFeature:
		result, err := a.relayBusinessProbe(ctx, c.Args["request"])
		b, _ := json.Marshal(result)
		res.Output = string(b)
		if err != nil {
			fail(err)
		}
	default:
		fail(fmt.Errorf("unknown command %q", c.Kind))
	}
	_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_CommandResult{CommandResult: res}})
}

// idleError returns the last recorded reason a wanted core has no adapter
// (install or start failure), or "" when none was recorded.
func (a *Agent) idleError(t model.CoreType) string {
	a.coresMu.RLock()
	defer a.coresMu.RUnlock()
	return a.idle[t].err
}

// restartCore implements the panel's Restart action. A running core is
// stopped and started again in place; a core that is not running — it
// failed to start, its revision was never applied, or the agent restarted
// onto an older saved spec — is converged from the node's current desired
// spec (Render→Start through the normal apply path) instead of being a
// dead end, and a failure there surfaces the adapter's real start error.
func (a *Agent) restartCore(ctx context.Context, t model.CoreType) error {
	if m := a.coreSnapshot()[t]; m != nil && m.adapter.Health(ctx).Running {
		done, err := a.restartRunning(ctx, m)
		if done {
			return err
		}
		// The core stopped between the check and the lock: converge below.
	}
	fetch := a.specFetcher
	if fetch == nil {
		fetch = a.fetchSpec
	}
	spec, err := fetch(ctx, 0)
	if err != nil {
		return fmt.Errorf("fetch current spec: %w", err)
	}
	r := a.Apply(ctx, spec)
	if m := a.coreSnapshot()[t]; m != nil {
		if st := m.adapter.Health(ctx); st.Running {
			return nil
		} else if r.err == nil && st.Error != "" {
			return fmt.Errorf("core %s did not start: %s", t, st.Error)
		}
	}
	if r.err != nil {
		return r.err
	}
	if e := a.idleError(t); e != "" {
		return errors.New(e)
	}
	return fmt.Errorf("core %s is not part of the node's current configuration", t)
}

// rollbackCoreTimeout bounds one detached rollback sequence.
var rollbackCoreTimeout = 10 * time.Minute

// rollbackCore moves one core back to version as a single local
// sequence: converge to the current desired spec with that core's
// version rewritten to the target (the installer's integrity gate
// re-verifies or reinstalls the target directory first), then verify
// the core is actually running the target version before reporting
// success. It is idempotent — a core already running the target is a
// success — so the panel may re-issue it after a restart without
// disturbing a finished rollback.
//
// The sequence runs on a context detached from the caller's: the
// panel connection dropping (or the panel restarting) mid-flight
// must not strand the node half-rolled-back — a flipped "current"
// pointer with no core running is exactly the failure this command
// exists to repair. The panel judges the outcome from the core
// state the agent reports afterwards, not from this call alone.
func (a *Agent) rollbackCore(ctx context.Context, t model.CoreType, version string) (string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackCoreTimeout)
	defer cancel()
	if version == "" {
		return "", errors.New("rollback_core: missing version")
	}
	if m := a.coreSnapshot()[t]; m != nil && m.spec.Version == version && m.adapter.Health(ctx).Running {
		return fmt.Sprintf("%s already running %s", t, version), nil
	}
	fetch := a.specFetcher
	if fetch == nil {
		fetch = a.fetchSpec
	}
	spec, err := fetch(ctx, 0)
	if err != nil {
		return "", fmt.Errorf("fetch current spec: %w", err)
	}
	found := false
	for i := range spec.Cores {
		if spec.Cores[i].Type == t {
			spec.Cores[i].Version = version
			found = true
		}
	}
	if !found {
		return "", fmt.Errorf("core %s is not part of the node's current configuration", t)
	}
	r := a.Apply(ctx, spec)
	m := a.coreSnapshot()[t]
	if m == nil {
		if r.err != nil {
			return "", r.err
		}
		return "", fmt.Errorf("core %s is not part of the node's current configuration", t)
	}
	if m.spec.Version != version {
		if r.err != nil {
			return "", r.err
		}
		return "", fmt.Errorf("core %s still on %s after rollback apply, want %s", t, m.spec.Version, version)
	}
	if st := m.adapter.Health(ctx); !st.Running {
		if r.err != nil {
			return "", r.err
		}
		if st.Error != "" {
			return "", fmt.Errorf("core %s did not start on %s: %s", t, version, st.Error)
		}
		return "", fmt.Errorf("core %s is not running after rollback to %s", t, version)
	}
	return fmt.Sprintf("%s rolled back to %s and running", t, version), nil
}

// restartRunning restarts a core whose process is up: collect final
// counters, stop, start, and verify it came back. done=false means the
// core turned out to be stopped after all and the caller should take the
// converge path instead.
func (a *Agent) restartRunning(ctx context.Context, m *managed) (done bool, err error) {
	a.applyMu.Lock() // held across the restart: no apply may interleave
	defer a.applyMu.Unlock()
	if !m.adapter.Health(ctx).Running {
		return false, nil
	}
	a.collectFrom(ctx, m)
	if err := m.adapter.Stop(ctx); err != nil {
		return true, err
	}
	if err := m.adapter.Start(ctx); err != nil {
		return true, err
	}
	return true, waitHealthy(ctx, m.adapter)
}

// probeSample is one agent-side loss sample: several rapid dials against one
// target, counting the failures, so the panel gets a real loss rate instead
// of one binary ok/fail per tick.
type probeSample struct {
	Sent int     `json:"sent"`
	Lost int     `json:"lost"`
	Ms   float64 `json:"ms"`  // mean of the successful attempts, 0 when all lost
	Min  float64 `json:"min"` // fastest successful attempt, 0 when all lost
	Max  float64 `json:"max"` // slowest successful attempt, 0 when all lost
}

// probe dials (or GETs) a target. With count=1 it behaves as before and
// reports a plain integer of milliseconds, so older panels and the other
// probe callers keep working. With count>1 it samples that many rapid
// attempts (1s each) and reports the sample as JSON; dial failures then are
// loss, not an error, so even a fully dead target yields a usable sample.
// A DNS failure is still an error: the target never resolved, which is not
// packet loss.
func probe(ctx context.Context, args map[string]string) (string, error) {
	count := 1
	if n, err := strconv.Atoi(args["count"]); err == nil {
		count = min(max(n, 1), 10)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var attempt func(ctx context.Context) (int, error)
	if addr := args["tcp"]; addr != "" {
		// Resolve first so only the TCP handshake is timed (the latency
		// figure, not the resolver's).
		if host, port, err := net.SplitHostPort(addr); err == nil && net.ParseIP(host) == nil {
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return "", err
			}
			if len(ips) == 0 {
				return "", fmt.Errorf("no address for %s", host)
			}
			ip := ips[0].IP
			for _, x := range ips { // prefer IPv4, as a plain dial would on most hosts
				if x.IP.To4() != nil {
					ip = x.IP
					break
				}
			}
			addr = net.JoinHostPort(ip.String(), port)
		}
		attempt = func(ctx context.Context) (int, error) {
			start := time.Now()
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", addr)
			if err != nil {
				return 0, err
			}
			c.Close()
			return int(time.Since(start).Milliseconds()), nil
		}
	} else if u := args["http"]; u != "" {
		attempt = func(ctx context.Context) (int, error) {
			start := time.Now()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return 0, err
			}
			resp.Body.Close()
			if resp.StatusCode >= 400 {
				return 0, fmt.Errorf("http %s", resp.Status)
			}
			return int(time.Since(start).Milliseconds()), nil
		}
	} else {
		return "", errors.New("probe needs tcp or http target")
	}
	if count == 1 {
		ms, err := attempt(ctx)
		if err != nil {
			return "", err
		}
		return strconv.Itoa(ms), nil
	}
	sample := probeSample{Sent: count}
	minMs, maxMs := -1, -1
	for i := 0; i < count; i++ {
		// One second per attempt: a SYN that needs longer is lost for
		// latency purposes, and the whole sample stays inside the panel's
		// 15s command timeout.
		attemptCtx, attemptCancel := context.WithTimeout(ctx, time.Second)
		ms, err := attempt(attemptCtx)
		attemptCancel()
		if err != nil {
			sample.Lost++
			continue
		}
		sample.Ms += float64(ms)
		if minMs < 0 || ms < minMs {
			minMs = ms
		}
		if ms > maxMs {
			maxMs = ms
		}
	}
	if ok := sample.Sent - sample.Lost; ok > 0 {
		sample.Ms /= float64(ok)
		sample.Min, sample.Max = float64(minMs), float64(maxMs)
	}
	b, _ := json.Marshal(sample)
	return string(b), nil
}

// serveAuth exposes HTTP auth callbacks for cores that support them (Hysteria2).
func (a *Agent) serveAuth(ctx context.Context) {
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/", func(w http.ResponseWriter, r *http.Request) {
		t := model.CoreType(strings.TrimPrefix(r.URL.Path, "/auth/"))
		m := a.coreSnapshot()[t]
		if m == nil {
			http.NotFound(w, r)
			return
		}
		if h, ok := m.adapter.(http.Handler); ok {
			h.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
	srv := &http.Server{Addr: a.cfg.AuthListen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		a.log.Error("auth callback server", "err", err)
	}
}

func (a *Agent) trafficQueueStatus() *polarisv1.TrafficQueueStatus {
	a.queueMu.Lock()
	defer a.queueMu.Unlock()
	st := &polarisv1.TrafficQueueStatus{PendingBatches: uint32(len(a.queue)), PersistenceFailed: a.queueDirty, DroppedBatches: a.queueDropped}
	if len(a.queue) > 0 {
		st.OldestUnackedAt = a.queue[0].CollectedAt
	}
	return st
}

// jitter spreads reconnects over ±50% of the backoff so that, after a panel
// restart, every agent does not dial, flush its traffic queue and fetch its
// spec in the same second.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d/2 + time.Duration(rand.Int64N(int64(d)))
}
