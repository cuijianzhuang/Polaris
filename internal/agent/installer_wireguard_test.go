package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// WireGuard installer (design wireguard-mesh §8): the self-built
// wireguard-go release shape, the pinned install path, and the
// system data-plane resolution (kernel module first).

func wireguardTarball(t *testing.T) []byte {
	t.Helper()
	files := []struct {
		name string
		body string
		mode int64
	}{
		{"wireguard-go", "wireguard-go-binary", 0o755},
		{"polaris-build.json", `{"name":"wireguard-go","version":"0.0.20230223"}`, 0o644},
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func wireguardAsset(v string) string {
	return fmt.Sprintf("wireguard-go-%s-linux-%s.tar.gz", v, runtime.GOARCH)
}

func TestReleaseForWireGuard(t *testing.T) {
	rel, err := releaseFor(model.CoreWireGuard, "0.0.20230223")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://github.com/" + StatsBuildRepo + "/releases/download/wireguard-v0.0.20230223/" + wireguardAsset("0.0.20230223")
	if rel.url != want || rel.binary != "wireguard-go" || rel.repo != StatsBuildRepo || rel.tag != "wireguard-v0.0.20230223" {
		t.Fatalf("release = %+v, want url %s", rel, want)
	}
	if rel.fallback != nil {
		t.Fatal("self-built wireguard-go must not have an upstream fallback")
	}
}

func TestEnsureWireGuardSelfBuiltInstall(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}}
	_, client := fakeGHClient(t, gh)
	gh.add(StatsBuildRepo, "wireguard-v0.0.20230223", wireguardAsset("0.0.20230223"), wireguardTarball(t))
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	cs := model.CoreSpec{Type: model.CoreWireGuard, Version: "0.0.20230223"}
	bin, err := i.Ensure(context.Background(), cs)
	if err != nil {
		t.Fatal(err)
	}
	if bin != i.BinPath(model.CoreWireGuard, "0.0.20230223") {
		t.Fatalf("bin = %q", bin)
	}
	if st, err := os.Stat(bin); err != nil || st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("installed binary unusable: %v", err)
	}
	cur, err := os.Readlink(filepath.Join(i.Dir, "wireguard", "current"))
	if err != nil || cur != "0.0.20230223" {
		t.Fatalf("current = %q, %v", cur, err)
	}
	if got := i.Installed(model.CoreWireGuard); len(got) == 0 || got[0] != "0.0.20230223" {
		t.Fatalf("Installed = %v", got)
	}
}

// A complete self-built directory already on disk wins without any
// download attempt (the HTTP client fails every request).
func TestEnsureWireGuardPrefersInstalledDir(t *testing.T) {
	i := &Installer{Dir: t.TempDir(), HTTP: &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("offline")
	})}}
	bin := i.BinPath(model.CoreWireGuard, "0.0.20230223")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("wireguard-go-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreWireGuard, Version: "0.0.20230223"})
	if err != nil {
		t.Fatal(err)
	}
	if got != bin {
		t.Fatalf("bin = %q, want %q", got, bin)
	}
}

// The "system" version resolves to the system data plane: ready
// when the kernel module is loaded (empty path — the adapter
// drives netlink) or a wireguard-go is on PATH, an actionable
// error when neither exists. The expectation follows the host's
// actual state, which is the function's whole contract.
func TestEnsureWireGuardSystem(t *testing.T) {
	i := &Installer{Dir: t.TempDir(), HTTP: http.DefaultClient}
	bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreWireGuard, Version: "system"})
	want, ready := wgSystemReady()
	if !ready {
		if err == nil {
			t.Fatalf("no data plane on this host, but Ensure returned %q", bin)
		}
		return
	}
	if err != nil {
		t.Fatalf("system data plane ready (%q) but Ensure failed: %v", want, err)
	}
	if bin != want {
		t.Fatalf("bin = %q, want system plane %q", bin, want)
	}
	// Installed() advertises "system" while the plane is ready.
	found := false
	for _, v := range i.Installed(model.CoreWireGuard) {
		if v == "system" {
			found = true
		}
	}
	if !found {
		t.Fatal("Installed must list \"system\" while the system data plane is ready")
	}
}
