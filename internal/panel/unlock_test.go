package panel

import (
	"net/http"
	"strings"
	"testing"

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
		if dns.Servers[i].Tag == "polaris-unlock" {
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
