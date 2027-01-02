package xray

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/core/coretest"
	"github.com/cuijianzhuang/polaris/internal/model"
)

func TestLiveOutboundIP(t *testing.T) {
	bin := os.Getenv("POLARIS_XRAY_EGRESS_BIN")
	if bin == "" {
		t.Skip("POLARIS_XRAY_EGRESS_BIN not set")
	}
	dir := t.TempDir()
	a := New(core.Options{Version: "26.5.9", BinPath: bin, WorkDir: dir, APIListen: fmt.Sprintf("127.0.0.1:%d", freePort(t))})
	t.Cleanup(func() {
		if t.Failed() {
			for _, line := range a.Logs(150) {
				t.Log(line)
			}
		}
	})
	coretest.LiveOutboundIP(t, a, model.CoreXray, filepath.Join(dir, "xray.json"), nil)
}

func TestLiveOutboundIPBalancerFallback(t *testing.T) {
	bin := os.Getenv("POLARIS_XRAY_EGRESS_BIN")
	if bin == "" {
		t.Skip("POLARIS_XRAY_EGRESS_BIN not set")
	}
	dir := t.TempDir()
	a := New(core.Options{Version: "26.5.9", BinPath: bin, WorkDir: dir, APIListen: fmt.Sprintf("127.0.0.1:%d", freePort(t))})
	coretest.LiveBalancerFallback(t, a, model.CoreXray, filepath.Join(dir, "xray.json"), model.LBRoundRobin, model.OutboundPreferIPv6)
}

// TestRenderDirectFirewall pins the post-deprecation outbound form: direct
// protocol, firewall instead of finalRules, blackhole as an unconditional
// firewall block, and no dialerProxy on a block outbound (it would disable
// the firewall and let traffic escape via the detour).
func TestRenderDirectFirewall(t *testing.T) {
	obs := []model.Outbound{
		{Tag: "strict4", Type: model.OutDirect, DialIPStrategy: model.OutboundIPv4Only},
		{Tag: "sink", Type: model.OutBlock, Detour: "strict4"},
	}
	outs, _, _, err := renderOutbounds(obs, false, true)
	if err != nil {
		t.Fatal(err)
	}
	byTag := map[string]map[string]any{}
	for _, o := range outs {
		byTag[o["tag"].(string)] = o
		if o["protocol"] == "freedom" || o["protocol"] == "blackhole" {
			t.Fatalf("deprecated protocol rendered: %v", o)
		}
		if st, _ := o["settings"].(map[string]any); st != nil {
			if _, bad := st["finalRules"]; bad {
				t.Fatalf("deprecated finalRules rendered: %v", o)
			}
			if _, bad := st["domainStrategy"]; bad {
				t.Fatalf("deprecated settings.domainStrategy rendered: %v", o)
			}
		}
	}
	strict := byTag["strict4"]
	if strict["protocol"] != "direct" {
		t.Fatalf("strict4 protocol = %v", strict["protocol"])
	}
	fw := strict["settings"].(map[string]any)["firewall"].([]any)
	rule := fw[0].(map[string]any)
	if rule["action"] != "block" || rule["ip"].([]string)[0] != "::/0" {
		t.Fatalf("strict4 firewall = %v", fw)
	}
	for _, tag := range []string{"block", "sink"} {
		o := byTag[tag]
		if o["protocol"] != "direct" {
			t.Fatalf("%s protocol = %v", tag, o["protocol"])
		}
		fw := o["settings"].(map[string]any)["firewall"].([]any)
		rule := fw[0].(map[string]any)
		if rule["action"] != "block" || rule["delay"] != 0 || rule["logLevel"] != "none" {
			t.Fatalf("%s firewall = %v", tag, fw)
		}
		if st, _ := o["streamSettings"].(map[string]any); st != nil {
			if _, bad := st["sockopt"]; bad {
				t.Fatalf("%s must not carry sockopt/dialerProxy: %v", tag, o)
			}
		}
	}
}

// TestRenderLegacyDirectForm pins the pre-26.12.22 render: older cores parse
// "firewall" but do not enforce its IP rules, so they must keep receiving
// freedom/blackhole/finalRules (rollback re-renders with the target version).
func TestRenderLegacyDirectForm(t *testing.T) {
	outs, _, _, err := renderOutbounds([]model.Outbound{
		{Tag: "strict4", Type: model.OutDirect, DialIPStrategy: model.OutboundIPv4Only},
		{Tag: "sink", Type: model.OutBlock, Detour: "strict4"},
	}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	byTag := map[string]map[string]any{}
	for _, o := range outs {
		byTag[o["tag"].(string)] = o
	}
	if byTag["direct"]["protocol"] != "freedom" || byTag["block"]["protocol"] != "blackhole" || byTag["sink"]["protocol"] != "blackhole" {
		t.Fatalf("legacy protocols: %v %v %v", byTag["direct"], byTag["block"], byTag["sink"])
	}
	st := byTag["strict4"]["settings"].(map[string]any)
	if _, bad := st["firewall"]; bad {
		t.Fatalf("legacy render must not emit firewall: %v", st)
	}
	rule := st["finalRules"].([]any)[0].(map[string]any)
	if rule["action"] != "block" || rule["ip"].([]string)[0] != "::/0" {
		t.Fatalf("legacy finalRules = %v", st)
	}
}
