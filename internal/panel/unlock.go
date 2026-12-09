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
	raw := s.st.GetSetting("unlock_custom_domains", "")
	return model.AllUnlockDomains(strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == ',' || r == ' '
	}))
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
	var consumers []store.NodeUnlock
	s.st.DB.Where("consumer_of = ?", spec.NodeID).Find(&consumers)
	allow := map[string]bool{}
	for _, cu := range consumers {
		for _, ip := range s.nodeKnownIPs(cu.NodeID) {
			allow[ip] = true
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
// per-domain DNS server pointing at its backend's resolver, covering
// the unlock domains. Without a consumer relation (or a usable backend
// address) the spec is exactly what dnsSpec produced.
func (s *Server) dnsSpecWithUnlock(nodeID string) *model.DNSSpec {
	base := s.dnsSpec(nodeID)
	row := s.nodeUnlockRow(nodeID)
	if row == nil || row.ConsumerOf == "" || row.ConsumerOf == nodeID {
		return base
	}
	backend := s.nodeUnlockRow(row.ConsumerOf)
	if backend == nil || !backend.BackendEnabled {
		return base
	}
	ips := s.nodeKnownIPs(row.ConsumerOf)
	if len(ips) == 0 {
		return base
	}
	port := backend.DNSPort
	if port <= 0 {
		port = 53
	}
	domains := make([]string, 0, 32)
	for _, d := range s.unlockDomains() {
		domains = append(domains, "domain:"+d)
	}
	server := model.DNSServer{
		Tag:     "polaris-unlock",
		Address: "udp://" + net.JoinHostPort(ips[0], fmt.Sprint(port)),
		Domains: domains,
	}
	if base == nil {
		// No DNS config of its own: keep core-default behaviour for
		// everything else via the system resolver as the default.
		return &model.DNSSpec{Servers: []model.DNSServer{
			{Tag: "local", Address: "local"},
			server,
		}}
	}
	out := *base
	out.Servers = append(append([]model.DNSServer{}, base.Servers...), server)
	return &out
}

// --- admin API -----------------------------------------------------------

type unlockView struct {
	NodeID         string                `json:"nodeId"`
	BackendEnabled bool                  `json:"backendEnabled"`
	DNSPort        int                   `json:"dnsPort"`
	ConsumerOf     string                `json:"consumerOf"`
	Consumers      []unlockBackendOption `json:"consumers"`
	AgentSupported bool                  `json:"agentSupported"`
	DomainCount    int                   `json:"domainCount"`
	ListVersion    string                `json:"listVersion"`
	Backends       []unlockBackendOption `json:"backends"`
}

type unlockBackendOption struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
}

func (s *Server) unlockViewFor(nodeID string) unlockView {
	row := s.nodeUnlockRow(nodeID)
	v := unlockView{NodeID: nodeID, DNSPort: 53, DomainCount: len(s.unlockDomains()), ListVersion: unlockListVersion(s.unlockDomains()),
		Consumers: []unlockBackendOption{}, Backends: []unlockBackendOption{}}
	var n store.Node
	if err := s.st.DB.First(&n, "id = ?", nodeID).Error; err == nil {
		feats := n.AgentFeatures.V
		v.AgentSupported = contains(feats, model.UnlockFeature)
	}
	if row != nil {
		v.BackendEnabled = row.BackendEnabled
		if row.DNSPort > 0 {
			v.DNSPort = row.DNSPort
		}
		v.ConsumerOf = row.ConsumerOf
	}
	var consumers []store.NodeUnlock
	s.st.DB.Where("consumer_of = ?", nodeID).Find(&consumers)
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
	BackendEnabled *bool  `json:"backendEnabled"`
	DNSPort        int    `json:"dnsPort"`
	ConsumerOf     string `json:"consumerOf"`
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
	oldBackend, oldConsumerOf := next.BackendEnabled, next.ConsumerOf
	if req.BackendEnabled != nil {
		next.BackendEnabled = *req.BackendEnabled
	}
	if req.DNSPort != 0 {
		if req.DNSPort < 1 || req.DNSPort > 65535 {
			badRequest(c, fmt.Errorf("DNS 端口不合法"))
			return
		}
		next.DNSPort = req.DNSPort
	}
	if req.ConsumerOf != next.ConsumerOf {
		next.ConsumerOf = req.ConsumerOf
	}
	if next.BackendEnabled && !contains(node.AgentFeatures.V, model.UnlockFeature) {
		badRequest(c, fmt.Errorf("该节点 Agent 不支持 DNS 解锁（需升级 Agent）"))
		return
	}
	if next.ConsumerOf != "" {
		if next.ConsumerOf == nodeID {
			badRequest(c, fmt.Errorf("消费后端不能是节点自己"))
			return
		}
		b := s.nodeUnlockRow(next.ConsumerOf)
		if b == nil || !b.BackendEnabled {
			badRequest(c, fmt.Errorf("所选节点未启用解锁后端"))
			return
		}
	}
	if err := s.st.DB.Save(&next).Error; err != nil {
		dbError(c, err)
		return
	}
	// Re-push: this node; its old/new backends (their allow-lists
	// changed); and, when a backend was disabled, its consumers (their
	// steering target went away).
	s.MarkDirty("unlock role updated", nodeID)
	if oldConsumerOf != "" && oldConsumerOf != next.ConsumerOf {
		s.MarkDirty("unlock consumer left", oldConsumerOf)
	}
	if next.ConsumerOf != "" {
		s.MarkDirty("unlock consumer joined", next.ConsumerOf)
	}
	if oldBackend && !next.BackendEnabled {
		var consumers []store.NodeUnlock
		s.st.DB.Where("consumer_of = ?", nodeID).Find(&consumers)
		for _, cu := range consumers {
			s.MarkDirty("unlock backend disabled", cu.NodeID)
		}
	}
	s.auditCtx(c, "unlock.update", node.Name, fmt.Sprintf("backend=%v port=%d consumerOf=%s", next.BackendEnabled, next.DNSPort, next.ConsumerOf))
	c.JSON(http.StatusOK, s.unlockViewFor(nodeID))
}
