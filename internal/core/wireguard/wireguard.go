package wireguard

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

func init() {
	core.Register(model.CoreWireGuard, func(o core.Options) core.CoreAdapter { return New(o) })
}

// instance is one inbound's desired state as Render computed it.
type instance struct {
	tag       string
	inboundID string
	iface     string
	hash      string
	cfg       Interface
	routes    []string // announced subnets of the peer set, unioned
	// owners maps a peer public key to the panel user and pinned
	// tunnel address Render resolved it to: the attribution table
	// metering and sessions read the kernel counters against.
	owners map[string]peerOwner
}

// peerOwner is one peer's panel identity for attribution.
type peerOwner struct {
	userID    string
	virtualIP string
}

type Adapter struct {
	opt core.Options
	ops DeviceOps

	mu              sync.Mutex
	insts           map[string]*instance // by tag, from the latest Render
	policies        []natPolicy          // from the latest Render
	applied         map[string]bool      // interface names currently converged
	appliedPolicies []natPolicy
	stateErr        string
	// meter holds the last-seen cumulative kernel counters per
	// interface and peer public key (meter.go): the baseline the
	// next CollectTraffic diffs against.
	meter map[string]map[string]peerBase
}

func New(o core.Options) *Adapter {
	return newAdapter(o, newNetlinkOps(o.BinPath))
}

func newAdapter(o core.Options, ops DeviceOps) *Adapter {
	return &Adapter{opt: o, ops: ops, insts: map[string]*instance{}, applied: map[string]bool{}, meter: map[string]map[string]peerBase{}}
}

func (a *Adapter) Type() model.CoreType { return model.CoreWireGuard }

func (a *Adapter) Capabilities(v string) model.CapSet {
	return model.CapSet{
		Core:    model.CoreWireGuard,
		Version: v,
		Combos: []model.Combo{
			{Protocol: model.ProtoWireGuard, Transport: model.TransUDP, Security: model.SecNone},
		},
		HotUsers: false,
	}
}

// PerUserTraffic: batch 2 — the kernel peer counters are metered
// per public key and attributed to the owning user (meter.go), so
// the heartbeat may claim per-user traffic for this core.
func (a *Adapter) PerUserTraffic() bool { return true }

// ifaceName derives the kernel interface name from the inbound ID:
// "wg" plus the ID's first 12 sanitised characters (IFNAMSIZ caps
// names at 15 bytes). Inbound IDs are panel-generated and unique,
// so the prefix is unique on a node in practice; the design's
// `wg<inbound short ID>` shape (§9) keeps HA's own WireGuard
// (wg0 and friends) out of this adapter's reach — it only ever
// touches interfaces it derived itself.
func ifaceName(inboundID string) string {
	s := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, inboundID)
	if len(s) > 12 {
		s = s[:12]
	}
	return "wg" + s
}

// Render computes the desired state of every WireGuard inbound in
// the spec and returns the digest document the reconcile loop uses
// for change detection. It performs no host mutation: Start /
// Reload converge the host (the OpenVPN adapter renders files
// here; a wg interface has no files to render).
func (a *Adapter) Render(spec *model.NodeSpec) ([]byte, error) {
	ins := spec.InboundsFor(model.CoreWireGuard)
	sort.Slice(ins, func(i, j int) bool { return ins[i].Tag < ins[j].Tag })
	combined := map[string]string{}
	next := map[string]*instance{}
	var policies []natPolicy
	for _, in := range ins {
		if in.Transport.Type != "" && in.Transport.Type != model.TransUDP {
			return nil, fmt.Errorf("wireguard: inbound %s: unsupported transport %q", in.Tag, in.Transport.Type)
		}
		if in.Protocol.WGServerPrivateKey == "" {
			return nil, fmt.Errorf("wireguard: inbound %s is missing its server private key (design wireguard-mesh fail-closed)", in.Tag)
		}
		if in.Protocol.VPNPoolV4 == "" {
			return nil, fmt.Errorf("wireguard: inbound %s needs an IPv4 pool", in.Tag)
		}
		_, ipnet, err := net.ParseCIDR(in.Protocol.VPNPoolV4)
		if err != nil || ipnet.IP.To4() == nil {
			return nil, fmt.Errorf("wireguard: inbound %s: bad IPv4 pool %q", in.Tag, in.Protocol.VPNPoolV4)
		}
		base := binary.BigEndian.Uint32(ipnet.IP.Mask(ipnet.Mask))
		serverIP := make(net.IP, 4)
		binary.BigEndian.PutUint32(serverIP, base+1) // the server owns the first host address
		ones, _ := ipnet.Mask.Size()

		peers := make([]Peer, 0, len(in.Users))
		owners := make(map[string]peerOwner, len(in.Users))
		routeSet := map[string]bool{}
		for _, u := range in.Users {
			// The panel serves only devices with a live key and a
			// pinned address; anything else is skipped rather
			// than rendered as a broken peer (fail closed).
			if u.WGPubKey == "" || u.VPNStaticIP == "" {
				continue
			}
			allowed := []string{u.VPNStaticIP + "/32"}
			for _, s := range u.WGSubnets {
				if _, rn, err := net.ParseCIDR(s); err == nil && rn.IP.To4() != nil {
					allowed = append(allowed, rn.String())
					routeSet[rn.String()] = true
				}
			}
			peers = append(peers, Peer{PublicKey: u.WGPubKey, PresharedKey: u.WGPresharedKey, AllowedIPs: allowed})
			owners[u.WGPubKey] = peerOwner{userID: u.ID, virtualIP: u.VPNStaticIP}
		}
		sort.Slice(peers, func(i, j int) bool { return peers[i].PublicKey < peers[j].PublicKey })
		routes := make([]string, 0, len(routeSet))
		for r := range routeSet {
			routes = append(routes, r)
		}
		sort.Strings(routes)

		cfg := Interface{
			Name:       ifaceName(in.ID),
			PrivateKey: in.Protocol.WGServerPrivateKey,
			ListenPort: in.Port,
			MTU:        in.Protocol.EffectiveWGMTU(),
			Addresses:  []string{fmt.Sprintf("%s/%d", serverIP.String(), ones)},
			Peers:      peers,
		}
		pols := natPoliciesFor(in)
		policies = append(policies, pols...)
		// The digest covers the NAT policy as well as the interface
		// config: the reconcile loop skips a core whose digest is
		// unchanged, and a group-rules-only edit (batch 3) changes
		// no peer or address — without the policy in the hash it
		// would never reach the node.
		sumBytes, _ := json.Marshal(cfg)
		h := sha256.New()
		h.Write(sumBytes)
		for _, r := range poolPoliciesRules(pols) {
			h.Write([]byte(strings.Join(r.args, " ")))
			h.Write([]byte{0})
		}
		hash := hex.EncodeToString(h.Sum(nil))
		combined[in.Tag] = hash
		next[in.Tag] = &instance{tag: in.Tag, inboundID: in.ID, iface: cfg.Name, hash: hash, cfg: cfg, routes: routes, owners: owners}
	}
	a.mu.Lock()
	a.insts = next
	a.policies = policies
	a.mu.Unlock()
	out, _ := json.Marshal(combined)
	return out, nil
}

func (a *Adapter) Validate(cfg []byte) error {
	var combined map[string]string
	if err := json.Unmarshal(cfg, &combined); err != nil {
		return fmt.Errorf("wireguard: bad rendered digest: %w", err)
	}
	return nil
}

// apply converges the host onto the latest Render's desired state.
func (a *Adapter) apply(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	tags := make([]string, 0, len(a.insts))
	for tag := range a.insts {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	desired := map[string]bool{}
	for _, tag := range tags {
		in := a.insts[tag]
		desired[in.iface] = true
		if err := a.ops.EnsureInterface(ctx, in.cfg); err != nil {
			a.stateErr = err.Error()
			return err
		}
		if err := a.ops.SyncPeers(ctx, in.iface, in.cfg.Peers); err != nil {
			a.stateErr = err.Error()
			return err
		}
		if err := a.ops.SyncRoutes(ctx, in.iface, in.routes); err != nil {
			a.stateErr = err.Error()
			return err
		}
	}
	for name := range a.applied {
		if !desired[name] {
			if err := a.ops.RemoveInterface(ctx, name); err != nil {
				a.stateErr = err.Error()
				return err
			}
		}
	}
	a.removeNAT(ctx, a.appliedPolicies)
	a.applyNAT(ctx, a.policies)
	a.applied = desired
	a.appliedPolicies = a.policies
	a.stateErr = ""
	return nil
}

func (a *Adapter) Start(ctx context.Context) error { return a.apply(ctx) }

func (a *Adapter) Reload(ctx context.Context) error { return a.apply(ctx) }

func (a *Adapter) Stop(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.removeNAT(ctx, a.appliedPolicies)
	for name := range a.applied {
		_ = a.ops.RemoveInterface(ctx, name)
	}
	a.applied = map[string]bool{}
	a.appliedPolicies = nil
	a.stateErr = ""
	return nil
}

func (a *Adapter) AddUsers(context.Context, string, []model.User) error { return core.ErrNotSupported }

func (a *Adapter) RemoveUsers(context.Context, string, []string) error { return core.ErrNotSupported }

// CollectTraffic, OnlineIPs and OnlineWGSessions live in meter.go
// (batch 2): they read the kernel peer table through DeviceOps.

func (a *Adapter) Health(context.Context) model.CoreStatus {
	st := model.CoreStatus{Type: model.CoreWireGuard, Version: a.opt.Version}
	a.mu.Lock()
	defer a.mu.Unlock()
	st.Inbounds = len(a.insts)
	st.Error = a.stateErr
	st.Running = len(a.insts) > 0 && a.stateErr == "" && len(a.applied) == len(a.insts)
	return st
}
