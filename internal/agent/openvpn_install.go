package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// OpenVPN also comes from the node's distribution packages (design
// openvpn-module D9), driven by the same Install Core flow as
// strongSwan: when the binary is missing the agent installs it via
// apt. The capability gate additionally requires openvpn >= 2.5 and a
// usable tun device, checked here and in the feature set.

var statTun = func() bool { return statFile("/dev/net/tun") }

// openvpnVersion runs `openvpn --version` and returns the parsed
// major.minor of the first line ("OpenVPN 2.6.3 x86_64-pc-linux-gnu ...").
func openvpnVersion(ctx context.Context, bin string) (major, minor int, err error) {
	out, err := cmdRunner(ctx, bin, "--version")
	if err != nil {
		return 0, 0, err
	}
	fields := strings.Fields(strings.SplitN(out, "\n", 2)[0])
	if len(fields) < 2 || fields[0] != "OpenVPN" {
		return 0, 0, fmt.Errorf("unexpected --version output: %q", out)
	}
	parts := strings.SplitN(fields[1], ".", 3)
	if len(parts) < 2 {
		return 0, 0, fmt.Errorf("unexpected version %q", fields[1])
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("unexpected version %q", fields[1])
	}
	return major, minor, nil
}

// openvpnSupported reports whether this node can serve OpenVPN
// inbounds: binary present, >= 2.5, tun device available (design D9).
func openvpnSupported() bool {
	bin, err := lookPath("openvpn")
	if err != nil || !statTun() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	major, minor, err := openvpnVersion(ctx, bin)
	return err == nil && (major > 2 || major == 2 && minor >= 5)
}

func openvpnInstallPlan() [][]string {
	if _, err := lookPath("apt-get"); err == nil {
		return [][]string{
			{"apt-get", "update"},
			{"apt-get", "install", "-y", "openvpn"},
		}
	}
	return nil
}

// ensureOpenVPN resolves the system openvpn binary, installing the
// distro package first when it is missing, mirroring ensureStrongswan.
func ensureOpenVPN(ctx context.Context) (string, error) {
	if p, err := lookPath("openvpn"); err == nil {
		return p, nil
	}
	plan := openvpnInstallPlan()
	if plan == nil {
		return "", fmt.Errorf("openvpn: binary not found on this node and no supported package manager (apt) is available — install the openvpn system package manually")
	}
	ictx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for _, step := range plan {
		out, err := runWithEnv(ictx, step[0], step[1:], map[string]string{"DEBIAN_FRONTEND": "noninteractive"})
		if err != nil {
			return "", fmt.Errorf("openvpn: %s failed: %v (%s)", strings.Join(step, " "), err, tailLine(out))
		}
	}
	// The distro package ships template units; nothing may grab the
	// panel's ports before the agent's own daemons start.
	for _, unit := range []string{"openvpn.service", "openvpn@server.service", "openvpn@client.service"} {
		_, _ = cmdRunner(ictx, "systemctl", "disable", "--now", unit)
	}
	p, err := lookPath("openvpn")
	if err != nil {
		return "", fmt.Errorf("openvpn: package installed but the binary was not found in PATH")
	}
	return p, nil
}
