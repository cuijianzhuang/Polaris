# 游戏加速

> 状态：设计稿，待批准。批准后按 §8 分批实现，本稿不含任何代码变更。
>
> 2026-12-12 修订：按外部评审意见逐条对照仓库代码核验后采纳——新增凭据版本（重置即真正撤销旧配置）、计时采集改认证事件 + 连接数校准双通道、耗尽语义改方案 A（拒绝新认证、存量连接自然结束，取消原「宽限 + 强制断开」口径）、删除 Hysteria2 不支持的 per-user 限速、能力位随计量批登记并面板 fail-closed、会话上报搭 TrafficBatch 可靠通道、游戏权益独立重置判断。
>
> 一句话方案：**在现有节点 / Agent / 用户 / 套餐体系上加一个「游戏加速」服务类型：管理员把节点标记为游戏节点并指定承载的 Hysteria2 入站与支持的游戏区服；套餐新增一块与中转配额同构的游戏权益，按计费模式分计时 / 流量两类（独立额度、独立到期、设备数、区服范围）；有权益的用户在游戏入站上以复合身份 `<user>#game` 被下发，流量在计量 fold 里按后缀分流到独立的游戏账本、时长由 Agent 的会话上报单独累计；用户中心生成一份独立令牌的 sing-box TUN 配置，只有游戏流量（进程名 + 域名 / IP 段规则）走加速节点、其余直连。**
>
> 2026-12-16 修订：用户要求放开「只承载 Hysteria2」的协议限制。逐协议审计与分批扩展见 §11；§9 不做清单里的「TUIC 第二协议」一条自此作废，以 §11 为准。

## 1. 目标与非目标

### 目标

- 管理员可把任意在线节点标记为**游戏加速节点**：元数据含线路类型（IPLC / IEPL / IX 中转 / 普通 BGP）、出口地区（JP / HK / SG / US 等）、支持的游戏与区服标签（如 `pubg-krjp`、`pubg-as`）。游戏节点可与普通代理共用（同一节点既跑普通入站又跑游戏入站），也可独立部署。
- 承载协议首版只用 **Hysteria2**（UDP 友好、抗丢包，适合游戏流量），复用现有 hysteria 内核的用户集下发与流量统计，不新增内核、不改 Agent 协议的消息形态（计时会话上报是现有上报通道的新增字段，见 D6）。
- 套餐可售卖游戏权益，且分**两大计费模式**（套餐字段 `billing_mode` 区分，见 D4）：
- **计时套餐**：卖可用时长总量（如总计 100 小时），用户连接加速时按会话计时扣减、断开即停表；
- **流量套餐**：卖流量总量（如 200 GB），按游戏流量字节数扣减。
两类都另有**有效期（到期日）兜底**：时长 / 流量没用完，到期照样停。游戏权益可单独成套餐卖，也可作为现有套餐的附加权益，与普通代理流量分开计量、分开用尽。
- 用户中心新增「游戏加速」入口：一键生成 **sing-box TUN 模式客户端配置**（下载 / 二维码 / 导入链接），与普通订阅相互独立（独立的 game 令牌，泄露或重置互不影响）。
- 计量与处置闭环：流量按用户单独统计、超量自动处置；时长按会话累计、耗尽自动处置（口径见 D5 / D6）。恢复（充值 / 续期 / 重置）后自动恢复下发。
- 后台可维护节点游戏标记与游戏 / 区服目录、编辑套餐游戏权益、查看每用户的游戏用量（流量与时长两种口径）。

### 非目标（首版刻意不做）

- **不做自研客户端**。Windows 上 TUN 模式依赖 GUI.for.SingBox / sing-box 官方客户端等第三方客户端，面板只生成配置（见 §7 的现实约束）。
- 不做手游、主机（PS / Xbox）加速：没有 TUN 与进程名可用，形态完全不同。
- 不做进程级 DPI / 流量内容识别：分流只靠客户端规则（进程名、域名、IP 段），不靠服务端猜。
- 不做按游戏分别计价 / 分别计量：一个用户的游戏额度（时长或流量）是一个池子，不按游戏拆账；同一用户同时持有计时与流量两份权益的叠加 / 切换也不做——一个用户同一时刻只有一种生效的游戏计费模式（由最近一次套餐应用 / 直授决定）。
- 不做游戏专属的端口跳跃（port hopping）、多节点自动选优 / 自动故障切换：配置里给用户全部可达游戏节点做成一个 selector，用户手动选；自动测速选优列为后续。
- 不承诺解决机房出口 IP 被个别游戏风控的问题（见 §9），那是节点选型与运营层面的事。

## 2. 原理与流量路径

游戏加速与普通代理的差别不在协议，在**客户端分流**与**计量归属**：

1. 用户在客户端导入游戏配置（sing-box TUN）：TUN 接管全局流量，route 规则把命中游戏规则集的流量（游戏进程名、游戏域名、游戏服务器 IP 段）送进游戏加速节点的选择器，其余流量 `final = direct` 直连。普通订阅配置完全不动，两份配置、两个令牌、互不影响。
2. 游戏节点上跑一个普通的 Hysteria2 入站（管理员创建、被节点游戏标记引用）。有游戏权益的用户以**影子身份**出现在该入站的用户集里：内核侧身份为 `<user>#game`、凭据独立派生（见 D3）。这与分享订阅的 `<user>#<share>` 复合身份是同一套机制（`internal/panel/sharesub.go:38` `shareIdentity`），内核与 Agent 都只把它当 opaque 字符串。
3. **流量口径**：内核按身份回报流量增量（`model.TrafficDelta` 只有用户维度、没有入站维度），面板计量 fold 识别 `#game` 后缀后把增量记进**游戏流量账本**（`game_used` + 游戏日统计），不进普通流量的 `used_up / used_down`。为什么不用入站 tag 总量归属（中转配额那条路）：tag counter 是入站总量、没有用户维度，而游戏入站是多用户共享入站，必须先有「这是谁的游戏流量」才能扣谁的额度——复合身份是现有代码里唯一已经验证过的 per-user 拆分手段。
4. **计时口径**：hysteria 适配器有两条现成信号——认证回调能看到每次连接的建立时刻、stats 接口 `/online` 能看到每个身份的连接数（`internal/core/hysteria/online.go`），Agent 也已有 20 秒一轮的在线状态上报（`internal/agent/agent.go:793` `sendOnlineIPs`）。计时会话由 Agent 在这两条信号上维护：认证回调记开会话事件、`/online` 连接数做周期校准，会话累计秒数搭流量上报的可靠通道（TrafficBatch）一并回报，面板 fold 进**游戏时长账本**（`game_time_used_sec` + 会话表）。细节与防多扣的封顶规则见 D6。
5. 超量 / 耗尽 / 到期都由权益状态决定 spec 下发：游戏身份只在权益有效时进入入站用户集，失效即下一轮 spec 不再下发、新连接被拒绝认证；**已建立的连接不被强制断开、自然结束**（摘除身份断不开存量连接，这是现有实现的事实，耗尽语义按方案 A 设计，见 D5 / D6）。

流量路径：游戏客户端 →（TUN 规则命中）→ 游戏节点 hy2 入站（出口 IP = 节点出口）→ 游戏服务器；未命中的流量从用户本地直连出网，不经过任何节点。

## 3. 现状与复用点

| 现有机制 | 位置 | 本设计如何用 |
|---|---|---|
| 套餐 = `Group{Plan:true}` | `internal/store/models.go:373` `Group`，权益字段 `TrafficLimit / Days / ResetPolicy / DeviceLimit / IPLimit / NodeLimit / Level`，售价 `Price`（展示串）与 `Sale / PriceStars / PriceCNY / PriceUSDT` | 游戏权益作为 Group 内嵌的一块新权益结构体（见下行），不新建套餐表；商店（TG bot / 网页商店）卖的仍是套餐，零改动 |
| 子权益先例：中转配额 | `internal/store/models.go:884` `ForwardEntitlement`（Group 内嵌）；User 侧副本 + `FwdUsed / FwdCapped / FwdSource / FwdResetDay / FwdExpireAt`（`models.go:316` 起）；`internal/panel/plans.go:73` `applyPlan` 整组拷贝并对被覆盖的直授写审计 | 游戏权益逐项照抄这个形状：`GameEntitlement` 内嵌 Group 与 User，User 侧加游戏运行字段（用量、封顶标记、来源、独立重置日 / 到期）；applyPlan 整组拷贝；管理员直授（grant）与被套餐覆盖的审计同理 |
| 用户主额度与状态机 | `internal/store/models.go:205` `User`：`TrafficLimit / UsedUp / UsedDown / ExpireAt / Status`（active / limited / expired / disabled）；`internal/panel/traffic.go` 的 sweep 用 `computeStatus` 切换状态 | 游戏权益不复用主 Status（游戏用尽不能把普通代理也停了）：单独的封顶标记 + 独立到期判断，判断逻辑仿照但独立 |
| 计量 fold | `internal/panel/traffic.go`：内核 `CollectTraffic` → Agent 汇总 → fold 事务写 `TrafficHourly / TrafficDaily` 并 `addToUsers` 累加 `used_up / used_down`；中转流量走 tag counter 经 `forwardOwners` 归属后单独累加 `fwd_used`（`traffic.go:259` 起）。Agent 上报节律：心跳 2 秒、流量 10 秒、在线 IP 20 秒（`internal/agent/agent.go:55`） | 流量模式：fold 增加 `#game` 分支累加 `game_used` 并写游戏日统计。计时模式：会话秒数增量搭流量上报同批到达（新增字段），fold 增加会话分支累加 `game_time_used_sec` 并更新会话表（会话增量搭 TrafficBatch 同批到达，见 D6）。两条分支相互独立、互不影响普通账本 |
| 复合身份 | `internal/panel/sharesub.go:38` `shareIdentity` / `:42` `mainIdentity`；`internal/panel/spec.go:363` 起 `inboundUsers` 为每个 served 用户追加分享影子身份 | 游戏影子身份 `shareIdentity(userID, "game")` 同构追加，但只出现在游戏入站上；`mainIdentity` 现状对任意 `#` 后缀都剥，fold 改造时必须先判 `#game` 再走原有分享路径，顺序写进测试 |
| spec 用户集 | `internal/panel/spec.go:329` `inboundUsers`：只下发 status=active（或 limited 且有流量包）的用户；停服靠「不下发」实现 | 游戏入站走单独分支：served 条件换成游戏权益有效（按计费模式分别判断，见 D3），其余入站不受影响 |
| Hysteria2 内核 | `internal/core/hysteria`：`Adapter.SetUsers / AddUsers / RemoveUsers / CollectTraffic`（`hysteria.go:244 / 311 / 356`，走内核 stats 接口）；入站协议 `model.ProtoHysteria2`（`internal/model/inbound.go:35`），支持 salamander 混淆与带宽提示；spec 内授权用户集 `model.Inbound.Users`（`inbound.go:224`）；在线观察 `online.go`：`/online` 给每身份连接数、认证回调记录源 IP | 游戏入站就是一个普通 hy2 入站，用户集构成不同而已；流量模式下内核、Agent 零改动。计时模式的会话观察走双通道：认证回调（`noteClient`）记连接建立事件、`/online` 连接数做周期校准，会话簿记归 Agent 一层（见 D6），不新增轮询器 |
| 节点角色表先例 | `internal/store/unlock.go` `NodeUnlock`：一节点一行、是配置不是运行时状态；`Node.Labels`（`models.go:24`）、`Region / Flag` | 节点游戏元数据同样新建一节点一行的 `NodeGame` 表，不往 `nodes` 表塞列；出口地区直接复用 Node 的 `Region / Flag` 展示，不在 NodeGame 里重复存 |
| 能力协商 | `internal/model/agent_features.go` 注册表 + `Node.AgentFeatures`；`internal/panel/agentsvc.go:232` 在 spec 带解锁后端时校验 `dns-unlock-v1` | **流量模式不需要新能力位**（Agent 行为无变化，游戏入站对旧 Agent 就是普通 hy2 入站）。**计时模式需要**：会话观察与上报是 Agent 的新行为，新增能力位 `game-time-v1`，spec 只把计时模式用户下发到广告了该能力的节点（理由见 D6），节点页对不支持的节点明确显示「不支持计时套餐」。该能力位**随批 4 计量实现才登记**进注册表，并在 Agent `featureSet()` 中加显式门控（与现有 gated features 同样写法，计量未就绪的构建不广告）；面板 **fail-closed**：未确认节点广告该能力时绝不下发计时模式用户，不依赖运营不开卖来保账务 |
| 订阅渲染 | `internal/sub` 注册表式渲染器；`internal/sub/singbox.go:15` `DefaultSingboxTemplate` 已含 TUN inbound + route 骨架（规则来自订阅规则方案）；`SingboxOutbound` 已支持 hysteria2 outbound；订阅入口 `/sub/:token`，设备数靠请求 HWID 校验 `DeviceLimit`（`internal/panel/subscription.go:124`） | 游戏配置是新渲染模式而非新格式：复用模板骨架与 outbound 转换，换上游戏规则集与 `final=direct`；入口独立为 `/sub/game/:token`；设备校验复用同一条 HWID 路径（见 D7） |
| 用户中心（portal） | 服务端渲染：`internal/panel/router.go:118` 起 portalPath 路由组；`internal/panel/portal_pages.go` `renderPortalSection` + `sub.PortalNavigation` 按条件挂分区（商店 / 我的节点 / 我的转发 / 分享订阅 / 解锁服务） | 新增「游戏加速」分区，同模式加 Nav URL 与路由；显隐条件 = 用户有游戏权益或功能总开关开且有游戏节点 |
| 许可证门控先例 | `internal/license/license.go:20` 起 `Feature*` 常量；portal 转发入口要求 `license().Allow(license.FeaturePlanAddons)` | 游戏加速不设 Pro 门控（§10 Q1 已拍板，2026-12-12），不引用此先例 |

硬约束（与既有设计一致）：

- 同步升级纪律：新表 / 新列只增不删；游戏功能全部增量，不改现有表语义。
- 计量 upsert 的教训（#513 / #560）：新增游戏日统计表与会话表的 ON CONFLICT 更新必须用**表限定列名**（`game_traffic_days.up + excluded.up` 式），且 fold 里的写入错误不许 `_ =` 吞掉，要记 Warn 日志。
- 面板不执行系统命令、配置只走 spec 下发的硬边界不变：游戏功能不引入任何新的节点侧执行动作；面板没有「直连内核踢人」的通道——spec 摘除身份只能阻止新认证、断不开已建立的连接，耗尽语义必须按这个事实设计（见 D6 方案 A）。

## 4. 决策

### D1 节点角色：独立 `NodeGame` 表 + 引用一个 hy2 入站

新建 `NodeGame`（一节点一行，缺行 = 不参与游戏加速，仿 `NodeUnlock`）：

| 字段 | 说明 |
|---|---|
| `NodeID` | 主键 |
| `Enabled` | 是否作为游戏节点对外服务 |
| `LineType` | `iplc` / `iepl` / `ix` / `bgp`，只用于展示与用户选节点时的说明，不影响转发行为 |
| `InboundID` | 承载游戏的 Hysteria2 入站 id；首版一节点只允许一个游戏入站（多入站多区服拆分列为后续） |
| `Services` | JSON 数组：该节点支持的游戏 / 区服键（见 D2），如 `["pubg-krjp", "pubg-as"]` |
| `Disabled` | 节点级总开关（仿 `NodeUnlock.Disabled`）：置真后该节点游戏身份全部摘除、配置里不再出现，普通代理入站不受影响 |

管理员把节点标记为游戏节点的前置校验：节点在线、InboundID 指向本节点一个已启用的 hy2 入站。不满足时保存报错并说明原因，不静默降级。

### D2 游戏 / 区服目录：内置目录 + 管理员可扩展

目录放在 `internal/model`（仿 `UnlockServiceKeys / UnlockServiceNames` 的组织方式），每个游戏键带：显示名、客户端进程名列表、域名后缀列表、IP 段列表（可空）。首版内置只做 PUBG 两个区服（用户当前实际需求）：

- `pubg-krjp`：PUBG KR/JP 服。进程名 `TslGame.exe`（含 `TslGame_BE.exe` 等启动器进程在实现批按实测补齐）；域名与 IP 段以实现批抓取的 PUBG 官方服务器段为准，写进目录时注明来源与日期。
- `pubg-as`：PUBG AS 服（新加坡）。

外加 `custom` 口径：管理员可在设置页维护自定义游戏（名称 + 进程名 + 域名 / IP 段），存 Setting JSON（仿 #556 解锁域名后台维护的 `unlock_service_domains` 全表替换模式），保存时校验格式并立即对后续生成的配置生效。目录是**配置生成素材**，不是服务端识别依据——服务端永远只认身份与流量 / 会话，不认「这是不是游戏流量」。

### D3 用户集与影子身份：权益决定下发，凭据派生不落表

- 游戏入站的用户集在 `BuildSpec` 里单独组装：某用户被下发当且仅当 (a) 账号未停用 / 未封禁（与 `inboundUsers` 同一道门）；(b) 游戏权益有效（按计费模式判断，见 D4 / D5 / D6）：流量模式看额度未用尽且未封顶，计时模式看剩余时长大于 0，两类共同看游戏未到期（`GameExpireAt` 与账号 `ExpireAt` 取早）；(c) 区服覆盖：用户权益的 `GameServices` 为空（不限制）或与节点 `NodeGame.Services` 有交集；(d) 计时模式用户额外要求节点 Agent 广告 `game-time-v1`（D6）。
- 影子身份：`ID = <user>#game`；hy2 密码由面板密钥与**凭据版本**派生（`HMAC(panel secret, userID + ":game:" + GameCredentialVersion)` 的截断编码，实现批定细节），不新建凭据表、不需要用户另设密码。`GameCredentialVersion` 是 User 上的游戏凭据版本号（见 D4）：**重置 GameToken 与重置主凭据（订阅凭据）时都将版本 +1，并 MarkDirty 把新用户集下发到游戏节点**，派生密码随之轮换——用户先前下载的 sing-box 配置里保存的旧密码立即失效，「重置即撤销旧配置」真正兑现。只改下载令牌而不轮换实际认证凭据的重置是假撤销，不接受。portal 文案与此对齐（见 D7）。
- 游戏入站**不**追加分享影子身份：分享订阅不含游戏权益，`#game` 与 `#<share>` 互斥出现在不同入站上。
- 普通入站的用户集完全不变：有游戏权益不会让用户多出现在任何普通入站上，反之亦然。

### D4 套餐权益：`GameEntitlement`、计费模式与档位示例

`Group` 与 `User` 各内嵌一份（字段名两边一致，applyPlan 整组拷贝）。两类套餐共用一块权益结构，靠 `GameBillingMode` 区分。**全文唯一权威字段表如下**（套餐字段与 User 副本同名、同列；其余章节引用字段时以此表为准）：

| Go 字段 | 数据库列 | JSON API 名 | 归属 | 说明 |
|---|---|---|---|---|
| `GameBillingMode string` | `game_billing_mode` | `game_billing_mode` | 套餐 + User 副本 | `time`（计时）/ `traffic`（流量）；空 = 不含游戏权益。运营建套餐时二选一 |
| `GameDevices int` | `game_devices` | `game_devices` | 套餐 + User 副本 | 可拉取游戏配置的设备数，0 = 跟随账号 `DeviceLimit`（账号也为 0 则不限） |
| `GameServices []string` | `game_services` | `game_services` | 套餐 + User 副本 | 可用游戏 / 区服键，空 = 全部区服 |
| `GameTraffic int64` | `game_traffic` | `game_traffic` | 套餐 + User 副本 | 每周期流量额度（字节），0 = 无流量额度（流量模式） |
| `GameTimeLimitSec int64` | `game_time_limit_sec` | `game_time_limit_sec` | 套餐 + User 副本 | 总可用时长（秒），0 = 无时长额度（计时模式） |
| `GameUnlimited bool` | `game_unlimited` | `game_unlimited` | 套餐 + User 副本 | 不限量档（独享线路版用）：为真时**当前计费模式**的额度字段不参与判定（流量不限与时长不限靠 `GameBillingMode` 区分，不共用语义）；独立成字段而不是用 -1 / 0 魔数 |
| `GameUsed int64` | `game_used` | `game_used` | User 运行 | 流量模式已用字节 |
| `GameTimeUsedSec int64` | `game_time_used_sec` | `game_time_used_sec` | User 运行 | 计时模式已用秒（记账口径见 D6） |
| `GameCapped bool` | `game_capped` | `game_capped` | User 运行 | 流量封顶标记（超量处置见 D5） |
| `GameSource string` | `game_source` | `game_source` | User 运行 | `plan` / `grant` |
| `GameResetDay int` | `game_reset_day` | `game_reset_day` | User 运行 | 独立重置日，> 0 时不跟随账号 `ResetPolicy`（与 `FwdResetDay` 同语义） |
| `GameExpireAt *time` | `game_expire_at` | `game_expire_at` | User 运行 | 游戏权益到期（见下「有效期兜底」） |
| `GameLastResetAt *time` | `game_last_reset_at` | `game_last_reset_at` | User 运行 | 上次周期重置时刻 |
| `GameToken string` | `game_token` | —（不经 API 回显明文） | User 运行 | 游戏配置令牌，仿 `SubToken`，可单独重置（重置副作用见 D3） |
| `GameCredentialVersion int64` | `game_credential_version` | `game_credential_version` | User 运行 | 游戏凭据版本：进 hy2 密码派生公式；重置 GameToken 或主凭据时 +1 并下发新用户集（见 D3） |
| `GameExhaustedAt *time` | `game_exhausted_at` | `game_exhausted_at` | User 运行 | 面板落库的统一耗尽时间戳：流量封顶或时长耗尽时在面板事务内写入，所有节点共用同一时刻判定，供多节点一致处理与审计；恢复（充值 / 续期 / 重置）时清空 |

已删除的字段（评审后确认不做，不要在实现里复活）：`GameOverAction` / `GameThrottleMbps`（超量处置只剩 stop，见 D5）、`GameSpeedMbps`（Hysteria2 没有 per-user 限速路径——spec 组装时 hy2 被明确排除在 `NodeSpec.UserLimits` 之外，见 `internal/panel/spec.go`——该字段对 hy2 不生效，首版直接移除，需要限速时另行设计 hy2 用户级限速机制）。

有效期兜底（两类共同）：套餐的 `Days` 决定游戏权益到期——applyPlan 时写入 User 的 `GameExpireAt`（与中转配额的 `FwdExpireAt` 同语义：为空则跟随账号到期，取两者较早者停服）。时长 / 流量没用完但 `GameExpireAt` 到了，照样停；反过来额度先用尽也照样停。先到先停。

**重置判断独立于主账号**：游戏权益不复用 applyPlan 里按主账号状态（`computeStatus` 是否 active）决定的 reset 分支——游戏额度有自己的生命周期。游戏侧单独判定五种情形：续费同套餐、换套餐、周期重置（`ResetPolicy` / `GameResetDay`，流量与时长都在周期重置时清零）、管理员直授覆盖、权益到期，分别决定额度是否清零、`GameCapped` 是否清除、`GameExhaustedAt` 是否清空。主账号是否 active 不影响游戏额度的恢复：典型场景是主账号 active、普通流量未用尽、游戏额度已耗尽，此时续费同套餐必须能让游戏额度恢复（批 1 有专门测试）。

档位示例（**只给结构，价格是运营在套餐 `Price` / `Sale` 字段里填的，本文档不写死任何零售价**）：

| 档位 | 字段表达 |
|---|---|
| 计时 · 体验 | `GameBillingMode=time, GameTimeLimitSec=10h, Days=30`（到期兜底）`, GameDevices=1, GameServices=["pubg-krjp"]` |
| 计时 · 月卡 | `GameBillingMode=time, GameTimeLimitSec=100h, Days=30, GameDevices=2, GameServices=[]`（全部区服） |
| 计时 · 季卡 | `GameBillingMode=time, GameTimeLimitSec=300h, Days=90, GameDevices=3`，`ResetPolicy=monthly` 时按月回时长还是总量一次给足，由运营在套餐上选（字段口径：ResetPolicy 非 none 即按周期回） |
| 流量 · 轻量 | `GameBillingMode=traffic, GameTraffic=50GB, Days=30, GameDevices=1, GameServices=["pubg-krjp"]` |
| 流量 · 月卡 | `GameBillingMode=traffic, GameTraffic=200GB, Days=30, GameDevices=2, GameServices=[]` |
| 流量 · 独享线路版 | `GameBillingMode=traffic, GameUnlimited=true, GameDevices=5`，节点范围靠套餐 `Level` / 分组只圈定独享游戏节点（节点不与他人共用靠运营分配，字段层面与月卡的区别只有额度与节点范围） |

### D5 流量模式计量：复用 fold，独立账本，超量处置只保留停用（stop）

- 上报与差分累计：完全复用现有路径——内核 `CollectTraffic` 按身份给增量、Agent 每 10 秒（默认节律）汇总上报、面板 fold 做差分累计（`TrafficDelta` 本来就是「距上次采集的增量」语义，不需要任何新的差分逻辑）。fold 分支（批 5 实现）：增量身份以 `#game` 结尾 → 主身份剥后缀归属用户，字节数按节点倍率 / 套餐倍率算出 charged 值后累加 `game_used`（`addToUsers` 加一列，与 `fwd_used` 同路），并 upsert 游戏日统计 `GameTrafficDay{UserID, Day, NodeID, Up, Down}`（写法遵守 §3 的表限定列名与错误不吞两条教训）；该增量**不**进 `used_up / used_down`，`TrafficHourly / TrafficDaily` 也不记（游戏有自己的日表，普通流量图表保持纯净——这是与分享流量「并回主账」处理方式的有意区别，因为游戏额度是独立池子）。
- 超量判定：fold 后若 `GameUsed >= GameTraffic`（且非不限量）在面板事务内置 `GameCapped=true`、写 `GameExhaustedAt`（统一耗尽时间戳，见 D4）并发事件通知（仿 `user_limited` 的通知形状，文案点明是游戏额度）；sweep 在周期重置 / 直授调整 / 套餐续期时按 D4 的独立重置判断清 `GameUsed`、`GameCapped` 与 `GameExhaustedAt`。
- 超量处置只有 `stop` 一种（首版不做限速续用）：下一轮 spec 不再下发影子身份、**新连接被拒绝认证**；**已建立的连接不被强制断开、自然结束**——hysteria 的 `RemoveUsers` 只修改认证表、断不开存量连接（`HotUsers` 热更新不重启内核），这是核查现有实现后的事实口径，不承诺硬性断开时间，一般即当前对局结束。原稿的 throttle 选项已删除：Hysteria2 没有 per-user 限速路径（spec 组装明确把 hy2 排除在 `UserLimits` 之外），把影子身份写进 `UserLimits` 不会产生任何限速效果；日后确实需要限速续用时，先单独设计 hy2 用户级限速机制再加回来。
- 到期：`GameExpireAt` 到期与超量同路摘除（同样是拒绝新认证、存量连接自然结束）；账号本身到期 / 停用时游戏身份随主账号门一并摘除。

### D6 计时模式计量：双通道会话采集、可靠上报、分钟取整、双边封顶

计时模式卖的是「连接着的时长」，数据源是连接本身，不是字节。设计要点：

**会话的定义与观察（Agent 侧，双通道）**

- 一个**会话** = 某影子身份在某节点上的一次连续连接区间（从首个连接建立到连接数归零）。**会话簿记归属 Agent 一层**：连接数统计与会话累计都收在 Agent，不分散到 hysteria 适配器与 Agent 两个层次里各算一半。
- 采集走**双通道**（评审后改定：只靠 20 秒采样会漏记短会话，不接受）：
- **认证回调记连接建立事件（开会话的权威信号）**：hysteria 适配器的认证回调（`noteClient`，`internal/core/hysteria/online.go`）能看到每次连接的建立时刻，Agent 以它开会话、定会话起点。一个连接在两次采样之间建立又断开，靠这条事件兜底，**短会话不会漏记**。
- **`/online` 连接数只做周期校准**：现有 20 秒轮询（`agent.go:793`）拿到的每身份连接数用于校准会话的当前连接数与存活状态、发现连接归零（关会话），不作为开会话的唯一依据。注意现状：`OnlineIPs()` 的返回值只有 IP 列表、连接数在适配器内部就被丢弃了——proto 需新增连接数上报字段（在线上报的 `UserOnline` 增加 `connections`），这不是现成能力，排在批 4。
- **多连接加权**：同一身份在同一节点同时有 N 个连接（多设备共用一个身份时），会话秒数按连接数加权累计（连接数 2 的一分钟扣 2 分钟）——这就是「多设备并行累加」的落点。近似性写明：hy2 客户端通常单连接，连接数近似设备数；加权倍率封顶为套餐 `GameDevices`（为 0 时封顶取账号 `DeviceLimit`，再为 0 则封顶 4），防止单机多开连接把额度刷穿或误扣。跨节点的并行天然并行累加（各节点独立会话、面板求和）。
- **会话结案规则（三情形写死）**：
- 正常断开：校准发现连接数归零 → 关会话（`CloseReason=disconnect`），按会话总秒数向上取整记账。
- Agent 重启：簿记是内存态，重启后进行中的连接以新 `SessionID` 开新会话；旧会话不续接，由面板按 `agent_lost` 结案，重启前已生成但未送达的增量靠上报通道的持久队列补传（见下）。
- 面板侧结案：上报中断超过两个上报周期仍无新消息，面板把会话按「最后心跳 + 一个上报周期」结案关闭（`CloseReason=agent_lost`），尾巴最多多算一个周期（≤ 20 秒量级，在分钟取整下通常被吸收）。

**上报（搭 TrafficBatch 可靠通道）**

- 会话增量是计费数据，**必须搭载现有 TrafficBatch 通道，不走普通单向消息**：`GameSessionDelta{Identity, NodeID, SessionID, Seconds, Conns, Closed, CollectedAt, Seq}` 与流量增量共用同一 `BatchId / Epoch / Seq` 序列、进 Agent 本地磁盘持久队列、面板按批次幂等去重——断连补传与重复投递都不会漏扣或重扣。簿记本身仍是内存态，但增量一旦生成即进持久队列，不因 Agent 重启而丢失（未生成增量的尾巴按上面的 agent_lost 口径封顶）。proto 加字段向后兼容：旧面板忽略新字段、旧 Agent 不发新字段，计时用户靠能力位门控不会落到旧 Agent 上（见下）。
- `Seconds` 是该会话**距上次成功上报的累计增量**（Agent 单调时钟量出），不是墙钟差，节点时钟漂移不影响计费。每条增量带 `CollectedAt`（Agent 采集时刻）与**会话内递增序列** `Seq`：面板按序列只认单调递增的累计，迟到的旧增量直接丢弃，乱序与延迟补传都有确定处理（封顶计算也改用 CollectedAt，见下）。

**面板累计与取整**

- 面板 fold 会话增量：按会话表唯一键 `(node_id, session_id)` 累计 `reported_sec`，并折算进用户 `game_time_used_sec`；**跨节点累计 `GameTimeUsedSec` 必须在事务内完成或用原子自增更新**，避免多个节点同时上报时额度判断竞态。**计费粒度 1 分钟、按会话向上取整**：会话关闭时把该会话总秒数向上取整到整分钟记账；会话进行中，额度判定用「已关闭会话的取整分钟 + 当前会话已上报秒数向上取整到分钟」的预估值，宁可让用户在最后不足一分钟时提前被拦，也不允许明显超用。
- **双边封顶（防多扣也防少扣过头）**：
- 面板对每个会话维护墙钟跨度，**改用增量内的 `CollectedAt` 计算**（首次增量的 CollectedAt → 最后增量的 CollectedAt），不用消息到达时间：Agent 本地队列缓冲一段时间后集中补传是合法情形，按到达时间算跨度会把合法增量过度封顶。可计费秒数取 `min(Agent 上报累计, CollectedAt 跨度 + 一个上报周期)`：Agent 若报出超过该跨度的秒数，多出的部分不认——**异常只会少扣、不会多扣**，这是写死的口径，客服争议时以此为准。
- 反过来 Agent 漏报只会让用户少扣，量级被「增量进持久队列 + agent_lost 结案口径」封顶，运营侧接受这个误差（与流量计量的分钟级摘除误差同性质）。

**时长耗尽的处置（方案 A：拒绝新认证，存量连接自然结束）**

- 剩余时长 ≤ 0 时，面板在事务内写 `GameExhaustedAt` 并摘除影子身份：**新连接被拒绝认证**；**已建立的连接不被强制断开、自然结束**（一般即当前对局打完），不承诺硬性断开时间。原稿的「进行中会话宽限 30 分钟、超限后强制断开」口径已经取消——hysteria 没有 per-user 强制断开已建立连接的能力（`RemoveUsers` 只改认证表），那个承诺兑现不了，不写进产品口径。存量连接自然结束期间继续产生的少量时长照常累计（摘除时效内的尾巴，是否追扣见 §10 Q5，默认不追扣）。
- 恢复（充值 / 续期 / 周期重置）后清 `GameExhaustedAt`、自动恢复下发。spec 构建不需为耗尽处置读会话状态：判定只看 `GameTimeUsedSec` 与 `GameExhaustedAt`，与流量模式的 capped 判定同构，没有计时模式独有的 spec 耦合。

**与现有体系的结合点**

- 承载：不需要新令牌、新订阅类型。计时会话就是影子身份在游戏入站上的连接，归属靠身份后缀，配置靠既有 `GameToken` 配置——用户侧无感知差异，portal 只多一个「剩余时长」展示。
- 需要新表：会话表（§5 草案，唯一键 `(node_id, session_id)`）。需要新能力位：`game-time-v1`——会话簿记与上报是 Agent 新行为，旧 Agent 不会上报会话，面板若把计时用户下发给旧 Agent 节点将**完全无法计时**（等于免费无限用）。门控纪律（评审后改定）：能力位**随批 4 计量实现才登记**进 `agent_features.go` 注册表，并在 Agent `featureSet()` 中加显式门控——注册表默认全广告，只登记不门控会让未实现计量的构建虚假宣称支持计时；面板侧 **fail-closed**，未确认节点广告该能力绝不下发计时用户，不依赖「运营暂时不开卖计时套餐」保账务。流量模式无此问题、不设门控。这是两个模式在能力协商上唯一的不对称，节点页与套餐页都要把这条限制显示出来。

### D7 客户端配置：独立令牌、独立渲染模式、规则集驱动分流

- 入口：`GET /sub/game/:token`（`token` = `User.GameToken`），`?format=singbox` 为首版唯一格式。无权益 / 已封顶或耗尽 / 已到期时返回与普通订阅同风格的「原因节点」占位配置（仿 `subscription.go` 的 `reasonNode`），让客户端导入后能看到原因而不是静默空白。
- 渲染：`internal/sub` 新增 game 渲染模式，骨架复用 `DefaultSingboxTemplate` 的 TUN inbound 与 DNS 结构，差异只有三处：出站只有用户可达的游戏节点（按 D3 的覆盖与能力条件过滤，hy2 outbound 由 `SingboxOutbound` 现成转换）+ 一个 selector + direct；route 规则由所覆盖游戏的目录规则拼接（`process_name`、`domain_suffix`、`ip_cidr` → selector），`final = "direct"`；DNS 规则里游戏域名走经节点的 remote 解析（避免本地污染解析把游戏送错 CDN），其余走 local。
- portal 分区提供：可达游戏节点列表（名称 / 地区 / 线路类型 / 最近延迟，延迟数据复用节点探测现状，没有就不显示不编造）、本周期游戏用量（按计费模式显示剩余流量或剩余时长，计时模式另显示进行中会话）、配置下载按钮 / 二维码 / 导入链接、「重置游戏令牌」按钮（二次确认，文案写明普通订阅不受影响、已导入的游戏配置会失效——重置同时递增 `GameCredentialVersion` 并下发新用户集，旧配置里的 hy2 密码随之失效，见 D3）。
- 设备数：拉取配置时走与订阅相同的 HWID 登记与校验路径（`subscription.go:124` 的 deviceOK），上限取 D4 的 `GameDevices` 口径。设备登记与普通订阅共用同一套设备记录（portal「设备」页可见），计数按 game 作用域单独算（实现批按现有设备表结构落字段或作用域标记）。

### D8 设备与在线的诚实边界（写进实现与文案，不许夸大）

- 设备数限制约束的是「**能拉取配置的不同设备数**」，不是同时在线数：HWID 由客户端自报、可复制可伪造；一份配置导出后拷到别的机器，面板看不见。
- 同时在线约束只能做到源 IP 粒度：spec 已有 `IPLimits` 机制（按身份统计源 IP 数并告警），可把 `GameDevices` 映射一份到影子身份的 IP 上限作为软约束；但同 NAT 下多设备共用一个出口 IP 会被算作一台，移动网络出口漂移又会把一台算成多台。计时模式的连接数加权（D6）是另一条近似口径，与 IP 口径都只是近似。**结论：设备数是防随手分享的运营约束，不是防共享的技术保证**，portal 与套餐文案都不许写「严格限制 N 台设备同时在线」。
- 计时口径是「**连接时长**」不是「游玩时长」：客户端连着加速节点挂机、忘关，照样计费。这是计时产品的通用口径，portal 在剩余时长旁要有一行明示，避免争议。
- 在线情况：管理端能看的只有内核回报的影子身份最近流量与源 IP（复用 `User.OnlineIPs / OnlineAt` 的同源数据，影子身份单独成行展示）与计时模式的会话表，不做游戏会话级的对局信息（内核没有这个粒度的数据）。

### D9 管理侧

- 节点页新增「游戏加速」卡（仿 `web/src/components/NodeUnlock.tsx` 的组织方式）：启用开关、线路类型、出口地区（只读展示 Node 的 Region）、游戏入站下拉（只列本节点 hy2 入站）、区服多选、节点级总开关、Agent 计时能力状态（不支持时明确标注该节点只能跑流量模式）；保存走新 API `GET/PUT /nodes/:id/game`（管理员鉴权，写审计）。
- 套餐编辑（`web/src/pages/Plans.tsx` 与用户编辑里的权益区）新增「游戏加速」字段组：计费模式二选一、对应额度（时长 / 流量）、设备数、区服多选（超量处置固定 stop、无字段；限速字段已随 hy2 不支持 per-user 限速移除，见 D4 / D5）；用户编辑里可直授（grant）与清零用量（流量清 `GameUsed`、时长清 `GameTimeUsedSec` 并关闭其残留会话记录，仿转发用量的重置路径）。
- 设置页新增游戏目录维护（自定义游戏的进程名 / 域名 / IP 段）与功能总开关 `game_accel_enabled`（默认关；关时 portal 分区隐藏、spec 不再下发任何游戏身份、配置入口返回未启用原因）。
- 统计：用户详情与用户列表展示游戏用量（按模式显示 `GameUsed / GameTraffic` 或 `GameTimeUsedSec / GameTimeLimitSec`，附近 7 天 `GameTrafficDay` 汇总与最近会话）；不新增独立统计页。

## 5. 数据模型汇总（只增不删）

| 变更 | 内容 |
|---|---|
| 新表 `node_games` | `NodeGame`：NodeID 主键、Enabled、LineType、InboundID、Services（JSON）、Disabled、UpdatedAt |
| 新表 `game_traffic_days` | `GameTrafficDay`：(UserID, Day, NodeID) 复合主键、Up、Down（流量模式的日统计与对账） |
| 新表 `game_sessions` | `GameSession`（计时模式会话账，字段草案见下）：(ID) 主键、**唯一键 `(node_id, session_id)`**、(UserID, State) 索引 |
| `groups` 加列 | `game_billing_mode / game_traffic / game_time_limit_sec / game_unlimited / game_devices / game_services`（内嵌 `GameEntitlement` 的套餐面，与 D4 字段表对齐；无 over_action / throttle / speed 列） |
| `users` 加列 | 同上权益副本 + `game_used / game_time_used_sec / game_capped / game_source / game_reset_day / game_expire_at / game_last_reset_at / game_token / game_credential_version / game_exhausted_at` |
| 新 Setting | `game_accel_enabled`（默认关）、`game_custom_services`（自定义游戏目录 JSON） |
| 新常量 | `internal/model` 游戏目录（键、显示名、进程名、域名、IP 段）；能力位 `game-time-v1`（**随批 4 登记**进 `agent_features.go` 并在 Agent `featureSet()` 显式门控，仅计时模式用） |

`GameSession` 字段草案（计时模式，批 4 落地时可微调，但语义不得少）：

| 字段 | 说明 |
|---|---|
| `ID` | 会话 id：Agent 生成（节点 id + Agent 侧自增 / 随机后缀），与 `NodeID` 组成唯一键 `(node_id, session_id)`，面板据此幂等累计、去重 |
| `UserID / NodeID / Identity` | 归属用户、节点、影子身份原文（对账用） |
| `StartedAt` | 面板首次见到该会话的时间（面板墙钟） |
| `LastSeenAt` | 最后一次收到该会话增量的时间；结案判定靠它 |
| `EndedAt` | 会话关闭时间，未关闭为空 |
| `ReportedSec` | Agent 累计上报秒数（原始值，未取整） |
| `BilledMin` | 已记账分钟数（关闭时按向上取整落定；进行中为预估） |
| `PeakConns` | 期间观测到的最大连接数（加权口径的审计依据） |
| `State` | `open` / `closed` |
| `CloseReason` | `disconnect`（连接归零）/ `agent_lost`（Agent 重启或上报中断结案）/ `admin`（管理员清零时长时强制关闭记录） |

不新增：NodeSpec 字段、内核配置字段、支付 / 订单表。Agent 上报 proto 新增会话增量字段（向后兼容，见 D6）。

## 6. 接口汇总

| 接口 | 说明 |
|---|---|
| `GET /sub/game/:token?format=singbox` | 游戏客户端配置（公开、令牌鉴权，同订阅入口的安全口径：no-store、原因节点占位） |
| portal `GET <portal>/game` | 用户中心游戏分区页（权益、用量 / 剩余时长、可达节点、配置获取） |
| portal `POST <portal>/game/reset-token` | 重置游戏令牌（仅本人会话） |
| 管理 `GET/PUT /nodes/:id/game` | 节点游戏标记读写 |
| 管理（现有接口扩字段） | 套餐保存 / 用户保存 / 用户用量重置：请求与响应体增加 game 权益字段，旧客户端不传即零值 = 无权益，向后兼容 |
| Agent 上报（内部） | TrafficBatch 新增游戏会话增量字段、在线上报 `UserOnline` 新增 `connections` 字段；面板 fold 新增 `#game` 流量分支与会话分支。不是对外 API，不进 router |

## 7. 客户端现实约束（必须写进用户指南与 portal 文案）

- Windows：需要以管理员权限运行支持 TUN 的 sing-box 客户端（GUI.for.SingBox 等）；`process_name` 规则只在 TUN 模式下生效，用普通代理模式导入这份配置，分流会退化为仅域名 / IP 段命中，进程维度失效——配置里两种规则都给，但文案要说清。
- sing-box 版本下限与现有订阅模板一致（≥ 1.11）；老客户端导入失败时引导升级，不为老版本做兼容渲染。
- macOS 客户端同样可用 TUN + 进程名（进程名是 macOS 的应用路径口径，目录里的 Windows 进程名不通用）：首版目录只维护 Windows 进程名，mac 列为已知限制。
- 游戏厂商政策：使用加速 / 异地出口登录在个别游戏的用户协议里处于灰色地带，且机房 IP 可能触发风控（异地登录验证、ping 值限制、直接封禁段）。portal 页面在下载配置处放一行运营提示，责任边界说清：面板提供工具，节点质量与账号风险由运营与用户各自承担。

## 8. 分批计划（每批一个 PR，测试全绿才提交）

### 批 1：数据模型 + 权益

- 内容：`NodeGame / GameTrafficDay` 两表（`GameSession` 表随批 4 落）、`GameEntitlement` 内嵌 Group/User（含计费模式字段）、User 游戏运行字段（含 `GameCredentialVersion` / `GameExhaustedAt`）与 `GameToken` 生成 / 重置、applyPlan 整组拷贝（含覆盖直授的审计）、**游戏权益独立重置判断**（不复用 applyPlan 按主账号状态的 reset 分支，见 D4）、管理员直授与清零、`game_accel_enabled` 总开关（只落设置与门控判断，不接 spec）。
- 涉及：`internal/store`（models.go、migrate）、`internal/panel/plans.go`、`api_users.go`、套餐 / 用户编辑 API 的字段透传。
- 测试要点：迁移在 SQLite / PG 双跑幂等；applyPlan 拷贝（两模式各一）、续期不清零、新周期清零、直授被套餐覆盖写审计，各一条用例；**主账号 active 但游戏额度已耗尽、续费同套餐后游戏额度恢复**（独立重置判断的回归用例）；重置 GameToken 与重置主凭据各一条：凭据版本 +1 且旧派生密码失效。

### 批 2：Agent / 配置生成（节点标记 + spec 下发 + 客户端渲染）

- 内容：`GET/PUT /nodes/:id/game` 与节点页游戏卡（最小可用版）、`BuildSpec` 游戏入站用户集分支与影子身份凭据派生（**本批只落流量模式**的 served 判定与共同门；计时模式本批不下发：`game-time-v1` 本批**不注册、不广告**，面板 fail-closed——未确认节点广告该能力的计时用户一律不下发，能力位登记与会话计量随批 4 落地）、游戏目录内置常量（PUBG 两区服）、`internal/sub` game 渲染模式与 `/sub/game/:token` 入口（含原因节点占位）。
- 涉及：`internal/panel/spec.go`、新增 `internal/panel/game.go`、`internal/model` 目录常量、`internal/sub`、`web/src/components` 节点卡。
- 测试要点：spec 快照（有权益下发 / 无权益不下发 / 到期不下发）；同一节点普通入站用户集与改造前逐字节一致（回归）；旧 Agent 收到含影子身份的 spec 正常收敛（影子身份对 Agent 是普通用户，e2e 用现有 spec 测试框架断言）；渲染快照断言规则集拼接与 `final=direct`。

### 批 3：用户中心页面

- 内容：portal「游戏加速」分区（权益与用量、可达节点列表、下载 / 二维码 / 导入链接、重置令牌；用量区按计费模式渲染，计量批未合入前显示 0 并注明）、分区显隐条件、用户指南文档（`docs/user-guide/game-acceleration.md`：客户端选择、导入步骤、§7 约束与风控提示、计时口径说明）。
- 涉及：`internal/panel/portal_game.go`（新）、`portal_pages.go` 导航、`internal/sub` portal 模板、router portal 路由组。
- 测试要点：无权益用户不见分区（或见只读说明态，按实现时定的一种断言到底）；重置令牌后旧令牌拉配置 404 / 原因占位；portal 会话隔离（只能看自己的）。

### 批 4：计时会话计量（计量线 A）

- 内容：Agent 会话簿记（归 Agent 一层：认证回调记开会话事件、`/online` 连接数周期校准、连接数加权、单调时钟累计）与上报 proto 新字段（`UserOnline` 增加 `connections`、会话增量搭 TrafficBatch 通道）、**`game-time-v1` 能力位在本批登记进注册表并在 `featureSet()` 加显式门控**（本批之前任何构建都不广告该能力）；面板 fold 会话分支、`GameSession` 表落地与结案规则（双边封顶按 CollectedAt 计算、agent_lost 结案、分钟取整）、耗尽处置方案 A（摘除身份拒绝新认证、存量连接自然结束、`GameExhaustedAt` 落库）、周期重置时长的挂接。
- 涉及：`internal/agent`、`internal/core/hysteria/online.go` 旁的事件接入、`internal/panel/traffic.go`、`internal/store` 会话表、`internal/model/agent_features.go`。
- 测试要点：会话全生命周期单测（开 / 关 / 加权 / 取整各一）；**短会话不漏记**——采样间隔内建立并断开的连接靠认证事件成会话并记账；封顶用例——Agent 报出超 CollectedAt 跨度的秒数只按封顶认账、队列延迟补传的合法增量不被误封顶、上报中断后会话按 agent_lost 结案且尾巴 ≤ 一个周期；会话增量经 TrafficBatch 重复投递不重扣（幂等）；Agent 重启后新 SessionID 不与旧会话串账；耗尽后新连接被拒（spec 不下发）、已建立连接不被强制断开（方案 A 语义断言）；未广告 `game-time-v1` 的节点不下发计时用户（fail-closed）。

### 批 5：流量计量（计量线 B）

- 内容：fold 的 `#game` 流量分支、`game_used` 累加与 `GameTrafficDay` upsert、capped 判定与通知事件、超量处置**只有 stop 一路**（摘除身份、拒绝新认证、存量连接自然结束，首版不支持限速续用，见 D5）、周期重置挂接 D4 的独立重置判断、设备数校验接 HWID 路径。
- 涉及：`internal/panel/traffic.go`、`subscription.go` 的设备校验、spec 的游戏 served 判定。
- 测试要点：fold 单测——游戏增量不进 `used_up / used_down` 与 `TrafficHourly`、分享增量行为不变（防 `#` 后缀判断顺序写反）；PG 与 SQLite 双跑 upsert（表限定列名）；capped 后下一轮 spec 摘除影子身份且新连接被拒（stop）、`GameExhaustedAt` 已落库；重置后 capped 与耗尽时间戳清除并恢复下发。

### 批 6：后台管理补齐

- 内容：套餐编辑页游戏字段组（计费模式切换时只显示对应额度字段）、用户编辑游戏直授区、设置页自定义游戏目录维护（全表替换 + 校验 + 生效说明）、用户列表 / 详情的游戏用量展示（双口径）、节点页游戏卡完整版（区服多选与目录联动、计时能力标注）。
- 涉及：`web/src/pages/Plans.tsx`、`web/src/pages/users`、`web/src/pages/settings`、设置保存 API。
- 测试要点：目录保存校验（非法进程名 / 域名 / CIDR 拒绝且不落库）；live 测试脚本补游戏分区与节点卡的关键路径（按现有 live 测试口径，脚本改动不触发发版的规则照旧）。

批次依赖：1 → 2 为主干；3 在 2 后可先行；4 与 5 是两条独立计量线，互不依赖、可并行推进与分别合并（4 需要 Agent 改动与 proto 变更，5 纯面板侧）；6 收尾。任一批未合不阻塞普通订阅与解锁功能。**运营口径：在批 5 合入前不要开卖流量套餐、批 4 合入前不要开卖计时套餐**——下发与配置先行只是为了让计量批有真实流量可验。

## 9. 风险与不做清单

**风险（设计已计入或明确转运营层）**

- **机房出口 IP 被游戏风控**：PUBG 等对数据中心 IP 段、异地登录有风控与 ping 限制，轻则验证、重则封号。这是节点选型问题（住宅 / 原生 IP 出口更稳但贵），面板层面只能在 portal 与指南里提示，不能承诺。运营若主打某游戏，应先小规模实测目标区服再卖套餐。
- **hy2 / UDP 在部分机房被清洗断流**：社区已知部分落地机房对 UDP 回程做清洗，表现为游戏里周期性卡顿 / 断线；与本功能无关但会算在「加速不好用」头上。运营提示：优先选 UDP 友好的机房，IX 中转链路可考虑中转段走 IPv6（社区验证过的缓解手段）。
- **规则集时效**：游戏更新会换进程名、换服务器段、加新域名，目录过期 = 分流漏流量（走直连，表现为「没加速」）或误分流。目录维护是持续运营成本，D2 的后台可维护就是为此；内置目录每次发版复核。
- **游戏与普通流量共用节点时的相互影响**：游戏对延迟抖动敏感，同节点普通代理大流量会挤占带宽与 CPU。建议运营把游戏节点独立部署或在节点层限速隔离；`LineType` 与节点标记只是信息，面板不做 QoS 保证。
- **凭据派生与主凭据耦合**：重置主凭据会同时废掉游戏配置（D3），用户可能困惑；portal 文案与重置确认框必须写明。
- **额度摘除的时效误差**：流量超量与时长耗尽的摘除都依赖 spec 轮次（分钟级），且摘除只拒绝新认证、存量连接自然结束期间还会继续产生少量用量，不是字节 / 秒级硬切断；这部分尾巴是方案 A 的预期内误差（默认不追扣，见 §10 Q5），与普通流量的现状一致。
- **计时计费的口径争议**：连接即计费（含挂机）、连接数加权近似设备数、双边封顶偏向少扣——这三条是 D6 写死的口径，争议时以会话表（`ReportedSec / PeakConns / CloseReason`）为对账依据；运营开卖计时套餐前应在套餐说明里同步这三条，不要等用户投诉再解释。

**不做清单（首版明确不做，防范围蔓延）**

- 自研 Windows / macOS / 移动客户端；一键测速选优、多节点负载均衡、断线自动切换。
- 手游 / 主机加速；按游戏拆分计量与计价；同一用户计时 + 流量双模式并存；游戏专属流量包（ExtraTraffic 的游戏版）——先看首版用量再议。
- 游戏端口跳跃、TUIC 第二协议；独立于 TrafficBatch 队列之外的会话簿记落盘（增量可靠性由 TrafficBatch 的持久队列承担，见 D6）。
- 服务端按游戏识别流量（DPI / 目的地画像已有 p2p-shape 那条线，游戏计量不借它）。

## 10. 决策（已拍板）

> 本节已按 2026-12-12 修订更新：原 Q4「计时宽限时长」随耗尽语义改方案 A（D6）一并取消——不存在宽限期，不再需要拍板；修订来源为外部评审意见经逐条对照代码核验后采纳（见文首修订说明）。
>
> 2026-12-12 用户对剩余三项全部拍板（Q1 / Q2 / Q5），结论记在各条下；批 6 落字，代码与结论一致，不再有待定项。

- **Q1 许可证门控**：游戏加速是否设为 Pro 功能？推荐**不门控**：它复用的绝大部分是社区版已有能力（hy2 内核、套餐、portal），且是拉新卖点；若要给 Pro 留差异化，可只把「不限量档（GameUnlimited）」或「自定义游戏目录」设为 Pro。**结论（2026-12-12）：不门控**——游戏加速不设 Pro 门控，代码中不加任何 license 判断（批 1 起即按此实现，总开关 `game_accel_enabled` 是唯一的启停口径）。
- **Q2 独享线路的圈定方式**：推荐用套餐 `Level` + 节点 `Level`（现成机制），不新增「独享分组」概念；节点是否真独享靠运营不把它绑给其他套餐，系统不强制。**结论（2026-12-12）：按推荐口径**——套餐 Level + 节点 Level 现成机制圈定，不新增概念、系统不强制，UI 只做呈现（套餐编辑页游戏字段组旁已注明此口径）。
- **Q3 首版游戏清单**：推荐只内置 PUBG 两区服（`pubg-krjp / pubg-as`）+ 自定义目录能力，其余游戏由运营按需自维护，避免目录铺大摊子没人复核。
- **Q4（原宽限时长）已取消**：耗尽语义改方案 A 后没有宽限期，本项作废，不再拍板。
- **Q5 耗尽尾巴是否追扣**：方案 A 下，存量连接自然结束期间与 spec 摘除时效内产生的少量超额流量 / 超时时长（耗尽尾巴），推荐续费 / 新周期时直接清零不追扣（金额小、追扣的客服成本更高），流量与计时两模式同口径。若拍板追扣，批 4 / 批 5 的重置逻辑要加抵扣分支。**结论（2026-12-12）：不追扣**——批 4 / 批 5 已按不追扣实现（周期重置直接清零），重置逻辑不加抵扣分支。

## 11. 协议扩展（2026-12-16，用户要求放开 Hysteria2 单一协议）

首版只承载 Hysteria2 是刻意收窄（§9 不做清单）。2026-12-16 用户明确要求放开，本节是逐协议审计结论与扩展口径；与 §9 冲突处以本节为准。

### 11.1 审计方法与判据

每个入站协议按三条判据过：①**能否承载 UDP 游戏流量**（原生 UDP / QUIC 优先；仅能 UDP-over-TCP 的不算合格——TCP 队头阻塞与抖动不符合游戏加速定位）；②**影子身份能否复用**（服务内核须按用户渲染独立凭据，`<user>#game` 整表替换用户集后认证与逐用户计量都成立）；③**客户端 outbound 是否成立**（sing-box 客户端能渲染对应 outbound、TUN 分流规则与协议无关——已核实 `RenderGameSingbox` 走通用渲染，规则只按进程 / 域名 / IP 段命中 selector，不引用协议）。

计量分两条独立判断：**流量模式**靠内核逐用户字节统计 + 身份后缀 fold，与协议无关，凡判据②成立即成立；**计时模式**靠 `GameSessionSource` 的认证事件源，目前只有 hysteria 内核实现（auth 回调 + /online 校准），其余内核没有等价事件源——计时可用性单独成集，不随流量集自动扩大。

### 11.2 逐协议结论

| 协议 | UDP 承载 | 影子凭据 | 客户端 outbound | 结论 |
|---|---|---|---|---|
| Hysteria2 | QUIC 原生 | password 逐用户 ✓ | ✓ | 已支持（流量 + 计时） |
| TUIC | QUIC 原生 | uuid + password 逐用户 ✓（计量按 name=`<user>#game`） | ✓ | **纳入（批 1，仅流量模式）**：sing-box 无认证事件源，计时保持 fail-closed |
| Shadowsocks（2022） | 原生 UDP | 逐用户密钥 ✓（sing-box 多用户强制 2022 cipher，面板已强制） | ✓ | **纳入（批 2，仅流量模式）**：用户密钥本由 SSSeed 派生、只随主凭据轮换——游戏影子改带独立派生种子 `gameSSSeed`（与 gameCredential 同版本派生，分享影子的 CredSSSeed 是先例），游戏凭据轮换即轮换 SS 密钥，「重置即废旧配置」口径与 Hy2 / TUIC 一致；角色校验拒绝非 2022 加密的 SS 入站 |
| SOCKS5 | UDP associate ✓ | username / password ✓ | ✓ | 技术可行但**不纳入**：无加密，凭据与游戏流量明文过公网；且通用代理入口的威胁模型与游戏专线不同。运营确有需求时另议 |
| VLESS / VMess / Trojan | sing-box 客户端无 QUIC / KCP 传输，实际为 TCP 承载、UDP 经 TCP 隧道 | ✓ | ✓ | 不纳入：UDP-over-TCP 的延迟抖动不满足游戏定位 |
| AnyTLS | TCP 流承载 UDP（同上） | ✓ | ✓ | 不纳入（同上） |
| Snell | sing-box 侧 UDP 支持未经真实内核核实；另有 dedicated 单用户模式与「整表替换用户集」结构冲突 | userkey ✓（非 dedicated 时） | ✓ | 暂不纳入：先单独核实 sing-box snell 的 UDP 与多用户行为再议 |
| ShadowTLS | 伪装层，实际承载靠 detour 的内层协议 | — | 组合 outbound | 不纳入：不是独立承载协议，用内层协议（如 SS）即可 |
| Naive | 无 UDP（HTTP/2 over TCP） | ✓ | ✓ | 不可行 |
| HTTP 代理 | 无 UDP | ✓ | ✓ | 不可行 |
| IKEv2 / L2TP / IPSec / OpenVPN | — | — | 无 sing-box TUN outbound 形态 | 不在范围：远程接入 VPN 是另一条产品线 |

### 11.3 实现口径

- 协议集合收在 `model.GameProtocols`（流量承载）与 `model.GameSessionProtocols`（计时会话，当前仅 Hysteria2）一处定义；角色校验（PUT /nodes/:id/game）、spec 下发（`gameSpecUsers`）、门户可达性（`gameReachableNodes`）三处原硬卡 Hysteria2 的判断全部改查集合，加新协议只改集合 + 本节审计表。
- 计时用户的 fail-closed 从「节点级」细化为「节点 × 协议级」：节点上报 game-time-v1 且入站协议在会话集内才下发 / 出配置；TUIC 入站对计时用户在两侧都不可见，与 D6 口径一致（宁可不出配置，不出不可计量的配置）。
- 节点标记、权益、计时 / 流量两类套餐、超量停服、设备数、目录覆盖等既有口径全部不变；TUIC 影子身份沿用用户 UUID + 派生游戏凭据作 password，客户端与服务端两侧一致。
- 分批：批 1 = TUIC（集合化 + 三处改判 + 计时协议门 + 前端入站筛选与文案 + 本节审计）；批 2 = Shadowsocks 2022（集合加一行 + 角色校验 2022 门 + 游戏影子独立 SS 种子，见 11.2 表）。每批端到端测试须覆盖：影子身份真下发到对应内核配置、门户 sing-box 配置含该协议 outbound 且过 `sing-box check`。
