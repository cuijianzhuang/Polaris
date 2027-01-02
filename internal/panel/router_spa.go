package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// spaHandler serves the embedded React build, falling back to index.html.
func (s *Server) spaHandler(prefix string) gin.HandlerFunc {
	fileServer := http.StripPrefix(prefix, http.FileServer(s.webFS))
	return func(c *gin.Context) {
		rel := strings.TrimPrefix(c.Request.URL.Path, prefix)
		if rel == "" || rel == "/" || path.Ext(rel) == "" {
			s.serveIndex(c, prefix)
			return
		}
		f, err := s.webFS.Open(rel)
		if err != nil {
			c.String(http.StatusNotFound, "404 page not found")
			return
		}
		f.Close()
		if strings.HasPrefix(rel, "/assets/") {
			c.Header("Cache-Control", "public, max-age=31536000, immutable")
		}
		// PWA plumbing: the manifest needs its own media type (Go's table
		// has no .webmanifest), and the service worker script must never
		// be cached, so update checks always see the newest worker.
		if rel == "/manifest.webmanifest" {
			c.Header("Content-Type", "application/manifest+json")
		}
		if rel == "/sw.js" {
			c.Header("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(c.Writer, c.Request)
	}
}

func (s *Server) serveIndex(c *gin.Context, prefix string) {
	f, err := s.webFS.Open("/index.html")
	if err != nil {
		c.String(http.StatusOK, "Polaris API is running; frontend not built.")
		return
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	base := prefix + "/"
	inject := `<script>window.__POLARIS_BASE__=` + jsString(base) + `;</script>`
	// Login buttons used to wait for a GET /info round trip after mount, so
	// passkey / GitHub / Telegram / SSO buttons popped in a beat late and
	// pushed the card taller. Inline the same flags here so the login page
	// renders them on first paint; /info stays as the fallback (dev server).
	if login, err := json.Marshal(s.loginInfo()); err == nil {
		inject += `<script>window.__POLARIS_LOGIN__=` + string(login) + `;</script>`
	}
	b = bytes.Replace(b, []byte("<head>"), []byte("<head><base href=\""+html.EscapeString(base)+"\">"+inject), 1)
	c.Header("Cache-Control", "no-cache")
	c.Data(http.StatusOK, "text/html; charset=utf-8", b)
}

func jsString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "<", `\u003c`)
	return `"` + r.Replace(s) + `"`
}

// decoy answers unknown paths with 404 or a reverse-proxied camouflage site.
func (s *Server) decoy() gin.HandlerFunc {
	if u, err := url.Parse(s.cfg.Decoy); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		proxy := httputil.NewSingleHostReverseProxy(u)
		orig := proxy.Director
		proxy.Director = func(r *http.Request) {
			orig(r)
			r.Host = u.Host
		}
		return func(c *gin.Context) { proxy.ServeHTTP(c.Writer, c.Request) }
	}
	return func(c *gin.Context) { c.String(http.StatusNotFound, "404 page not found") }
}

// loginInfo are the flags the login page needs to decide which third-party
// login buttons to show. Served both by GET /info and inlined into
// index.html by serveIndex so the buttons render on first paint.
func (s *Server) loginInfo() gin.H {
	return gin.H{"githubLogin": s.githubEnabled(), "telegramLogin": s.tgWebLoginEnabled(),
		"passkeyLogin": s.passkeysAvailable(), "memberMailLogin": s.memberMailLoginAvailable(),
		"memberPasswordLogin": s.memberLoginEnabled(), "memberPasswordRegister": s.memberLoginEnabled() && s.passwordRegisterOn(),
		"memberMailRegister": s.memberLoginEnabled() && s.mailRegisterOn(),
		"memberGithubLogin":  s.githubEnabled() && s.memberLoginEnabled(),
		"memberPasskeyLogin": s.memberPasskeyLoginAvailable(),
		"memberSSOLogin":     s.ssoUserLoginOn() && s.memberLoginEnabled(),
		"sso":                s.publicSSOProviders()}
}

func (s *Server) publicInfo(c *gin.Context) {
	info := s.loginInfo()
	info["title"] = s.st.GetSetting("site_title", "Polaris")
	info["logo"] = s.brandLogoVersion()
	info["version"] = Version
	c.JSON(http.StatusOK, info)
}

// download serves agent binaries placed in <data_dir>/downloads.
func (s *Server) download(c *gin.Context) {
	name := filepath.Base(c.Param("file"))
	// polaris-agent-linux-<arch>[.sha256]: fetched from the release on first
	// request when this architecture is not cached yet.
	if arch, ok := strings.CutPrefix(strings.TrimSuffix(name, ".sha256"), "polaris-agent-linux-"); ok {
		if !validArch(arch) {
			notFound(c)
			return
		}
		if !s.agentCurrent(arch) {
			if !s.subLimit.Allow(clientIP(c.Request)) {
				c.String(http.StatusTooManyRequests, "too many requests")
				return
			}
			ctx, cancel := context.WithTimeout(c.Request.Context(), 4*time.Minute)
			err := s.ensureAgent(ctx, arch)
			cancel()
			if err != nil {
				c.String(http.StatusNotFound, "agent for %s unavailable: %v", arch, err)
				return
			}
		}
		if strings.HasSuffix(name, ".sha256") {
			c.String(http.StatusOK, s.agentSHA(arch)+"\n")
			return
		}
	} else if name != "install-panel.sh" { // the polaris tool for nodes
		notFound(c)
		return
	} else if _, err := os.Stat(s.toolPath()); err != nil { // fetch it once from the release
		if !s.subLimit.Allow(clientIP(c.Request)) {
			c.String(http.StatusTooManyRequests, "too many requests")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), time.Minute)
		_ = s.ensureTool(ctx)
		cancel()
	}
	p := filepath.Join(s.cfg.DataDir, "downloads", name)
	if _, err := os.Stat(p); err != nil {
		notFound(c)
		return
	}
	c.FileAttachment(p, name)
}

func (s *Server) openAPIFor(r *gin.Engine, token *store.APIToken) map[string]any {
	paths := map[string]map[string]any{}
	base := s.cfg.APIBase()
	routes := r.Routes()
	sort.Slice(routes, func(i, j int) bool { return routes[i].Path < routes[j].Path })
	for _, rt := range routes {
		if !strings.HasPrefix(rt.Path, base) {
			continue
		}
		p := strings.TrimPrefix(rt.Path, base)
		if token != nil && !tokenAllows(token, rt.Method+" "+p) {
			continue
		}
		var params []map[string]any
		parts := strings.Split(p, "/")
		for i, seg := range parts {
			if strings.HasPrefix(seg, ":") {
				params = append(params, map[string]any{"name": seg[1:], "in": "path", "required": true, "schema": map[string]string{"type": "string"}})
				parts[i] = "{" + seg[1:] + "}"
			}
		}
		p = strings.Join(parts, "/")
		if paths[p] == nil {
			paths[p] = map[string]any{}
		}
		op := map[string]any{"operationId": strings.ToLower(rt.Method) + strings.ReplaceAll(strings.ReplaceAll(p, "/", "_"), "{", ""),
			"responses": map[string]any{"200": map[string]string{"description": "OK"}}}
		if len(params) > 0 {
			op["parameters"] = params
		}
		public := p == "/auth/login" || p == "/info" || p == "/brand/logo" && rt.Method == "GET" || strings.HasPrefix(p, "/auth/github/") || strings.HasPrefix(p, "/auth/tg") ||
			strings.HasPrefix(p, "/auth/mail/") || strings.HasPrefix(p, "/auth/member/") ||
			p == "/auth/sso/callback" || strings.HasPrefix(p, "/auth/sso/") && strings.HasSuffix(p, "/login-url")
		if !public || p == "/auth/github/bind-url" || p == "/auth/github/unbind" {
			op["security"] = []map[string][]string{{"bearer": {}}}
		}
		paths[p][strings.ToLower(rt.Method)] = op
	}
	return map[string]any{
		"openapi": "3.0.3",
		"info":    map[string]string{"title": "Polaris API", "version": Version},
		"servers": []map[string]string{{"url": base}},
		"paths":   paths,
		"components": map[string]any{"securitySchemes": map[string]any{
			"bearer": map[string]string{"type": "http", "scheme": "bearer", "bearerFormat": "JWT or plt_ API token"}}},
	}
}

// WebFS adapts an fs.FS (the embedded build) for the server.
func WebFS(f fs.FS) http.FileSystem { return http.FS(f) }
