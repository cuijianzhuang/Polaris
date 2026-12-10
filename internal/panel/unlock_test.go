package panel

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

func unlockFixture(t *testing.T) (*Server, *apiClient) {
	t.Helper()
	s, _, admin := newAdminClient(t)
	nodes := []store.Node{
		{ID: "backend", Name: "backend", Address: "198.51.100.7", Status: "online"},
		{ID: "consumer", Name: "consumer", Address: "203.0.113.9", Status: "online"},
		{ID: "oldagent", Name: "oldagent", Status: "online"},
	}
	for _, n := range nodes {
		if err := s.st.DB.Create(&n).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"backend", "consumer"} {
		if err := s.st.DB.Model(&store.Node{}).Where("id = ?", id).Update("agent_features", store.NewJSON([]string{model.UnlockFeature})).Error; err != nil {
			t.Fatal(err)
		}
	}
	return s, admin
}

func TestUnlockSpecAndDNSInjection(t *testing.T) {
	s, _ := unlockFixture(t)
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "backend", BackendEnabled: true, DNSPort: 1053}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "consumer", ConsumerOf: "backend"}).Error; err != nil {
		t.Fatal(err)
	}

	spec := s.buildUnlock(&model.NodeSpec{NodeID: "backend"})
	if spec == nil {
		t.Fatal("backend spec missing")
	}
	if spec.DNSPort != 1053 || len(spec.Domains) == 0 || spec.Version == "" {
		t.Fatalf("spec %+v", spec)
	}
	if len(spec.AllowFrom) != 1 || spec.AllowFrom[0] != "203.0.113.9" {
		t.Fatalf("allowFrom %v (want the consumer's IP only)", spec.AllowFrom)
	}
	if got := s.buildUnlock(&model.NodeSpec{NodeID: "consumer"}); got != nil {
		t.Fatalf("consumer must not get a backend spec: %+v", got)
	}

	dns := s.dnsSpecWithUnlock("consumer")
	if dns == nil {
		t.Fatal("consumer DNS spec missing")
	}
	var unlockSrv *model.DNSServer
	for i := range dns.Servers {
		if dns.Servers[i].Tag == "polaris-unlock-backend" {
			unlockSrv = &dns.Servers[i]
		}
	}
	if unlockSrv == nil {
		t.Fatalf("no unlock server in %+v", dns.Servers)
	}
	if unlockSrv.Address != "udp://198.51.100.7:1053" {
		t.Fatalf("unlock server address %q", unlockSrv.Address)
	}
	joined := strings.Join(unlockSrv.Domains, " ")
	if !strings.Contains(joined, "domain:netflix.com") || !strings.Contains(joined, "domain:openai.com") {
		t.Fatalf("unlock domains %q", joined)
	}
	if dns.DefaultServer() == nil {
		t.Fatal("consumer spec must keep a default server")
	}
	// A non-consumer node's spec is untouched by the wrapper.
	if got := s.dnsSpecWithUnlock("backend"); got != nil {
		t.Fatalf("backend node DNS must stay nil, got %+v", got)
	}
}

func TestUnlockAPIValidation(t *testing.T) {
	s, admin := unlockFixture(t)
	// Old agent cannot become a backend.
	code, _ := admin.do(http.MethodPut, "/nodes/oldagent/unlock", map[string]any{"backendEnabled": true})
	if code != http.StatusBadRequest {
		t.Fatalf("old agent backend: %d", code)
	}
	// Consumer pointing at a non-backend is rejected.
	code, _ = admin.do(http.MethodPut, "/nodes/consumer/unlock", map[string]any{"consumerOf": "backend"})
	if code != http.StatusBadRequest {
		t.Fatalf("consumer->non-backend: %d", code)
	}
	// Enable the backend, then the consumer assignment succeeds.
	code, body := admin.do(http.MethodPut, "/nodes/backend/unlock", map[string]any{"backendEnabled": true, "dnsPort": 1053})
	if code != http.StatusOK {
		t.Fatalf("enable backend: %d %s", code, body)
	}
	code, body = admin.do(http.MethodPut, "/nodes/consumer/unlock", map[string]any{"consumerOf": "backend"})
	if code != http.StatusOK {
		t.Fatalf("assign consumer: %d %s", code, body)
	}
	code, body = admin.do(http.MethodGet, "/nodes/backend/unlock", nil)
	consumers, _ := body["consumers"].([]any)
	first, _ := consumers[0].(map[string]any)
	if code != http.StatusOK || len(consumers) != 1 || first["nodeId"] != "consumer" {
		t.Fatalf("backend view: %d %v", code, body)
	}
	_ = s
}

func TestUnlockMultiRegionRouting(t *testing.T) {
	s, _ := unlockFixture(t)
	// Second backend (JP) alongside the default one (US).
	if err := s.st.DB.Create(&store.Node{ID: "jp", Name: "jp", Address: "203.0.113.20", Status: "online"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Model(&store.Node{}).Where("id = ?", "jp").Update("agent_features", store.NewJSON([]string{model.UnlockFeature})).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []store.NodeUnlock{
		{NodeID: "backend", BackendEnabled: true, DNSPort: 1053},
		{NodeID: "jp", BackendEnabled: true, DNSPort: 1053},
		{NodeID: "consumer", ConsumerRoutes: store.NewJSON(map[string]string{
			"netflix": "backend", "youtube": "backend", "hbo": "jp", "bilibili": "jp",
		})},
	} {
		if err := s.st.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	dns := s.dnsSpecWithUnlock("consumer")
	if dns == nil {
		t.Fatal("nil dns")
	}
	byTag := map[string]model.DNSServer{}
	for _, sv := range dns.Servers {
		byTag[sv.Tag] = sv
	}
	us, ok := byTag["polaris-unlock-backend"]
	if !ok {
		t.Fatalf("missing US server: %v", byTag)
	}
	jp, ok := byTag["polaris-unlock-jp"]
	if !ok {
		t.Fatalf("missing JP server: %v", byTag)
	}
	usDomains := strings.Join(us.Domains, " ")
	jpDomains := strings.Join(jp.Domains, " ")
	if !strings.Contains(usDomains, "domain:netflix.com") || !strings.Contains(usDomains, "domain:youtube.com") {
		t.Fatalf("US domains %q", usDomains)
	}
	if strings.Contains(usDomains, "domain:max.com") || strings.Contains(usDomains, "domain:bilibili.com") {
		t.Fatalf("US server leaked JP services: %q", usDomains)
	}
	if !strings.Contains(jpDomains, "domain:max.com") || !strings.Contains(jpDomains, "domain:bilibili.com") {
		t.Fatalf("JP domains %q", jpDomains)
	}
	if us.Address != "udp://198.51.100.7:1053" || jp.Address != "udp://203.0.113.20:1053" {
		t.Fatalf("addresses %q / %q", us.Address, jp.Address)
	}
	// Both backends allow-list the consumer.
	for _, b := range []string{"backend", "jp"} {
		spec := s.buildUnlock(&model.NodeSpec{NodeID: b})
		if spec == nil || !contains(spec.AllowFrom, "203.0.113.9") {
			t.Fatalf("backend %s allowFrom %v", b, spec)
		}
	}
}

func TestUnlockPublicService(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	if err := s.st.SetSetting("portal_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Create(&store.Node{ID: "pub", Name: "pub", Address: "198.51.100.7", Status: "online"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "pub", BackendEnabled: true, DNSPort: 53, PublicService: true}).Error; err != nil {
		t.Fatal(err)
	}
	portal, _ := userNodesClient(t, s, srv.URL, "unlockuser")

	// Global gate off: nothing is offered.
	code, body := portal.req("GET", "/u/unlock", nil, false)
	if code != http.StatusOK || !strings.Contains(body, `"enabled":false`) {
		t.Fatalf("gate off state: %d %s", code, body)
	}
	code, _ = portal.req("POST", "/u/unlock/authorize", map[string]any{"backend": "pub"}, true)
	if code != http.StatusForbidden {
		t.Fatalf("gate off authorize: %d", code)
	}

	if err := s.st.SetSetting("unlock_public_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	code, body = portal.req("GET", "/u/unlock", nil, false)
	if code != http.StatusOK || !strings.Contains(body, `"endpoint":"198.51.100.7"`) {
		t.Fatalf("state: %d %s", code, body)
	}
	code, body = portal.req("POST", "/u/unlock/authorize", map[string]any{"backend": "pub"}, true)
	if code != http.StatusOK {
		t.Fatalf("authorize: %d %s", code, body)
	}
	spec := s.buildUnlock(&model.NodeSpec{NodeID: "pub"})
	if spec == nil || !contains(spec.AllowFrom, "127.0.0.1") {
		t.Fatalf("allowFrom after authorize: %v", spec)
	}
	code, _ = portal.req("POST", "/u/unlock/revoke", map[string]any{"backend": "pub"}, true)
	if code != http.StatusOK {
		t.Fatalf("revoke: %d", code)
	}
	spec = s.buildUnlock(&model.NodeSpec{NodeID: "pub"})
	if spec == nil || contains(spec.AllowFrom, "127.0.0.1") {
		t.Fatalf("allowFrom after revoke: %v", spec)
	}
}

func TestUnlockFailover(t *testing.T) {
	s, _ := unlockFixture(t)
	// Healthy alternate backend "alt" (node id sorts before "backend").
	if err := s.st.DB.Create(&store.Node{ID: "alt", Name: "alt", Address: "203.0.113.30", Status: "online"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []store.NodeUnlock{
		{NodeID: "alt", BackendEnabled: true, DNSPort: 1053},
		{NodeID: "backend", BackendEnabled: true, DNSPort: 1053},
		{NodeID: "consumer", ConsumerOf: "backend"},
	} {
		if err := s.st.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Primary healthy: no failover.
	row := s.nodeUnlockRow("consumer")
	eff, fo := s.effectiveUnlockRoutes(row)
	if eff["netflix"] != "backend" || len(fo) != 0 {
		t.Fatalf("healthy primary: %v %v", eff, fo)
	}
	// Primary goes offline: services fail over to alt.
	if err := s.st.DB.Model(&store.Node{}).Where("id = ?", "backend").Update("status", "offline").Error; err != nil {
		t.Fatal(err)
	}
	eff, fo = s.effectiveUnlockRoutes(row)
	if eff["netflix"] != "alt" || !fo["netflix"] {
		t.Fatalf("failover: %v %v", eff, fo)
	}
	dns := s.dnsSpecWithUnlock("consumer")
	found := false
	for _, sv := range dns.Servers {
		if sv.Tag == "polaris-unlock-alt" {
			found = true
		}
		if sv.Tag == "polaris-unlock-backend" {
			t.Fatal("dead backend still injected")
		}
	}
	if !found {
		t.Fatal("failover server not injected")
	}
	// Alt's allow-list includes the consumer (failover candidate).
	spec := s.buildUnlock(&model.NodeSpec{NodeID: "alt"})
	if spec == nil || !contains(spec.AllowFrom, "203.0.113.9") {
		t.Fatalf("alt allowFrom %v", spec)
	}
	// Everything down: routes drop (direct fallback), nothing injected.
	if err := s.st.DB.Model(&store.Node{}).Where("id = ?", "alt").Update("status", "offline").Error; err != nil {
		t.Fatal(err)
	}
	eff, _ = s.effectiveUnlockRoutes(row)
	if len(eff) != 0 {
		t.Fatalf("all down eff %v", eff)
	}
	// Recovery: primary back online, routes fail back.
	if err := s.st.DB.Model(&store.Node{}).Where("id = ?", "backend").Update("status", "online").Error; err != nil {
		t.Fatal(err)
	}
	eff, fo = s.effectiveUnlockRoutes(row)
	if eff["netflix"] != "backend" || len(fo) != 0 {
		t.Fatalf("failback: %v %v", eff, fo)
	}
}

func TestUnlockViaTargets(t *testing.T) {
	s, _ := unlockFixture(t)
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "backend", BackendEnabled: true, DNSPort: 1053}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "consumer", ConsumerRoutes: store.NewJSON(map[string]string{"netflix": "backend", "bilibili": "backend"})}).Error; err != nil {
		t.Fatal(err)
	}
	// The backend's own measured exit becomes the expectation.
	if err := s.st.DB.Create(&store.NodeMediaCheck{NodeID: "backend", Family: "v4", ExitIP: "198.51.100.99"}).Error; err != nil {
		t.Fatal(err)
	}
	targets := s.unlockViaTargets("consumer")
	if len(targets) != 2 {
		t.Fatalf("targets %v", targets)
	}
	for _, tg := range targets {
		if tg.Host != "198.51.100.7" || tg.DNS != "198.51.100.7:1053" || tg.ExpectIP != "198.51.100.99" {
			t.Fatalf("target %+v", tg)
		}
	}
	// Non-consumers get no targets.
	if got := s.unlockViaTargets("backend"); len(got) != 0 {
		t.Fatalf("backend targets %v", got)
	}
}

func TestUnlockMasterSwitches(t *testing.T) {
	s, _ := unlockFixture(t)
	for _, row := range []store.NodeUnlock{
		{NodeID: "backend", BackendEnabled: true, DNSPort: 1053},
		{NodeID: "consumer", ConsumerOf: "backend"},
	} {
		if err := s.st.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Node-level switch off on the backend: it stops serving and the
	// consumer's routes drop (no other backend to fail over to).
	if err := s.st.DB.Model(&store.NodeUnlock{}).Where("node_id = ?", "backend").Update("disabled", true).Error; err != nil {
		t.Fatal(err)
	}
	if spec := s.buildUnlock(&model.NodeSpec{NodeID: "backend"}); spec != nil {
		t.Fatalf("disabled backend still serves: %+v", spec)
	}
	if dns := s.dnsSpecWithUnlock("consumer"); dns != nil {
		for _, sv := range dns.Servers {
			if strings.HasPrefix(sv.Tag, "polaris-unlock") {
				t.Fatalf("route to disabled backend injected: %+v", sv)
			}
		}
	}
	// Node-level switch off on the consumer: no steering at all.
	if err := s.st.DB.Model(&store.NodeUnlock{}).Where("node_id = ?", "backend").Update("disabled", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.st.DB.Model(&store.NodeUnlock{}).Where("node_id = ?", "consumer").Update("disabled", true).Error; err != nil {
		t.Fatal(err)
	}
	eff, _ := s.effectiveUnlockRoutes(s.nodeUnlockRow("consumer"))
	if len(eff) != 0 {
		t.Fatalf("disabled consumer routes %v", eff)
	}
	if err := s.st.DB.Model(&store.NodeUnlock{}).Where("node_id = ?", "consumer").Update("disabled", false).Error; err != nil {
		t.Fatal(err)
	}
	// Global master switch off: nothing serves, nothing steers.
	if err := s.st.SetSetting("unlock_enabled", "false"); err != nil {
		t.Fatal(err)
	}
	if spec := s.buildUnlock(&model.NodeSpec{NodeID: "backend"}); spec != nil {
		t.Fatalf("master off backend still serves")
	}
	eff, _ = s.effectiveUnlockRoutes(s.nodeUnlockRow("consumer"))
	_ = eff // effective routes are config-level; steering is gated in dnsSpecWithUnlock
	if dns := s.dnsSpecWithUnlock("consumer"); dns != nil {
		for _, sv := range dns.Servers {
			if strings.HasPrefix(sv.Tag, "polaris-unlock") {
				t.Fatalf("master off still steers: %+v", sv)
			}
		}
	}
	if got := s.unlockViaTargets("consumer"); len(got) != 0 {
		t.Fatalf("master off via targets %v", got)
	}
}

func TestUnlockProxyMode(t *testing.T) {
	s, _ := unlockFixture(t)
	// Backend agent must advertise the proxy capability.
	if err := s.st.DB.Model(&store.Node{}).Where("id = ?", "backend").
		Update("agent_features", store.NewJSON([]string{model.UnlockFeature, model.UnlockProxyFeature})).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []store.NodeUnlock{
		{NodeID: "backend", BackendEnabled: true, DNSPort: 1053},
		{NodeID: "consumer", ConsumerRoutes: store.NewJSON(map[string]string{"netflix": "backend", "youtube": "backend"}),
			ConsumerModes: store.NewJSON(map[string]string{"netflix": "proxy"})},
	} {
		if err := s.st.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Backend spec hosts the SOCKS proxy with generated credentials.
	bspec := s.buildUnlock(&model.NodeSpec{NodeID: "backend"})
	if bspec == nil || bspec.ProxyPort == 0 || bspec.ProxyPass == "" {
		t.Fatalf("backend spec proxy %+v", bspec)
	}
	// Consumer spec: proxy outbound + rule for netflix only; youtube
	// stays DNS-steered (no outbound), netflix gets no DNS server.
	spec := &model.NodeSpec{NodeID: "consumer"}
	s.applyUnlockProxy(spec)
	if len(spec.Outbounds) != 1 || spec.Outbounds[0].Type != model.OutSOCKS {
		t.Fatalf("outbounds %+v", spec.Outbounds)
	}
	if len(spec.Routes) != 1 || spec.Routes[0].Outbound != spec.Outbounds[0].Tag {
		t.Fatalf("routes %+v", spec.Routes)
	}
	for _, d := range spec.Routes[0].Match.DomainSuffix {
		if d == "youtube.com" {
			t.Fatal("youtube leaked into proxy rule")
		}
	}
	dns := s.dnsSpecWithUnlock("consumer")
	for _, sv := range dns.Servers {
		for _, d := range sv.Domains {
			if strings.Contains(d, "netflix") {
				t.Fatalf("proxy-mode netflix still DNS-steered: %+v", sv)
			}
		}
	}
	// Via targets: netflix via proxy, youtube via DNS.
	targets := s.unlockViaTargets("consumer")
	bySvc := map[string]model.MediaViaTarget{}
	for _, tg := range targets {
		bySvc[tg.Service] = tg
	}
	if bySvc["netflix"].Mode != "proxy" || bySvc["netflix"].ProxyPort == 0 {
		t.Fatalf("netflix target %+v", bySvc["netflix"])
	}
	if bySvc["youtube"].Mode == "proxy" || bySvc["youtube"].DNS == "" {
		t.Fatalf("youtube target %+v", bySvc["youtube"])
	}
}

func TestUnlockBackendHealthReport(t *testing.T) {
	s, _ := unlockFixture(t)
	row := store.NodeUnlock{NodeID: "backend", BackendEnabled: true, DNSPort: 1053}
	if err := s.st.DB.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	setHealth := func(h string, age time.Duration) {
		t.Helper()
		if err := s.st.DB.Model(&store.NodeUnlock{}).Where("node_id = ?", "backend").
			Updates(map[string]any{"health": h, "health_at": time.Now().Add(-age)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Fresh report, egress dead: unhealthy despite the node being up.
	setHealth(`{"dns":true,"egress443":false,"egress80":false,"shared443":false,"shared80":false}`, time.Minute)
	if s.unlockBackendHealthy("backend") {
		t.Fatal("fresh dead-egress report must be unhealthy")
	}
	// Fresh report, mux-shared 443: healthy.
	setHealth(`{"dns":true,"egress443":false,"egress80":false,"shared443":true,"shared80":false}`, time.Minute)
	if !s.unlockBackendHealthy("backend") {
		t.Fatal("mux-shared backend must be healthy")
	}
	// Stale report: ignored, connectivity fallback decides (online).
	setHealth(`{"dns":false}`, time.Hour)
	if !s.unlockBackendHealthy("backend") {
		t.Fatal("stale report must fall back to connectivity")
	}
}
