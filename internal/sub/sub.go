// Package sub renders subscriptions. Like the core adapter layer it is
// plugin-based: each client format implements Renderer.
package sub

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Node is one client-side proxy entry (one endpoint of one inbound).
type Node struct {
	PanelNodeID     string  `json:"-"`
	PanelInboundID  string  `json:"-"`
	PanelEndpointID string  `json:"-"`
	PanelChainID    string  `json:"-"`
	PanelKind       string  `json:"-"`
	PanelTag        string  `json:"-"` // inbound tag, for view-group predicates
	PanelChainName  string  `json:"-"` // relay chain name, for rename {chain}
	PanelViewGroup  string  `json:"-"` // view group currently processing the node, for rename {group}
	PanelLine       string  `json:"-"` // the panel node's line label (CN2 GIA, IEPL, ...), for rename {line}
	TrafficRate     float64 `json:"-"`
	ResourceID      string  `json:",omitempty"` // stable external resource identity; never a client credential
	Name            string
	Region          string // ISO country code when known (panel nodes); otherwise detected from Name
	Source          string // origin label (panel / source name), informational
	Server          string
	Port            int
	Protocol        model.Protocol

	UUID           string
	Password       string
	Username       string // socks / http / naive
	Method         string // shadowsocks cipher
	SnellSinglePSK bool   // a dedicated standard-PSK listener, no userkey extension
	SnellPSK       string // shared encryption key; UserKey remains mandatory for panel users
	SnellUserKey   string
	SnellVersion   int // client wire version 4 or 6
	SnellMode      string
	SnellObfs      string
	Flow           string
	// VisionUDP443 changes Xray share links only; native client formats keep Flow.
	VisionUDP443 bool
	// Encryption is the VLESS Encryption client key ("" = none); clients
	// that cannot speak it skip the node.
	Encryption string
	// PQRealityOnly marks a REALITY server (Xray 26.9.8+) that rejects
	// Client Hellos without an X25519MLKEM768 key share; sing-box and
	// mihomo clients send none, so those formats skip the node.
	PQRealityOnly bool

	Transport model.TransportSpec
	TLS       model.ClientTLS

	UpMbps            int
	DownMbps          int
	Obfs              string
	ObfsPassword      string
	CongestionControl string

	ForceUDP bool // ask clients to relay UDP even where it is optional
}

// ExtraLink is a titled link on the user center page.
type ExtraLink struct{ Title, URL string }

// Info is the account summary shared by every format.
type CDNRegionChoice struct {
	Code string
	Name string
}
type CDNProfileChoice struct {
	ID             string
	Name           string
	Scheme         string
	Port           int
	Enabled        bool
	Addresses      string
	Selection      string
	PoolJSON       string
	EntriesJSON    string
	PoolVersion    string
	PortsJSON      string
	ProbeSupported bool
	ProbePrefix    string
	ProbePort      int
}

type Info struct {
	TrafficMeterNote string // user-visible precision warning, never credentials
	Title            string
	// Lang is the portal UI locale (zh-CN or en); it never affects subscription data.
	Lang     string
	Username string
	Upload   int64
	Download int64
	Total    int64 // 0 = unlimited
	Expire   *time.Time
	URL      string // the subscription URL itself

	// Extras shown on the browser info page only.
	Status         string // active / limited / expired / disabled
	Announce       string // announcement text
	SupportURL     string // support / contact link
	BotURL         string // Telegram deep link for one-tap binding
	AccountBindURL string // user-center entry for associating this personal subscription
	TelegramBound  bool
	TelegramBind   bool
	ResetNote      string // e.g. "每月 1 日重置"
	PlanName       string // the user's plan ("" = none)
	PlanNext       string // the plan the user moves to on expiry
	SpeedNote      string // per-user speed limit, e.g. "↑ 10 Mbps · ↓ 50 Mbps"
	// Portal renders the page as the signed-in user center (reset link and
	// sign-out actions instead of the bot binding button).
	Portal           bool
	PortalShopURL    string
	PortalTicketsURL string
	PortalAIURL      string
	// Feature-page URLs for the shared sidebar; empty hides the entry.
	// The overview renders through this package, so the panel fills
	// them with the same gates the section pages use — otherwise the
	// sidebar silently loses entries on /u while showing them on /u/shop.
	PortalMyNodesURL  string
	PortalForwardsURL string
	PortalSharesURL   string
	PortalGameURL     string
	PortalVPNURL      string
	PortalClientURL   string
	PortalOrders      []PortalOrder
	PortalOrdersMore  bool
	// Rename offers the signed-in user a username change (Portal pages only).
	Rename bool
	// CarrierPick offers choosing the carrier (ct / cu / cm, "" = automatic)
	// whose CDN preferred IPs the subscription uses (Portal pages only).
	CDNManage   bool
	CDNChoices  []CDNProfileChoice
	CDNRegions  []CDNRegionChoice
	CDNNetwork  string
	RegionPick  bool
	Region      string
	CarrierPick bool
	Carrier     string
	// LoginVia says how the user signed in ("Telegram", "邮箱"); MailBind
	// offers binding or changing Email (Portal pages only).
	LoginVia string
	MailBind bool
	Email    string
	// PasswordSet reports whether the user has a sign-in password
	// (User.PasswordHash), for the account page's password row.
	PasswordSet bool
	// GitHubBound / GitHubLogin describe the bound GitHub account for
	// the account page's sign-in methods card; GitHubBind says the
	// deployment has GitHub OAuth configured at all.
	GitHubBound bool
	GitHubLogin string
	GitHubBind  bool
	// PasskeyCount is how many passkeys the user has registered (any
	// RP); PasskeyBind says this face's relying party is configured,
	// so the account page may offer passkey management at all.
	PasskeyCount int
	PasskeyBind  bool
	// SSOBindings lists the user's bound SSO accounts (provider display
	// name + external login) for the account page's sign-in methods
	// card; SSOUserLogin says the deployment lets registered users use
	// SSO at all, so the card may offer binding.
	SSOBindings  []SSOBindingInfo
	SSOUserLogin bool
	// Extras are links plugins add to the user center (Portal pages only).
	Extras []ExtraLink
	// NodeQuotas lists per-node traffic packs and caps ("香港", "流量包剩余 20 GB").
	NodeQuotas []NodeQuotaLine
	// ExpireAfterDays: validity starts on first use (no Expire yet).
	ExpireAfterDays int
	// UpdateHours is how often clients should refetch (Surge's managed
	// profile interval); 0 = 12 hours.
	UpdateHours int `json:"-"`
	// StatusLine prepends Shadowrocket's "STATUS=" line to share links; it
	// shows under the subscription name instead of the raw userinfo header.
	StatusLine bool       `json:"-"`
	Daily      []DayUsage // recent daily traffic, oldest first
	Links      []PageLink // per-node share links

	// Scheme is the rule scheme for client configs (nil = minimal default).
	Scheme *Scheme `json:"-"`
}

// SSOBindingInfo is one bound SSO account as the account page shows
// it: the provider's display name and the external account's login.
type SSOBindingInfo struct {
	ProviderName string
	Login        string
}

// PortalOrder contains only the public summary of an order owned by the
// signed-in user; payment keys and provider details never enter the page.
type PortalOrder struct {
	ID, Name, Amount, Status, CreatedAt string
}

// NodeQuotaLine is one node's extra traffic on the info page.
type NodeQuotaLine struct {
	Node string
	Text string
	Bad  bool // cap reached
}

// DayUsage is one day of traffic on the info page.
type DayUsage struct {
	Day  time.Time
	Up   int64
	Down int64
}

// PageLink is one node shown on the info page.
// MediaBadge is one streaming/AI unlock verdict shown on the portal
// and subscription pages next to a node (panel media checks). Label is
// the localized status text, computed by the panel.
type MediaBadge struct {
	Short  string `json:"short"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Region string `json:"region,omitempty"`
	Label  string `json:"label"`
}

type PageLink struct {
	Key        string
	Online     string
	Network    string
	Business   string
	CheckScope string
	Name       string
	Protocol   string
	Link       string
	Region     string
	Rate       string
	State      string
	StateLabel string
	Reason     string
	CheckedAt  string
	// Media carries the egress node's streaming unlock verdicts (empty
	// when the deployment has not enabled portal display or the node
	// was never checked). MediaText is the same verdicts as plain
	// lines for the detail dialog; MediaAt is the check time (RFC3339).
	Media     []MediaBadge
	MediaText string
	MediaAt   string
}

// usage summarises the plan: used, total, left and percent.
func usage(i Info) (used, left int64, pct int) {
	used = i.Upload + i.Download
	if i.Total > 0 {
		left = max(i.Total-used, 0)
		pct = int(min(used*100/i.Total, 100))
	}
	return
}

// ExpiryLeft reads like "剩 30 天" / "已到期" / "长期有效".
func ExpiryLeft(i Info) string {
	switch {
	case i.Expire != nil:
		switch d := time.Until(*i.Expire); {
		case d >= 24*time.Hour:
			return fmt.Sprintf("剩 %d 天", int(d.Hours()/24))
		case d > 0:
			return fmt.Sprintf("剩 %d 小时", max(int(d.Hours()), 1))
		}
		return "已到期"
	case i.ExpireAfterDays > 0:
		return fmt.Sprintf("首次使用后 %d 天到期", i.ExpireAfterDays)
	}
	return "长期有效"
}

// ExpiryText reads like "2026-11-15 到期 · 剩 30 天" / "长期有效 · 无到期时间".
func ExpiryText(i Info) string {
	switch {
	case i.Expire != nil:
		return i.Expire.Local().Format("2006-01-02") + " 到期 · " + ExpiryLeft(i)
	case i.ExpireAfterDays > 0:
		return fmt.Sprintf("首次使用后 %d 天到期", i.ExpireAfterDays)
	}
	return "长期有效 · 无到期时间"
}

// StatusText is the one-line usage summary for Shadowrocket's STATUS= line:
// "已用 30 GB / 100 GB（30%）· 剩余 70 GB · 2026-10-26 到期（剩 9 天）".
func StatusText(i Info) string {
	used, left, pct := usage(i)
	parts := []string{"已用 " + HumanBytes(used) + " · 不限流量"}
	if i.Total > 0 {
		parts = []string{fmt.Sprintf("已用 %s / %s（%d%%）", HumanBytes(used), HumanBytes(i.Total), pct), "剩余 " + HumanBytes(left)}
	}
	if i.Expire != nil {
		parts = append(parts, i.Expire.Local().Format("2006-01-02")+" 到期（"+ExpiryLeft(i)+"）")
	} else {
		parts = append(parts, ExpiryLeft(i))
	}
	return strings.Join(parts, " · ")
}

// InfoNodes returns pseudo nodes that carry the plan, remaining traffic and
// expiry in their names (for clients that do not read subscription-userinfo).
func InfoNodes(i Info) []Node {
	used, left, pct := usage(i)
	var names []string
	if i.Total > 0 {
		names = append(names, fmt.Sprintf("📦 套餐 %s · 已用 %s（%d%%）", HumanBytes(i.Total), HumanBytes(used), pct))
		r := "📊 剩余流量 " + HumanBytes(left)
		if i.ResetNote != "" {
			r += " · " + i.ResetNote
		}
		names = append(names, r)
	} else {
		names = append(names, "📦 套餐 不限流量 · 已用 "+HumanBytes(used))
	}
	names = append(names, "⏳ "+ExpiryText(i))
	if i.Announce != "" {
		a := []rune(strings.ReplaceAll(i.Announce, "\n", " "))
		if len(a) > 40 {
			a = append(a[:40], '…')
		}
		names = append(names, "📢 "+strings.Join(strings.Fields(string(a)), " "))
	}
	out := make([]Node, 0, len(names))
	for k, n := range names {
		out = append(out, Node{Name: n, Protocol: "shadowsocks", Server: "127.0.0.1", Port: 1 + k, Method: "aes-128-gcm", Password: "info", Source: "info"})
	}
	return out
}

// InfoSuffix is appended to node names when info nodes are disabled but
// usage should still be visible (3x-ui "show info" style): " | 剩 70 GB · 30 天".
func InfoSuffix(i Info) string {
	var parts []string
	if i.Total > 0 {
		_, left, _ := usage(i)
		parts = append(parts, "剩 "+HumanBytes(left))
	}
	if i.Expire != nil {
		parts = append(parts, fmt.Sprintf("%d 天", max(int(time.Until(*i.Expire).Hours()/24), 0)))
	}
	if len(parts) == 0 {
		return ""
	}
	return " | " + strings.Join(parts, " · ")
}

// Renderer turns nodes into one client format.
type Renderer interface {
	Format() string
	ContentType() string
	// Render produces the body. tpl is the format's rule template ("" = default).
	Render(nodes []Node, info Info, tpl string) ([]byte, error)
}

var renderers = map[string]Renderer{}

// Register adds a renderer.
func Register(r Renderer) { renderers[r.Format()] = r }

// Get returns a renderer by format name.
func Get(format string) (Renderer, bool) {
	r, ok := renderers[format]
	return r, ok
}

// Formats lists registered formats.
func Formats() []string {
	var out []string
	for k := range renderers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// DetectFormat picks a format from ?format= or the User-Agent. "html" means a
// browser and should get the info page. A Mozilla UA alone is not proof of a
// browser: some clients fetch subscriptions under a browser UA (Netch sends
// a Chrome/Edge string) but with a non-browser Accept header, and handing
// them the info page leaves them with zero nodes. Only a navigation-style
// Accept (text/html) earns the page.
func DetectFormat(query, ua, accept string) string {
	if query != "" {
		return strings.ToLower(query)
	}
	u := strings.ToLower(ua)
	switch {
	case containsAny(u, "clash", "mihomo", "stash", "flclash", "verge"):
		return "clash"
	case containsAny(u, "sing-box", "singbox", "sfa", "sfi", "sfm", "sft", "hiddify"):
		return "singbox"
	case strings.Contains(u, "surge"):
		return "surge"
	case strings.Contains(u, "loon"):
		return "loon"
	case strings.Contains(u, "quantumult"):
		return "quanx"
	case containsAny(u, "v2ray", "shadowrocket", "nekobox", "nekoray", "streisand", "karing"):
		return "links"
	case strings.HasPrefix(u, "mozilla/") && strings.Contains(strings.ToLower(accept), "text/html"):
		return "html"
	}
	return "links"
}

// ReadsProfileHeaders reports whether the client behind a User-Agent shows
// the subscription name and usage from the response headers
// (profile-title, subscription-userinfo) or, for Shadowrocket, from the
// REMARKS= / STATUS= lines. Others (v2rayN / v2rayNG, NekoBox, the official
// sing-box apps, Surge's managed profiles, unknown clients) only show
// nodes, so the "auto" info mode gives them info nodes instead.
func ReadsProfileHeaders(ua string) bool {
	u := strings.ToLower(ua)
	return containsAny(u, "clash", "mihomo", "stash", "flclash", "verge", "hiddify", "happ", "karing",
		"streisand", "shadowrocket", "loon", "quantumult", "v2box")
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// UserInfoHeader builds the subscription-userinfo header value.
func UserInfoHeader(i Info) string {
	s := fmt.Sprintf("upload=%d; download=%d; total=%d", i.Upload, i.Download, i.Total)
	if i.Expire != nil {
		s += fmt.Sprintf("; expire=%d", i.Expire.Unix())
	}
	return s
}

// NameVars fills a node-name template such as "{flag} {node} {protocol}".
func NameVars(tpl string, vars map[string]string) string {
	out := tpl
	for k, v := range vars {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	return strings.Join(strings.Fields(out), " ")
}

// Flag converts an ISO 3166 alpha-2 code into its emoji flag.
func Flag(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		return ""
	}
	return string(rune(0x1F1E6+int(code[0]-'A'))) + string(rune(0x1F1E6+int(code[1]-'A')))
}

// ProtocolLabel is the display name used in node names.
func ProtocolLabel(n Node) string {
	switch n.Protocol {
	case model.ProtoVLESS:
		if n.TLS.Type == model.SecReality {
			return "REALITY"
		}
		if n.Transport.Type != "" && n.Transport.Type != model.TransTCP {
			return "VLESS-" + strings.ToUpper(string(n.Transport.Type))
		}
		return "VLESS"
	case model.ProtoVMess:
		return "VMess"
	case model.ProtoTrojan:
		return "Trojan"
	case model.ProtoShadowsocks:
		return "SS"
	case model.ProtoHysteria2:
		return "Hy2"
	case model.ProtoTUIC:
		return "TUIC"
	case model.ProtoSnell:
		return "Snell"
	case model.ProtoAnyTLS:
		return "AnyTLS"
	case model.ProtoNaive:
		return "Naive"
	}
	return strings.ToUpper(string(n.Protocol))
}

// Dedupe makes node names unique (clients key proxies by name).
func Dedupe(nodes []Node) []Node {
	used := map[string]bool{}
	for _, n := range nodes {
		used[n.Name] = true
	}
	taken := map[string]bool{} // names already given out
	count := map[string]int{}
	out := make([]Node, len(nodes))
	for i, n := range nodes {
		if taken[n.Name] {
			// Pick a suffix no other node has or will keep.
			base := n.Name
			for c := count[base] + 2; ; c++ {
				cand := fmt.Sprintf("%s %d", base, c)
				if !used[cand] && !taken[cand] {
					n.Name, count[base] = cand, c-1
					break
				}
			}
		}
		taken[n.Name] = true
		out[i] = n
	}
	return out
}
