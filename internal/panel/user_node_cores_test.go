package panel

import (
	"net/http"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/store"
)

func approveNodeViaAdmin(t *testing.T, admin *apiClient, id string) {
	t.Helper()
	if code, out := admin.do("POST", "/nodes/"+id+"/review", map[string]any{"action": "approve"}); code != http.StatusOK {
		t.Fatalf("approve: %d %v", code, out)
	}
}

func TestMemberCoreManagement(t *testing.T) {
	s, admin, m := memberSetup(t, true)
	licenseNone(s)
	u := memberUser(t, s, "core-mem", "core-mem@example.com")
	mc := memberMailLogin(t, admin.base, m, u.Email, 1)

	code, out := memberCreateNodeViaPanel(t, mc, "内核小鸡")
	if code != http.StatusCreated {
		t.Fatalf("create node: %d %v", code, out)
	}
	id := portalNodeID(t, out)
	// Pending: installs are refused with the review-state 403.
	if code, out := mc.do("POST", "/nodes/"+id+"/cores", map[string]any{"type": "singbox", "version": "1.13.5"}); code != http.StatusForbidden {
		t.Fatalf("install on pending: %d %v", code, out)
	}
	approveNodeViaAdmin(t, admin, id)

	// Install sing-box with an explicit version.
	code, out = mc.do("POST", "/nodes/"+id+"/cores", map[string]any{"type": "singbox", "version": "1.13.5"})
	if code != http.StatusOK {
		t.Fatalf("install singbox: %d %v", code, out)
	}
	var sbID string
	var cs []store.Core
	if err := s.st.DB.Where("node_id = ?", id).Find(&cs).Error; err != nil {
		t.Fatal(err)
	}
	for _, cr := range cs {
		if cr.Type == "singbox" {
			sbID = cr.ID
		}
	}
	if sbID == "" {
		t.Fatalf("singbox core missing: %+v", cs)
	}
	// Empty version falls back to the panel default.
	if code, out := mc.do("POST", "/nodes/"+id+"/cores", map[string]any{"type": "mihomo"}); code != http.StatusOK {
		t.Fatalf("install mihomo default version: %d %v", code, out)
	}
	// Infrastructure cores are not owner-installable.
	if code, out := mc.do("POST", "/nodes/"+id+"/cores", map[string]any{"type": "cloudflared", "version": "1.0.0"}); code != http.StatusBadRequest {
		t.Fatalf("install cloudflared: %d %v", code, out)
	}
	if code, out := mc.do("POST", "/nodes/"+id+"/cores", map[string]any{"type": "gost", "version": "3.0.0"}); code != http.StatusBadRequest {
		t.Fatalf("install gost: %d %v", code, out)
	}

	// A foreign member cannot install on or delete from this node.
	u2 := memberUser(t, s, "core-mem2", "core-mem2@example.com")
	mc2 := memberMailLogin(t, admin.base, m, u2.Email, 1)
	if code, _ := mc2.do("POST", "/nodes/"+id+"/cores", map[string]any{"type": "singbox", "version": "1.13.5"}); code != http.StatusNotFound {
		t.Fatalf("foreign install: %d", code)
	}
	if code, _ := mc2.do("DELETE", "/cores/"+sbID, nil); code != http.StatusNotFound {
		t.Fatalf("foreign delete: %d", code)
	}

	// A core carrying an inbound cannot be removed.
	var sb store.Core
	s.st.DB.First(&sb, "id = ?", sbID)
	s.st.DB.Create(&store.Inbound{ID: "ib-sb", NodeID: id, Core: "singbox", Tag: "hy2", Port: 443})
	if code, out := mc.do("DELETE", "/cores/"+sbID, nil); code != http.StatusConflict {
		t.Fatalf("delete busy core: %d %v", code, out)
	}
	s.st.DB.Delete(&store.Inbound{}, "id = ?", "ib-sb")
	if code, out := mc.do("DELETE", "/cores/"+sbID, nil); code != http.StatusNoContent {
		t.Fatalf("delete core: %d %v", code, out)
	}
	if n, _ := s.nodeCores(id); len(n) != 2 { // xray skeleton + mihomo remain
		t.Fatalf("cores after delete: %+v", n)
	}
	_ = sb
}

func TestPortalCoreManagement(t *testing.T) {
	s, srv, admin := newAdminClient(t)
	s.st.SetSetting("portal_enabled", "true")
	p, _ := userNodesClient(t, s, srv.URL, "core-gina")
	_, out := createPortalNode(t, p, "gina-cores")
	id := portalNodeID(t, out)

	body := map[string]any{"type": "singbox", "version": "1.13.5"}
	if code, raw := p.req("POST", "/u/my-nodes/"+id+"/cores", body, true); code != http.StatusForbidden {
		t.Fatalf("portal install on pending: %d %s", code, raw)
	}
	approveNodeViaAdmin(t, admin, id)
	if code, raw := p.req("POST", "/u/my-nodes/"+id+"/cores", body, true); code != http.StatusOK {
		t.Fatalf("portal install: %d %s", code, raw)
	}
	cs, _ := s.nodeCores(id)
	var sbID string
	for _, cr := range cs {
		if cr.Type == "singbox" {
			sbID = cr.ID
		}
	}
	if sbID == "" {
		t.Fatalf("portal-installed singbox missing: %+v", cs)
	}
	if code, raw := p.req("POST", "/u/my-nodes/"+id+"/cores", map[string]any{"type": "caddy", "version": "2.0.0"}, true); code != http.StatusBadRequest {
		t.Fatalf("portal install caddy: %d %s", code, raw)
	}
	if code, raw := p.req("DELETE", "/u/my-nodes/"+id+"/cores/"+sbID, nil, true); code != http.StatusNoContent {
		t.Fatalf("portal delete: %d %s", code, raw)
	}
}
