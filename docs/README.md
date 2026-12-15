# Polaris 文档索引

[返回项目首页](../README.md)

按读者分为四类：用户手册（管理员和订阅用户都看这里）、运维专题、对接与插件、设计说明。不确定从哪里开始时，先读[用户使用手册](user-guide.md)。

## 用户使用手册

[user-guide.md](user-guide.md) 覆盖从安装到日常维护的全部操作，常用章节：

| 想做的事 | 章节 |
| --- | --- |
| 第一次部署主控、接入节点 | [安装与部署](user-guide.md#installation)、[首次配置](user-guide.md#first-connection) |
| 把后台安装到桌面 / 手机主屏幕（PWA） | [把后台安装为应用](user-guide.md#pwa) |
| 拿到订阅后连接 | [客户端使用](user-guide.md#client-use)、[用户中心](user-guide.md#user-center) |
| 管理节点、内核、探针、回程检测 | [节点与内核管理](user-guide.md#nodes) |
| 入站、模板、证书、Snell | [入站、模板与证书](user-guide.md#inbounds) |
| 用户、套餐、商店、优惠券、端口转发商品 | [用户、授权与套餐](user-guide.md#users) |
| 订阅设置、订阅转换、处理组 | [订阅设置与订阅转换](user-guide.md#subscriptions) |
| CDN、CDN 优选 IP、中转、路由、WARP | [域名、CDN、中转与路由](user-guide.md#networking)、[CDN 配置与排查](user-guide.md#cdn-setup) |
| Telegram、邮件、登录、通行密钥、通知策略、API 令牌、Webhook | [Telegram、登录与审计](user-guide.md#security) |
| 注册用户的注册 / 登录方式与绑定、自带节点、直登面板 | [注册用户身份、自带节点与直登面板](user-guide.md#member-nodes) |
| 升级（含小批升级）、备份、迁移 | [升级、备份与迁移](user-guide.md#maintenance) |
| 多主控高可用（主备、见证仲裁、故障切换） | [高可用（主备）](user-guide/ha.md) |
| 传统 VPN 远程接入（IKEv2 / L2TP / XAUTH / OpenVPN） | [传统 VPN](user-guide/vpn.md) |
| 专业版与许可证 | [专业版与许可证](user-guide.md#license) |
| 遇到问题 | [故障排查](user-guide.md#troubleshooting)、[兼容性与功能边界](user-guide.md#compatibility) |
| 环境变量与命令 | [配置与命令参考](user-guide.md#configuration) |

## 运维专题

| 文档 | 内容 |
| --- | --- |
| [个人 CDN 优选地址池](operations/personal-cdn-pool.md) | 用户手动维护、官方测速接入、个人上报令牌与公共池兜底 |
| [公共 CDN 固定地址与来源维护](operations/cdn-preferred-domains.md) | 固定／自动地址、配置保存时保留最新测速结果与订阅筛选 |
| [用户启用、禁用与连接排查](operations/user-availability.md) | 独立开关、节点应用状态、内核重载和共享链路排查 |
| [后台账号与角色](operations/admin-roles.md) | 超级管理员、节点运维、只读运维、客服、财务只读的权限范围 |
| [滥用与 P2P 形态检测](operations/abuse-detection.md) | IP 跳变、异地同登、订阅外传、令牌枚举、多账号与 P2P 形态检测的设置键、默认值和通知事件（只通知不处置） |
| [付款恢复、退款和运行健康](operations/recovery-and-health.md) | 在线订单的补单、退款流程和运行健康检查 |
| [高可用（主备）](user-guide/ha.md) | 主备一键部署、见证节点仲裁、看门狗三条件规则、故障切换与恢复 |
| [CI 调度、失败材料与共用 UI 规范](operations/ci-and-ui-primitives.md) | 按改动调度、浏览器失败材料、共用 UI 令牌，以及在线用例（活测）清单与统计 |

## 对接与插件

| 文档 | 内容 |
| --- | --- |
| [API 令牌与订单接口](plugins/api-tokens.md) | 令牌权限范围、续期 / 加流量接口、幂等键 |
| [插件扩展订阅](plugins/subscription.md) | 插件提供的订阅格式、订阅改写和外部指标接口 |
| [插件示例](examples/plugins) | 本仓库附带的最小示例 |
| [polaris-plugins](https://github.com/cuijianzhuang/polaris-plugins) | 插件 SDK、清单规范、示例插件，以及 CDN 优选 IP 测速程序 cf-ip-probe |

## 设计说明

设计说明记录各功能的实现方式、边界和验证方法，面向开发者和需要了解细节的管理员。日常操作以用户手册为准；两者不一致时，以代码和用户手册为准。

### 节点、内核与运维

| 文档 | 内容 |
| --- | --- |
| [节点小批升级](design/staged-upgrade.md) | Agent / 内核按批升级、观察期、失败停止和本机试运行回退 |
| [每节点探针策略](design/node-probe-policy.md) | 测试点继承、独立、关闭 |
| [节点双栈回程检测](design/node-route-trace.md) | traceroute 回程、定时检测、环境检查 |
| [三网回程监控](design/backhaul-monitor.md) | 三网延迟聚合、回程线路识别与运营商质量告警（设计稿，待审定） |
| [回程的本地 ASN 归属](design/route-asn.md) | ASN 数据库的获取、上传与启用 |
| [回程国家、省份、城市归属](design/route-geo.md) | 城市数据库与地理注释 |
| [探针大盘优化](design/probe-monitor.md) | 探针页与公开状态页的界面设计 |
| [公开状态页（服务状态）](design/public-status-page.md) | 面向客户的服务状态视图、字段白名单与可用率口径 |
| [运维通知策略](design/notification-policy.md) | 事件 × 渠道、合并窗口、维护静默 |
| [概览运维异常汇总](design/operational-overview.md) | 仪表盘「运维汇总」的统计口径 |
| [管理界面：运维与中转功能接入](design/operations-ui.md) | 各运维功能的界面入口与接口对照 |
| [控制台布局与主题](design/console-ui.md) | 参考 1Panel 的工作区布局、主题兼容与桌面／手机效果图 |
| [服务器网卡流量与成本统计](design/server-network-accounting.md) | 服务器成本页的统计方式 |
| [BT/P2P 流量形态检测](design/p2p-shape-detection.md) | 节点侧按用户聚合目标形态、分核数据源（mihomo / sing-box / xray）与检测规则（已实现，#511、#512） |

### 入站、路由与中转

| 文档 | 内容 |
| --- | --- |
| [入站模板](design/inbound-templates.md) | 预览、应用与同步 |
| [443 端口复用（SNI 分流）](design/port-443-mux.md) | 设计稿（待审定）：多协议共用 443、SNI 分流与网站回落 |
| [REALITY 目标发现与复核](design/reality-scanner.md) | 目标扫描与节点侧检测 |
| [Snell 独立用户接入](design/snell.md) | 多用户与独立 PSK 两种模式 |
| [按入站设置出站 IP 策略](design/outbound-ip-strategy.md) | 自动 / 仅 IPv4 / 仅 IPv6 / 优先 IPv4 / 优先 IPv6 |
| [均衡器之间回退](design/balancer-fallback.md) | 主组失败时切到备用组 |
| [入站一键中转与转发](design/relay-one-click.md) | 原样转发与认证隧道、多入口、诊断 |
| [中转变更影响预览](design/relay-change-preview.md) | 启停、删除前的影响清单 |

### 用户、订阅与计费

| 文档 | 内容 |
| --- | --- |
| [客户独立限速](design/per-user-speed-limit.md) | Agent 限速转发（专业版） |
| [端口转发商品化](design/forward-shop.md) | 套餐内的用户自助转发（专业版） |
| [用户级中转配额](design/user-relay-quota.md) | 管理员直授中转额度、独立重置/到期与自有节点自助转发（设计稿） |
| [分享订阅](design/share-subscriptions.md) | 独立凭据/限额/计量的分享对象（设计稿） |
| [可复用订阅处理组](design/sub-processing-groups.md) | 订阅转换的共享处理步骤（专业版） |
| [订阅节点组加工（呈现组）](design/sub-node-groups.md) | 视图组：谓词挑选、加工链、直连/中转勾选与分组呈现（设计稿） |
| [外部订阅节点资源与服务器引用](design/subscription-node-resources.md) | 外部节点的稳定标识与引用 |
| [用户流量采集与来源排查](design/user-traffic-attribution.md) | “没用却有流量”的排查方法 |
| [订单、计费与备份的故障一致性](design/transaction-durability.md) | 订单快照、交付与恢复 |
| [Gist 加密备份](design/gist-backup.md) | 加密备份推送到 GitHub Gist（固定 Gist、分片、恢复） |

### 账号、授权与界面

| 文档 | 内容 |
| --- | --- |
| [管理员通行密钥与账号恢复](design/passkeys.md) | Passkey 注册、登录、撤销与恢复码 |
| [用户自带节点](design/user-nodes.md) | 注册用户托管自己 VPS 的归属、审批与配额 |
| [注册用户身份体系](design/user-identity.md) | 注册用户的邮箱 / 密码 / GitHub 登录与绑定管理 |
| [注册用户 SSO 与通行密钥](design/user-identity-oauth-passkey.md) | SSO、Passkey 的用户侧登录与绑定 |
| [授权管理（许可证）](design/licensing.md) | 社区版 / 专业版、联网激活与离线许可证 |
| [插件系统设计](design/plugins.md) | 插件框架的分阶段设计 |
| [设置工作流与移动端完善](design/settings-workflows.md) | 设置页的未保存保护等交互 |
| [控制台 UI 打磨与主题方向](design/ui-refresh.md) | 布局与主题 |

### 对照分析

| 文档 | 内容 |
| --- | --- |
| [FLYX 与 Polaris 功能对照](design/flyx-feature-comparison.md) | 2026-10-24 的功能对照与改进建议；其中列为待办的通行密钥、小批升级、转发商品等已陆续实现，以上方各专题为准 |

## 参与开发

- [贡献指南](../CONTRIBUTING.md)：开发环境、提交前检查、PR 约定
- [安全策略](../SECURITY.md)：如何私下报告漏洞
