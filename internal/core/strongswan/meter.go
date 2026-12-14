package strongswan

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// Metering (design vpn-protocols batch 2): per-user traffic and online
// state for the VPN protocols, feeding the panel's existing ledger so
// VPN usage counts against the same user totals and package quotas
// as every other core.
//
//   - IKEv2 / XAUTH: charon's VICI list-sas gives each IKE SA's EAP /
//     XAUTH identity and its CHILD SA byte counters. Deltas are taken
//     against per-SA baselines so rekeys and reconnects do not double
//     count; a never-seen SA only establishes its baseline.
//   - L2TP: PPP sessions have no query API, so pppd ip-up/ip-down
//     hooks (installed next to chap-secrets) keep a session directory
//     and spool per-session byte totals at teardown, drained here.
//     L2TP's IPsec transport SAs are deliberately excluded from the
//     VICI side (their identity is the shared PSK, not a user) to
//     avoid double counting.

type saBase struct{ in, out uint64 }

// saIdentity returns the per-user identity of an SA: the EAP identity
// for IKEv2, the XAUTH username for IKEv1 XAUTH, "" when the SA has
// neither (L2TP PSK SAs, certificate-only peers).
func saIdentity(sa ikeSA) string {
	if sa.EAPID != "" {
		return sa.EAPID
	}
	return sa.XAuthID
}

func (a *Adapter) listSAs(ctx context.Context) ([]ikeSA, error) {
	c, err := dialVICI(ctx)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return c.listSAs(ctx)
}

// CollectTraffic returns per-user byte deltas since the previous call.
func (a *Adapter) CollectTraffic(ctx context.Context) ([]model.TrafficDelta, error) {
	totals := map[string]*model.TrafficDelta{}
	add := func(uid string, up, down uint64) {
		if uid == "" || (up == 0 && down == 0) {
			return
		}
		d := totals[uid]
		if d == nil {
			d = &model.TrafficDelta{UserID: uid}
			totals[uid] = d
		}
		d.Up += int64(up)
		d.Down += int64(down)
	}

	a.meterMu.Lock()
	idByVPN := a.idByVPN
	l2tpTag := a.l2tpTag
	if a.base == nil {
		a.base = map[string]saBase{}
	}
	base := a.base
	a.meterMu.Unlock()

	if sas, err := a.listSAs(ctx); err == nil {
		seen := map[string]bool{}
		for _, sa := range sas {
			if sa.State != "ESTABLISHED" || sa.Conn == l2tpTag {
				continue
			}
			uid := idByVPN[saIdentity(sa)]
			if uid == "" {
				continue
			}
			for _, ch := range sa.Children {
				if ch.State != "INSTALLED" {
					continue
				}
				key := sa.UniqueID + "/" + ch.ReqID
				seen[key] = true
				prev, known := base[key]
				cur := saBase{in: ch.BytesIn, out: ch.BytesOut}
				base[key] = cur
				if !known {
					continue // first sighting only sets the baseline
				}
				dIn, dOut := counterDelta(prev.in, cur.in), counterDelta(prev.out, cur.out)
				add(uid, dIn, dOut)
			}
		}
		// Forget baselines of SAs that are gone so the map stays
		// bounded; a reappearing SA re-baselines without counting.
		for key := range base {
			if !seen[key] {
				delete(base, key)
			}
		}
	}

	a.drainPPPSpool(add)

	out := make([]model.TrafficDelta, 0, len(totals))
	for _, d := range totals {
		out = append(out, *d)
	}
	return out, nil
}

// counterDelta tolerates counter resets (rekey under the same reqid):
// a smaller current value counts in full.
func counterDelta(prev, cur uint64) uint64 {
	if cur >= prev {
		return cur - prev
	}
	return cur
}

// OnlineIPs maps panel user IDs to their current VPN addresses: the
// IKE virtual IPs (falling back to the peer address) plus live PPP
// sessions from the hook-maintained directory.
func (a *Adapter) OnlineIPs(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	a.meterMu.Lock()
	idByVPN := a.idByVPN
	l2tpTag := a.l2tpTag
	a.meterMu.Unlock()
	if sas, err := a.listSAs(ctx); err == nil {
		for _, sa := range sas {
			if sa.State != "ESTABLISHED" || sa.Conn == l2tpTag {
				continue
			}
			uid := idByVPN[saIdentity(sa)]
			if uid == "" {
				continue
			}
			ips := sa.VIPs
			if len(ips) == 0 && sa.RemoteHost != "" {
				ips = []string{sa.RemoteHost}
			}
			out[uid] = append(out[uid], ips...)
		}
	}
	dir := filepath.Join(a.opt.WorkDir, "ppp-sessions")
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			uid := idByVPN[e.Name()]
			if uid == "" {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
				if ip := strings.TrimSpace(string(b)); ip != "" {
					out[uid] = append(out[uid], ip)
				}
			}
		}
	}
	return out, nil
}

// RemoveUsers terminates the named users' live IKE sessions via VICI
// (suspension enforcement without waiting for a reconnect). PPP
// sessions cannot be addressed individually and end with the next
// config reload, which drops the user's chap-secrets entry.
func (a *Adapter) RemoveUsers(ctx context.Context, _ string, ids []string) error {
	a.meterMu.Lock()
	nameByID := a.nameByID
	a.meterMu.Unlock()
	targets := map[string]bool{}
	for _, id := range ids {
		if name := nameByID[id]; name != "" {
			targets[name] = true
		}
	}
	if len(targets) == 0 {
		return nil
	}
	c, err := dialVICI(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	sas, err := c.listSAs(ctx)
	if err != nil {
		return err
	}
	var firstErr error
	for _, sa := range sas {
		if !targets[saIdentity(sa)] {
			continue
		}
		if err := c.terminate(sa.UniqueID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// --- PPP hook spool (L2TP) ---

var pppEtcDir = "/etc/ppp"

const pppHookScript = `#!/bin/sh
# generated by Polaris; do not edit
[ -n "$PEERNAME" ] || exit 0
SESS="__SESSDIR__"
case "$0" in
*ip-up.d*)
  mkdir -p "$SESS"
  printf '%s' "$5" > "$SESS/$PEERNAME"
  ;;
*ip-down.d*)
  rm -f "$SESS/$PEERNAME"
  rx=$(cat "/sys/class/net/$1/statistics/rx_bytes" 2>/dev/null || echo 0)
  tx=$(cat "/sys/class/net/$1/statistics/tx_bytes" 2>/dev/null || echo 0)
  echo "$PEERNAME $rx $tx" >> "__SPOOL__"
  ;;
esac
exit 0
`

// installPPPHooks writes the ip-up/ip-down hook scripts pppd runs for
// every PPP session on the node (the fixed paths pppd offers).
func (a *Adapter) installPPPHooks() error {
	script := strings.ReplaceAll(pppHookScript, "__SESSDIR__", filepath.Join(a.opt.WorkDir, "ppp-sessions"))
	script = strings.ReplaceAll(script, "__SPOOL__", filepath.Join(a.opt.WorkDir, "ppp-traffic.log"))
	for _, sub := range []string{"ip-up.d", "ip-down.d"} {
		dir := filepath.Join(pppEtcDir, sub)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "polaris-l2tp"), []byte(script), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// drainPPPSpool folds finished PPP sessions' byte totals into add and
// removes the spool. The rename-first pattern keeps concurrent hook
// appends from being lost.
func (a *Adapter) drainPPPSpool(add func(uid string, up, down uint64)) {
	log := filepath.Join(a.opt.WorkDir, "ppp-traffic.log")
	drain := log + ".drain"
	if err := os.Rename(log, drain); err != nil {
		return
	}
	defer os.Remove(drain)
	b, err := os.ReadFile(drain)
	if err != nil {
		return
	}
	a.meterMu.Lock()
	idByVPN := a.idByVPN
	a.meterMu.Unlock()
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		uid := idByVPN[f[0]]
		if uid == "" {
			continue
		}
		rx, err1 := strconv.ParseUint(f[1], 10, 64)
		tx, err2 := strconv.ParseUint(f[2], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		add(uid, rx, tx)
	}
}
