package panel

import (
	"testing"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Server-side search + pagination for the big list endpoints
// (GET /nodes, GET /nodes/:id/users, GET /openvpn/certs): the same
// q / limit / offset parameters and {items, total} envelope as
// GET /users, while a parameterless request keeps the bare array
// the existing consumers rely on.

type nodesPage struct {
	Items []nodeView `json:"items"`
	Total int        `json:"total"`
}

func TestListNodesSearchPagination(t *testing.T) {
	s, _, c := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "tokyo-1", Region: "JP", Address: "203.0.113.1"})
	db.Create(&store.Node{ID: "n2", Name: "hk-1", Region: "HK", Address: "203.0.113.2"})
	db.Create(&store.Node{ID: "n3", Name: "tokyo-2", Region: "JP", Address: "203.0.113.3"})

	// No paging parameters: bare array, all nodes.
	var all []nodeView
	getJSON(t, c, "/nodes", &all)
	if len(all) != 3 {
		t.Fatalf("bare /nodes = %d nodes, want 3", len(all))
	}

	// Search matches name / region / address.
	var page nodesPage
	getJSON(t, c, "/nodes?q=tokyo", &page)
	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("q=tokyo: total=%d items=%d, want 2/2", page.Total, len(page.Items))
	}
	page = nodesPage{}
	getJSON(t, c, "/nodes?q=203.0.113.2", &page)
	if page.Total != 1 || page.Items[0].Name != "hk-1" {
		t.Fatalf("q=address: %+v", page)
	}

	// Pagination slices the full set; total stays the full count.
	page = nodesPage{}
	getJSON(t, c, "/nodes?limit=2&offset=0", &page)
	if page.Total != 3 || len(page.Items) != 2 {
		t.Fatalf("page 1: total=%d items=%d, want 3/2", page.Total, len(page.Items))
	}
	page = nodesPage{}
	getJSON(t, c, "/nodes?limit=2&offset=2", &page)
	if page.Total != 3 || len(page.Items) != 1 {
		t.Fatalf("page 2: total=%d items=%d, want 3/1", page.Total, len(page.Items))
	}
	// Offset past the end: empty page, never null items.
	page = nodesPage{}
	getJSON(t, c, "/nodes?limit=10&offset=99", &page)
	if page.Total != 3 || page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("past-end page: %+v", page)
	}
}

type nodeUsersPage struct {
	Items  []*nodeUserRow `json:"items"`
	Total  int            `json:"total"`
	Online int            `json:"online"`
}

func TestNodeUsersSearchPagination(t *testing.T) {
	s, _, c := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "tokyo"})
	db.Create(&store.Inbound{ID: "i1", NodeID: "n1", Tag: "a", Port: 1001, Enabled: true})
	for _, name := range []string{"alice", "alina", "bob"} {
		if code, out := c.do("POST", "/users", map[string]any{"username": name, "nodeIds": []string{"n1"}}); code != 201 {
			t.Fatalf("create %s: %d %v", name, code, out)
		}
	}

	var rows []*nodeUserRow
	getJSON(t, c, "/nodes/n1/users", &rows)
	if len(rows) != 3 {
		t.Fatalf("bare node users = %d, want 3", len(rows))
	}

	var page nodeUsersPage
	getJSON(t, c, "/nodes/n1/users?q=ali", &page)
	if page.Total != 2 || len(page.Items) != 2 || page.Online != 0 {
		t.Fatalf("q=ali: %+v", page)
	}
	page = nodeUsersPage{}
	getJSON(t, c, "/nodes/n1/users?limit=2&offset=2", &page)
	if page.Total != 3 || len(page.Items) != 1 || page.Items[0].Username != "bob" {
		t.Fatalf("last page: %+v", page)
	}
}

type ovpnRosterPage struct {
	Items    []ovpnRosterRow `json:"items"`
	Total    int             `json:"total"`
	Expiring []ovpnRosterRow `json:"expiring"`
}

func TestOVPNRosterSearchPagination(t *testing.T) {
	_, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	_, bob := c.do("POST", "/users", map[string]any{"username": "bob", "nodeIds": []string{"n1"}})
	bobID := bob["id"].(string)
	if code, out := c.do("PUT", "/users/"+bobID, map[string]any{
		"username": "bob", "vpnUsername": "bob-vpn", "vpnPassword": "secret-2",
	}); code != 200 {
		t.Fatalf("set bob VPN credentials: %d %v", code, out)
	}
	for _, id := range []string{aliceID, bobID} {
		if code, out := c.do("POST", "/users/"+id+"/ovpn-cert", nil); code != 200 {
			t.Fatalf("issue cert for %s: %d %v", id, code, out)
		}
	}

	// Bare request still returns the plain array.
	if rows := getOVPNRoster(t, c); len(rows) != 2 {
		t.Fatalf("bare roster = %d rows, want 2", len(rows))
	}

	var page ovpnRosterPage
	getJSON(t, c, "/openvpn/certs?limit=1&offset=0", &page)
	if page.Total != 2 || len(page.Items) != 1 {
		t.Fatalf("page 1: total=%d items=%d, want 2/1", page.Total, len(page.Items))
	}
	if page.Expiring == nil {
		t.Fatal("paged roster must carry a non-null expiring set")
	}
	page = ovpnRosterPage{}
	getJSON(t, c, "/openvpn/certs?q=bob-vpn", &page)
	if page.Total != 1 || page.Items[0].Username != "bob" {
		t.Fatalf("q=bob-vpn: %+v", page)
	}
	page = ovpnRosterPage{}
	getJSON(t, c, "/openvpn/certs?status=revoked", &page)
	if page.Total != 0 || page.Items == nil {
		t.Fatalf("status=revoked before any revoke: %+v", page)
	}
	if code, _ := c.do("DELETE", "/users/"+aliceID+"/ovpn-cert", nil); code != 200 {
		t.Fatalf("revoke alice: %d", code)
	}
	page = ovpnRosterPage{}
	getJSON(t, c, "/openvpn/certs?status=revoked", &page)
	if page.Total != 1 || page.Items[0].Username != "alice" {
		t.Fatalf("status=revoked after revoke: %+v", page)
	}
	page = ovpnRosterPage{}
	getJSON(t, c, "/openvpn/certs?sort=expiry&limit=100", &page)
	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("sort=expiry: %+v", page)
	}
}
