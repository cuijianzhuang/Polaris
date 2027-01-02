package agent

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Installer downloads core releases into <data>/cores/{type}/{version}/ and
// verifies the official SHA-256 before use. Switching versions only flips the
// "current" symlink, so rollback is instant.
type Installer struct {
	Dir    string
	Mirror string // optional prefix replacing https://github.com
	HTTP   *http.Client
	// AllowUnverified permits installs when no official digest is published.
	AllowUnverified bool
	// progress, when set, receives the install steps and download bytes.
	progress *progressTracker
	// Relay, when set, fetches a GitHub URL through the panel; used when
	// GitHub cannot be reached directly (and from then on for this run).
	Relay func(ctx context.Context, u string) (*http.Response, error)

	viaPanel atomic.Bool

	mu    sync.Mutex
	tried map[string]bool // core versions already offered the stats build this run
}

// StatsBuildRepo publishes sing-box built with v2ray_api (per-user traffic),
// as release "sing-box-v<version>"; see .github/workflows/singbox.yml.
const StatsBuildRepo = "cuijianzhuang/Polaris"

// statsMarker sits next to a sing-box binary installed from StatsBuildRepo.
const statsMarker = ".polaris-stats-build"

type release struct {
	url    string
	binary string // path of the executable inside the archive
	repo   string // owner/name for the GitHub API digest lookup
	tag    string
	digest func(ctx context.Context, i *Installer, asset string) (string, error)
	// fallback is tried when this release cannot be fetched or verified.
	fallback *release
	marker   string // file written next to the binary on success
}

// goarchFn is swapped in tests.
var goarchFn = func() string { return runtime.GOARCH }

func goarch() string { return goarchFn() }

func releaseFor(t model.CoreType, ver string) (*release, error) {
	v := strings.TrimPrefix(ver, "v")
	arch := goarch()
	switch t {
	case model.CoreXray:
		a := map[string]string{"amd64": "64", "arm64": "arm64-v8a", "386": "32", "arm": "arm32-v7a"}[arch]
		asset := "Xray-linux-" + a + ".zip"
		return &release{
			url: "https://github.com/XTLS/Xray-core/releases/download/v" + v + "/" + asset, binary: "xray",
			repo: "XTLS/Xray-core", tag: "v" + v,
			digest: func(ctx context.Context, i *Installer, _ string) (string, error) {
				// Xray publishes <asset>.dgst with "SHA2-256= <hex>".
				b, err := i.get(ctx, "https://github.com/XTLS/Xray-core/releases/download/v"+v+"/"+asset+".dgst")
				if err != nil {
					return "", err
				}
				sc := bufio.NewScanner(bytes.NewReader(b))
				for sc.Scan() {
					l := sc.Text()
					if strings.HasPrefix(l, "SHA2-256=") || strings.HasPrefix(l, "SHA256=") {
						return strings.TrimSpace(l[strings.Index(l, "=")+1:]), nil
					}
				}
				return "", errors.New("no SHA2-256 in .dgst")
			},
		}, nil
	case model.CoreSingbox:
		// Official builds lack v2ray_api, so prefer Polaris's build of the
		// same version (per-user traffic) and fall back to upstream.
		asset := fmt.Sprintf("sing-box-%s-linux-%s.tar.gz", v, arch)
		inner := fmt.Sprintf("sing-box-%s-linux-%s/sing-box", v, arch)
		upstream := &release{
			url:    "https://github.com/SagerNet/sing-box/releases/download/v" + v + "/" + asset,
			binary: inner, repo: "SagerNet/sing-box", tag: "v" + v, digest: githubDigest,
		}
		return &release{
			url:    "https://github.com/" + StatsBuildRepo + "/releases/download/sing-box-v" + v + "/" + asset,
			binary: inner, repo: StatsBuildRepo, tag: "sing-box-v" + v, digest: githubDigest,
			fallback: upstream, marker: statsMarker,
		}, nil
	case model.CoreHysteria:
		asset := "hysteria-linux-" + arch
		return &release{
			url: "https://github.com/apernet/hysteria/releases/download/app/v" + v + "/" + asset, binary: asset,
			repo: "apernet/hysteria", tag: "app/v" + v,
			digest: func(ctx context.Context, i *Installer, _ string) (string, error) {
				b, err := i.get(ctx, "https://github.com/apernet/hysteria/releases/download/app/v"+v+"/hashes.txt")
				if err != nil {
					return "", err
				}
				for _, l := range strings.Split(string(b), "\n") {
					f := strings.Fields(l)
					if len(f) == 2 && strings.HasSuffix(f[1], asset) {
						return f[0], nil
					}
				}
				return "", errors.New("asset not in hashes.txt")
			},
		}, nil
	case model.CoreMihomo:
		asset := fmt.Sprintf("mihomo-linux-%s-v%s.gz", arch, v)
		upstream := &release{
			url: "https://github.com/MetaCubeX/mihomo/releases/download/v" + v + "/" + asset, binary: "mihomo",
			repo: "MetaCubeX/mihomo", tag: "v" + v, digest: githubDigest,
		}
		// Only the pinned, native-tested version has a maintained counter patch.
		if v != "1.19.15" {
			return upstream, nil
		}
		return &release{
			url:    "https://github.com/" + StatsBuildRepo + "/releases/download/mihomo-v" + v + "/" + asset,
			binary: "mihomo", repo: StatsBuildRepo, tag: "mihomo-v" + v, digest: githubDigest,
			fallback: upstream, marker: statsMarker,
		}, nil
	case model.CoreCaddy:
		if v == "" {
			v = "2.10.2"
		}
		asset := fmt.Sprintf("caddy_%s_linux_%s.tar.gz", v, arch)
		return &release{
			url: "https://github.com/caddyserver/caddy/releases/download/v" + v + "/" + asset, binary: "caddy",
			repo: "caddyserver/caddy", tag: "v" + v,
			digest: func(ctx context.Context, i *Installer, u string) (string, error) {
				if d, err := githubDigest(ctx, i, u); err == nil {
					return d, nil
				}
				// Caddy publishes caddy_<v>_checksums.txt (SHA-512) — fall back to it.
				return "", errors.New("caddy: no sha256 digest published")
			},
		}, nil
	case model.CoreCloudflared:
		if v == "" {
			v = model.CloudflaredVersion
		}
		if arch != "amd64" && arch != "arm64" && arch != "arm" && arch != "386" {
			return nil, fmt.Errorf("unsupported cloudflared architecture")
		}
		asset := "cloudflared-linux-" + arch
		return &release{url: "https://github.com/cloudflare/cloudflared/releases/download/" + v + "/" + asset, binary: asset, repo: "cloudflare/cloudflared", tag: v, digest: githubDigest}, nil
	case model.CoreGost:
		if v == "" {
			v = "3.2.6"
		}
		asset := fmt.Sprintf("gost_%s_linux_%s.tar.gz", v, arch)
		return &release{
			url: "https://github.com/go-gost/gost/releases/download/v" + v + "/" + asset, binary: "gost",
			repo: "go-gost/gost", tag: "v" + v, digest: githubDigest,
		}, nil
	case model.CoreStrongswan:
		// Self-built binary distribution (design vpn-binary-distribution
		// §3/§5): the flat tarball ships charon + swanctl + bundled
		// libraries, published by this repo's strongswan.yml workflow
		// under the strongswan-v<version> tag. Upstream strongSwan
		// publishes no directly usable binary of this shape, so there
		// is deliberately no upstream fallback.
		asset := fmt.Sprintf("strongswan-%s-linux-%s.tar.gz", v, arch)
		return &release{
			url:    "https://github.com/" + StatsBuildRepo + "/releases/download/strongswan-v" + v + "/" + asset,
			binary: "charon", repo: StatsBuildRepo, tag: "strongswan-v" + v, digest: githubDigest,
		}, nil
	case model.CoreOpenVPN:
		// Self-built binary distribution (design vpn-binary-distribution
		// §3/§5): the flat tarball ships the single openvpn binary (with
		// OpenSSL statically linked) plus the build manifest, published
		// by this repo's openvpn.yml workflow under the openvpn-v<version>
		// tag. Upstream OpenVPN publishes no binary of this shape, so
		// there is deliberately no upstream fallback.
		asset := fmt.Sprintf("openvpn-%s-linux-%s.tar.gz", v, arch)
		return &release{
			url:    "https://github.com/" + StatsBuildRepo + "/releases/download/openvpn-v" + v + "/" + asset,
			binary: "openvpn", repo: StatsBuildRepo, tag: "openvpn-v" + v, digest: githubDigest,
		}, nil
	case model.CoreWireGuard:
		// Self-built binary distribution: the tarball ships the
		// single static wireguard-go binary plus the build manifest,
		// published by this repo's wireguard.yml workflow under the
		// wireguard-v<version> tag. wireguard-go is only the
		// userspace fallback data plane — nodes whose kernel module
		// is loaded never run it (see ensureWireGuardBinary).
		asset := fmt.Sprintf("wireguard-go-%s-linux-%s.tar.gz", v, arch)
		return &release{
			url:    "https://github.com/" + StatsBuildRepo + "/releases/download/wireguard-v" + v + "/" + asset,
			binary: "wireguard-go", repo: StatsBuildRepo, tag: "wireguard-v" + v, digest: githubDigest,
		}, nil
	case model.CoreForwarder:
		if v == "" {
			v = "2.7.0"
		}
		a := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[arch]
		asset := "realm-" + a + "-unknown-linux-gnu.tar.gz"
		return &release{
			url: "https://github.com/zhboner/realm/releases/download/v" + v + "/" + asset, binary: "realm",
			repo: "zhboner/realm", tag: "v" + v, digest: pinnedOrGitHubDigest,
		}, nil
	}
	return nil, fmt.Errorf("no installer for core %s", t)
}

// pinnedDigests are SHA-256 sums for release assets that GitHub publishes no
// digest for (assets uploaded before mid-2025). realm 2.7.0 is the default
// forwarder; its assets were hashed from the official release.
var pinnedDigests = map[string]string{
	"https://github.com/zhboner/realm/releases/download/v2.7.0/realm-x86_64-unknown-linux-gnu.tar.gz":  "af391e6f5e236c109695d0dabd2ebd29e97a8f26790d1ed3bc2efb0d334f1a21",
	"https://github.com/zhboner/realm/releases/download/v2.7.0/realm-aarch64-unknown-linux-gnu.tar.gz": "b3d9146956fceb702cf942e958d27b75d852f1ef246491cb5495605f98eac8d3",
}

// pinnedOrGitHubDigest uses a pinned sum when there is one, else the GitHub
// releases API.
func pinnedOrGitHubDigest(ctx context.Context, i *Installer, assetURL string) (string, error) {
	if d, ok := pinnedDigests[assetURL]; ok {
		return d, nil
	}
	return githubDigest(ctx, i, assetURL)
}

// githubDigest reads the asset's "digest" field from the GitHub releases API.
func githubDigest(ctx context.Context, i *Installer, assetURL string) (string, error) {
	r, err := releaseByURL(assetURL)
	if err != nil {
		return "", err
	}
	b, err := i.get(ctx, "https://api.github.com/repos/"+r.repo+"/releases/tags/"+r.tag)
	if err != nil {
		return "", err
	}
	var rel struct {
		Assets []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(b, &rel); err != nil {
		return "", err
	}
	name := filepath.Base(assetURL)
	for _, a := range rel.Assets {
		if a.Name == name && strings.HasPrefix(a.Digest, "sha256:") {
			return strings.TrimPrefix(a.Digest, "sha256:"), nil
		}
	}
	return "", errors.New("release publishes no digest for " + name)
}

type repoTag struct{ repo, tag string }

func releaseByURL(u string) (repoTag, error) {
	// https://github.com/<owner>/<repo>/releases/download/<tag...>/<asset>
	p := strings.TrimPrefix(u, "https://github.com/")
	parts := strings.Split(p, "/")
	if len(parts) < 6 {
		return repoTag{}, errors.New("not a GitHub release URL")
	}
	return repoTag{repo: parts[0] + "/" + parts[1], tag: strings.Join(parts[4:len(parts)-1], "/")}, nil
}

// directClient has no overall deadline (a large core on a slow link takes
// a while); a stalled download is cut by stallTimeout instead.
var directClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	ForceAttemptHTTP2:     true,
}}

// stallTimeout ends a download that received nothing for this long.
var stallTimeout = 60 * time.Second

func (i *Installer) client() *http.Client {
	if i.HTTP != nil {
		return i.HTTP
	}
	return directClient
}

func (i *Installer) mirror(u string) string {
	if i.Mirror != "" && strings.HasPrefix(u, "https://github.com/") {
		return strings.TrimRight(i.Mirror, "/") + "/" + strings.TrimPrefix(u, "https://github.com/")
	}
	return u
}

func (i *Installer) get(ctx context.Context, u string) ([]byte, error) {
	return i.getP(ctx, u, "")
}

// getP is get with the download reported under stage (when non-empty). It
// goes to GitHub (or the mirror) first and through the panel when that
// fails; after one failure the rest of the run uses the panel directly.
func (i *Installer) getP(ctx context.Context, u, stage string) ([]byte, error) {
	if i.Relay == nil || !i.viaPanel.Load() {
		b, err := i.fetch(ctx, u, stage, false)
		if err == nil || i.Relay == nil || ctx.Err() != nil || errors.Is(err, errNotFound) {
			return b, err // a missing asset is missing through the panel too
		}
		i.viaPanel.Store(true)
		b, rerr := i.fetch(ctx, u, stage, true)
		if rerr != nil {
			return nil, fmt.Errorf("直连失败：%v；经主控下载也失败：%v", err, rerr)
		}
		return b, nil
	}
	b, err := i.fetch(ctx, u, stage, true)
	if err != nil && ctx.Err() == nil {
		// The panel may be the problem this time; try GitHub once more.
		if b2, err2 := i.fetch(ctx, u, stage, false); err2 == nil {
			return b2, nil
		}
		return nil, fmt.Errorf("经主控下载失败：%w", err)
	}
	return b, err
}

func (i *Installer) fetch(ctx context.Context, u, stage string, viaPanel bool) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var resp *http.Response
	var err error
	if viaPanel {
		if stage != "" {
			stage += "（经主控）"
			i.step(stage, 0, 0)
		}
		resp, err = i.Relay(ctx, u)
	} else {
		var req *http.Request
		if req, err = http.NewRequestWithContext(ctx, http.MethodGet, i.mirror(u), nil); err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "polaris-agent")
		resp, err = i.client().Do(req)
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		err := fmt.Errorf("GET %s: %s %s", u, resp.Status, strings.TrimSpace(string(msg)))
		if resp.StatusCode == http.StatusNotFound && !viaPanel && i.Mirror == "" {
			err = fmt.Errorf("%w: %w", errNotFound, err)
		}
		return nil, err
	}
	var body io.Reader = &stallReader{r: resp.Body, cancel: cancel}
	if stage != "" && i.progress != nil {
		body = &progressReader{r: body, total: max(resp.ContentLength, 0), stage: stage, p: i.progress}
	}
	b, err := io.ReadAll(io.LimitReader(body, 512<<20))
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("下载中断（%s 内没有收到数据）", stallTimeout)
	}
	if err == nil && resp.ContentLength > 0 && int64(len(b)) != resp.ContentLength {
		return nil, fmt.Errorf("下载不完整：%d / %d 字节", len(b), resp.ContentLength)
	}
	return b, err
}

// errNotFound: GitHub itself answered 404 (no such release or asset).
var errNotFound = errors.New("not found")

// stallReader cancels the request when no data arrives for stallTimeout.
type stallReader struct {
	r      io.Reader
	cancel context.CancelFunc
	t      *time.Timer
}

func (s *stallReader) Read(b []byte) (int, error) {
	if s.t == nil {
		s.t = time.AfterFunc(stallTimeout, s.cancel)
	}
	s.t.Reset(stallTimeout)
	n, err := s.r.Read(b)
	if err != nil {
		s.t.Stop()
	}
	return n, err
}

// BinPath returns the executable path for an installed version.
func (i *Installer) BinPath(t model.CoreType, ver string) string {
	name := map[model.CoreType]string{model.CoreXray: "xray", model.CoreSingbox: "sing-box", model.CoreHysteria: "hysteria",
		model.CoreForwarder: "realm", model.CoreMihomo: "mihomo", model.CoreCaddy: "caddy", model.CoreGost: "gost", model.CoreCloudflared: "cloudflared",
		model.CoreStrongswan: "charon", model.CoreOpenVPN: "openvpn", model.CoreWireGuard: "wireguard-go"}[t]
	return filepath.Join(i.Dir, string(t), versionDir(ver), name)
}

func versionDir(v string) string {
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		return "default"
	}
	return v
}

// Installed lists installed versions of a core.
func (i *Installer) Installed(t model.CoreType) []string {
	if t == model.CoreStrongswan {
		// Self-built version directories come first; "system" is
		// appended while the node's distribution packages are also
		// usable, so the panel can offer switching back to them during
		// the coexistence phase (design vpn-binary-distribution §7).
		out := i.installedDirs(t)
		// A usable system install means a charon daemon plus the
		// swanctl client that drives it. A partial package set (the
		// old plan shipped charon-systemd without strongswan-charon)
		// otherwise reported a healthy system install that could
		// never start.
		if _, err := charonPath(); err == nil && swanctlPresent() && !slices.Contains(out, "system") {
			out = append(out, "system")
		}
		return out
	}
	if t == model.CoreOpenVPN {
		// Same coexistence shape as strongSwan: self-built version
		// directories first, "system" appended while the node's
		// distribution package is also present (design
		// vpn-binary-distribution §7).
		out := i.installedDirs(t)
		if _, err := lookPath("openvpn"); err == nil && !slices.Contains(out, "system") {
			out = append(out, "system")
		}
		return out
	}
	if t == model.CoreWireGuard {
		// "system" for WireGuard means the system data plane is
		// ready without any download: the kernel module is loaded,
		// or a distribution wireguard-go is on PATH.
		out := i.installedDirs(t)
		if _, ok := wgSystemReady(); ok && !slices.Contains(out, "system") {
			out = append(out, "system")
		}
		return out
	}
	return i.installedDirs(t)
}

// installedDirs lists the version directories present under
// cores/{type}/ (the "current" symlink is not a directory entry).
func (i *Installer) installedDirs(t model.CoreType) []string {
	ents, _ := os.ReadDir(filepath.Join(i.Dir, string(t)))
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// PruneOldVersions deletes installed version directories of one core
// except the keep versions (the desired version and the rollback
// target) and whatever "current" points at. It is the retention
// policy that keeps cores/{type}/ from accumulating every version
// ever installed: callers run it after the desired version is
// ensured usable, so a stock of historical versions is cleaned on
// the first apply after upgrading the agent, not only on future
// core upgrades. "system" is a marker for distribution packages,
// never a directory, and install scratch dirs (.tmp/.old) are left
// alone. Failures are collected and returned for logging; pruning
// never blocks the caller.
func (i *Installer) PruneOldVersions(t model.CoreType, keep ...string) (removed []string, errs []error) {
	if i == nil || i.Dir == "" {
		return nil, nil
	}
	keepSet := map[string]bool{}
	for _, v := range keep {
		if v == "system" {
			continue
		}
		keepSet[versionDir(v)] = true
	}
	base := filepath.Join(i.Dir, string(t))
	if target, err := os.Readlink(filepath.Join(base, "current")); err == nil {
		keepSet[filepath.Base(target)] = true
	}
	ents, err := os.ReadDir(base)
	if err != nil {
		return nil, nil // nothing installed yet
	}
	for _, e := range ents {
		name := e.Name()
		if !e.IsDir() || keepSet[name] || strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".old") {
			continue
		}
		if err := os.RemoveAll(filepath.Join(base, name)); err != nil {
			errs = append(errs, fmt.Errorf("remove %s %s: %w", t, name, err))
			continue
		}
		removed = append(removed, name)
	}
	sort.Strings(removed)
	return removed, errs
}

// Ensure installs the core version if missing and points "current" at it.
// A sing-box installed from upstream is swapped for the stats build once per
// run when one exists, so per-user traffic starts working on old installs.
func (i *Installer) Ensure(ctx context.Context, cs model.CoreSpec) (string, error) {
	if cs.Type == model.CoreStrongswan {
		return i.ensureStrongswanBinary(ctx, cs)
	}
	if cs.Type == model.CoreOpenVPN {
		return i.ensureOpenVPNBinary(ctx, cs)
	}
	if cs.Type == model.CoreWireGuard {
		return i.ensureWireGuardBinary(ctx, cs)
	}
	bin := i.BinPath(cs.Type, cs.Version)
	rel, relErr := releaseFor(cs.Type, cs.Version)
	if _, err := os.Stat(bin); err == nil {
		// An existing version directory is not trusted on presence
		// alone: a partial or corrupted install (binary truncated,
		// not executable, replaced, or unable to run) must not be
		// treated as installed — the switch would flip "current" to
		// it and stop the working core for nothing. Verify it end to
		// end; on failure drop the directory and reinstall below.
		if err := i.verifyInstalled(ctx, cs); err == nil {
			if relErr == nil && rel.marker != "" && i.firstTry(cs) {
				if _, err := os.Stat(filepath.Join(filepath.Dir(bin), rel.marker)); err != nil {
					_ = i.install(ctx, cs, rel, bin) // keep the working binary on failure
				}
			}
			return bin, i.link(cs)
		} else {
			i.step(coreLabel(cs)+" 已安装的版本未通过完整性校验，重新下载", 0, 0)
			os.RemoveAll(filepath.Dir(bin))
		}
	}
	if relErr != nil {
		return "", relErr
	}
	err := i.install(ctx, cs, rel, bin)
	if err != nil && rel.fallback != nil {
		if ferr := i.install(ctx, cs, rel.fallback, bin); ferr != nil {
			return "", fmt.Errorf("%w; fallback: %v", err, ferr)
		}
		err = nil
	}
	if err != nil {
		return "", err
	}
	// install() verified the binary before swapping the directory
	// in; verify the landed path once more so a version directory
	// that cannot run is never handed to the caller (and never
	// linked as "current").
	if err := i.verifyInstalled(ctx, cs); err != nil {
		os.RemoveAll(filepath.Dir(bin))
		return "", err
	}
	return bin, i.link(cs)
}

// binaryReceiptName is the file install() leaves in a version
// directory recording the SHA-256 of the extracted executable, so a
// later Ensure can prove the binary on disk is still the one that
// was downloaded and verified (CoreSpec.SHA256 covers the release
// archive, not the extracted binary, so it cannot serve here).
const binaryReceiptName = ".polaris-binary-sha256"

// coreVersionArgs maps a core type to the invocation that prints its
// version and exits — the smoke test an installed binary must pass
// before it may become "current". Types without a known safe
// invocation (the self-built VPN cores) are gated by their own
// usable checks instead and are absent here.
var coreVersionArgs = map[model.CoreType][]string{
	model.CoreXray:        {"version"},
	model.CoreSingbox:     {"version"},
	model.CoreHysteria:    {"version"},
	model.CoreMihomo:      {"-v"},
	model.CoreCaddy:       {"version"},
	model.CoreGost:        {"-V"},
	model.CoreForwarder:   {"--version"},
	model.CoreCloudflared: {"--version"},
}

// versionSmokeTimeout bounds one version smoke run.
var versionSmokeTimeout = 10 * time.Second

// smokeCoreBinary runs the binary's version invocation; it is a
// variable so tests can substitute a fake.
var smokeCoreBinary = func(ctx context.Context, t model.CoreType, bin string) error {
	args, ok := coreVersionArgs[t]
	if !ok {
		return nil // no known safe invocation: the stat gate is all we have
	}
	ctx, cancel := context.WithTimeout(ctx, versionSmokeTimeout)
	defer cancel()
	_, err := cmdRunner(ctx, bin, args...)
	return err
}

// verifyBinaryAt checks one executable file: it must be a regular,
// non-empty, executable file and pass the version smoke test.
func verifyBinaryAt(ctx context.Context, t model.CoreType, bin string) error {
	fi, err := os.Stat(bin)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() == 0 || fi.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s: 已安装的二进制不是可执行的完整文件", bin)
	}
	if err := smokeCoreBinary(ctx, t, bin); err != nil {
		return fmt.Errorf("%s: 版本冒烟检查未通过：%w", bin, err)
	}
	return nil
}

// verifyInstalled proves an existing version directory is complete:
// the binary passes verifyBinaryAt and still hashes to the receipt
// install() left next to it. A directory predating receipts is
// stamped once its binary passes the smoke test (trust on first
// use); from then on the receipt is authoritative.
func (i *Installer) verifyInstalled(ctx context.Context, cs model.CoreSpec) error {
	bin := i.BinPath(cs.Type, cs.Version)
	if err := verifyBinaryAt(ctx, cs.Type, bin); err != nil {
		return fmt.Errorf("%s %s 完整性校验失败：%w", cs.Type, cs.Version, err)
	}
	receipt := filepath.Join(filepath.Dir(bin), binaryReceiptName)
	want, err := os.ReadFile(receipt)
	if err != nil {
		sum, derr := fileDigest(bin)
		if derr != nil {
			return derr
		}
		return os.WriteFile(receipt, []byte(sum+"\n"), 0o644)
	}
	sum, err := fileDigest(bin)
	if err != nil {
		return err
	}
	if !strings.EqualFold(sum, strings.TrimSpace(string(want))) {
		return fmt.Errorf("%s %s: 二进制摘要与安装记录不一致（期望 %s，实际 %s）", cs.Type, cs.Version, strings.TrimSpace(string(want)), sum)
	}
	return nil
}

// ensureStrongswanBinary resolves the charon binary for a strongSwan
// core spec (design vpn-binary-distribution §5/§7). An explicit
// "system" version (or none) keeps the distribution-package path of
// design vpn-protocols D2. A pinned version prefers the self-built
// binary distribution; when the self-built install cannot complete
// (download, verification, or the glibc baseline pre-check), it falls
// back to the system packages so a node that already serves VPN is
// never stranded by a failed switch — the fallback is announced as an
// install step so it is visible in the panel, not silent.
func (i *Installer) ensureStrongswanBinary(ctx context.Context, cs model.CoreSpec) (string, error) {
	v := strings.TrimPrefix(cs.Version, "v")
	if v == "" || v == "system" {
		return ensureStrongswan(ctx)
	}
	bin := i.BinPath(cs.Type, cs.Version)
	if strongswanVersionDirUsable(filepath.Dir(bin)) {
		return bin, i.link(cs)
	}
	rel, err := releaseFor(cs.Type, cs.Version)
	if err != nil {
		return "", err
	}
	if err := i.install(ctx, cs, rel, bin); err != nil {
		if errors.Is(err, errGlibcTooOld) {
			i.step(fmt.Sprintf("节点 glibc 过低（系统过旧），strongSwan %s 自建版本不可用，已回退节点系统包", v), 0, 0)
		} else {
			i.step(fmt.Sprintf("strongSwan %s 自建版本安装失败（%v），已回退节点系统包", v, err), 0, 0)
		}
		if p, serr := ensureStrongswan(ctx); serr == nil {
			return p, nil
		} else {
			return "", fmt.Errorf("%w；回退系统包也失败：%v", err, serr)
		}
	}
	return bin, i.link(cs)
}

// strongswanVersionDirUsable reports whether a self-built strongSwan
// version directory is complete: charon alone is a partial install
// (it would start but load nothing without its swanctl).
func strongswanVersionDirUsable(dir string) bool {
	return statFile(filepath.Join(dir, "charon")) && statFile(filepath.Join(dir, "swanctl"))
}

// ensureOpenVPNBinary resolves the openvpn binary for an OpenVPN core
// spec, the OpenVPN mirror of ensureStrongswanBinary (design
// vpn-binary-distribution §5/§7). An explicit "system" version (or
// none) keeps the distribution-package path of design openvpn-module
// D9. A pinned version prefers the self-built binary distribution;
// when the self-built install cannot complete it falls back to the
// system package, announced as an install step.
func (i *Installer) ensureOpenVPNBinary(ctx context.Context, cs model.CoreSpec) (string, error) {
	v := strings.TrimPrefix(cs.Version, "v")
	if v == "" || v == "system" {
		return ensureOpenVPN(ctx)
	}
	bin := i.BinPath(cs.Type, cs.Version)
	if openvpnVersionDirUsable(filepath.Dir(bin)) {
		return bin, i.link(cs)
	}
	rel, err := releaseFor(cs.Type, cs.Version)
	if err != nil {
		return "", err
	}
	if err := i.install(ctx, cs, rel, bin); err != nil {
		if errors.Is(err, errGlibcTooOld) {
			i.step(fmt.Sprintf("节点 glibc 过低（系统过旧），OpenVPN %s 自建版本不可用，已回退节点系统包", v), 0, 0)
		} else {
			i.step(fmt.Sprintf("OpenVPN %s 自建版本安装失败（%v），已回退节点系统包", v, err), 0, 0)
		}
		if p, serr := ensureOpenVPN(ctx); serr == nil {
			return p, nil
		} else {
			return "", fmt.Errorf("%w；回退系统包也失败：%v", err, serr)
		}
	}
	return bin, i.link(cs)
}

// ensureWireGuardBinary resolves the WireGuard data plane (design
// wireguard-mesh §8). WireGuard's primary implementation is the
// kernel module, so "installed" usually means ready with NO binary
// at all: the returned path is empty and the adapter drives the
// kernel over netlink. wireguard-go is the fallback for
// module-less kernels, distributed as a self-built release like
// the other VPN cores.
//   - version "system" (or empty): kernel module → ("", nil); else
//     a wireguard-go on PATH; else an error naming the remedies.
//   - a pinned version: install the self-built release (a complete
//     version directory is trusted); if installation fails, fall
//     back to the system data plane with a step announcement — a
//     node with the kernel module must not be kept down by a
//     download problem — and only surface the error when no data
//     plane exists at all.
func (i *Installer) ensureWireGuardBinary(ctx context.Context, cs model.CoreSpec) (string, error) {
	v := strings.TrimPrefix(cs.Version, "v")
	if v == "" || v == "system" {
		if p, ok := wgSystemReady(); ok {
			return p, nil
		}
		return "", fmt.Errorf("wireguard 数据面不可用：内核模块未加载且系统无 wireguard-go（可尝试 modprobe wireguard，或为该内核选择自建版本）")
	}
	bin := i.BinPath(cs.Type, cs.Version)
	if statFile(bin) {
		return bin, i.link(cs)
	}
	rel, err := releaseFor(cs.Type, cs.Version)
	if err != nil {
		return "", err
	}
	if err := i.install(ctx, cs, rel, bin); err != nil {
		if p, ok := wgSystemReady(); ok {
			i.step(fmt.Sprintf("wireguard-go %s 自建版本安装失败（%v），已改用系统数据面", v, err), 0, 0)
			return p, nil
		}
		return "", err
	}
	return bin, i.link(cs)
}

// wgSystemReady reports the node's system WireGuard data plane:
// ("", true) when the kernel module is loaded — the primary data
// plane, needing no binary — or the PATH wireguard-go when only
// the userspace implementation exists.
func wgSystemReady() (string, bool) {
	if wgModuleLoaded() {
		return "", true
	}
	if p, err := lookPath("wireguard-go"); err == nil {
		return p, true
	}
	return "", false
}

// openvpnVersionDirUsable reports whether a self-built OpenVPN
// version directory is complete: the product is a single binary, so
// its presence is the whole check.
func openvpnVersionDirUsable(dir string) bool {
	return statFile(filepath.Join(dir, "openvpn"))
}

// fellBackToSystem reports whether a core spec asks for a pinned
// self-built VPN version (strongSwan / OpenVPN) but the binary the
// running adapter was built with does not live in that version's
// directory — the coexistence fallback in ensureStrongswanBinary /
// ensureOpenVPNBinary resolved it to the node's system packages
// instead (design vpn-binary-distribution §7). binDir is the
// directory of the running binary. Batch 4 puts the predicate to two
// uses: ensureCore re-attempts the switch on a later apply instead
// of leaving the node on the system packages until the agent
// restarts, and the heartbeat reports the effective version so the
// panel does not claim the pinned version is running when it is
// not. A nil installer (tests) never fell back.
func (i *Installer) fellBackToSystem(t model.CoreType, ver, binDir string) bool {
	if i == nil {
		return false
	}
	if t != model.CoreStrongswan && t != model.CoreOpenVPN {
		return false
	}
	v := strings.TrimPrefix(ver, "v")
	if v == "" || v == "system" {
		return false
	}
	return binDir != filepath.Dir(i.BinPath(t, ver))
}

// errGlibcTooOld marks an install rejected by the glibc baseline
// pre-check, so callers can word the fallback accordingly.
var errGlibcTooOld = errors.New("glibc below build baseline")

// buildManifest mirrors the polaris-build.json the VPN binary build
// lines pack next to the executables (design §3).
type buildManifest struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	MinGlibc string `json:"min_glibc"`
}

// hostGlibcVersion reports the node's glibc version ("2.31"), parsed
// from `ldd --version`; a variable so tests can substitute a node.
// The second result is false when the version cannot be determined.
var hostGlibcVersion = func() (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := cmdRunner(ctx, "ldd", "--version")
	if err != nil {
		return "", false
	}
	fields := strings.Fields(strings.SplitN(out, "\n", 2)[0])
	if len(fields) == 0 {
		return "", false
	}
	v := fields[len(fields)-1]
	if !dottedVersion(v) {
		return "", false
	}
	return v, true
}

func dottedVersion(v string) bool {
	for _, p := range strings.Split(v, ".") {
		if p == "" {
			return false
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// dottedVersionLess compares dotted numeric versions ("2.17" < "2.31").
func dottedVersionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for n := 0; n < len(pa) || n < len(pb); n++ {
		var x, y int
		if n < len(pa) {
			fmt.Sscanf(pa[n], "%d", &x)
		}
		if n < len(pb) {
			fmt.Sscanf(pb[n], "%d", &y)
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// checkGlibcBaseline enforces the build baseline of an extracted
// self-built tarball (design §5): when the unpacked directory carries
// a polaris-build.json with a minimum glibc, a node below it is
// rejected here — before the version directory is swapped in and
// "current" flips — with a message that names the actual problem,
// instead of the dynamic loader refusing to start charon later. When
// the host glibc cannot be determined the check is skipped: the
// install proceeds and a genuinely too-old system still fails loudly
// at process start.
func checkGlibcBaseline(cs model.CoreSpec, dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "polaris-build.json"))
	if err != nil {
		return nil // not a self-built VPN tarball: nothing to check
	}
	var mf buildManifest
	if err := json.Unmarshal(b, &mf); err != nil || mf.MinGlibc == "" {
		return nil
	}
	host, ok := hostGlibcVersion()
	if !ok {
		return nil
	}
	if dottedVersionLess(host, mf.MinGlibc) {
		return fmt.Errorf("%w：%s %s 自建产物要求 glibc ≥ %s，本机 glibc 为 %s（系统过旧）",
			errGlibcTooOld, selfBuiltDisplayName(cs.Type), strings.TrimPrefix(cs.Version, "v"), mf.MinGlibc, host)
	}
	return nil
}

// selfBuiltDisplayName names a self-built VPN core in user-facing
// messages (the glibc pre-check and its fallback steps).
func selfBuiltDisplayName(t model.CoreType) string {
	switch t {
	case model.CoreOpenVPN:
		return "OpenVPN"
	default:
		return "strongSwan"
	}
}

func (i *Installer) firstTry(cs model.CoreSpec) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.tried == nil {
		i.tried = map[string]bool{}
	}
	k := string(cs.Type) + "@" + cs.Version
	if i.tried[k] {
		return false
	}
	i.tried[k] = true
	return true
}

// install downloads, verifies and unpacks one release into bin's directory.
func (i *Installer) install(ctx context.Context, cs model.CoreSpec, rel *release, bin string) error {
	var err error
	name := coreLabel(cs)
	i.step("获取 "+name+" 校验值", 0, 0)
	want := strings.ToLower(cs.SHA256)
	if want == "" || rel.marker != "" { // a pinned digest is the upstream asset's
		if want, err = rel.digest(ctx, i, rel.url); err != nil && (!i.AllowUnverified || rel.marker != "") {
			return fmt.Errorf("cannot verify %s %s: %w", cs.Type, cs.Version, err)
		}
	}
	data, err := i.getP(ctx, rel.url, "下载 "+name)
	if err != nil {
		return err
	}
	i.step("校验并解压 "+name, 0, 0)
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if want != "" && !strings.EqualFold(got, want) {
		return fmt.Errorf("%s %s: sha256 mismatch (got %s, want %s)", cs.Type, cs.Version, got, want)
	}
	dir := filepath.Dir(bin)
	tmp := dir + ".tmp"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	if err := extract(rel.url, data, tmp, rel.binary, filepath.Base(bin)); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if err := checkGlibcBaseline(cs, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	// Gate the extracted binary before the directory swap: it must
	// be a complete executable and pass the version smoke test.
	// A release that fails here never replaces the working install
	// (the old directory is still in place at this point), and the
	// caller hears about it instead of a core that will not start.
	tmpBin := filepath.Join(tmp, filepath.Base(bin))
	if err := verifyBinaryAt(ctx, cs.Type, tmpBin); err != nil {
		os.RemoveAll(tmp)
		return fmt.Errorf("%s %s: %w", cs.Type, cs.Version, err)
	}
	// Record the extracted binary's digest so a later Ensure can
	// prove the installed binary was not truncated or replaced
	// after the (archive-level) verification above.
	if sum, err := fileDigest(tmpBin); err == nil {
		os.WriteFile(filepath.Join(tmp, binaryReceiptName), []byte(sum+"\n"), 0o644)
	}
	if rel.marker != "" {
		os.WriteFile(filepath.Join(tmp, rel.marker), []byte(rel.url+"\n"), 0o644)
	}
	// Replace the directory; a running process keeps its open binary.
	old := dir + ".old"
	os.RemoveAll(old)
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, old); err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		os.Rename(old, dir)
		return err
	}
	os.RemoveAll(old)
	return nil
}

func (i *Installer) step(stage string, done, total int64) {
	if i.progress != nil {
		i.progress.step(stage, done, total)
	}
}

// coreLabel names a core version for progress messages.
func coreLabel(cs model.CoreSpec) string {
	if cs.Version == "" {
		return string(cs.Type)
	}
	return string(cs.Type) + " " + strings.TrimPrefix(cs.Version, "v")
}

func (i *Installer) link(cs model.CoreSpec) error {
	cur := filepath.Join(i.Dir, string(cs.Type), "current")
	tmp := cur + ".new"
	os.Remove(tmp)
	if err := os.Symlink(versionDir(cs.Version), tmp); err != nil {
		return err
	}
	return os.Rename(tmp, cur)
}

// extract unpacks the release; for archives every regular file is kept (Xray
// ships geoip/geosite data next to the binary) and the executable is renamed.
func extract(url string, data []byte, dst, inner, binName string) error {
	writeFile := func(name string, r io.Reader, mode os.FileMode) error {
		p := filepath.Join(dst, filepath.Base(name))
		if filepath.Clean(name) == filepath.Clean(inner) || filepath.Base(name) == filepath.Base(inner) {
			p = filepath.Join(dst, binName)
			mode = 0o755
		} else if mode == 0 {
			mode = 0o644
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(f, io.LimitReader(r, 512<<20))
		return err
	}
	switch {
	case strings.HasSuffix(url, ".zip"):
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return err
		}
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			err = writeFile(f.Name, rc, f.FileInfo().Mode().Perm())
			rc.Close()
			if err != nil {
				return err
			}
		}
	case strings.HasSuffix(url, ".gz") && !strings.HasSuffix(url, ".tar.gz"):
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return err
		}
		return writeFile(inner, gz, 0o755)
	case strings.HasSuffix(url, ".tar.gz"):
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return err
		}
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			// Honor the archived mode: multi-executable tarballs
			// (strongSwan ships charon + swanctl) need the helper
			// binaries executable too, not just the main one.
			if err := writeFile(h.Name, tr, h.FileInfo().Mode().Perm()); err != nil {
				return err
			}
		}
	default:
		return writeFile(inner, bytes.NewReader(data), 0o755)
	}
	if _, err := os.Stat(filepath.Join(dst, binName)); err != nil {
		return fmt.Errorf("executable %s not found in archive", inner)
	}
	return nil
}
