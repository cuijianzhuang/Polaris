package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/license"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// TestMaterializeNodeLimits: the reconciliation of §4.3 in its four
// states — create, update, manual skip, and clear-on-removal (the row and
// its traffic pack survive; only the cap and its ownership are released).
func TestMaterializeNodeLimits(t *testing.T) {
	s := newTestServer(t)
	db := s.st.DB
	u := &store.User{ID: "u1", Username: "alice", Status: "active"}
	db.Create(u)
	db.Create(&store.UserNodeQuota{UserID: "u1", NodeID: "n2", Limit: 50, Source: "plan"})
	db.Create(&store.UserNodeQuota{UserID: "u1", NodeID: "n3", Limit: 999, Extra: 500, ExtraUsed: 100})
	db.Create(&store.UserNodeQuota{UserID: "u1", NodeID: "n4", Limit: 10, Source: "plan", Extra: 700})

	defs := map[string]int64{"n1": 100, "n2": 200, "n3": 300}
	changed, err := materializeNodeLimits(db, u, defs)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, n := range changed {
		got[n] = true
	}
	if len(changed) != 3 || !got["n1"] || !got["n2"] || !got["n4"] {
		t.Fatalf("changed = %v, want n1/n2/n4 (not the manual n3)", changed)
	}
	row := func(node string) store.UserNodeQuota {
		var q store.UserNodeQuota
		db.First(&q, "user_id = ? AND node_id = ?", "u1", node)
		return q
	}
	if q := row("n1"); q.Limit != 100 || q.Source != "plan" {
		t.Fatalf("created row: %+v", q)
	}
	if q := row("n2"); q.Limit != 200 || q.Source != "plan" {
		t.Fatalf("updated row: %+v", q)
	}
	if q := row("n3"); q.Limit != 999 || q.Source != "" || q.Extra != 500 || q.ExtraUsed != 100 {
		t.Fatalf("manual row touched: %+v", q)
	}
	if q := row("n4"); q.Limit != 0 || q.Source != "" || q.Extra != 700 {
		t.Fatalf("cleared row must keep its pack: %+v", q)
	}
	// Idempotent: a second pass over the same definitions changes nothing.
	changed, err = materializeNodeLimits(db, u, defs)
	if err != nil || len(changed) != 0 {
		t.Fatalf("second pass: changed=%v err=%v", changed, err)
	}
}

// TestPlanNodeLimitsApplyPlan: applying a plan materialises its caps;
// switching plans clears the old plan's caps and writes the new one's,
// while a manual cap survives even a switch; a renewal keeps Used and
// only moves the cap, a fresh period clears Used.
func TestPlanNodeLimitsApplyPlan(t *testing.T) {
	s := newTestServer(t)
	db := s.st.DB
	for _, n := range []string{"n1", "n2", "n3"} {
		db.Create(&store.Node{ID: n, Name: n, Address: "203.0.113.9", Level: 1, TrafficRate: 1})
	}
	db.Create(&store.Group{ID: "pa", Name: "A套餐", Plan: true, Level: 1, TrafficLimit: 1000, Days: 30})
	db.Create(&store.Group{ID: "pb", Name: "B套餐", Plan: true, Level: 1, TrafficLimit: 1000, Days: 30})
	db.Create(&store.PlanNodeLimit{PlanID: "pa", NodeID: "n1", Limit: 100})
	db.Create(&store.PlanNodeLimit{PlanID: "pb", NodeID: "n2", Limit: 200})
	db.Create(&store.PlanNodeLimit{PlanID: "pb", NodeID: "n3", Limit: 300})
	db.Create(&store.User{ID: "u1", Username: "alice", UUID: "u1", Status: "active", SubToken: "tok-u1-0123456789"})
	// A manual cap on n2 predates any plan: plan B defines n2 too, and
	// must not overwrite it.
	db.Create(&store.UserNodeQuota{UserID: "u1", NodeID: "n2", Limit: 999})

	row := func(node string) store.UserNodeQuota {
		var q store.UserNodeQuota
		db.First(&q, "user_id = ? AND node_id = ?", "u1", node)
		return q
	}
	detail, err := s.planAction("t", "u1", "pa", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "节点上限") || !strings.Contains(detail, "n1") {
		t.Fatalf("apply detail should list the caps: %q", detail)
	}
	if q := row("n1"); q.Limit != 100 || q.Source != "plan" {
		t.Fatalf("after A: %+v", q)
	}
	// Renewal with a raised cap: Used is kept, only the cap moves.
	db.Model(&store.UserNodeQuota{}).Where("user_id = ? AND node_id = ?", "u1", "n1").Update("used", 40)
	db.Model(&store.PlanNodeLimit{}).Where("plan_id = ? AND node_id = ?", "pa", "n1").Update("limit", 150)
	if _, err := s.planAction("t", "u1", "pa", true); err != nil {
		t.Fatal(err)
	}
	if q := row("n1"); q.Limit != 150 || q.Used != 40 || q.Source != "plan" {
		t.Fatalf("after renewal: %+v", q)
	}
	// Switch to B: A's cap is released, B's caps land, the manual n2 cap
	// wins over B's definition, and the fresh period clears Used.
	if _, err := s.planAction("t", "u1", "pb", false); err != nil {
		t.Fatal(err)
	}
	if q := row("n1"); q.Limit != 0 || q.Source != "" {
		t.Fatalf("old plan cap not released: %+v", q)
	}
	if q := row("n2"); q.Limit != 999 || q.Source != "" {
		t.Fatalf("manual cap overwritten by plan B: %+v", q)
	}
	if q := row("n3"); q.Limit != 300 || q.Source != "plan" || q.Used != 0 {
		t.Fatalf("after B: %+v", q)
	}
}

// TestPlanNodeLimitsSaveAndSync: saving a plan with changed caps stores
// the definitions and syncs the users already on it at once — plan rows
// follow, manual rows stay — with exactly one summary audit; a user the
// sync pushes over the cap is cut off that node.
func TestPlanNodeLimitsSaveAndSync(t *testing.T) {
	s, _, c := newAdminClient(t)
	s.lic.Store(&licenseState{st: license.State{Plan: "pro", Features: []string{license.FeaturePlanAddons}}})
	db := s.st.DB
	for _, n := range []string{"n1", "n2"} {
		db.Create(&store.Node{ID: n, Name: n, Address: "203.0.113.9", Level: 1, TrafficRate: 1})
	}
	code, out := c.do("POST", "/plans", map[string]any{"name": "同步套餐", "level": 1, "trafficLimit": 1000, "days": 30,
		"nodeLimits": map[string]int64{"n1": 100}})
	if code != 200 {
		t.Fatalf("create plan: %d %v", code, out)
	}
	plan := out["id"].(string)
	db.Create(&store.User{ID: "u1", Username: "alice", UUID: "u1", Status: "active", SubToken: "tok-u1-0123456789"})
	if _, err := s.planAction("t", "u1", plan, false); err != nil {
		t.Fatal(err)
	}
	// A manual cap on n2, set before the plan defines one there.
	db.Create(&store.UserNodeQuota{UserID: "u1", NodeID: "n2", Limit: 555})
	row := func(node string) store.UserNodeQuota {
		var q store.UserNodeQuota
		db.First(&q, "user_id = ? AND node_id = ?", "u1", node)
		return q
	}
	if q := row("n1"); q.Limit != 100 || q.Source != "plan" {
		t.Fatalf("setup: %+v", q)
	}

	code, out = c.do("PUT", "/plans/"+plan, map[string]any{"name": "同步套餐", "level": 1,
		"nodeLimits": map[string]int64{"n1": 50, "n2": 200}})
	if code != 200 {
		t.Fatalf("update plan: %d %v", code, out)
	}
	if q := row("n1"); q.Limit != 50 || q.Source != "plan" {
		t.Fatalf("synced plan row: %+v", q)
	}
	if q := row("n2"); q.Limit != 555 || q.Source != "" {
		t.Fatalf("manual row must survive the sync: %+v", q)
	}
	var audits []store.AuditLog
	db.Where("action = ?", "plan.node_limits_synced").Find(&audits)
	if len(audits) != 1 || audits[0].Target != "同步套餐" || !strings.Contains(audits[0].Detail, "n1") {
		t.Fatalf("summary audits: %+v", audits)
	}
	// Over the new cap, the node cuts the user off (and only that node).
	db.Model(&store.UserNodeQuota{}).Where("user_id = ? AND node_id = ?", "u1", "n1").Update("used", 60)
	capped, _ := s.nodeQuotaUsers("n1")
	if !capped["u1"] {
		t.Fatal("user over the synced cap is not cut off n1")
	}
	if defs := planNodeLimits(db, plan); defs["n1"] != 50 || defs["n2"] != 200 || len(defs) != 2 {
		t.Fatalf("stored definitions: %v", defs)
	}
}

// TestPlanNodeLimitsSaveValidation: negative caps are refused, caps on
// nodes outside the plan's reach are dropped, a zero cap stores no row,
// and re-saving the same definitions does not re-sync or re-audit.
func TestPlanNodeLimitsSaveValidation(t *testing.T) {
	s, _, c := newAdminClient(t)
	s.lic.Store(&licenseState{st: license.State{Plan: "pro", Features: []string{license.FeaturePlanAddons}}})
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "n1", Address: "203.0.113.9", Level: 1, TrafficRate: 1})
	db.Create(&store.Node{ID: "nfar", Name: "nfar", Address: "203.0.113.10", Level: 9, TrafficRate: 1})

	if code, out := c.do("POST", "/plans", map[string]any{"name": "负数套餐", "level": 1,
		"nodeLimits": map[string]int64{"n1": -1}}); code != 400 {
		t.Fatalf("negative cap: %d %v", code, out)
	}
	code, out := c.do("POST", "/plans", map[string]any{"name": "校验套餐", "level": 1,
		"nodeLimits": map[string]int64{"n1": 100, "nfar": 100}})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	plan := out["id"].(string)
	if defs := planNodeLimits(db, plan); len(defs) != 1 || defs["n1"] != 100 {
		t.Fatalf("out-of-reach cap stored: %v", defs)
	}
	// Zero means unlimited: no row.
	code, out = c.do("PUT", "/plans/"+plan, map[string]any{"name": "校验套餐", "level": 1,
		"nodeLimits": map[string]int64{"n1": 0}})
	if code != 200 {
		t.Fatalf("zero update: %d %v", code, out)
	}
	if defs := planNodeLimits(db, plan); len(defs) != 0 {
		t.Fatalf("zero cap stored a row: %v", defs)
	}
	// Saving the identical (empty) definition set again is a no-op: the
	// only definition-change audit is the one from clearing n1 above.
	code, _ = c.do("PUT", "/plans/"+plan, map[string]any{"name": "校验套餐", "level": 1,
		"nodeLimits": map[string]int64{}})
	if code != 200 {
		t.Fatalf("no-op update: %d", code)
	}
	var n int64
	db.Model(&store.AuditLog{}).Where("action IN ?", []string{"plan.node_limits_changed", "plan.node_limits_synced"}).Count(&n)
	if n != 2 { // create (n1 set) + clear (n1 dropped); the no-op adds none
		t.Fatalf("definition audits = %d, want 2", n)
	}
}

// TestPlanNodeLimitsNeedLicense: without the plan-addons feature, changing
// caps is refused (402) while saving anything else about the plan is not.
func TestPlanNodeLimitsNeedLicense(t *testing.T) {
	s, _, c := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "n1", Address: "203.0.113.9", Level: 1, TrafficRate: 1})
	code, out := c.do("POST", "/plans", map[string]any{"name": "社区套餐", "level": 1})
	if code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	plan := out["id"].(string)
	if proBuild {
		// A pro test build carries no license keys (release builds embed
		// them via ldflags), so licensing is unenforced and every feature
		// is open: the cap change goes through and is stored. The refusal
		// is asserted below in community builds, like the node-rates gate
		// in TestPackLifecycle; the licensed behaviour is covered by the
		// other tests in this file.
		if code, out := c.do("PUT", "/plans/"+plan, map[string]any{"name": "社区套餐", "level": 1,
			"nodeLimits": map[string]int64{"n1": 100}}); code != 200 {
			t.Fatalf("cap change in unenforced pro build: %d %v", code, out)
		}
		if defs := planNodeLimits(db, plan); len(defs) != 1 || defs["n1"] != 100 {
			t.Fatalf("cap definitions not stored: %v", defs)
		}
		if code, out := c.do("PUT", "/plans/"+plan, map[string]any{"name": "社区套餐改名", "level": 1}); code != 200 {
			t.Fatalf("unrelated save blocked: %d %v", code, out)
		}
		// Re-sending the definitions unchanged is not a change.
		if code, _ := c.do("PUT", "/plans/"+plan, map[string]any{"name": "社区套餐改名", "level": 1,
			"nodeLimits": map[string]int64{"n1": 100}}); code != 200 {
			t.Fatalf("unchanged definitions blocked: %d", code)
		}
		return
	}
	if code, _ := c.do("PUT", "/plans/"+plan, map[string]any{"name": "社区套餐", "level": 1,
		"nodeLimits": map[string]int64{"n1": 100}}); code != 402 {
		t.Fatalf("cap change without a licence: %d", code)
	}
	if defs := planNodeLimits(db, plan); len(defs) != 0 {
		t.Fatalf("refused change stored definitions: %v", defs)
	}
	if code, out := c.do("PUT", "/plans/"+plan, map[string]any{"name": "社区套餐改名", "level": 1}); code != 200 {
		t.Fatalf("unrelated save blocked: %d %v", code, out)
	}
	// Re-sending the (empty) definitions unchanged is not a change.
	if code, _ := c.do("PUT", "/plans/"+plan, map[string]any{"name": "社区套餐改名", "level": 1,
		"nodeLimits": map[string]int64{}}); code != 200 {
		t.Fatalf("unchanged definitions blocked: %d", code)
	}
}

// TestNodeQuotaSourceRules: an admin setting a cap takes the row over
// (plan → manual, audited as such); pack-only edits leave the source
// alone; and a plan row deleted wholesale is materialised again by the
// next sync.
func TestNodeQuotaSourceRules(t *testing.T) {
	s, _, c := newAdminClient(t)
	db := s.st.DB
	db.Create(&store.Node{ID: "n1", Name: "n1", Address: "203.0.113.9", Level: 1, TrafficRate: 1})
	db.Create(&store.Group{ID: "p1", Name: "来源套餐", Plan: true, Level: 1})
	db.Create(&store.PlanNodeLimit{PlanID: "p1", NodeID: "n1", Limit: 100})
	_, u := c.do("POST", "/users", map[string]any{"username": "alice"})
	uid := u["id"].(string)
	db.Create(&store.UserNodeQuota{UserID: uid, NodeID: "n1", Limit: 100, Source: "plan"})
	row := func() store.UserNodeQuota {
		var q store.UserNodeQuota
		db.First(&q, "user_id = ? AND node_id = ?", uid, "n1")
		return q
	}
	// Pack-only: the row stays the plan's.
	if code, out := c.do("PUT", "/users/"+uid+"/node-quotas/n1", map[string]any{"addExtra": 50}); code != 200 {
		t.Fatalf("pack put: %d %v", code, out)
	}
	if q := row(); q.Source != "plan" || q.Extra != 50 || q.Limit != 100 {
		t.Fatalf("pack edit changed the source: %+v", q)
	}
	// Setting a cap by hand takes the row over.
	if code, out := c.do("PUT", "/users/"+uid+"/node-quotas/n1", map[string]any{"limit": 80}); code != 200 {
		t.Fatalf("cap put: %d %v", code, out)
	}
	if q := row(); q.Source != "manual" || q.Limit != 80 || q.Extra != 50 {
		t.Fatalf("takeover: %+v", q)
	}
	var a store.AuditLog
	db.Where("action = ?", "user.node_quota").Order("id DESC").First(&a)
	if !strings.Contains(a.Detail, "由套餐下发改为手工") {
		t.Fatalf("takeover not in the audit detail: %q", a.Detail)
	}
	// Wholesale delete, then a sync re-materialises the plan's cap.
	if code, _ := c.do("DELETE", "/users/"+uid+"/node-quotas/n1", nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	var p store.Group
	db.First(&p, "id = ?", "p1")
	db.Model(&store.User{}).Where("id = ?", uid).Update("plan_id", "p1")
	if _, _, failed, _ := s.syncPlanNodeLimits(&p, planNodeLimits(db, "p1")); failed != 0 {
		t.Fatal("sync failed")
	}
	if q := row(); q.Limit != 100 || q.Source != "plan" {
		t.Fatalf("re-materialised row: %+v", q)
	}
}
