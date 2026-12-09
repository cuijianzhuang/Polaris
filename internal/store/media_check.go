package store

import (
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// NodeMediaCheck is the latest streaming/AI unlock verdict for one node
// and address family (design docs/design/media-unlock-check.md D5). One
// row per (node, family), overwritten by every check; runtime
// observation data like NodeRouteTrace — excluded from configuration
// backups and deleted together with its node.
type NodeMediaCheck struct {
	NodeID     string                                    `gorm:"primaryKey;size:32" json:"nodeId"`
	Family     string                                    `gorm:"primaryKey;size:8" json:"family"` // v4 / v6
	ExitIP     string                                    `gorm:"size:45" json:"exitIp,omitempty"`
	Services   JSON[map[string]model.MediaServiceResult] `json:"services"`
	CheckedAt  time.Time                                 `json:"checkedAt"`
	DurationMs int64                                     `json:"durationMs"`
}
