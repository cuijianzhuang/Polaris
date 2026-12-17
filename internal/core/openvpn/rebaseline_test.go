package openvpn

import "testing"

// Feed (re)connect re-baselining: connections the daemon still
// lists get cum == credited == status counters (the status fallback
// may already have credited the outage window; the bytecount path
// must not credit it again), connections it no longer lists are
// dropped so their cid cannot leak into a future connection, and a
// failed status read still baselines at the last bytecount values.
func TestApplyRebaseline(t *testing.T) {
	m := newMeterState()
	m.cnOf[1] = "alice"
	m.cum[1] = [2]uint64{100, 200}
	m.credited[1] = [2]uint64{40, 50} // fallback credited the rest meanwhile
	m.cnOf[2] = "bob"
	m.cum[2] = [2]uint64{9, 9}
	m.credited[2] = [2]uint64{9, 9}
	m.cum[3] = [2]uint64{7, 8} // bytecount raced ahead of ESTABLISHED

	applyRebaseline(m, []mgmtClientConn{{CN: "alice", BytesIn: 130, BytesOut: 260}}, nil)

	if got := m.cum[1]; got != [2]uint64{130, 260} {
		t.Fatalf("cum[1] = %v, want status counters", got)
	}
	if got := m.credited[1]; got != [2]uint64{130, 260} {
		t.Fatalf("credited[1] = %v, want re-baselined (no double count)", got)
	}
	if _, ok := m.cnOf[2]; ok {
		t.Fatal("bob still tracked after leaving the status list")
	}
	if got := m.credited[3]; got != [2]uint64{7, 8} {
		t.Fatalf("credited[3] = %v, want baselined at last bytecount", got)
	}

	// Failed status read: baseline what is there, drop nothing.
	m2 := newMeterState()
	m2.cnOf[1] = "alice"
	m2.cum[1] = [2]uint64{100, 200}
	m2.credited[1] = [2]uint64{40, 50}
	applyRebaseline(m2, nil, errTest)
	if got := m2.credited[1]; got != [2]uint64{100, 200} {
		t.Fatalf("credited = %v, want baselined at cum", got)
	}
	if _, ok := m2.cnOf[1]; !ok {
		t.Fatal("entry dropped despite failed status read")
	}
}

var errTest = &testError{"boom"}

type testError struct{ s string }

func (e *testError) Error() string { return e.s }
