package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"

	"golang.org/x/net/proxy"
	"regexp"
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/miekg/dns"
)

// Streaming/AI unlock checks (design docs/design/media-unlock-check.md).
// The agent probes each service from its own direct egress, per address
// family, and classifies the verdict the way the community
// RegionRestrictionCheck script does. Endpoints are package variables so
// tests can point them at stub servers.

var (
	mediaNetflixTitleURL = "https://www.netflix.com/title/81280792"
	mediaNetflixHomeURL  = "https://www.netflix.com/"
	mediaDisneyURL       = "https://www.disneyplus.com/"
	mediaYouTubeURL      = "https://www.youtube.com/premium"
	mediaTikTokURL       = "https://www.tiktok.com/"
	mediaOpenAIURL       = "https://api.openai.com/v1/models"
	mediaChatGPTTraceURL = "https://chatgpt.com/cdn-cgi/trace"
	mediaBilibiliZoneURL = "https://api.bilibili.com/x/web-interface/zone"
	mediaMaxURL          = "https://www.max.com/"
)

const mediaUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var (
	mediaCountryCodeRe = regexp.MustCompile(`"countryCode"\s*:\s*"([A-Z]{2})"`)
	mediaYouTubeGLRe   = regexp.MustCompile(`"GL"\s*:\s*"([A-Z]{2})"`)
	mediaTraceLocRe    = regexp.MustCompile(`(?m)^loc=([A-Z]{2})$`)
	mediaLocalePathRe  = regexp.MustCompile(`/[a-z]{2}-([a-z]{2})(/|$)`)
)

// mediaClient builds an HTTP client pinned to one address family, the
// same trick probeIP uses: the dialer resolves and dials over tcp4 or
// tcp6 only, so the request leaves through that family's egress.
func mediaClient(network string, followRedirects bool) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	c := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},
			TLSHandshakeTimeout: 5 * time.Second,
		},
	}
	if !followRedirects {
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return c
}

type mediaResponse struct {
	Status   int
	Body     string
	FinalURL string
	Cookies  []*http.Cookie
}

// mediaGet performs one GET with an 8s cap (design D7). A transport
// error is returned as err; any HTTP response is a result.
func mediaGet(ctx context.Context, client *http.Client, url string) (mediaResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return mediaResponse{}, err
	}
	req.Header.Set("User-Agent", mediaUA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		return mediaResponse{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	out := mediaResponse{Status: resp.StatusCode, Body: string(b), Cookies: resp.Cookies()}
	if resp.Request != nil && resp.Request.URL != nil {
		out.FinalURL = resp.Request.URL.String()
	}
	return out, nil
}

func mediaUnreachable(err error) model.MediaServiceResult {
	return model.MediaServiceResult{Status: model.MediaStatusUnreachable, Detail: mediaErrSummary(err)}
}

func mediaErrSummary(err error) string {
	s := err.Error()
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

func mediaCheckNetflix(ctx context.Context, client *http.Client) model.MediaServiceResult {
	r, err := mediaGet(ctx, client, mediaNetflixTitleURL)
	if err != nil {
		return mediaUnreachable(err)
	}
	region := ""
	if m := mediaCountryCodeRe.FindStringSubmatch(r.Body); m != nil {
		region = m[1]
	}
	switch r.Status {
	case 200:
		return model.MediaServiceResult{Status: model.MediaStatusFull, Region: region}
	case 404:
		// The non-original test title is missing but the service itself
		// answered: the catalogue is limited to originals (RRC口径).
		home, herr := mediaGet(ctx, client, mediaNetflixHomeURL)
		if herr != nil {
			return mediaUnreachable(herr)
		}
		if home.Status == 200 {
			if region == "" {
				if m := mediaCountryCodeRe.FindStringSubmatch(home.Body); m != nil {
					region = m[1]
				}
			}
			return model.MediaServiceResult{Status: model.MediaStatusPartial, Region: region}
		}
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Region: region, Detail: fmt.Sprintf("home http %d", home.Status)}
	case 403:
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Region: region, Detail: "http 403"}
	default:
		return model.MediaServiceResult{Status: model.MediaStatusError, Region: region, Detail: fmt.Sprintf("http %d", r.Status)}
	}
}

func mediaCheckDisney(ctx context.Context, client *http.Client) model.MediaServiceResult {
	r, err := mediaGet(ctx, client, mediaDisneyURL)
	if err != nil {
		return mediaUnreachable(err)
	}
	region := ""
	if m := mediaCountryCodeRe.FindStringSubmatch(r.Body); m != nil {
		region = m[1]
	} else if m := mediaLocalePathRe.FindStringSubmatch(r.FinalURL); m != nil {
		region = strings.ToUpper(m[1])
	}
	lower := strings.ToLower(r.Body)
	if strings.Contains(lower, "not available in your region") || strings.Contains(lower, "not available in your country") {
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Region: region, Detail: "region notice"}
	}
	switch r.Status {
	case 200:
		return model.MediaServiceResult{Status: model.MediaStatusFull, Region: region}
	case 403:
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Region: region, Detail: "http 403"}
	default:
		return model.MediaServiceResult{Status: model.MediaStatusError, Region: region, Detail: fmt.Sprintf("http %d", r.Status)}
	}
}

func mediaCheckYouTube(ctx context.Context, client *http.Client) model.MediaServiceResult {
	r, err := mediaGet(ctx, client, mediaYouTubeURL)
	if err != nil {
		return mediaUnreachable(err)
	}
	region := ""
	if m := mediaYouTubeGLRe.FindStringSubmatch(r.Body); m != nil {
		region = m[1]
	}
	lower := strings.ToLower(r.Body)
	if strings.Contains(lower, "not available in your country") || strings.Contains(lower, "premium is not available") {
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Region: region, Detail: "region notice"}
	}
	if r.Status == 200 && strings.Contains(r.Body, "YouTube Premium") {
		return model.MediaServiceResult{Status: model.MediaStatusFull, Region: region}
	}
	if r.Status == 403 {
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Region: region, Detail: "http 403"}
	}
	return model.MediaServiceResult{Status: model.MediaStatusError, Region: region, Detail: fmt.Sprintf("http %d", r.Status)}
}

func mediaCheckTikTok(ctx context.Context, client *http.Client) model.MediaServiceResult {
	r, err := mediaGet(ctx, client, mediaTikTokURL)
	if err != nil {
		return mediaUnreachable(err)
	}
	region := ""
	for _, ck := range r.Cookies {
		if ck.Name == "store-country-code" && ck.Value != "" {
			region = strings.ToUpper(ck.Value)
		}
	}
	switch {
	case r.Status == 200 || (r.Status >= 300 && r.Status < 400):
		return model.MediaServiceResult{Status: model.MediaStatusFull, Region: region}
	case r.Status == 403:
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Region: region, Detail: "http 403"}
	default:
		return model.MediaServiceResult{Status: model.MediaStatusError, Region: region, Detail: fmt.Sprintf("http %d", r.Status)}
	}
}

func mediaCheckChatGPT(ctx context.Context, client *http.Client) model.MediaServiceResult {
	region := ""
	if tr, err := mediaGet(ctx, client, mediaChatGPTTraceURL); err == nil {
		if m := mediaTraceLocRe.FindStringSubmatch(tr.Body); m != nil {
			region = m[1]
		}
	}
	r, err := mediaGet(ctx, client, mediaOpenAIURL)
	if err != nil {
		return mediaUnreachable(err)
	}
	switch r.Status {
	case 401:
		// Reachable and answering like the real API: only the key is missing.
		return model.MediaServiceResult{Status: model.MediaStatusFull, Region: region}
	case 403:
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Region: region, Detail: "http 403"}
	default:
		return model.MediaServiceResult{Status: model.MediaStatusError, Region: region, Detail: fmt.Sprintf("http %d", r.Status)}
	}
}

// mediaCheckBilibili identifies the exit region via Bilibili's own
// zone API: exits in HK/TW/MO see the full (incl. region-locked)
// catalogue; anywhere else — mainland included — the HK/TW-only
// titles stay locked, which reads as partial.
func mediaCheckBilibili(ctx context.Context, client *http.Client) model.MediaServiceResult {
	r, err := mediaGet(ctx, client, mediaBilibiliZoneURL)
	if err != nil {
		return mediaUnreachable(err)
	}
	if r.Status != 200 {
		return model.MediaServiceResult{Status: model.MediaStatusError, Detail: fmt.Sprintf("http %d", r.Status)}
	}
	var zone struct {
		Data struct {
			CountryCode int `json:"country_code"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(r.Body), &zone) != nil || zone.Data.CountryCode == 0 {
		return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "zone parse"}
	}
	regions := map[int]string{86: "CN", 852: "HK", 886: "TW", 853: "MO", 81: "JP", 65: "SG", 1: "US", 82: "KR", 44: "GB"}
	region := regions[zone.Data.CountryCode]
	switch zone.Data.CountryCode {
	case 852, 886, 853:
		return model.MediaServiceResult{Status: model.MediaStatusFull, Region: region}
	default:
		return model.MediaServiceResult{Status: model.MediaStatusPartial, Region: region, Detail: "非港澳台出口"}
	}
}

// mediaCheckHBO probes Max (HBO): the service answers 200/redirects
// in served regions and 403 in unserved ones.
func mediaCheckHBO(ctx context.Context, client *http.Client) model.MediaServiceResult {
	r, err := mediaGet(ctx, client, mediaMaxURL)
	if err != nil {
		return mediaUnreachable(err)
	}
	switch {
	case r.Status == 200 || (r.Status >= 300 && r.Status < 400):
		return model.MediaServiceResult{Status: model.MediaStatusFull}
	case r.Status == 403:
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Detail: "http 403"}
	default:
		return model.MediaServiceResult{Status: model.MediaStatusError, Detail: fmt.Sprintf("http %d", r.Status)}
	}
}

// mediaCheckFamily runs the five checks serially over one family
// (design D7: serial per family, families may run in parallel).
func mediaCheckFamily(ctx context.Context, family string) model.MediaCheckResult {
	start := time.Now()
	network := "tcp4"
	if family == "v6" {
		network = "tcp6"
	}
	follow := mediaClient(network, true)
	noFollow := mediaClient(network, false)
	res := model.MediaCheckResult{
		Family:    family,
		Services:  make(map[string]model.MediaServiceResult, len(model.MediaServiceKeys)),
		CheckedAt: time.Now().UTC(),
	}
	res.Services["netflix"] = mediaCheckNetflix(ctx, follow)
	res.Services["disney"] = mediaCheckDisney(ctx, follow)
	res.Services["youtube"] = mediaCheckYouTube(ctx, follow)
	res.Services["tiktok"] = mediaCheckTikTok(ctx, noFollow)
	res.Services["chatgpt"] = mediaCheckChatGPT(ctx, follow)
	res.Services["bilibili"] = mediaCheckBilibili(ctx, follow)
	res.Services["hbo"] = mediaCheckHBO(ctx, noFollow)
	if family == "v6" {
		res.ExitIP = probeIP(ctx, "tcp6", defaultIPv6Echo)
	} else {
		res.ExitIP = probeIP(ctx, "tcp4", defaultIPv4Echo)
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

// mediaCheckCommand implements the media-check-v1 agent command. Args:
// families = "v4,v6" (default both). Output: JSON []MediaCheckResult.
func mediaCheckCommand(ctx context.Context, args map[string]string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, model.MediaCheckTimeout-5*time.Second)
	defer cancel()
	families := []string{"v4", "v6"}
	if f := strings.TrimSpace(args["families"]); f != "" {
		families = families[:0]
		for _, p := range strings.Split(f, ",") {
			if p = strings.TrimSpace(p); p == "v4" || p == "v6" {
				families = append(families, p)
			}
		}
		if len(families) == 0 {
			return "", fmt.Errorf("no valid families in %q", f)
		}
	}
	results := make([]model.MediaCheckResult, 0, len(families))
	for _, fam := range families {
		results = append(results, mediaCheckFamily(ctx, fam))
	}
	// Admin-registered custom services have no built-in checker:
	// probe their configured URL generically on the v4 pass.
	if raw := strings.TrimSpace(args["probes"]); raw != "" {
		var probes map[string]string
		if json.Unmarshal([]byte(raw), &probes) == nil {
			for i := range results {
				if results[i].Family != "v4" {
					continue
				}
				keys := make([]string, 0, len(probes))
				for k := range probes {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if probes[k] == "" {
						continue
					}
					follow := mediaClient("tcp4", true)
					results[i].Services[k] = mediaCheckGeneric(ctx, follow, probes[k])
				}
			}
		}
	}
	if raw := strings.TrimSpace(args["via"]); raw != "" {
		var targets []model.MediaViaTarget
		if json.Unmarshal([]byte(raw), &targets) == nil && len(targets) > 0 {
			byFamily := map[string][]model.MediaViaTarget{}
			for _, t := range targets {
				fam := t.Family
				if fam == "" {
					fam = "v4"
				}
				byFamily[fam] = append(byFamily[fam], t)
			}
			for i := range results {
				if ts := byFamily[results[i].Family]; len(ts) > 0 {
					results[i].Via, results[i].ViaExitIP = mediaCheckVia(ctx, ts)
				}
			}
		}
	}
	b, err := json.Marshal(results)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// --- via-unlock checks (design dns-unlock F1) ---

// viaProbeHosts are the DNS probe names per service for the resolver
// leg of a via check (the steering resolver must answer these with
// the backend's own egress IP).
var viaProbeHosts = map[string]string{
	"netflix":  "www.netflix.com",
	"disney":   "www.disneyplus.com",
	"youtube":  "www.youtube.com",
	"tiktok":   "www.tiktok.com",
	"chatgpt":  "chatgpt.com",
	"bilibili": "www.bilibili.com",
	"hbo":      "www.max.com",
}

// mediaCheckGeneric probes an arbitrary service URL: any 2xx/3xx
// means the platform answered from this egress; 403/451 mean the
// region is refused; other statuses are partial; transport errors
// are unreachable. Used for admin-registered custom services.
func mediaCheckGeneric(ctx context.Context, client *http.Client, rawURL string) model.MediaServiceResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "检测地址不合法"}
	}
	req.Header.Set("User-Agent", mediaUA)
	resp, err := client.Do(req)
	if err != nil {
		return model.MediaServiceResult{Status: model.MediaStatusUnreachable, Detail: "连接失败"}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	code := resp.StatusCode
	switch {
	case code >= 200 && code < 400:
		return model.MediaServiceResult{Status: model.MediaStatusFull, Detail: fmt.Sprintf("通用探活 HTTP %d", code)}
	case code == 403 || code == 451:
		return model.MediaServiceResult{Status: model.MediaStatusBlocked, Detail: fmt.Sprintf("通用探活 HTTP %d（被拒绝）", code)}
	default:
		return model.MediaServiceResult{Status: model.MediaStatusPartial, Detail: fmt.Sprintf("通用探活 HTTP %d", code)}
	}
}

// viaClient builds an HTTP client whose every connection is pinned to
// the backend's egress address on 443 — the SNI (from the URL host)
// is what the backend's egress routes on, exactly like a real
// consumer's traffic.
// proxyClient builds an HTTP client whose connections go through
// the backend's SOCKS5 unlock proxy (appendix 5 via path).
func proxyClient(t model.MediaViaTarget, followRedirects bool) *http.Client {
	var auth *proxy.Auth
	if t.ProxyUser != "" {
		auth = &proxy.Auth{User: t.ProxyUser, Password: t.ProxyPass}
	}
	dialer, err := proxy.SOCKS5("tcp", net.JoinHostPort(t.ProxyHost, strconv.Itoa(t.ProxyPort)), auth, &net.Dialer{Timeout: 5 * time.Second})
	if err != nil {
		return nil
	}
	c := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialer.Dial(network, addr)
		},
		TLSHandshakeTimeout: 5 * time.Second,
	}}
	if !followRedirects {
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }
	}
	return c
}

// mediaCheckViaGeneric runs the generic probe for a custom service
// through the unlock path (proxy mode directly; DNS mode after the
// resolver leg proves the steering works for the probe host).
func mediaCheckViaGeneric(ctx context.Context, t model.MediaViaTarget) (model.MediaServiceResult, string) {
	u, err := url.Parse(t.ProbeURL)
	if err != nil || u.Host == "" {
		return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "检测地址不合法"}, ""
	}
	if t.Mode == "proxy" {
		follow := proxyClient(t, true)
		if follow == nil {
			return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "解锁代理拨号器构建失败"}, ""
		}
		return mediaCheckGeneric(ctx, follow, t.ProbeURL), t.ProxyHost
	}
	answers, err := viaResolve(ctx, t.DNS, u.Hostname(), false)
	if err != nil || len(answers) == 0 {
		return model.MediaServiceResult{Status: model.MediaStatusUnreachable, Detail: "解锁 DNS 无应答"}, ""
	}
	exitIP := answers[0]
	if t.ExpectIP != "" {
		found := false
		for _, a := range answers {
			if a == t.ExpectIP {
				found = true
				exitIP = a
			}
		}
		if !found {
			return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "解锁 DNS 未返回后端 IP"}, exitIP
		}
	}
	return mediaCheckGeneric(ctx, viaClient(t.Host, true), t.ProbeURL), exitIP
}

func mediaCheckViaProxy(ctx context.Context, t model.MediaViaTarget) (model.MediaServiceResult, string) {
	if t.ProxyHost == "" || t.ProxyPort <= 0 {
		return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "解锁代理参数不完整"}, ""
	}
	follow := proxyClient(t, true)
	noFollow := proxyClient(t, false)
	if follow == nil || noFollow == nil {
		return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "解锁代理拨号器构建失败"}, ""
	}
	res, _ := mediaCheckWithClients(ctx, t.Service, follow, noFollow, "")
	if res.Status == model.MediaStatusUnreachable {
		res.Detail = "经解锁代理不可达"
	}
	return res, t.ProxyHost
}

func viaClient(backendHost string, followRedirects bool) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	target := net.JoinHostPort(backendHost, "443")
	network := "tcp4"
	if ip := net.ParseIP(backendHost); ip != nil && ip.To4() == nil {
		network = "tcp6"
	}
	c := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, target)
			},
			TLSHandshakeTimeout: 5 * time.Second,
		},
	}
	if !followRedirects {
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return c
}

// viaDNSExchange is the resolver transport for via checks; a package
// variable so tests can stub it (some sandboxes drop UDP replies).
var viaDNSExchange = func(ctx context.Context, server string, m *dns.Msg) (*dns.Msg, error) {
	c := &dns.Client{Net: "udp", Timeout: 5 * time.Second}
	r, _, err := c.ExchangeContext(ctx, m, server)
	return r, err
}

// viaResolve queries the backend's steering resolver for the probe
// host and returns the A answers.
func viaResolve(ctx context.Context, server, host string, v6 bool) ([]string, error) {
	m := new(dns.Msg)
	qtype := dns.TypeA
	if v6 {
		qtype = dns.TypeAAAA
	}
	m.SetQuestion(dns.Fqdn(host), qtype)
	r, err := viaDNSExchange(ctx, server, m)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, rr := range r.Answer {
		switch a := rr.(type) {
		case *dns.A:
			out = append(out, a.A.String())
		case *dns.AAAA:
			out = append(out, a.AAAA.String())
		}
	}
	return out, nil
}

// mediaCheckViaOne runs one service's checker through its unlock
// backend: resolver leg first (the backend resolver must answer the
// probe host, with the expected egress IP when known), then the
// service probe pinned through the backend's SNI egress.
func mediaCheckViaOne(ctx context.Context, t model.MediaViaTarget) (model.MediaServiceResult, string) {
	if t.ProbeURL != "" {
		return mediaCheckViaGeneric(ctx, t)
	}
	if t.Mode == "proxy" {
		return mediaCheckViaProxy(ctx, t)
	}
	host := viaProbeHosts[t.Service]
	if host == "" || t.Host == "" || t.DNS == "" {
		return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "解锁路径参数不完整"}, ""
	}
	answers, err := viaResolve(ctx, t.DNS, host, t.Family == "v6")
	if err != nil {
		return model.MediaServiceResult{Status: model.MediaStatusUnreachable, Detail: "解锁 DNS 无应答"}, ""
	}
	if len(answers) == 0 {
		return model.MediaServiceResult{Status: model.MediaStatusUnreachable, Detail: "解锁 DNS 未返回后端 IP"}, ""
	}
	exitIP := answers[0]
	if t.ExpectIP != "" {
		found := false
		for _, a := range answers {
			if a == t.ExpectIP {
				found = true
				exitIP = a
			}
		}
		if !found {
			return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "解锁 DNS 应答与后端出口不符"}, exitIP
		}
	}
	follow := viaClient(t.Host, true)
	noFollow := viaClient(t.Host, false)
	return mediaCheckWithClients(ctx, t.Service, follow, noFollow, exitIP)
}

// mediaCheckWithClients runs one service's checker over prepared
// HTTP clients (shared by the DNS-egress and proxy via paths).
func mediaCheckWithClients(ctx context.Context, service string, follow, noFollow *http.Client, exitIP string) (model.MediaServiceResult, string) {
	switch service {
	case "netflix":
		return mediaCheckNetflix(ctx, follow), exitIP
	case "disney":
		return mediaCheckDisney(ctx, follow), exitIP
	case "youtube":
		return mediaCheckYouTube(ctx, follow), exitIP
	case "tiktok":
		return mediaCheckTikTok(ctx, noFollow), exitIP
	case "chatgpt":
		return mediaCheckChatGPT(ctx, follow), exitIP
	case "bilibili":
		return mediaCheckBilibili(ctx, follow), exitIP
	case "hbo":
		return mediaCheckHBO(ctx, noFollow), exitIP
	}
	return model.MediaServiceResult{Status: model.MediaStatusError, Detail: "未知服务"}, exitIP
}

// mediaCheckVia runs every via target serially and returns the
// per-service verdicts plus the first observed backend exit IP.
func mediaCheckVia(ctx context.Context, targets []model.MediaViaTarget) (map[string]model.MediaServiceResult, string) {
	out := make(map[string]model.MediaServiceResult, len(targets))
	exitIP := ""
	for _, t := range targets {
		res, ip := mediaCheckViaOne(ctx, t)
		out[t.Service] = res
		if exitIP == "" && ip != "" {
			exitIP = ip
		}
	}
	return out, exitIP
}
