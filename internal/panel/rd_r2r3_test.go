package panel

import (
	"strings"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/store"
)

// Remote desktop R2/R3 signalling (design remote-desktop.md §12):
// capability negotiation, multi-display selection / switching,
// the file-transfer proposal ledger, and the v1-host degradation
// contract — all behind the R0 session machinery.

const rdTestSHA = "abababababababababababababababababababababababababababababababab"

func rdCaps(displays []any, fileTransfer, audio bool) map[string]any {
	return map[string]any{
		"displays": displays, "fileTransfer": fileTransfer, "audio": audio,
	}
}

func rdDisplay(id string, w, h int, primary bool) map[string]any {
	return map[string]any{"id": id, "width": w, "height": h, "primary": primary}
}

var rdTwoDisplays = []any{
	rdDisplay("d1", 1920, 1080, true),
	rdDisplay("d2", 2560, 1440, false),
}

// rdAcceptedSession drives a confirm-grade session to accepted.
func rdAcceptedSession(t *testing.T, base string, ctl, host rdCast, extra map[string]any) string {
	t.Helper()
	code, out := rdInitiate(t, base, ctl, host.userID, host.deviceID, extra)
	if code != 200 {
		t.Fatalf("initiate: %d %v", code, out)
	}
	sid := out["id"].(string)
	if out["status"] == "pending" {
		code, out = wgDevDo(t, base, host.token, "POST", "/wg-client/rd/sessions/"+sid+"/respond", map[string]any{"accept": true})
		if code != 200 || out["status"] != "accepted" {
			t.Fatalf("respond: %d %v", code, out)
		}
	}
	return sid
}

func rdTransferEvent(inbox map[string]any, transferID string) map[string]any {
	events, _ := inbox["events"].([]any)
	for _, e := range events {
		em, _ := e.(map[string]any)
		if em["type"] != "transfer_update" {
			continue
		}
		tr, _ := em["transfer"].(map[string]any)
		if tr["id"] == transferID {
			return em
		}
	}
	return nil
}

func rdTransferRow(t *testing.T, s *Server, id string) store.RDFileTransfer {
	t.Helper()
	var row store.RDFileTransfer
	if err := s.st.DB.First(&row, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func rdPropose(t *testing.T, base string, dev rdCast, sid string, body map[string]any) (int, map[string]any) {
	t.Helper()
	return wgDevDo(t, base, dev.token, "POST", "/wg-client/rd/sessions/"+sid+"/transfers", body)
}

func TestRDCapabilitiesReportAndHosts(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 0)
	rdGrant(t, s, bob.userID, 0)
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})

	// Never reported: settings and the hosts list both say null —
	// the v1-host posture a controller degrades against.
	code, out := wgDevDo(t, base, bob.token, "GET", "/wg-client/rd/settings", nil)
	if code != 200 || out["capabilities"] != nil {
		t.Fatalf("settings before caps: %d %v", code, out)
	}
	_, out = wgDevDo(t, base, alice.token, "GET", "/wg-client/rd/hosts", nil)
	hosts := out["hosts"].([]any)
	if len(hosts) != 1 || hosts[0].(map[string]any)["capabilities"] != nil {
		t.Fatalf("hosts before caps: %v", out)
	}

	// Report: two displays, file transfer and audio on.
	code, out = rdSetHost(t, base, bob, map[string]any{
		"capabilities": rdCaps(rdTwoDisplays, true, true),
	})
	if code != 200 {
		t.Fatalf("caps declare: %d %v", code, out)
	}
	caps, _ := out["capabilities"].(map[string]any)
	if caps == nil || caps["fileTransfer"] != true || caps["audio"] != true ||
		len(caps["displays"].([]any)) != 2 {
		t.Fatalf("settings caps wrong: %v", out)
	}
	_, out = wgDevDo(t, base, alice.token, "GET", "/wg-client/rd/hosts", nil)
	h := out["hosts"].([]any)[0].(map[string]any)
	hcaps, _ := h["capabilities"].(map[string]any)
	if hcaps == nil || hcaps["fileTransfer"] != true {
		t.Fatalf("hosts caps wrong: %v", h)
	}
	d0 := hcaps["displays"].([]any)[0].(map[string]any)
	if d0["id"] != "d1" || d0["primary"] != true {
		t.Fatalf("hosts display wrong: %v", d0)
	}

	// A malformed report is refused at declaration time.
	if code, out := rdSetHost(t, base, bob, map[string]any{
		"capabilities": rdCaps([]any{rdDisplay("d1", 1920, 1080, true), rdDisplay("d1", 800, 600, false)}, false, false),
	}); code != 400 {
		t.Fatalf("duplicate display ids: %d %v", code, out)
	}
}

func TestRDSessionDisplayNegotiation(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 10)
	rdGrant(t, s, bob.userID, 10)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost":    true,
		"capabilities": rdCaps(rdTwoDisplays, true, true),
	})

	// An explicit, valid pick is honoured.
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"selectedDisplayId": "d2"})
	if code != 200 || out["displayId"] != "d2" || out["displaySwitches"] != float64(0) {
		t.Fatalf("explicit pick: %d %v", code, out)
	}
	wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+out["id"].(string)+"/end", map[string]any{})

	// No pick: the host's primary display is the default.
	code, out = rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	if code != 200 || out["displayId"] != "d1" {
		t.Fatalf("default pick: %d %v", code, out)
	}
	wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+out["id"].(string)+"/end", map[string]any{})

	// A pick outside the reported list is a pre-check refusal,
	// recorded on the ledger like the other §10 refusals.
	code, out = rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"selectedDisplayId": "nope"})
	if code != 400 || out["code"] != "invalid_display" {
		t.Fatalf("invalid pick: %d %v", code, out)
	}
	var rej store.RDSession
	if err := s.st.DB.Where("controller_user_id = ? AND reason = ?", alice.userID, "invalid_display").
		Order("created_at DESC").First(&rej).Error; err != nil {
		t.Fatal(err)
	}
	if rej.Status != "rejected" || rej.Presented {
		t.Fatalf("invalid-display refusal row wrong: %+v", rej)
	}
	if ev := rdEvent(rdInbox(t, base, bob), rej.ID, ""); ev != nil {
		t.Fatalf("invalid-display refusal leaked to host inbox: %v", ev)
	}
}

func TestRDDisplaySwitch(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 10)
	rdGrant(t, s, bob.userID, 10)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost":    true,
		"capabilities": rdCaps(rdTwoDisplays, true, true),
	})
	sid := rdAcceptedSession(t, base, alice, bob, nil)

	// The controller switches; the session view is the signal.
	code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+sid+"/display", map[string]any{"displayId": "d2"})
	if code != 200 || out["displayId"] != "d2" || out["displaySwitches"] != float64(1) {
		t.Fatalf("switch: %d %v", code, out)
	}
	// The host learns the new pick from its inbox session_update.
	ev := rdEvent(rdInbox(t, base, bob), sid, "session_update")
	if ev == nil || ev["session"].(map[string]any)["displayId"] != "d2" {
		t.Fatalf("host inbox missing switch: %v", ev)
	}
	// Switching to the current display is a no-op (no count bump).
	code, out = wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+sid+"/display", map[string]any{"displayId": "d2"})
	if code != 200 || out["displaySwitches"] != float64(1) {
		t.Fatalf("no-op switch: %d %v", code, out)
	}
	// The host may not drive the switch, and unknown displays are
	// refused with the negotiation code.
	if code, out := wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/display", map[string]any{"displayId": "d1"}); code != 404 {
		t.Fatalf("host switch: %d %v", code, out)
	}
	if code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+sid+"/display", map[string]any{"displayId": "zzz"}); code != 400 || out["code"] != "invalid_display" {
		t.Fatalf("unknown display switch: %d %v", code, out)
	}
	if row := rdSessionRow(t, s, sid); row.DisplayID != "d2" || row.DisplaySwitches != 1 {
		t.Fatalf("stored switch state wrong: %+v", row)
	}

	// A still-pending session has nothing to switch.
	_, out = rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	pendingID := out["id"].(string)
	if code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+pendingID+"/display", map[string]any{"displayId": "d2"}); code != 409 || out["code"] != "session_not_active" {
		t.Fatalf("pending switch: %d %v", code, out)
	}
}

func TestRDAudioNegotiation(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 10)
	rdGrant(t, s, bob.userID, 10)

	// Host with the audio capability: asked AND reported = on.
	rdSetHost(t, base, bob, map[string]any{
		"allowHost":    true,
		"capabilities": rdCaps(rdTwoDisplays, false, true),
	})
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"audioEnabled": true})
	if code != 200 || out["audioEnabled"] != true {
		t.Fatalf("audio on: %d %v", code, out)
	}
	sid := out["id"].(string)
	if row := rdSessionRow(t, s, sid); !row.AudioEnabled {
		t.Fatalf("audio not on the ledger row: %+v", row)
	}
	wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/sessions/"+sid+"/end", map[string]any{})

	// Capability withdrawn: the same ask degrades to off, no error.
	rdSetHost(t, base, bob, map[string]any{
		"capabilities": rdCaps(rdTwoDisplays, false, false),
	})
	code, out = rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"audioEnabled": true})
	if code != 200 || out["audioEnabled"] != false {
		t.Fatalf("audio degraded: %d %v", code, out)
	}
}

func TestRDV1HostDegradation(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 10)
	rdGrant(t, s, bob.userID, 10)
	// Bob is a v1 host: allow-host declared, capabilities never
	// reported. Everything R2/R3 degrades instead of erroring.
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})
	code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"audioEnabled": true})
	if code != 200 || out["displayId"] != "" || out["audioEnabled"] != false {
		t.Fatalf("v1 session: %d %v", code, out)
	}
	// …but naming a display a v1 host never reported is refused.
	if code, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, map[string]any{"selectedDisplayId": "d1"}); code != 400 || out["code"] != "invalid_display" {
		t.Fatalf("v1 named display: %d %v", code, out)
	}
}

func TestRDFileTransferFlow(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 10)
	rdGrant(t, s, bob.userID, 10)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost":    true,
		"capabilities": rdCaps(rdTwoDisplays, true, false),
	})
	sid := rdAcceptedSession(t, base, alice, bob, nil)

	code, out := rdPropose(t, base, alice, sid, map[string]any{
		"fileName": "logs.zip", "size": 12345, "sha256": rdTestSHA, "direction": "to_host",
	})
	if code != 200 || out["status"] != "proposed" || out["direction"] != "to_host" ||
		out["fromDeviceId"] != alice.deviceID || out["toDeviceId"] != bob.deviceID {
		t.Fatalf("propose: %d %v", code, out)
	}
	tid := out["id"].(string)
	// The receiver learns of the proposal from its inbox.
	if ev := rdTransferEvent(rdInbox(t, base, bob), tid); ev == nil {
		t.Fatal("receiver inbox missing transfer_update")
	}
	// The proposer may not answer its own proposal.
	if code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/transfers/"+tid+"/respond", map[string]any{"accept": true}); code != 404 {
		t.Fatalf("proposer respond: %d %v", code, out)
	}
	// Completion before acceptance is refused.
	if code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/transfers/"+tid+"/complete", map[string]any{"success": true}); code != 409 || out["code"] != "transfer_not_accepted" {
		t.Fatalf("early complete: %d %v", code, out)
	}
	code, out = wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/transfers/"+tid+"/respond", map[string]any{"accept": true})
	if code != 200 || out["status"] != "accepted" {
		t.Fatalf("accept: %d %v", code, out)
	}
	code, out = wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/transfers/"+tid+"/complete", map[string]any{
		"success": true, "bytesTransferred": 12345,
	})
	if code != 200 || out["status"] != "completed" || out["bytesTransferred"] != float64(12345) {
		t.Fatalf("complete: %d %v", code, out)
	}
	row := rdTransferRow(t, s, tid)
	if row.Status != "completed" || row.BytesTransferred != 12345 || row.EndedAt == nil || row.SHA256 != rdTestSHA {
		t.Fatalf("transfer row wrong: %+v", row)
	}
	// The session's transfer ledger lists it for either party.
	code, out = wgDevDo(t, base, bob.token, "GET", "/wg-client/rd/sessions/"+sid+"/transfers", nil)
	if code != 200 || len(out["transfers"].([]any)) != 1 {
		t.Fatalf("transfer list: %d %v", code, out)
	}

	// A refused proposal closes the same way, and a completion
	// report after the fact is refused.
	_, out = rdPropose(t, base, alice, sid, map[string]any{
		"fileName": "nope.bin", "size": 7, "sha256": rdTestSHA, "direction": "to_host",
	})
	tid2 := out["id"].(string)
	code, out = wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/transfers/"+tid2+"/respond", map[string]any{"accept": false})
	if code != 200 || out["status"] != "rejected" || out["reason"] != "receiver_rejected" {
		t.Fatalf("receiver reject: %d %v", code, out)
	}
	if code, out := wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/transfers/"+tid2+"/complete", map[string]any{"success": true}); code != 409 || out["code"] != "transfer_closed" {
		t.Fatalf("complete after reject: %d %v", code, out)
	}

	// The host can send back the other way (to_controller).
	_, out = rdPropose(t, base, bob, sid, map[string]any{
		"fileName": "shot.png", "size": 99, "sha256": rdTestSHA, "direction": "to_controller",
	})
	tid3 := out["id"].(string)
	code, out = wgDevDo(t, base, alice.token, "POST", "/wg-client/rd/transfers/"+tid3+"/respond", map[string]any{"accept": true})
	if code != 200 || out["status"] != "accepted" {
		t.Fatalf("download accept: %d %v", code, out)
	}
	code, out = wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/transfers/"+tid3+"/complete", map[string]any{"success": false, "reason": "read error"})
	if code != 200 || out["status"] != "failed" || out["reason"] != "read error" {
		t.Fatalf("download fail report: %d %v", code, out)
	}
}

func TestRDFileTransferValidation(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 10)
	rdGrant(t, s, bob.userID, 10)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost":    true,
		"capabilities": rdCaps(rdTwoDisplays, true, false),
	})
	sid := rdAcceptedSession(t, base, alice, bob, nil)

	// The host proposing to_host (the controller's direction).
	if code, out := rdPropose(t, base, bob, sid, map[string]any{
		"fileName": "x.bin", "size": 1, "sha256": rdTestSHA, "direction": "to_host",
	}); code != 400 || out["code"] != "invalid_direction" {
		t.Fatalf("host to_host: %d %v", code, out)
	}
	// Malformed fields: no row, plain 400s.
	for _, body := range []map[string]any{
		{"fileName": "a/b.bin", "size": 1, "sha256": rdTestSHA, "direction": "to_host"},
		{"fileName": "x.bin", "sha256": rdTestSHA, "direction": "to_host"},
		{"fileName": "x.bin", "size": -3, "sha256": rdTestSHA, "direction": "to_host"},
		{"fileName": "x.bin", "size": 1, "sha256": "xyz", "direction": "to_host"},
		{"fileName": "", "size": 1, "sha256": rdTestSHA, "direction": "to_host"},
	} {
		if code, out := rdPropose(t, base, alice, sid, body); code != 400 {
			t.Fatalf("malformed propose %v: %d %v", body, code, out)
		}
	}
	// A proposal against a still-pending session is refused.
	_, out := rdInitiate(t, base, alice, bob.userID, bob.deviceID, nil)
	pendingID := out["id"].(string)
	if code, out := rdPropose(t, base, alice, pendingID, map[string]any{
		"fileName": "x.bin", "size": 1, "sha256": rdTestSHA, "direction": "to_host",
	}); code != 409 || out["code"] != "session_not_active" {
		t.Fatalf("pending propose: %d %v", code, out)
	}
}

func TestRDFileTransferNonParty(t *testing.T) {
	s, _, c, aliceID, bobID, carolID := wgClientFixture(t)
	base := c.base
	aTok, aDev, _ := wgRegisterDevice(t, c, aliceID, "alice-pc")
	bTok, bDev, _ := wgRegisterDevice(t, c, bobID, "bob-pc")
	cTok, _, _ := wgRegisterDevice(t, c, carolID, "carol-pc")
	alice := rdCast{aliceID, aTok, aDev}
	bob := rdCast{bobID, bTok, bDev}
	rdGrant(t, s, aliceID, 10)
	rdGrant(t, s, bobID, 10)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost":    true,
		"capabilities": rdCaps(rdTwoDisplays, true, false),
	})
	sid := rdAcceptedSession(t, base, alice, bob, nil)
	_, out := rdPropose(t, base, alice, sid, map[string]any{
		"fileName": "x.bin", "size": 1, "sha256": rdTestSHA, "direction": "to_host",
	})
	tid := out["id"].(string)
	// Carol is no party to the session or the transfer: every
	// transfer surface answers with the not-found posture.
	if code, _ := wgDevDo(t, base, cTok, "POST", "/wg-client/rd/sessions/"+sid+"/transfers", map[string]any{
		"fileName": "y.bin", "size": 1, "sha256": rdTestSHA, "direction": "to_host",
	}); code != 404 {
		t.Fatalf("carol propose: %d", code)
	}
	if code, _ := wgDevDo(t, base, cTok, "POST", "/wg-client/rd/transfers/"+tid+"/respond", map[string]any{"accept": true}); code != 404 {
		t.Fatalf("carol respond: %d", code)
	}
	if code, _ := wgDevDo(t, base, cTok, "GET", "/wg-client/rd/sessions/"+sid+"/transfers", nil); code != 404 {
		t.Fatalf("carol list: %d", code)
	}
}

func TestRDFileTransferCapsAndLimit(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 10)
	rdGrant(t, s, bob.userID, 10)

	// v1 host (no capabilities at all): the proposal is refused
	// AND the refusal is on the transfer ledger.
	rdSetHost(t, base, bob, map[string]any{"allowHost": true})
	sid := rdAcceptedSession(t, base, alice, bob, nil)
	code, out := rdPropose(t, base, alice, sid, map[string]any{
		"fileName": "x.bin", "size": 1, "sha256": rdTestSHA, "direction": "to_host",
	})
	if code != 403 || out["code"] != "file_transfer_unsupported" {
		t.Fatalf("v1 propose: %d %v", code, out)
	}
	var rows []store.RDFileTransfer
	if err := s.st.DB.Where("session_id = ?", sid).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "rejected" || rows[0].Reason != "file_transfer_unsupported" {
		t.Fatalf("unsupported refusal not recorded: %+v", rows)
	}
	wgDevDo(t, base, bob.token, "POST", "/wg-client/rd/sessions/"+sid+"/end", map[string]any{})

	// Capability reported but file transfer off: same refusal.
	rdSetHost(t, base, bob, map[string]any{"capabilities": rdCaps(rdTwoDisplays, false, false)})
	sid = rdAcceptedSession(t, base, alice, bob, nil)
	if code, out := rdPropose(t, base, alice, sid, map[string]any{
		"fileName": "x.bin", "size": 1, "sha256": rdTestSHA, "direction": "to_host",
	}); code != 403 || out["code"] != "file_transfer_unsupported" {
		t.Fatalf("caps-off propose: %d %v", code, out)
	}

	// Over the configured cap: 413, recorded as rejected with
	// the file_too_large reason; exactly at the cap passes.
	if err := s.st.SetSetting("rd_file_transfer_max_bytes", "1024"); err != nil {
		t.Fatal(err)
	}
	rdSetHost(t, base, bob, map[string]any{"capabilities": rdCaps(rdTwoDisplays, true, false)})
	code, out = rdPropose(t, base, alice, sid, map[string]any{
		"fileName": "big.bin", "size": 2048, "sha256": rdTestSHA, "direction": "to_host",
	})
	if code != 413 || out["code"] != "file_too_large" {
		t.Fatalf("over-cap propose: %d %v", code, out)
	}
	rows = nil
	if err := s.st.DB.Where("session_id = ? AND reason = ?", sid, "file_too_large").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "rejected" || rows[0].FileName != "big.bin" {
		t.Fatalf("over-cap refusal not recorded: %+v", rows)
	}
	if code, out := rdPropose(t, base, alice, sid, map[string]any{
		"fileName": "ok.bin", "size": 1024, "sha256": rdTestSHA, "direction": "to_host",
	}); code != 200 || out["status"] != "proposed" {
		t.Fatalf("at-cap propose: %d %v", code, out)
	}
	if got := s.rdFileTransferMaxBytes(); got != 1024 {
		t.Fatalf("max bytes = %d, want 1024", got)
	}
}

func TestRDFileTransferSHAUppercaseNormalised(t *testing.T) {
	s, base, _, alice, bob := rdFixture(t)
	rdGrant(t, s, alice.userID, 10)
	rdGrant(t, s, bob.userID, 10)
	rdSetHost(t, base, bob, map[string]any{
		"allowHost":    true,
		"capabilities": rdCaps(rdTwoDisplays, true, false),
	})
	sid := rdAcceptedSession(t, base, alice, bob, nil)
	code, out := rdPropose(t, base, alice, sid, map[string]any{
		"fileName": "x.bin", "size": 1, "sha256": strings.ToUpper(rdTestSHA), "direction": "to_host",
	})
	if code != 200 || out["sha256"] != rdTestSHA {
		t.Fatalf("uppercase sha: %d %v", code, out)
	}
	_ = s
}
