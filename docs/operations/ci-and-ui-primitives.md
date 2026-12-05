# CI 调度、失败材料与共用 UI 规范

## 按改动调度

`.github/scripts/ci-scope.py` 是浏览器套件列表与 PR 范围选择的来源。文档改动只运行轻量检查；已明确归属的页面或浏览器脚本运行对应套件及前端构建。Go、协议、共享 UI、依赖、工作流和未知路径保守运行全量。重命名、删除、无有效差异或无法解析基线也不会默默跳过检查。

发布调用始终选择完整范围。只有真正完成全量 PR 浏览器／PostgreSQL 检查的 Git 树才生成可复用证明；局部检查的 PR 不生成证明，不能让发布借用它跳过重要回归。调度脚本有独立单元测试，新增页面若未映射会自动回退全量。

## 浏览器失败材料

CI 通过 `PYTHONPATH` 和显式开关 `POLARIS_BROWSER_DIAGNOSTICS=1` 为 Python Playwright 用例启用诊断，包含 Go 测试启动的 Python 子进程。异常退出时，在浏览器关闭前保存截图、脱敏网络事件和操作时序 trace，作为 `browser-evidence-*` artifact 保留 7 天。

材料有意保留隐私边界：网络日志只记录方法、状态、来源、路径和查询参数名称，不复制请求体、Cookie、授权头或查询值；订阅路径的 Token 也会隐藏。日志只保留最近 500 个事件。截图隐藏输入框、代码／复制区及二维码。trace 保留操作、时间和调用位置，去除输入参数、结果、页面快照、响应体和资源内容，不记录原始凭据；因此 trace viewer 不提供完整 DOM 回放，需结合截图和 CI 断言定位。

原始 trace 只写到不会上传的临时目录，清理成功后才复制到 artifact 目录；脱敏失败不会上传原始文件。成功用例的 trace 直接丢弃。无可用页面的失败仍保存脚本与上下文数量，具体异常保留在原有 CI 测试输出。

## 共用 UI 规范

`internal/uitheme/assets/tokens.css` 是面板和用户中心共用的字体、颜色、间距、圆角和控件尺寸来源：

- React 入口直接导入同一 CSS；Go 用户中心、登录页直接嵌入同一文件。
- 字体优先使用 Apple／系统 UI 字体，代码使用共用等宽字体栈。
- 默认浅／深表面和主色来自共用变量；桌面普通控件 40px、紧凑控件 34px，移动端触控目标至少 44px。
- 基础圆角统一为 6／10／14px，间距使用 4px 系列。

两套应用保留各自布局：管理端适合密集操作，用户中心适合订阅与用量阅读。暖灰、午夜、黑金及自选强调色继续覆盖默认色，不会被共用基础规范强制重置。Docker 前端构建显式复制这份共用资源，避免本地能构建但 CI 缺文件。

## 在线用例（活测）清单与统计

活测指 `TestLive*` 前缀的用例：不打桩，驱动真实浏览器、真实内核二进制或真实外部资源，验证单元测试够不到的整链行为。全部默认跳过，靠环境开关启用；开关未设或依赖二进制缺失时记为 Skip，不算失败。

当前共 **21 个用例，分布在 17 个测试文件**，分三类：

| 类别 | 数量 | 驱动方式 | CI 归属 |
| --- | --- | --- | --- |
| 浏览器活测 | 11 | Go 测试起服务后调 `web/scripts/` 下的 Playwright 脚本（仓库共 51 个 live/smoke 脚本） | ci.yml 的 passkeys job 逐步运行；release 的 test 阶段复用同树 PR 证明，树不一致则重跑 |
| 真实内核活测 | 9 | 直接拉起 xray / sing-box / mihomo / gost / realm 二进制组网验证 | go job 注入 `POLARIS_*_BIN` 后随包测试运行 |
| 外部资源活测 | 1 | 真实下载线路数据库仓库 | 仅手动开启 |

浏览器活测逐个清单（引擎覆盖 chromium + webkit，视口含 360/390/1440，浅色/深色双主题，各脚本略有差异）：

| 用例 | 开关 | 驱动脚本 | 覆盖 |
| --- | --- | --- | --- |
| TestLivePasskeyBrowser | POLARIS_PASSKEY_BROWSER_TEST | passkeys-live.py | WebAuthn 注册、重放拒绝、吊销与恢复 |
| TestLivePortalTelegramBrowser | POLARIS_PORTAL_BROWSER_TEST | portal-telegram-live.py | 用户中心 Telegram 登录轮询与 CSRF 防护 |
| TestLiveUserPortalBrowser | POLARIS_USER_PORTAL_BROWSER_TEST | user-portal-live.py | 注册门控、数据所有权、移动端导航 |
| TestLiveAccountBindingBrowser | POLARIS_USER_PORTAL_BROWSER_TEST | account-binding-live.py | 账号绑定与解绑约束 |
| TestLivePortalCDNBrowser | POLARIS_PORTAL_CDN_BROWSER_TEST | portal-cdn-live.py | 个人优选地址表单、地区/运营商选择、用户隔离 |
| TestLivePersonalCDNPoolBrowser | POLARIS_PERSONAL_CDN_BROWSER_TEST | portal-cdn-pool-live.mjs | 个人 CDN 池导入与展开 |
| TestLivePersonalCDNReliabilityBrowser | POLARIS_PERSONAL_CDN_RELIABILITY_BROWSER_TEST | portal-cdn-reliability-live.mjs | 探针配对、过期与陈旧编辑器防护 |
| TestLivePortalServicesBrowser | POLARIS_PORTAL_SERVICES_BROWSER_TEST（需 `-tags pro`） | portal-services-live.py | 真实结账、支付确认、订单与工单生命周期 |
| TestLiveAIAssistantBrowser | POLARIS_AI_BROWSER_TEST | ai-assistant-live.py | AI 供应商、项目知识、入站草稿与客服 |
| TestLiveAdminPagesBrowser | POLARIS_PAGES_BROWSER_TEST | admin-pages-live.py | 管理端各页面渲染与交互 |
| TestLiveWebsitesBrowser | POLARIS_WEBSITES_BROWSER_TEST | websites-live.mjs | 站点管理与打包下载 |

### 面板用例明细（TestLiveAdminPagesBrowser）

面板活测是覆盖面最广的单个用例（脚本 `web/scripts/admin-pages-live.py`，254 行）：

- **检查点 36 个/轮**：25 个页面路由全覆盖（仪表盘、统计、节点、地图、探针、内核、转发、入站、链路、模板、用户、商店、工单、套餐、订阅模板、证书、网站、设置、审计、转换、域名、Telegram、成本、扩展、许可证），加设置页 9 个页签逐个打开、新建用户抽屉、扩展市场页签。
- **矩阵**：默认 3 组（1440px 中文、390px 中文、1440px 英文，`POLARIS_PAGES_CASES` 可扩到 360/768/1024 与触控平板）；引擎默认 chromium，webkit 经 `POLARIS_PAGES_ENGINE` 切换；另有窄屏全路由横扫与订阅公开页（390px）各一轮。
- **每检查点 6 类断言**：错误边界未出现、页面非空白（至少一个标题）、无未捕获异常与 console 错误（导航取消、WebSocket 关闭等良性消息过滤）、无 /api/ 500、无数据加载失败横幅（上游 502–504 除外）、布局合格（文档横向溢出 >4px 报警并定位肇事元素、输入框不超出字段、宽表格可横滚、移动端刷新控件 ≥44px 且等高）。
- **专项交互 3 个**：入站页与链路页在 400px 矮视口下粘性导航不遮挡批量操作、用户页 560px 高度下抽屉可用。
- 可选 `POLARIS_PAGES_SHOTS` 输出全页截图，用于人工审美核查。

真实内核活测（依赖二进制经 `POLARIS_XRAY_BIN` / `POLARIS_SINGBOX_BIN` / `POLARIS_MIHOMO_BIN` / `POLARIS_GOST_BIN` / `POLARIS_REALM_BIN` 注入，缺失即跳过）：

| 用例 | 文件 | 覆盖 |
| --- | --- | --- |
| TestLiveAnyTLSProxyChainToXrayReality | proxy_chain_live_test.go | AnyTLS 经 sing-box 链式代理到 xray REALITY |
| TestLiveAnyTLSProxyChainToXrayWebSocket | proxy_chain_live_test.go | AnyTLS 链式代理到 xray WebSocket |
| TestLiveAnyTLSRelaySubscription | relay_endpoint_live_test.go | AnyTLS 中继订阅端到端 |
| TestLiveRealityRelaySubscription | relay_endpoint_live_test.go | REALITY 中继订阅端到端 |
| TestLiveOneClickRelay | relay_setup_test.go | 一键中继搭建全流程 |
| TestLiveRelayProxyProtocol | relay_access_live_test.go | 中继 PROXY protocol 透传 |
| TestLiveRelayBatch | relay_batch_live_test.go | gost 批量中继（多传输子用例） |
| TestLiveRelayBusinessThroughTunnel | relay_business_live_test.go | 业务流量经隧道中继计费 |
| TestLiveSourceReferenceAuthBillingAndFailClosed | sub_source_live_test.go | 源订阅鉴权、计费与失败关闭 |

外部资源活测：TestLiveRepositoryDatabase（route_database_fetch_live_test.go），开关 `POLARIS_DATABASE_REPOSITORY_TEST=1`，真实下载各源线路数据库，CI 不自动运行。

### 本地运行

浏览器活测前置：先构建管理端 UI（AI 等用例会打开真实管理页，缺 `web/dist` 必然超时），并让系统 python 能 import playwright：

```bash
cd web && npm ci && npm run build && cd ..
export PYTHONPATH=<playwright 所在 site-packages>
export POLARIS_PLAYWRIGHT_MODULE=$(python3 -c 'import pathlib, playwright; print(pathlib.Path(playwright.__file__).parent / "driver/package/index.mjs")')
POLARIS_PORTAL_CDN_BROWSER_TEST=1 go test ./internal/panel/ -run '^TestLivePortalCDNBrowser$' -count=1 -v
```

WebKit 在裸机上还需系统图形库（`python3 -m playwright install-deps webkit`），缺库时只有 webkit 引擎起不来，chromium 结果不受影响，汇报时要分开说明。真实内核活测只需把对应 `POLARIS_*_BIN` 指向本地二进制再跑包测试。

### 维护约定

- 新增页面或浏览器脚本时，同步 `.github/scripts/ci-scope.py` 的映射；未映射的新页面会自动回退全量，不会漏检。
- `web/scripts/` 不在 CI 触发路径内：只改脚本的 PR 不会运行 passkeys job，必须本地自验，并在 PR 里写明结果；这类改动也不触发自动发版，发版时 release 的 test 阶段会重跑兜底（实例：PR #517 修 portal-cdn-live.py 与 #515 默认展开行为的适配）。
- 用例新增、改名或开关变更时，同步更新本节清单与统计数字。
