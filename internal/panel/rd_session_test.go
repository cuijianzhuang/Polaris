package panel

import (
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Remote desktop R0 (design docs/design/remote-desktop.md §5/§10):
// plan entitlement materialisation, the session state machine over
// the C0 control plane, the §10 check order, consent grades, lazy
// convergence (30s timeout, entitlement loss) and the admin ledger.

// rdCast is one registered self-built device in the RD tests.
type rdCast struct {
	userID, token, deviceID string
}

// rdFixture builds the C0 fixture (WG inbound, c2c on) and
// registers one client device each for alice and bob. The base for
// device calls is the apiClient's (it carries the API prefix);
// wgClientFixture's own base return is the bare server URL.
func rdFixture(t *testing.T) (*Server, string, *apiClient, rdCast, rdCast) {
	t.Helper()
	s, _, c, aliceID, bobID, _ := wgClientFixture(t)
	base := c.base
	aTok, aDev, _ := wgRegisterDevice(t, c, aliceID, "alice-pc")
	bTok, bDev, _ := wgRegisterDevice(t, c, bobID, "bob-pc")
	return s, base, c,
		rdCast{aliceID, aTok, aDev},
		rdCast{bobID, bTok, bDev}
}

func rdGrant(t *testing.T, s *Server, userID string, maxSessions int) {
	t.Helper()
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", userID).Updates(map[string]any{
		"rd_enabled": true, "rd_max_sessions": maxSessions,
		"rd_source": "plan", "rd_expire_at": nil,
	}).Error; err != nil {
		t.Fatal(err)
	}
}

func rdSetHost(t *testing.T, base string, host rdCast, body map[string]any) (int, map[string]any) {
	t.Helper()
	return wgDevDo(t, base, host.token, "POST", "/wg-client/rd/settings", body)
}

func rdInitiate(t *testing.T, base string, ctl rdCast, hostUserID, hostDeviceID string, extra map[string]any) (int, map[string]any) {
	t.Helper()
	body := map[string]any{"hostUserId": hostUserID, "hostDeviceId": hostDeviceID}
	for k, v := range extra {
		body[k] = v
	}
	return wgDevDo(t, base, ctl.token, "POST", "/wg-client/rd/sessions", body)
}

func rdInbox(t *testing.T, base string, dev rdCast) map[string]any {
	t.Helper()
	code, out := wgDevDo(t, base, dev.token, "GET", "/wg-client/rd/inbox?wait=0", nil)
	if code != 200 {
		t.Fatalf("inbox: %d %v", code, out)
	}
	return out
}

// rdEvent finds one inbox event by session id and type ("" = any).
func rdEvent(inbox map[string]any, sessionID, typ string) map[string]any {
	events, _ := inbox["events"].([]any)
	for _, e := range events {
		em, _ := e.(map[string]any)
		sess, _ := em["session"].(map[string]any)
		if sess["id"] == sessionID && (typ == "" || em["type"] == typ) {
			return em
		}
	}
	return nil
}

func rdSessionRow(t *testing.T, s *Server, id string) store.RDSession {
	t.Helper()
	var row store.RDSession
	if err := s.st.DB.First(&row, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func TestRDPlanEntitlementMaterializes(t *testing.T) {
	s, _, c, aliceID, _, _ := wgClientFixture(t)
	var u store.User
	if err := s.st.DB.First(&u, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if userRDAllowed(&u, time.Now()) {
		t.Fatal("fresh user must not be RD-entitled")
	}
	p := &store.Group{ID: "plan-rd", Name: "plan-rd", Plan: true, Days: 30,
		RDEntitlement: store.RDEntitlement{RDEnabled: true, RDMaxSessions: 3}}
	if err := s.st.DB.Create(p).Error; err != nil {
		t.Fatal(err)
	}
	applyPlanTx(t, s, &u, p, false, time.Now())
	var after store.User
	if err := s.st.DB.First(&after, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if after.RDSource != "plan" || !after.RDEnabled || after.RDMaxSessions != 3 {
		t.Fatalf("materialised entitlement wrong: %+v", after.RDEntitlement)
	}
	if after.RDExpireAt == nil {
		t.Fatal("RDExpireAt must follow the plan expiry")
	}
	if !userRDAllowed(&after, time.Now()) {
		t.Fatal("user on an RD plan must be allowed")
	}
	if got := rdMaxSessions(&after); got != 3 {
		t.Fatalf("cap = %d, want 3", got)
	}
	// A plan without RD clears the entitlement wholesale.
	p2 := &store.Group{ID: "plan-plain", Name: "plan-plain", Plan: true, Days: 30}
	if err := s.st.DB.Create(p2).Error; err != nil {
		t.Fatal(err)
	}
	applyPlanTx(t, s, &after, p2, false, time.Now())
	var cleared store.User
	if err := s.st.DB.First(&cleared, "id = ?", aliceID).Error; err != nil {
		t.Fatal(err)
	}
	if cleared.RDSource != "" || cleared.RDEnabled || userRDAllowed(&cleared, time.Now()) {
		t.Fatalf("plain plan must clear RD entitlement: %+v", cleared.RDEntitlement)
	}
	// The 0-in-template default resolves to the design's 2.
	zero := &store.User{RDEntitlement: store.RDEntitlement{RDEnabled: true}, RDSource: "plan"}
	if got := rdMaxSessions(zero); got != defaultRDMaxSessions {
		t.Fatalf("default cap = %d, want %d", got, defaultRDMaxSessions)
	}
	if err := validRDEntitlement(&store.RDEntitlement{RDMaxSessions: -1}); err == nil {
		t.Fatal("negative cap must fail validation")
	}
	_ = c
}

func TestRDSettingsDefaultsAndPasswordGate(t *testing.T) {
	_, base, _, _, bob := rdFixture(t)
	code, out := wgDevDo(t, base, bob.token, "GET", "/wg-client/rd/settings", nil)
	if code != 200 || out["allowHost"] != false || out["consentMode"] != "confirm" || out["hasAccessPassword"] != false {
		t.Fatalf("default settings wrong: %d %v", code, out)
	}
	// Password grade without a password is refused.
	if code, out := rdSetHost(t, base, bob, map[string]any{"consentMode": "password"}); code != 400 {
		t.Fatalf("password grade without password: %d %v", code, out)
	}
	code, out = rdSetHost(t, base, bob, map[string]any{
		"consentMode": "password", "accessPassword": "desk-pass-1", "allowHost": true,
	})
	if code != 200 || out["hasAccessPassword"] != true || out["consentMode"] != "password" || out["allowHost"] != true {
		t.Fatalf("settings update wrong: %d %v", code, out)
	}
}

func TestRDConfirmFlowEndToEnd(t *testing.T) {
	s, base, c, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	if code, out := rdSetHost(t, base, bob, map[string]any{"allowHost": true}); code != 200 {
		t.Fatalf("host declare: %d %v", code, out)
	}
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	if code != 200 || out["status"] != "pending" || out["consentMode"] != "confirm" || out["path"] != "" {
		t.Fatalf("initiate: %d %v", code, out)
	}
	sid := out["id"].(string)
	// The host's inbox carries the request; the controller's does not.
	if ev := rdEvent(rdInbox(t, base, bob), sid, "session_request"); ev == nil {
		t.Fatal("host inbox missing session_request")
	}
	if ev := rdEvent(rdInbox(t, base, alice), sid, ""); ev != nil {
		t.Fatalf("controller inbox must not echo its own pending request: %v", ev)
	}
	// Host accepts.
	code, out = wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/respond", map[string]any{"accept": true})
	if code != 200 || out["status"] != "accepted" || out["startedAt"] == nil {
		t.Fatalf("respond: %d %v", code, out)
	}
	// The controller learns the outcome from its inbox.
	ev := rdEvent(rdInbox(t, base, alice), sid, "session_update")
	if ev == nil || ev["session"].(map[string]any)["status"] != "accepted" {
		t.Fatalf("controller inbox missing acceptance: %v", ev)
	}
	// Path report (WG direct), then the host ends the session.
	code, out = wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+sid+"/report", map[string]any{"path": "wg-direct"})
	if code != 200 || out["path"] != "wg-direct" {
		t.Fatalf("report: %d %v", code, out)
	}
	code, out = wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/end", map[string]any{})
	if code != 200 || out["status"] != "ended" || out["endedAt"] == nil {
		t.Fatalf("end: %d %v", code, out)
	}
	// The ledger (= audit) holds the whole story, admin-visible.
	code, list := c.do("GET", "/rd-sessions?userId="+alice.userID, nil)
	if code != 200 || list["total"].(float64) != 1 {
		t.Fatalf("admin list: %d %v", code, list)
	}
	item := list["items"].([]any)[0].(map[string]any)
	if item["status"] != "ended" || item["path"] != "wg-direct" || item["hostUsername"] != "bob" {
		t.Fatalf("ledger row wrong: %v", item)
	}
	if row := rdSessionRow(t, s, sid); row.Status != "ended" || !row.Presented {
		t.Fatalf("stored row wrong: %+v", row)
	}
}

func TestRDHostRejectAndTimeout(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})

	// Host rejection.
	_, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	sid := out["id"].(string)
	code, out := wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/respond", map[string]any{"accept": false})
	if code != 200 || out["status"] != "rejected" || out["reason"] != "host_rejected" {
		t.Fatalf("reject: %d %v", code, out)
	}

	// A request left unanswered for over 30s times out lazily: the
	// host's late answer meets the converged timeout state.
	_, out = rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	sid = out["id"].(string)
	if err := s.st.DB.Model(&store.RDSession{}).Where("id = ?", sid).
		Update("created_at", time.Now().Add(-31*time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	code, out = wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/respond", map[string]any{"accept": true})
	if code != 409 || out["code"] != "session_timeout" {
		t.Fatalf("late respond: %d %v", code, out)
	}
	if row := rdSessionRow(t, s, sid); row.Status != "timeout" || row.Reason != "consent_timeout" {
		t.Fatalf("timeout row wrong: %+v", row)
	}
	ev := rdEvent(rdInbox(t, base, alice), sid, "session_update")
	if ev == nil || ev["session"].(map[string]any)["status"] != "timeout" {
		t.Fatalf("controller inbox missing timeout: %v", ev)
	}
}

func TestRDEntitlementMatrix(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})

	// Neither entitled: the controller check fires first.
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	if code != 403 || out["code"] != "controller_not_entitled" {
		t.Fatalf("no-entitlement initiate: %d %v", code, out)
	}
	// The refusal is on the ledger but was never presented to the
	// host — its inbox stays clean.
	var rej store.RDSession
	if err := s.st.DB.Where("controller_user_id = ?", alice.userID).
		Order("created_at DESC").First(&rej).Error; err != nil {
		t.Fatal(err)
	}
	if rej.Status != "rejected" || rej.Presented || rej.Reason != "controller_not_entitled" {
		t.Fatalf("rejection row wrong: %+v", rej)
	}
	if ev := rdEvent(rdInbox(t, base, bob), rej.ID, ""); ev != nil {
		t.Fatalf("pre-check rejection leaked to host inbox: %v", ev)
	}

	// Only the controller entitled: the host check fires.
	rdGrant(t, s, alice.userID, 0)
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil); code != 403 || out["code"] != "host_not_entitled" {
		t.Fatalf("host-not-entitled initiate: %d %v", code, out)
	}

	// Both entitled but the host account is disabled.
	rdGrant(t, s, bob.userID, 0)
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", bob.userID).Update("status", "disabled").Error; err != nil {
		t.Fatal(err)
	}
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil); code != 403 || out["code"] != "account_disabled" {
		t.Fatalf("disabled-host initiate: %d %v", code, out)
	}
}

func TestRDConcurrencyLimit(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 1) // the controller's cap is 1
	rdGrant(t, s, bob.userID, 0)
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil); code != 200 {
		t.Fatalf("first initiate: %d %v", code, out)
	}
	// The still-pending first request already counts.
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	if code != 429 || out["code"] != "concurrency_limit" {
		t.Fatalf("second initiate: %d %v", code, out)
	}
}

// An accepted session whose controller vanished without ending it
// must not hold the slot against a retry at the same host device.
func TestRDSupersedeZombieAccepted(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 1)
	rdGrant(t, s, bob.userID, 0)
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	if code != 200 {
		t.Fatalf("first initiate: %d %v", code, out)
	}
	sid := out["id"].(string)
	if code, out := wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/respond", map[string]any{"accept": true}); code != 200 {
		t.Fatalf("accept: %d %v", code, out)
	}
	// Retry at the same host: supersedes the zombie, no 429.
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil); code != 200 {
		t.Fatalf("retry initiate: %d %v", code, out)
	}
	if row := rdSessionRow(t, s, sid); row.Status != "ended" || row.Reason != "superseded" {
		t.Fatalf("zombie row wrong: %+v", row)
	}
}

func TestRDHostRemoteOffAndUnreachable(t *testing.T) {
	s, base, c, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	// Bob never declared anything: remote-off rejection.
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil); code != 403 || out["code"] != "host_remote_off" {
		t.Fatalf("undeclared host: %d %v", code, out)
	}
	// Explicitly off is the same refusal.
	rdSetHost(t, base, bob, map[string]any{"allowHost": false})
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil); code != 403 || out["code"] != "host_remote_off" {
		t.Fatalf("off host: %d %v", code, out)
	}
	// Dave is RD-entitled and willing, but holds no carriage
	// authorisation at all: unreachable.
	_, dave := c.do("POST", "/users", map[string]any{"username": "dave", "email": "dave@example.com"})
	daveID := dave["id"].(string)
	dTok, dDev, _ := wgRegisterDevice(t, c, daveID, "dave-pc")
	rdGrant(t, s, daveID, 0)
	if code, out := wgDevDo(t, base, dTok, "POST", "/wg-client/rd/settings", map[string]any{"allowHost": true}); code != 200 {
		t.Fatalf("dave declare: %d %v", code, out)
	}
	if code, out := rdInitiate(t, base, alice, daveID, dDev, nil); code != 403 || out["code"] != "host_not_reachable" {
		t.Fatalf("unreachable host: %d %v", code, out)
	}
}

func TestRDPasswordConsent(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost": true, "consentMode": "password", "accessPassword": "desk-pass-1",
	})
	// Missing credential, then a wrong one, then the right one:
	// the grade accepts immediately, no pending round-trip.
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil); code != 401 || out["code"] != "access_password_required" {
		t.Fatalf("missing password: %d %v", code, out)
	}
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"accessPassword": "nope"}); code != 401 || out["code"] != "access_password_invalid" {
		t.Fatalf("wrong password: %d %v", code, out)
	}
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"accessPassword": "desk-pass-1"})
	if code != 200 || out["status"] != "accepted" || out["consentMode"] != "password" || out["startedAt"] == nil {
		t.Fatalf("password accept: %d %v", code, out)
	}
	if row := rdSessionRow(t, s, out["id"].(string)); !row.Presented || row.Status != "accepted" {
		t.Fatalf("password session row wrong: %+v", row)
	}
}

func TestRDPasswordLockout(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost": true, "consentMode": "password", "accessPassword": "desk-pass-1",
	})
	for i := 0; i < 5; i++ {
		if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"accessPassword": "nope"}); code != 401 {
			t.Fatalf("strike %d: %d %v", i, code, out)
		}
	}
	// Locked: even the right password is refused for the window.
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"accessPassword": "desk-pass-1"})
	if code != 429 || out["code"] != "access_password_locked" {
		t.Fatalf("lockout: %d %v", code, out)
	}
}

func TestRDTempCodeConsent(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost": true, "consentMode": "tempcode", "tempCode": "246810", "tempCodeMinutes": 10,
	})
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"tempCode": "000000"}); code != 401 || out["code"] != "temp_code_invalid" {
		t.Fatalf("wrong code: %d %v", code, out)
	}
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"tempCode": "246810"})
	if code != 200 || out["status"] != "accepted" || out["consentMode"] != "tempcode" {
		t.Fatalf("code accept: %d %v", code, out)
	}
	// One-time: the same code cannot open a second session.
	wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+out["id"].(string)+"/end", map[string]any{})
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"tempCode": "246810"}); code != 401 || out["code"] != "temp_code_invalid" {
		t.Fatalf("code reuse: %d %v", code, out)
	}
}

func TestRDTerminatedOnEntitlementLoss(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})
	_, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	sid := out["id"].(string)
	if code, out := wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/respond", map[string]any{"accept": true}); code != 200 {
		t.Fatalf("accept: %d %v", code, out)
	}
	// The host's plan entitlement lapses mid-session; the panel
	// terminates at the next signalling touch (the controller's
	// inbox poll) — the design's lazy-delivery contract.
	if err := s.st.DB.Model(&store.User{}).Where("id = ?", bob.userID).Updates(map[string]any{
		"rd_enabled": false, "rd_source": "",
	}).Error; err != nil {
		t.Fatal(err)
	}
	ev := rdEvent(rdInbox(t, base, alice), sid, "session_update")
	if ev == nil {
		t.Fatal("controller inbox missing termination")
	}
	sess := ev["session"].(map[string]any)
	if sess["status"] != "terminated" || sess["reason"] != "entitlement_lost" {
		t.Fatalf("termination wrong: %v", sess)
	}
	if row := rdSessionRow(t, s, sid); row.Status != "terminated" || row.EndedAt == nil {
		t.Fatalf("terminated row wrong: %+v", row)
	}
}

func TestRDHostsList(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	code, out := wgDevDo(t, base, alice.token, "GET", "/wg-client/rd/hosts", nil)
	if code != 200 || len(out["hosts"].([]any)) != 0 {
		t.Fatalf("hosts before declare: %d %v", code, out)
	}
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})
	code, out = wgDevDo(t, base, alice.token, "GET", "/wg-client/rd/hosts", nil)
	hosts := out["hosts"].([]any)
	if code != 200 || len(hosts) != 1 {
		t.Fatalf("hosts after declare: %d %v", code, out)
	}
	h := hosts[0].(map[string]any)
	if h["deviceId"] != bob.deviceID || h["transport"] != "wg" || h["username"] != "bob" {
		t.Fatalf("host entry wrong: %v", h)
	}
	// Presence: the host's token activity drives "online". Bob's
	// declare call just touched his token, so he reads online; age
	// the stamp past the window and he reads offline.
	if h["online"] != true {
		t.Fatalf("host should read online after recent activity: %v", h)
	}
	stale := time.Now().UTC().Add(-30 * time.Minute)
	if err := s.st.DB.Model(&store.WGDeviceToken{}).
		Where("user_id = ? AND device_id = ?", bob.userID, bob.deviceID).
		Update("last_used_at", stale).Error; err != nil {
		t.Fatal(err)
	}
	_, out = wgDevDo(t, base, alice.token, "GET", "/wg-client/rd/hosts", nil)
	if got := out["hosts"].([]any)[0].(map[string]any)["online"]; got != false {
		t.Fatalf("stale host should read offline, got %v", got)
	}
}

func TestRDConnectByID(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	if code, out := rdSetHost(t, base, bob, map[string]any{"allowHost": true}); code != 200 {
		t.Fatalf("host declare: %d %v", code, out)
	}
	// Happy path: alice names only bob's device ID.
	code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/connect", map[string]any{"deviceId": bob.deviceID})
	if code != 200 || out["status"] != "pending" {
		t.Fatalf("connect by id: %d %v", code, out)
	}
	sid := out["id"].(string)
	if ev := rdEvent(rdInbox(t, base, bob), sid, "session_request"); ev == nil {
		t.Fatal("host inbox missing session_request for by-id session")
	}
	// Unknown ID: indistinguishable from a nonexistent device.
	if code, _ := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/connect", map[string]any{"deviceId": "deadbeef"}); code != 404 {
		t.Fatalf("unknown id: got %d, want 404", code)
	}
	// Own device ID: resolves to herself, then the self-check bites.
	if code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/connect", map[string]any{"deviceId": alice.deviceID}); code != 400 {
		t.Fatalf("own id: got %d %v, want 400", code, out)
	}
}
