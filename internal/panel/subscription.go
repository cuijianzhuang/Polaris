package panel

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/panel/cdnkit"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

//go:embed assets/install.sh
var installSh string

func shareLink(n sub.Node) string { return sub.ShareLink(n) }

// subscription serves /sub/{token}, choosing the renderer from ?format= or UA.
func (s *Server) subscription(c *gin.Context) {
	if !s.subEnabled() {
		c.String(http.StatusNotFound, "404 page not found")
		return
	}
	if !s.subLimit.Allow(clientIP(c.Request)) {
		c.String(http.StatusTooManyRequests, "too many requests")
		return
	}
	tok := c.Param("token")
	if len(tok) < 16 {
		s.noteSubEnum(clientIP(c.Request))
		c.String(http.StatusNotFound, "404 page not found")
		return
	}
	var u store.User
	if err := s.st.DB.First(&u, "sub_token = ? AND is_service = ?", tok, false).Error; err == nil {
		s.serveUserSubscription(c, &u, nil)
		return
	}
	// Dual-path resolution (design share-subscriptions §5): a share token
	// resolves to its owning user plus the share; everything else about
	// the request — grants, limits, device checks — stays the owner's,
	// while the rendered credentials are the share's own. Missing,
	// disabled and revoked shares are indistinguishable from a bad token.
	var sh store.ShareSubscription
	if err := s.st.DB.First(&sh, "token = ? AND enabled = ?", tok, true).Error; err != nil {
		s.noteSubEnum(clientIP(c.Request))
		c.String(http.StatusNotFound, "404 page not found")
		return
	}
	if err := s.st.DB.First(&u, "id = ? AND is_service = ?", sh.UserID, false).Error; err != nil {
		c.String(http.StatusNotFound, "404 page not found")
		return
	}
	s.serveUserSubscription(c, &u, &sh)
}

// serveUserSubscription renders /sub for a main user (sh == nil) or for
// one of their shares (sh != nil, rendered with the share's credentials).
func (s *Server) serveUserSubscription(c *gin.Context, u *store.User, sh *store.ShareSubscription) {
	deviceOK := s.checkDevice(u, c.Request)
	title := s.st.GetSetting("site_title", "Polaris")
	token, renderUser := u.SubToken, u
	info := sub.Info{Title: title, Username: u.Username, Upload: u.UsedUp, Download: u.UsedDown, Total: u.TrafficLimit,
		Expire: u.ExpireAt, URL: s.subURL(u.SubToken)}
	if sh != nil {
		// Batch 1 info header: the share's own usage and limit once it has
		// one, the earlier of the two expiries (D5); full per-share header
		// semantics land with metering in batch 2.
		shadow := shadowUser(u, sh)
		renderUser = &shadow
		token = sh.Token
		info.Upload, info.Download = sh.UsedUp, sh.UsedDown
		if sh.TrafficLimit > 0 {
			info.Total = sh.TrafficLimit
		}
		info.Expire = shareExpiry(u, sh)
		info.URL = s.subURL(sh.Token)
		s.touchShareUsed(sh)
	}
	info.URL = cdnkit.ExplicitSelectionURL(info.URL, c.Request.URL.Query())
	var nodes []sub.Node
	served := s.servedUser(u) && (sh == nil || shareServed(sh, time.Now().UTC()))
	if served && deviceOK {
		var err error
		if nodes, err = s.subNodesFor(renderUser, s.subCarrier(c.Request, u), s.subRegion(c.Request, u)); err != nil {
			serverError(c, err)
			return
		}
		if s.st.GetSetting("sub_apply_ops_users", "false") == "true" {
			if out, err := sub.ApplyChain(nodes, s.globalOperators()); err == nil {
				nodes = out
			}
		}
		// View groups bound to the user's plan run after the global chain.
		// Any failure keeps the unprocessed nodes, like the global chain.
		if out, err := s.applyPlanViewGroups(u, nodes); err == nil {
			nodes = out
		} else {
			s.log.Warn("view group pipeline failed, serving unprocessed nodes", "err", err)
		}
	}
	if len(nodes) == 0 && c.Query("raw") != "1" && sub.DetectFormat(c.Query("format"), c.GetHeader("User-Agent"), c.GetHeader("Accept")) != "html" {
		// Tell the user why instead of handing clients an empty list.
		reason := s.emptyReason(u)
		if sh != nil && s.servedUser(u) && !shareServed(sh, time.Now().UTC()) {
			reason = shareEmptyReason(sh)
		}
		if !deviceOK {
			reason = fmt.Sprintf("设备数已达上限（%d 台），请在面板移除旧设备", u.DeviceLimit)
		}
		nodes = []sub.Node{reasonNode(reason)}
	}
	s.serveNodes(c, nodes, info, nil, s.converterFor(nil), s.renderOptsFor(nil), "/sub/"+token, renderUser)
}

// shareEmptyReason explains, in the placeholder node, why a share that
// resolved serves no nodes.
func shareEmptyReason(sh *store.ShareSubscription) string {
	switch {
	case sh.Expired(time.Now().UTC()):
		return "这份分享已到期，请联系分享者续期"
	case sh.Capped():
		return "这份分享的流量已用完"
	default:
		return "这份分享已停用"
	}
}

// subNodes expands every authorised inbound × endpoint into client nodes.
// CDN preferred IPs follow the user's chosen carrier, if any.
func (s *Server) subNodes(u *store.User) ([]sub.Node, error) {
	carrier := ""
	if u != nil {
		carrier = u.CDNCarrier
	}
	return s.subNodesFor(u, carrier, u.CDNRegion)
}

// subNodesFor is subNodes with the carrier whose CDN preferred IPs to use
// ("" = the profile's merged list).
func (s *Server) subNodesFor(u *store.User, carrier string, regions ...string) ([]sub.Node, error) {
	region := u.CDNRegion
	if len(regions) > 0 {
		region = regions[0]
	}
	return s.subNodesForTrace(u, carrier, region, nil)
}

func (s *Server) subNodesForTrace(u *store.User, carrier, region string, trace map[string][]sub.Node) ([]sub.Node, error) {
	audience := cdnkit.Audience{Region: region, Personal: u.CDNPreferred.V, Pools: u.CDNPool.V}
	var ins []store.Inbound
	err := s.st.DB.Table("inbounds").Select("DISTINCT inbounds.*").
		Joins("JOIN ("+store.GrantsSQL+") grants ON grants.inbound_id = inbounds.id").
		Where("grants.user_id = ? AND inbounds.enabled = ? AND inbounds.service_only = ?", u.ID, true, false).
		Order("inbounds.node_id, inbounds.port").Find(&ins).Error
	if err != nil {
		return nil, err
	}
	// Per-node quotas: no node past its cap; out of account quota, only the
	// nodes with a traffic pack left.
	capped, pack := s.nodeAccess(u.ID)
	kept := ins[:0]
	for _, in := range ins {
		if in.Protocol.V.Type == model.ProtoSnell && in.Protocol.V.SnellAuth == "psk" && in.Protocol.V.SnellUserID != u.ID {
			continue
		}
		if !capped[in.NodeID] && (u.Status == "active" || pack[in.NodeID]) {
			kept = append(kept, in)
		}
	}
	ins = kept
	nodes := map[string]*store.Node{}
	var ns []store.Node
	s.st.DB.Where("revoked = ?", false).Order("sort_order, name").Find(&ns)
	order := map[string]int{}
	for i := range ns {
		nodes[ns[i].ID] = &ns[i]
		order[ns[i].ID] = i
	}
	var chains []store.Chain
	s.st.DB.Find(&chains)
	nodeIDs := make([]string, 0, len(ins))
	seenNodeIDs := map[string]bool{}
	for _, in := range ins {
		if seenNodeIDs[in.NodeID] {
			continue
		}
		seenNodeIDs[in.NodeID] = true
		nodeIDs = append(nodeIDs, in.NodeID)
	}
	masters, allInbounds := s.fallbackMastersFor(nodeIDs)
	pre := s.buildSubPrefetch(ins, allInbounds)
	var xrayCores []store.Core
	s.st.DB.Where("node_id IN ? AND type = ?", nodeIDs, model.CoreXray).Find(&xrayCores)
	xrayVer := map[string]string{}
	for _, c := range xrayCores {
		xrayVer[c.NodeID] = orDefault(c.RunningVersion, c.Version)
	}
	nameTpl := s.st.GetSetting("sub_name_template", "{flag} {node} {protocol}")
	showRate := s.st.GetSetting("sub_show_rate", "true") == "true"
	var prates map[string]float64
	if u != nil {
		prates = s.planRates()[u.PlanID]
	}
	var out []sub.Node
	// Inbounds whose landing core auto-accepts PROXY protocol are relay-only
	// in effect: a direct client handshake would be parsed as a PROXY header
	// and rejected, so no direct/CDN entry of theirs may be published.
	autoProxy := s.autoProxyLandingIDs()
	for _, in := range ins {
		node, ok := nodes[in.NodeID]
		if !ok {
			continue
		}
		m := s.toModelInbound(&in)
		if master := masters[in.ID]; master != nil {
			// Fallback child: reachable only through the master's port and TLS.
			mm := s.toModelInbound(master)
			m.Port, m.Security = mm.Port, mm.Security
		}
		base := s.clientNode(&m, node, u)
		base.PanelLine = node.Line
		base.PanelTag = in.Tag
		base.TrafficRate = node.TrafficRate
		if rate := prates[node.ID]; rate > 0 {
			base.TrafficRate = rate
		}
		if base.TrafficRate <= 0 {
			base.TrafficRate = 1
		}
		base.Region, base.Source = node.Flag, "panel"
		if in.Core == model.CoreXray && base.TLS.Type == model.SecReality && core.VersionAtLeast(xrayVer[node.ID], model.XrayPQRealityVersion) {
			base.PQRealityOnly = true
		}
		vars := map[string]string{"flag": sub.Flag(node.Flag), "region": node.Region, "node": node.Name,
			"protocol": sub.ProtocolLabel(base), "tag": in.Tag, "kind": "", "rate": "", "line": node.Line}
		if showRate {
			rate := node.TrafficRate
			if r := prates[node.ID]; r > 0 {
				rate = r
			}
			vars["rate"] = rateLabel(rate)
		}
		eps := pre.endpoints[in.ID]
		// Old protocol chains reused a listener without creating an endpoint.
		// Publish the explicit chain entry (or an in-memory equivalent for old
		// records), never a misleading direct/CDN alias of the same path.
		var proxyEntries []store.Endpoint
		proxyBound := false
		for _, ch := range chains {
			if ch.Mode != "proxy" || len(ch.Hops.V) < 2 || ch.Hops.V[0].InboundID != in.ID || ch.Hops.V[0].NodeID != in.NodeID {
				continue
			}
			proxyBound = true
			if ch.Disabled {
				continue
			}
			ep := store.Endpoint{Kind: "relay", RelayChainID: ch.ID, InboundID: in.ID}
			for _, saved := range eps {
				if saved.Kind == "relay" && saved.RelayChainID == ch.ID {
					ep = saved
					break
				}
			}
			if ep.ID == "" && in.RelayOnly {
				// The explicit entry was withdrawn. Only old chains that still
				// have implicit direct publication need the compatibility path.
				continue
			}
			proxyEntries = append(proxyEntries, ep)
		}
		if proxyBound {
			eps = proxyEntries
		}
		relayOnly := in.RelayOnly || autoProxy[in.ID]
		if len(eps) == 0 && !relayOnly && !proxyBound {
			eps = []store.Endpoint{{Kind: "direct"}}
		}
		for _, ep := range eps {
			if relayOnly && ep.Kind != "relay" {
				continue
			}
			expanded := s.expandEndpoint(base, ep, vars, nameTpl, nodes, chains, &m, &in, pre, carrier, audience)
			for i := range expanded {
				expanded[i].PanelEndpointID, expanded[i].PanelChainID, expanded[i].PanelKind = ep.ID, ep.RelayChainID, ep.Kind
				if ep.RelayChainID != "" {
					for _, ch := range chains {
						if ch.ID == ep.RelayChainID {
							expanded[i].PanelChainName = ch.Name
							break
						}
					}
				}
			}
			if trace != nil {
				trace[ep.ID] = append(trace[ep.ID], expanded...)
			}
			out = append(out, expanded...)
		}
	}
	return sub.Dedupe(out), nil
}

// rateLabel shows a node's traffic multiplier in node names ("×2"); empty
// at the normal rate.
func rateLabel(rate float64) string {
	if rate <= 0 || rate == 1 {
		return ""
	}
	return "×" + strconv.FormatFloat(rate, 'f', -1, 64)
}

// clientNode builds the client view of an inbound for a user (direct entry).
func (s *Server) clientNode(m *model.Inbound, node *store.Node, u *store.User) sub.Node {
	um := u.ToModel()
	n := sub.Node{Server: nodeHost(node), Port: m.Port, Protocol: m.Protocol.Type, UUID: u.UUID, Password: u.Password,
		PanelNodeID: node.ID, PanelInboundID: m.ID,
		Username: u.ID, Flow: m.Protocol.Flow, VisionUDP443: m.Protocol.VisionUDP443, Transport: m.Transport,
		UpMbps: m.Protocol.UpMbps, DownMbps: m.Protocol.DownMbps, Obfs: m.Protocol.Obfs, ObfsPassword: m.Protocol.ObfsPassword,
		CongestionControl: m.Protocol.CongestionControl}
	if m.Protocol.Obfs == "" {
		n.ObfsPassword = "" // the server has obfs off
	}
	if m.Protocol.Type == model.ProtoSnell {
		n.SnellPSK, n.SnellUserKey = m.Protocol.ServerKey, um.Password
		if m.SnellDedicated() {
			n.SnellSinglePSK = true
			n.SnellPSK = m.SnellClientPSK(um)
			n.SnellUserKey = ""
		}
		n.SnellVersion = 4
		if m.Protocol.SnellVersion == 6 {
			n.SnellVersion = 6
		}
		n.SnellMode, n.SnellObfs = m.Protocol.SnellMode, m.Protocol.SnellObfs
	}
	n.Encryption = m.Protocol.Encryption
	if m.Protocol.Type == model.ProtoShadowsocks {
		n.Method = m.Protocol.Method
		n.Password = ssClientPassword(m, &um)
	}
	switch m.Security.Type {
	case model.SecTLS:
		n.TLS = model.ClientTLS{Type: model.SecTLS, ServerName: orDefault(m.Security.ServerName, node.Domain), ALPN: m.Security.ALPN,
			Fingerprint: m.Security.Fingerprint, Insecure: s.tlsInsecure(m.Security.CertificateID), ECHConfigList: m.Security.ECHConfigList}
	case model.SecReality:
		n.TLS = model.ClientTLS{Type: model.SecReality, ServerName: first(m.Security.RealityServerNames),
			PublicKey: m.Security.RealityPublicKey, ShortID: first(m.Security.RealityShortIDs), Fingerprint: orDefault(m.Security.Fingerprint, "chrome"),
			SpiderX: m.Security.RealitySpiderX, Mldsa65Verify: m.Security.RealityMldsa65Verify}
	}
	return n
}

func (s *Server) expandEndpoint(base sub.Node, ep store.Endpoint, vars map[string]string, nameTpl string,
	nodes map[string]*store.Node, chains []store.Chain, m *model.Inbound, src *store.Inbound, pre *subPrefetch, carrier string, audience ...cdnkit.Audience) []sub.Node {
	name := func(kind string) string {
		v := map[string]string{}
		for k, x := range vars {
			v[k] = x
		}
		v["kind"] = kind
		n := sub.NameVars(nameTpl, v)
		if kind != "" && !strings.Contains(nameTpl, "{kind}") {
			n += " " + kind
		}
		if r := v["rate"]; r != "" && !strings.Contains(nameTpl, "{rate}") {
			n += " " + r
		}
		if l := v["line"]; l != "" && !strings.Contains(nameTpl, "{line}") {
			n += " " + l
		}
		if ep.Remark != "" {
			n += " " + ep.Remark
		}
		return n
	}
	apply := func(n sub.Node) sub.Node {
		if ep.Address != "" {
			n.Server = ep.Address
		}
		if ep.Port > 0 {
			n.Port = ep.Port
		}
		if ep.SNI != "" {
			n.TLS.ServerName = ep.SNI
		}
		if ep.Host != "" {
			n.Transport.Host = ep.Host
		}
		if ep.Path != "" {
			n.Transport.Path = ep.Path
		}
		return n
	}
	switch ep.Kind {
	case "cdn":
		var p store.CDNProfile
		if pre != nil {
			var ok bool
			p, ok = pre.profiles[ep.CDNProfileID]
			if !ok || !m.CDNCapable() {
				return nil
			}
		} else if err := s.st.DB.First(&p, "id = ?", ep.CDNProfileID).Error; err != nil || !m.CDNCapable() {
			return nil
		}
		if cdnkit.Tunnel(&p) && cdnkit.TunnelProblem(m, &p, ep.Port) != "" {
			return nil
		}
		// The entry's own Host (one per node sharing the profile) is the
		// hostname clients use for the address, SNI and Host alike.
		host := orDefault(ep.Host, p.OriginDomain)
		n := base
		n.Server = host
		var fronted bool
		if pre != nil {
			_, fronted = pre.frontByID(m.ID)
		} else {
			_, fronted = s.frontFor(m.ID)
		}
		n.Port = cdnkit.NodePort(&p, m.Port, fronted && p.CaddyFronting)
		if p.Provider == "cloudflare" && !cdnkit.Tunnel(&p) && ep.Port == 0 && !(fronted && p.CaddyFronting) && m.Port != cdnkit.OriginPort(&p, n.Port) {
			return nil
		}
		if cdnkit.Scheme(&p) == "http" {
			n.TLS = model.ClientTLS{Type: model.SecNone}
		} else {
			if n.TLS.Type == model.SecNone || n.TLS.Type == "" {
				n.TLS = model.ClientTLS{Type: model.SecTLS}
			}
			n.TLS.ServerName = host
			n.TLS.Insecure = false
		}
		n.Transport.Host = host
		n = apply(n)
		// Diagnostics are scoped to this entry, including its actual port and
		// security. They must not trigger the all-unreachable fail-open path.
		var keep func(string) bool
		excluded := false
		if len(p.AddressChecks.V) > 0 || len(p.AddressFailures.V) > 0 || (len(audience) > 0 && len(audience[0].Pools[p.ID].EndpointChecks) > 0) {
			var row store.Inbound
			if src != nil {
				row = *src
			} else if err := s.st.DB.First(&row, "id = ?", m.ID).Error; err != nil {
				return nil
			}
			revision := cdnkit.HealthRevision(row, &p)
			var target cdnkit.Target
			if pre != nil {
				target = pre.cdnTarget(&ep, m, &p)
			} else {
				target = s.cdnTargetFor(&ep, m, &p)
			}
			keep = func(address string) bool {
				target.Server = address
				if cdnkit.AddressFailureAt(&p, ep.ID, target, m.Transport.Type, revision) != nil || (len(audience) > 0 && personalCDNFailure(audience[0].Pools[p.ID], ep.ID, target, m.Transport.Type, revision) != nil) {
					excluded = true
					return false
				}
				return true
			}
		}
		// An entry with its own address uses it, not the preferred IPs.
		if !p.ExpandPerIP || ep.Address != "" {
			personalAllowed := len(audience) == 0 || personalCDNAllowed(audience[0].Pools[p.ID], n.Server, n.Port)
			if !personalAllowed || len(cdnkit.UsableIPsAt(&p, []string{n.Server}, n.Port)) == 0 || (keep != nil && !keep(n.Server)) {
				return nil
			}
			n.Name = name("CDN")
			return []sub.Node{n}
		}
		var ips []string
		if pre != nil {
			ips = pre.selectedCDNIPs(&p, n.Port, carrier, keep, audience...)
		} else {
			ips = s.selectedCDNIPsWhere(&p, n.Port, carrier, keep, audience...)
		}
		if len(ips) == 0 {
			if excluded {
				return nil
			}
			personalAllowed := len(audience) == 0 || personalCDNAllowed(audience[0].Pools[p.ID], n.Server, n.Port)
			if !personalAllowed || len(cdnkit.UsableIPsAt(&p, []string{n.Server}, n.Port)) == 0 || (keep != nil && !keep(n.Server)) {
				return nil
			}
			n.Name = name("CDN")
			return []sub.Node{n}
		}
		var out []sub.Node
		for i, ip := range ips {
			x := n
			x.Server = ip
			x.Name = name(fmt.Sprintf("CDN-%d", i+1))
			out = append(out, x)
		}
		return out
	case "relay":
		for _, ch := range chains {
			if ch.Disabled || ch.ID != ep.RelayChainID || len(ch.Hops.V) < 2 {
				continue
			}
			if ch.Mode == "proxy" {
				if ch.Hops.V[0].InboundID != m.ID || ch.Hops.V[0].NodeID != m.NodeID {
					continue
				}
				v := map[string]string{}
				for k, x := range vars {
					v[k] = x
				}
				v["node"] = ch.Name
				// Preserve the entry's TLS/Caddy handling and user credentials.
				direct := ep
				direct.Kind = "direct"
				return s.expandEndpoint(base, direct, v, nameTpl, nodes, nil, m, src, pre, carrier, audience...)
			}
			if ch.Mode != "l4" || ch.Hops.V[len(ch.Hops.V)-1].InboundID != m.ID || ch.Hops.V[len(ch.Hops.V)-1].NodeID != m.NodeID {
				continue
			}
			entry, ok := nodes[ch.Hops.V[0].NodeID]
			if !ok {
				return nil
			}
			n := base
			// Direct clients default to verifying the dialled landing host.
			// L4 relays change only the dial address, not the TLS identity.
			if n.TLS.Type == model.SecTLS && n.TLS.ServerName == "" {
				n.TLS.ServerName = base.Server
			}
			n.Server, n.Port = nodeHost(entry), ch.Hops.V[0].Port
			n.PanelNodeID = entry.ID
			n = apply(n)
			v := map[string]string{}
			for k, x := range vars {
				v[k] = x
			}
			v["node"] = entry.Name + " → " + vars["node"]
			v["flag"] = sub.Flag(entry.Flag)
			n.Name = sub.NameVars(nameTpl, v)
			if l := v["line"]; l != "" && !strings.Contains(nameTpl, "{line}") {
				n.Name += " " + l
			}
			if ch.Managed && ep.ShareName != "" {
				n.Name = ep.ShareName
			}
			return []sub.Node{n}
		}
		return nil
	default:
		n := base
		var fi frontInfo
		var ok bool
		if pre != nil {
			fi, ok = pre.frontByID(m.ID)
		} else {
			fi, ok = s.frontFor(m.ID)
		}
		if ok {
			// Fronted inbounds are only reachable through Caddy's public port.
			n.Port = fi.Port
			n.TLS.ServerName = fi.Domain
			n.Transport.Host = fi.Domain
		}
		n = apply(n)
		n.Name = name("")
		return []sub.Node{n}
	}
}

// installScript serves the agent installer.
func (s *Server) installScript(c *gin.Context) {
	// The Host header ends up inside a shell script: only allow host[:port].
	if s.cfg.PublicURL == "" && !validHost.MatchString(c.Request.Host) {
		c.String(http.StatusBadRequest, "invalid Host header; set POLARIS_PUBLIC_URL")
		return
	}
	c.Data(http.StatusOK, "text/x-shellscript; charset=utf-8", []byte(s.renderInstallScript(c.Request, "")))
}

var joinTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{12,64}$`)

// joinScript serves install.sh with a one-time token baked in (GET /j/:token).
// Unknown or expired tokens get a script that explains instead of installing.
func (s *Server) joinScript(c *gin.Context) {
	tok := c.Param("token")
	fail := func(msg string) {
		c.Data(http.StatusNotFound, "text/x-shellscript; charset=utf-8", []byte("#!/usr/bin/env bash\necho '✗ "+msg+"' >&2\nexit 1\n"))
	}
	if !s.subLimit.Allow(clientIP(c.Request)) {
		fail("请求过于频繁，请稍后再试")
		return
	}
	var n store.Node
	if !joinTokenRe.MatchString(tok) || s.st.DB.First(&n, "token_hash = ?", hashToken(tok)).Error != nil ||
		n.TokenExpires == nil || time.Now().After(*n.TokenExpires) {
		fail("安装链接无效或已过期（24 小时有效、只能使用一次），请在面板「节点」中重新生成")
		return
	}
	if s.cfg.PublicURL == "" && !validHost.MatchString(c.Request.Host) {
		fail("invalid Host header; set POLARIS_PUBLIC_URL")
		return
	}
	c.Data(http.StatusOK, "text/x-shellscript; charset=utf-8", []byte(s.renderInstallScript(c.Request, tok)))
}

func (s *Server) renderInstallScript(r *http.Request, tok string) string {
	return strings.NewReplacer("__PANEL_HTTP__", s.requestBase(r), "__PANEL_VERSION__", Version, "__PANEL_TOKEN__", tok,
		"__PANEL_AGENT__", s.agentURLFor(r), "__PANEL_CA__", s.ca.Fingerprint(),
		"__SHA_AMD64__", s.agentSHA("amd64"), "__SHA_ARM64__", s.agentSHA("arm64"),
		"__AGENT_ASSET__", "polaris-agent-"+editionAsset()+"linux").Replace(installSh)
}

var validHost = regexp.MustCompile(`^(\[[0-9a-fA-F:.]+\]|[A-Za-z0-9.-]+)(:[0-9]{1,5})?$`)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

type shaEntry struct {
	mod  time.Time
	size int64
	sum  string
}

var agentSHACache sync.Map // path -> shaEntry

// agentSHA returns the SHA-256 of a locally served agent binary ("" if absent).
func (s *Server) agentSHA(arch string) string {
	p := filepath.Join(s.cfg.DataDir, "downloads", "polaris-agent-linux-"+arch)
	fi, err := os.Stat(p)
	if err != nil {
		return ""
	}
	if v, ok := agentSHACache.Load(p); ok {
		if e := v.(shaEntry); e.mod.Equal(fi.ModTime()) && e.size == fi.Size() {
			return e.sum
		}
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	sum := hex.EncodeToString(h.Sum(nil))
	agentSHACache.Store(p, shaEntry{fi.ModTime(), fi.Size(), sum})
	return sum
}
