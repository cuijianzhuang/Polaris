package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cuijianzhuang/polaris/internal/realityscan"
	"strconv"
	"strings"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// --- commands (structured only; no arbitrary execution) ---

func (a *Agent) handleCommand(ctx context.Context, c *polarisv1.Command) {
	res := &polarisv1.CommandResult{Id: c.Id, Ok: true}
	fail := func(err error) { res.Ok, res.Error = false, err.Error() }
	switch c.Kind {
	case "restart_core":
		if err := a.restartCore(ctx, model.CoreType(c.Args["type"])); err != nil {
			fail(err)
		}
	case "rollback_core":
		out, err := a.rollbackCore(ctx, model.CoreType(c.Args["type"]), c.Args["version"])
		res.Output = out
		if err != nil {
			fail(err)
		}
	case "reboot_host":
		// Ack-first: scheduleHostReboot only arranges the reboot (it
		// fires hostRebootDelay later, from its own goroutine), so the
		// result sent below means "scheduled", not "rebooted".
		a.scheduleHostReboot()
		res.Output = "reboot scheduled"
	case "geodata_update":
		out, err := a.updateGeodata(ctx, c.Args)
		res.Output = out
		if err != nil {
			fail(err)
		}
	case "busy_ports":
		t, u := busyPorts()
		b, _ := json.Marshal(map[string][]int{"tcp": t, "udp": u})
		res.Output = string(b)
	case "reality_scan", "reality_scan_v2":
		var rs []realityscan.Result
		var err error
		if input := c.Args["candidates"]; input != "" {
			var candidates []realityscan.Candidate
			err = json.Unmarshal([]byte(input), &candidates)
			if err == nil {
				rs, err = realityscan.ScanCandidates(ctx, candidates)
			}
		} else {
			rs, err = realityscan.Scan(ctx, c.Args["target"])
		}
		if err != nil {
			fail(err)
			break
		}
		b, _ := json.Marshal(rs)
		res.Output = string(b)
	case "ovpn_kill_session":
		// Panel-initiated single-session disconnect (module page):
		// locate the openvpn adapter and kill exactly the one
		// (inbound, CN) session. A session that is already gone is
		// an error, not a success — the panel reports it as such.
		m := a.coreSnapshot()[model.CoreOpenVPN]
		if m == nil {
			fail(errors.New("openvpn core is not running on this node"))
			break
		}
		src, ok := m.adapter.(core.OVPNSessionSource)
		if !ok {
			fail(errors.New("openvpn adapter does not support session kill"))
			break
		}
		if err := src.KillOVPNSession(ctx, c.Args["inbound_id"], c.Args["cn"]); err != nil {
			fail(err)
		}
	case "core_logs":
		m := a.coreSnapshot()[model.CoreType(c.Args["type"])]
		n, _ := strconv.Atoi(c.Args["lines"])
		if n <= 0 || n > 2000 {
			n = 200
		}
		if m == nil {
			// No adapter, so no log buffer; the recorded start failure is
			// the useful output (the panel shows it in the log pane).
			if e := a.idleError(model.CoreType(c.Args["type"])); e != "" {
				res.Output = "core is not running; last start error: " + e
			} else {
				fail(errors.New("core is not running on this node"))
			}
			break
		}
		if l, ok := m.adapter.(interface{ Logs(int) []string }); ok {
			res.Output = strings.Join(l.Logs(n), "\n")
		}
	case "acme_http":
		if err := a.handleACMEHTTP(c.Args); err != nil {
			fail(err)
		}
	case "upgrade_agent":
		a.syncTool(ctx)
		out, err := a.selfUpdate(ctx, c.Args)
		if err != nil {
			fail(err)
			break
		}
		res.Output = out
		if !strings.HasPrefix(out, "already") {
			a.log.Info("agent binary updated, restarting", "change", out)
			_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_CommandResult{CommandResult: res}})
			time.Sleep(300 * time.Millisecond) // let the result reach the panel
			a.requestRestart()
			return
		}
	case model.RouteTraceToolFeature:
		out, err := routeToolCommand(ctx, c.Args["operation"])
		if err != nil {
			fail(err)
		} else {
			res.Output = out
		}
	case model.RouteTraceFeature:
		out, err := routeTraceCommand(ctx, c.Args["request"])
		if err != nil {
			fail(err)
		} else {
			res.Output = out
		}
	case model.UnlockStatusFeature:
		if a.unlock == nil {
			fail(fmt.Errorf("unlock not initialized"))
		} else if b, err := json.Marshal(a.unlock.status()); err != nil {
			fail(err)
		} else {
			res.Output = string(b)
		}
	case model.MediaCheckFeature:
		out, err := mediaCheckCommand(ctx, c.Args)
		if err != nil {
			fail(err)
		} else {
			res.Output = out
		}
	case "probe":
		out, err := probe(ctx, c.Args)
		if err != nil {
			fail(err)
		} else {
			res.Output = out
		}
	case model.RelayBusinessFeature + "/cancel":
		if err := a.cancelRelayDiagnostic(ctx, c.Args["id"]); err != nil {
			fail(err)
		}
	case model.RelayBusinessFeature:
		result, err := a.relayBusinessProbe(ctx, c.Args["request"])
		b, _ := json.Marshal(result)
		res.Output = string(b)
		if err != nil {
			fail(err)
		}
	default:
		fail(fmt.Errorf("unknown command %q", c.Kind))
	}
	_ = a.send(&polarisv1.AgentMessage{Msg: &polarisv1.AgentMessage_CommandResult{CommandResult: res}})
}

// idleError returns the last recorded reason a wanted core has no adapter
// (install or start failure), or "" when none was recorded.
func (a *Agent) idleError(t model.CoreType) string {
	a.coresMu.RLock()
	defer a.coresMu.RUnlock()
	return a.idle[t].err
}

// restartCore implements the panel's Restart action. A running core is
// stopped and started again in place; a core that is not running — it
// failed to start, its revision was never applied, or the agent restarted
// onto an older saved spec — is converged from the node's current desired
// spec (Render→Start through the normal apply path) instead of being a
// dead end, and a failure there surfaces the adapter's real start error.
func (a *Agent) restartCore(ctx context.Context, t model.CoreType) error {
	if m := a.coreSnapshot()[t]; m != nil && m.adapter.Health(ctx).Running {
		done, err := a.restartRunning(ctx, m)
		if done {
			return err
		}
		// The core stopped between the check and the lock: converge below.
	}
	fetch := a.specFetcher
	if fetch == nil {
		fetch = a.fetchSpec
	}
	spec, err := fetch(ctx, 0)
	if err != nil {
		return fmt.Errorf("fetch current spec: %w", err)
	}
	r := a.Apply(ctx, spec)
	if m := a.coreSnapshot()[t]; m != nil {
		if st := m.adapter.Health(ctx); st.Running {
			return nil
		} else if r.err == nil && st.Error != "" {
			return fmt.Errorf("core %s did not start: %s", t, st.Error)
		}
	}
	if r.err != nil {
		return r.err
	}
	if e := a.idleError(t); e != "" {
		return errors.New(e)
	}
	return fmt.Errorf("core %s is not part of the node's current configuration", t)
}

// rollbackCoreTimeout bounds one detached rollback sequence.
var rollbackCoreTimeout = 10 * time.Minute

// rollbackCore moves one core back to version as a single local
// sequence: converge to the current desired spec with that core's
// version rewritten to the target (the installer's integrity gate
// re-verifies or reinstalls the target directory first), then verify
// the core is actually running the target version before reporting
// success. It is idempotent — a core already running the target is a
// success — so the panel may re-issue it after a restart without
// disturbing a finished rollback.
//
// The sequence runs on a context detached from the caller's: the
// panel connection dropping (or the panel restarting) mid-flight
// must not strand the node half-rolled-back — a flipped "current"
// pointer with no core running is exactly the failure this command
// exists to repair. The panel judges the outcome from the core
// state the agent reports afterwards, not from this call alone.
func (a *Agent) rollbackCore(ctx context.Context, t model.CoreType, version string) (string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackCoreTimeout)
	defer cancel()
	if version == "" {
		return "", errors.New("rollback_core: missing version")
	}
	if m := a.coreSnapshot()[t]; m != nil && m.spec.Version == version && m.adapter.Health(ctx).Running {
		return fmt.Sprintf("%s already running %s", t, version), nil
	}
	fetch := a.specFetcher
	if fetch == nil {
		fetch = a.fetchSpec
	}
	spec, err := fetch(ctx, 0)
	if err != nil {
		return "", fmt.Errorf("fetch current spec: %w", err)
	}
	found := false
	for i := range spec.Cores {
		if spec.Cores[i].Type == t {
			spec.Cores[i].Version = version
			found = true
		}
	}
	if !found {
		return "", fmt.Errorf("core %s is not part of the node's current configuration", t)
	}
	r := a.Apply(ctx, spec)
	m := a.coreSnapshot()[t]
	if m == nil {
		if r.err != nil {
			return "", r.err
		}
		return "", fmt.Errorf("core %s is not part of the node's current configuration", t)
	}
	if m.spec.Version != version {
		if r.err != nil {
			return "", r.err
		}
		return "", fmt.Errorf("core %s still on %s after rollback apply, want %s", t, m.spec.Version, version)
	}
	if st := m.adapter.Health(ctx); !st.Running {
		if r.err != nil {
			return "", r.err
		}
		if st.Error != "" {
			return "", fmt.Errorf("core %s did not start on %s: %s", t, version, st.Error)
		}
		return "", fmt.Errorf("core %s is not running after rollback to %s", t, version)
	}
	return fmt.Sprintf("%s rolled back to %s and running", t, version), nil
}

// restartRunning restarts a core whose process is up: collect final
// counters, stop, start, and verify it came back. done=false means the
// core turned out to be stopped after all and the caller should take the
// converge path instead.
func (a *Agent) restartRunning(ctx context.Context, m *managed) (done bool, err error) {
	a.applyMu.Lock() // held across the restart: no apply may interleave
	defer a.applyMu.Unlock()
	if !m.adapter.Health(ctx).Running {
		return false, nil
	}
	a.collectFrom(ctx, m)
	if err := m.adapter.Stop(ctx); err != nil {
		return true, err
	}
	if err := m.adapter.Start(ctx); err != nil {
		return true, err
	}
	return true, waitHealthy(ctx, m.adapter)
}
