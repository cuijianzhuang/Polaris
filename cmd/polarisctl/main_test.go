package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestAPIBase(t *testing.T) {
	for in, want := range map[string]string{
		"https://p.example.com":         "https://p.example.com/api/v1",
		"https://p.example.com/":        "https://p.example.com/api/v1",
		"https://p.example.com/admin":   "https://p.example.com/admin/api/v1",
		"https://p.example.com/api/v1":  "https://p.example.com/api/v1",
		"https://p.example.com/api/v1/": "https://p.example.com/api/v1",
	} {
		if got := apiBase(in); got != want {
			t.Errorf("apiBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConfigRoundTrip(t *testing.T) {
	t.Setenv("POLARISCTL_CONFIG", t.TempDir()+"/cfg/config.json")
	cfg := config{Default: "prod", Profiles: map[string]profile{
		"prod": {URL: "https://p.example.com", Token: "plt_x"},
	}}
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	got := loadConfig()
	if got.Default != "prod" || got.Profiles["prod"].Token != "plt_x" {
		t.Fatalf("round trip: %+v", got)
	}
}

func TestParseValue(t *testing.T) {
	if parseValue("true") != true || parseValue("42") != float64(42) ||
		parseValue("hello") != "hello" {
		t.Fatal("parseValue mismatch")
	}
}

func TestMCPBridge(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["method"] == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": req["id"],
			"result": map[string]any{"ok": true},
		})
	}))
	defer srv.Close()
	c := &client{base: srv.URL, token: "plt_test", hc: srv.Client()}
	in := strings.NewReader(
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n" +
			"{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n" +
			"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/list\"}\n")
	var out bytes.Buffer
	if code := cmdMCP(c, in, &out); code != 0 {
		t.Fatalf("cmdMCP = %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 response lines, got %q", out.String())
	}
	if gotAuth != "Bearer plt_test" {
		t.Fatalf("auth header %q", gotAuth)
	}
}

func TestSkillInstall(t *testing.T) {
	dir := t.TempDir()
	dst, err := installSkill(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dst)
	if err != nil || !strings.Contains(string(b), "name: polaris-panel") {
		t.Fatalf("installed skill: %v", err)
	}
	if _, err := installSkill(dir, false); err == nil {
		t.Fatal("second install without --force should refuse")
	}
	if _, err := installSkill(dir, true); err != nil {
		t.Fatal(err)
	}
	// Embedded copy must match the repo-level skill.
	repo, err := os.ReadFile("../../skills/polaris-panel/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(repo) != skillMD {
		t.Fatal("cmd/polarisctl/skill.md drifted from skills/polaris-panel/SKILL.md")
	}
}
