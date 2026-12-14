package agent

import (
	"context"
	"fmt"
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

// strongswanInstallPlan returns the package-install command sequence for
// the package managers we automate, or nil when none is available.
func strongswanInstallPlan() [][]string {
	if _, err := lookPath("apt-get"); err == nil {
		return [][]string{
			{"apt-get", "update"},
			{"apt-get", "install", "-y", "strongswan-swanctl", "charon-systemd"},
		}
	}
	return nil
}

// ensureStrongswan resolves the system charon, installing the distro
// packages first when it is missing. After a package install it also stops
// the distro's own strongSwan units (best effort): the agent runs its own
// charon from the workdir, and a system instance would fight it for UDP
// 500/4500.
func ensureStrongswan(ctx context.Context) (string, error) {
	if p, err := lookPath("charon"); err == nil {
		return p, nil
	}
	plan := strongswanInstallPlan()
	if plan == nil {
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
	for _, unit := range []string{"strongswan.service", "strongswan-starter.service", "charon-systemd.service", "ipsec.service"} {
		_, _ = cmdRunner(ictx, "systemctl", "disable", "--now", unit)
	}
	p, err := lookPath("charon")
	if err != nil {
		return "", fmt.Errorf("strongswan: packages installed but charon is still not on PATH")
	}
	return p, nil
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
