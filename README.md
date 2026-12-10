<p align="center">
  <img src="docs/brand/polaris-icon-concept.png" width="120" alt="Polaris 标志">
</p>

<h1 align="center">Polaris</h1>

<p align="center">多内核代理管理面板 · 一个主控，统一管理多台节点</p>

<p align="center">
  <a href="https://github.com/cuijianzhuang/Polaris/actions/workflows/release.yml"><img src="https://img.shields.io/github/actions/workflow/status/cuijianzhuang/Polaris/release.yml?branch=main&label=CI&logo=githubactions&logoColor=white" alt="CI"></a>
  <a href="https://github.com/cuijianzhuang/Polaris/actions/workflows/release.yml"><img src="https://img.shields.io/github/actions/workflow/status/cuijianzhuang/Polaris/release.yml?label=%E7%BC%96%E8%AF%91%E5%8F%91%E5%B8%83&logo=go&logoColor=white" alt="编译发布"></a>
  <a href="https://github.com/cuijianzhuang/Polaris/releases/latest"><img src="https://img.shields.io/github/v/release/cuijianzhuang/Polaris?label=%E6%9C%80%E6%96%B0%E7%89%88%E6%9C%AC&color=0E7490" alt="最新版本"></a>
  <a href="https://github.com/cuijianzhuang/Polaris/releases"><img src="https://img.shields.io/github/downloads/cuijianzhuang/Polaris/total?label=%E4%B8%8B%E8%BD%BD&color=0E7490" alt="下载量"></a>
  <a href="https://license.cuijianzhuang.com/admin"><img src="https://license.cuijianzhuang.com/usage/badge.svg" alt="在用实例"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/cuijianzhuang/Polaris?logo=go&logoColor=white" alt="Go 版本">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--only-blue" alt="License: AGPL-3.0-only"></a>
  <br>
  <a href="https://github.com/cuijianzhuang/Polaris/stargazers"><img src="https://img.shields.io/github/stars/cuijianzhuang/Polaris?style=social" alt="Stars"></a>
  <a href="https://github.com/cuijianzhuang/Polaris/network/members"><img src="https://img.shields.io/github/forks/cuijianzhuang/Polaris?style=social" alt="Forks"></a>
  <a href="https://github.com/cuijianzhuang/Polaris/commits/main"><img src="https://img.shields.io/github/last-commit/cuijianzhuang/Polaris?label=%E6%9C%80%E8%BF%91%E6%8F%90%E4%BA%A4" alt="最近提交"></a>
  <a href="https://github.com/cuijianzhuang/Polaris/issues"><img src="https://img.shields.io/github/issues/cuijianzhuang/Polaris?label=Issues" alt="Issues"></a>
  <a href="https://t.me/PolarisPanelOrg"><img src="https://img.shields.io/badge/Telegram-%E5%AE%98%E6%96%B9%E7%BE%A4%E7%BB%84-26A5E4?logo=telegram&logoColor=white" alt="Telegram 官方群组"></a>
</p>

<p align="center">
  <a href="#快速开始">快速开始</a> ·
  <a href="docs/user-guide.md">用户使用手册</a> ·
  <a href="docs/README.md">文档索引</a> ·
  <a href="https://github.com/cuijianzhuang/Polaris/releases">版本下载</a> ·
  <a href="#开发">开发指南</a> ·
  <a href="https://github.com/cuijianzhuang/Polaris/issues">问题反馈</a>
</p>

Polaris 将节点、入站、用户和订阅集中在一个面板中管理。每台节点运行 Agent，由它安装和管理 **Xray-core、sing-box、mihomo、Hysteria2 官方服务端**等内核；同一套用户和授权配置可以应用到不同节点与内核。

适合需要管理多台服务器、多种协议，以及统一分配用户流量、有效期和订阅的管理员。后台支持中文 / English、明暗主题和移动端布局。

## 核心功能

| 场景 | 能力 |
| --- | --- |
| 节点与内核 | 一次性令牌接入、节点状态与资源监控、多内核共存、Agent 升级、内核版本切换与失败回退 |
| 协议与入站 | VLESS、VMess、Trojan、Shadowsocks 2022、Hysteria2、TUIC、AnyTLS、Snell 等；支持 REALITY、Vision、XHTTP、WS、gRPC 等组合，按内核版本校验兼容性；入站模板批量生成、REALITY 目标检测 |
| 用户与套餐 | 流量配额、固定 / 首次使用后到期、周期重置、自动续订、分组和等级授权、节点流量包、IP / HWID 限制、批量操作；注册用户可自带节点托管（把自己的 VPS 接入面板自助管理，审批制，见[手册 · 注册用户与自带节点](docs/user-guide.md#member-nodes)） |
| 售卖与客服 | 套餐、Telegram 机器人商店与网页商店、兑换码与优惠券、易支付 / USDT / Telegram Stars 在线收款（专业版）、用户中心、邮箱 / 账号密码注册登录、工单、到期与续费提醒 |
| 订阅分发 | 通用链接、Clash / mihomo、sing-box、Surge、Loon、Quantumult X；订阅信息页、二维码、客户端导入、独立订阅域名 |
| 路由与中转 | 出站与负载均衡（组间回退）、全局 / 节点路由、WARP 分流、realm / GOST 端口转发、一键中转（多入口、诊断）、链式代理、CDN 入口（一键配置、连通检测、多节点自动子域名）与 Caddy 回源、CDN 优选 IP / 优选域名（测速点上报、Cloudflare 配置档共用测速点、Shodan 第三方反代候选（可选）、节点剔除） |
| 节点地图 | 世界地图展示所有节点的位置与在线状态，纯内置矢量图，无需外部地图服务，离线可用 |
| 日常运维 | 流量统计与月报、探针与公开状态页、三网延迟与回程检测、入站健康检测、通知策略（Telegram / 邮件 / Webhook）、Agent 与内核小批升级、定时备份与恢复、审计日志、服务器成本、多主控高可用 |
| 扩展与对接 | API 令牌（按权限范围）、OpenAPI、签名 Webhook、插件（订阅格式、订阅改写、外部指标），见 [polaris-plugins](https://github.com/cuijianzhuang/polaris-plugins) |
| 账号与安全 | 主控与 Agent 使用 mTLS；敏感字段加密；自定义后台路径。管理员与注册用户两套独立身份共用一个统一登录页：管理员用两步验证、通行密钥（Passkey）、GitHub / Telegram / OIDC / OAuth2 登录与后台多角色账号；注册用户可用邮箱验证码、账号密码、GitHub / 通行密钥 / SSO 登录并管理绑定，开通后可直登面板管理自己的节点（见[手册 · 注册用户身份](docs/user-guide.md#member-nodes)） |
| 专业版扩展 | 客户独立限速、订阅转换与处理组、DDNS 与域名绑定、Telegram 管理菜单、备份推送、在线收款、流量包 / 套餐节点倍率 / 端口转发商品、自定义 Logo、黑金专属主题 |

协议、传输和客户端并非任意组合。请以界面的能力提示为准，常见限制见[使用手册 · 兼容性](docs/user-guide.md#compatibility)。

## 工作方式

```mermaid
flowchart LR
    Admin[管理员] -->|HTTPS| Panel[主控：面板、用户、订阅与数据库]
    Panel <-->|mTLS：配置、状态与流量| Agent[节点 Agent]
    Agent -->|管理| Core[代理内核]
    Client[客户端] -->|代理连接| Core
```

代理流量由客户端直接连接节点，不经过主控。主控暂时离线时，节点按最后一次成功应用的配置继续运行，流量记录在本地，恢复连接后补报。配置变更会经过渲染、内核校验和应用，失败时回滚。

主控默认使用 SQLite，可选 PostgreSQL；基础部署无需单独安装数据库服务。

## 版本与许可证

本仓库社区代码采用 [GNU Affero General Public License v3.0](LICENSE)（SPDX：`AGPL-3.0-only`）。允许商业使用；分发软件或通过网络提供修改版服务时，需要履行该协议规定的对应源码提供、版权声明等义务。

未包含在本仓库中的 `polaris-pro` 等私有代码，其许可条款由相应权利人另行提供；面板激活码不替代开源协议义务。如需在 AGPL 条款之外使用或分发相关代码，应另行取得相应权利人的授权。第三方依赖和独立内核仍遵循各自许可证。

Copyright © 2026 Polaris contributors.

| 项目 | 社区版 | 专业版 |
| --- | --- | --- |
| 面板、节点、用户、订阅、多内核等基础功能 | 支持 | 支持 |
| 客户独立限速、订阅转换、DDNS 与域名绑定 | — | 需要相应许可证授权 |
| Telegram 管理菜单、备份推送到 Telegram / WebDAV / S3 | — | 需要相应许可证授权 |
| 在线收款（Telegram Stars、易支付、USDT） | 兑换码售卖 | 需要相应许可证授权 |
| 套餐增值：流量包、套餐专属节点倍率、端口转发商品 | — | 需要相应许可证授权 |
| 用户自带节点（每用户可托管的自有节点数 / 免审批开放制） | 每用户 3 台、审批制 | 由许可证 `userNodes` 限额放宽（未设为不限），开放制需许可证包含相应功能 |
| 自定义 Logo、黑金专属主题 | — | 激活许可证后在「设置 → 外观」配置 |
| 源码 | 本仓库 | 本仓库 + 私有 `polaris-pro` 代码 |
| Docker 镜像 | `ghcr.io/cuijianzhuang/polaris:latest` | `ghcr.io/cuijianzhuang/polaris:latest-pro` |

两种版本的数据和配置通用。一键安装可用 `--community` 或 `--pro` 指定版本，安装后用 `polaris switch community` / `polaris switch pro` 切换。**启用专业版功能需要专业版程序及有效授权，仅向社区版导入许可证不会补齐专业版代码。**

专业版在「许可证」页面联网激活或导入离线许可证。套餐、功能、数量上限、到期日和更新期限以该页面为准，详见[许可证管理](docs/user-guide.md#license)。

**试用**：[官方 Telegram 群](https://t.me/PolarisPanelOrg)内发放专业版试用激活码，可先体验全部高级功能——群内仅提供专业版试用。

## 使用统计

面板每 10 分钟向授权服务器发送一次匿名使用上报（实例 ID、面板版本、版本类型、集群机器数），用于统计在线实例数：在线口径取最近 30 分钟内的上报或许可证签到，30 天活跃口径下专业版实例来自许可证签到、社区版实例来自该上报。上报不含用户、节点或地址，来源 IP 仅记录在授权后台的实例明细中、不对外公开；未配置授权服务器时不上报。默认开启，可在「设置 → 常规 → 使用统计」关闭。

在用实例数（30 天内活跃）同时显示在授权后台、面板仪表盘和上方徽章中。

## 相关仓库

| 仓库 | 定位 | 可见性 |
| --- | --- | --- |
| [Polaris](https://github.com/cuijianzhuang/Polaris) | 主控 + Agent + Web（社区版核心） | 公开（AGPL-3.0） |
| `polaris-pro` | 专业版功能源文件，`-tags pro` 编入 | 私有 |
| `polaris-license` | 授权平台：签发 / 激活 / 续期 / 吊销 | 私有 |
| [polaris-plugins](https://github.com/cuijianzhuang/polaris-plugins) | 插件框架：协议、Schema、SDK、registry 与示例（含 `cf-ip-probe`） | 公开 |
| [Kaku](https://github.com/cuijianzhuang/Kaku) | 自托管发卡 / 售卡系统（专业版生态售卡渠道） | 公开 |

授权链：Kaku（付款 / 发卡）→ `polaris-license`（签名 / 续期 / 吊销）→ Polaris（激活校验）。插件链：宿主 Polaris 管理权限、事件、Webhook 与页面，`polaris-plugins` 提供清单、签名、SDK 与示例。插件开发入口见「扩展 → 插件」。

## 快速开始

### 1. 安装主控

准备一台支持 **systemd 的 Linux 服务器（amd64 / arm64）**，以 root 执行。将示例域名替换成自己的域名，并先解析到主控服务器：

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/cuijianzhuang/Polaris/main/scripts/install-panel.sh) install --community --domain panel.example.com
```

脚本会下载并校验发布文件，安装主控与 Caddy，生成密钥和后台路径，并输出后台地址及初始登录信息。安装专业版时将 `--community` 改为 `--pro`。

- 主控放行 `80/tcp`、`443/tcp`，以及 Agent 接入端口 `9443/tcp`；云服务器安全组也需要放行。
- `9443` 使用独立的 mTLS，应让 Agent 直连，不能经过普通 HTTP 反向代理或 CDN。
- 保存安装结果中的后台地址。访问站点根路径可能返回 404，这是自定义后台路径的预期行为。
- 没有域名时可去掉 `--domain panel.example.com`，使用 IP + HTTP 做临时测试。

使用 Docker 或自备反向代理，见[手册 · 安装与部署](docs/user-guide.md#installation)。

### 2. 接入节点

登录后台，进入「节点 → 节点列表」，点击「添加节点」，填写名称、地址并选择内核。创建后，将面板生成的安装命令复制到节点服务器，以 root 执行，等待显示在线。

主控服务器也可以同时作为节点：在主控上运行 `polaris node`。节点主动连接主控，无需额外开放 Agent 管理端口；客户端使用的代理端口仍需单独放行。

### 3. 创建入站并授权用户

1. 在「入站与转发 → 入站」创建入站，或通过「入站模板」预览并批量生成。
2. 确认内核运行正常、配置下发成功，并放行入站所需的 TCP / UDP 端口。
3. 在「用户」创建用户，设置配额和有效期，授权整台节点、分组或指定入站。
4. 复制该用户的订阅链接，导入兼容的客户端并测试连接。

完整步骤及检查方法见[手册 · 首次配置](docs/user-guide.md#first-connection)。普通订阅用户可直接阅读[客户端使用](docs/user-guide.md#client-use)。

## 常用运维命令

以下命令用于一键安装的主控服务器；执行 `polaris` 可打开交互式菜单。

| 命令 | 用途 |
| --- | --- |
| `polaris info` | 查看后台地址、端口与服务信息 |
| `polaris status` / `polaris log` | 查看运行状态 / 日志 |
| `polaris doctor` | 检查服务、端口、防火墙、DNS、HTTPS、时钟和磁盘 |
| `polaris check-update` / `polaris update` | 检查版本 / 升级主控 |
| `polaris backup` | 创建备份，可交互输入加密口令 |
| `polaris reset-password` | 重置管理员密码、解除账号锁定并注销会话 |
| `polaris help` | 查看全部命令 |

升级、恢复和迁移的操作顺序见[手册 · 维护与备份](docs/user-guide.md#maintenance)。

## 开发

需要 **Go 1.25 或更新的兼容版本、Node.js 与 npm**；前端 CI 使用 Node.js 22。前端构建产物会嵌入主控二进制，修改前端后需重新构建主控。

```bash
git clone https://github.com/cuijianzhuang/Polaris.git
cd Polaris
make web build       # 安装锁定的前端依赖，构建前端、主控和 Agent
make test            # go vet + Go 测试
```

启动主控需要配置密钥、数据目录和监听地址，见[手册 · 配置项](docs/user-guide.md#configuration)。前端开发服务器通过以下命令启动；需要同时运行后端，并使用根后台路径 `/`，让默认的 `/api` 代理匹配后端路由：

```bash
cd web
npm run dev
```

更多检查：

```bash
cd web
npm run i18n:check
npm run build
cd ..
make test-cores XRAY=/path/to/xray SINGBOX=/path/to/sing-box
```

真实内核测试需要对应二进制；mihomo、GOST、ACME 与防火墙等检查还有额外前置条件，参见 [CI 配置](.github/workflows/ci.yml)。未提供依赖时，相关测试可能跳过。

有私有 `polaris-pro` 仓库访问权限时，将其放在本仓库旁边：

```bash
scripts/pro.sh link ../polaris-pro
go build -tags pro ./...
go vet -tags pro ./...
go test -tags pro ./internal/panel/ ./internal/agent/ ./internal/license/
# 开发结束后可移除链接；不加 pro 标签始终构建社区版
scripts/pro.sh clean
```

链接后的专业版文件属于同一个 Go 包，修改链接文件会直接改动 `polaris-pro` 仓库。

| 目录 | 内容 |
| --- | --- |
| `cmd/panel`、`cmd/agent` | 主控与 Agent 入口 |
| `api/proto` | 主控与 Agent 的通信定义，使用 `buf generate` 生成代码 |
| `internal/core` | 内核适配器与能力矩阵 |
| `internal/panel`、`internal/agent` | API、调度、配置同步与节点执行逻辑 |
| `internal/store`、`internal/model` | 数据存储与统一模型 |
| `internal/sub`、`internal/license` | 订阅处理与许可证校验 |
| `web` | React + TypeScript + Vite 后台 |

贡献代码前请阅读[贡献指南](CONTRIBUTING.md)；全部文档见[文档索引](docs/README.md)。

登录后的 API 文档位于 `<后台路径>/api/v1/openapi.json`，实时节点数据通过 `<后台路径>/api/v1/ws` 提供。外部服务对接见 [API 令牌与订单接口](docs/plugins/api-tokens.md)。设计资料见[客户独立限速](docs/design/per-user-speed-limit.md)、[许可证机制](docs/design/licensing.md)和[插件系统设计提案](docs/design/plugins.md)。插件开发见 [polaris-plugins](https://github.com/cuijianzhuang/polaris-plugins)，管理入口在「扩展 → 插件」，使用说明见[用户手册](docs/user-guide.md#plugins)。

## 安全部署与问题反馈

- 使用 HTTPS，保存并备份 `POLARIS_SECRET_KEY`。它派生唯一加密密钥，保护 CA 私钥、证书私钥、REALITY 私钥、SS master key、API 令牌等敏感字段。丢失**或更换**该密钥后，已加密数据将无法解密，且当前不支持原地轮换。
- 设置自定义后台路径、强密码和两步验证；反向代理只信任实际使用的代理地址。
- 将订阅链接视为访问凭据。重置订阅同时更换用户 UUID 和密码，用户需要重新导入。
- 管理员拥有高权限，配置模板、Webhook 和远程规则来源应由可信人员维护。
- 管理会话令牌保存在浏览器 localStorage 中；使用可信浏览器环境。账号登录失败锁定也可能被知道用户名的人触发。

安全漏洞请按[安全策略](SECURITY.md)私下报告，不要公开提交 Issue。

遇到问题先查看[故障排查](docs/user-guide.md#troubleshooting)，再提交 [Issue](https://github.com/cuijianzhuang/Polaris/issues)。请提供版本、安装方式、相关内核与客户端版本、复现步骤及脱敏日志；不要提交订阅令牌、私钥、密码或完整备份。
