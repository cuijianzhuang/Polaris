package panel

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/cuijianzhuang/polaris/internal/sub"
)

// Plan-level per-node traffic caps (design plan-node-limits): a plan only
// defines caps (store.PlanNodeLimit); they take effect by materialising
// into the existing UserNodeQuota rows, so metering, cap cut-off, period
// resets and the subscription page all stay on the old rails. A quota row
// carries a Source: "plan" rows belong to the plan and are reconciled on
// every plan application and plan edit; manual rows (an admin's per-user
// setting) are never overwritten by the plan.

// planNodeLimits reads a plan's per-node traffic caps (non-zero rows only).
func planNodeLimits(db *gorm.DB, planID string) map[string]int64 {
	var rs []store.PlanNodeLimit
	db.Where("plan_id = ?", planID).Find(&rs)
	out := map[string]int64{}
	for _, r := range rs {
		out[r.NodeID] = r.Limit
	}
	return out
}

// planReachSet returns the ids of the nodes a plan reaches with the given
// level and direct bindings — the same rule the plan editor renders by:
// a node's own level within 1..level, or a direct binding.
func planReachSet(db *gorm.DB, level int, nodeIDs []string) map[string]bool {
	bound := map[string]bool{}
	for _, id := range nodeIDs {
		bound[id] = true
	}
	var ns []store.Node
	db.Select("id", "level").Find(&ns)
	out := map[string]bool{}
	for _, n := range ns {
		if (n.Level > 0 && n.Level <= level) || bound[n.ID] {
			out[n.ID] = true
		}
	}
	return out
}

// filterPlanNodeLimits applies the save rules of §3.3: only positive caps
// on nodes the plan reaches are definitions; everything else is dropped.
func filterPlanNodeLimits(in map[string]int64, reach map[string]bool) map[string]int64 {
	out := map[string]int64{}
	for node, l := range in {
		if l > 0 && reach[node] {
			out[node] = l
		}
	}
	return out
}

// materializeNodeLimits makes u's plan-sourced node caps exactly the set
// defs (§4.3): plan rows are created, updated and cleared to match, manual
// rows are skipped, and no row's pack (Extra/ExtraUsed) or Used counter is
// ever touched — Used resets only through the existing period paths. It
// returns the node ids whose cap changed.
func materializeNodeLimits(tx *gorm.DB, u *store.User, defs map[string]int64) ([]string, error) {
	var rows []store.UserNodeQuota
	if err := tx.Where("user_id = ?", u.ID).Find(&rows).Error; err != nil {
		return nil, err
	}
	byNode := map[string]*store.UserNodeQuota{}
	for i := range rows {
		byNode[rows[i].NodeID] = &rows[i]
	}
	now := time.Now().UTC()
	var changed []string
	for nodeID, limit := range defs {
		row, ok := byNode[nodeID]
		switch {
		case !ok:
			if err := tx.Create(&store.UserNodeQuota{UserID: u.ID, NodeID: nodeID, Limit: limit, Source: "plan", UpdatedAt: now}).Error; err != nil {
				return nil, err
			}
			changed = append(changed, nodeID)
		case row.Source == "plan" && row.Limit != limit:
			if err := tx.Model(&store.UserNodeQuota{}).Where("user_id = ? AND node_id = ?", u.ID, nodeID).
				Updates(map[string]any{"limit": limit, "updated_at": now}).Error; err != nil {
				return nil, err
			}
			changed = append(changed, nodeID)
		}
		// A manual row wins: the plan never overwrites it.
	}
	for nodeID, row := range byNode {
		if row.Source != "plan" {
			continue
		}
		if _, ok := defs[nodeID]; ok {
			continue
		}
		// The plan no longer caps this node: clear the cap and hand the
		// row back to manual ownership. The row itself stays — it may
		// carry a traffic pack the admin gave.
		if err := tx.Model(&store.UserNodeQuota{}).Where("user_id = ? AND node_id = ?", u.ID, nodeID).
			Updates(map[string]any{"limit": 0, "source": "", "updated_at": now}).Error; err != nil {
			return nil, err
		}
		changed = append(changed, nodeID)
	}
	return changed, nil
}

// syncPlanNodeLimits pushes a plan's node-cap definitions to the users
// already on it (§4.2). Each user is reconciled in its own transaction so
// one failure does not roll back the rest; failures are counted for the
// caller's summary audit. It reports how many users the plan has, how many
// of them actually changed, how many failed, and the nodes touched.
func (s *Server) syncPlanNodeLimits(plan *store.Group, defs map[string]int64) (onPlan, affected, failed int, changedNodes []string) {
	var users []store.User
	s.st.DB.Where("plan_id = ?", plan.ID).Find(&users)
	onPlan = len(users)
	seen := map[string]bool{}
	for i := range users {
		u := users[i]
		var changed []string
		err := s.st.DB.Transaction(func(tx *gorm.DB) error {
			var err error
			changed, err = materializeNodeLimits(tx, &u, defs)
			return err
		})
		if err != nil {
			failed++
			s.log.Warn("sync plan node limits", "plan", plan.Name, "user", u.Username, "err", err)
			continue
		}
		if len(changed) > 0 {
			affected++
		}
		for _, n := range changed {
			if !seen[n] {
				seen[n] = true
				changedNodes = append(changedNodes, n)
			}
		}
	}
	return onPlan, affected, failed, changedNodes
}

// nodeNames resolves node ids to display names for audit/detail strings.
func nodeNames(db *gorm.DB, ids []string) map[string]string {
	out := map[string]string{}
	if len(ids) == 0 {
		return out
	}
	var ns []store.Node
	db.Select("id", "name").Where("id IN ?", ids).Find(&ns)
	for _, n := range ns {
		out[n.ID] = n.Name
	}
	return out
}

func capText(v int64) string {
	if v <= 0 {
		return "不限"
	}
	return sub.HumanBytes(v)
}

// nodeLimitChanges describes per-node cap changes between two definition
// sets, for the sync audit: "节点名 旧 → 新", absent = 不限.
func nodeLimitChanges(db *gorm.DB, old, new map[string]int64) string {
	ids := map[string]bool{}
	for id := range old {
		ids[id] = true
	}
	for id := range new {
		ids[id] = true
	}
	list := make([]string, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	names := nodeNames(db, list)
	sortNodesByName(list, names)
	parts := make([]string, 0, len(list))
	for _, id := range list {
		name := names[id]
		if name == "" {
			name = id
		}
		parts = append(parts, fmt.Sprintf("%s %s → %s", name, capText(old[id]), capText(new[id])))
	}
	return strings.Join(parts, "、")
}

// nodeLimitDetail lists a plan's caps for the applyPlan detail string:
// "节点名 上限、…" over the non-empty definitions.
func nodeLimitDetail(db *gorm.DB, defs map[string]int64) string {
	list := make([]string, 0, len(defs))
	for id := range defs {
		list = append(list, id)
	}
	names := nodeNames(db, list)
	sortNodesByName(list, names)
	parts := make([]string, 0, len(list))
	for _, id := range list {
		name := names[id]
		if name == "" {
			name = id
		}
		parts = append(parts, name+" "+sub.HumanBytes(defs[id]))
	}
	return strings.Join(parts, "、")
}

// sortNodesByName orders node ids by display name (id as tiebreak), so
// audit and detail strings are deterministic.
func sortNodesByName(ids []string, names map[string]string) {
	slices.SortFunc(ids, func(a, b string) int {
		if c := strings.Compare(names[a], names[b]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
}
