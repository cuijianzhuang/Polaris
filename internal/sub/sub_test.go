package sub

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cuijianzhuang/polaris/internal/model"
)

func sample() []Node {
	return Dedupe([]Node{
		{Name: "🇯🇵 Tokyo REALITY", Server: "203.0.113.1", Port: 443, Protocol: model.ProtoVLESS, UUID: "6f1d3c1c-7a0e-4a9f-9a52-6b8f6e4f1a01",
			Flow: "xtls-rprx-vision", Transport: model.TransportSpec{Type: model.TransTCP},
			TLS: model.ClientTLS{Type: model.SecReality, ServerName: "www.example.com", PublicKey: "Z84J2IelR9ch3k8VtlVhhs5ycBUlXA7wHBWcBrjqnAw", ShortID: "0123abcd"}},
		{Name: "CDN WS", Server: "104.16.1.1", Port: 2053, Protocol: model.ProtoVLESS, UUID: "6f1d3c1c-7a0e-4a9f-9a52-6b8f6e4f1a01",
			Transport: model.TransportSpec{Type: model.TransWS, Path: "/ws", Host: "cdn.example.com"},
			TLS:       model.ClientTLS{Type: model.SecTLS, ServerName: "cdn.example.com"}},
		{Name: "XHTTP", Server: "203.0.113.1", Port: 8443, Protocol: model.ProtoVLESS, UUID: "6f1d3c1c-7a0e-4a9f-9a52-6b8f6e4f1a01",
			Transport: model.TransportSpec{Type: model.TransXHTTP, Path: "/x"}, TLS: model.ClientTLS{Type: model.SecTLS, ServerName: "a.example.com"}},
		{Name: "VMess", Server: "203.0.113.1", Port: 8080, Protocol: model.ProtoVMess, UUID: "6f1d3c1c-7a0e-4a9f-9a52-6b8f6e4f1a01",
			Transport: model.TransportSpec{Type: model.TransWS, Path: "/vm"}},
		{Name: "Trojan", Server: "203.0.113.1", Port: 8444, Protocol: model.ProtoTrojan, Password: "pw",
			TLS: model.ClientTLS{Type: model.SecTLS, ServerName: "t.example.com", Insecure: true}},
		{Name: "SS", Server: "203.0.113.1", Port: 9000, Protocol: model.ProtoShadowsocks, Method: "2022-blake3-aes-128-gcm",
			Password: "Ar9iPjxjvKbx8PmqXbX5Sg==:Bq9iPjxjvKbx8PmqXbX5Sg=="},
		{Name: "Hy2", Server: "203.0.113.1", Port: 443, Protocol: model.ProtoHysteria2, Password: "pw",
			TLS: model.ClientTLS{Type: model.SecTLS, ServerName: "h.example.com"}, ObfsPassword: "ob"},
		{Name: "TUIC", Server: "203.0.113.1", Port: 8443, Protocol: model.ProtoTUIC, UUID: "6f1d3c1c-7a0e-4a9f-9a52-6b8f6e4f1a01", Password: "pw",
			TLS: model.ClientTLS{Type: model.SecTLS, ServerName: "t.example.com"}},
		{Name: "AnyTLS", Server: "203.0.113.1", Port: 2053, Protocol: model.ProtoAnyTLS, Password: "pw",
			TLS: model.ClientTLS{Type: model.SecTLS, ServerName: "a.example.com"}},
		{Name: "SS", Server: "203.0.113.2", Port: 9000, Protocol: model.ProtoShadowsocks, Method: "aes-128-gcm", Password: "legacy"},
	})
}

func TestLinks(t *testing.T) {
	r, _ := Get("links")
	b, err := r.Render(sample(), Info{}, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(string(b))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{"vless://", "security=reality", "pbk=", "vmess://", "trojan://", "ss://2022-blake3-aes-128-gcm:",
		"hysteria2://", "obfs-password=ob", "tuic://", "anytls://", "#SS%202", "type=xhttp"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
}

func TestClash(t *testing.T) {
	r, _ := Get("clash")
	b, err := r.Render(sample(), Info{}, "")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
		Groups  []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatalf("invalid yaml: %v\n%s", err, b)
	}
	if len(doc.Proxies) != 10 {
		t.Fatalf("want 10 proxies, got %d", len(doc.Proxies))
	}
	if len(doc.Groups) != 5 || len(doc.Groups[1].Proxies) != 10 || doc.Groups[4].Name != "🇯🇵 日本" {
		t.Fatalf("bad groups: %+v", doc.Groups)
	}
}

func TestSingbox(t *testing.T) {
	r, _ := Get("singbox")
	b, err := r.Render(sample(), Info{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"XHTTP"`) {
		t.Fatal("xhttp has no sing-box client and must be skipped")
	}
	if bin := os.Getenv("POLARIS_SINGBOX_BIN"); bin != "" {
		f := filepath.Join(t.TempDir(), "c.json")
		os.WriteFile(f, b, 0o600)
		if out, err := exec.Command(bin, "check", "-c", f).CombinedOutput(); err != nil {
			t.Fatalf("sing-box rejected client config: %v %s\n%s", err, out, b)
		}
	}
}

func TestSurge(t *testing.T) {
	r, _ := Get("surge")
	b, err := r.Render(sample(), Info{URL: "https://p.example/sub/x"}, "")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "REALITY =") || !strings.Contains(s, "TUIC = tuic-v5") || strings.Contains(s, "Hy2 =") {
		t.Fatalf("unexpected surge output:\n%s", s)
	}
}

func TestDetect(t *testing.T) {
	cases := map[string]string{
		"clash-verge/v2.0":        "clash",
		"mihomo/1.19":             "clash",
		"SFA/1.11.0":              "singbox",
		"Surge iOS/3000":          "surge",
		"v2rayNG/1.9":             "links",
		"Shadowrocket/2000":       "links",
		"Mozilla/5.0 (Macintosh)": "html",
		"":                        "links",
	}
	for ua, want := range cases {
		if got := DetectFormat("", ua, "text/html,application/xhtml+xml"); got != want {
			t.Errorf("%q: got %s want %s", ua, got, want)
		}
	}
	if DetectFormat("clash", "v2rayNG", "") != "clash" {
		t.Error("query must win")
	}
}

// TestDetectBrowserUAClients pins the Netch case: it fetches subscriptions
// under a browser UA but with Accept: */*, and must get links, not the
// info page.
func TestDetectBrowserUAClients(t *testing.T) {
	const netchUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/94.0.4606.61 Safari/537.36 Edg/94.0.992.31"
	if got := DetectFormat("", netchUA, "*/*"); got != "links" {
		t.Errorf("netch-style fetch: got %s want links", got)
	}
	if got := DetectFormat("", netchUA, ""); got != "links" {
		t.Errorf("browser UA without Accept: got %s want links", got)
	}
	if got := DetectFormat("", netchUA, "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"); got != "html" {
		t.Errorf("real browser navigation: got %s want html", got)
	}
}

func TestPage(t *testing.T) {
	b, err := RenderPage(Info{Title: "Polaris", URL: "https://p.example/sub/abc", Total: 100, Upload: 20, Download: 30})
	if err != nil || !strings.Contains(string(b), "data:image/png;base64,") || !strings.Contains(string(b), "width:50%") || !strings.Contains(string(b), `data-theme-switch`) || !strings.Contains(string(b), `data-theme-mode="system" aria-pressed="true"`) || !strings.Contains(string(b), "polaris.theme") || !strings.Contains(string(b), "跟随系统") {
		t.Fatalf("bad page: %v", err)
	}
}

func TestFlag(t *testing.T) {
	if Flag("jp") != "🇯🇵" || Flag("x") != "" {
		t.Fatal("flag")
	}
}

func TestHumanBytesAndInfoNodes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 512: "512 B", 1536: "1.5 KB", 10 << 30: "10 GB", 1610612736: "1.5 GB",
		123 << 20: "123 MB", 12345678901: "11.5 GB", 1 << 40: "1 TB"} {
		if got := HumanBytes(n); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", n, got, want)
		}
	}
	exp := time.Now().Add(30*24*time.Hour + time.Hour)
	names := func(i Info) string {
		var out []string
		for _, n := range InfoNodes(i) {
			out = append(out, n.Name)
		}
		return strings.Join(out, "\n")
	}
	got := names(Info{Total: 100 << 30, Upload: 5 << 30, Download: 20 << 30, Expire: &exp, ResetNote: "每月 1 日重置流量"})
	for _, want := range []string{"📦 套餐 100 GB · 已用 25 GB（25%）", "📊 剩余流量 75 GB · 每月 1 日重置流量", "到期 · 剩 30 天"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if got := names(Info{Download: 3 << 20}); !strings.Contains(got, "📦 套餐 不限流量 · 已用 3 MB") || !strings.Contains(got, "⏳ 长期有效") {
		t.Errorf("unlimited:\n%s", got)
	}
	if got := names(Info{ExpireAfterDays: 30}); !strings.Contains(got, "首次使用后 30 天到期") {
		t.Errorf("after-days:\n%s", got)
	}
	for _, n := range InfoNodes(Info{Total: 1, Expire: &exp, Announce: "x"}) {
		if !infoNodeRe.MatchString(n.Name) && !strings.HasPrefix(n.Name, "📢") {
			t.Errorf("info node %q not caught by dropInfo", n.Name)
		}
	}
}

func TestShadowrocketStatusLine(t *testing.T) {
	exp := time.Now().Add(9*24*time.Hour + time.Hour)
	nodes := []Node{{Name: "a", Protocol: model.ProtoTrojan, Server: "h", Port: 443, Password: "p"}}
	r, _ := Get("links")
	out, _ := r.Render(nodes, Info{Total: 100 << 30, Download: 30 << 30, Expire: &exp, StatusLine: true}, "")
	dec, _ := base64.StdEncoding.DecodeString(string(out))
	first, rest, _ := strings.Cut(string(dec), "\n")
	want := "STATUS=已用 30 GB / 100 GB（30%） · 剩余 70 GB · " + exp.Local().Format("2006-01-02") + " 到期（剩 9 天）"
	if first != want || !strings.HasPrefix(rest, "trojan://") {
		t.Fatalf("got %q / %q", first, rest)
	}
	if got := StatusText(Info{Upload: 2013646, Download: 22882138}); got != "已用 23.7 MB · 不限流量 · 长期有效" {
		t.Fatalf("unlimited: %q", got)
	}
	out, _ = r.Render(nodes, Info{Title: "Polaris", StatusLine: true}, "")
	if dec, _ := base64.StdEncoding.DecodeString(string(out)); !strings.HasPrefix(string(dec), "REMARKS=Polaris\nSTATUS=") {
		t.Fatalf("subscription name for Shadowrocket: %q", dec)
	}
	out, _ = r.Render(nodes, Info{Title: "Polaris"}, "")
	if dec, _ := base64.StdEncoding.DecodeString(string(out)); strings.Contains(string(dec), "STATUS=") || strings.Contains(string(dec), "REMARKS=") {
		t.Fatal("STATUS line only for Shadowrocket")
	}
}
