package panel

import (
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Unlock traffic accounting (round-2 item 4): agents count egress +
// proxy bytes per source; the health poll folds consecutive
// cumulative snapshots into per-day rows attributed to consumers.

type unlockTrafSnap struct {
	Up      int64               `json:"up"`
	Down    int64               `json:"down"`
	Sources map[string][2]int64 `json:"sources"`
}

func (s *Server) unlockConsumerKeyForIP(backendID, ip string) string {
	// A consumer node whose known IPs include the source.
	var rows []store.NodeUnlock
	s.st.DB.Find(&rows)
	for i := range rows {
		if rows[i].NodeID == backendID {
			continue
		}
		for _, known := range s.nodeKnownIPs(rows[i].NodeID) {
			if known == ip {
				return rows[i].NodeID
			}
		}
	}
	// A public-service authorization.
	var cl store.UnlockClient
	if err := s.st.DB.First(&cl, "backend_node_id = ? AND ip = ?", backendID, ip).Error; err == nil {
		return "user:" + cl.UserID
	}
	return "ip:" + ip
}

func (s *Server) foldUnlockTraffic(backendID string, snap unlockTrafSnap) {
	row := s.nodeUnlockRow(backendID)
	if row == nil {
		return
	}
	var prev unlockTrafSnap
	if row.TrafSeen != "" {
		_ = json.Unmarshal([]byte(row.TrafSeen), &prev)
	}
	day := time.Now().Format("2006-01-02")
	delta := func(cur, old int64) int64 {
		if cur < old {
			return cur // agent restarted; counters reset
		}
		return cur - old
	}
	for ip, cur := range snap.Sources {
		dUp, dDown := delta(cur[0], prev.Sources[ip][0]), delta(cur[1], prev.Sources[ip][1])
		if dUp == 0 && dDown == 0 {
			continue
		}
		key := s.unlockConsumerKeyForIP(backendID, ip)
		rec := store.UnlockTrafficDay{BackendNodeID: backendID, Day: day, ConsumerKey: key, Up: dUp, Down: dDown}
		// The accumulation must reference the target row qualified
		// and the proposed row via EXCLUDED: bare column names are
		// ambiguous in PostgreSQL's ON CONFLICT DO UPDATE (SQLite
		// accepts them, which hid this until the PG CI job ran).
		if err := s.st.DB.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "backend_node_id"}, {Name: "day"}, {Name: "consumer_key"}},
			DoUpdates: clause.Assignments(map[string]any{
				"up":   gorm.Expr("unlock_traffic_days.up + excluded.up"),
				"down": gorm.Expr("unlock_traffic_days.down + excluded.down"),
			}),
		}).Create(&rec).Error; err != nil {
			s.log.Warn("unlock traffic fold failed", "backend", backendID, "consumer", key, "err", err)
		}
	}
	if b, err := json.Marshal(snap); err == nil {
		_ = s.st.DB.Model(&store.NodeUnlock{}).Where("node_id = ?", backendID).
			Update("traf_seen", string(b)).Error
	}
}

// unlockOverview is the admin's one-screen unlock picture: every
// backend with health/version/audience and today's traffic, and
// every consumer's effective routes.
func (s *Server) unlockOverview(c *gin.Context) {
	day := time.Now().Format("2006-01-02")
	var traf []store.UnlockTrafficDay
	s.st.DB.Where("day = ?", day).Order("backend_node_id, consumer_key").Find(&traf)
	trafByBackend := map[string][]store.UnlockTrafficDay{}
	for _, r := range traf {
		trafByBackend[r.BackendNodeID] = append(trafByBackend[r.BackendNodeID], r)
	}
	nameOf := func(id string) string {
		var n store.Node
		if err := s.st.DB.Select("name", "region").First(&n, "id = ?", id).Error; err == nil {
			return n.Name
		}
		return id
	}
	regionOf := func(id string) string {
		var n store.Node
		if err := s.st.DB.Select("region").First(&n, "id = ?", id).Error; err == nil {
			return n.Region
		}
		return ""
	}
	var rows []store.NodeUnlock
	s.st.DB.Find(&rows)
	type backendView struct {
		NodeID      string                   `json:"nodeId"`
		Name        string                   `json:"name"`
		Region      string                   `json:"region,omitempty"`
		ServiceOn   bool                     `json:"serviceOn"`
		Public      bool                     `json:"public"`
		Health      *model.UnlockHealth      `json:"health,omitempty"`
		DomainCount int                      `json:"domainCount"`
		Consumers   int                      `json:"consumers"`
		Clients     int                      `json:"clients"`
		Traffic     []store.UnlockTrafficDay `json:"traffic"`
	}
	type consumerView struct {
		NodeID string           `json:"nodeId"`
		Name   string           `json:"name"`
		Routes map[string]gin.H `json:"routes"`
	}
	backends := []backendView{}
	consumers := []consumerView{}
	for i := range rows {
		r := &rows[i]
		if r.BackendEnabled {
			bv := backendView{NodeID: r.NodeID, Name: nameOf(r.NodeID), Region: regionOf(r.NodeID),
				ServiceOn: !r.Disabled, Public: r.PublicService, DomainCount: len(s.unlockDomains()),
				Traffic: trafByBackend[r.NodeID]}
			if bv.Traffic == nil {
				bv.Traffic = []store.UnlockTrafficDay{}
			}
			if r.Health != "" {
				var h model.UnlockHealth
				if json.Unmarshal([]byte(r.Health), &h) == nil {
					bv.Health = &h
				}
			}
			var cc int64
			s.st.DB.Model(&store.UnlockClient{}).Where("backend_node_id = ?", r.NodeID).Count(&cc)
			bv.Clients = int(cc)
			for j := range rows {
				if rows[j].NodeID == r.NodeID {
					continue
				}
				eff, _ := s.effectiveUnlockRoutes(&rows[j])
				for _, b := range eff {
					if b == r.NodeID {
						bv.Consumers++
						break
					}
				}
			}
			backends = append(backends, bv)
		}
		if eff, fo := s.effectiveUnlockRoutes(r); len(eff) > 0 {
			cv := consumerView{NodeID: r.NodeID, Name: nameOf(r.NodeID), Routes: map[string]gin.H{}}
			for svc, b := range eff {
				cv.Routes[svc] = gin.H{"backend": b, "backendName": nameOf(b), "mode": unlockModeOf(r, svc), "failedOver": fo[svc]}
			}
			consumers = append(consumers, cv)
		}
	}
	sort.Slice(backends, func(a, b int) bool { return backends[a].Name < backends[b].Name })
	sort.Slice(consumers, func(a, b int) bool { return consumers[a].Name < consumers[b].Name })
	c.JSON(http.StatusOK, gin.H{"day": day, "backends": backends, "consumers": consumers})
}
