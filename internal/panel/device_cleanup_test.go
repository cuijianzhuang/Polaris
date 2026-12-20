package panel

import (
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

func TestSweepStaleClientDevices(t *testing.T) {
	s, _, c, aliceID, bobID, _ := wgClientFixture(t)
	_, aliceDev, _ := wgRegisterDevice(t, c, aliceID, "alice-pc")
	bobTok, bobDev, _ := wgRegisterDevice(t, c, bobID, "bob-pc")

	// Bob logs out (device retired, key revoked just now): inside
	// the one-day grace the row stays as history.
	if code, out := wgDevDo(t, c.base, bobTok, "POST", "/wg-client/logout", nil); code != 200 {
		t.Fatalf("logout: %d %v", code, out)
	}
	s.sweepStaleClientDevices()
	if row, err := s.wgKeyRow(bobID, bobDev); err != nil || row == nil {
		t.Fatalf("freshly revoked device purged too early: %v %v", row, err)
	}

	// Backdate the revocation past a day: purged. Alice's live
	// device is untouched.
	old := time.Now().UTC().Add(-25 * time.Hour)
	if err := s.st.DB.Model(&store.UserWGKey{}).
		Where("user_id = ? AND device_id = ?", bobID, bobDev).
		Update("revoked_at", old).Error; err != nil {
		t.Fatal(err)
	}
	s.sweepStaleClientDevices()
	if row, err := s.wgKeyRow(bobID, bobDev); err != nil || row != nil {
		t.Fatalf("stale revoked device not purged: %v %v", row, err)
	}
	if row, err := s.wgKeyRow(aliceID, aliceDev); err != nil || row == nil || row.RevokedAt != nil {
		t.Fatalf("live device harmed: %v %v", row, err)
	}

	// Legacy corpse: live key, token revoked long ago (pre-#749
	// logout). Revoked and purged in one sweep.
	if err := s.st.DB.Model(&store.WGDeviceToken{}).
		Where("user_id = ? AND device_id = ?", aliceID, aliceDev).
		Update("revoked_at", old).Error; err != nil {
		t.Fatal(err)
	}
	s.sweepStaleClientDevices()
	if row, err := s.wgKeyRow(aliceID, aliceDev); err != nil || row != nil {
		t.Fatalf("tokenless legacy device not purged: %v %v", row, err)
	}
}
