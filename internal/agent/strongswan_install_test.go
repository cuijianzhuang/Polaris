package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func fakePaths(t *testing.T, present map[string]bool) {
	t.Helper()
	oldLook, oldRun, oldEnv, oldStat := lookPath, cmdRunner, runWithEnv, statFile
	t.Cleanup(func() { lookPath, cmdRunner, runWithEnv, statFile = oldLook, oldRun, oldEnv, oldStat })
	lookPath = func(name string) (string, error) {
		if present[name] {
			return "/usr/sbin/" + name, nil
		}
		return "", errors.New("not found")
	}
	statFile = func(p string) bool {
		return present["file:"+p]
	}
}

func TestEnsureStrongswanAlreadyInstalled(t *testing.T) {
	fakePaths(t, map[string]bool{"charon": true, "swanctl": true})
	p, err := ensureStrongswan(context.Background())
	if err != nil || !strings.HasSuffix(p, "charon") {
		t.Fatalf("p=%q err=%v", p, err)
	}
}

func TestEnsureStrongswanNoPackageManager(t *testing.T) {
	fakePaths(t, map[string]bool{})
	_, err := ensureStrongswan(context.Background())
	if err == nil || !strings.Contains(err.Error(), "manually") {
		t.Fatalf("err=%v, want the manual-install hint", err)
	}
}

func TestEnsureStrongswanAptInstall(t *testing.T) {
	present := map[string]bool{"apt-get": true}
	fakePaths(t, present)
	var ran []string
	runWithEnv = func(ctx context.Context, name string, args []string, env map[string]string) (string, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		if env["DEBIAN_FRONTEND"] != "noninteractive" {
			t.Errorf("apt ran without DEBIAN_FRONTEND=noninteractive")
		}
		present["file:/usr/lib/ipsec/charon"] = true // the install provides charon in the libexec dir
		present["swanctl"] = true
		return "ok", nil
	}
	cmdRunner = func(ctx context.Context, name string, args ...string) (string, error) { return "", nil }
	p, err := ensureStrongswan(context.Background())
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if !strings.HasSuffix(p, "charon") || len(ran) != 2 || !strings.Contains(ran[1], "strongswan-swanctl") || !strings.Contains(ran[1], "strongswan-charon") {
		t.Fatalf("p=%q ran=%v", p, ran)
	}
}

// TestEnsureStrongswanSystemdOnlyInstallsClassic guards the production
// failure: the old install set left nodes with only
// /usr/sbin/charon-systemd, whose journal-only logging hid every
// startup failure from the panel. A lone charon-systemd must not
// satisfy ensureStrongswan while apt can install the classic charon.
func TestEnsureStrongswanSystemdOnlyInstallsClassic(t *testing.T) {
	present := map[string]bool{"apt-get": true, "file:/usr/sbin/charon-systemd": true}
	fakePaths(t, present)
	runWithEnv = func(ctx context.Context, name string, args []string, env map[string]string) (string, error) {
		present["file:/usr/lib/ipsec/charon"] = true
		present["swanctl"] = true
		return "ok", nil
	}
	cmdRunner = func(ctx context.Context, name string, args ...string) (string, error) { return "", nil }
	p, err := ensureStrongswan(context.Background())
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if p != "/usr/lib/ipsec/charon" {
		t.Fatalf("p=%q, want the classic charon installed by the plan, not charon-systemd", p)
	}
}

// TestEnsureStrongswanSystemdFallbackWithoutApt: with no package
// manager to fix the set, a lone charon-systemd is still returned —
// it can serve, its logs just stay in the journal.
func TestEnsureStrongswanSystemdFallbackWithoutApt(t *testing.T) {
	fakePaths(t, map[string]bool{"file:/usr/sbin/charon-systemd": true})
	p, err := ensureStrongswan(context.Background())
	if err != nil || p != "/usr/sbin/charon-systemd" {
		t.Fatalf("p=%q err=%v, want the charon-systemd fallback", p, err)
	}
}

// TestEnsureStrongswanMissingSwanctlInstalls: charon without swanctl
// is a partial install (charon would start but load nothing), so the
// install plan runs to complete the set.
func TestEnsureStrongswanMissingSwanctlInstalls(t *testing.T) {
	present := map[string]bool{"apt-get": true, "charon": true}
	fakePaths(t, present)
	installed := false
	runWithEnv = func(ctx context.Context, name string, args []string, env map[string]string) (string, error) {
		installed = true
		present["swanctl"] = true
		return "ok", nil
	}
	cmdRunner = func(ctx context.Context, name string, args ...string) (string, error) { return "", nil }
	p, err := ensureStrongswan(context.Background())
	if err != nil || !installed {
		t.Fatalf("p=%q err=%v installed=%v, want the plan to run for the missing swanctl", p, err, installed)
	}
}

func TestEnsureStrongswanAptFailureSurfaces(t *testing.T) {
	fakePaths(t, map[string]bool{"apt-get": true})
	runWithEnv = func(ctx context.Context, name string, args []string, env map[string]string) (string, error) {
		return "E: Unable to locate package", errors.New("exit status 100")
	}
	_, err := ensureStrongswan(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Unable to locate package") {
		t.Fatalf("err=%v, want the apt output tail in the error", err)
	}
}

func TestCharonPathFallsBackToLibexec(t *testing.T) {
	fakePaths(t, map[string]bool{"file:/usr/lib/ipsec/charon": true})
	p, err := charonPath()
	if err != nil || p != "/usr/lib/ipsec/charon" {
		t.Fatalf("p=%q err=%v, want the Debian libexec charon", p, err)
	}
}
