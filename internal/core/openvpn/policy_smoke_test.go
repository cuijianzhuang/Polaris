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

// Real-binary smoke for the traffic-policy batch: an inbound with
// every policy active at once (host block, group grade, directional
// group rules, DMZ) renders a server.conf the real openvpn 2.6.22
// daemon accepts to full initialisation — graded mode must NOT
// contain client-to-client — and the adapter's rule set for the
// inbound is well-formed. Opt-in like the other smokes:
// POLARIS_OVPN_E2E_BIN points at the daemon; needs root + tun.
// iptables itself cannot initialise inside this sandbox (nft is
// blocked by the outer VM), so rule *application* is not exercised
// here — rendering is covered by policy_test.go.
func TestOVPNPolicyRealBinarySmoke(t *testing.T) {
	bin := os.Getenv("POLARIS_OVPN_E2E_BIN")
	if bin == "" {
		t.Skip("POLARIS_OVPN_E2E_BIN not set: real-binary smoke not run")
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
	in := policyInbound(model.ProtocolSpec{
		OVPNTLSServerKey:    string(serverKey),
		OVPNStaticIP:        true,
		OVPNBlockHostAccess: true,
		OVPNInterClient:     model.OVPNInterGroup,
		OVPNGroupRules:      []model.OVPNGroupRule{{From: "staff", To: "guests"}},
		OVPNDMZUser:         "dmz",
		OVPNDMZIP:           "10.11.0.5",
	},
		model.User{ID: "a", VPNUsername: "a", VPNStaticIP: "10.11.0.2", OVPNGroups: []string{"staff"}},
		model.User{ID: "b", VPNUsername: "b", VPNStaticIP: "10.11.0.3", OVPNGroups: []string{"staff"}, OVPNSubnets: []string{"192.168.7.0/24"}},
		model.User{ID: "c", VPNUsername: "c", VPNStaticIP: "10.11.0.4", OVPNGroups: []string{"guests"}},
		model.User{ID: "dmz", VPNUsername: "dmz", VPNStaticIP: "10.11.0.5", OVPNGroups: []string{"staff"}},
	)
	in.Security = model.SecuritySpec{
		CACertPEM: string(ca.CertPEM), CertPEM: string(certPEM),
		KeyPEM: string(keyPEM), CRLPEM: string(crlPEM),
	}
	spec := &model.NodeSpec{NodeID: "n1", Inbounds: []model.Inbound{in}}
	if _, err := a.Render(spec); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "ovpn-ovpn-pol", "server.conf")
	conf, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(conf), "client-to-client") {
		t.Fatalf("graded config must not render client-to-client:\n%s", conf)
	}
	// The policy rule set must include every feature's signature rule.
	rs := rulesFor(in)
	for _, want := range []string{inputDrop, fwdPoolDrop,
		"iptables -t nat -A PREROUTING ! -s 10.11.0.0/24 -d 10.11.0.0/24 -j DNAT --to-destination 10.11.0.5",
		"iptables -A FORWARD -s 10.11.0.2/32 -d 10.11.0.4/32 -j ACCEPT", // staff -> guests rule
	} {
		if !hasRule(rs, want) {
			t.Fatalf("policy rules missing %q:\n%v", want, rs)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--config", cfgPath)
	out, _ := cmd.CombinedOutput()
	text := string(out)
	if strings.Contains(text, "Options error") {
		t.Fatalf("openvpn rejected the policy config:\n%s", text)
	}
	if !strings.Contains(text, "Initialization Sequence Completed") {
		t.Fatalf("openvpn did not reach full initialisation with the policy config:\n%s", text)
	}
}
