---
name: polaris-panel
description: 通过 MCP 端点或 polarisctl CLI 操作 Polaris 代理面板——用户（新建/启用/停用/续期/流量/套餐）、节点、入站、设置及任意面板 API。用户要求管理 Polaris 面板的用户、节点、入站、套餐、流量或设置时使用。
---

# Polaris 面板

Polaris 是多内核代理管理面板。智能体用 API 令牌（`plt_…`）操作它：
优先走内置 MCP 端点，也可用 `polarisctl` CLI。两者共用同一套令牌
权限与审计日志（操作人记为 `token:名称`）。

## 接入（缺什么问用户）

1. 面板地址，如 `https://panel.example.com`；面板有后台路径时带上，
   如 `https://panel.example.com/admin`。
2. API 令牌，在面板「扩展 → API 令牌」创建：
   - 只读：`users:read` / `nodes:read` / `traffic:read`。
   - 日常运维：再加 `users:write`、`users:renew`、`users:plan`。
   - 全功能（新建入站、改设置等全部操作）：`mcp:full`。
     令牌/管理员/密码管理永不开放。
3. 不要打印、记录或提交令牌。

### MCP（优先）

HTTP MCP 配置（Claude Code、Cursor 等）：

```json
{"mcpServers": {"polaris": {"type": "http",
  "url": "https://panel.example.com/api/v1/mcp",
  "headers": {"Authorization": "Bearer plt_…"}}}}
```

只支持 stdio 的客户端走 CLI 桥接（先 `polarisctl login`，或给进程设
`POLARIS_URL`/`POLARIS_TOKEN` 环境变量）：

```json
{"mcpServers": {"polaris": {"command": "polarisctl", "args": ["mcp"]}}}
```

### CLI 兜底

```bash
polarisctl login --url https://panel.example.com --token plt_…
polarisctl user list --q 名字
polarisctl user renew USER_ID --days 30
polarisctl api POST /inbounds -d @inbound.json
```

把本 skill 装进智能体：`polarisctl skill install`
（claude / codex / agents 三处都装，`--target` 单选）。

## 工具

常用 MCP 工具：`panel_overview`、`list_users`、`get_user`、
`create_user`、`delete_user`、`set_user_state`（启用/停用）、
`renew_user`、`add_traffic`、`reset_traffic`、`apply_plan`、
`list_nodes`、`get_node`、`list_inbounds`、`traffic_stats`、
`list_plans`、`get_settings`。

其余功能：先 `list_api_endpoints` 查端点，再 `api_call` 传
method/path/body（如新建入站 `POST /inbounds`、改设置
`PUT /settings`）。

## 规则

- 先查后写：先列表/搜索定位用户、节点、入站，按 ID 操作，不猜名字。
- 破坏性或不可逆操作（删用户/节点/入站、重置流量、切换套餐、
  影响全体的设置变更）先向用户确认。
- 订单/付款触发的续期、套餐、加流量带幂等键（`api_call` 的
  `idempotencyKey`，CLI 的 `--idempotency-key`），重试不重复生效。
- 返回 403 是令牌缺 scope：告诉用户要补哪个 scope，不要重试。
- 汇报结果带具体数值（新到期日、限额、ID），不要只说「已完成」。

## 操作实例

「把张三续期 30 天」——先找到人，再续期：

```json
{"tool": "list_users", "arguments": {"q": "张三"}}
{"tool": "renew_user", "arguments": {"id": "USER_ID", "days": 30}}
```

「停用李四」/「恢复李四」：

```json
{"tool": "set_user_state", "arguments": {"id": "USER_ID", "enabled": false}}
```

「给王五开通专业版套餐」——先列套餐，再开通：

```json
{"tool": "list_plans", "arguments": {}}
{"tool": "apply_plan", "arguments": {"id": "USER_ID", "planId": "PLAN_ID", "mode": "renew"}}
```

「新建一个入站」——没有现成工具，先查端点形态再调用
（节点和协议先向用户确认）：

```json
{"tool": "list_api_endpoints", "arguments": {}}
{"tool": "api_call", "arguments": {"method": "POST", "path": "/inbounds",
  "body": {"nodeId": "NODE_ID", "name": "tokyo-hy2", "protocol": "hysteria2"}}}
```

「把站点标题改成 X」：

```json
{"tool": "api_call", "arguments": {"method": "PUT", "path": "/settings",
  "body": {"site_title": "X"}}}
```

同样的操作用 CLI：

```bash
polarisctl user list --q 张三
polarisctl user renew USER_ID --days 30
polarisctl user disable USER_ID
polarisctl user plan USER_ID --plan PLAN_ID
polarisctl settings set site_title=X
polarisctl api POST /inbounds -d @inbound.json
```
