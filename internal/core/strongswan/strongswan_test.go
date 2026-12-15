package strongswan

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

func testOpts(t *testing.T) core.Options {
	t.Helper()
	return core.Options{Version: "5.9", WorkDir: t.TempDir()}
}

func ikeSpec() *model.NodeSpec {
	return &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "i1", Tag: "ikev2-jp", Core: model.CoreStrongswan, Enabled: true,
			Protocol: model.ProtocolSpec{Type: model.ProtoIKEv2, VPNPoolV4: "10.9.0.0/24", VPNDNS: []string{"1.1.1.1", "8.8.8.8"}},
			Security: model.SecuritySpec{Type: model.SecTLS, ServerName: "jp.example.com", CertPEM: "CERT", KeyPEM: "KEY"},
			Users: []model.User{
				{ID: "u1", VPNUsername: "alice", VPNPassword: "s3cret"},
				{ID: "u2", VPNUsername: "bob", VPNPassword: "hunter2"},
				{ID: "u3"}, // no VPN credentials: must be skipped
			},
		}},
	}
}

func TestRenderIKEv2(t *testing.T) {
	a := New(testOpts(t))
	cfg, err := a.Render(ikeSpec())
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	for _, want := range []string{
		"ikev2-jp", "version = 2", "auth = pubkey", "auth = eap-mschapv2",
		"addrs = 10.9.0.0/24", "dns = 1.1.1.1,8.8.8.8",
		`id = "alice"`, `secret = "s3cret"`, `id = "bob"`,
		// Windows built-in client compatibility (design §7).
		"aes128-sha1-modp1024", "aes256-sha256-modp2048",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("config missing %q\n%s", want, s)
		}
	}
	if strings.Contains(s, "u3") {
		t.Errorf("user without VPN credentials leaked into config\n%s", s)
	}
	if err := a.Validate(cfg); err != nil {
		t.Errorf("rendered config does not validate: %v", err)
	}
}

func TestRenderIKEv2RequiresCertificate(t *testing.T) {
	spec := ikeSpec()
	spec.Inbounds[0].Security.CertPEM = ""
	a := New(testOpts(t))
	if _, err := a.Render(spec); err == nil {
		t.Fatal("IKEv2 without a certificate must fail closed (design D4)")
	}
}

func TestRenderRejectsBadPoolAndL2TP(t *testing.T) {
	spec := ikeSpec()
	spec.Inbounds[0].Protocol.VPNPoolV4 = "not-a-cidr"
	a := New(testOpts(t))
	if _, err := a.Render(spec); err == nil {
		t.Fatal("bad pool CIDR must be rejected")
	}
	spec = ikeSpec()
	spec.Inbounds[0].Protocol.Type = model.ProtoL2TP
	if _, err := a.Render(spec); err == nil {
		t.Fatal("L2TP is batch 3 and must be rejected for now")
	}
}

func TestCapabilities(t *testing.T) {
	a := New(testOpts(t))
	cs := a.Capabilities("5.9")
	if !cs.Supports(model.ProtoIKEv2, model.TransUDP, model.SecTLS) {
		t.Fatal("IKEv2 combo missing from capabilities")
	}
	if cs.Supports(model.ProtoL2TP, model.TransUDP, model.SecTLS) {
		t.Fatal("L2TP must not be advertised before batch 3")
	}
}

// swanctl locates credential directories relative to the swanctl.conf
// loaded via --file, so the staged cert/key must sit in x509/ and
// private/ directly next to that file in the work directory.
func TestRenderStagesCertsNextToSwanctlConf(t *testing.T) {
	o := testOpts(t)
	a := New(o)
	if _, err := a.Render(ikeSpec()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"x509/ikev2-jp.pem", "private/ikev2-jp-key.pem"} {
		b, err := os.ReadFile(filepath.Join(o.WorkDir, p))
		if err != nil || len(b) == 0 {
			t.Fatalf("%s: err=%v", p, err)
		}
	}
	if len(a.pools) != 1 || a.pools[0] != "10.9.0.0/24" {
		t.Fatalf("pools=%v", a.pools)
	}
}

func TestPoolNATRules(t *testing.T) {
	rules := poolNATRules([]string{"10.9.0.0/24", "fd00:9::/64"})
	if len(rules) != 10 {
		t.Fatalf("rules=%d, want 10", len(rules))
	}
	if got := rules[0].withVerb("-A"); strings.Join(got, " ") != "-t nat -A POSTROUTING -s 10.9.0.0/24 -j MASQUERADE" {
		t.Fatalf("nat rule: %v", got)
	}
	if got := rules[1].withVerb("-D"); strings.Join(got, " ") != "-D FORWARD -s 10.9.0.0/24 -j ACCEPT" {
		t.Fatalf("fwd rule: %v", got)
	}
	// MSS clamp: both directions, mangle table, SYN-only.
	if got := rules[3].withVerb("-A"); strings.Join(got, " ") != "-t mangle -A FORWARD -s 10.9.0.0/24 -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --set-mss 1360" {
		t.Fatalf("mss out rule: %v", got)
	}
	if got := rules[4].withVerb("-A"); strings.Join(got, " ") != "-t mangle -A FORWARD -d 10.9.0.0/24 -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --set-mss 1360" {
		t.Fatalf("mss in rule: %v", got)
	}
	if rules[5].bin != "ip6tables" {
		t.Fatalf("v6 rule bin=%s", rules[5].bin)
	}
	if got := rules[8].withVerb("-A"); rules[8].bin != "ip6tables" || !strings.Contains(strings.Join(got, " "), "-j TCPMSS --set-mss 1360") {
		t.Fatalf("v6 mss rule: %v", got)
	}
}

// ruleKey identifies an iptables invocation independently of its
// verb (-C/-A/-D), the way the fake firewall below tracks state.
func ruleKey(name string, args []string) string {
	out := []string{name}
	for _, a := range args {
		if a == "-C" || a == "-A" || a == "-D" {
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// The NAT/MSS rule lifecycle against a stateful fake iptables:
// applying installs every rule of every pool exactly once (a second
// apply stacks nothing), and removal deletes the full set.
func TestNATRuleLifecycle(t *testing.T) {
	old := runCmd
	t.Cleanup(func() { runCmd = old })
	installed := map[string]bool{}
	var appends int
	runCmd = func(_ context.Context, name string, args ...string) (string, error) {
		key := ruleKey(name, args)
		for _, a := range args {
			switch a {
			case "-C":
				if installed[key] {
					return "", nil
				}
				return "", fmt.Errorf("exit status 1")
			case "-A":
				installed[key] = true
				appends++
				return "", nil
			case "-D":
				if !installed[key] {
					return "", fmt.Errorf("exit status 1")
				}
				delete(installed, key)
				return "", nil
			}
		}
		return "", nil
	}

	a := New(testOpts(t))
	// The three production pools: IKEv2, L2TP, XAUTH.
	a.pools = []string{"10.9.0.0/24", "10.10.0.0/24", "10.11.0.0/24"}
	ctx := context.Background()
	want := poolNATRules(a.pools)

	a.applyNAT(ctx)
	if appends != len(want) || len(installed) != len(want) {
		t.Fatalf("after apply: appends=%d installed=%d, want %d", appends, len(installed), len(want))
	}
	for _, r := range want {
		if !installed[ruleKey(r.bin, r.withVerb("-A"))] {
			t.Fatalf("rule not installed: %s", r.String())
		}
	}
	// Every pool carries both MSS directions.
	for _, pool := range a.pools {
		for _, dir := range []string{"-s", "-d"} {
			found := false
			for _, r := range want {
				s := r.String()
				if strings.Contains(s, "TCPMSS") && strings.Contains(s, dir+" "+pool) {
					found = true
				}
			}
			if !found {
				t.Fatalf("pool %s missing MSS rule %s", pool, dir)
			}
		}
	}

	a.applyNAT(ctx)
	if appends != len(want) {
		t.Fatalf("second apply stacked rules: appends=%d, want %d", appends, len(want))
	}

	a.removeNAT(ctx)
	if len(installed) != 0 {
		t.Fatalf("after remove: %d rules left: %v", len(installed), installed)
	}
}

// swanctlArgsError mimics a real swanctl's option parser for the
// --load-all invocation: the command accepts only --help/--clear/
// --noprompt/--raw/--pretty/--file (plus the global --uri); anything
// else is refused with "unrecognized option". The adapter once passed
// a made-up --directory flag that every real swanctl rejects — the
// previously lenient stub accepted any arguments, so the bug survived
// until the binary-distribution smoke gate ran a real swanctl. Every
// fake swanctl in this file validates through this helper.
func swanctlArgsError(args []string) error {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--load-all", "--clear", "--noprompt", "--raw", "--pretty", "--help":
		case "--file", "--uri":
			i++ // takes a value
		default:
			return fmt.Errorf("swanctl: unrecognized option '%s'", args[i])
		}
	}
	return nil
}

// The strict fake itself is pinned: --directory (the flag that broke
// production) must be rejected, the adapter's real argument set must
// be accepted.
func TestFakeSwanctlRejectsUnknownOptions(t *testing.T) {
	if err := swanctlArgsError([]string{"--load-all", "--file", "/x/swanctl.conf", "--directory", "/x"}); err == nil {
		t.Fatal("--directory must be rejected like a real swanctl rejects it")
	}
	if err := swanctlArgsError([]string{"--load-all", "--file", "/x/swanctl.conf"}); err != nil {
		t.Fatalf("the adapter's argument set must be accepted: %v", err)
	}
}

func TestLoadAllCommand(t *testing.T) {
	oldRun, oldLook := runCmdEnv, lookPath
	t.Cleanup(func() { runCmdEnv, lookPath = oldRun, oldLook })
	lookPath = func(n string) (string, error) { return "/usr/sbin/" + n, nil }
	var got []string
	var gotEnv []string
	runCmdEnv = func(ctx context.Context, env []string, name string, args ...string) (string, error) {
		if err := swanctlArgsError(args); err != nil {
			return err.Error(), err
		}
		got = append([]string{name}, args...)
		gotEnv = env
		return "", nil
	}
	o := testOpts(t)
	a := New(o)
	if err := a.loadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "/usr/sbin/swanctl --load-all --file " + filepath.Join(o.WorkDir, "swanctl.conf")
	if strings.Join(got, " ") != want {
		t.Fatalf("cmd=%v\nwant %s", got, want)
	}
	// swanctl must get the same STRONGSWAN_CONF as charon: without it
	// its library_init falls back to the compiled-in sysconfdir path
	// and aborts (exit 64) when that file does not exist.
	wantEnv := "STRONGSWAN_CONF=" + filepath.Join(o.WorkDir, "strongswan.conf")
	if len(gotEnv) != 1 || gotEnv[0] != wantEnv {
		t.Fatalf("env=%v\nwant [%s]", gotEnv, wantEnv)
	}
}

// The swanctl shipped next to a self-built charon (same version
// directory) wins over the system PATH one; without a sibling, the
// PATH lookup is the fallback (system-package installs).
func TestLoadAllSwanctlResolution(t *testing.T) {
	oldRun, oldLook := runCmdEnv, lookPath
	t.Cleanup(func() { runCmdEnv, lookPath = oldRun, oldLook })
	lookPath = func(n string) (string, error) { return "/usr/sbin/" + n, nil }
	var got string
	runCmdEnv = func(ctx context.Context, env []string, name string, args ...string) (string, error) {
		if err := swanctlArgsError(args); err != nil {
			return err.Error(), err
		}
		got = name
		return "", nil
	}
	o := testOpts(t)
	binDir := t.TempDir()
	o.BinPath = filepath.Join(binDir, "charon")
	a := New(o)
	if err := a.loadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got != "/usr/sbin/swanctl" {
		t.Fatalf("no sibling: cmd=%q, want the PATH swanctl", got)
	}
	if err := os.WriteFile(filepath.Join(binDir, "swanctl"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.loadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(binDir, "swanctl"); got != want {
		t.Fatalf("sibling present: cmd=%q, want %q", got, want)
	}
}

func l2tpSpec() *model.NodeSpec {
	return &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "i2", Tag: "l2tp-jp", Core: model.CoreStrongswan, Enabled: true, Port: 1701,
			Protocol: model.ProtocolSpec{Type: model.ProtoL2TP, VPNPSK: "sharedsecret", VPNPoolV4: "10.10.0.0/24", VPNDNS: []string{"1.1.1.1"}},
			Users: []model.User{
				{ID: "u1", VPNUsername: "alice", VPNPassword: "s3cret"},
				{ID: "u3"}, // no credentials: skipped everywhere
			},
		}},
	}
}

func TestRenderL2TP(t *testing.T) {
	oldChap := chapSecretsPath
	chapSecretsPath = filepath.Join(t.TempDir(), "chap-secrets")
	t.Cleanup(func() { chapSecretsPath = oldChap })
	o := testOpts(t)
	a := New(o)
	cfg, err := a.Render(l2tpSpec())
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	for _, want := range []string{"version = 1", "mode = transport", "local_ts = dynamic[17/1701]", "ike-l2tp-jp", `"sharedsecret"`, "eap-alice"} {
		if !strings.Contains(s, want) {
			t.Fatalf("config missing %q:\n%s", want, s)
		}
	}
	xl, err := os.ReadFile(filepath.Join(o.WorkDir, "xl2tpd.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(xl), "ip range = 10.10.0.2-10.10.0.254") || !strings.Contains(string(xl), "local ip = 10.10.0.1") {
		t.Fatalf("xl2tpd.conf:\n%s", xl)
	}
	chap, err := os.ReadFile(chapSecretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(chap), "alice * s3cret *") {
		t.Fatalf("chap-secrets:\n%s", chap)
	}
	if !a.hasL2TP {
		t.Fatal("hasL2TP not set")
	}
}

func TestRenderL2TPRequiresPSK(t *testing.T) {
	a := New(testOpts(t))
	spec := l2tpSpec()
	spec.Inbounds[0].Protocol.VPNPSK = ""
	if _, err := a.Render(spec); err == nil {
		t.Fatal("L2TP without a PSK must fail closed")
	}
}

func TestPoolGatewayRange(t *testing.T) {
	gw, first, last, err := poolGatewayRange("192.168.9.0/29")
	if err != nil || gw != "192.168.9.1" || first != "192.168.9.2" || last != "192.168.9.6" {
		t.Fatalf("gw=%s first=%s last=%s err=%v", gw, first, last, err)
	}
	if _, _, _, err := poolGatewayRange("10.0.0.0/31"); err == nil {
		t.Fatal("a /31 pool must be rejected")
	}
}

func ipsecSpec(group string) *model.NodeSpec {
	return &model.NodeSpec{
		NodeID: "n1",
		Inbounds: []model.Inbound{{
			ID: "i3", Tag: "ipsec-jp", Core: model.CoreStrongswan, Enabled: true, Port: 500,
			Protocol: model.ProtocolSpec{Type: model.ProtoIPSec, VPNPSK: "groupsecret", VPNGroup: group, VPNPoolV4: "10.11.0.0/24", VPNDNS: []string{"1.1.1.1", "8.8.8.8"}},
			Users:    []model.User{{ID: "u1", VPNUsername: "alice", VPNPassword: "s3cret"}},
		}},
	}
}

func TestRenderIPSecAggressive(t *testing.T) {
	a := New(testOpts(t))
	cfg, err := a.Render(ipsecSpec("roadwarriors"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	for _, want := range []string{"version = 1", "aggressive = yes", "auth = xauth", "xauth-alice", "pools = ipsec-jp", "addrs = 10.11.0.0/24", "dns = 1.1.1.1,8.8.8.8", `"roadwarriors"`, `"groupsecret"`, "local_ts = 0.0.0.0/0"} {
		if !strings.Contains(s, want) {
			t.Fatalf("config missing %q:\n%s", want, s)
		}
	}
}

func TestRenderIPSecMainMode(t *testing.T) {
	a := New(testOpts(t))
	cfg, err := a.Render(ipsecSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "aggressive") {
		t.Fatalf("no group name must mean main mode:\n%s", cfg)
	}
}

func TestRenderIPSecRequiresPSK(t *testing.T) {
	a := New(testOpts(t))
	spec := ipsecSpec("")
	spec.Inbounds[0].Protocol.VPNPSK = ""
	if _, err := a.Render(spec); err == nil {
		t.Fatal("IPsec without a group PSK must fail closed")
	}
}

// includePatterns extracts the include targets from a strongswan.conf
// body.
func includePatterns(conf string) []string {
	var out []string
	for _, line := range strings.Split(conf, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "include ") {
			out = append(out, strings.TrimSpace(strings.TrimPrefix(line, "include ")))
		}
	}
	return out
}

// TestRenderStagesSelfContainedCharonConf guards the production
// failure where charon exited 66 during startup even after its
// include directories were created: the staged strongswan.conf used
// load_modular with includes of strongswan.d/charon/*.conf, but in
// modular mode the plugin set is enumerated from the per-plugin
// sections those drop-ins carry — the workdir copies had none, so
// nonce/sha1 never loaded, critical features (NONCE_GEN, HASH_SHA1)
// stayed unmet and charon aborted initialization (exit 66). The
// staged config must stay self-contained: no load_modular, no
// includes, so charon falls back to its compiled-in default plugin
// list.
func TestRenderStagesSelfContainedCharonConf(t *testing.T) {
	o := testOpts(t)
	a := New(o)
	if _, err := a.Render(ikeSpec()); err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(filepath.Join(o.WorkDir, "strongswan.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if string(conf) != charonConf {
		t.Fatalf("staged strongswan.conf = %q, want the adapter's charonConf", conf)
	}
	if strings.Contains(string(conf), "load_modular") {
		t.Error("strongswan.conf must not enable load_modular (plugin set would come from drop-in files the workdir does not have)")
	}
	if patterns := includePatterns(string(conf)); len(patterns) != 0 {
		t.Errorf("strongswan.conf must not include external files, got %v", patterns)
	}
	// The swanctl credential directories must exist too: they are
	// otherwise only created by staging a certificate.
	for _, dir := range []string{"x509", "private"} {
		if st, err := os.Stat(filepath.Join(o.WorkDir, dir)); err != nil || !st.IsDir() {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

// TestPrepareRuntimeSelfHeals: a node whose runtime directories were
// wiped recovers on the next prepare (Render, Start and Reload all
// call it) without manual surgery.
func TestPrepareRuntimeSelfHeals(t *testing.T) {
	o := testOpts(t)
	a := New(o)
	if err := a.prepareRuntime(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"x509", "private"} {
		if err := os.RemoveAll(filepath.Join(o.WorkDir, dir)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.prepareRuntime(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"x509", "private"} {
		if st, err := os.Stat(filepath.Join(o.WorkDir, dir)); err != nil || !st.IsDir() {
			t.Errorf("%s: %v", dir, err)
		}
	}
}
