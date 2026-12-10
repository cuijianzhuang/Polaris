package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

func TestUnlockAdminMaintainedDomainsAndTemplates(t *testing.T) {
	s, _ := unlockFixture(t)
	// Built-in by default.
	if got := s.unlockDomainsFor("netflix", nil); len(got) != len(model.UnlockDomainsFor("netflix", nil)) {
		t.Fatalf("default domains %v", got)
	}
	if got := s.unlockRouteTemplates()["netflix"]; len(got) == 0 || got[0] != "SG" {
		t.Fatalf("default templates %v", got)
	}
	// Override replaces the built-in list for that service only.
	if err := s.st.SetSetting("unlock_service_domains", `{"netflix":["NF.example.com","netflix.com","netflix.com"]}`); err != nil {
		t.Fatal(err)
	}
	got := s.unlockDomainsFor("netflix", nil)
	if len(got) != 2 || got[0] != "netflix.com" || got[1] != "nf.example.com" {
		t.Fatalf("override domains %v", got)
	}
	if len(s.unlockDomainsFor("youtube", nil)) != len(model.UnlockDomainsFor("youtube", nil)) {
		t.Fatal("youtube must stay built-in")
	}
	// The flat backend list follows the override too.
	flat := s.unlockDomains()
	joined := strings.Join(flat, " ")
	if !strings.Contains(joined, "nf.example.com") {
		t.Fatal("flat list missing override domain")
	}
	// View services count reflects the override; templates resolve.
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "consumer"}).Error; err != nil {
		t.Fatal(err)
	}
	v := s.unlockViewFor("consumer")
	for _, sv := range v.Services {
		if sv.Key == "netflix" && sv.Domains != 2 {
			t.Fatalf("view netflix domains %d", sv.Domains)
		}
	}
	if err := s.st.SetSetting("unlock_route_templates", `{"netflix":["JP","US"]}`); err != nil {
		t.Fatal(err)
	}
	if got := s.unlockRouteTemplates()["netflix"]; len(got) != 2 || got[0] != "JP" {
		t.Fatalf("template override %v", got)
	}
	if got := s.unlockViewFor("consumer").Templates["netflix"]; len(got) != 2 || got[0] != "JP" {
		t.Fatalf("view templates %v", got)
	}
	// Validation at save time.
	if _, err := validateUnlockMaintained("unlock_service_domains", `{"netflix":["https://bad.example.com"]}`); err == nil {
		t.Fatal("URL-shaped domain must be rejected")
	}
	if _, err := validateUnlockMaintained("unlock_service_domains", `{"unknown svc":["a.com"]}`); err == nil {
		t.Fatal("malformed service key must be rejected")
	}
	norm, err := validateUnlockMaintained("unlock_route_templates", `{"netflix":["jp","us","JP"]}`)
	if err != nil || !strings.Contains(norm, `"JP","US"`) {
		t.Fatalf("template normalize %q %v", norm, err)
	}
	if _, err := validateUnlockMaintained("unlock_route_templates", `{"netflix":["JPN"]}`); err == nil {
		t.Fatal("3-letter region must be rejected")
	}
}

func TestUnlockCustomServices(t *testing.T) {
	s, _ := unlockFixture(t)
	if err := s.st.SetSetting("unlock_service_names", `{"dmm":"DMM","hulu":"Hulu"}`); err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetSetting("unlock_service_domains", `{"dmm":["dmm.com","dmm.co.jp"],"hulu":["hulu.com","hulu.jp"]}`); err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetSetting("unlock_route_templates", `{"dmm":["JP"]}`); err != nil {
		t.Fatal(err)
	}
	keys := s.unlockServiceKeys()
	if len(keys) != len(model.UnlockServiceKeys)+2 || keys[len(keys)-2] != "dmm" || keys[len(keys)-1] != "hulu" {
		t.Fatalf("service keys %v", keys)
	}
	if got := s.unlockDomainsFor("dmm", nil); len(got) != 2 {
		t.Fatalf("dmm domains %v", got)
	}
	if got := s.unlockRouteTemplates()["dmm"]; len(got) != 1 || got[0] != "JP" {
		t.Fatalf("dmm templates %v", got)
	}
	flat := strings.Join(s.unlockDomains(), " ")
	if !strings.Contains(flat, "dmm.co.jp") || !strings.Contains(flat, "hulu.jp") {
		t.Fatal("flat backend list missing custom domains")
	}
	// The node card lists custom services with their names.
	if err := s.st.DB.Create(&store.NodeUnlock{NodeID: "consumer"}).Error; err != nil {
		t.Fatal(err)
	}
	v := s.unlockViewFor("consumer")
	found := map[string]unlockServiceOption{}
	for _, sv := range v.Services {
		found[sv.Key] = sv
	}
	if found["dmm"].Name != "DMM" || found["dmm"].Domains != 2 {
		t.Fatalf("view dmm %+v", found["dmm"])
	}
	// Validation: builtin key reuse and bad slugs are rejected.
	if _, err := validateUnlockMaintained("unlock_service_names", `{"netflix":"Fake"}`); err == nil {
		t.Fatal("builtin key reuse must be rejected")
	}
	if _, err := validateUnlockMaintained("unlock_service_names", `{"DMM":"DMM"}`); err == nil {
		t.Fatal("uppercase key must be rejected")
	}
	if _, err := validateUnlockMaintained("unlock_service_domains", `{"prime video":["a.com"]}`); err == nil {
		t.Fatal("space in key must be rejected")
	}
	if _, err := validateUnlockMaintained("unlock_service_domains", `{"primevideo":["primevideo.com"]}`); err != nil {
		t.Fatalf("valid custom key rejected: %v", err)
	}
}

func TestUnlockTrafficFoldAndOverview(t *testing.T) {
	s, c := unlockFixture(t)
	for _, row := range []store.NodeUnlock{
		{NodeID: "backend", BackendEnabled: true, DNSPort: 1053, EgressHTTPSPort: 8443},
		{NodeID: "consumer", ConsumerRoutes: store.NewJSON(map[string]string{"netflix": "backend"})},
	} {
		if err := s.st.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Egress port reaches the backend spec.
	bspec := s.buildUnlock(&model.NodeSpec{NodeID: "backend"})
	if bspec == nil || bspec.HTTPSPort != 8443 {
		t.Fatalf("egress port in spec %+v", bspec)
	}
	// Two snapshots: deltas fold into today's row, attributed to the
	// consumer node by its known IP (203.0.113.5 in the fixture).
	snap1 := unlockTrafSnap{Up: 100, Down: 900, Sources: map[string][2]int64{"203.0.113.9": {100, 900}}}
	s.foldUnlockTraffic("backend", snap1)
	snap2 := unlockTrafSnap{Up: 250, Down: 2000, Sources: map[string][2]int64{"203.0.113.9": {250, 2000}}}
	s.foldUnlockTraffic("backend", snap2)
	day := time.Now().Format("2006-01-02")
	var rows []store.UnlockTrafficDay
	s.st.DB.Where("day = ?", day).Find(&rows)
	if len(rows) != 1 || rows[0].ConsumerKey != "consumer" || rows[0].Up != 250 || rows[0].Down != 2000 {
		t.Fatalf("traffic rows %+v", rows)
	}
	// Agent restart (counters drop): delta = current values.
	snap3 := unlockTrafSnap{Up: 10, Down: 20, Sources: map[string][2]int64{"203.0.113.9": {10, 20}}}
	s.foldUnlockTraffic("backend", snap3)
	s.st.DB.Where("day = ?", day).Find(&rows)
	if len(rows) != 1 || rows[0].Up != 260 || rows[0].Down != 2020 {
		t.Fatalf("after restart %+v", rows)
	}
	// Overview carries the backend with today's traffic + consumer.
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/nodes/unlock-overview", nil)
	s.unlockOverview(ctx)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"consumerKey":"consumer"`) || !strings.Contains(rec.Body.String(), `"backendName":"backend"`) {
		t.Fatalf("overview %d %s", rec.Code, rec.Body.String())
	}
	_ = c
}

func TestUnlockSettingsCustomListNeverNull(t *testing.T) {
	s, _ := unlockFixture(t)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest("GET", "/settings", nil)
	s.getSettings(ctx)
	if recorder.Code != http.StatusOK {
		t.Fatalf("settings %d: %s", recorder.Code, recorder.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// The settings page JSON.parses these string fields and maps over
	// them; a "null" string (nil slice/map marshalled) crashes it with
	// "Cannot read properties of null (reading 'map')".
	if got := out["unlock_services_custom"]; got != "[]" {
		t.Fatalf("unlock_services_custom = %v, want []", got)
	}
	for _, k := range []string{"unlock_probes_effective", "unlock_templates_effective", "unlock_domains_effective"} {
		if got, _ := out[k].(string); got == "" || got == "null" {
			t.Fatalf("%s = %q, want a JSON object", k, got)
		}
	}
}
