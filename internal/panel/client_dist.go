package panel

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Client distribution (design polaris-client-plan C3 / M3, server
// side): the panel mirrors the newest polaris-client release from a
// GitHub repository (private by default, so a token is required) into
// <data>/downloads/client/<version>/, verifies every asset against
// the release's sha256sums.txt, and then serves it three ways — the
// portal download page, the public /client-download/:file route the
// page links to, and the device-token update feed
// GET /wg-client/client-update for the client's future self-updater.
//
// The release being served is the one named by the client_dist_current
// setting; a sync only moves that pointer after every kept asset is
// downloaded and verified, so a failed sync leaves the previous
// release fully usable and just records client_dist_last_error.
// Retention: after a successful sync, older version directories and
// rows are pruned — only the current release is kept on disk.

const (
	settingClientDistEnabled   = "client_dist_enabled"
	settingClientDistRepo      = "client_dist_repo"
	settingClientDistToken     = "client_dist_token" // secret: Box-sealed, write-only
	settingClientDistCurrent   = "client_dist_current"
	settingClientDistLastSync  = "client_dist_last_sync_at"
	settingClientDistLastError = "client_dist_last_error"

	defaultClientDistRepo  = "cuijianzhuang/polaris-client"
	clientDistSumsName     = "sha256sums.txt"
	clientDistAssetMaxSize = 1 << 29 // 512 MiB per asset; packages are ~tens of MiB
)

// clientDistAPIBase is a var so tests can point the sync at a fake
// GitHub (same pattern as githubAPI / agentReleaseBase).
var clientDistAPIBase = "https://api.github.com"

var clientDistRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// polaris-client-v0.1.0-windows-amd64.zip / …-darwin-arm64.tar.gz
var clientDistAssetRe = regexp.MustCompile(`^polaris-client-(.+)-(windows|darwin|linux)-(amd64|arm64)\.(zip|tar\.gz)$`)

var clientDistMu sync.Mutex // one sync at a time (manual button vs daily job)

func (s *Server) clientDistEnabled() bool {
	return s.st.GetSetting(settingClientDistEnabled, "false") == "true"
}

func (s *Server) clientDistRepo() string {
	repo := strings.TrimSpace(s.st.GetSetting(settingClientDistRepo, defaultClientDistRepo))
	if repo == "" {
		return defaultClientDistRepo
	}
	return repo
}

func (s *Server) clientDistToken() string {
	return s.st.Box.MustOpen(s.st.GetSetting(settingClientDistToken, ""))
}

// currentClientRelease returns the release the download surfaces
// serve right now, or false when nothing has been synced yet.
func (s *Server) currentClientRelease() (*store.ClientRelease, bool) {
	version := s.st.GetSetting(settingClientDistCurrent, "")
	if version == "" {
		return nil, false
	}
	var rel store.ClientRelease
	if err := s.st.DB.Where("version = ?", version).First(&rel).Error; err != nil {
		return nil, false
	}
	return &rel, true
}

func (s *Server) clientDistDir() string {
	return filepath.Join(s.cfg.DataDir, "downloads", "client")
}

// --- GitHub side ---

type ghReleaseAsset struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type ghRelease struct {
	TagName     string           `json:"tag_name"`
	Name        string           `json:"name"`
	Body        string           `json:"body"`
	PublishedAt time.Time        `json:"published_at"`
	Assets      []ghReleaseAsset `json:"assets"`
}

func (s *Server) ghClientDistRequest(ctx context.Context, url, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "Polaris-Panel")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if tok := s.clientDistToken(); tok != "" {
		// Needed for the private client repo. Go's client drops the
		// Authorization header when the asset endpoint redirects to
		// the pre-signed storage URL, so the token never leaks there.
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("github %s: %s", url, resp.Status)
	}
	return resp, nil
}

func (s *Server) fetchLatestClientRelease(ctx context.Context, repo string) (*ghRelease, error) {
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := s.ghClientDistRequest(rctx,
		clientDistAPIBase+"/repos/"+repo+"/releases/latest", "application/vnd.github+json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("decode release: %w", err)
	}
	if rel.TagName == "" {
		return nil, errors.New("release has no tag")
	}
	return &rel, nil
}

// downloadClientAsset streams one release asset (via the API asset
// endpoint, the authenticated path for private repos) into w.
func (s *Server) downloadClientAsset(ctx context.Context, repo string, id int64, w io.Writer, limit int64) error {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	resp, err := s.ghClientDistRequest(rctx,
		fmt.Sprintf("%s/repos/%s/releases/assets/%d", clientDistAPIBase, repo, id),
		"application/octet-stream")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(w, io.LimitReader(resp.Body, limit))
	return err
}

func parseClientSums(text string) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 {
			out[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
		}
	}
	return out
}

// syncClientDist fetches the newest release of the configured repo,
// downloads its platform assets into downloads/client/<version>/,
// verifies each against sha256sums.txt, and — only when at least one
// asset verified — records the release and moves the current
// pointer. Assets whose hash does not match (or that are missing
// from the sums file) are discarded and audited; any earlier failure
// aborts the sync, keeps the previously served release untouched and
// records the error for the settings page. actor is the admin
// username, or "system" for the daily job.
func (s *Server) syncClientDist(ctx context.Context, actor string) error {
	if !clientDistMu.TryLock() {
		return errors.New("客户端同步正在进行中")
	}
	defer clientDistMu.Unlock()

	fail := func(err error) error {
		s.st.SetSetting(settingClientDistLastError, truncate(err.Error(), 500))
		return err
	}

	repo := s.clientDistRepo()
	if !clientDistRepoRe.MatchString(repo) {
		return fail(fmt.Errorf("客户端仓库 %q 不是 owner/repo 形式", repo))
	}
	rel, err := s.fetchLatestClientRelease(ctx, repo)
	if err != nil {
		return fail(err)
	}
	var sumsAsset *ghReleaseAsset
	var pkgs []ghReleaseAsset
	for i := range rel.Assets {
		a := rel.Assets[i]
		switch {
		case a.Name == clientDistSumsName:
			sumsAsset = &a
		case clientDistAssetRe.MatchString(a.Name):
			pkgs = append(pkgs, a)
		}
	}
	if sumsAsset == nil {
		return fail(fmt.Errorf("release %s 没有 %s，无法校验资产", rel.TagName, clientDistSumsName))
	}
	if len(pkgs) == 0 {
		return fail(fmt.Errorf("release %s 没有可识别的平台资产", rel.TagName))
	}
	var sumsBuf strings.Builder
	if err := s.downloadClientAsset(ctx, repo, sumsAsset.ID, &sumsBuf, 1<<20); err != nil {
		return fail(fmt.Errorf("下载 %s: %w", clientDistSumsName, err))
	}
	sums := parseClientSums(sumsBuf.String())

	base := s.clientDistDir()
	staging, err := os.MkdirTemp(base, ".staging-")
	if err != nil {
		// First sync ever: the parent downloads/ tree may not exist yet.
		if err := os.MkdirAll(base, 0o755); err != nil {
			return fail(err)
		}
		if staging, err = os.MkdirTemp(base, ".staging-"); err != nil {
			return fail(err)
		}
	}
	committed := false
	defer func() {
		if !committed {
			os.RemoveAll(staging)
		}
	}()

	assets := make([]store.ClientAsset, 0, len(pkgs))
	for _, a := range pkgs {
		m := clientDistAssetRe.FindStringSubmatch(a.Name)
		dst := filepath.Join(staging, a.Name)
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return fail(err)
		}
		h := sha256.New()
		err = s.downloadClientAsset(ctx, repo, a.ID, io.MultiWriter(f, h), clientDistAssetMaxSize)
		f.Close()
		if err != nil {
			return fail(fmt.Errorf("下载 %s: %w", a.Name, err))
		}
		sum := hex.EncodeToString(h.Sum(nil))
		want, ok := sums[a.Name]
		if !ok || !strings.EqualFold(want, sum) {
			// Discard, never serve: a corrupt or tampered asset must
			// not reach users. The rest of the release still syncs.
			os.Remove(dst)
			s.audit(actor, "client_dist.asset_dropped", a.Name,
				fmt.Sprintf("release %s 的资产 sha256 与 %s 不符（期望 %s，实际 %s），已丢弃", rel.TagName, clientDistSumsName, want, sum), "")
			continue
		}
		st, err := os.Stat(dst)
		if err != nil {
			return fail(err)
		}
		assets = append(assets, store.ClientAsset{
			Name: a.Name, OS: m[2], Arch: m[3], Size: st.Size(), SHA256: sum,
		})
	}
	if len(assets) == 0 {
		return fail(fmt.Errorf("release %s 的资产全部未通过校验", rel.TagName))
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].Name < assets[j].Name })

	finalDir := filepath.Join(base, rel.TagName)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return fail(err)
	}
	os.RemoveAll(finalDir)
	if err := os.Rename(staging, finalDir); err != nil {
		return fail(err)
	}
	committed = true

	now := time.Now().UTC()
	row := store.ClientRelease{
		Version: rel.TagName, Notes: rel.Body, PublishedAt: rel.PublishedAt,
		SyncedAt: now, Assets: store.NewJSON(assets),
	}
	var existing store.ClientRelease
	if err := s.st.DB.Where("version = ?", rel.TagName).First(&existing).Error; err == nil {
		row.ID, row.CreatedAt = existing.ID, existing.CreatedAt
	} else {
		row.ID = store.NewID()
	}
	if err := s.st.DB.Save(&row).Error; err != nil {
		return fail(err)
	}
	s.st.SetSetting(settingClientDistCurrent, rel.TagName)
	s.st.SetSetting(settingClientDistLastSync, now.Format(time.RFC3339))
	s.st.SetSetting(settingClientDistLastError, "")
	s.audit(actor, "client_dist.sync", rel.TagName,
		fmt.Sprintf("从 %s 同步客户端 %s：%d 个资产通过校验", repo, rel.TagName, len(assets)), "")
	// Retention: only the current release is served, so older
	// version directories (and their rows) are dead weight. Prune
	// after the pointer moved; failures only log, never fail the
	// sync that just succeeded. clientDistMu is held, so any
	// .staging-* directory here is an orphan from a crashed sync.
	s.pruneClientDist(rel.TagName)
	return nil
}

// pruneClientDist deletes every synced client version except keep:
// its directory under downloads/client/ and its ClientRelease row.
// Non-directory entries are left alone.
func (s *Server) pruneClientDist(keep string) {
	base := s.clientDistDir()
	ents, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !e.IsDir() || e.Name() == keep {
			continue
		}
		if err := os.RemoveAll(filepath.Join(base, e.Name())); err != nil {
			s.log.Warn("prune old client release", "version", e.Name(), "err", err)
		}
	}
	if err := s.st.DB.Where("version <> ?", keep).Delete(&store.ClientRelease{}).Error; err != nil {
		s.log.Warn("prune old client release rows", "err", err)
	}
}

// autoSyncClientDist is the daily job: same implementation as the
// manual button, skipped while distribution is off.
func (s *Server) autoSyncClientDist() {
	if !s.clientDistEnabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if err := s.syncClientDist(ctx, "system"); err != nil {
		s.log.Warn("client dist sync", "err", err)
	}
}

// --- admin endpoints ---

type clientDistStatusView struct {
	Enabled    bool                 `json:"enabled"`
	Repo       string               `json:"repo"`
	TokenSet   bool                 `json:"tokenSet"`
	Current    *store.ClientRelease `json:"current"`
	LastSyncAt string               `json:"lastSyncAt"`
	LastError  string               `json:"lastError"`
}

// GET /settings/client-dist — status block for the settings section.
func (s *Server) clientDistStatus(c *gin.Context) {
	v := clientDistStatusView{
		Enabled:    s.clientDistEnabled(),
		Repo:       s.clientDistRepo(),
		TokenSet:   s.st.GetSetting(settingClientDistToken, "") != "",
		LastSyncAt: s.st.GetSetting(settingClientDistLastSync, ""),
		LastError:  s.st.GetSetting(settingClientDistLastError, ""),
	}
	if rel, ok := s.currentClientRelease(); ok {
		v.Current = rel
	}
	c.JSON(http.StatusOK, v)
}

// POST /settings/client-dist/sync — the 立即同步 button.
func (s *Server) clientDistSyncNow(c *gin.Context) {
	if !s.clientDistEnabled() {
		badRequest(c, errors.New("客户端分发未开启"))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Minute)
	defer cancel()
	if err := s.syncClientDist(ctx, c.GetString("admin")); err != nil {
		badRequest(c, err)
		return
	}
	s.clientDistStatus(c)
}

// --- user-facing download ---

// GET /client-download/:file — serves one asset of the currently
// served release from the local mirror. The file name must be an
// asset of the current release, so this route can never be used to
// read anything else out of the data directory.
func (s *Server) clientDownloadFile(c *gin.Context) {
	if !s.clientDistEnabled() {
		notFound(c)
		return
	}
	rel, ok := s.currentClientRelease()
	if !ok {
		notFound(c)
		return
	}
	name := filepath.Base(c.Param("file"))
	found := false
	for _, a := range rel.Assets.V {
		if a.Name == name {
			found = true
			break
		}
	}
	if !found {
		notFound(c)
		return
	}
	if !s.subLimit.Allow(clientIP(c.Request)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "rate limited"})
		return
	}
	c.FileAttachment(filepath.Join(s.clientDistDir(), rel.Version, name), name)
}

// --- device-token update feed ---

type clientUpdateAsset struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// GET /wg-client/client-update — the self-update contract for the
// client (consumer lands with the client, not this batch). With a
// release available: 200 {version, releasedAt, assets:[…]} where
// every url points at this panel's /client-download route. With
// nothing to serve (distribution off or never synced): 204 No
// Content — "no update information", distinct from an error.
func (s *Server) wgClientUpdateFeed(c *gin.Context) {
	tok, _, _ := s.wgClientAuth(c)
	if tok == nil {
		return
	}
	rel, ok := s.currentClientRelease()
	if !s.clientDistEnabled() || !ok {
		c.Status(http.StatusNoContent)
		return
	}
	base := s.requestBase(c.Request)
	assets := make([]clientUpdateAsset, 0, len(rel.Assets.V))
	for _, a := range rel.Assets.V {
		assets = append(assets, clientUpdateAsset{
			OS: a.OS, Arch: a.Arch, SHA256: a.SHA256, Size: a.Size,
			URL: base + "/client-download/" + a.Name,
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"version":    rel.Version,
		"releasedAt": rel.PublishedAt,
		"assets":     assets,
	})
}
