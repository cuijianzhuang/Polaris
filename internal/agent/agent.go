// Package agent runs on every node: it keeps a stream to the panel, converges
// the host onto the desired NodeSpec, supervises cores and reports traffic.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/api/gen/polaris/v1/polarisv1connect"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"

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

// jitter spreads reconnects over ±50% of the backoff so that, after a panel
// restart, every agent does not dial, flush its traffic queue and fetch its
// spec in the same second.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d/2 + time.Duration(rand.Int64N(int64(d)))
}
