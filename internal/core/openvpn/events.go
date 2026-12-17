package openvpn

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Connection / authentication event history (the panel stores the
// events as audit rows; see model.OVPNEvent). Three sources, all on
// the node, each chosen because the alternatives demonstrably do
// not work against the real 2.6.22 daemon (all three verified
// empirically against the pinned binary):
//
//   - connect rides the metering feed's existing management
//     session: notifyHandler captures the CLIENT:ESTABLISHED ENV
//     block into the meter state. Nothing here opens a second
//     management connection — the daemon serves exactly one (see
//     mgmt.go).
//   - disconnect does NOT come from the feed: the daemon emits
//     >CLIENT:DISCONNECT only under --management-client-auth
//     (management-notes.txt: CLIENT notifications are "enabled
//     when OpenVPN is started with the --management-client-auth
//     option", and the notify path is gated on the deferred-auth
//     context that option creates). Enabling it would hand client
//     authentication to the management connection — a far bigger
//     and riskier change than an audit trail warrants. Instead
//     the daemon's client-disconnect hook appends one
//     tab-separated line per teardown to disconnects.log,
//     carrying the daemon's final byte counters.
//   - auth_failed cannot ride the feed either: with the
//     non-deferred auth-user-pass-verify hook, a failed password
//     produces NO management notification at all. The hook itself
//     is the only component that sees the failure, so auth.sh
//     appends one line per failure to auth-failures.log. Its
//     environment carries the attempted username (the via-file's
//     first line), the certificate CN and untrusted_ip — exactly
//     the troubleshooting value of the event.
//   - locked rides the same hook: when a failure engages the
//     per-username lockout (lockout.go), the helper appends one
//     line to lockouts.log carrying the lock's expiry.
//
// DrainOVPNEvents implements core.OVPNEventSource.
func (a *Adapter) DrainOVPNEvents() []model.OVPNEvent {
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	var out []model.OVPNEvent
	for _, in := range insts {
		if in.meter != nil {
			in.meter.mu.Lock()
			evs := in.meter.events
			in.meter.events = nil
			in.meter.mu.Unlock()
			for _, ev := range evs {
				ev.InboundID = in.inboundID
				ev.UserID = in.users[ev.CN]
				out = append(out, ev)
			}
		}
		out = append(out, a.drainAuthFailures(in)...)
		out = append(out, a.drainLockouts(in)...)
		out = append(out, a.drainDisconnects(in)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// Per-instance hook log files, appended by the daemon's scripts
// and tailed by the drains below.
const (
	authFailuresName = "auth-failures.log"
	disconnectsName  = "disconnects.log"
)

// hookLogMaxKept bounds an on-disk hook log: once a drain has
// consumed the whole file and it has grown past this size, it is
// truncated, so a flood (password guessing, connect flapping)
// cannot fill the disk between drains.
const hookLogMaxKept = 1 << 20

// tailHookLog returns the complete lines appended to the file at
// path since *off, advancing *off past them. A partial last line
// (a writer mid-append) is left for the next drain; a file that
// shrank (truncation below, external rotation) restarts from the
// top. After a fully-consumed oversized file is truncated, *off
// resets to 0.
func tailHookLog(path string, off *int64) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil // hook never ran (or not yet): no file, no events
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	if st.Size() < *off {
		*off = 0
	}
	if st.Size() == *off {
		return nil
	}
	buf := make([]byte, st.Size()-*off)
	n, err := f.ReadAt(buf, *off)
	if err != nil && n == 0 {
		return nil
	}
	buf = buf[:n]
	last := strings.LastIndexByte(string(buf), '\n')
	if last < 0 {
		return nil
	}
	consumed := buf[:last+1]
	*off += int64(len(consumed))
	lines := strings.Split(strings.TrimRight(string(consumed), "\n"), "\n")
	if *off == st.Size() && st.Size() > hookLogMaxKept {
		if err := os.Truncate(path, 0); err == nil {
			*off = 0
		}
	}
	return lines
}

// drainAuthFailures converts the instance's auth-hook failure
// lines — "<unix>\t<username>\t<common_name>\t<source ip>" — to
// events. The attempted username is the identity under attack /
// mistyped, so it becomes the event's CN; the certificate CN only
// differs when the typed name did not match the certificate at
// all, in which case the typed name is still the one an admin
// searches for.
func (a *Adapter) drainAuthFailures(inst *instance) []model.OVPNEvent {
	var out []model.OVPNEvent
	for _, line := range tailHookLog(filepath.Join(inst.dir, authFailuresName), &inst.authOff) {
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			continue
		}
		ts, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		cn := f[1]
		if cn == "" {
			cn = f[2]
		}
		if cn == "" {
			continue
		}
		out = append(out, model.OVPNEvent{
			InboundID: inst.inboundID, Kind: model.OVPNEventAuthFailed,
			UserID: inst.users[cn], CN: cn, RemoteIP: f[3],
			At: time.Unix(ts, 0).UTC(),
		})
	}
	return out
}

// drainLockouts converts the instance's lockout lines —
// "<unix>\t<username>\t<common_name>\t<source ip>\t<locked-until unix>"
// appended by the verify helper at the moment a lock engages
// (lockout.go) — to locked events. Like auth_failed, the attempted
// username is the identity an admin searches for, so it becomes
// the event's CN.
func (a *Adapter) drainLockouts(inst *instance) []model.OVPNEvent {
	var out []model.OVPNEvent
	for _, line := range tailHookLog(filepath.Join(inst.dir, lockoutsLogName), &inst.lockOff) {
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			continue
		}
		ts, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		until, err := strconv.ParseInt(f[4], 10, 64)
		if err != nil {
			continue
		}
		cn := f[1]
		if cn == "" {
			cn = f[2]
		}
		if cn == "" {
			continue
		}
		out = append(out, model.OVPNEvent{
			InboundID: inst.inboundID, Kind: model.OVPNEventLocked,
			UserID: inst.users[cn], CN: cn, RemoteIP: f[3],
			LockedUntil: time.Unix(until, 0).UTC(),
			At:          time.Unix(ts, 0).UTC(),
		})
	}
	return out
}

// drainDisconnects converts the instance's client-disconnect hook
// lines — "<unix>\t<cn>\t<source ip>\t<virtual ip>\t<bytes in>\t<bytes out>"
// — to events, with the daemon's final per-session counters.
func (a *Adapter) drainDisconnects(inst *instance) []model.OVPNEvent {
	var out []model.OVPNEvent
	for _, line := range tailHookLog(filepath.Join(inst.dir, disconnectsName), &inst.discOff) {
		f := strings.Split(line, "\t")
		if len(f) != 6 {
			continue
		}
		ts, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || f[1] == "" {
			continue
		}
		inB, _ := strconv.ParseUint(f[4], 10, 64)
		outB, _ := strconv.ParseUint(f[5], 10, 64)
		out = append(out, model.OVPNEvent{
			InboundID: inst.inboundID, Kind: model.OVPNEventDisconnect,
			UserID: inst.users[f[1]], CN: f[1], RemoteIP: f[2], VirtualIP: f[3],
			BytesIn: inB, BytesOut: outB,
			At: time.Unix(ts, 0).UTC(),
		})
	}
	return out
}
