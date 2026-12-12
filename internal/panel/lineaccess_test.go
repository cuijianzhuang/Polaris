package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// lineVendorStub replays the MKCloud provincewhitelist module's
// documented semantics (verified live 2026-12-12): one state payload
// for both reads, mode switches on set_province / add_whitelist,
// oldest-entry eviction at the limit, and a hard error when deleting
// the last entry.
type lineVendorStub struct {
	mu       sync.Mutex
	mode     string
	province string
	list     []string
	limit    int
}

func newLineVendorStub(t *testing.T) (*lineVendorStub, *httptest.Server) {
	t.Helper()
	st := &lineVendorStub{mode: "province", province: "beijing", limit: 10}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action   string `json:"api_action"`
			Province string `json:"province"`
			IP       string `json:"ip"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-API-Key") != "test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 401, "msg": "API Key 无效或已撤销"})
			return
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		fail := func(code int, msg string) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": msg})
		}
		state := func(removed string) {
			data := map[string]any{
				"hosting_id": 8706, "mode": st.mode, "province": st.province,
				"iplist": st.list, "entries": []string{},
				"count": len(st.list), "limit": st.limit, "allowed_prefixes": []int{32},
				"provinces": []map[string]string{{"value": "beijing", "label": "北京"}, {"value": "shanghai", "label": "上海"}},
			}
			if removed != "" {
				data["removed_ip"] = removed
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "success", "data": data})
		}
		switch body.Action {
		case "get_provinces", "get_whitelist":
			state("")
		case "set_province":
			st.mode, st.province = "province", body.Province
			state("")
		case "add_whitelist":
			removed := ""
			found := false
			for _, ip := range st.list {
				if ip == body.IP {
					found = true
				}
			}
			if !found {
				if len(st.list) >= st.limit {
					removed = st.list[0]
					st.list = st.list[1:]
				}
				st.list = append(st.list, body.IP)
			}
			st.mode = "ip"
			state(removed)
		case "delete_whitelist":
			if len(st.list) <= 1 {
				fail(400, "请设置省份以退出 IP 模式")
				return
			}
			next := st.list[:0]
			for _, ip := range st.list {
				if ip != body.IP {
					next = append(next, ip)
				}
			}
			st.list = next
			state("")
		default:
			fail(400, "unknown action")
		}
	}))
	t.Cleanup(srv.Close)
	return st, srv
}

func lineAccessFixture(t *testing.T) (*Server, *apiClient, *lineVendorStub, string) {
	t.Helper()
	s, _, c := newAdminClient(t)
	s.st.DB.Create(&store.Node{ID: "ln1", Name: "tokyo-line", Address: "203.0.113.9", Status: "online"})
	st, srv := newLineVendorStub(t)
	return s, c, st, srv.URL + "/index.php?m=provincewhitelist&hosting_id=8706"
}

func configureLineAccess(t *testing.T, c *apiClient, apiURL string) {
	t.Helper()
	code, out := c.do("PUT", "/nodes/ln1/line-access/config", map[string]any{"apiUrl": apiURL, "apiKey": "test-key"})
	if code != 200 {
		t.Fatalf("configure: %d %v", code, out)
	}
}

func TestLineAccessConfigValidationAndKeyWriteOnly(t *testing.T) {
	s, c, _, apiURL := lineAccessFixture(t)

	// A wrong key fails the save-time proof and nothing is stored.
	code, out := c.do("PUT", "/nodes/ln1/line-access/config", map[string]any{"apiUrl": apiURL, "apiKey": "wrong-key"})
	if code != 400 || !strings.Contains(out["error"].(string), "API Key 无效或已撤销") {
		t.Fatalf("wrong key: %d %v", code, out)
	}
	if row := s.lineAccessRow("ln1"); row != nil {
		t.Fatal("bad config was saved")
	}

	configureLineAccess(t, c, apiURL)
	row := s.lineAccessRow("ln1")
	if row == nil || row.APIKey == "" || row.APIKey == "test-key" {
		t.Fatalf("key not sealed at rest: %+v", row)
	}
	if got := s.st.Box.MustOpen(row.APIKey); got != "test-key" {
		t.Fatalf("sealed key opens to %q", got)
	}

	// GET shows the config and live state, and never leaks the key.
	code, out = c.do("GET", "/nodes/ln1/line-access", nil)
	if code != 200 || out["configured"] != true || out["hasKey"] != true {
		t.Fatalf("get: %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "test-key") {
		t.Fatal("GET leaked the API key")
	}
	state := out["state"].(map[string]any)
	if state["mode"] != "province" || state["province"] != "beijing" || state["limit"] != float64(10) {
		t.Fatalf("state: %v", state)
	}

	// Saving again without a key keeps the stored one.
	code, out = c.do("PUT", "/nodes/ln1/line-access/config", map[string]any{"apiUrl": apiURL})
	if code != 200 || out["hasKey"] != true {
		t.Fatalf("keyless re-save: %d %v", code, out)
	}
}

func TestLineAccessModeOps(t *testing.T) {
	_, c, _, apiURL := lineAccessFixture(t)
	configureLineAccess(t, c, apiURL)

	code, out := c.do("POST", "/nodes/ln1/line-access/province", map[string]any{"province": "shanghai"})
	if code != 200 || out["state"].(map[string]any)["province"] != "shanghai" {
		t.Fatalf("set province: %d %v", code, out)
	}

	code, out = c.do("POST", "/nodes/ln1/line-access/whitelist", map[string]any{"ip": "203.0.113.5"})
	if code != 200 {
		t.Fatalf("add: %d %v", code, out)
	}
	state := out["state"].(map[string]any)
	if state["mode"] != "ip" || state["count"] != float64(1) {
		t.Fatalf("after add: %v", state)
	}

	// Deleting the last entry is the vendor's hard error, passed through.
	code, out = c.do("DELETE", "/nodes/ln1/line-access/whitelist?ip=203.0.113.5", nil)
	if code != http.StatusBadGateway || !strings.Contains(out["error"].(string), "请设置省份以退出 IP 模式") {
		t.Fatalf("delete last: %d %v", code, out)
	}

	// A second entry makes the first deletable again.
	if code, _ := c.do("POST", "/nodes/ln1/line-access/whitelist", map[string]any{"ip": "203.0.113.6"}); code != 200 {
		t.Fatalf("add second: %d", code)
	}
	code, out = c.do("DELETE", "/nodes/ln1/line-access/whitelist?ip=203.0.113.5", nil)
	if code != 200 || out["state"].(map[string]any)["count"] != float64(1) {
		t.Fatalf("delete: %d %v", code, out)
	}

	// Panel-side IP validation never reaches the vendor.
	if code, _ := c.do("POST", "/nodes/ln1/line-access/whitelist", map[string]any{"ip": "203.0.113.0/24"}); code != 400 {
		t.Fatalf("prefix add: %d", code)
	}
	if code, _ := c.do("POST", "/nodes/ln1/line-access/whitelist", map[string]any{"ip": "2001:db8::1"}); code != 400 {
		t.Fatalf("v6 add: %d", code)
	}
}

func TestLineAccessRotationPassthrough(t *testing.T) {
	s, c, st, apiURL := lineAccessFixture(t)
	st.mu.Lock()
	st.limit = 2
	st.mu.Unlock()
	configureLineAccess(t, c, apiURL)
	if code, _ := c.do("POST", "/nodes/ln1/line-access/whitelist", map[string]any{"ip": "203.0.113.1"}); code != 200 {
		t.Fatal("add 1")
	}
	if code, _ := c.do("POST", "/nodes/ln1/line-access/whitelist", map[string]any{"ip": "203.0.113.2"}); code != 200 {
		t.Fatal("add 2")
	}
	code, out := c.do("POST", "/nodes/ln1/line-access/whitelist", map[string]any{"ip": "203.0.113.3"})
	if code != 200 || out["removedIp"] != "203.0.113.1" {
		t.Fatalf("rotation: %d %v", code, out)
	}
	var audits int64
	s.st.DB.Model(&store.AuditLog{}).Where("action = ?", "node.line_access.whitelist_add").Count(&audits)
	if audits != 3 {
		t.Fatalf("audit rows: %d", audits)
	}
}

func TestLineAccessUnconfigured(t *testing.T) {
	_, c, _, _ := lineAccessFixture(t)
	code, out := c.do("GET", "/nodes/ln1/line-access", nil)
	if code != 200 || out["configured"] != false {
		t.Fatalf("get unconfigured: %d %v", code, out)
	}
	if code, _ := c.do("POST", "/nodes/ln1/line-access/province", map[string]any{"province": "shanghai"}); code != 400 {
		t.Fatalf("mutate unconfigured: %d", code)
	}
	if code, _ := c.do("GET", "/nodes/nope/line-access", nil); code != 404 {
		t.Fatalf("missing node: %d", code)
	}
}
