---
name: polaris-panel
description: Operate a Polaris proxy panel via its MCP endpoint or polarisctl CLI — users (create/enable/disable/renew/traffic/plan), nodes, inbounds, settings, and any other panel API. Use when the user asks to manage Polaris panel users, nodes, inbounds, plans, traffic, or settings.
---

# Polaris Panel

Polaris is a multi-core proxy management panel. Agents operate it through
an API token (`plt_…`), either via the built-in MCP endpoint (preferred)
or the `polarisctl` CLI. Both share the same token scopes and audit log
(operator recorded as `token:<name>`).

## Setup (ask the user if missing)

1. Panel URL, e.g. `https://panel.example.com` (include the admin path
   if the panel uses one, e.g. `https://panel.example.com/admin`).
2. API token created in the panel under Extensions → API Tokens.
   - Read-only work: `users:read` / `nodes:read` / `traffic:read`.
   - Daily operations: add `users:write`, `users:renew`, `users:plan`.
   - Full access (create inbounds, change settings, everything):
     `mcp:full`. Token/admin/password management is never exposed.
3. Never print, log, or commit the token.

### MCP (preferred)

HTTP MCP config (Claude Code, Cursor, …):

```json
{"mcpServers": {"polaris": {"type": "http",
  "url": "https://panel.example.com/api/v1/mcp",
  "headers": {"Authorization": "Bearer plt_…"}}}}
```

Stdio-only clients use the CLI bridge (after `polarisctl login`, or with
`POLARIS_URL`/`POLARIS_TOKEN` env):

```json
{"mcpServers": {"polaris": {"command": "polarisctl", "args": ["mcp"]}}}
```

### CLI fallback

```bash
polarisctl login --url https://panel.example.com --token plt_…
polarisctl user list --q NAME
polarisctl user renew USER_ID --days 30
polarisctl api POST /inbounds -d @inbound.json
```

Install this skill into an agent: `polarisctl skill install`
(targets: claude, codex, agents; `--target all` for every one).

## Tools

Curated MCP tools: `panel_overview`, `list_users`, `get_user`,
`create_user`, `delete_user`, `set_user_state` (enable/disable),
`renew_user`, `add_traffic`, `reset_traffic`, `apply_plan`,
`list_nodes`, `get_node`, `list_inbounds`, `traffic_stats`,
`list_plans`, `get_settings`.

Anything else: `list_api_endpoints` to discover endpoints, then
`api_call` with method/path/body (e.g. create an inbound:
`POST /inbounds`; change settings: `PUT /settings`).

## Rules

- Look before you write: resolve users/nodes/inbounds by listing or
  searching first; act on IDs, not guessed names.
- Confirm with the user before destructive or irreversible actions
  (delete user/node/inbound, reset traffic, switch plan, settings
  changes that affect everyone).
- For renew/plan/add-traffic from an order or payment, pass an
  idempotency key (`api_call` supports `idempotencyKey`; CLI:
  `--idempotency-key`) so retries don't double-apply.
- A 403 means the token lacks the scope — tell the user which scope to
  add instead of retrying.
- Report results with the concrete values returned (new expiry, limits,
  IDs), not just "done".

## Examples

"把张三续期 30 天" — find, then renew:

```json
{"tool": "list_users", "arguments": {"q": "张三"}}
{"tool": "renew_user", "arguments": {"id": "USER_ID", "days": 30}}
```

"停用李四" / "恢复李四":

```json
{"tool": "set_user_state", "arguments": {"id": "USER_ID", "enabled": false}}
```

"给王五开通专业版套餐" — list plans first, then apply:

```json
{"tool": "list_plans", "arguments": {}}
{"tool": "apply_plan", "arguments": {"id": "USER_ID", "planId": "PLAN_ID", "mode": "renew"}}
```

"新建一个入站" — no curated tool; discover the endpoint shape, then
call it (confirm node and protocol with the user first):

```json
{"tool": "list_api_endpoints", "arguments": {}}
{"tool": "api_call", "arguments": {"method": "POST", "path": "/inbounds",
  "body": {"nodeId": "NODE_ID", "name": "tokyo-hy2", "protocol": "hysteria2"}}}
```

"把站点标题改成 X":

```json
{"tool": "api_call", "arguments": {"method": "PUT", "path": "/settings",
  "body": {"site_title": "X"}}}
```

Same operations via CLI:

```bash
polarisctl user list --q 张三
polarisctl user renew USER_ID --days 30
polarisctl user disable USER_ID
polarisctl user plan USER_ID --plan PLAN_ID
polarisctl settings set site_title=X
polarisctl api POST /inbounds -d @inbound.json
```
