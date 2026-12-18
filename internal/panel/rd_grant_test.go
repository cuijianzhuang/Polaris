package panel

import (
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Remote desktop direct grants (design remote-desktop §5, the R0
// admin tail): applyRDGrant follows applyGameGrant's discipline —
// plan-managed entitlements are read-only until converted, the cap
// is validated by the same helper the plan editor uses, switching
// off revokes — and the updateUser API persists the grant with
// rd_source='grant' plus an rd.grant_update audit row.

func TestRDGrantValidationAndConvert(t *testing.T) {
	usr := &store.User{Username: "host",
		RDEntitlement: store.RDEntitlement{RDEnabled: true, RDMaxSessions: 3},
		RDSource:      "plan"}

	// A plan-managed entitlement refuses a direct edit without
	// conversion, exactly like the game grant.
	four := 4
	if _, err := applyRDGrant(usr, &userRDReq{MaxSessions: &four}); err == nil {
		t.Fatal("grant over a plan-managed entitlement without convert was accepted")
	}
	if _, err := applyRDGrant(usr, &userRDReq{MaxSessions: &four, Convert: true}); err != nil {
		t.Fatalf("converted grant: %v", err)
	}
	if usr.RDSource != "grant" || usr.RDMaxSessions != 4 || !usr.RDEnabled {
		t.Fatalf("converted grant: source %q max %d enabled %v", usr.RDSource, usr.RDMaxSessions, usr.RDEnabled)
	}

	// The cap validation is the plan template's own: 0–64.
	over := 65
	if _, err := applyRDGrant(usr, &userRDReq{MaxSessions: &over}); err == nil {
		t.Fatal("max sessions 65 accepted")
	}
	neg := -1
	if _, err := applyRDGrant(usr, &userRDReq{MaxSessions: &neg}); err == nil {
		t.Fatal("max sessions -1 accepted")
	}
	zero := 0
	if _, err := applyRDGrant(usr, &userRDReq{MaxSessions: &zero}); err != nil {
		t.Fatalf("max sessions 0 (design default) rejected: %v", err)
	}
	if usr.RDMaxSessions != 0 {
		t.Fatalf("max sessions after 0 grant: %d", usr.RDMaxSessions)
	}

	// Expiry: a value sets it, an explicit null clears it back to
	// following the account expiry, an absent field leaves it.
	exp := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	expP := &exp
	if _, err := applyRDGrant(usr, &userRDReq{ExpireAt: &expP}); err != nil {
		t.Fatalf("set expiry: %v", err)
	}
	if usr.RDExpireAt == nil || !usr.RDExpireAt.Equal(exp) {
		t.Fatalf("expiry after set: %v", usr.RDExpireAt)
	}
	var nilExp *time.Time
	if _, err := applyRDGrant(usr, &userRDReq{ExpireAt: &nilExp}); err != nil {
		t.Fatalf("clear expiry: %v", err)
	}
	if usr.RDExpireAt != nil {
		t.Fatalf("expiry after null: %v", usr.RDExpireAt)
	}

	// Switching off revokes: the entitlement and its source clear
	// together, and userRDAllowed agrees.
	off := false
	detail, err := applyRDGrant(usr, &userRDReq{Enabled: &off})
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if usr.RDSource != "" || usr.RDEnabled {
		t.Fatalf("revoked grant kept source %q enabled %v", usr.RDSource, usr.RDEnabled)
	}
	if userRDAllowed(usr, time.Now()) {
		t.Fatal("revoked grant still allows sessions")
	}
	if detail == "" {
		t.Fatal("revoke returned no audit detail")
	}
}

func TestRDGrantAPI(t *testing.T) {
	s, _, c := newAdminClient(t)
	code, out := c.do("POST", "/users", map[string]any{"username": "rduser"})
	if code != 201 {
		t.Fatalf("create user: %d %v", code, out)
	}
	uid := out["id"].(string)

	// Grant through the user API: lands as rd_source='grant' with
	// the requested cap, and writes the audit row.
	code, out = c.do("PUT", "/users/"+uid, map[string]any{"username": "rduser",
		"rd": map[string]any{"enabled": true, "maxSessions": 4}})
	if code != 200 {
		t.Fatalf("grant: %d %v", code, out)
	}
	if out["rd_source"] != "grant" || out["rd_enabled"] != true || out["rd_max_sessions"] != float64(4) {
		t.Fatalf("grant result: source %v enabled %v max %v", out["rd_source"], out["rd_enabled"], out["rd_max_sessions"])
	}
	var u store.User
	s.st.DB.First(&u, "id = ?", uid)
	if u.RDSource != "grant" || !u.RDEnabled || u.RDMaxSessions != 4 {
		t.Fatalf("stored grant: %+v", u.RDEntitlement)
	}
	if !userRDAllowed(&u, time.Now()) {
		t.Fatal("stored grant does not allow sessions")
	}
	var audits []store.AuditLog
	s.st.DB.Where("action = ?", "rd.grant_update").Find(&audits)
	if len(audits) != 1 {
		t.Fatalf("grant audits: %d", len(audits))
	}

	// An out-of-range cap is refused before anything is written.
	code, out = c.do("PUT", "/users/"+uid, map[string]any{"username": "rduser",
		"rd": map[string]any{"maxSessions": 65}})
	if code != 400 {
		t.Fatalf("cap 65: %d %v", code, out)
	}
	s.st.DB.First(&u, "id = ?", uid)
	if u.RDMaxSessions != 4 {
		t.Fatalf("cap after refused write: %d", u.RDMaxSessions)
	}

	// A plan-managed entitlement (as applyPlan would leave it)
	// refuses a direct edit without convert, then converts.
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", uid).Updates(map[string]any{
		"rd_source": "plan", "rd_max_sessions": 3,
	}).Error; err != nil {
		t.Fatal(err)
	}
	code, out = c.do("PUT", "/users/"+uid, map[string]any{"username": "rduser",
		"rd": map[string]any{"maxSessions": 5}})
	if code != 400 {
		t.Fatalf("edit over plan-managed: %d %v", code, out)
	}
	code, out = c.do("PUT", "/users/"+uid, map[string]any{"username": "rduser",
		"rd": map[string]any{"maxSessions": 5, "convert": true}})
	if code != 200 || out["rd_source"] != "grant" || out["rd_max_sessions"] != float64(5) {
		t.Fatalf("convert: %d %v", code, out)
	}

	// Revoke through the same group: source clears, and the audit
	// trail grows by the revocation entry.
	code, out = c.do("PUT", "/users/"+uid, map[string]any{"username": "rduser",
		"rd": map[string]any{"enabled": false}})
	if code != 200 || out["rd_source"] != "" || out["rd_enabled"] != false {
		t.Fatalf("revoke: %d %v", code, out)
	}
	s.st.DB.Where("action = ?", "rd.grant_update").Find(&audits)
	if len(audits) != 3 {
		t.Fatalf("audits after grant+convert+revoke: %d", len(audits))
	}

	// The admin ledger endpoint the sessions page consumes answers
	// with the shared envelope.
	code, out = c.do("GET", "/rd-sessions?limit=20&offset=0", nil)
	if code != 200 {
		t.Fatalf("rd-sessions: %d %v", code, out)
	}
	if _, ok := out["items"]; !ok {
		t.Fatalf("rd-sessions envelope: %v", out)
	}
	if _, ok := out["total"]; !ok {
		t.Fatalf("rd-sessions envelope missing total: %v", out)
	}
}
