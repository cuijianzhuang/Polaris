package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// openvpnTarball builds the flat self-built product: the single
// openvpn executable plus the build manifest (design §3).
func openvpnTarball(t *testing.T, minGlibc string) []byte {
	t.Helper()
	files := []struct {
		name string
		body string
		mode int64
	}{
		{"openvpn", "openvpn-binary", 0o755},
		{"polaris-build.json", fmt.Sprintf(`{"name":"openvpn","version":"2.6.22","min_glibc":%q}`, minGlibc), 0o644},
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

func openvpnAsset(v string) string {
	return fmt.Sprintf("openvpn-%s-linux-%s.tar.gz", v, runtime.GOARCH)
}

func TestReleaseForOpenVPN(t *testing.T) {
	rel, err := releaseFor(model.CoreOpenVPN, "2.6.22")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://github.com/" + StatsBuildRepo + "/releases/download/openvpn-v2.6.22/" + openvpnAsset("2.6.22")
	if rel.url != want || rel.binary != "openvpn" || rel.repo != StatsBuildRepo || rel.tag != "openvpn-v2.6.22" {
		t.Fatalf("release = %+v, want url %s", rel, want)
	}
	if rel.fallback != nil {
		t.Fatal("self-built OpenVPN must not have an upstream fallback")
	}
}

func TestEnsureOpenVPNSelfBuiltInstall(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}}
	_, client := fakeGHClient(t, gh)
	gh.add(StatsBuildRepo, "openvpn-v2.6.22", openvpnAsset("2.6.22"), openvpnTarball(t, "2.31"))
	fakeHostGlibc(t, "2.35")
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	cs := model.CoreSpec{Type: model.CoreOpenVPN, Version: "2.6.22"}
	bin, err := i.Ensure(context.Background(), cs)
	if err != nil {
		t.Fatal(err)
	}
	if bin != i.BinPath(model.CoreOpenVPN, "2.6.22") {
		t.Fatalf("bin = %q", bin)
	}
	dir := filepath.Dir(bin)
	for _, n := range []string{"openvpn", "polaris-build.json"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, "openvpn")); st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("openvpn mode %v has no execute bit", st.Mode().Perm())
	}
	cur, err := os.Readlink(filepath.Join(i.Dir, "openvpn", "current"))
	if err != nil || cur != "2.6.22" {
		t.Fatalf("current = %q, %v", cur, err)
	}
	if got := i.Installed(model.CoreOpenVPN); len(got) != 1 || got[0] != "2.6.22" {
		t.Fatalf("Installed = %v", got)
	}
}

// A complete self-built directory already on disk wins without any
// download attempt (the HTTP client fails every request).
func TestEnsureOpenVPNPrefersInstalledDir(t *testing.T) {
	i := &Installer{Dir: t.TempDir(), HTTP: &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("network down")
	})}}
	dir := filepath.Join(i.Dir, "openvpn", "2.6.22")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "openvpn"), []byte("openvpn"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreOpenVPN, Version: "2.6.22"})
	if err != nil {
		t.Fatal(err)
	}
	if bin != filepath.Join(dir, "openvpn") {
		t.Fatalf("bin = %q", bin)
	}
}

// When the self-built release cannot be fetched, a node whose system
// package is usable falls back to it instead of failing.
func TestEnsureOpenVPNFallbackOnDownloadFailure(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}} // nothing published: every fetch 404s
	_, client := fakeGHClient(t, gh)
	fakePaths(t, map[string]bool{"openvpn": true})
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreOpenVPN, Version: "2.6.22"})
	if err != nil {
		t.Fatal(err)
	}
	if bin != "/usr/sbin/openvpn" { // the fake system openvpn
		t.Fatalf("bin = %q, want the system fallback", bin)
	}
	if _, err := os.Stat(i.BinPath(model.CoreOpenVPN, "2.6.22")); !os.IsNotExist(err) {
		t.Fatal("failed install left a version directory behind")
	}
}

// The glibc pre-check rejects a self-built tarball on a too-old node
// before the version directory is swapped in; with a usable system
// package the core still resolves — to the system openvpn.
func TestEnsureOpenVPNGlibcFallback(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}}
	_, client := fakeGHClient(t, gh)
	gh.add(StatsBuildRepo, "openvpn-v2.6.22", openvpnAsset("2.6.22"), openvpnTarball(t, "2.31"))
	fakeHostGlibc(t, "2.17")
	fakePaths(t, map[string]bool{"openvpn": true})
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreOpenVPN, Version: "2.6.22"})
	if err != nil {
		t.Fatal(err)
	}
	if bin != "/usr/sbin/openvpn" {
		t.Fatalf("bin = %q, want the system fallback", bin)
	}
	if _, err := os.Stat(i.BinPath(model.CoreOpenVPN, "2.6.22")); !os.IsNotExist(err) {
		t.Fatal("glibc-rejected install left a version directory behind")
	}
}

// Without a system package to fall back to, the glibc rejection
// itself is the install error, naming the OpenVPN product.
func TestInstallOpenVPNGlibcError(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}}
	_, client := fakeGHClient(t, gh)
	gh.add(StatsBuildRepo, "openvpn-v2.6.22", openvpnAsset("2.6.22"), openvpnTarball(t, "2.31"))
	fakeHostGlibc(t, "2.17")
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	cs := model.CoreSpec{Type: model.CoreOpenVPN, Version: "2.6.22"}
	rel, err := releaseFor(cs.Type, cs.Version)
	if err != nil {
		t.Fatal(err)
	}
	err = i.install(context.Background(), cs, rel, i.BinPath(cs.Type, cs.Version))
	if !errors.Is(err, errGlibcTooOld) {
		t.Fatalf("err = %v, want errGlibcTooOld", err)
	}
	if !strings.Contains(err.Error(), "OpenVPN") || !strings.Contains(err.Error(), "系统过旧") || !strings.Contains(err.Error(), "2.31") || !strings.Contains(err.Error(), "2.17") {
		t.Fatalf("err = %v, want product, baseline and host versions named", err)
	}
}

// An explicit "system" version (and an empty one, from cores created
// before versioning) still resolves through the system package.
func TestEnsureOpenVPNSystemVersion(t *testing.T) {
	fakePaths(t, map[string]bool{"openvpn": true})
	i := &Installer{Dir: t.TempDir(), HTTP: &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("network must not be used for the system track")
	})}}
	for _, v := range []string{"system", ""} {
		bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreOpenVPN, Version: v})
		if err != nil {
			t.Fatalf("version %q: %v", v, err)
		}
		if bin != "/usr/sbin/openvpn" {
			t.Fatalf("version %q: bin = %q", v, bin)
		}
	}
}

func TestInstalledOpenVPNListsDirsAndSystem(t *testing.T) {
	i := &Installer{Dir: t.TempDir()}
	for _, v := range []string{"2.6.22", "2.6.20"} {
		if err := os.MkdirAll(filepath.Join(i.Dir, "openvpn", v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fakePaths(t, map[string]bool{"openvpn": true})
	got := i.Installed(model.CoreOpenVPN)
	want := []string{"2.6.20", "2.6.22", "system"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Installed = %v, want %v", got, want)
	}
}

// featureSet must actually advertise vpn-openvpn-v1 once the gate
// conditions hold. The gate predicate alone passing is not enough:
// featureSet iterates model.AgentFeatures, and VPNOpenVPNFeature was
// missing from that table, which made the advertisement (and with it
// every OpenVPN dispatch) unreachable in production while this file's
// gate tests stayed green.
func TestFeatureSetAdvertisesOpenVPN(t *testing.T) {
	oldLook, oldRun, oldTun := lookPath, cmdRunner, statTun
	t.Cleanup(func() { lookPath, cmdRunner, statTun = oldLook, oldRun, oldTun })
	lookPath = func(name string) (string, error) { return "", errors.New("not found") }
	cmdRunner = func(ctx context.Context, name string, args ...string) (string, error) {
		return "OpenVPN 2.6.22 x86_64-pc-linux-gnu [SSL (OpenSSL)]\n", nil
	}
	statTun = func() bool { return true }
	dir := t.TempDir()
	vdir := filepath.Join(dir, "openvpn", "2.6.22")
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vdir, "openvpn"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &Agent{installer: &Installer{Dir: dir}}
	advertised := func() bool {
		for _, f := range a.featureSet() {
			if f == model.VPNOpenVPNFeature {
				return true
			}
		}
		return false
	}
	if !advertised() {
		t.Fatal("self-built openvpn + tun present: featureSet does not advertise vpn-openvpn-v1")
	}
	statTun = func() bool { return false }
	if advertised() {
		t.Fatal("no tun device: featureSet advertises vpn-openvpn-v1")
	}
}

// The OpenVPN capability gate accepts a complete self-built directory
// (binary >= 2.5, tun present) with no system package at all, and
// rejects a too-old binary or a missing tun device.
func TestVPNOpenVPNSupportedSelfBuilt(t *testing.T) {
	oldLook, oldRun, oldTun := lookPath, cmdRunner, statTun
	t.Cleanup(func() { lookPath, cmdRunner, statTun = oldLook, oldRun, oldTun })
	lookPath = func(name string) (string, error) { return "", errors.New("not found") }
	statTun = func() bool { return true }
	version := "OpenVPN 2.6.22 x86_64-pc-linux-gnu [SSL (OpenSSL)]\n"
	cmdRunner = func(ctx context.Context, name string, args ...string) (string, error) {
		return version, nil
	}
	dir := t.TempDir()
	if vpnOpenVPNSupported(dir) {
		t.Fatal("nothing installed: gate open")
	}
	vdir := filepath.Join(dir, "openvpn", "2.6.22")
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vdir, "openvpn"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !vpnOpenVPNSupported(dir) {
		t.Fatal("complete self-built directory with tun: gate closed")
	}
	version = "OpenVPN 2.4.12 x86_64-pc-linux-gnu\n"
	if vpnOpenVPNSupported(dir) {
		t.Fatal("self-built binary below 2.5: gate open")
	}
	version = "OpenVPN 2.6.22 x86_64-pc-linux-gnu\n"
	statTun = func() bool { return false }
	if vpnOpenVPNSupported(dir) {
		t.Fatal("no tun device: gate open")
	}
}
