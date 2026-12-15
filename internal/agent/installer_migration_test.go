package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Batch 4 of design vpn-binary-distribution: a node whose pinned
// self-built VPN version fell back to the system packages must not be
// stuck there. These tests pin the three pieces of that contract:
// the fellBackToSystem predicate, ensureCore re-attempting the switch
// on a later apply (and leaving the running core alone when the
// re-attempt lands on the same system binary again), and the escape
// hatch of switching a self-built core back to "system".

func TestFellBackToSystem(t *testing.T) {
	i := &Installer{Dir: filepath.Join(t.TempDir(), "cores")}
	ssDir := filepath.Dir(i.BinPath(model.CoreStrongswan, "6.2.0"))
	ovDir := filepath.Dir(i.BinPath(model.CoreOpenVPN, "2.6.22"))
	cases := []struct {
		typ    model.CoreType
		ver    string
		binDir string
		want   bool
	}{
		{model.CoreStrongswan, "6.2.0", ssDir, false},      // running the pinned self-built build
		{model.CoreStrongswan, "6.2.0", "/usr/sbin", true}, // fell back to the system packages
		{model.CoreStrongswan, "v6.2.0", "/usr/lib/ipsec", true},
		{model.CoreStrongswan, "system", "/usr/sbin", false}, // system is the ask, not a fallback
		{model.CoreStrongswan, "", "/usr/sbin", false},
		{model.CoreOpenVPN, "2.6.22", ovDir, false},
		{model.CoreOpenVPN, "2.6.22", "/usr/sbin", true},
		{model.CoreOpenVPN, "system", "/usr/sbin", false},
		{model.CoreXray, "1.8.0", "/anywhere", false}, // not a VPN core: never a "fallback"
	}
	for _, c := range cases {
		if got := i.fellBackToSystem(c.typ, c.ver, c.binDir); got != c.want {
			t.Errorf("fellBackToSystem(%s, %q, %q) = %v, want %v", c.typ, c.ver, c.binDir, got, c.want)
		}
	}
	var nilInst *Installer
	if nilInst.fellBackToSystem(model.CoreStrongswan, "6.2.0", "/usr/sbin") {
		t.Error("nil installer must not report a fallback")
	}
}

// migrationAgent builds an agent whose strongSwan core is a fake
// adapter pinned at spec version 6.2.0 but running out of binDir
// (the system packages, after a batch 2/3 coexistence fallback).
func migrationAgent(t *testing.T, inst *Installer, log *callLog, binDir string) (*Agent, *fakeCore) {
	t.Helper()
	dir := t.TempDir()
	old := newFake(model.CoreStrongswan, log, false)
	a := &Agent{cfg: Config{DataDir: dir}, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		cores: map[model.CoreType]*managed{}, installer: inst}
	a.cores[model.CoreStrongswan] = &managed{
		spec:    model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"},
		adapter: old, binDir: binDir,
		cfgPath: filepath.Join(dir, "run", "strongswan.cfg")}
	return a, old
}

func writeUsableStrongswanDir(t *testing.T, inst *Installer, ver string) string {
	t.Helper()
	dir := filepath.Dir(inst.BinPath(model.CoreStrongswan, ver))
	for _, name := range []string{"charon", "swanctl"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The self-built version has since become installable (here: already
// on disk): the next apply with an unchanged spec version completes
// the switch — old core stopped, new adapter built on the version
// directory, "current" flipped to it.
func TestEnsureCoreRetriesFallbackSwitch(t *testing.T) {
	inst := &Installer{Dir: filepath.Join(t.TempDir(), "cores")}
	vdir := writeUsableStrongswanDir(t, inst, "6.2.0")
	log := &callLog{}
	a, old := migrationAgent(t, inst, log, "/usr/sbin")

	nm, prev, err := a.ensureCore(context.Background(),
		model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if prev == nil || prev.adapter != old {
		t.Fatalf("prev = %v, want the replaced system core", prev)
	}
	if nm == nil || nm == prev {
		t.Fatalf("nm = %v, want a freshly built core", nm)
	}
	if nm.binDir != vdir {
		t.Fatalf("nm.binDir = %q, want the self-built version dir %q", nm.binDir, vdir)
	}
	if !slices.Contains(log.all(), "strongswan:stop") {
		t.Fatalf("old core was not stopped, calls %v", log.all())
	}
	target, err := os.Readlink(filepath.Join(inst.Dir, "strongswan", "current"))
	if err != nil || target != "6.2.0" {
		t.Fatalf("current link = %q, %v; want 6.2.0", target, err)
	}
}

// The re-attempt falls back again (release still unreachable): the
// running system core is kept as-is — no adapter rebuild, no stop,
// no tunnel churn for a switch that did not happen.
func TestEnsureCoreFallbackAgainKeepsRunningCore(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}} // nothing published: every fetch 404s
	_, client := fakeGHClient(t, gh)
	fakePaths(t, map[string]bool{"charon": true, "swanctl": true})
	inst := &Installer{Dir: filepath.Join(t.TempDir(), "cores"), HTTP: client}
	log := &callLog{}
	a, old := migrationAgent(t, inst, log, "/usr/sbin")

	nm, prev, err := a.ensureCore(context.Background(),
		model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if prev != nil {
		t.Fatalf("prev = %v, want no switch", prev)
	}
	if nm == nil || nm.adapter != old {
		t.Fatalf("nm = %v, want the untouched running core", nm)
	}
	if slices.Contains(log.all(), "strongswan:stop") {
		t.Fatalf("running core was stopped for a switch that did not happen, calls %v", log.all())
	}
}

// The escape hatch (design §7.4): a core running a self-built version
// can be switched back to the system packages by choosing "system".
func TestEnsureCoreSwitchBackToSystem(t *testing.T) {
	inst := &Installer{Dir: filepath.Join(t.TempDir(), "cores")}
	vdir := writeUsableStrongswanDir(t, inst, "6.2.0")
	fakePaths(t, map[string]bool{"charon": true, "swanctl": true})
	log := &callLog{}
	a, old := migrationAgent(t, inst, log, vdir)

	nm, prev, err := a.ensureCore(context.Background(),
		model.CoreSpec{Type: model.CoreStrongswan, Version: "system"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if prev == nil || prev.adapter != old {
		t.Fatalf("prev = %v, want the replaced self-built core", prev)
	}
	if nm == nil || nm.binDir != "/usr/sbin" {
		t.Fatalf("nm.binDir = %q, want the system charon dir /usr/sbin", nm.binDir)
	}
	if !slices.Contains(log.all(), "strongswan:stop") {
		t.Fatalf("old core was not stopped, calls %v", log.all())
	}
}
