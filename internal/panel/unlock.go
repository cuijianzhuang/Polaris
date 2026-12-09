package panel

import (
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"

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
	return model.AllUnlockDomains(s.unlockCustomDomains())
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

// unlockPublicEnabled is the deployment-wide gate for offering
// backends as an external (portal-user) unlock service.
func (s *Server) unlockPublicEnabled() bool {
	return s.st.GetSetting("unlock_public_enabled", "false") == "true"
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
	row := s.nodeUnlockRow(spec.NodeID)
	if row == nil || !row.BackendEnabled {
		return nil
	}
	var all []store.NodeUnlock
	s.st.DB.Find(&all)
	allow := map[string]bool{}
	for i := range all {
		if !contains(unlockBackendsOf(&all[i]), spec.NodeID) {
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
	return &model.UnlockBackendSpec{
		DNSPort:   port,
		Domains:   domains,
		AllowFrom: allowFrom,
		Version:   unlockListVersion(domains),
	}
}

// dnsSpecWithUnlock wraps dnsSpec: a consumer node gets one extra
// per-domain DNS server per backend it steers to, covering exactly the
// domains of the services routed there (design D5, multi-region
// extension: different services may steer to different regions'
// backends). Without any steering the spec is dnsSpec's output as-is.
func (s *Server) dnsSpecWithUnlock(nodeID string) *model.DNSSpec {
	base := s.dnsSpec(nodeID)
	row := s.nodeUnlockRow(nodeID)
	routes := unlockRoutesOf(row)
	if len(routes) == 0 {
		return base
	}
	byBackend := map[string][]string{}
	for svc, backendID := range routes {
		if backendID == nodeID {
			continue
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
			for _, d := range model.UnlockDomainsFor(svc, extras) {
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
	NodeID         string                `json:"nodeId"`
	BackendEnabled bool                  `json:"backendEnabled"`
	PublicService  bool                  `json:"publicService"`
	PublicEnabled  bool                  `json:"publicEnabled"`
	ClientCount    int                   `json:"clientCount"`
	DNSPort        int                   `json:"dnsPort"`
	ConsumerOf     string                `json:"consumerOf"`
	Consumers      []unlockBackendOption `json:"consumers"`
	AgentSupported bool                  `json:"agentSupported"`
	DomainCount    int                   `json:"domainCount"`
	ListVersion    string                `json:"listVersion"`
	Backends       []unlockBackendOption `json:"backends"`
	ConsumerRoutes map[string]string     `json:"consumerRoutes"`
	Services       []unlockServiceOption `json:"services"`
}

type unlockBackendOption struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
}

func (s *Server) unlockViewFor(nodeID string) unlockView {
	row := s.nodeUnlockRow(nodeID)
	extras := s.unlockCustomDomains()
	v := unlockView{NodeID: nodeID, DNSPort: 53, DomainCount: len(s.unlockDomains()), ListVersion: unlockListVersion(s.unlockDomains()),
		Consumers: []unlockBackendOption{}, Backends: []unlockBackendOption{},
		ConsumerRoutes: map[string]string{}, Services: []unlockServiceOption{}, PublicEnabled: s.unlockPublicEnabled()}
	for _, k := range append(append([]string{}, model.UnlockServiceKeys...), "custom") {
		v.Services = append(v.Services, unlockServiceOption{Key: k, Name: model.UnlockServiceNames[k], Domains: len(model.UnlockDomainsFor(k, extras))})
	}
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", nodeID).Error; err == nil {
		feats := n.AgentFeatures.V
		v.AgentSupported = contains(feats, model.UnlockFeature)
	}
	if row != nil {
		v.BackendEnabled = row.BackendEnabled
		v.PublicService = row.PublicService
		var cc int64
		s.st.DB.Model(&store.UnlockClient{}).Where("backend_node_id = ?", nodeID).Count(&cc)
		v.ClientCount = int(cc)
		if row.DNSPort > 0 {
			v.DNSPort = row.DNSPort
		}
		v.ConsumerOf = row.ConsumerOf
		v.ConsumerRoutes = unlockRoutesOf(row)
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
		name := b.NodeID
		if err := s.st.DB.First(&bn, "id = ?", b.NodeID).Error; err == nil {
			name = bn.Name
		}
		v.Backends = append(v.Backends, unlockBackendOption{NodeID: b.NodeID, Name: name})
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
	BackendEnabled *bool             `json:"backendEnabled"`
	PublicService  *bool             `json:"publicService"`
	DNSPort        int               `json:"dnsPort"`
	ConsumerOf     *string           `json:"consumerOf"`
	ConsumerRoutes map[string]string `json:"consumerRoutes"`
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
	oldBackend := next.BackendEnabled
	oldBackends := unlockBackendsOf(&next)
	if req.BackendEnabled != nil {
		next.BackendEnabled = *req.BackendEnabled
	}
	if req.PublicService != nil {
		next.PublicService = *req.PublicService
	}
	if req.DNSPort != 0 {
		if req.DNSPort < 1 || req.DNSPort > 65535 {
			badRequest(c, fmt.Errorf("DNS 端口不合法"))
			return
		}
		next.DNSPort = req.DNSPort
	}
	if req.ConsumerRoutes != nil {
		// Per-service steering replaces the legacy single target.
		next.ConsumerOf = ""
		next.ConsumerRoutes = store.NewJSON(req.ConsumerRoutes)
	} else if req.ConsumerOf != nil {
		next.ConsumerOf = *req.ConsumerOf
		next.ConsumerRoutes = store.NewJSON(map[string]string(nil))
	}
	if next.BackendEnabled && !contains(node.AgentFeatures.V, model.UnlockFeature) {
		badRequest(c, fmt.Errorf("该节点 Agent 不支持 DNS 解锁（需升级 Agent）"))
		return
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
