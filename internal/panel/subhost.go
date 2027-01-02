package panel

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// A separate subscription domain (sub_base_url on another host than the
// panel) serves only what users need: subscriptions, the user center,
// and the self-built client's control plane (the wg-client API group,
// authorized by device tokens / registration codes, never the admin
// session) with the client download route it points at. Everything else
// on that host gets the decoy, so the domain handed to users (often
// behind a CDN) never exposes the admin UI or the rest of the admin API.
// The mirror rule lives in the same gate: user-center and subscription
// loads that arrive on the panel's own domain redirect to the
// subscription domain, so user-facing pages only ever live there.

// subHostCache memoizes one server's gate decision for 15 s. It lives
// on the Server (like statusCache/svcCache), not in a package global:
// the decision derives from this server's settings, so a global leaked
// one instance's subscription domain into another's requests — in
// tests, a strict sub domain cached by TestSubHostServesWGClientControlPlane
// redirected the next test server's /u loads for the rest of the TTL.
type subHostCache struct {
	sync.Mutex
	host   string
	strict bool
	at     time.Time
}

// subHost returns the subscription domain when it differs from the panel's
// own address and strict mode is on ("" otherwise). Cached for 15 s.
func (s *Server) subHost() string {
	s.subHostCache.Lock()
	defer s.subHostCache.Unlock()
	if time.Since(s.subHostCache.at) < 15*time.Second {
		if s.subHostCache.strict {
			return s.subHostCache.host
		}
		return ""
	}
	s.subHostCache.at = time.Now()
	s.subHostCache.host, s.subHostCache.strict = "", false
	u, err := url.Parse(strings.TrimSpace(s.st.GetSetting("sub_base_url", "")))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if p, err := url.Parse(s.cfg.PublicURL); err == nil && strings.EqualFold(p.Hostname(), h) {
		return "" // same host as the panel: nothing to separate
	}
	s.subHostCache.host = h
	s.subHostCache.strict = s.st.GetSetting("sub_host_strict", "1") != "0"
	if s.subHostCache.strict {
		return h
	}
	return ""
}

func (s *Server) resetSubHostCache() {
	s.subHostCache.Lock()
	s.subHostCache.at = time.Time{}
	s.subHostCache.Unlock()
}

// subOnlyPath lists what a subscription domain serves. The wg-client
// group is the self-built client's control plane: the client is a
// user-facing program whose only panel address is this domain, and its
// endpoints authenticate with device tokens / registration codes rather
// than the admin session, so they belong on the user side of the gate.
// /client-download serves the current client release's assets to the
// portal download page and to the client's update feed; the handler
// itself whitelists asset names and rate-limits. The rest of the API
// (APIBase() outside the wg-client group) stays hidden.
func (s *Server) subOnlyPath(p string) bool {
	if strings.HasPrefix(p, "/sub/") || p == portalPath || strings.HasPrefix(p, portalPath+"/") ||
		p == statusPath || p == statusPath+"/data" || p == statusPath+"/service" || p == "/favicon.ico" || p == "/apple-touch-icon.png" || p == "/robots.txt" {
		return true
	}
	if api := s.cfg.APIBase(); p == api+"/wg-client" || strings.HasPrefix(p, api+"/wg-client/") {
		return true
	}
	return strings.HasPrefix(p, "/client-download/")
}

// subRedirectPath lists the user-facing paths that belong on the
// subscription domain: the user center and subscription fetches
// (including the game/share/rule-set subpaths under /sub/).
func subRedirectPath(p string) bool {
	return strings.HasPrefix(p, "/sub/") || p == portalPath || strings.HasPrefix(p, portalPath+"/")
}

// subHostGate keeps the subscription domain to subscription routes,
// and sends user-facing page loads that land on any other host (the
// panel's own domain) over to the subscription domain.
func (s *Server) subHostGate(decoy gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := s.subHost()
		if h == "" {
			c.Next()
			return
		}
		host := c.Request.Host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		if strings.EqualFold(host, h) {
			if s.subOnlyPath(c.Request.URL.Path) {
				c.Next()
				return
			}
			decoy(c)
			c.Abort()
			return
		}
		// Mirror side: on the panel host, the user center and
		// subscription fetches redirect to the same path on the
		// subscription domain, so users never stay on the admin
		// address. Only GET/HEAD redirect: a 302 on a POST could
		// drop the method or body, and non-GET requests to these
		// paths are actions issued from a page that has already
		// been redirected, so they are served as-is.
		if (c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead) && subRedirectPath(c.Request.URL.Path) {
			c.Redirect(http.StatusFound, s.subBase()+c.Request.URL.RequestURI())
			c.Abort()
			return
		}
		c.Next()
	}
}
