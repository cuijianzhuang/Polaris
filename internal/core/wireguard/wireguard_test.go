package wireguard

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// fakeOps records every device mutation instead of touching the
// host, so the reconcile logic is testable without a WireGuard
// kernel (the sandbox has none; real-device smoke is a follow-up).
type fakeOps struct {
	ensured map[string]Interface
	peers   map[string][]Peer
	routes  map[string][]string
	removed []string
	err     error
	// states is the fake kernel peer table Peers() reads back;
	// tests drive metering by rewriting it between collects.
	states   map[string][]PeerState
	peersErr error
}

func newFakeOps() *fakeOps {
	return &fakeOps{ensured: map[string]Interface{}, peers: map[string][]Peer{}, routes: map[string][]string{}, states: map[string][]PeerState{}}
}

func (f *fakeOps) EnsureInterface(ctx context.Context, cfg Interface) error {
	if f.err != nil {
		return f.err
	}
	f.ensured[cfg.Name] = cfg
	return nil
}

func (f *fakeOps) SyncPeers(ctx context.Context, name string, peers []Peer) error {
	if f.err != nil {
		return f.err
	}
	f.peers[name] = peers
	return nil
}

func (f *fakeOps) SyncRoutes(ctx context.Context, name string, cidrs []string) error {
	if f.err != nil {
		return f.err
	}
	f.routes[name] = cidrs
	return nil
}

func (f *fakeOps) RemoveInterface(ctx context.Context, name string) error {
	f.removed = append(f.removed, name)
	delete(f.ensured, name)
	return nil
}

func (f *fakeOps) Peers(ctx context.Context, name string) ([]PeerState, error) {
	if f.peersErr != nil {
		return nil, f.peersErr
	}
	return append([]PeerState(nil), f.states[name]...), nil
}

// recordCmd swaps the package runCmd for a recorder: -C checks fail
// (rule absent, so apply proceeds to -A), everything else succeeds.
func recordCmd(t *testing.T) *[][]string {
	t.Helper()
	var calls [][]string
	old := runCmd
	runCmd = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		for _, a := range args {
			if a == "-C" {
				return nil, errors.New("rule does not exist")
			}
		}
		return nil, nil
	}
	t.Cleanup(func() { runCmd = old })
	return &calls
}

func hasCall(calls [][]string, want ...string) bool {
	for _, c := range calls {
		joined := strings.Join(c, " ")
		ok := true
		for _, w := range want {
			if !strings.Contains(joined, w) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func testKey(t *testing.T) string {
	t.Helper()
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(k.Bytes())
}

func wgSpec(t *testing.T, c2c bool) *model.NodeSpec {
	t.Helper()
	serverPriv := testKey(t)
	return &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "w1", Tag: "wg-jp", Core: model.CoreWireGuard, Port: 51820, Enabled: true,
			Protocol: model.ProtocolSpec{
				Type: model.ProtoWireGuard, VPNPoolV4: "10.13.0.0/24",
				WGServerPrivateKey: serverPriv, WGClientToClient: c2c,
			},
			Users: []model.User{{
				ID: "alice", WGPubKey: testKey(t), WGPresharedKey: testKey(t),
				VPNStaticIP: "10.13.0.2", WGSubnets: []string{"192.168.7.0/24"},
			}, {
				// No key material: must be skipped, never rendered
				// as a broken peer.
				ID: "ghost",
			}},
		}},
	}
}

func TestWGRenderApplySyncsInterfacePeersRoutesAndNAT(t *testing.T) {
	calls := recordCmd(t)
	ops := newFakeOps()
	a := newAdapter(core.Options{}, ops)
	spec := wgSpec(t, false)

	digest, err := a.Render(spec)
	if err != nil {
		t.Fatal(err)
	}
	var combined map[string]string
	if err := json.Unmarshal(digest, &combined); err != nil || combined["wg-jp"] == "" {
		t.Fatalf("digest = %s, err = %v", digest, err)
	}
	again, err := a.Render(spec)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(digest) {
		t.Fatal("digest must be stable for an unchanged spec")
	}
	if err := a.Validate(digest); err != nil {
		t.Fatal(err)
	}

	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg, ok := ops.ensured["wgw1"]
	if !ok {
		t.Fatalf("interfaces ensured = %v, want wgw1", ops.ensured)
	}
	if len(cfg.Addresses) != 1 || cfg.Addresses[0] != "10.13.0.1/24" {
		t.Fatalf("server address = %v, want [10.13.0.1/24] (pool base + 1)", cfg.Addresses)
	}
	if cfg.MTU != model.DefaultWGMTU {
		t.Fatalf("MTU = %d, want default %d", cfg.MTU, model.DefaultWGMTU)
	}
	if cfg.ListenPort != 51820 {
		t.Fatalf("listen port = %d, want 51820", cfg.ListenPort)
	}
	peers := ops.peers["wgw1"]
	if len(peers) != 1 {
		t.Fatalf("peers = %+v, want exactly alice (keyless user skipped)", peers)
	}
	if peers[0].PresharedKey == "" {
		t.Fatal("peer PSK missing")
	}
	if got := strings.Join(peers[0].AllowedIPs, ","); got != "10.13.0.2/32,192.168.7.0/24" {
		t.Fatalf("peer AllowedIPs = %q, want pinned /32 + announced subnet", got)
	}
	if got := ops.routes["wgw1"]; len(got) != 1 || got[0] != "192.168.7.0/24" {
		t.Fatalf("routes = %v, want the announced subnet", got)
	}
	// NAT: masquerade out, MSS clamp, and — client-to-client off —
	// the pool->pool DROP ahead of the blanket accepts.
	if !hasCall(*calls, "POSTROUTING", "MASQUERADE", "-A") {
		t.Fatal("MASQUERADE rule not applied")
	}
	if !hasCall(*calls, "TCPMSS", "--set-mss", "1360", "-A") {
		t.Fatal("MSS clamp rule not applied")
	}
	if !hasCall(*calls, "FORWARD", "-s", "10.13.0.0/24", "-d", "10.13.0.0/24", "DROP") {
		t.Fatal("pool->pool DROP missing with client-to-client off")
	}
	st := a.Health(context.Background())
	if !st.Running || st.Inbounds != 1 || st.Error != "" {
		t.Fatalf("health = %+v, want running with 1 inbound", st)
	}
	if !a.PerUserTraffic() {
		t.Fatal("batch 2 meters per-user traffic; the adapter must claim it")
	}
}

func TestWGClientToClientOmitsDrop(t *testing.T) {
	calls := recordCmd(t)
	ops := newFakeOps()
	a := newAdapter(core.Options{}, ops)
	if _, err := a.Render(wgSpec(t, true)); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if hasCall(*calls, "DROP") {
		t.Fatal("pool->pool DROP must not be rendered when client-to-client is on")
	}
	if !hasCall(*calls, "FORWARD", "ACCEPT", "-A") {
		t.Fatal("blanket FORWARD accepts missing")
	}
}

func TestWGRenderFailsClosed(t *testing.T) {
	a := newAdapter(core.Options{}, newFakeOps())
	spec := wgSpec(t, false)
	spec.Inbounds[0].Protocol.WGServerPrivateKey = ""
	if _, err := a.Render(spec); err == nil {
		t.Fatal("render without a server private key must fail")
	}
	spec = wgSpec(t, false)
	spec.Inbounds[0].Protocol.VPNPoolV4 = ""
	if _, err := a.Render(spec); err == nil {
		t.Fatal("render without a pool must fail")
	}
}

func TestWGReloadRemovesDroppedInboundAndStopCleansUp(t *testing.T) {
	calls := recordCmd(t)
	ops := newFakeOps()
	a := newAdapter(core.Options{}, ops)
	if _, err := a.Render(wgSpec(t, false)); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The inbound disappears from the spec: Reload must remove
	// the interface and its NAT rules.
	if _, err := a.Render(&model.NodeSpec{NodeID: "n1"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ops.removed) != 1 || ops.removed[0] != "wgw1" {
		t.Fatalf("removed = %v, want [wgw1]", ops.removed)
	}
	if !hasCall(*calls, "-D", "MASQUERADE") {
		t.Fatal("NAT rules of the dropped inbound were not removed")
	}
	if st := a.Health(context.Background()); st.Running {
		t.Fatal("health must not report running with no inbounds")
	}

	// Stop on a live adapter removes interfaces and rules too.
	if _, err := a.Render(wgSpec(t, false)); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	if err := a.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ops.removed) != 2 {
		t.Fatalf("removed after stop = %v, want wgw1 removed again", ops.removed)
	}
	if !hasCall(*calls, "-D", "MASQUERADE") {
		t.Fatal("stop did not remove NAT rules")
	}
}

func TestWGApplyErrorSurfacesInHealth(t *testing.T) {
	recordCmd(t)
	ops := newFakeOps()
	ops.err = errors.New("boom")
	a := newAdapter(core.Options{}, ops)
	if _, err := a.Render(wgSpec(t, false)); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(context.Background()); err == nil {
		t.Fatal("start must surface the device error")
	}
	if st := a.Health(context.Background()); st.Running || st.Error == "" {
		t.Fatalf("health = %+v, want not-running with the error recorded", st)
	}
}

func TestWGIfaceName(t *testing.T) {
	if got := ifaceName("w1"); got != "wgw1" {
		t.Fatalf("ifaceName(w1) = %q, want wgw1", got)
	}
	long := ifaceName("0123456789abcdef0123456789abcdef")
	if len(long) > 15 {
		t.Fatalf("ifaceName must fit IFNAMSIZ (15), got %q (%d chars)", long, len(long))
	}
	if got := ifaceName("a/b c"); strings.ContainsAny(got, "/ ") {
		t.Fatalf("ifaceName must sanitise, got %q", got)
	}
}
