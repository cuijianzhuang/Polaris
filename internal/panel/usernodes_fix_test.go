package panel

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// waitKind reads events until one of the wanted kind arrives.
func waitKind(t *testing.T, ch chan Event, kind string) Event {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case e := <-ch:
			if e.Kind == kind {
				return e
			}
		case <-deadline:
			t.Fatalf("no %s event", kind)
		}
	}
}

func TestPublicProbeExcludesUserNodes(t *testing.T) {
	s := newTestServer(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n-admin", Name: "adm-node", Status: "online"})
	// StatusHidden=false on purpose: the public probe view must exclude a
	// user node even when somebody unhid it.
	db.Create(&store.Node{ID: "n-user", Name: "un-u1", DisplayName: "我的小鸡", OwnerID: "u1", ReviewState: "approved", Status: "online"})
	b, err := json.Marshal(s.probeOverview(true))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "un-u1") || strings.Contains(string(b), "我的小鸡") {
		t.Fatalf("public probe leaks user node: %s", b)
	}
	if !strings.Contains(string(b), "adm-node") {
		t.Fatalf("public probe lost admin node: %s", b)
	}
	b, _ = json.Marshal(s.probeOverview(false))
	if !strings.Contains(string(b), "un-u1") {
		t.Fatalf("admin probe should still show user nodes: %s", b)
	}
}

func TestRolloutNodesSkipsUserNodes(t *testing.T) {
	s := newTestServer(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n-admin", Name: "adm", AgentVersion: "v0.0.1"})
	db.Create(&store.Node{ID: "n-user", Name: "un-u1", OwnerID: "u1", ReviewState: "approved", AgentVersion: "v0.0.1"})
	ids, err := s.rolloutNodes(rolloutReq{Kind: "agent", Version: "v9.9.9"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "n-admin" {
		t.Fatalf("fleet-wide rollout targets: %v", ids)
	}
	// Naming a user node explicitly remains the admin's choice.
	ids, err = s.rolloutNodes(rolloutReq{Kind: "agent", Version: "v9.9.9", NodeIDs: []string{"n-user"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "n-user" {
		t.Fatalf("explicit rollout targets: %v", ids)
	}
}

func TestUserNodeReviewNotifications(t *testing.T) {
	s, admin, m := memberSetup(t, true)
	licenseNone(s)
	ch := events(s)
	u := memberUser(t, s, "r-nodes", "r-nodes@example.com")
	mc := memberMailLogin(t, admin.base, m, u.Email, 1)

	code, out := memberCreateNodeViaPanel(t, mc, "待审小鸡")
	if code != http.StatusCreated {
		t.Fatalf("member create node: %d %v", code, out)
	}
	id := portalNodeID(t, out)
	if e := waitKind(t, ch, "node_review_pending"); !strings.Contains(e.Text, "待审小鸡") || !strings.Contains(e.Text, "r-nodes") {
		t.Fatalf("pending event: %q", e.Text)
	}
	if code, out := admin.do("POST", "/nodes/"+id+"/review", map[string]any{"action": "approve"}); code != http.StatusOK {
		t.Fatalf("approve: %d %v", code, out)
	}
	if e := waitKind(t, ch, "node_review"); e.UserID != u.ID || !strings.Contains(e.Text, "已通过审批") {
		t.Fatalf("approve event: %+v", e)
	}
	if code, out := admin.do("POST", "/nodes/"+id+"/review", map[string]any{"action": "suspend"}); code != http.StatusOK {
		t.Fatalf("suspend: %d %v", code, out)
	}
	if e := waitKind(t, ch, "node_review"); e.UserID != u.ID || !strings.Contains(e.Text, "已被管理员停用") {
		t.Fatalf("suspend event: %+v", e)
	}
	if code, out := admin.do("POST", "/nodes/"+id+"/review", map[string]any{"action": "reject"}); code != http.StatusOK {
		t.Fatalf("reject: %d %v", code, out)
	}
	if e := waitKind(t, ch, "node_review"); e.UserID != u.ID || !strings.Contains(e.Text, "未通过审批") {
		t.Fatalf("reject event: %+v", e)
	}
}

func TestMemberCapabilitiesScoped(t *testing.T) {
	s, admin, m := memberSetup(t, true)
	licenseNone(s)
	u := memberUser(t, s, "c-nodes", "c-nodes@example.com")
	mc := memberMailLogin(t, admin.base, m, u.Email, 1)
	s.st.DB.Create(&store.Node{ID: "n-admin", Name: "adm", Status: "online"})

	code, out := memberCreateNodeViaPanel(t, mc, "能力小鸡")
	if code != http.StatusCreated {
		t.Fatalf("member create node: %d %v", code, out)
	}
	id := portalNodeID(t, out)
	if code, _ := mc.do("GET", "/capabilities?node="+id, nil); code != http.StatusOK {
		t.Fatalf("own node capabilities: %d", code)
	}
	if code, _ := mc.do("GET", "/capabilities?node=n-admin", nil); code != http.StatusForbidden {
		t.Fatalf("foreign node capabilities: %d", code)
	}
	if code, _ := admin.do("GET", "/capabilities?node=n-admin", nil); code != http.StatusOK {
		t.Fatalf("admin capabilities: %d", code)
	}
}

func TestOfflineLabelForUserNode(t *testing.T) {
	s := newTestServer(t)
	ch := events(s)
	stale := time.Now().UTC().Add(-10 * time.Minute)
	s.st.DB.Create(&store.Node{ID: "n-user", Name: "un-u1", DisplayName: "我的小鸡", OwnerID: "u1",
		ReviewState: "approved", Status: "online", LastSeen: &stale})
	s.markOfflineNodes()
	if e := waitKind(t, ch, "node_offline"); !strings.Contains(e.Text, "我的小鸡") || strings.Contains(e.Text, "un-u1") || e.UserID != "u1" {
		t.Fatalf("offline event: %+v", e)
	}
}
