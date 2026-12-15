package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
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

// fakeGHClient routes an Installer's HTTP through the fake GitHub
// server, preserving the github.com / api.github.com host split the
// fake dispatches on.
func fakeGHClient(t *testing.T, gh *fakeGitHub) (*httptest.Server, *http.Client) {
	t.Helper()
	srv := httptest.NewServer(gh)
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	return srv, &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Host = r.URL.Host // keep github.com vs api.github.com for the fake
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
}

// strongswanTarball builds the flat self-built product: charon and
// swanctl executables plus the build manifest (design §3).
func strongswanTarball(t *testing.T, minGlibc string) []byte {
	t.Helper()
	files := []struct {
		name string
		body string
		mode int64
	}{
		{"charon", "charon-binary", 0o755},
		{"swanctl", "swanctl-binary", 0o755},
		{"libstrongswan.so.0", "lib", 0o644},
		{"polaris-build.json", fmt.Sprintf(`{"name":"strongswan","version":"6.2.0","min_glibc":%q}`, minGlibc), 0o644},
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

func fakeHostGlibc(t *testing.T, v string) {
	t.Helper()
	old := hostGlibcVersion
	t.Cleanup(func() { hostGlibcVersion = old })
	hostGlibcVersion = func() (string, bool) { return v, v != "" }
}

func strongswanAsset(v string) string {
	return fmt.Sprintf("strongswan-%s-linux-%s.tar.gz", v, runtime.GOARCH)
}

func TestReleaseForStrongswan(t *testing.T) {
	rel, err := releaseFor(model.CoreStrongswan, "6.2.0")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://github.com/" + StatsBuildRepo + "/releases/download/strongswan-v6.2.0/" + strongswanAsset("6.2.0")
	if rel.url != want || rel.binary != "charon" || rel.repo != StatsBuildRepo || rel.tag != "strongswan-v6.2.0" {
		t.Fatalf("release = %+v, want url %s", rel, want)
	}
	if rel.fallback != nil {
		t.Fatal("self-built strongSwan must not have an upstream fallback")
	}
}

func TestEnsureStrongswanSelfBuiltInstall(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}}
	_, client := fakeGHClient(t, gh)
	gh.add(StatsBuildRepo, "strongswan-v6.2.0", strongswanAsset("6.2.0"), strongswanTarball(t, "2.31"))
	fakeHostGlibc(t, "2.35")
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	cs := model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"}
	bin, err := i.Ensure(context.Background(), cs)
	if err != nil {
		t.Fatal(err)
	}
	if bin != i.BinPath(model.CoreStrongswan, "6.2.0") {
		t.Fatalf("bin = %q", bin)
	}
	dir := filepath.Dir(bin)
	for _, n := range []string{"charon", "swanctl", "polaris-build.json"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	// swanctl is a second executable in the flat tarball: it must keep
	// its execute bit through extraction.
	if st, _ := os.Stat(filepath.Join(dir, "swanctl")); st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("swanctl mode %v has no execute bit", st.Mode().Perm())
	}
	cur, err := os.Readlink(filepath.Join(i.Dir, "strongswan", "current"))
	if err != nil || cur != "6.2.0" {
		t.Fatalf("current = %q, %v", cur, err)
	}
	if got := i.Installed(model.CoreStrongswan); len(got) != 1 || got[0] != "6.2.0" {
		t.Fatalf("Installed = %v", got)
	}
}

// A complete self-built directory already on disk wins without any
// download attempt (the HTTP client fails every request).
func TestEnsureStrongswanPrefersInstalledDir(t *testing.T) {
	i := &Installer{Dir: t.TempDir(), HTTP: &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("network down")
	})}}
	dir := filepath.Join(i.Dir, "strongswan", "6.2.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"charon", "swanctl"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	if bin != filepath.Join(dir, "charon") {
		t.Fatalf("bin = %q", bin)
	}
}

// When the self-built release cannot be fetched, a node whose system
// packages are usable falls back to them instead of failing.
func TestEnsureStrongswanFallbackOnDownloadFailure(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}} // nothing published: every fetch 404s
	_, client := fakeGHClient(t, gh)
	fakePaths(t, map[string]bool{"charon": true, "swanctl": true})
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	if bin != "/usr/sbin/charon" { // the fake system charon
		t.Fatalf("bin = %q, want the system fallback", bin)
	}
	if _, err := os.Stat(i.BinPath(model.CoreStrongswan, "6.2.0")); !os.IsNotExist(err) {
		t.Fatal("failed install left a version directory behind")
	}
}

// The glibc pre-check rejects a self-built tarball on a too-old node
// before the version directory is swapped in; with usable system
// packages the core still resolves — to the system charon.
func TestEnsureStrongswanGlibcFallback(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}}
	_, client := fakeGHClient(t, gh)
	gh.add(StatsBuildRepo, "strongswan-v6.2.0", strongswanAsset("6.2.0"), strongswanTarball(t, "2.31"))
	fakeHostGlibc(t, "2.17")
	fakePaths(t, map[string]bool{"charon": true, "swanctl": true})
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	if bin != "/usr/sbin/charon" {
		t.Fatalf("bin = %q, want the system fallback", bin)
	}
	if _, err := os.Stat(i.BinPath(model.CoreStrongswan, "6.2.0")); !os.IsNotExist(err) {
		t.Fatal("glibc-rejected install left a version directory behind")
	}
}

// Without system packages to fall back to, the glibc rejection itself
// is the install error, worded so the admin sees the node is too old.
func TestInstallStrongswanGlibcError(t *testing.T) {
	gh := &fakeGitHub{assets: map[string][]byte{}}
	_, client := fakeGHClient(t, gh)
	gh.add(StatsBuildRepo, "strongswan-v6.2.0", strongswanAsset("6.2.0"), strongswanTarball(t, "2.31"))
	fakeHostGlibc(t, "2.17")
	i := &Installer{Dir: t.TempDir(), HTTP: client}
	cs := model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"}
	rel, err := releaseFor(cs.Type, cs.Version)
	if err != nil {
		t.Fatal(err)
	}
	err = i.install(context.Background(), cs, rel, i.BinPath(cs.Type, cs.Version))
	if !errors.Is(err, errGlibcTooOld) {
		t.Fatalf("err = %v, want errGlibcTooOld", err)
	}
	if !strings.Contains(err.Error(), "系统过旧") || !strings.Contains(err.Error(), "2.31") || !strings.Contains(err.Error(), "2.17") {
		t.Fatalf("err = %v, want baseline and host versions named", err)
	}
}

func TestCheckGlibcBaselineStates(t *testing.T) {
	dir := t.TempDir()
	manifest := func(min string) {
		body := fmt.Sprintf(`{"name":"strongswan","min_glibc":%q}`, min)
		if err := os.WriteFile(filepath.Join(dir, "polaris-build.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cs := model.CoreSpec{Type: model.CoreStrongswan, Version: "6.2.0"}
	manifest("2.31")
	fakeHostGlibc(t, "2.17") // below baseline
	if err := checkGlibcBaseline(cs, dir); !errors.Is(err, errGlibcTooOld) {
		t.Fatalf("below: err = %v", err)
	}
	fakeHostGlibc(t, "2.31") // exactly the baseline
	if err := checkGlibcBaseline(cs, dir); err != nil {
		t.Fatalf("equal: err = %v", err)
	}
	fakeHostGlibc(t, "2.35") // above
	if err := checkGlibcBaseline(cs, dir); err != nil {
		t.Fatalf("above: err = %v", err)
	}
	// No manifest (any other core's tarball): nothing to check.
	if err := os.Remove(filepath.Join(dir, "polaris-build.json")); err != nil {
		t.Fatal(err)
	}
	fakeHostGlibc(t, "2.17")
	if err := checkGlibcBaseline(cs, dir); err != nil {
		t.Fatalf("no manifest: err = %v", err)
	}
}

// An explicit "system" version (and an empty one, from cores created
// before versioning) still resolves through the system packages.
func TestEnsureStrongswanSystemVersion(t *testing.T) {
	fakePaths(t, map[string]bool{"charon": true, "swanctl": true})
	i := &Installer{Dir: t.TempDir(), HTTP: &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("network must not be used for the system track")
	})}}
	for _, v := range []string{"system", ""} {
		bin, err := i.Ensure(context.Background(), model.CoreSpec{Type: model.CoreStrongswan, Version: v})
		if err != nil {
			t.Fatalf("version %q: %v", v, err)
		}
		if bin != "/usr/sbin/charon" {
			t.Fatalf("version %q: bin = %q", v, bin)
		}
	}
}

func TestInstalledStrongswanListsDirsAndSystem(t *testing.T) {
	i := &Installer{Dir: t.TempDir()}
	for _, v := range []string{"6.2.0", "6.1.0"} {
		if err := os.MkdirAll(filepath.Join(i.Dir, "strongswan", v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fakePaths(t, map[string]bool{"charon": true, "swanctl": true})
	got := i.Installed(model.CoreStrongswan)
	want := []string{"6.1.0", "6.2.0", "system"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Installed = %v, want %v", got, want)
	}
}

// The IKEv2 capability gate accepts a complete self-built directory
// even with no system packages at all, and rejects a partial one.
func TestVPNIKEv2SupportedSelfBuilt(t *testing.T) {
	oldLook, oldStat := lookPath, statFile
	t.Cleanup(func() { lookPath, statFile = oldLook, oldStat })
	lookPath = func(name string) (string, error) { return "", errors.New("not found") }
	statFile = func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && !st.IsDir()
	}
	dir := t.TempDir()
	if vpnIKEv2Supported(dir) {
		t.Fatal("nothing installed: gate open")
	}
	if vpnL2TPSupported(dir) {
		t.Fatal("L2TP gate open while its IKEv2 prerequisite is unmet")
	}
	vdir := filepath.Join(dir, "strongswan", "6.2.0")
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vdir, "charon"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if vpnIKEv2Supported(dir) {
		t.Fatal("charon without swanctl: gate open")
	}
	if err := os.WriteFile(filepath.Join(vdir, "swanctl"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !vpnIKEv2Supported(dir) {
		t.Fatal("complete self-built directory: gate closed")
	}
}
