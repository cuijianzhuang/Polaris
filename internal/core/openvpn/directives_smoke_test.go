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

// Real-binary syntax smoke for the custom-directives append block:
// a server.conf rendered with real PKI material plus one harmless
// appended directive (verb 4) and one appended push route must be
// accepted by the real openvpn 2.6.22 daemon — it has to get past
// option parsing and reach full initialisation. Opt-in like the
// panel e2e: set POLARIS_OVPN_E2E_BIN to the openvpn binary path;
// needs root and a usable /dev/net/tun, skips otherwise.
func TestOVPNCustomDirectivesRealBinarySmoke(t *testing.T) {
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
			ID: "i1", Tag: "ovpn-smoke", Core: model.CoreOpenVPN, Enabled: true, Port: 51194,
			Protocol: model.ProtocolSpec{
				Type: model.ProtoOpenVPN, VPNPoolV4: "10.11.0.0/24",
				OVPNTLSServerKey:     string(serverKey),
				OVPNServerDirectives: "verb 4\npush \"route 10.99.0.0 255.255.255.0\"\n",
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
	cfgPath := filepath.Join(dir, "ovpn-ovpn-smoke", "server.conf")
	conf, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(conf), "# polaris: custom server directives\nverb 4\npush \"route 10.99.0.0 255.255.255.0\"\n") {
		t.Fatalf("rendered conf lacks the append block:\n%s", conf)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--config", cfgPath)
	out, _ := cmd.CombinedOutput()
	text := string(out)
	if strings.Contains(text, "Options error") {
		t.Fatalf("openvpn rejected the rendered config:\n%s", text)
	}
	if !strings.Contains(text, "Initialization Sequence Completed") {
		t.Fatalf("openvpn did not reach full initialisation with the append block:\n%s", text)
	}
}
