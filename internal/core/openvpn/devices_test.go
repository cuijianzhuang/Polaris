package openvpn

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// Device dimension at the adapter (design openvpn-devices D6): one
// user holding two device certificates expands to two spec entries
// with distinct CNs but the SAME user ID. The adapter's metering
// map must carry both CNs -> that one ID (traffic books to the
// user), and ccd files land per device CN with each device's own
// pinned address and announced subnet.
func TestRenderMultiDeviceSameUser(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	spec := ovpnSpec()
	spec.Inbounds[0].Users = []model.User{
		{ID: "u1", VPNUsername: "alice", VPNStaticIP: "10.11.0.2", OVPNSubnets: []string{"192.168.1.0/24"}},
		{ID: "u1", VPNUsername: "alice~abcd1234", VPNStaticIP: "10.11.0.3", OVPNSubnets: []string{"192.168.2.0/24"}},
	}
	if _, err := a.Render(spec); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	inst := a.insts["ovpn-jp"]
	a.mu.Unlock()
	if inst == nil {
		t.Fatal("instance missing")
	}
	if len(inst.users) != 2 || inst.users["alice"] != "u1" || inst.users["alice~abcd1234"] != "u1" {
		t.Fatalf("users map = %v, want both device CNs -> u1", inst.users)
	}
	ccd := filepath.Join(dir, "ovpn-ovpn-jp", "ccd")
	def, err := os.ReadFile(filepath.Join(ccd, "alice"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(def), "ifconfig-push 10.11.0.2") ||
		!strings.Contains(string(def), "iroute 192.168.1.0") {
		t.Fatalf("default device ccd = %q", def)
	}
	dev, err := os.ReadFile(filepath.Join(ccd, "alice~abcd1234"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dev), "ifconfig-push 10.11.0.3") ||
		!strings.Contains(string(dev), "iroute 192.168.2.0") {
		t.Fatalf("named device ccd = %q", dev)
	}
}

// Regression for the slice-pointer bug the real-daemon device e2e
// exposed in parseStatus: with two clients connected, the routing
// pass wrote the FIRST client's virtual IP into an orphaned slice
// copy (append reallocation), so that client came back with no
// virtual IP and was dropped by OnlineSessions / OnlineIPs. The
// capture below mirrors the real 2.6.22 output of the e2e,
// including the routing table listing the device before the
// default client.
func TestParseStatusTwoClientsBothGetVirtualIPs(t *testing.T) {
	lines := []string{
		"OpenVPN CLIENT LIST",
		"Updated,2026-12-16 00:50:38",
		"Common Name,Real Address,Bytes Received,Bytes Sent,Connected Since",
		"alice-vpn,127.0.0.1:47622,5169,4747,2026-12-16 00:50:37",
		"alice-vpn~fdb6f059,127.0.0.1:47624,5178,4747,2026-12-16 00:50:37",
		"ROUTING TABLE",
		"Virtual Address,Common Name,Real Address,Last Ref",
		"10.11.0.3,alice-vpn~fdb6f059,127.0.0.1:47624,2026-12-16 00:50:37",
		"10.11.0.2,alice-vpn,127.0.0.1:47622,2026-12-16 00:50:37",
		"GLOBAL STATS",
		"Max bcast/mcast queue length,0",
		"END",
	}
	conns := parseStatus(lines)
	if len(conns) != 2 {
		t.Fatalf("conns = %+v, want 2", conns)
	}
	byCN := map[string]mgmtClientConn{}
	for _, c := range conns {
		byCN[c.CN] = c
	}
	if got := byCN["alice-vpn"].VirtualIP; got != "10.11.0.2" {
		t.Fatalf("default client virtual IP = %q, want 10.11.0.2", got)
	}
	if got := byCN["alice-vpn~fdb6f059"].VirtualIP; got != "10.11.0.3" {
		t.Fatalf("device client virtual IP = %q, want 10.11.0.3", got)
	}
}

// Per-device kill: killing one device's CN through the management
// interface leaves the other device of the same user alone — the
// kill command names exactly one CN, and the surviving CN stays in
// the metering map.
func TestKillOneDeviceCNLeavesOther(t *testing.T) {
	dir := t.TempDir()
	a := New(core.Options{WorkDir: dir})
	spec := ovpnSpec()
	spec.Inbounds[0].Users = []model.User{
		{ID: "u1", VPNUsername: "alice"},
		{ID: "u1", VPNUsername: "alice~abcd1234"},
	}
	if _, err := a.Render(spec); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(dir, "ovpn-ovpn-jp")
	s := startScriptedMgmt(t, instDir)

	ctx := context.Background()
	if err := a.KillOVPNSession(ctx, "i1", "alice~abcd1234"); err != nil {
		t.Fatal(err)
	}
	select {
	case cn := <-s.kill:
		if cn != "alice~abcd1234" {
			t.Fatalf("killed %q, want only the device CN", cn)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no kill received")
	}
	a.mu.Lock()
	users := a.insts["ovpn-jp"].users
	a.mu.Unlock()
	if users["alice"] != "u1" || users["alice~abcd1234"] != "u1" {
		t.Fatalf("users map after kill = %v, want both CNs still mapped to u1", users)
	}
}
