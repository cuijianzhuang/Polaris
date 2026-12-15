package openvpn

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// Rich session reporting + single-session kill (module-page batch B):
// the management status the adapter already polls for OnlineIPs
// carries CN / real address / byte counters / connect time — this
// file stops discarding them. Both paths ride the feed's management
// session via statusFor / killFor, like OnlineIPs and RemoveUsers.

// parseSince converts the daemon's "Connected Since" stamp
// ("2026-12-15 14:27:15", daemon-local time) to unix seconds; an
// unparseable stamp yields 0 (the panel then shows no connect time
// for that row instead of dropping it).
func parseSince(s string) int64 {
	if s == "" {
		return 0
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// OnlineSessions returns the live session rows of every instance,
// attributed to panel user and inbound ids through the instance's
// CN map. An unreachable daemon contributes nothing (best effort,
// same contract as OnlineIPs).
func (a *Adapter) OnlineSessions(ctx context.Context) ([]model.OVPNSession, error) {
	var out []model.OVPNSession
	a.mu.Lock()
	insts := make([]*instance, 0, len(a.insts))
	for _, in := range a.insts {
		insts = append(insts, in)
	}
	a.mu.Unlock()
	for _, in := range insts {
		conns, err := statusFor(in)
		if err != nil {
			continue
		}
		for _, cc := range conns {
			uid := in.users[cc.CN]
			if uid == "" || cc.VirtualIP == "" {
				continue
			}
			out = append(out, model.OVPNSession{
				UserID: uid, InboundID: in.inboundID, CN: cc.CN,
				VirtualIP: cc.VirtualIP, RealAddr: cc.RealAddr,
				BytesIn: cc.BytesIn, BytesOut: cc.BytesOut,
				ConnectedSince: parseSince(cc.Since),
			})
		}
	}
	return out, nil
}

// KillOVPNSession disconnects one session on the daemon instance
// serving inboundID. A daemon answer of "ERROR: ... not found" (or
// a missing instance / unknown CN on that instance) maps to
// core.ErrOVPNSessionNotFound so the panel can report the session
// as already gone instead of claiming a disconnect that never
// happened.
func (a *Adapter) KillOVPNSession(ctx context.Context, inboundID, cn string) error {
	a.mu.Lock()
	var inst *instance
	for _, in := range a.insts {
		if in.inboundID == inboundID {
			inst = in
			break
		}
	}
	a.mu.Unlock()
	if inst == nil {
		return core.ErrOVPNSessionNotFound
	}
	if _, known := inst.users[cn]; !known {
		return core.ErrOVPNSessionNotFound
	}
	lines, err := killFor(inst, cn)
	if err != nil {
		return err
	}
	if len(lines) > 0 && strings.HasPrefix(lines[0], "ERROR") {
		if strings.Contains(lines[0], "not found") {
			return core.ErrOVPNSessionNotFound
		}
		return fmt.Errorf("openvpn kill %s: %s", cn, lines[0])
	}
	return nil
}
