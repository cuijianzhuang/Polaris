// Command polarisctl is a thin CLI for the Polaris panel API.
//
// It shares the panel's API-token permissions and audit trail with the
// MCP endpoint: curated commands cover the frequent operations, `api`
// passes any other endpoint through, and `mcp` bridges stdio MCP
// clients to the panel's HTTP MCP endpoint.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

var Version = "dev"

const usage = `polarisctl — Polaris 面板 CLI（API 令牌鉴权）

用法:
  polarisctl login --url URL --token plt_… [--profile NAME]
  polarisctl overview
  polarisctl user list [--q 关键词] [--limit N]
  polarisctl user get ID
  polarisctl user create --username NAME [--days N] [--plan ID] [--email E] [--remark R]
  polarisctl user enable|disable ID
  polarisctl user renew ID --days N [--reset-traffic]
  polarisctl user add-traffic ID --gb N
  polarisctl user reset-traffic ID
  polarisctl user plan ID --plan PLAN_ID [--mode renew|switch]
  polarisctl user delete ID --yes
  polarisctl node list | node get ID
  polarisctl inbound list
  polarisctl plan list
  polarisctl settings get | settings set KEY=VALUE...
  polarisctl api METHOD /path [-d JSON|@file] [--idempotency-key KEY]
  polarisctl mcp            stdio MCP 桥接（转发到面板 /mcp）
  polarisctl skill install  一键安装智能体 skill（claude/codex/agents）

全局: --profile NAME（或 POLARIS_PROFILE）、--json
环境: POLARIS_URL / POLARIS_TOKEN 可覆盖配置文件
面板有后台路径时 URL 带上它，如 https://panel.example.com/admin`

type profile struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

type config struct {
	Default  string             `json:"default"`
	Profiles map[string]profile `json:"profiles"`
}

func configPath() string {
	if p := os.Getenv("POLARISCTL_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "polarisctl", "config.json")
}

func loadConfig() config {
	cfg := config{Profiles: map[string]profile{}}
	if b, err := os.ReadFile(configPath()); err == nil {
		_ = json.Unmarshal(b, &cfg)
		if cfg.Profiles == nil {
			cfg.Profiles = map[string]profile{}
		}
	}
	return cfg
}

func saveConfig(cfg config) error {
	p := configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o600)
}

// apiBase normalizes a panel URL to its API base.
func apiBase(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if strings.HasSuffix(raw, "/api/v1") {
		return raw
	}
	return raw + "/api/v1"
}

type client struct {
	base  string
	token string
	hc    *http.Client
}

func (c *client) do(method, path string, body any, idem string) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		switch v := body.(type) {
		case []byte:
			rdr = bytes.NewReader(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return 0, nil, err
			}
			rdr = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, c.base+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

var jsonOut bool

// emit prints a response body: pretty JSON, or a table for list
// responses when --json is not set.
func emit(status int, body []byte) int {
	if status >= 400 {
		fmt.Fprintf(os.Stderr, "HTTP %d: %s\n", status, strings.TrimSpace(string(body)))
		return 1
	}
	if len(bytes.TrimSpace(body)) == 0 {
		fmt.Println("ok")
		return 0
	}
	if !jsonOut && printTable(body) {
		return 0
	}
	var v any
	if json.Unmarshal(body, &v) == nil {
		b, _ := json.MarshalIndent(v, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Println(strings.TrimSpace(string(body)))
	}
	return 0
}

func printTable(body []byte) bool {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return false
	}
	var rows []map[string]any
	switch t := v.(type) {
	case []any:
		for _, it := range t {
			if m, ok := it.(map[string]any); ok {
				rows = append(rows, m)
			}
		}
	case map[string]any:
		for _, key := range []string{"items", "users", "nodes", "inbounds", "plans"} {
			if arr, ok := t[key].([]any); ok {
				for _, it := range arr {
					if m, ok := it.(map[string]any); ok {
						rows = append(rows, m)
					}
				}
				break
			}
		}
	}
	if len(rows) == 0 {
		return false
	}
	cols := []string{}
	for _, want := range []string{"id", "username", "name", "status", "enabled", "online", "expireAt", "trafficLimit", "trafficUsed", "remark"} {
		if _, ok := rows[0][want]; ok {
			cols = append(cols, want)
		}
	}
	if len(cols) == 0 {
		keys := make([]string, 0, len(rows[0]))
		for k := range rows[0] {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > 6 {
			keys = keys[:6]
		}
		cols = keys
	}
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, strings.Join(cols, "\t"))
	for _, r := range rows {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = fmt.Sprint(r[c])
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	_ = w.Flush()
	return true
}

// parseValue parses a settings value as JSON when possible.
func parseValue(s string) any {
	var v any
	if json.Unmarshal([]byte(s), &v) == nil {
		return v
	}
	return s
}

func fail(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
	return 1
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	profileName := os.Getenv("POLARIS_PROFILE")
	// Peel global flags anywhere before the subcommand.
	var rest []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--json":
			jsonOut = true
		case args[i] == "--profile" && i+1 < len(args):
			profileName = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--profile="):
			profileName = strings.TrimPrefix(args[i], "--profile=")
		default:
			rest = append(rest, args[i:]...)
			i = len(args)
		}
	}
	args = rest
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Println(usage)
		return 0
	}
	if args[0] == "--version" || args[0] == "version" {
		fmt.Println("polarisctl", Version)
		return 0
	}
	if args[0] == "skill" {
		return cmdSkill(args[1:])
	}
	if args[0] == "login" {
		return cmdLogin(args[1:], profileName)
	}

	cfg := loadConfig()
	name := profileName
	if name == "" {
		name = cfg.Default
	}
	if name == "" {
		name = "default"
	}
	p := cfg.Profiles[name]
	if v := os.Getenv("POLARIS_URL"); v != "" {
		p.URL = v
	}
	if v := os.Getenv("POLARIS_TOKEN"); v != "" {
		p.Token = v
	}
	if p.URL == "" || p.Token == "" {
		return fail("未登录：先 polarisctl login --url URL --token plt_…（或设 POLARIS_URL/POLARIS_TOKEN）")
	}
	c := &client{base: apiBase(p.URL), token: p.Token, hc: &http.Client{Timeout: 60 * time.Second}}

	call := func(method, path string, body any) int {
		status, b, err := c.do(method, path, body, "")
		if err != nil {
			return fail("%v", err)
		}
		return emit(status, b)
	}

	switch args[0] {
	case "overview":
		return call("GET", "/stats/overview", nil)
	case "user":
		return cmdUser(c, args[1:], call)
	case "node":
		if len(args) > 1 && args[1] == "list" {
			return call("GET", "/nodes", nil)
		}
		if len(args) > 2 && args[1] == "get" {
			return call("GET", "/nodes/"+url.PathEscape(args[2]), nil)
		}
	case "inbound":
		if len(args) > 1 && args[1] == "list" {
			return call("GET", "/inbounds", nil)
		}
	case "plan":
		if len(args) > 1 && args[1] == "list" {
			return call("GET", "/plans", nil)
		}
	case "settings":
		return cmdSettings(args[1:], call)
	case "api":
		return cmdAPI(c, args[1:])
	case "mcp":
		return cmdMCP(c, os.Stdin, os.Stdout)
	}
	fmt.Fprintln(os.Stderr, usage)
	return 2
}

func cmdLogin(args []string, profileName string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	u := fs.String("url", "", "面板地址")
	tok := fs.String("token", "", "API 令牌 plt_…")
	prof := fs.String("profile", profileName, "profile 名")
	if fs.Parse(args) != nil || *u == "" || *tok == "" {
		return fail("用法: polarisctl login --url URL --token plt_… [--profile NAME]")
	}
	name := *prof
	if name == "" {
		name = "default"
	}
	cfg := loadConfig()
	cfg.Profiles[name] = profile{URL: strings.TrimRight(*u, "/"), Token: *tok}
	cfg.Default = name
	if err := saveConfig(cfg); err != nil {
		return fail("%v", err)
	}
	// Verify the token works before declaring success.
	c := &client{base: apiBase(*u), token: *tok, hc: &http.Client{Timeout: 15 * time.Second}}
	status, b, err := c.do("GET", "/stats/overview", nil, "")
	if err != nil {
		fmt.Printf("已保存 profile %s，但验证请求失败: %v\n", name, err)
		return 1
	}
	if status >= 400 {
		fmt.Printf("已保存 profile %s，但令牌验证 HTTP %d: %s\n", name, status, strings.TrimSpace(string(b)))
		return 1
	}
	fmt.Printf("已登录 %s（profile %s）\n", *u, name)
	return 0
}

func cmdUser(c *client, args []string, call func(string, string, any) int) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	sub, rest := args[0], args[1:]
	id := func() (string, bool) {
		if len(rest) == 0 {
			return "", false
		}
		return url.PathEscape(rest[0]), true
	}
	switch sub {
	case "list":
		fs := flag.NewFlagSet("user list", flag.ContinueOnError)
		q := fs.String("q", "", "关键词")
		limit := fs.Int("limit", 20, "每页条数")
		if fs.Parse(rest) != nil {
			return 2
		}
		path := "/users?limit=" + strconv.Itoa(*limit)
		if *q != "" {
			path += "&q=" + url.QueryEscape(*q)
		}
		return call("GET", path, nil)
	case "get":
		if v, ok := id(); ok {
			return call("GET", "/users/"+v, nil)
		}
	case "create":
		fs := flag.NewFlagSet("user create", flag.ContinueOnError)
		username := fs.String("username", "", "用户名")
		days := fs.Int("days", 0, "有效天数")
		planID := fs.String("plan", "", "套餐 ID")
		email := fs.String("email", "", "邮箱")
		remark := fs.String("remark", "", "备注")
		if fs.Parse(rest) != nil || *username == "" {
			return fail("用法: polarisctl user create --username NAME [--days N] [--plan ID]")
		}
		body := map[string]any{"username": *username}
		if *days > 0 {
			body["expireAfterDays"] = *days
		}
		if *planID != "" {
			body["planId"] = *planID
		}
		if *email != "" {
			body["email"] = *email
		}
		if *remark != "" {
			body["remark"] = *remark
		}
		return call("POST", "/users", body)
	case "enable", "disable":
		if v, ok := id(); ok {
			return call("PUT", "/users/"+v+"/state", map[string]any{"enabled": sub == "enable"})
		}
	case "renew":
		if len(rest) == 0 {
			break
		}
		fs := flag.NewFlagSet("user renew", flag.ContinueOnError)
		days := fs.Int("days", 0, "续期天数")
		reset := fs.Bool("reset-traffic", false, "同时清零已用流量")
		if fs.Parse(rest[1:]) != nil || *days == 0 {
			return fail("用法: polarisctl user renew ID --days N [--reset-traffic]")
		}
		return call("POST", "/users/"+url.PathEscape(rest[0])+"/renew",
			map[string]any{"days": *days, "resetTraffic": *reset})
	case "add-traffic":
		if len(rest) == 0 {
			break
		}
		fs := flag.NewFlagSet("user add-traffic", flag.ContinueOnError)
		gb := fs.Float64("gb", 0, "增加流量 GB")
		if fs.Parse(rest[1:]) != nil || *gb == 0 {
			return fail("用法: polarisctl user add-traffic ID --gb N")
		}
		return call("POST", "/users/"+url.PathEscape(rest[0])+"/add-traffic", map[string]any{"gb": *gb})
	case "reset-traffic":
		if v, ok := id(); ok {
			return call("POST", "/users/"+v+"/reset-traffic", map[string]any{})
		}
	case "plan":
		if len(rest) == 0 {
			break
		}
		fs := flag.NewFlagSet("user plan", flag.ContinueOnError)
		planID := fs.String("plan", "", "套餐 ID（空字符串取消套餐）")
		mode := fs.String("mode", "", "renew|switch")
		seen := false
		fs.Visit(func(f *flag.Flag) { seen = seen || f.Name == "plan" })
		if fs.Parse(rest[1:]) != nil {
			return 2
		}
		fs.Visit(func(f *flag.Flag) { seen = seen || f.Name == "plan" })
		if !seen {
			return fail("用法: polarisctl user plan ID --plan PLAN_ID [--mode renew|switch]")
		}
		body := map[string]any{"planId": *planID}
		if *mode != "" {
			body["mode"] = *mode
		}
		return call("POST", "/users/"+url.PathEscape(rest[0])+"/plan", body)
	case "delete":
		if len(rest) == 0 {
			break
		}
		yes := false
		for _, a := range rest[1:] {
			yes = yes || a == "--yes"
		}
		if !yes {
			return fail("删除不可逆，确认请加 --yes")
		}
		return call("DELETE", "/users/"+url.PathEscape(rest[0]), nil)
	}
	fmt.Fprintln(os.Stderr, usage)
	return 2
}

func cmdSettings(args []string, call func(string, string, any) int) int {
	if len(args) > 0 && args[0] == "get" {
		return call("GET", "/settings", nil)
	}
	if len(args) > 1 && args[0] == "set" {
		body := map[string]any{}
		for _, kv := range args[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return fail("设置格式 KEY=VALUE，收到 %q", kv)
			}
			body[k] = parseValue(v)
		}
		return call("PUT", "/settings", body)
	}
	fmt.Fprintln(os.Stderr, usage)
	return 2
}

func cmdAPI(c *client, args []string) int {
	if len(args) < 2 {
		return fail("用法: polarisctl api METHOD /path [-d JSON|@file] [--idempotency-key KEY]")
	}
	method, path := strings.ToUpper(args[0]), args[1]
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	var body []byte
	idem := ""
	for i := 2; i < len(args); i++ {
		switch {
		case args[i] == "-d" && i+1 < len(args):
			i++
			if strings.HasPrefix(args[i], "@") {
				b, err := os.ReadFile(strings.TrimPrefix(args[i], "@"))
				if err != nil {
					return fail("%v", err)
				}
				body = b
			} else {
				body = []byte(args[i])
			}
		case args[i] == "--idempotency-key" && i+1 < len(args):
			i++
			idem = args[i]
		default:
			return fail("未知参数 %q", args[i])
		}
	}
	var payload any
	if body != nil {
		payload = body
	}
	status, b, err := c.do(method, path, payload, idem)
	if err != nil {
		return fail("%v", err)
	}
	return emit(status, b)
}

// cmdMCP bridges stdio MCP (newline-delimited JSON-RPC) to the
// panel's HTTP MCP endpoint.
func cmdMCP(c *client, in io.Reader, out io.Writer) int {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	enc := bufio.NewWriter(out)
	defer enc.Flush()
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		status, b, err := c.do("POST", "/mcp", append([]byte(nil), line...), "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp bridge: %v\n", err)
			return 1
		}
		if status == http.StatusAccepted || len(bytes.TrimSpace(b)) == 0 {
			continue // notification: no response
		}
		_, _ = enc.Write(bytes.TrimSpace(b))
		_ = enc.WriteByte('\n')
		_ = enc.Flush()
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "mcp bridge: %v\n", err)
		return 1
	}
	return 0
}
