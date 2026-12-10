package model

import (
	"sort"
	"strings"
)

// UnlockFeature gates nodes acting as DNS-unlock backends: old agents
// must not silently ignore an UnlockBackendSpec in their node spec.
const UnlockFeature = "dns-unlock-v1"

// UnlockProxyFeature gates the agent-hosted SOCKS5 unlock proxy
// (design appendix 5): the panel only steers proxy-mode services at
// backends whose agent advertises it.
const UnlockProxyFeature = "unlock-proxy-v1"

// UnlockStatusFeature is the agent command reporting the unlock
// backend's listener health: {dns, egress443, egress80, shared443,
// shared80, proxy} booleans as JSON.
const UnlockStatusFeature = "unlock-status-v1"

// UnlockHealth mirrors the agent's unlock status report.
type UnlockHealth struct {
	DNS       bool `json:"dns"`
	Egress443 bool `json:"egress443"`
	Egress80  bool `json:"egress80"`
	Shared443 bool `json:"shared443"`
	Shared80  bool `json:"shared80"`
	Proxy     bool `json:"proxy"`
}

// Serving reports whether the backend can actually carry DNS-mode
// unlock traffic: resolver up and the 443 egress either bound or
// mux-shared. Proxy-mode health is the Proxy bit alone.
func (h UnlockHealth) Serving() bool {
	return h.DNS && (h.Egress443 || h.Shared443)
}

// UnlockBackendSpec turns this node into a DNS-unlock backend: an SNI
// egress listener (80/443) plus a steering DNS responder, both serving
// only the panel's consumer nodes and only the listed domains.
type UnlockBackendSpec struct {
	// DNSPort is the UDP+TCP port the steering resolver listens on.
	DNSPort int `json:"dnsPort"`
	// Domains are suffix-matched unlock domains (no scheme, lower-case).
	Domains []string `json:"domains"`
	// AllowFrom holds the consumer nodes' source IPs/CIDRs permitted to
	// use the egress and the resolver. Empty = serve nobody.
	AllowFrom []string `json:"allowFrom,omitempty"`
	// Version identifies the domain list revision, echoed in status.
	Version string `json:"version,omitempty"`
	// HTTPSPort/HTTPPort override the egress listen ports (default
	// 443/80). Non-standard ports need an admin-side redirect of the
	// service ports to steer traffic in (see the user guide).
	HTTPSPort int `json:"httpsPort,omitempty"`
	HTTPPort  int `json:"httpPort,omitempty"`
	// Proxy (appendix 5) turns on the agent-hosted SOCKS5 server for
	// proxy-mode consumers: no 443/80 or resolver needed on the
	// backend. Zero port = proxy mode off for this backend.
	ProxyPort int    `json:"proxyPort,omitempty"`
	ProxyUser string `json:"proxyUser,omitempty"`
	ProxyPass string `json:"proxyPass,omitempty"`
}

// UnlockDomains is the built-in unlock domain list, grouped by the same
// service keys the media check uses. Matching is suffix-based: an entry
// covers the domain itself and every subdomain.
var UnlockDomains = map[string][]string{
	"netflix":  {"netflix.com", "nflxvideo.net", "nflximg.net", "nflxext.com", "netflix.net"},
	"disney":   {"disneyplus.com", "bamgrid.com", "dssott.com", "disney-plus.net"},
	"youtube":  {"youtube.com", "googlevideo.com", "ytimg.com", "ggpht.com", "youtubei.googleapis.com"},
	"tiktok":   {"tiktok.com", "tiktokcdn.com", "tiktokcdn-us.com", "byteoversea.com", "ibytedtos.com", "musical.ly"},
	"chatgpt":  {"chatgpt.com", "openai.com", "oaistatic.com", "oaiusercontent.com", "auth.openai.com", "sora.com", "chat.com", "ai.com", "livekit.cloud"},
	"bilibili": {"bilibili.com", "bilivideo.com", "hdslb.com", "bilibili.tv", "b23.tv"},
	"hbo":      {"max.com", "hbomax.com", "hbo.com", "hbogo.com", "hboasia.com", "hbomaxcdn.com", "discomax.com", "maxgo.com", "hbonow.com", "cinemax.com"},
}

// UnlockServiceKeys is the routable service list for DNS unlock: the
// media-check five plus services that are unlock targets without a
// checker (Bilibili's region-locked catalogues, HBO/Max). "custom" is
// the extra group for admin-added domains (unlock_custom_domains).
var UnlockServiceKeys = []string{"netflix", "disney", "youtube", "tiktok", "chatgpt", "bilibili", "hbo"}

// UnlockServiceNames labels the service keys for display.
var UnlockServiceNames = map[string]string{
	"netflix": "Netflix", "disney": "Disney+", "youtube": "YouTube",
	"tiktok": "TikTok", "chatgpt": "ChatGPT", "bilibili": "哔哩哔哩", "hbo": "HBO / Max",
	"custom": "自定义域名",
}

// UnlockDomainsFor returns one service group's domains; "custom" is
// the admin extras.
func UnlockDomainsFor(service string, extra []string) []string {
	if service == "custom" {
		out := AllUnlockDomains(extra)
		builtin := AllUnlockDomains(nil)
		seen := map[string]bool{}
		for _, d := range builtin {
			seen[d] = true
		}
		var res []string
		for _, d := range out {
			if !seen[d] {
				res = append(res, d)
			}
		}
		return res
	}
	return UnlockDomains[service]
}

// AllUnlockDomains flattens the built-in list plus admin extras into a
// canonical sorted set (extras are bare domains, suffix-matched too).
func AllUnlockDomains(extra []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(d string) {
		d = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(d, ".")))
		if d == "" || seen[d] || strings.ContainsAny(d, " /\\:*") {
			return
		}
		seen[d] = true
		out = append(out, d)
	}
	for _, svc := range UnlockServiceKeys {
		for _, d := range UnlockDomains[svc] {
			add(d)
		}
	}
	for _, d := range extra {
		add(d)
	}
	sort.Strings(out)
	return out
}

// UnlockDomainMatch reports whether host (an SNI, Host header or DNS
// qname, any case, optional trailing dot/port) is covered by the list.
func UnlockDomainMatch(list []string, host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h, "]") {
		h = h[:i] // strip :port from Host headers
	}
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return false
	}
	for _, d := range list {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}
