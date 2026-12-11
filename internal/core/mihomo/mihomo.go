// Package mihomo adapts mihomo (Clash.Meta) as a server core. Inbounds become
// `listeners`, outbounds and routing become proxies / proxy-groups / rules.
// mihomo has no user API, so user changes reload the config through the
// external controller. Polaris builds expose lifetime per-user counters in
// /connections; upstream builds retain explicitly reported connection sampling.
package mihomo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/pki"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

func init() {
	core.Register(model.CoreMihomo, func(o core.Options) core.CoreAdapter { return New(o) })
}

// Adapter implements core.CoreAdapter for mihomo.
type Adapter struct {
	opt    core.Options
	proc   *core.Process
	secret string

	mu      sync.Mutex
	last    *model.NodeSpec
	userIDs map[string]string   // TUIC reports the authenticated UUID, not its panel ID
	conns   map[string][2]int64 // guarded by meter.mu
	meter   trafficMeter

	// Destination-shape aggregation (abuse E): fed from the same
	// /connections samples as traffic, drained by the agent per hour.
	destAgg  *core.DestAggregator
	destSeen map[string]struct{} // connection IDs in the previous sample, guarded by meter.mu
}

func New(o core.Options) *Adapter {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.APIListen == "" {
		o.APIListen = "127.0.0.1:10088"
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	a := &Adapter{opt: o, secret: hex.EncodeToString(b), conns: map[string][2]int64{}, userIDs: map[string]string{},
		destAgg: core.NewDestAggregator(), destSeen: map[string]struct{}{}}
	if o.BinPath != "" {
		a.proc = core.NewProcess("mihomo", o.BinPath, o.WorkDir, o.Logger, "-d", o.WorkDir, "-f", a.configPath())
		a.proc.BindToParent = o.BindToParent
	}
	return a
}

func (a *Adapter) Type() model.CoreType { return model.CoreMihomo }

func (a *Adapter) configPath() string { return filepath.Join(a.opt.WorkDir, "mihomo.yaml") }

func (a *Adapter) Capabilities(v string) model.CapSet {
	b := &model.CapBuilder{}
	b.Add([]model.Protocol{model.ProtoVLESS, model.ProtoVMess}, []model.Transport{model.TransTCP, model.TransWS, model.TransGRPC}, []model.Security{model.SecNone, model.SecTLS})
	b.Add([]model.Protocol{model.ProtoTrojan}, []model.Transport{model.TransTCP, model.TransWS, model.TransGRPC}, []model.Security{model.SecTLS})
	b.Add([]model.Protocol{model.ProtoVLESS, model.ProtoTrojan}, []model.Transport{model.TransTCP}, []model.Security{model.SecReality})
	if core.VersionAtLeast(v, "1.19.12") {
		b.Add([]model.Protocol{model.ProtoVLESS}, []model.Transport{model.TransXHTTP}, []model.Security{model.SecNone, model.SecTLS, model.SecReality})
	}
	b.Add([]model.Protocol{model.ProtoShadowsocks, model.ProtoSOCKS, model.ProtoHTTP}, []model.Transport{model.TransTCP}, []model.Security{model.SecNone})
	b.Add([]model.Protocol{model.ProtoHysteria2, model.ProtoTUIC}, []model.Transport{model.TransQUIC}, []model.Security{model.SecTLS})
	b.Add([]model.Protocol{model.ProtoAnyTLS}, []model.Transport{model.TransTCP}, []model.Security{model.SecTLS})
	var features []string
	if core.VersionAtLeast(v, "1.19.34") {
		// The vless listener gained decryption (VLESS encryption) and
		// ech-key by this release (verified against its source).
		features = append(features, model.FeatureVLESSEncryption, model.FeatureTLSECH)
	}
	return model.CapSet{
		Core: model.CoreMihomo, Version: v, Combos: b.Combos(), Flows: []string{"xtls-rprx-vision"}, Features: features,
		Outbounds: []model.OutboundType{model.OutDirect, model.OutBlock, model.OutSOCKS, model.OutHTTP, model.OutShadowsocks,
			model.OutVLESS, model.OutVMess, model.OutTrojan, model.OutHysteria2, model.OutWireGuard, model.OutURLTest, model.OutSelector, model.OutBalancer},
		Balancers: []string{model.LBLeastPing, model.LBRoundRobin, model.LBFallback, model.LBRandom},
	}
}

// Render produces the mihomo YAML.
func (a *Adapter) Render(spec *model.NodeSpec) ([]byte, error) {
	cfg := map[string]any{
		"mode": "rule", "log-level": "warning", "allow-lan": true, "ipv6": true,
		"external-controller": a.opt.APIListen, "secret": a.secret,
		"profile": map[string]any{"store-selected": false},
	}
	var listeners []any
	ins := spec.InboundsFor(model.CoreMihomo)
	for _, in := range ins {
		l, err := renderListener(in)
		if err != nil {
			return nil, fmt.Errorf("inbound %s: %w", in.Tag, err)
		}
		listeners = append(listeners, l)
	}
	proxies, groups, err := renderOutbounds(spec.Outbounds)
	if err != nil {
		return nil, err
	}
	lim := core.PlanLimits(a.opt.Limit, spec, ins)
	var limRules []string
	if lim != nil {
		// Limited users detour through the agent's limiter and come back
		// here as "<id>#lim", where every other rule applies.
		var us []any
		for _, u := range lim.Users {
			us = append(us, map[string]any{"username": u + model.LimitAlias, "password": lim.Secret})
			tag := model.LimitOutboundPrefix + u
			proxies = append(proxies, map[string]any{"name": tag, "type": "socks5", "server": lim.LimiterHost,
				"port": lim.LimiterPort, "username": u, "password": lim.Secret, "udp": true})
			limRules = append(limRules, "IN-USER,"+u+","+tag)
		}
		listeners = append(listeners, map[string]any{"name": model.LimitInbound, "type": "socks",
			"listen": lim.ReentryHost, "port": lim.ReentryPort, "udp": true, "users": us})
	}
	cfg["listeners"] = listeners
	if len(proxies) > 0 {
		cfg["proxies"] = proxies
	}
	if len(groups) > 0 {
		cfg["proxy-groups"] = groups
	}
	resolve := false
	if d := spec.DNS; d != nil {
		dns, hosts, err := renderDNS(d)
		if err != nil {
			return nil, err
		}
		cfg["dns"] = dns
		if hosts != nil {
			cfg["hosts"] = hosts
		}
		resolve = d.DomainStrategy == "IPIfNonMatch" || d.DomainStrategy == "IPOnDemand"
	}
	cfg["rules"] = append(limRules, renderRules(core.AliasRoutes(spec), resolve)...)
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	// Retain mappings across reloads so an existing connection's final bytes
	// still belong to the same user after that user leaves the active spec.
	for _, in := range ins {
		if in.Protocol.Type == model.ProtoTUIC {
			for _, u := range in.Users {
				a.userIDs[strings.ToLower(u.UUID)] = u.ID
			}
		}
	}
	a.last = spec.Clone()
	a.mu.Unlock()
	return out, nil
}

func renderListener(in model.Inbound) (map[string]any, error) {
	l := map[string]any{"name": in.Tag, "listen": listenAddr(in.Listen), "port": in.Port}
	us := in.Users
	switch in.Protocol.Type {
	case model.ProtoVLESS:
		l["type"] = "vless"
		var users []any
		for _, u := range us {
			x := map[string]any{"username": u.ID, "uuid": u.UUID}
			if in.Protocol.Flow != "" {
				x["flow"] = in.Protocol.Flow
			}
			users = append(users, x)
		}
		l["users"] = nonNil(users)
		if in.Protocol.Decryption != "" {
			l["decryption"] = in.Protocol.Decryption
		}
	case model.ProtoVMess:
		l["type"] = "vmess"
		var users []any
		for _, u := range us {
			users = append(users, map[string]any{"username": u.ID, "uuid": u.UUID, "alterId": 0})
		}
		l["users"] = nonNil(users)
	case model.ProtoTrojan:
		l["type"] = "trojan"
		var users []any
		for _, u := range us {
			users = append(users, map[string]any{"username": u.ID, "password": u.Password})
		}
		l["users"] = nonNil(users)
	case model.ProtoAnyTLS:
		l["type"] = "anytls"
		m := map[string]string{}
		for _, u := range us {
			m[u.ID] = u.Password
		}
		l["users"] = m
	case model.ProtoHysteria2:
		l["type"] = "hysteria2"
		m := map[string]string{}
		for _, u := range us {
			m[u.ID] = u.Password
		}
		l["users"] = m
		if in.Protocol.UpMbps > 0 {
			l["up"] = in.Protocol.UpMbps
		}
		if in.Protocol.DownMbps > 0 {
			l["down"] = in.Protocol.DownMbps
		}
		if in.Protocol.Obfs != "" {
			l["obfs"], l["obfs-password"] = in.Protocol.Obfs, in.Protocol.ObfsPassword
		}
	case model.ProtoTUIC:
		l["type"] = "tuic"
		m := map[string]string{}
		for _, u := range us {
			m[u.UUID] = u.Password
		}
		l["users"] = m
		if in.Protocol.CongestionControl != "" {
			l["congestion-controller"] = in.Protocol.CongestionControl
		}
	case model.ProtoShadowsocks:
		// mihomo's shadowsocks listener is single-user: the 2022 server key
		// authenticates everyone, so per-user accounting is not possible.
		l["type"], l["cipher"], l["password"] = "shadowsocks", in.Protocol.Method, in.Protocol.ServerKey
	case model.ProtoSOCKS, model.ProtoHTTP:
		l["type"] = map[model.Protocol]string{model.ProtoSOCKS: "socks", model.ProtoHTTP: "http"}[in.Protocol.Type]
		var users []any
		for _, u := range us {
			users = append(users, map[string]any{"username": u.ID, "password": u.Password})
		}
		l["users"] = nonNil(users)
	default:
		return nil, fmt.Errorf("protocol %s not supported by mihomo", in.Protocol.Type)
	}
	switch in.Transport.Type {
	case model.TransWS:
		l["ws-path"] = orDefault(in.Transport.Path, "/")
	case model.TransGRPC:
		l["grpc-service-name"] = in.Transport.ServiceName
	case model.TransXHTTP:
		x := map[string]any{"path": orDefault(in.Transport.Path, "/")}
		if in.Transport.Host != "" {
			x["host"] = in.Transport.Host
		}
		if in.Transport.Mode != "" {
			x["mode"] = in.Transport.Mode
		}
		l["xhttp-config"] = x
	}
	switch in.Security.Type {
	case model.SecTLS:
		if in.Security.CertPEM == "" {
			return nil, fmt.Errorf("tls requires a certificate")
		}
		l["certificate"], l["private-key"] = in.Security.CertPEM, in.Security.KeyPEM
		if in.Security.ECHServerKeys != "" {
			keyPEM, err := pki.ECHKeysPEM(in.Security.ECHServerKeys)
			if err != nil {
				return nil, err
			}
			l["ech-key"] = keyPEM
		}
	case model.SecReality:
		l["reality-config"] = map[string]any{"dest": in.Security.RealityDest, "private-key": in.Security.RealityPrivateKey,
			"short-id": in.Security.RealityShortIDs, "server-names": in.Security.RealityServerNames}
	}
	if err := core.MergeExtra(l, in.Extra); err != nil {
		return nil, err
	}
	return l, nil
}

func listenAddr(s string) string {
	if s == "" || s == "::" {
		return "0.0.0.0"
	}
	return s
}

// renderOutbounds reuses the subscription renderer's Clash proxy mapping.
func renderOutbounds(obs []model.Outbound) ([]any, []any, error) {
	var proxies, groups []any
	used := map[string]bool{}
	hasFallback := false
	for _, o := range obs {
		used[o.Tag] = true
		set, err := o.ParseSettings()
		if err != nil {
			return nil, nil, err
		}
		hasFallback = hasFallback || set.Fallback != ""
	}
	if hasFallback {
		if err := model.ValidateOutboundGraph(obs); err != nil {
			return nil, nil, err
		}
	}
	for _, o := range obs {
		s, err := o.ParseSettings()
		if err != nil {
			return nil, nil, fmt.Errorf("outbound %s: %w", o.Tag, err)
		}
		switch o.Type {
		case model.OutDirect:
			groups = append(groups, map[string]any{"name": o.Tag, "type": "select", "proxies": []string{"DIRECT"}})
			continue
		case model.OutBlock:
			groups = append(groups, map[string]any{"name": o.Tag, "type": "select", "proxies": []string{"REJECT"}})
			continue
		case model.OutURLTest, model.OutSelector, model.OutBalancer:
			g := map[string]any{"name": o.Tag, "proxies": mapTags(s.Members), "url": orDefault(s.TestURL, "https://www.gstatic.com/generate_204"), "interval": 300}
			strategy := s.Strategy
			switch o.Type {
			case model.OutURLTest:
				strategy = model.LBLeastPing
			case model.OutSelector:
				strategy = "select"
			}
			switch strategy {
			case "select":
				g["type"] = "select"
			case model.LBFallback:
				g["type"] = "fallback"
			case model.LBRoundRobin:
				g["type"], g["strategy"] = "load-balance", "round-robin"
			case model.LBRandom:
				g["type"], g["strategy"] = "load-balance", "consistent-hashing"
			default:
				g["type"] = "url-test"
				if s.Tolerance > 0 {
					g["tolerance"] = s.Tolerance
				}
			}
			if s.Interval != "" {
				interval, err := time.ParseDuration(s.Interval)
				if err != nil || interval < time.Second {
					return nil, nil, fmt.Errorf("outbound %s: invalid probe interval", o.Tag)
				}
				g["interval"] = int(math.Ceil(interval.Seconds()))
			}
			if s.Fallback != "" {
				if s.Fallback == "block" {
					return nil, nil, fmt.Errorf("outbound %s: mihomo cannot health-check a block fallback", o.Tag)
				}
				inner := "polaris-primary-" + o.Tag
				for used[inner] {
					inner += "-"
				}
				used[inner] = true
				g["name"] = inner
				g["lazy"] = false
				groups = append(groups, g)
				g = map[string]any{"name": o.Tag, "type": "fallback", "proxies": []string{inner, mapTag(s.Fallback)}, "url": g["url"], "interval": g["interval"], "lazy": false}
			}
			groups = append(groups, g)
			continue
		case model.OutWireGuard:
			p := map[string]any{"name": o.Tag, "type": "wireguard", "server": s.Server, "port": s.Port, "private-key": s.PrivateKey,
				"public-key": s.PeerPublicKey, "udp": true}
			for _, a := range s.LocalAddress {
				if strings.Contains(a, ":") {
					p["ipv6"] = strings.SplitN(a, "/", 2)[0]
				} else {
					p["ip"] = strings.SplitN(a, "/", 2)[0]
				}
			}
			if s.PreSharedKey != "" {
				p["pre-shared-key"] = s.PreSharedKey
			}
			if len(s.Reserved) > 0 {
				p["reserved"] = s.Reserved
			}
			if o.Detour != "" {
				p["dialer-proxy"] = mapTag(o.Detour)
			}
			proxies = append(proxies, p)
			continue
		}
		n := sub.Node{Name: o.Tag, Server: s.Server, Port: s.Port, UUID: s.UUID, Password: s.Password, Username: s.Username,
			Method: s.Method, Flow: s.Flow, UpMbps: s.UpMbps, DownMbps: s.DownMbps, ObfsPassword: s.ObfsPassword}
		switch o.Type {
		case model.OutSOCKS:
			n.Protocol = model.ProtoSOCKS
		case model.OutHTTP:
			n.Protocol = model.ProtoHTTP
		case model.OutShadowsocks:
			n.Protocol = model.ProtoShadowsocks
		case model.OutVLESS:
			n.Protocol = model.ProtoVLESS
		case model.OutVMess:
			n.Protocol = model.ProtoVMess
		case model.OutTrojan:
			n.Protocol = model.ProtoTrojan
		case model.OutHysteria2:
			n.Protocol = model.ProtoHysteria2
		default:
			return nil, nil, fmt.Errorf("outbound %s: type %s not supported by mihomo", o.Tag, o.Type)
		}
		if s.Transport != nil {
			n.Transport = *s.Transport
		}
		if s.Security != nil {
			n.TLS = *s.Security
		}
		p := sub.ClashProxy(n)
		if p == nil {
			return nil, nil, fmt.Errorf("outbound %s cannot be expressed in mihomo", o.Tag)
		}
		if o.Detour != "" {
			p["dialer-proxy"] = mapTag(o.Detour)
		}
		proxies = append(proxies, p)
	}
	return proxies, groups, nil
}

func mapTag(t string) string {
	switch t {
	case "direct":
		return "DIRECT"
	case "block":
		return "REJECT"
	}
	return t
}

func mapTags(ts []string) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = mapTag(t)
	}
	return out
}

// renderRules converts rules to mihomo syntax; several values of one kind are
// ORed, several kinds are ANDed. Unless resolve is set, IP rules don't look
// up domain destinations (no-resolve).
func renderRules(rules []model.RouteRule, resolve bool) []string {
	noResolve := ",no-resolve"
	if resolve {
		noResolve = ""
	}
	rs := append([]model.RouteRule(nil), rules...)
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Priority < rs[j].Priority })
	var out []string
	final := "DIRECT"
	for _, r := range rs {
		m := r.Match
		var groups [][]string
		add := func(kind string, vals []string, suffix string) {
			if len(vals) == 0 {
				return
			}
			var g []string
			for _, v := range vals {
				g = append(g, kind+","+v+suffix)
			}
			groups = append(groups, g)
		}
		add("IN-NAME", m.Inbound, "")
		add("IN-USER", m.Users, "")
		add("DOMAIN", m.Domain, "")
		add("DOMAIN-SUFFIX", m.DomainSuffix, "")
		add("DOMAIN-KEYWORD", m.DomainKeyword, "")
		add("GEOSITE", m.Geosite, "")
		var geoip []string
		for _, g := range m.GeoIP {
			if g == "private" {
				geoip = append(geoip, "LAN")
			} else {
				geoip = append(geoip, strings.ToUpper(g))
			}
		}
		add("GEOIP", geoip, noResolve)
		add("IP-CIDR", m.IPCIDR, noResolve)
		add("DST-PORT", m.Port, "")
		if m.Network != "" {
			add("NETWORK", strings.Split(m.Network, ","), "")
		}
		target := mapTag(r.Outbound)
		switch {
		case len(groups) == 0:
			if len(m.UserGroups) == 0 {
				final = target
			}
		case len(groups) == 1:
			for _, c := range groups[0] {
				out = append(out, c+","+target)
			}
		default:
			var parts []string
			for _, g := range groups {
				if len(g) == 1 {
					parts = append(parts, "("+g[0]+")")
				} else {
					var or []string
					for _, c := range g {
						or = append(or, "("+c+")")
					}
					parts = append(parts, "(OR,("+strings.Join(or, ",")+"))")
				}
			}
			out = append(out, "AND,("+strings.Join(parts, ",")+"),"+target)
		}
	}
	return append(out, "MATCH,"+final)
}

// Validate runs `mihomo -t`.
func (a *Adapter) Validate(cfg []byte) error {
	if a.opt.BinPath == "" {
		return fmt.Errorf("mihomo binary not configured")
	}
	f, err := core.WriteTemp(a.opt.WorkDir, "mihomo-check-*.yaml", cfg)
	if err != nil {
		return err
	}
	defer os.Remove(f)
	return core.RunCheck(a.opt.BinPath, "-t", "-d", filepath.Dir(f), "-f", f)
}

func (a *Adapter) Start(ctx context.Context) error {
	if a.proc == nil {
		return fmt.Errorf("mihomo binary not configured")
	}
	if err := a.proc.Start(ctx); err != nil {
		return err
	}
	a.startMeter()
	return nil
}

func (a *Adapter) Stop(ctx context.Context) error {
	a.stopMeter()
	if a.proc == nil {
		return nil
	}
	return a.proc.Stop(ctx)
}

func (a *Adapter) api(ctx context.Context, method, path string, body any, out any) error {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+a.opt.APIListen+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("mihomo api %s %s: %s", method, path, resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// Reload reapplies the config file through the controller, restarting when
// the controller is unreachable (or its secret changed with the new file).
func (a *Adapter) Reload(ctx context.Context) error {
	if a.proc == nil {
		return fmt.Errorf("mihomo binary not configured")
	}
	if !a.proc.Running() {
		return a.Start(ctx)
	}
	if err := a.api(ctx, http.MethodPut, "/configs?force=true", map[string]string{"path": a.configPath()}, nil); err != nil {
		if e := a.proc.Restart(ctx); e != nil {
			return e
		}
		a.startMeter()
		return nil
	}
	return nil
}

func (a *Adapter) AddUsers(context.Context, string, []model.User) error { return core.ErrNotSupported }
func (a *Adapter) RemoveUsers(context.Context, string, []string) error  { return core.ErrNotSupported }

type connection struct {
	ID       string `json:"id"`
	Upload   int64  `json:"upload"`
	Download int64  `json:"download"`
	Metadata struct {
		InboundUser string `json:"inboundUser"`
		InboundName string `json:"inboundName"`
		SourceIP    string `json:"sourceIP"`
		// Destination fields feed shape aggregation only; they are
		// hashed into the on-node dedup set and never reported.
		Network       string `json:"network"`
		DestinationIP string `json:"destinationIP"`
		Host          string `json:"host"`
	} `json:"metadata"`
}

func (a *Adapter) connections(ctx context.Context) ([]connection, error) {
	resp, err := a.connectionSnapshot(ctx)
	return resp.Connections, err
}

type userTotals struct {
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
}

type connectionSnapshot struct {
	Connections []connection `json:"connections"`
	UserTraffic *struct {
		Version int                   `json:"version"`
		Epoch   string                `json:"epoch"`
		Users   map[string]userTotals `json:"users"`
	} `json:"polarisUserTraffic"`
}

func (a *Adapter) connectionSnapshot(ctx context.Context) (connectionSnapshot, error) {
	var resp connectionSnapshot
	err := a.api(ctx, http.MethodGet, "/connections", nil, &resp)
	return resp, err
}

// CollectTraffic drains observations exactly once into the agent's durable
// queue. Successful earlier samples remain deliverable during an API outage.
func (a *Adapter) CollectTraffic(ctx context.Context) ([]model.TrafficDelta, error) {
	err := a.sampleTraffic(ctx)
	a.meter.mu.Lock()
	defer a.meter.mu.Unlock()
	out := make([]model.TrafficDelta, 0, len(a.meter.pending))
	for id, v := range a.meter.pending {
		if v[0] > 0 || v[1] > 0 {
			out = append(out, model.TrafficDelta{UserID: id, Up: v[0], Down: v[1]})
		}
	}
	a.meter.pending = map[string][2]int64{}
	if len(out) > 0 {
		return out, nil
	}
	return out, err
}

func (a *Adapter) OnlineIPs(ctx context.Context) (map[string][]string, error) {
	conns, err := a.connections(ctx)
	if err != nil {
		return nil, err
	}
	set := map[string]map[string]bool{}
	for _, c := range conns {
		if u := a.userIdentity(c.Metadata.InboundUser); u != "" && c.Metadata.SourceIP != "" {
			if set[u] == nil {
				set[u] = map[string]bool{}
			}
			set[u][c.Metadata.SourceIP] = true
		}
	}
	out := map[string][]string{}
	for u, ips := range set {
		for ip := range ips {
			out[u] = append(out[u], ip)
		}
	}
	return out, nil
}

func (a *Adapter) userIdentity(wire string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if id := a.userIDs[strings.ToLower(wire)]; id != "" {
		return id
	}
	return wire
}

func (a *Adapter) Health(context.Context) model.CoreStatus {
	st := model.CoreStatus{Type: model.CoreMihomo, Version: a.opt.Version}
	if a.proc != nil {
		st.Running, st.PID, st.StartedAt = a.proc.Running(), a.proc.PID(), a.proc.StartedAt()
		if err := a.proc.LastError(); err != nil && !st.Running {
			st.Error = err.Error()
		}
	}
	a.mu.Lock()
	if a.last != nil {
		st.Inbounds = len(a.last.InboundsFor(model.CoreMihomo))
	}
	a.mu.Unlock()
	return st
}

// Logs returns recent process output.
func (a *Adapter) Logs(n int) []string {
	if a.proc == nil {
		return nil
	}
	return a.proc.Logs(n)
}

func nonNil(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
