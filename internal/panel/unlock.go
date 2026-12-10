package panel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// Self-hosted DNS unlock (design docs/design/dns-unlock.md): a backend
// node serves an SNI egress + steering resolver; consumer nodes get a
// per-domain DNS server injected into their spec pointing at it.

// unlockDomains returns the effective unlock domain list: the built-in
// per-service set plus the admin's custom additions.
func (s *Server) unlockDomains() []string {
	extras := s.unlockCustomDomains()
	seen := map[string]bool{}
	var out []string
	for _, svc := range append(s.unlockServiceKeys(), "custom") {
		for _, d := range s.unlockDomainsFor(svc, extras) {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (s *Server) unlockCustomDomains() []string {
	raw := s.st.GetSetting("unlock_custom_domains", "")
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == ',' || r == ' '
	})
}

// unlockRoutesOf computes a node's effective per-service steering:
// the legacy single backend covers every service, per-service routes
// overlay it ("" = that service explicitly unsteered).
func unlockRoutesOf(row *store.NodeUnlock) map[string]string {
	out := map[string]string{}
	if row == nil {
		return out
	}
	keys := append(append([]string{}, model.UnlockServiceKeys...), "custom")
	if row.ConsumerOf != "" {
		for _, k := range keys {
			out[k] = row.ConsumerOf
		}
	}
	for k, v := range row.ConsumerRoutes.V {
		if v == "" {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

// unlockBackendHealthy reports whether a backend can serve now: its
// unlock role is enabled and its node is online (live hub connection
// or the persisted online status).
func (s *Server) unlockBackendHealthy(backendID string) bool {
	row := s.nodeUnlockRow(backendID)
	if row == nil || !row.BackendEnabled || row.Disabled {
		return false
	}
	// A fresh agent-reported listener health outranks connectivity:
	// an online node whose resolver/egress failed to bind cannot
	// carry unlock traffic.
	if row.Health != "" && time.Since(row.HealthAt) < unlockHealthFresh {
		var h model.UnlockHealth
		if json.Unmarshal([]byte(row.Health), &h) == nil {
			return h.Serving()
		}
	}
	if s.hub != nil && s.hub.Online(backendID) {
		return true
	}
	var n store.Node
	if err := s.st.DB.Select("status").First(&n, "id = ?", backendID).Error; err != nil {
		return false
	}
	return n.Status == "online"
}

// unlockFailoverBackend picks the failover target for a consumer: the
// first healthy enabled backend (node id order), or "" when none.
func (s *Server) unlockFailoverBackend(consumerID string) string {
	return s.unlockFailoverBackendFor(consumerID, "dns")
}

func (s *Server) unlockFailoverBackendFor(consumerID, mode string) string {
	var rows []store.NodeUnlock
	s.st.DB.Where("backend_enabled = ?", true).Order("node_id").Find(&rows)
	for _, r := range rows {
		if r.NodeID == consumerID {
			continue
		}
		if s.unlockBackendHealthyFor(r.NodeID, mode) {
			return r.NodeID
		}
	}
	return ""
}

// effectiveUnlockRoutes applies failover (design addendum F2) to the
// configured routes: an unhealthy primary is replaced by the first
// healthy backend; with none healthy the service is dropped (falls
// back to direct resolution). The second result marks failed-over
// services.
// unlockHealthFresh bounds how long a listener-health report counts.
const unlockHealthFresh = 20 * time.Minute

// pollUnlockHealth refreshes listener health for every enabled
// backend whose agent supports unlock-status-v1. Runs on the media
// schedule's leader loop.
func (s *Server) pollUnlockHealth() {
	if !s.unlockEnabled() {
		return
	}
	var rows []store.NodeUnlock
	if err := s.st.DB.Where("backend_enabled = ?", true).Find(&rows).Error; err != nil {
		return
	}
	for _, row := range rows {
		if row.Disabled {
			continue
		}
		var n store.Node
		if err := s.st.DB.Select("agent_features").First(&n, "id = ?", row.NodeID).Error; err != nil {
			continue
		}
		if !contains(n.AgentFeatures.V, model.UnlockStatusFeature) {
			continue
		}
		if s.hub == nil || !s.hub.Online(row.NodeID) {
			continue
		}
		ctx, cancel := context.WithTimeout(s.ctxBG(), 10*time.Second)
		res, err := s.hub.Command(ctx, row.NodeID, model.UnlockStatusFeature, nil, 8*time.Second)
		cancel()
		if err != nil || !res.Ok || res.Output == "" {
			continue
		}
		var h model.UnlockHealth
		if json.Unmarshal([]byte(res.Output), &h) != nil {
			continue
		}
		_ = s.st.DB.Model(&store.NodeUnlock{}).Where("node_id = ?", row.NodeID).
			Updates(map[string]any{"health": res.Output, "health_at": time.Now()}).Error
		var traf struct {
			TrafUp   int64               `json:"trafUp"`
			TrafDown int64               `json:"trafDown"`
			Sources  map[string][2]int64 `json:"sources"`
		}
		if json.Unmarshal([]byte(res.Output), &traf) == nil && len(traf.Sources) > 0 {
			s.foldUnlockTraffic(row.NodeID, unlockTrafSnap{Up: traf.TrafUp, Down: traf.TrafDown, Sources: traf.Sources})
		}
	}
}

// unlockBackendHealthyFor judges health for one transport: a fresh
// health report's Proxy bit decides proxy-mode services, Serving()
// decides DNS-mode ones.
func (s *Server) unlockBackendHealthyFor(backendID, mode string) bool {
	if mode != "proxy" {
		return s.unlockBackendHealthy(backendID)
	}
	row := s.nodeUnlockRow(backendID)
	if row == nil || !row.BackendEnabled || row.Disabled {
		return false
	}
	if row.Health != "" && time.Since(row.HealthAt) < unlockHealthFresh {
		var h model.UnlockHealth
		if json.Unmarshal([]byte(row.Health), &h) == nil {
			return h.Proxy
		}
	}
	return s.unlockBackendHealthy(backendID)
}

func (s *Server) effectiveUnlockRoutes(row *store.NodeUnlock) (map[string]string, map[string]bool) {
	if row != nil && row.Disabled {
		return map[string]string{}, map[string]bool{}
	}
	configured := unlockRoutesOf(row)
	out := map[string]string{}
	failedOver := map[string]bool{}
	altByMode := map[string]string{}
	altKnown := map[string]bool{}
	for svc, primary := range configured {
		if primary == row.NodeID {
			continue
		}
		mode := unlockModeOf(row, svc)
		if s.unlockBackendHealthyFor(primary, mode) {
			out[svc] = primary
			continue
		}
		if !altKnown[mode] {
			altByMode[mode], altKnown[mode] = s.unlockFailoverBackendFor(row.NodeID, mode), true
		}
		if alt := altByMode[mode]; alt != "" {
			out[svc] = alt
			failedOver[svc] = true
		}
	}
	return out, failedOver
}

// unlockBackendsOf lists the distinct backends a row steers to.
func unlockBackendsOf(row *store.NodeUnlock) []string {
	seen := map[string]bool{}
	var out []string
	for _, b := range unlockRoutesOf(row) {
		if !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	sort.Strings(out)
	return out
}

// unlockEnabled is the master switch for the whole DNS unlock
// service (admin settings → unlock service). Default on, so existing
// roles keep working until an admin turns the service off.
func (s *Server) unlockEnabled() bool {
	return s.st.GetSetting("unlock_enabled", "true") == "true"
}

// unlockPublicEnabled is the deployment-wide gate for offering
// backends as an external (portal-user) unlock service.
func (s *Server) unlockPublicEnabled() bool {
	return s.unlockEnabled() && s.st.GetSetting("unlock_public_enabled", "false") == "true"
}

func unlockListVersion(domains []string) string {
	h := sha256.Sum256([]byte(strings.Join(domains, "\n")))
	return fmt.Sprintf("%x", h[:6])
}

// nodeKnownIPs returns the best-known source IPs of a node: its connect
// address when it is an IP, plus its latest probed egress IPs (media
// checks). Used for backend allow-lists and resolver addresses.
func (s *Server) nodeKnownIPs(nodeID string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		ip := net.ParseIP(strings.TrimSpace(v))
		if ip != nil && !seen[ip.String()] {
			seen[ip.String()] = true
			out = append(out, ip.String())
		}
	}
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", nodeID).Error; err == nil {
		host := n.Address
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		add(host)
	}
	var rows []store.NodeMediaCheck
	s.st.DB.Where("node_id = ?", nodeID).Find(&rows)
	for _, r := range rows {
		add(r.ExitIP)
	}
	sort.Strings(out)
	return out
}

// nodeUnlockRow reads a node's unlock role (nil when it has none).
func (s *Server) nodeUnlockRow(nodeID string) *store.NodeUnlock {
	var u store.NodeUnlock
	if err := s.st.DB.First(&u, "node_id = ?", nodeID).Error; err != nil {
		return nil
	}
	return &u
}

// buildUnlock assembles the backend spec for a node spec, or nil when
// the node is not an enabled backend. AllowFrom is the union of its
// consumer nodes' known IPs — the backend serves nobody else.
func (s *Server) buildUnlock(spec *model.NodeSpec) *model.UnlockBackendSpec {
	if !s.unlockEnabled() {
		return nil
	}
	row := s.nodeUnlockRow(spec.NodeID)
	if row == nil || !row.BackendEnabled || row.Disabled {
		return nil
	}
	var all []store.NodeUnlock
	s.st.DB.Find(&all)
	allow := map[string]bool{}
	for i := range all {
		// Configured consumers of this backend, plus every routed
		// consumer: any of them may fail over to this backend (F2).
		if all[i].Disabled || len(unlockRoutesOf(&all[i])) == 0 {
			continue
		}
		for _, ip := range s.nodeKnownIPs(all[i].NodeID) {
			allow[ip] = true
		}
	}
	if row.PublicService && s.unlockPublicEnabled() {
		var clients []store.UnlockClient
		s.st.DB.Where("backend_node_id = ?", spec.NodeID).Find(&clients)
		for _, cl := range clients {
			if ip := net.ParseIP(cl.IP); ip != nil {
				allow[ip.String()] = true
			}
		}
	}
	allowFrom := make([]string, 0, len(allow))
	for ip := range allow {
		allowFrom = append(allowFrom, ip)
	}
	sort.Strings(allowFrom)
	domains := s.unlockDomains()
	port := row.DNSPort
	if port <= 0 {
		port = 53
	}
	out := &model.UnlockBackendSpec{
		DNSPort:   port,
		Domains:   domains,
		AllowFrom: allowFrom,
		Version:   unlockListVersion(domains),
		HTTPSPort: row.EgressHTTPSPort,
		HTTPPort:  row.EgressHTTPPort,
	}
	// Proxy mode (appendix 5): host the SOCKS proxy only when a
	// proxy-mode consumer actually routes here and the agent can.
	if s.backendProxyWanted(spec.NodeID) && s.nodeSupportsFeature(spec.NodeID, model.UnlockProxyFeature) {
		if pp, user, pass, ok := s.backendProxyCreds(spec.NodeID); ok {
			out.ProxyPort, out.ProxyUser, out.ProxyPass = pp, user, pass
		}
	}
	return out
}

// unlockModeOf returns a consumer's transport for one service.
func unlockModeOf(row *store.NodeUnlock, svc string) string {
	if row != nil && row.ConsumerModes.V != nil && row.ConsumerModes.V[svc] == "proxy" {
		return "proxy"
	}
	return "dns"
}

func (s *Server) nodeSupportsFeature(nodeID, feature string) bool {
	var n store.Node
	if err := s.st.DB.Select("agent_features").First(&n, "id = ?", nodeID).Error; err != nil {
		return false
	}
	return contains(n.AgentFeatures.V, feature)
}

// backendProxyWanted reports whether any consumer's effective
// proxy-mode route lands on this backend.
func (s *Server) backendProxyWanted(backendID string) bool {
	var all []store.NodeUnlock
	s.st.DB.Find(&all)
	for i := range all {
		if all[i].Disabled {
			continue
		}
		eff, _ := s.effectiveUnlockRoutes(&all[i])
		for svc, b := range eff {
			if b == backendID && unlockModeOf(&all[i], svc) == "proxy" {
				return true
			}
		}
	}
	return false
}

// backendProxyCreds returns the backend's SOCKS credentials,
// generating and persisting them on first use.
func (s *Server) backendProxyCreds(backendID string) (int, string, string, bool) {
	row := s.nodeUnlockRow(backendID)
	if row == nil {
		return 0, "", "", false
	}
	if row.ProxyPort > 0 && row.ProxySecret != "" {
		return row.ProxyPort, "polaris", row.ProxySecret, true
	}
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return 0, "", "", false
	}
	secret := hex.EncodeToString(buf)
	port := 10810
	if err := s.st.DB.Model(&store.NodeUnlock{}).Where("node_id = ?", backendID).
		Updates(map[string]any{"proxy_port": port, "proxy_secret": secret}).Error; err != nil {
		return 0, "", "", false
	}
	return port, "polaris", secret, true
}

// dnsSpecWithUnlock wraps dnsSpec: a consumer node gets one extra
// per-domain DNS server per backend it steers to, covering exactly the
// domains of the services routed there (design D5, multi-region
// extension: different services may steer to different regions'
// backends). Without any steering the spec is dnsSpec's output as-is.
func (s *Server) dnsSpecWithUnlock(nodeID string) *model.DNSSpec {
	base := s.dnsSpec(nodeID)
	if !s.unlockEnabled() {
		return base
	}
	row := s.nodeUnlockRow(nodeID)
	routes, _ := s.effectiveUnlockRoutes(row)
	if len(routes) == 0 {
		return base
	}
	byBackend := map[string][]string{}
	for svc, backendID := range routes {
		if backendID == nodeID || unlockModeOf(row, svc) == "proxy" {
			continue // proxy-mode services steer via outbound rules, not DNS
		}
		byBackend[backendID] = append(byBackend[backendID], svc)
	}
	if len(byBackend) == 0 {
		return base
	}
	extras := s.unlockCustomDomains()
	backendIDs := make([]string, 0, len(byBackend))
	for id := range byBackend {
		backendIDs = append(backendIDs, id)
	}
	sort.Strings(backendIDs)
	var servers []model.DNSServer
	for _, backendID := range backendIDs {
		b := s.nodeUnlockRow(backendID)
		if b == nil || !b.BackendEnabled {
			continue
		}
		ips := s.nodeKnownIPs(backendID)
		if len(ips) == 0 {
			continue
		}
		port := b.DNSPort
		if port <= 0 {
			port = 53
		}
		var domains []string
		svcs := byBackend[backendID]
		sort.Strings(svcs)
		for _, svc := range svcs {
			for _, d := range s.unlockDomainsFor(svc, extras) {
				domains = append(domains, "domain:"+d)
			}
		}
		if len(domains) == 0 {
			continue
		}
		servers = append(servers, model.DNSServer{
			Tag:     "polaris-unlock-" + backendID,
			Address: "udp://" + net.JoinHostPort(ips[0], fmt.Sprint(port)),
			Domains: domains,
		})
	}
	if len(servers) == 0 {
		return base
	}
	if base == nil {
		// No DNS config of its own: keep core-default behaviour for
		// everything else via the system resolver as the default.
		return &model.DNSSpec{Servers: append([]model.DNSServer{{Tag: "local", Address: "local"}}, servers...)}
	}
	out := *base
	out.Servers = append(append([]model.DNSServer{}, base.Servers...), servers...)
	return &out
}

// --- admin API -----------------------------------------------------------

type unlockServiceOption struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Domains int    `json:"domains"`
}

type unlockView struct {
	NodeID          string                `json:"nodeId"`
	BackendEnabled  bool                  `json:"backendEnabled"`
	ServiceEnabled  bool                  `json:"serviceEnabled"`
	PublicService   bool                  `json:"publicService"`
	PublicEnabled   bool                  `json:"publicEnabled"`
	ClientCount     int                   `json:"clientCount"`
	DNSPort         int                   `json:"dnsPort"`
	EgressHTTPSPort int                   `json:"egressHttpsPort"`
	EgressHTTPPort  int                   `json:"egressHttpPort"`
	ConsumerOf      string                `json:"consumerOf"`
	Consumers       []unlockBackendOption `json:"consumers"`
	AgentSupported  bool                  `json:"agentSupported"`
	DomainCount     int                   `json:"domainCount"`
	ListVersion     string                `json:"listVersion"`
	Backends        []unlockBackendOption `json:"backends"`
	ConsumerRoutes  map[string]string     `json:"consumerRoutes"`
	ConsumerModes   map[string]string     `json:"consumerModes"`
	Templates       map[string][]string   `json:"templates"`
	EffectiveRoutes map[string]string     `json:"effectiveRoutes"`
	FailedOver      []string              `json:"failedOver"`
	Services        []unlockServiceOption `json:"services"`
}

type unlockBackendOption struct {
	NodeID         string `json:"nodeId"`
	Name           string `json:"name"`
	Region         string `json:"region,omitempty"`
	ProxySupported bool   `json:"proxySupported,omitempty"`
}

func (s *Server) unlockViewFor(nodeID string) unlockView {
	row := s.nodeUnlockRow(nodeID)
	extras := s.unlockCustomDomains()
	v := unlockView{NodeID: nodeID, DNSPort: 53, DomainCount: len(s.unlockDomains()), ListVersion: unlockListVersion(s.unlockDomains()),
		Consumers: []unlockBackendOption{}, Backends: []unlockBackendOption{},
		ConsumerRoutes: map[string]string{}, ConsumerModes: map[string]string{}, Templates: s.unlockRouteTemplates(), Services: []unlockServiceOption{}, PublicEnabled: s.unlockPublicEnabled(),
		EffectiveRoutes: map[string]string{}, FailedOver: []string{}, ServiceEnabled: true}
	for _, k := range append(s.unlockServiceKeys(), "custom") {
		v.Services = append(v.Services, unlockServiceOption{Key: k, Name: s.unlockServiceName(k), Domains: len(s.unlockDomainsFor(k, extras))})
	}
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", nodeID).Error; err == nil {
		feats := n.AgentFeatures.V
		v.AgentSupported = contains(feats, model.UnlockFeature)
	}
	if row != nil {
		v.BackendEnabled = row.BackendEnabled
		v.ServiceEnabled = !row.Disabled
		v.PublicService = row.PublicService
		var cc int64
		s.st.DB.Model(&store.UnlockClient{}).Where("backend_node_id = ?", nodeID).Count(&cc)
		v.ClientCount = int(cc)
		if row.DNSPort > 0 {
			v.DNSPort = row.DNSPort
		}
		v.EgressHTTPSPort = row.EgressHTTPSPort
		v.EgressHTTPPort = row.EgressHTTPPort
		v.ConsumerOf = row.ConsumerOf
		v.ConsumerRoutes = unlockRoutesOf(row)
		if row.ConsumerModes.V != nil {
			v.ConsumerModes = row.ConsumerModes.V
		}
		eff, fo := s.effectiveUnlockRoutes(row)
		v.EffectiveRoutes = eff
		for svc := range fo {
			v.FailedOver = append(v.FailedOver, svc)
		}
		sort.Strings(v.FailedOver)
	}
	var allRows []store.NodeUnlock
	s.st.DB.Find(&allRows)
	var consumers []store.NodeUnlock
	for i := range allRows {
		if contains(unlockBackendsOf(&allRows[i]), nodeID) {
			consumers = append(consumers, allRows[i])
		}
	}
	for _, cu := range consumers {
		name := cu.NodeID
		var cn store.Node
		if err := s.st.DB.First(&cn, "id = ?", cu.NodeID).Error; err == nil {
			name = cn.Name
		}
		v.Consumers = append(v.Consumers, unlockBackendOption{NodeID: cu.NodeID, Name: name})
	}
	var backends []store.NodeUnlock
	s.st.DB.Where("backend_enabled = ?", true).Find(&backends)
	for _, b := range backends {
		if b.NodeID == nodeID {
			continue
		}
		var bn store.Node
		name, region := b.NodeID, ""
		proxyOK := false
		if err := s.st.DB.First(&bn, "id = ?", b.NodeID).Error; err == nil {
			name, region = bn.Name, bn.Region
			proxyOK = contains(bn.AgentFeatures.V, model.UnlockProxyFeature)
		}
		v.Backends = append(v.Backends, unlockBackendOption{NodeID: b.NodeID, Name: name, Region: region, ProxySupported: proxyOK})
	}
	return v
}

// listUnlocks returns every node's unlock role for list badges.
func (s *Server) listUnlocks(c *gin.Context) {
	var rows []store.NodeUnlock
	s.st.DB.Find(&rows)
	nodes := make(map[string]gin.H, len(rows))
	for _, r := range rows {
		if !r.BackendEnabled && r.ConsumerOf == "" {
			continue
		}
		nodes[r.NodeID] = gin.H{"backend": r.BackendEnabled, "consumerOf": r.ConsumerOf}
	}
	c.JSON(http.StatusOK, gin.H{"nodes": nodes})
}

func (s *Server) getNodeUnlock(c *gin.Context) {
	if err := s.st.DB.First(&store.Node{}, "id = ?", c.Param("id")).Error; err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, s.unlockViewFor(c.Param("id")))
}

type unlockReq struct {
	BackendEnabled  *bool             `json:"backendEnabled"`
	PublicService   *bool             `json:"publicService"`
	ServiceEnabled  *bool             `json:"serviceEnabled"`
	DNSPort         int               `json:"dnsPort"`
	EgressHTTPSPort int               `json:"egressHttpsPort"`
	EgressHTTPPort  int               `json:"egressHttpPort"`
	ConsumerOf      *string           `json:"consumerOf"`
	ConsumerRoutes  map[string]string `json:"consumerRoutes"`
	ConsumerModes   map[string]string `json:"consumerModes"`
}

func (s *Server) putNodeUnlock(c *gin.Context) {
	nodeID := c.Param("id")
	var node store.Node
	if err := s.st.DB.First(&node, "id = ?", nodeID).Error; err != nil {
		dbError(c, err)
		return
	}
	var req unlockReq
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err)
		return
	}
	row := s.nodeUnlockRow(nodeID)
	next := store.NodeUnlock{NodeID: nodeID, DNSPort: 53}
	if row != nil {
		next = *row
	}
	if !s.unlockEnabled() && ((req.BackendEnabled != nil && *req.BackendEnabled) || (req.PublicService != nil && *req.PublicService)) {
		badRequest(c, fmt.Errorf("解锁服务总开关未开启（设置 → 解锁服务）"))
		return
	}
	oldBackend := next.BackendEnabled
	oldBackends := unlockBackendsOf(&next)
	if req.BackendEnabled != nil {
		next.BackendEnabled = *req.BackendEnabled
	}
	if req.PublicService != nil {
		next.PublicService = *req.PublicService
	}
	if req.ServiceEnabled != nil {
		next.Disabled = !*req.ServiceEnabled
	}
	if req.DNSPort != 0 {
		if req.DNSPort < 1 || req.DNSPort > 65535 {
			badRequest(c, fmt.Errorf("DNS 端口不合法"))
			return
		}
		next.DNSPort = req.DNSPort
	}
	if req.EgressHTTPSPort != 0 || req.EgressHTTPPort != 0 {
		for _, p := range []int{req.EgressHTTPSPort, req.EgressHTTPPort} {
			if p < 0 || p > 65535 {
				badRequest(c, fmt.Errorf("出口监听端口不合法"))
				return
			}
		}
		if req.EgressHTTPSPort > 0 && req.EgressHTTPSPort == req.EgressHTTPPort {
			badRequest(c, fmt.Errorf("HTTPS 与 HTTP 出口端口不能相同"))
			return
		}
		next.EgressHTTPSPort = req.EgressHTTPSPort
		next.EgressHTTPPort = req.EgressHTTPPort
	}
	if req.ConsumerRoutes != nil {
		// Per-service steering replaces the legacy single target.
		next.ConsumerOf = ""
		next.ConsumerRoutes = store.NewJSON(req.ConsumerRoutes)
	}
	if req.ConsumerModes != nil {
		for svc, mode := range req.ConsumerModes {
			if mode != "proxy" && mode != "dns" && mode != "" {
				badRequest(c, fmt.Errorf("未知解锁模式 %q", mode))
				return
			}
			if mode == "proxy" {
				target := unlockRoutesOf(&next)[svc]
				if target == "" {
					badRequest(c, fmt.Errorf("服务 %s 未选后端，不能设为代理模式", svc))
					return
				}
				var bn store.Node
				if err := s.st.DB.Select("agent_features").First(&bn, "id = ?", target).Error; err != nil || !contains(bn.AgentFeatures.V, model.UnlockProxyFeature) {
					badRequest(c, fmt.Errorf("后端 %s 的 Agent 不支持代理模式（需升级 Agent）", target))
					return
				}
			}
		}
		next.ConsumerModes = store.NewJSON(req.ConsumerModes)
	} else if req.ConsumerOf != nil {
		next.ConsumerOf = *req.ConsumerOf
		next.ConsumerRoutes = store.NewJSON(map[string]string(nil))
	}
	if next.BackendEnabled && !contains(node.AgentFeatures.V, model.UnlockFeature) {
		badRequest(c, fmt.Errorf("该节点 Agent 不支持 DNS 解锁（需升级 Agent）"))
		return
	}
	// Final proxy-mode consistency: every proxy-mode service's
	// backend must run a proxy-capable agent (covers route changes
	// made while a proxy mode was already set).
	for svc, mode := range next.ConsumerModes.V {
		if mode != "proxy" {
			continue
		}
		target := unlockRoutesOf(&next)[svc]
		var bn store.Node
		if target == "" || s.st.DB.Select("agent_features").First(&bn, "id = ?", target).Error != nil || !contains(bn.AgentFeatures.V, model.UnlockProxyFeature) {
			badRequest(c, fmt.Errorf("服务 %s 的后端不支持代理模式（需升级后端 Agent）", svc))
			return
		}
	}
	for _, target := range unlockBackendsOf(&next) {
		if target == nodeID {
			badRequest(c, fmt.Errorf("消费后端不能是节点自己"))
			return
		}
		b := s.nodeUnlockRow(target)
		if b == nil || !b.BackendEnabled {
			badRequest(c, fmt.Errorf("所选节点未启用解锁后端"))
			return
		}
	}
	if err := s.st.DB.Save(&next).Error; err != nil {
		dbError(c, err)
		return
	}
	// Re-push: this node; every old/new backend (their allow-lists
	// changed); and, when a backend was disabled, its consumers (their
	// steering target went away).
	s.MarkDirty("unlock role updated", nodeID)
	for _, b := range oldBackends {
		s.MarkDirty("unlock consumer left", b)
	}
	for _, b := range unlockBackendsOf(&next) {
		s.MarkDirty("unlock consumer joined", b)
	}
	if oldBackend && !next.BackendEnabled {
		var allRows []store.NodeUnlock
		s.st.DB.Find(&allRows)
		for i := range allRows {
			if contains(unlockBackendsOf(&allRows[i]), nodeID) {
				s.MarkDirty("unlock backend disabled", allRows[i].NodeID)
			}
		}
	}
	s.auditCtx(c, "unlock.update", node.Name, fmt.Sprintf("backend=%v port=%d routes=%v", next.BackendEnabled, next.DNSPort, unlockRoutesOf(&next)))
	c.JSON(http.StatusOK, s.unlockViewFor(nodeID))
}

// reconcileUnlockFailover re-pushes consumers whose effective routes
// changed since the last pass (a backend went down or recovered), so
// failover and failback land without admin action (design F2). Runs
// on the leader from the media-check job cadence.
func (s *Server) reconcileUnlockFailover() {
	if !s.unlockEnabled() {
		return
	}
	var rows []store.NodeUnlock
	s.st.DB.Find(&rows)
	s.unlockFoMu.Lock()
	if s.unlockFoSig == nil {
		s.unlockFoSig = map[string]string{}
	}
	sig := s.unlockFoSig
	s.unlockFoMu.Unlock()
	for i := range rows {
		if len(unlockRoutesOf(&rows[i])) == 0 {
			continue
		}
		eff, _ := s.effectiveUnlockRoutes(&rows[i])
		keys := make([]string, 0, len(eff))
		for k := range eff {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for _, k := range keys {
			b.WriteString(k + "=" + eff[k] + ";")
		}
		cur := b.String()
		s.unlockFoMu.Lock()
		prev, seen := sig[rows[i].NodeID]
		sig[rows[i].NodeID] = cur
		s.unlockFoMu.Unlock()
		if seen && prev != cur {
			s.MarkDirty("unlock failover changed", rows[i].NodeID)
		}
	}
}

// applyUnlockProxy appends the proxy-mode steering (appendix 5) to a
// consumer's spec: one socks outbound per used backend plus domain
// rules for the services routed there in proxy mode. DNS-mode
// services are untouched (they steer through dnsSpecWithUnlock).
func (s *Server) applyUnlockProxy(spec *model.NodeSpec) {
	if !s.unlockEnabled() {
		return
	}
	row := s.nodeUnlockRow(spec.NodeID)
	if row == nil || row.Disabled {
		return
	}
	eff, _ := s.effectiveUnlockRoutes(row)
	byBackend := map[string][]string{}
	for svc, backendID := range eff {
		if backendID == spec.NodeID || unlockModeOf(row, svc) != "proxy" {
			continue
		}
		byBackend[backendID] = append(byBackend[backendID], svc)
	}
	if len(byBackend) == 0 {
		return
	}
	extras := s.unlockCustomDomains()
	backendIDs := make([]string, 0, len(byBackend))
	for id := range byBackend {
		backendIDs = append(backendIDs, id)
	}
	sort.Strings(backendIDs)
	for _, backendID := range backendIDs {
		if !s.nodeSupportsFeature(backendID, model.UnlockProxyFeature) {
			continue
		}
		ips := s.nodeKnownIPs(backendID)
		if len(ips) == 0 {
			continue
		}
		port, user, pass, ok := s.backendProxyCreds(backendID)
		if !ok {
			continue
		}
		tag := "polaris-unlock-" + backendID
		settings, err := json.Marshal(model.OutboundSettings{Server: ips[0], Port: port, Username: user, Password: pass})
		if err != nil {
			continue
		}
		spec.Outbounds = append(spec.Outbounds, model.Outbound{
			ID: "unlock-proxy-" + backendID, NodeID: spec.NodeID, Tag: tag,
			Type: model.OutSOCKS, Settings: settings,
		})
		var domains []string
		for _, svc := range byBackend[backendID] {
			domains = append(domains, s.unlockDomainsFor(svc, extras)...)
		}
		sort.Strings(domains)
		spec.Routes = append(spec.Routes, model.RouteRule{
			ID: "unlock-proxy-" + backendID, NodeID: spec.NodeID, Priority: -500,
			Match: model.RouteMatch{DomainSuffix: domains}, Outbound: tag,
		})
	}
	sortRules(spec.Routes)
}
