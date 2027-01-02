// Command gen refreshes the embedded geodata: v2fly's domain-list-community
// (geosite, embedded in full) and v2fly/geoip (names and range counts).
//
// The data files stay in the repository on purpose: they are go:embed'ed so
// the rule editor works offline, and every build path (CI, release,
// Dockerfile, Makefile, pro overlay, self-compile) then works without
// network. This command is the only supported way to refresh them:
//
//	go generate ./internal/geodata          # latest upstream releases
//	go run ./internal/geodata/gen -geosite-tag <tag> -geoip-tag <tag>
//	go run ./internal/geodata/gen -check     # offline: verify stored files
//
// An update resolves "latest" to a concrete release tag, downloads the
// asset for that tag, verifies it against the upstream .sha256sum asset,
// parses and sanity-checks it, and only then replaces the stored files
// together with source.json, which records the tag and the SHA-256 of both
// the downloaded asset and the stored file. Any failure before the write
// phase leaves the repository untouched. -check re-hashes the stored files
// against source.json without network access.
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/geodata"
)

const (
	geositeRepo  = "v2fly/domain-list-community"
	geositeAsset = "dlc.dat"
	geoipRepo    = "v2fly/geoip"
	geoipAsset   = "geoip.dat"
)

// packageDir is internal/geodata, resolved from this source file so the
// command writes to the right place from any working directory (the old
// version wrote to the cwd, which only happened to be right under
// go generate).
func packageDir() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		fail(fmt.Errorf("cannot locate source file"))
	}
	return filepath.Dir(filepath.Dir(file))
}

var client = &http.Client{Timeout: 5 * time.Minute}

func fetch(url string) []byte {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		fail(err)
	}
	// Optional: raises the GitHub API rate limit when resolving "latest".
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" && strings.HasPrefix(url, "https://api.github.com/") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		fail(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fail(fmt.Errorf("%s: %s", url, resp.Status))
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		fail(err)
	}
	return b
}

// latestTag resolves a repository's latest release to its concrete tag, so
// source.json pins exactly what was downloaded instead of "latest".
func latestTag(repo string) string {
	b := fetch("https://api.github.com/repos/" + repo + "/releases/latest")
	var rel struct {
		Tag string `json:"tag_name"`
	}
	if err := json.Unmarshal(b, &rel); err != nil || rel.Tag == "" {
		fail(fmt.Errorf("%s: cannot resolve latest release: %v", repo, err))
	}
	return rel.Tag
}

// download fetches one release asset and verifies it against the upstream
// "<asset>.sha256sum" file published next to it.
func download(repo, tag, asset string) []byte {
	base := fmt.Sprintf("https://github.com/%s/releases/download/%s/", repo, tag)
	sumFile := fetch(base + asset + ".sha256sum")
	want, _, _ := strings.Cut(strings.TrimSpace(string(sumFile)), " ")
	data := fetch(base + asset)
	got := sha256Hex(data)
	if !strings.EqualFold(got, want) {
		fail(fmt.Errorf("%s@%s %s: sha256 %s, upstream .sha256sum says %s", repo, tag, asset, got, want))
	}
	return data
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// writeAll replaces every file via a temp file in the same directory, so a
// crash mid-write cannot leave a truncated data file behind. All temps are
// written before any rename.
func writeAll(dir string, files map[string][]byte) {
	names := []string{"geosite.dat.gz", "geoip.json", "source.json"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name+".tmp"), files[name], 0o644); err != nil {
			fail(err)
		}
	}
	for _, name := range names {
		if err := os.Rename(filepath.Join(dir, name+".tmp"), filepath.Join(dir, name)); err != nil {
			fail(err)
		}
	}
}

func update(dir, geositeTag, geoipTag string) {
	if geositeTag == "" {
		geositeTag = latestTag(geositeRepo)
	}
	if geoipTag == "" {
		geoipTag = latestTag(geoipRepo)
	}

	// Fetch and validate everything before writing anything: a network or
	// checksum failure must not leave a half-updated pair behind.
	site := download(geositeRepo, geositeTag, geositeAsset)
	sites, err := geodata.ParseGeoSite(site)
	if err != nil || len(sites) < 1000 {
		fail(fmt.Errorf("geosite looks wrong: %d categories, %v", len(sites), err))
	}
	ipData := download(geoipRepo, geoipTag, geoipAsset)
	ips, err := geodata.ParseGeoIP(ipData)
	if err != nil || len(ips) < 200 {
		fail(fmt.Errorf("geoip looks wrong: %d categories, %v", len(ips), err))
	}

	// Deterministic gzip: Go's writer emits a zero mtime and no name by
	// default, so the same upstream asset always produces the same file.
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	if _, err := zw.Write(site); err != nil {
		fail(err)
	}
	if err := zw.Close(); err != nil {
		fail(err)
	}
	geoipJSON, err := json.Marshal(ips)
	if err != nil {
		fail(err)
	}

	manifest := geodata.Manifest{
		FetchedAt: time.Now().UTC().Format("2006-01-02"),
		Geosite: geodata.Source{
			Repo: geositeRepo, Tag: geositeTag, Asset: geositeAsset,
			AssetSHA256: sha256Hex(site), Stored: "geosite.dat.gz",
			StoredSHA256: sha256Hex(gz.Bytes()), Categories: len(sites),
		},
		GeoIP: geodata.Source{
			Repo: geoipRepo, Tag: geoipTag, Asset: geoipAsset,
			AssetSHA256: sha256Hex(ipData), Stored: "geoip.json",
			StoredSHA256: sha256Hex(geoipJSON), Categories: len(ips),
		},
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		fail(err)
	}
	writeAll(dir, map[string][]byte{
		"geosite.dat.gz": gz.Bytes(),
		"geoip.json":     geoipJSON,
		"source.json":    append(manifestJSON, '\n'),
	})
	fmt.Printf("geosite: %s@%s, %d categories, %d bytes gzipped\ngeoip:   %s@%s, %d categories\n",
		geositeRepo, geositeTag, len(sites), gz.Len(), geoipRepo, geoipTag, len(ips))
}

// check verifies the stored files against source.json, offline.
func check(dir string) {
	b, err := os.ReadFile(filepath.Join(dir, "source.json"))
	if err != nil {
		fail(fmt.Errorf("read source.json: %w (run go generate ./internal/geodata to create it)", err))
	}
	var m geodata.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		fail(fmt.Errorf("parse source.json: %w", err))
	}
	for _, s := range []geodata.Source{m.Geosite, m.GeoIP} {
		stored, err := os.ReadFile(filepath.Join(dir, s.Stored))
		if err != nil {
			fail(err)
		}
		if got := sha256Hex(stored); got != s.StoredSHA256 {
			fail(fmt.Errorf("%s: sha256 %s, source.json says %s (partial or manual update? re-run go generate ./internal/geodata)",
				s.Stored, got, s.StoredSHA256))
		}
		fmt.Printf("%s: ok (%s@%s, %d categories)\n", s.Stored, s.Repo, s.Tag, s.Categories)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "geodata gen:", err)
	os.Exit(1)
}

func main() {
	geositeTag := flag.String("geosite-tag", "", "domain-list-community release tag (default: latest)")
	geoipTag := flag.String("geoip-tag", "", "geoip release tag (default: latest)")
	checkOnly := flag.Bool("check", false, "verify stored files against source.json, no network")
	flag.Parse()

	dir := packageDir()
	if *checkOnly {
		check(dir)
		return
	}
	update(dir, *geositeTag, *geoipTag)
}
