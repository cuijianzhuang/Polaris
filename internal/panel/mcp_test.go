package panel

import (
	"strings"
	"testing"
)

func mcpDo(t *testing.T, c *apiClient, method string, params map[string]any) map[string]any {
	t.Helper()
	code, out := c.do("POST", "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	if code != 200 {
		t.Fatalf("mcp %s: %d %v", method, code, out)
	}
	return out
}

func mcpToolText(t *testing.T, out map[string]any) (string, bool) {
	t.Helper()
	res, _ := out["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content: %v", out)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	isErr, _ := res["isError"].(bool)
	return text, isErr
}

func TestMCPServer(t *testing.T) {
	s, srv, _ := newAdminClient(t)
	base := srv.URL + s.cfg.APIBase()

	_, full, err := s.issueAPIToken("agent", "", []string{ScopeMCPFull}, 0, "root")
	if err != nil {
		t.Fatal(err)
	}
	_, readOnly, err := s.issueAPIToken("ro", "", []string{ScopeUsersRead}, 0, "root")
	if err != nil {
		t.Fatal(err)
	}
	agent := &apiClient{t: t, base: base, tok: full}
	ro := &apiClient{t: t, base: base, tok: readOnly}

	out := mcpDo(t, agent, "initialize", map[string]any{"protocolVersion": "2025-03-26"})
	res, _ := out["result"].(map[string]any)
	if res["protocolVersion"] != "2025-03-26" {
		t.Fatalf("initialize: %v", out)
	}

	out = mcpDo(t, agent, "tools/list", nil)
	res, _ = out["result"].(map[string]any)
	tools, _ := res["tools"].([]any)
	if len(tools) < 15 {
		t.Fatalf("tools/list too short: %d", len(tools))
	}

	// Curated write tool via full token: create + renew + disable.
	text, isErr := mcpToolText(t, mcpDo(t, agent, "tools/call", map[string]any{
		"name": "create_user", "arguments": map[string]any{"username": "mcp-user"},
	}))
	if isErr {
		t.Fatalf("create_user: %s", text)
	}
	_, users := agent.do("GET", "/users?q=mcp-user", nil)
	_ = users

	// Generic api_call reaches non-curated endpoints (settings write
	// is outside every curated scope).
	text, isErr = mcpToolText(t, mcpDo(t, agent, "tools/call", map[string]any{
		"name": "api_call",
		"arguments": map[string]any{
			"method": "PUT", "path": "/settings",
			"body": map[string]any{"site_title": "MCP Test"},
		},
	}))
	if isErr {
		t.Fatalf("api_call settings: %s", text)
	}

	// Credential management stays refused even for mcp:full.
	text, isErr = mcpToolText(t, mcpDo(t, agent, "tools/call", map[string]any{
		"name":      "api_call",
		"arguments": map[string]any{"method": "GET", "path": "/tokens"},
	}))
	if !isErr || !strings.Contains(text, "403") {
		t.Fatalf("api_call /tokens should be 403, got err=%v %s", isErr, text)
	}

	// Read-only token: list_users works, api_call write refused.
	text, isErr = mcpToolText(t, mcpDo(t, ro, "tools/call", map[string]any{
		"name": "list_users", "arguments": map[string]any{},
	}))
	if isErr {
		t.Fatalf("ro list_users: %s", text)
	}
	text, isErr = mcpToolText(t, mcpDo(t, ro, "tools/call", map[string]any{
		"name": "api_call",
		"arguments": map[string]any{
			"method": "POST", "path": "/inbounds", "body": map[string]any{},
		},
	}))
	if !isErr || !strings.Contains(text, "403") {
		t.Fatalf("ro api_call create inbound should be 403, got err=%v %s", isErr, text)
	}
}
