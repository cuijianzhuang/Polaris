// Package openvpn adapts the OpenVPN community daemon to the panel's
// CoreAdapter contract (design openvpn-module): one daemon process per
// inbound, configuration and key material rendered by the panel / this
// adapter into a per-inbound directory, and a unix-socket management
// interface per process. The daemon is a node system package; nothing
// of OpenVPN Access Server (proprietary) is involved.
package openvpn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

func init() {
	core.Register(model.CoreOpenVPN, func(o core.Options) core.CoreAdapter { return New(o) })
}

type instance struct {
	tag string
	// inboundID is the panel-side store ID of this inbound (the tag is
	// only node-local); traffic deltas carry it so the panel can book
	// the per-inbound dimension.
	inboundID string
	dir       string
	cfgPath   string
	hash      string
	proc      *core.Process
	users     map[string]string // cert CN -> panel user ID
	pool      string

	meter      *meterState
	feedCancel context.CancelFunc

	// authOff / discOff are the drain offsets into the instance's
	// hook logs (auth-failures.log / disconnects.log, events.go);
	// carried across renders like the meter state so consumed
	// lines never replay.
	authOff int64
	discOff int64
	lockOff int64 // drain offset into lockouts.log (locked events)

	// sess is the feed's live management session (nil while the
	// feed is down); status polls and kills ride it instead of
	// dialling a second connection the daemon would never greet.
	sessMu sync.RWMutex
	sess   *mgmtSession
}

func (in *instance) session() *mgmtSession {
	in.sessMu.RLock()
	defer in.sessMu.RUnlock()
	return in.sess
}

func (in *instance) setSession(s *mgmtSession) {
	in.sessMu.Lock()
	in.sess = s
	in.sessMu.Unlock()
}

type Adapter struct {
	opt      core.Options
	mu       sync.Mutex
	insts    map[string]*instance
	policies []natPolicy
}

func New(o core.Options) *Adapter {
	return &Adapter{opt: o, insts: map[string]*instance{}}
}

func (a *Adapter) Type() model.CoreType { return model.CoreOpenVPN }

func (a *Adapter) Capabilities(v string) model.CapSet {
	return model.CapSet{
		Core:    model.CoreOpenVPN,
		Version: v,
		Combos: []model.Combo{
			{Protocol: model.ProtoOpenVPN, Transport: model.TransUDP, Security: model.SecNone},
			{Protocol: model.ProtoOpenVPN, Transport: model.TransTCP, Security: model.SecNone},
		},
		HotUsers: false,
	}
}

// PerUserTraffic: batch 2 wired the management bytecount feed
// (feed.go), so OpenVPN traffic folds into the panel ledger.
func (a *Adapter) PerUserTraffic() bool { return true }

func safeName(tag string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, tag)
}

// Render writes every inbound's daemon directory (config + key
// material) and returns a digest document the reconcile loop uses for
// change detection.
func (a *Adapter) Render(spec *model.NodeSpec) ([]byte, error) {
	ins := spec.InboundsFor(model.CoreOpenVPN)
	sort.Slice(ins, func(i, j int) bool { return ins[i].Tag < ins[j].Tag })
	combined := map[string]string{}
	next := map[string]*instance{}
	var policies []natPolicy
	for _, in := range ins {
		if in.Transport.Type != "" && in.Transport.Type != model.TransUDP && in.Transport.Type != model.TransTCP {
			return nil, fmt.Errorf("openvpn: inbound %s: unsupported transport %q", in.Tag, in.Transport.Type)
		}
		if in.Security.CACertPEM == "" || in.Security.CertPEM == "" || in.Security.KeyPEM == "" || in.Security.CRLPEM == "" {
			return nil, fmt.Errorf("openvpn: inbound %s is missing CA / server certificate / CRL material (design D5 fail-closed)", in.Tag)
		}
		if in.Protocol.OVPNTLSServerKey == "" {
			return nil, fmt.Errorf("openvpn: inbound %s is missing its tls-crypt-v2 server key", in.Tag)
		}
		if in.Protocol.VPNPoolV4 == "" {
			return nil, fmt.Errorf("openvpn: inbound %s needs an IPv4 pool", in.Tag)
		}
		_, ipnet, err := net.ParseCIDR(in.Protocol.VPNPoolV4)
		if err != nil {
			return nil, fmt.Errorf("openvpn: inbound %s: bad IPv4 pool %q", in.Tag, in.Protocol.VPNPoolV4)
		}
		dir := filepath.Join(a.opt.WorkDir, "ovpn-"+safeName(in.Tag))
		files := map[string]string{
			"ca.crt":         in.Security.CACertPEM,
			"server.crt":     in.Security.CertPEM,
			"server.key":     in.Security.KeyPEM,
			"crl.pem":        in.Security.CRLPEM,
			"tls-server.key": in.Protocol.OVPNTLSServerKey,
		}
		for name, content := range files {
			if err := core.AtomicWrite(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				return nil, err
			}
		}
		if ovpnNeedsAuth(in) {
			if err := writeAuthFiles(in, dir, a.opt.HelperPath); err != nil {
				return nil, err
			}
		}
		if err := writeDisconnectFile(dir); err != nil {
			return nil, err
		}
		if err := writeCCDFiles(in, dir, ipnet); err != nil {
			return nil, err
		}
		cfg := renderServerConf(in, dir, ipnet)
		cfgPath := filepath.Join(dir, "server.conf")
		if err := core.AtomicWrite(cfgPath, []byte(cfg), 0o600); err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(cfg + in.Security.CertPEM + in.Security.CRLPEM + in.Protocol.OVPNTLSServerKey))
		hash := hex.EncodeToString(sum[:])
		combined[in.Tag] = hash
		users := map[string]string{}
		for _, u := range in.Users {
			if u.VPNUsername != "" && u.ID != "" {
				users[u.VPNUsername] = u.ID
			}
		}
		next[in.Tag] = &instance{tag: in.Tag, inboundID: in.ID, dir: dir, cfgPath: cfgPath, hash: hash, users: users, pool: in.Protocol.VPNPoolV4}
		policies = append(policies, natPoliciesFor(in)...)
	}
	a.mu.Lock()
	// Carry live processes and metering state over to the new
	// descriptors; removed instances are stopped here.
	for tag, nx := range next {
		if cur, ok := a.insts[tag]; ok {
			nx.proc = cur.proc
			nx.meter = cur.meter
			nx.feedCancel = cur.feedCancel
			nx.authOff = cur.authOff
			nx.discOff = cur.discOff
			nx.lockOff = cur.lockOff
			cur.feedCancel = nil // ownership moved; do not stop it below
		}
	}
	for tag, cur := range a.insts {
		if _, ok := next[tag]; !ok {
			a.stopFeed(cur)
			if cur.proc != nil {
				_ = cur.proc.Stop(context.Background())
			}
		}
	}
	a.insts = next
	a.policies = policies
	a.mu.Unlock()
	out, _ := json.Marshal(combined)
	return out, nil
}

// serverMSSFix is the mssfix budget (bytes) rendered for UDP
// inbounds. mssfix caps the size of the encapsulated UDP packet and
// OpenVPN derives the inner TCP MSS from it net of its own
// encapsulation overhead, so 1400 lands inner packets at the same
// ≤1400-byte budget the strongSwan core enforces with its TCPMSS
// clamp (poolMSSClamp there), with the tls-crypt-v2 overhead making
// the effective inner MSS slightly more conservative still.
// OpenVPN's compiled-in default (1450) is calibrated for clean
// 1500-byte paths and takes no account of PPPoE (1492) or
// dedicated-line encapsulation, so the rendered config pins the
// conservative value explicitly instead of inheriting whatever the
// node's build defaults to. mssfix is UDP-only in OpenVPN — over
// TCP it has no effect — so TCP inbounds do not render it. An
// inbound may override the value with Protocol.OVPNMSSFix.
const serverMSSFix = 1400

func renderServerConf(in model.Inbound, dir string, ipnet *net.IPNet) string {
	var b strings.Builder
	b.WriteString("# generated by Polaris; do not edit\n")
	tcp := in.Transport.Type == model.TransTCP
	if tcp {
		fmt.Fprintf(&b, "port %d\nproto tcp-server\ndev tun\ntopology subnet\n", in.Port)
	} else {
		fmt.Fprintf(&b, "port %d\nproto udp\ndev tun\ntopology subnet\n", in.Port)
	}
	// The bind address: the knob wins when set (it also accepts a
	// hostname, which the generic Listen field's IP-only rendering
	// cannot express); otherwise an IP Listen renders as before and
	// anything else binds all interfaces. Empty knob + non-IP
	// Listen keeps the pre-knob bytes exactly.
	if in.Protocol.OVPNLocal != "" {
		fmt.Fprintf(&b, "local %s\n", in.Protocol.OVPNLocal)
	} else if ip := net.ParseIP(in.Listen); ip != nil {
		fmt.Fprintf(&b, "local %s\n", in.Listen)
	}
	fmt.Fprintf(&b, "ca %s\ncert %s\nkey %s\ndh none\ncrl-verify %s\ntls-crypt-v2 %s\n",
		filepath.Join(dir, "ca.crt"), filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"),
		filepath.Join(dir, "crl.pem"), filepath.Join(dir, "tls-server.key"))
	fmt.Fprintf(&b, "server %s %s\n", ipnet.IP.String(), net.IP(ipnet.Mask).String())
	if !tcp {
		mssFix := serverMSSFix
		if in.Protocol.OVPNMSSFix > 0 {
			mssFix = in.Protocol.OVPNMSSFix
		}
		fmt.Fprintf(&b, "mssfix %d\n", mssFix)
	}
	for _, d := range in.Protocol.VPNDNS {
		fmt.Fprintf(&b, "push \"dhcp-option DNS %s\"\n", d)
	}
	if in.Protocol.OVPNDomain != "" {
		fmt.Fprintf(&b, "push \"dhcp-option DOMAIN %s\"\n", in.Protocol.OVPNDomain)
	}
	if in.Protocol.OVPNRedirectGW {
		b.WriteString("push \"redirect-gateway def1 bypass-dhcp\"\n")
	}
	for _, r := range in.Protocol.OVPNRoutes {
		if _, rn, err := net.ParseCIDR(r); err == nil {
			fmt.Fprintf(&b, "push \"route %s %s\"\n", rn.IP.String(), net.IP(rn.Mask).String())
		}
	}
	if in.Protocol.OVPNMaxClients > 0 {
		fmt.Fprintf(&b, "max-clients %d\n", in.Protocol.OVPNMaxClients)
	}
	// client-to-client is rendered only for a plain "all" grade
	// with no directional group rules: the daemon then routes
	// inter-client traffic internally and it never reaches the
	// iptables FORWARD chain. Every graded mode (off / group /
	// rules present) leaves the directive out so the kernel
	// forwards the traffic and the nat.go policy rules decide.
	// A legacy OVPNClientToClient=true with a non-empty grade or
	// rules therefore does NOT render it — the grade wins.
	if in.Protocol.EffectiveOVPNInterClient() == model.OVPNInterAll && len(in.Protocol.OVPNGroupRules) == 0 {
		b.WriteString("client-to-client\n")
	}
	// User-announced subnets (ccd iroute): the server needs a
	// matching route directive per subnet so packets for it enter
	// the tunnel and OpenVPN's internal routing can hand them to
	// the announcing client, and every client needs the subnet
	// pushed as a route or it would send those packets to its own
	// default gateway instead.
	for _, rn := range userAnnouncedSubnets(in) {
		mask := net.IP(rn.Mask).String()
		fmt.Fprintf(&b, "route %s %s\n", rn.IP.String(), mask)
		fmt.Fprintf(&b, "push \"route %s %s\"\n", rn.IP.String(), mask)
	}
	if hasCCDUsers(in) {
		fmt.Fprintf(&b, "client-config-dir %s\n", filepath.Join(dir, "ccd"))
	}
	fmt.Fprintf(&b, "management %s unix\n", filepath.Join(dir, "mgmt.sock"))
	// The client-disconnect hook records every session teardown
	// (with the daemon's final byte counters) into disconnects.log
	// for the event history: the management interface's own
	// DISCONNECT notification only exists under
	// --management-client-auth, which would hand client
	// authentication to the management connection — a far bigger
	// change than this audit trail warrants (see events.go).
	b.WriteString("script-security 2\n")
	fmt.Fprintf(&b, "client-disconnect %s\n", filepath.Join(dir, "disconnect.sh"))
	if ovpnNeedsAuth(in) {
		fmt.Fprintf(&b, "auth-user-pass-verify %s via-file\n", filepath.Join(dir, "auth.sh"))
	}
	b.WriteString("data-ciphers AES-256-GCM:AES-128-GCM:CHACHA20-POLY1305\n")
	// Batch-2 render knobs: reneg-sec and tun-mtu are mirrored
	// into every client profile (see the panel profile assembly) —
	// the two ends must agree. DCO is opt-out in OpenVPN itself:
	// with the kernel module loaded it engages on its own, and
	// there is no enabling option (rendering one — the old
	// "ovpn-dco" line — is an Options error at startup, verified
	// on 2.7.10). So the toggle renders disable-dco when off and
	// nothing when on; the panel dispatches a DCO inbound solely
	// to nodes advertising vpn-openvpn-dco-v1 (fail-closed).
	if in.Protocol.OVPNRenegSec > 0 {
		fmt.Fprintf(&b, "reneg-sec %d\n", in.Protocol.OVPNRenegSec)
	}
	if in.Protocol.OVPNTunMTU > 0 {
		fmt.Fprintf(&b, "tun-mtu %d\n", in.Protocol.OVPNTunMTU)
	}
	if !in.Protocol.OVPNDCO {
		b.WriteString("disable-dco\n")
	}
	if tcp {
		b.WriteString("tls-version-min 1.2\nauth SHA256\nkeepalive 10 120\nverb 3\n")
	} else {
		b.WriteString("tls-version-min 1.2\nauth SHA256\nkeepalive 10 120\nexplicit-exit-notify 1\nverb 3\n")
	}
	// Administrator escape hatch: the inbound's custom server
	// directives go last, verbatim (validated against the forbidden
	// list at save time — see model.ValidateOVPNServerDirectives), so
	// for repeated options the appended line wins over the rendering
	// above. Empty keeps the output byte-identical to the plain
	// declarative rendering.
	if extra := strings.TrimRight(in.Protocol.OVPNServerDirectives, " \t\r\n"); extra != "" {
		b.WriteString("# polaris: custom server directives\n")
		b.WriteString(extra)
		b.WriteString("\n")
	}
	return b.String()
}

func (a *Adapter) Validate(cfg []byte) error {
	var combined map[string]string
	if len(cfg) > 0 && json.Unmarshal(cfg, &combined) != nil {
		return fmt.Errorf("openvpn: corrupt render digest")
	}
	return nil
}

func (a *Adapter) procFor(inst *instance) *core.Process {
	if inst.proc == nil {
		inst.proc = core.NewProcess("openvpn-"+inst.tag, a.opt.BinPath, a.opt.WorkDir, a.opt.Logger,
			"--config", inst.cfgPath)
		inst.proc.BindToParent = a.opt.BindToParent
		inst.proc.Persist = a.opt.LogStore
		inst.proc.PersistSource = "openvpn-" + inst.tag
	}
	return inst.proc
}

// statTun reports whether the node's tun device is usable. A
// variable so tests can substitute a fake.
var statTun = func() bool {
	st, err := os.Stat("/dev/net/tun")
	return err == nil && !st.IsDir()
}

// checkStartPreconditions fails loudly, before any daemon is spawned,
// on the node conditions that otherwise surface as an opaque
// "exited during startup" from the daemon: no binary configured, and
// no tun device (the classic container-without-tun-passthrough node,
// where openvpn dies with "Cannot open TUN/TAP dev" buried in its
// output). The capability gate checks the same conditions for the
// panel's feature list, but a core can still be started by a spec
// rendered earlier, so Start re-checks.
func (a *Adapter) checkStartPreconditions() error {
	if a.opt.BinPath == "" {
		return fmt.Errorf("openvpn: no openvpn binary configured")
	}
	if !statTun() {
		return fmt.Errorf("openvpn: /dev/net/tun is not available on this node — OpenVPN cannot serve tunnels without a tun device (on a container node, enable tun passthrough)")
	}
	return nil
}

func (a *Adapter) Start(ctx context.Context) error {
	if err := a.checkStartPreconditions(); err != nil {
		return err
	}
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	for _, in := range insts {
		if err := a.procFor(in).Start(ctx); err != nil {
			return err
		}
		a.startFeed(in)
	}
	a.applyNAT(ctx)
	return nil
}

func (a *Adapter) Stop(ctx context.Context) error {
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	a.removeNAT(ctx)
	for _, in := range insts {
		a.stopFeed(in)
		if in.proc != nil {
			_ = in.proc.Stop(ctx)
		}
	}
	if a.opt.LogStore != nil {
		a.opt.LogStore.Close()
	}
	return nil
}

// Reload restarts every instance: spec changes for OpenVPN (new CRL,
// new server certificate, pool changes) all want a fresh daemon in
// batch 1; finer-grained hot paths arrive with batch 2.
func (a *Adapter) Reload(ctx context.Context) error {
	if err := a.checkStartPreconditions(); err != nil {
		return err
	}
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	for _, in := range insts {
		if err := a.procFor(in).Restart(ctx); err != nil {
			return err
		}
		a.startFeed(in) // survives restarts: the loop redials the socket
	}
	a.applyNAT(ctx)
	return nil
}

func (a *Adapter) AddUsers(context.Context, string, []model.User) error { return core.ErrNotSupported }

// Logs returns recent daemon output for the panel's log pane,
// merged across this node's OpenVPN instances (one daemon process
// per inbound). The daemons run in the foreground with no log
// directive, so their output lands in each supervising Process's
// ring buffer; with several instances every line is prefixed with
// its instance tag, since the pane shows one stream per core.
func (a *Adapter) Logs(n int) []string {
	a.mu.Lock()
	tags := make([]string, 0, len(a.insts))
	for tag := range a.insts {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	insts := make([]*instance, 0, len(tags))
	for _, tag := range tags {
		insts = append(insts, a.insts[tag])
	}
	a.mu.Unlock()

	multi := len(insts) > 1
	var out []string
	for _, in := range insts {
		if in.proc == nil {
			continue
		}
		for _, line := range in.proc.Logs(n) {
			if multi {
				line = "[" + in.tag + "] " + line
			}
			out = append(out, line)
		}
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// CollectTraffic and RemoveUsers live in feed.go.

func (a *Adapter) Health(context.Context) model.CoreStatus {
	st := model.CoreStatus{Type: model.CoreOpenVPN, Version: a.opt.Version}
	a.mu.Lock()
	defer a.mu.Unlock()
	st.Inbounds = len(a.insts)
	running := 0
	for _, in := range a.insts {
		if in.proc != nil && in.proc.Running() {
			running++
			if st.PID == 0 {
				st.PID, st.StartedAt = in.proc.PID(), in.proc.StartedAt()
			}
		} else if in.proc != nil && st.Error == "" {
			if err := in.proc.LastError(); err != nil {
				st.Error = in.tag + ": " + err.Error()
			}
		}
	}
	st.Running = len(a.insts) > 0 && running == len(a.insts)
	if len(a.insts) > 0 && running > 0 && running < len(a.insts) && st.Error == "" {
		st.Error = "some openvpn instances are not running"
	}
	return st
}

var runCmd = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// ovpnNeedsAuth reports whether the inbound renders the
// auth-user-pass-verify hook at all: a certpass inbound always
// does; a certificate-only inbound does once any served user's
// override (or a TOTP rule, which only ever forces certpass — see
// EffectiveOVPNMode) makes that user authenticate with a password.
// A pure certificate-only inbound with no overrides keeps the
// pre-batch2 shape exactly: no hook, no auth files.
func ovpnNeedsAuth(in model.Inbound) bool {
	if in.Protocol.OVPNMode == model.OVPNModeCertPass {
		return true
	}
	for _, u := range in.Users {
		if mode, _ := in.Protocol.EffectiveOVPNMode(u.OVPNModeOverride); mode == model.OVPNModeCertPass {
			return true
		}
	}
	return false
}

// writeAuthFiles renders the authentication material for an
// inbound that verifies (ovpnNeedsAuth): the credentials file, the
// lockout policy file and the verify script openvpn calls per
// login.
//
// users.txt rows are tab-separated with five columns (auth.go
// documents the format and the legacy shapes the helper still
// reads): username, VPN password (empty for a certonly user who
// never set one), the user's effective mode on this inbound
// ("certonly" / "certpass" — the per-user override already
// resolved, including the rule that a certonly override never
// bypasses a TOTP requirement), the TOTP seed or the unbound
// marker, and "1" when the user must append a TOTP code. A
// certpass user with no VPN password is not rendered at all: they
// cannot authenticate, and their absence is the refusal (the panel
// documents that a certpass override needs a VPN password set).
//
// auth.sh always execs the agent binary's ovpn-auth helper
// (auth.go) — since ovpn-auth-batch2 the plain password path no
// longer compares in shell, because per-user modes and the failure
// lockout both need the stateful Go implementation; the verdicts
// for the pre-existing cases are unchanged. The helper also
// records failures to auth-failures.log (a failed verification is
// invisible to the management interface — non-deferred via-file
// auth emits no CLIENT notification on failure, verified against
// the real daemon), which the adapter's event drain tails
// (events.go).
func writeAuthFiles(in model.Inbound, dir, helperPath string) error {
	var users strings.Builder
	for _, u := range in.Users {
		if u.VPNUsername == "" {
			continue
		}
		mode, totp := in.Protocol.EffectiveOVPNMode(u.OVPNModeOverride)
		if mode == model.OVPNModeCertPass && u.VPNPassword == "" {
			continue // cannot authenticate; absence is the refusal
		}
		if strings.ContainsAny(u.VPNUsername+u.VPNPassword, "\t\n") {
			return fmt.Errorf("openvpn: inbound %s: VPN credentials must not contain tab or newline", in.Tag)
		}
		seed := u.VPNTOTPSecret
		if seed == "" {
			seed = unboundMarker
		}
		if strings.ContainsAny(seed, "\t\n") {
			return fmt.Errorf("openvpn: inbound %s: TOTP seed must not contain tab or newline", in.Tag)
		}
		totpFlag := "0"
		if totp {
			totpFlag = "1"
		}
		fmt.Fprintf(&users, "%s\t%s\t%s\t%s\t%s\n", u.VPNUsername, u.VPNPassword, mode, seed, totpFlag)
	}
	if err := core.AtomicWrite(filepath.Join(dir, "users.txt"), []byte(users.String()), 0o600); err != nil {
		return err
	}
	cfgRaw, err := json.Marshal(lockoutConfigFor(in.Protocol))
	if err != nil {
		return err
	}
	if err := core.AtomicWrite(filepath.Join(dir, lockoutConfigName), cfgRaw, 0o600); err != nil {
		return err
	}
	exe := helperPath
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return fmt.Errorf("openvpn: inbound %s: locate agent binary for the auth verify helper: %w", in.Tag, err)
		}
	}
	script := "#!/bin/sh\n" +
		"# generated by Polaris; do not edit\n" +
		"exec " + shellQuote(exe) + " ovpn-auth " + shellQuote(dir) + " \"$1\"\n"
	return core.AtomicWrite(filepath.Join(dir, "auth.sh"), []byte(script), 0o700)
}

// writeDisconnectFile renders the client-disconnect hook: one
// tab-separated line per teardown —
// "<unix>\t<cn>\t<source ip>\t<virtual ip>\t<bytes in>\t<bytes out>"
// — appended to disconnects.log, which the adapter's event drain
// tails (events.go). The hook's environment carries the daemon's
// own final counters (bytes_received / bytes_sent). It must never
// interfere with the teardown itself, hence the || true and the
// unconditional exit 0.
func writeDisconnectFile(dir string) error {
	script := "#!/bin/sh\n" +
		"# generated by Polaris; do not edit\n" +
		"printf '%s\\t%s\\t%s\\t%s\\t%s\\t%s\\n' \"$(date +%s)\" \"$common_name\" \"$untrusted_ip\" \"$ifconfig_pool_remote_ip\" \"$bytes_received\" \"$bytes_sent\" >> " + filepath.Join(dir, disconnectsName) + " 2>/dev/null || true\n" +
		"exit 0\n"
	return core.AtomicWrite(filepath.Join(dir, "disconnect.sh"), []byte(script), 0o700)
}

// shellQuote wraps s in single quotes for the rendered verify
// script, escaping embedded quotes. The paths quoted this way are
// panel-controlled (agent binary, inbound work dir), so this only
// has to survive spaces and similar benign characters.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// hasStaticUsers reports whether any served user carries a pinned
// tunnel address (panel-allocated when the inbound enables it).
func hasStaticUsers(in model.Inbound) bool {
	for _, u := range in.Users {
		if u.VPNStaticIP != "" {
			return true
		}
	}
	return false
}

// hasCCDUsers reports whether any served user needs a
// client-config-dir entry: a pinned tunnel address, announced
// subnets (iroute) or per-user push options.
func hasCCDUsers(in model.Inbound) bool {
	for _, u := range in.Users {
		if u.VPNUsername == "" {
			continue
		}
		if u.VPNStaticIP != "" || len(u.OVPNSubnets) > 0 || len(u.OVPNPushRoutes) > 0 || len(u.OVPNPushDNS) > 0 {
			return true
		}
	}
	return false
}

// userAnnouncedSubnets returns the distinct, valid IPv4 subnets any
// served user announces behind their client, sorted for stable
// rendering. The panel validates on write; invalid entries are
// dropped here as a fail-safe rather than breaking the daemon.
func userAnnouncedSubnets(in model.Inbound) []*net.IPNet {
	seen := map[string]bool{}
	var out []*net.IPNet
	for _, u := range in.Users {
		for _, s := range u.OVPNSubnets {
			_, rn, err := net.ParseCIDR(s)
			if err != nil || rn.IP.To4() == nil {
				continue
			}
			key := rn.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, rn)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// writeCCDFiles renders the client-config-dir entries: the pinned
// tunnel address (ifconfig-push), the user's announced subnets
// (iroute — only meaningful together with the server-side route
// renderServerConf emits for the same subnet) and the user's extra
// push options (routes / DNS). Users with none of these keep
// dynamic pool assignment and no ccd entry.
func writeCCDFiles(in model.Inbound, dir string, ipnet *net.IPNet) error {
	if !hasCCDUsers(in) {
		return nil
	}
	ccd := filepath.Join(dir, "ccd")
	if err := os.MkdirAll(ccd, 0o700); err != nil {
		return err
	}
	mask := net.IP(ipnet.Mask).String()
	for _, u := range in.Users {
		if u.VPNUsername == "" {
			continue
		}
		var b strings.Builder
		if u.VPNStaticIP != "" {
			fmt.Fprintf(&b, "ifconfig-push %s %s\n", u.VPNStaticIP, mask)
		}
		for _, s := range u.OVPNSubnets {
			if _, rn, err := net.ParseCIDR(s); err == nil && rn.IP.To4() != nil {
				fmt.Fprintf(&b, "iroute %s %s\n", rn.IP.String(), net.IP(rn.Mask).String())
			}
		}
		for _, r := range u.OVPNPushRoutes {
			if _, rn, err := net.ParseCIDR(r); err == nil && rn.IP.To4() != nil {
				fmt.Fprintf(&b, "push \"route %s %s\"\n", rn.IP.String(), net.IP(rn.Mask).String())
			}
		}
		for _, d := range u.OVPNPushDNS {
			if ip := net.ParseIP(d); ip != nil {
				fmt.Fprintf(&b, "push \"dhcp-option DNS %s\"\n", ip.String())
			}
		}
		if b.Len() == 0 {
			continue
		}
		if err := core.AtomicWrite(filepath.Join(ccd, u.VPNUsername), []byte(b.String()), 0o600); err != nil {
			return err
		}
	}
	return nil
}
