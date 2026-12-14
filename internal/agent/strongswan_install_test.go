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
	fakePaths(t, map[string]bool{"charon": true})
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
		return "ok", nil
	}
	cmdRunner = func(ctx context.Context, name string, args ...string) (string, error) { return "", nil }
	p, err := ensureStrongswan(context.Background())
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if !strings.HasSuffix(p, "charon") || len(ran) != 2 || !strings.Contains(ran[1], "strongswan-swanctl") {
		t.Fatalf("p=%q ran=%v", p, ran)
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
