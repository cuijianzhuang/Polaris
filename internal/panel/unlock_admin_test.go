package panel

import (
	"strings"
	"testing"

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
	if _, err := validateUnlockMaintained("unlock_service_domains", `{"unknownsvc":["a.com"]}`); err == nil {
		t.Fatal("unknown service must be rejected")
	}
	norm, err := validateUnlockMaintained("unlock_route_templates", `{"netflix":["jp","us","JP"]}`)
	if err != nil || !strings.Contains(norm, `"JP","US"`) {
		t.Fatalf("template normalize %q %v", norm, err)
	}
	if _, err := validateUnlockMaintained("unlock_route_templates", `{"netflix":["JPN"]}`); err == nil {
		t.Fatal("3-letter region must be rejected")
	}
}
