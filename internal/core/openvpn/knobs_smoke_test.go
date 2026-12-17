package openvpn

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
)

// Real-binary syntax smoke for the batch-2 render knobs: a
// server.conf rendered with every knob set (TCP mode, local pinned
// to loopback) must be accepted by the real openvpn 2.6.22 daemon
// and reach full initialisation, with no Options error. DCO is
// deliberately NOT enabled here: this environment has no
// ovpn_dco_v2 kernel module, and the DCO path is fail-closed at the
// panel/agent layers (covered by unit tests) — claiming a DCO
// start here would be exactly the false positive the gate exists
// to prevent. Opt-in like the directives smoke: set
// POLARIS_OVPN_E2E_BIN to the openvpn binary path; needs root and
// a usable /dev/net/tun, skips otherwise. The daemon runs inside
// `unshare -rn` when available so the smoke never touches the
// host's network state.
func TestOVPNKnobsRealBinarySmoke(t *testing.T) {
	bin := os.Getenv("POLARIS_OVPN_E2E_BIN")
	if bin == "" {
		t.Skip("POLARIS_OVPN_E2E_BIN not set: real-binary smoke not run")
	}
	if out, err := exec.Command(bin, "--version").CombinedOutput(); err != nil ||
		!strings.Contains(string(out), "OpenVPN 2.6") {
		t.Skipf("binary at %q is not a runnable OpenVPN 2.6: %v %s", bin, err, out)
	}
	if os.Geteuid() != 0 {
		t.Skip("real-binary smoke needs root (tun device)")
	}

	ca, err := pki.NewVPNCa()
	if err != nil {
		t.Fatal(err)
	}
	certPEM, keyPEM, _, err := ca.SignServerCert("server", nil, nil, 365)
	if err != nil {
		t.Fatal(err)
	}
	crlPEM, err := ca.BuildCRL(nil, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := pki.TLSCryptServerKey()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	spec := &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "i1", Tag: "ovpn-knobs", Core: model.CoreOpenVPN, Enabled: true, Port: 51195,
			Transport: model.TransportSpec{Type: model.TransTCP},
			Protocol: model.ProtocolSpec{
				Type: model.ProtoOpenVPN, VPNPoolV4: "10.12.0.0/24",
				OVPNTLSServerKey: string(serverKey),
				OVPNLocal:        "127.0.0.1",
				OVPNDomain:       "corp.example.com",
				OVPNRenegSec:     1800,
				OVPNTunMTU:       1400,
				OVPNMSSFix:       1300, // TCP: must NOT render (mssfix is UDP-only)
			},
			Security: model.SecuritySpec{
				CACertPEM: string(ca.CertPEM), CertPEM: string(certPEM),
				KeyPEM: string(keyPEM), CRLPEM: string(crlPEM),
			},
		}},
	}
	if _, err := a.Render(spec); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "ovpn-ovpn-knobs", "server.conf")
	conf, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"local 127.0.0.1\n",
		"push \"dhcp-option DOMAIN corp.example.com\"\n",
		"reneg-sec 1800\n",
		"tun-mtu 1400\n",
	} {
		if !strings.Contains(string(conf), want) {
			t.Fatalf("rendered conf missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(string(conf), "mssfix") {
		t.Fatalf("TCP conf must not render mssfix:\n%s", conf)
	}
	if strings.Contains(string(conf), "ovpn-dco") {
		t.Fatalf("smoke conf must not enable DCO (no module in this environment):\n%s", conf)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if unshare, err := exec.LookPath("unshare"); err == nil {
		cmd = exec.CommandContext(ctx, unshare, "-rn", "sh", "-c",
			"ip link set lo up 2>/dev/null; exec \"$0\" --config \"$1\"", bin, cfgPath)
	} else {
		cmd = exec.CommandContext(ctx, bin, "--config", cfgPath)
	}
	out, _ := cmd.CombinedOutput()
	text := string(out)
	if strings.Contains(text, "Options error") {
		t.Fatalf("openvpn rejected the knobs config:\n%s", text)
	}
	if !strings.Contains(text, "Initialization Sequence Completed") {
		t.Fatalf("openvpn did not reach full initialisation with all knobs set:\n%s", text)
	}
}
