package panel

import (
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// sweepStaleClientDevices auto-cleans dead self-built-client
// devices so the roster and the device cap do not accumulate
// corpses from login/logout cycles:
//
//   - a client key with no live device token (logged out, or a
//     legacy row from before logout retired the device) is
//     revoked and purged once it has been tokenless for an hour
//     (grace for a registration still in flight);
//   - an already-revoked client key is purged after a day.
//
// Panel-generated (.conf) devices are never touched: they have no
// token concept and stay until the owner revokes them.
func (s *Server) sweepStaleClientDevices() {
	now := time.Now().UTC()
	var keys []store.UserWGKey
	if err := s.st.DB.Where("key_source = ?", "client").Find(&keys).Error; err != nil {
		s.log.Error("device cleanup: list client keys", "err", err)
		return
	}
	if len(keys) == 0 {
		return
	}
	var tokens []store.WGDeviceToken
	if err := s.st.DB.Find(&tokens).Error; err != nil {
		s.log.Error("device cleanup: list tokens", "err", err)
		return
	}
	type tokState struct {
		live       bool
		lastRevoke time.Time
	}
	byDevice := map[string]*tokState{}
	for _, t := range tokens {
		k := t.UserID + "|" + t.DeviceID
		st := byDevice[k]
		if st == nil {
			st = &tokState{}
			byDevice[k] = st
		}
		if t.RevokedAt == nil {
			st.live = true
		} else if t.RevokedAt.After(st.lastRevoke) {
			st.lastRevoke = *t.RevokedAt
		}
	}
	cleaned := 0
	for _, key := range keys {
		st := byDevice[key.UserID+"|"+key.DeviceID]
		switch {
		case key.RevokedAt != nil:
			if now.Sub(*key.RevokedAt) < 24*time.Hour {
				continue
			}
		case st != nil && st.live:
			continue
		default:
			// Tokenless live key: grace from the last token
			// revocation, or from key creation if it never had one.
			since := key.CreatedAt
			if st != nil && !st.lastRevoke.IsZero() {
				since = st.lastRevoke
			}
			if now.Sub(since) < time.Hour {
				continue
			}
			if _, err := s.revokeWGKeyAndRelease(key.UserID, key.DeviceID); err != nil {
				s.log.Error("device cleanup: revoke", "device", key.DeviceID, "err", err)
				continue
			}
		}
		if _, err := s.purgeWGKey(key.UserID, key.DeviceID); err != nil {
			s.log.Error("device cleanup: purge", "device", key.DeviceID, "err", err)
			continue
		}
		cleaned++
		s.audit("system", "user.wg_device_auto_clean", key.UserID,
			"自动清理失效客户端设备 "+key.DeviceID+"（"+key.DeviceName+"）", "")
	}
	if cleaned > 0 {
		s.log.Info("device cleanup: purged stale client devices", "count", cleaned)
	}
}
