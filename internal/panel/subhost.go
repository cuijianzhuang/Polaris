package panel

import (
	"net"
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

var subHostCache struct {
	sync.Mutex
	host   string
	strict bool
	at     time.Time
}

// subHost returns the subscription domain when it differs from the panel's
// own address and strict mode is on ("" otherwise). Cached for 15 s.
func (s *Server) subHost() string {
	subHostCache.Lock()
	defer subHostCache.Unlock()
	if time.Since(subHostCache.at) < 15*time.Second {
		if subHostCache.strict {
			return subHostCache.host
		}
		return ""
	}
	subHostCache.at = time.Now()
	subHostCache.host, subHostCache.strict = "", false
	u, err := url.Parse(strings.TrimSpace(s.st.GetSetting("sub_base_url", "")))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if p, err := url.Parse(s.cfg.PublicURL); err == nil && strings.EqualFold(p.Hostname(), h) {
		return "" // same host as the panel: nothing to separate
	}
	subHostCache.host = h
	subHostCache.strict = s.st.GetSetting("sub_host_strict", "1") != "0"
	if subHostCache.strict {
		return h
	}
	return ""
}

func resetSubHostCache() {
	subHostCache.Lock()
	subHostCache.at = time.Time{}
	subHostCache.Unlock()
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

// subHostGate keeps the subscription domain to subscription routes.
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
		if !strings.EqualFold(host, h) || s.subOnlyPath(c.Request.URL.Path) {
			c.Next()
			return
		}
		decoy(c)
		c.Abort()
	}
}
