package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// hysteriaFixture serves one hysteria release (raw binary + hashes.txt)
// through the fake GitHub transport, so Ensure can install it offline.
func hysteriaFixture(t *testing.T, version string, binary []byte) *Installer {
	t.Helper()
	gh := &fakeGitHub{assets: map[string][]byte{}}
	asset := "hysteria-linux-" + runtime.GOARCH
	sum := sha256.Sum256(binary)
	gh.add("apernet/hysteria", "app/v"+version, asset, binary)
	gh.add("apernet/hysteria", "app/v"+version, "hashes.txt",
		[]byte(hex.EncodeToString(sum[:])+"  "+asset+"\n"))
	srv := httptest.NewServer(gh)
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Host = r.URL.Host // keep github.com vs api.github.com for the fake
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
	return &Installer{Dir: t.TempDir(), HTTP: client}
}

func goodCoreScript(marker string) []byte {
	return []byte("#!/bin/sh\n# " + marker + "\nexit 0\n")
}

// A version directory that is present but incomplete must never be
// treated as installed: Ensure has to drop it and reinstall, whatever
// shape the damage takes (this is the BWG-HK incident: the 2.14.1
// directory existed, the binary was not where it belonged, and the
// switch flipped to a core that could not start).
func TestEnsureReinstallsIncompleteVersionDir(t *testing.T) {
	good := goodCoreScript("good-hysteria")
	cs := model.CoreSpec{Type: model.CoreHysteria, Version: "2.14.1"}

	cases := map[string]func(t *testing.T, dir string){
		"binary missing": func(t *testing.T, dir string) {
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, "leftover"), []byte("x"), 0o644)
		},
		"binary empty": func(t *testing.T, dir string) {
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, "hysteria-linux-"+runtime.GOARCH), nil, 0o755)
		},
		"binary not executable": func(t *testing.T, dir string) {
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, "hysteria-linux-"+runtime.GOARCH), good, 0o644)
		},
		"binary fails smoke": func(t *testing.T, dir string) {
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, "hysteria-linux-"+runtime.GOARCH),
				[]byte("#!/bin/sh\nexit 1\n"), 0o755)
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			inst := hysteriaFixture(t, cs.Version, good)
			dir := filepath.Dir(inst.BinPath(cs.Type, cs.Version))
			damage(t, dir)
			bin, err := inst.Ensure(context.Background(), cs)
			if err != nil {
				t.Fatalf("Ensure over damaged dir: %v", err)
			}
			b, err := os.ReadFile(bin)
			if err != nil || !strings.Contains(string(b), "good-hysteria") {
				t.Fatalf("installed binary = %q, %v; want the freshly downloaded one", b, err)
			}
		})
	}
}

// A binary replaced after a good install (receipt no longer matches)
// is reinstalled, not trusted.
func TestEnsureReinstallsTamperedBinary(t *testing.T) {
	good := goodCoreScript("good-hysteria")
	cs := model.CoreSpec{Type: model.CoreHysteria, Version: "2.14.1"}
	inst := hysteriaFixture(t, cs.Version, good)
	bin, err := inst.Ensure(context.Background(), cs)
	if err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	// Same shape (runnable script, passes the smoke test) but not the
	// bytes that were downloaded and receipted.
	os.WriteFile(bin, goodCoreScript("tampered"), 0o755)
	bin2, err := inst.Ensure(context.Background(), cs)
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	b, _ := os.ReadFile(bin2)
	if !strings.Contains(string(b), "good-hysteria") {
		t.Fatalf("binary after tamper check = %q; want the downloaded one restored", b)
	}
}

// A fresh download whose binary fails the version smoke test aborts
// the install: no version directory is left behind to be mistaken
// for an installed core later.
func TestInstallRejectsBinaryFailingSmoke(t *testing.T) {
	bad := []byte("#!/bin/sh\nexit 1\n")
	cs := model.CoreSpec{Type: model.CoreHysteria, Version: "2.14.1"}
	inst := hysteriaFixture(t, cs.Version, bad)
	if _, err := inst.Ensure(context.Background(), cs); err == nil {
		t.Fatal("Ensure accepted a binary that fails its version smoke test")
	}
	if _, err := os.Stat(filepath.Dir(inst.BinPath(cs.Type, cs.Version))); !os.IsNotExist(err) {
		t.Fatalf("failed install left a version directory behind (stat err = %v)", err)
	}
}

// An intact install passes the gate untouched on the fast path: the
// second Ensure neither reinstalls nor rewrites the binary.
func TestEnsureFastPathKeepsVerifiedInstall(t *testing.T) {
	good := goodCoreScript("good-hysteria")
	cs := model.CoreSpec{Type: model.CoreHysteria, Version: "2.14.1"}
	inst := hysteriaFixture(t, cs.Version, good)
	bin, err := inst.Ensure(context.Background(), cs)
	if err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	st1, _ := os.Stat(bin)
	bin2, err := inst.Ensure(context.Background(), cs)
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	st2, _ := os.Stat(bin2)
	if bin != bin2 || !st1.ModTime().Equal(st2.ModTime()) {
		t.Fatal("verified install was needlessly reinstalled")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(bin), binaryReceiptName)); err != nil {
		t.Fatalf("install receipt missing: %v", err)
	}
}

// The gate fires before the old core is touched: applying a spec
// whose new version directory is incomplete fails the apply, deletes
// the bad directory, and leaves the running core alone (no stop, no
// version change). The reinstall attempt is forced to fail fast by
// an HTTP transport that always errors, so the test stays offline.
func TestApplyGateFailureKeepsOldCoreRunning(t *testing.T) {
	log := &callLog{}
	xr := newFake(model.CoreXray, log, false)
	setRunning(xr, true)
	a := newFakeAgent(t, xr)
	a.cores[model.CoreXray].spec.Version = "1.0.0"

	inst := &Installer{Dir: filepath.Join(a.cfg.DataDir, "cores"),
		HTTP: &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("offline test transport")
		})}}
	a.installer = inst
	badDir := filepath.Dir(inst.BinPath(model.CoreXray, "2.0.0"))
	os.MkdirAll(badDir, 0o755)
	os.WriteFile(inst.BinPath(model.CoreXray, "2.0.0"), []byte("#!/bin/sh\nexit 1\n"), 0o755)

	spec := &model.NodeSpec{NodeID: "n1", Rev: 2,
		Cores:    []model.CoreSpec{{Type: model.CoreXray, Version: "2.0.0"}},
		Inbounds: []model.Inbound{vlessIn(model.CoreXray, "xa", freePortT(t), ru1)}}
	r := a.Apply(context.Background(), spec)
	if r.ok {
		t.Fatal("apply to an incomplete new version succeeded")
	}
	if st := xr.Health(context.Background()); !st.Running {
		t.Fatal("old core was stopped by a gated upgrade")
	}
	if got := a.cores[model.CoreXray].spec.Version; got != "1.0.0" {
		t.Fatalf("core version = %s, want 1.0.0 (unchanged)", got)
	}
	for _, c := range log.all() {
		if c == "xray:stop" {
			t.Fatalf("old core received a stop during the gated upgrade: %v", log.all())
		}
	}
	if _, err := os.Stat(badDir); !os.IsNotExist(err) {
		t.Fatalf("incomplete version directory was not deleted (stat err = %v)", err)
	}
}
