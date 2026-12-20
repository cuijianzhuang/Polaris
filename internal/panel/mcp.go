package panel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

// MCP server (Model Context Protocol, streamable HTTP transport):
// POST <api-base>/mcp with an API token (plt_…) as Bearer credential.
// AI agents (Claude, Cursor, …) get a curated tool set over the
// panel; every tool dispatches through the real REST router with
// the same token, so token scopes, audit logging (operator
// "token:<name>") and idempotency apply unchanged — a tool the
// token's scopes do not cover fails exactly like the REST call.
//
// Stateless: no MCP session is kept; initialize is answered inline
// and tools/call works without it, which streamable-HTTP clients
// accept.

type mcpTool struct {
	Name        string
	Description string
	Schema      map[string]any
	Method      string
	// Path builds the REST path (below the API base) from arguments.
	Path func(args map[string]any) (string, error)
	// Body picks the JSON body fields to forward (nil = no body).
	Body []string
}

func strArg(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

func idPath(tmpl string) func(map[string]any) (string, error) {
	return func(args map[string]any) (string, error) {
		id := strArg(args, "id")
		if id == "" {
			return "", fmt.Errorf("缺少 id 参数")
		}
		return strings.Replace(tmpl, ":id", url.PathEscape(id), 1), nil
	}
}

func fixedPath(p string) func(map[string]any) (string, error) {
	return func(map[string]any) (string, error) { return p, nil }
}

var mcpTools = []mcpTool{
	{Name: "panel_overview", Description: "面板总览：用户/节点计数、流量汇总（需 traffic:read）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{}},
		Method: "GET", Path: fixedPath("/stats/overview")},
	{Name: "list_users", Description: "列出/搜索用户（需 users:read）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"q":     map[string]any{"type": "string", "description": "搜索关键词（用户名/邮箱）"},
			"limit": map[string]any{"type": "integer", "description": "每页条数，默认 20"},
		}},
		Method: "GET", Path: func(args map[string]any) (string, error) {
			q := url.Values{}
			if v := strArg(args, "q"); v != "" {
				q.Set("q", v)
			}
			if v, ok := args["limit"].(float64); ok && v > 0 {
				q.Set("limit", fmt.Sprintf("%d", int(v)))
			}
			p := "/users"
			if len(q) > 0 {
				p += "?" + q.Encode()
			}
			return p, nil
		}},
	{Name: "get_user", Description: "单个用户详情（需 users:read）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "string", "description": "用户 ID"}}, "required": []string{"id"}},
		Method: "GET", Path: idPath("/users/:id")},
	{Name: "list_nodes", Description: "列出节点及在线状态（需 nodes:read）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{}},
		Method: "GET", Path: fixedPath("/nodes")},
	{Name: "get_node", Description: "单个节点详情（需 nodes:read）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "string", "description": "节点 ID"}}, "required": []string{"id"}},
		Method: "GET", Path: idPath("/nodes/:id")},
	{Name: "list_inbounds", Description: "列出入站（需 nodes:read）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{}},
		Method: "GET", Path: fixedPath("/inbounds")},
	{Name: "traffic_stats", Description: "流量统计（需 traffic:read）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{}},
		Method: "GET", Path: fixedPath("/stats/traffic")},
	{Name: "list_plans", Description: "套餐列表（需 users:plan）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{}},
		Method: "GET", Path: fixedPath("/plans")},
	{Name: "renew_user", Description: "续期用户（需 users:renew）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"id":           map[string]any{"type": "string", "description": "用户 ID"},
			"days":         map[string]any{"type": "integer", "description": "续期天数"},
			"resetTraffic": map[string]any{"type": "boolean", "description": "是否重置已用流量"},
		}, "required": []string{"id", "days"}},
		Method: "POST", Path: idPath("/users/:id/renew"), Body: []string{"days", "resetTraffic"}},
	{Name: "add_traffic", Description: "给用户增加流量（需 users:traffic:add）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "string", "description": "用户 ID"},
			"gb": map[string]any{"type": "number", "description": "增加的 GB 数"},
		}, "required": []string{"id", "gb"}},
		Method: "POST", Path: idPath("/users/:id/add-traffic"), Body: []string{"gb"}},
	{Name: "reset_traffic", Description: "重置用户已用流量（需 users:write）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "string", "description": "用户 ID"}}, "required": []string{"id"}},
		Method: "POST", Path: idPath("/users/:id/reset-traffic")},
	{Name: "set_user_state", Description: "启用/停用用户（需 users:write）",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"id":      map[string]any{"type": "string", "description": "用户 ID"},
			"enabled": map[string]any{"type": "boolean", "description": "true 启用，false 停用"},
		}, "required": []string{"id", "enabled"}},
		Method: "PUT", Path: idPath("/users/:id/state"), Body: []string{"enabled"}},
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func mcpResult(id json.RawMessage, result any) gin.H {
	return gin.H{"jsonrpc": "2.0", "id": id, "result": result}
}

func mcpError(id json.RawMessage, code int, msg string) gin.H {
	return gin.H{"jsonrpc": "2.0", "id": id, "error": gin.H{"code": code, "message": msg}}
}

// mcpHandler is POST /mcp. Auth already ran (authRequired +
// tokenRoutes "POST /mcp" = any valid token); an admin session may
// also call it, dispatching with its own cookie-less request would
// lose the session, so session callers are refused with guidance.
func (s *Server) mcpHandler(c *gin.Context) {
	if apiTokenOf(c) == nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "MCP 需要 API 令牌（plt_…）鉴权，请在「扩展 → API 令牌」创建后以 Bearer 方式调用"})
		return
	}
	var req mcpRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, mcpError(nil, -32700, "parse error"))
		return
	}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		ver := params.ProtocolVersion
		if ver == "" {
			ver = "2025-03-26"
		}
		c.JSON(http.StatusOK, mcpResult(req.ID, gin.H{
			"protocolVersion": ver,
			"capabilities":    gin.H{"tools": gin.H{}},
			"serverInfo":      gin.H{"name": "polaris", "version": Version},
		}))
	case "notifications/initialized", "notifications/cancelled":
		c.Status(http.StatusAccepted)
	case "ping":
		c.JSON(http.StatusOK, mcpResult(req.ID, gin.H{}))
	case "tools/list":
		tools := make([]gin.H, 0, len(mcpTools))
		for _, t := range mcpTools {
			tools = append(tools, gin.H{
				"name": t.Name, "description": t.Description, "inputSchema": t.Schema,
			})
		}
		c.JSON(http.StatusOK, mcpResult(req.ID, gin.H{"tools": tools}))
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			c.JSON(http.StatusOK, mcpError(req.ID, -32602, "invalid params"))
			return
		}
		text, isErr := s.mcpCallTool(c, params.Name, params.Arguments)
		c.JSON(http.StatusOK, mcpResult(req.ID, gin.H{
			"content": []gin.H{{"type": "text", "text": text}},
			"isError": isErr,
		}))
	default:
		c.JSON(http.StatusOK, mcpError(req.ID, -32601, "method not found: "+req.Method))
	}
}

// mcpCallTool dispatches one tool through the REST router with the
// caller's token, returning the response body as text.
func (s *Server) mcpCallTool(c *gin.Context, name string, args map[string]any) (string, bool) {
	if args == nil {
		args = map[string]any{}
	}
	if name == "api_call" {
		return s.mcpAPICall(c, args)
	}
	var tool *mcpTool
	for i := range mcpTools {
		if mcpTools[i].Name == name {
			tool = &mcpTools[i]
			break
		}
	}
	if tool == nil {
		return "未知工具：" + name, true
	}
	path, err := tool.Path(args)
	if err != nil {
		return err.Error(), true
	}
	var body []byte
	if len(tool.Body) > 0 {
		payload := map[string]any{}
		for _, k := range tool.Body {
			if v, ok := args[k]; ok {
				payload[k] = v
			}
		}
		body, _ = json.Marshal(payload)
	}
	req := httptest.NewRequest(tool.Method, s.cfg.APIBase()+path, bytes.NewReader(body))
	req.Header.Set("Authorization", c.GetHeader("Authorization"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Polaris-MCP", "1")
	if key := c.GetHeader("Idempotency-Key"); key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	s.routerHandler().ServeHTTP(rec, req)
	text := strings.TrimSpace(rec.Body.String())
	if rec.Code >= 400 {
		return fmt.Sprintf("HTTP %d: %s", rec.Code, text), true
	}
	if text == "" {
		text = `{"ok":true}`
	}
	return text, false
}

// routerHandler caches the gin engine for in-process dispatch.
func (s *Server) routerHandler() http.Handler {
	s.mcpRouterOnce.Do(func() { s.mcpRouter = s.Router() })
	return s.mcpRouter
}

// mcpAPICall is the generic escape hatch: any panel REST endpoint
// (create inbound, edit node, change settings, …). Scope checks in
// the dispatched request decide: curated scopes cover their routes,
// mcp:full covers everything except credential management.
func (s *Server) mcpAPICall(c *gin.Context, args map[string]any) (string, bool) {
	method := strings.ToUpper(strArg(args, "method"))
	path := strArg(args, "path")
	if method == "" || !strings.HasPrefix(path, "/") {
		return "需要 method 与以 / 开头的 path（API base 之下，如 /inbounds）", true
	}
	var body []byte
	if b, ok := args["body"]; ok && b != nil {
		body, _ = json.Marshal(b)
	}
	req := httptest.NewRequest(method, s.cfg.APIBase()+path, bytes.NewReader(body))
	req.Header.Set("Authorization", c.GetHeader("Authorization"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Polaris-MCP", "1")
	if key := strArg(args, "idempotencyKey"); key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	s.routerHandler().ServeHTTP(rec, req)
	text := strings.TrimSpace(rec.Body.String())
	if rec.Code >= 400 {
		return fmt.Sprintf("HTTP %d: %s", rec.Code, text), true
	}
	if text == "" {
		text = `{"ok":true}`
	}
	return text, false
}

func init() {
	mcpTools = append(mcpTools,
		mcpTool{Name: "create_user", Description: "新建用户（需 users:write）",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"username": map[string]any{"type": "string"}, "trafficLimit": map[string]any{"type": "integer", "description": "字节，0 不限"},
				"expireAfterDays": map[string]any{"type": "integer"}, "planId": map[string]any{"type": "string"},
				"email": map[string]any{"type": "string"}, "remark": map[string]any{"type": "string"},
			}, "required": []string{"username"}},
			Method: "POST", Path: fixedPath("/users"), Body: []string{"username", "trafficLimit", "expireAfterDays", "planId", "email", "remark"}},
		mcpTool{Name: "delete_user", Description: "删除用户（需 users:write，不可逆）",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]any{"type": "string"}}, "required": []string{"id"}},
			Method: "DELETE", Path: idPath("/users/:id")},
		mcpTool{Name: "apply_plan", Description: "给用户开通/续费套餐（需 users:plan）；planId 空字符串取消套餐",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"id":     map[string]any{"type": "string", "description": "用户 ID"},
				"planId": map[string]any{"type": "string"}, "mode": map[string]any{"type": "string", "description": "renew（默认）或 switch"},
			}, "required": []string{"id", "planId"}},
			Method: "POST", Path: idPath("/users/:id/plan"), Body: []string{"planId", "mode"}},
		mcpTool{Name: "get_settings", Description: "读取面板设置（需 settings:read）",
			Schema: map[string]any{"type": "object", "properties": map[string]any{}},
			Method: "GET", Path: fixedPath("/settings")},
		mcpTool{Name: "list_api_endpoints", Description: "列出当前令牌可调用的全部 API 端点（OpenAPI），配合 api_call 使用",
			Schema: map[string]any{"type": "object", "properties": map[string]any{}},
			Method: "GET", Path: fixedPath("/openapi.json")},
		mcpTool{Name: "api_call", Description: "调用任意面板 API（新建入站 POST /inbounds、改节点、改设置等全部功能）。需令牌带 mcp:full 权限；普通令牌只能调其权限范围内的端点。先用 list_api_endpoints 查端点与参数",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"method":         map[string]any{"type": "string", "description": "GET/POST/PUT/DELETE"},
				"path":           map[string]any{"type": "string", "description": "API base 之下路径，如 /inbounds、/nodes/<id>"},
				"body":           map[string]any{"type": "object", "description": "JSON 请求体"},
				"idempotencyKey": map[string]any{"type": "string", "description": "写操作幂等键（可选）"},
			}, "required": []string{"method", "path"}},
			Method: "POST", Path: fixedPath("/mcp")},
	)
}
