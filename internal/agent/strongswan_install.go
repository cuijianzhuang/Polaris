package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// strongSwan comes from the node's own distribution packages (design
// vpn-protocols D2), but the panel's Install Core action still drives it:
// when charon is missing, the agent installs the packages itself so the
// admin never has to SSH in. Only apt-based nodes (Debian / Ubuntu) are
// automated; anything else gets the manual hint.

// cmdRunner runs one command and returns its combined output. It is a
// variable so tests can substitute a fake.
var cmdRunner = func(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var lookPath = exec.LookPath

var statFile = func(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// charonClassicCandidates are the places distributions put the classic
// charon daemon outside PATH: Debian / Ubuntu install it into the ipsec
// libexec dir (/usr/lib/ipsec/charon), so a PATH lookup alone misses a
// perfectly good system install.
var charonClassicCandidates = []string{
	"/usr/lib/ipsec/charon",
	"/usr/libexec/ipsec/charon",
	"/usr/local/lib/ipsec/charon",
	"/usr/local/libexec/ipsec/charon",
	"/usr/sbin/charon",
}

// charonSystemdPath is the charon-systemd binary. It is a last-resort
// fallback only: charon-systemd logs exclusively to the systemd journal,
// so the agent's captured process output (what the panel shows as the
// core log and the "last log" of a startup failure) stays empty and a
// failed start is undiagnosable from the panel. The classic charon logs
// to stdout in the familiar 00[LIB] format, which the agent captures.
const charonSystemdPath = "/usr/sbin/charon-systemd"

// classicCharonPath resolves the classic charon binary from PATH or a
// known libexec location.
func classicCharonPath() (string, error) {
	if p, err := lookPath("charon"); err == nil {
		return p, nil
	}
	for _, p := range charonClassicCandidates {
		if statFile(p) {
			return p, nil
		}
	}
	return "", errors.New("charon not found in PATH or known libexec locations")
}

// charonPath resolves any charon-family daemon: the classic charon
// first, charon-systemd only when no classic binary exists.
func charonPath() (string, error) {
	if p, err := classicCharonPath(); err == nil {
		return p, nil
	}
	if statFile(charonSystemdPath) {
		return charonSystemdPath, nil
	}
	return "", errors.New("charon not found in PATH or known libexec locations")
}

// strongswanInstallPlan returns the package-install command sequence for
// the package managers we automate, or nil when none is available. Only
// apt (Debian / Ubuntu) is automated; other package managers get the
// manual hint from ensureStrongswan.
//
// The set must provide the CLASSIC charon (strongswan-charon): the
// previous set installed charon-systemd instead, which no dependency of
// strongswan-swanctl pulls in as a classic binary — nodes ended up with
// only /usr/sbin/charon-systemd, whose journal-only logging hides every
// startup failure from the panel. libcharon-extra-plugins carries the
// EAP identity side of the plugin set the compiled-in default load list
// expects.
func strongswanInstallPlan() [][]string {
	if _, err := lookPath("apt-get"); err == nil {
		return [][]string{
			{"apt-get", "update"},
			{"apt-get", "install", "-y", "strongswan-charon", "strongswan-swanctl", "libcharon-extra-plugins", "xl2tpd", "ppp"},
		}
	}
	return nil
}

// swanctlPresent reports whether the swanctl client charon is driven
// through is on PATH. A node with charon but no swanctl is a partial
// install: charon would start but load nothing.
func swanctlPresent() bool {
	_, err := lookPath("swanctl")
	return err == nil
}

// ensureStrongswan resolves the classic system charon, installing the
// distro packages first when it (or swanctl) is missing. A lone
// charon-systemd does not satisfy the check: the install still runs so
// the node gains the classic binary, and charon-systemd is returned
// only as a fallback when no package manager can fix the set. After a
// package install it also stops the distro's own strongSwan units (best
// effort): the agent runs its own charon from the workdir, and a system
// instance would fight it for UDP 500/4500.
func ensureStrongswan(ctx context.Context) (string, error) {
	if p, err := classicCharonPath(); err == nil && swanctlPresent() {
		return p, nil
	}
	plan := strongswanInstallPlan()
	if plan == nil {
		if p, err := charonPath(); err == nil {
			return p, nil
		}
		return "", fmt.Errorf("strongswan: charon not found on this node and no supported package manager (apt) is available — install the strongSwan system packages manually")
	}
	ictx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for _, step := range plan {
		// apt must never prompt: the agent has no terminal.
		out, err := runWithEnv(ictx, step[0], step[1:], map[string]string{"DEBIAN_FRONTEND": "noninteractive"})
		if err != nil {
			return "", fmt.Errorf("strongswan: %s failed: %v (%s)", strings.Join(step, " "), err, tailLine(out))
		}
	}
	for _, unit := range []string{"strongswan.service", "strongswan-starter.service", "charon-systemd.service", "ipsec.service", "xl2tpd.service"} {
		_, _ = cmdRunner(ictx, "systemctl", "disable", "--now", unit)
	}
	if p, err := classicCharonPath(); err == nil {
		if !swanctlPresent() {
			return "", fmt.Errorf("strongswan: packages installed but swanctl was not found in PATH (partial install)")
		}
		return p, nil
	}
	if p, err := charonPath(); err == nil {
		return p, nil // charon-systemd fallback: starts, but logs go to the journal only
	}
	return "", fmt.Errorf("strongswan: packages installed but charon was not found (looked in PATH and the ipsec libexec dirs)")
}

// runWithEnv is cmdRunner with extra environment; kept separate so the
// fake in tests can observe the env.
var runWithEnv = func(ctx context.Context, name string, args []string, env map[string]string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = cmd.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func tailLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 0 {
		return ""
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) > 200 {
		last = last[len(last)-200:]
	}
	return last
}
