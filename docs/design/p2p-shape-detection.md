# BT/P2P 流量形态检测（滥用检测 E 项）

> 状态：已实现（草案 2026-12-05，#510）。三批均已合并：批 1（全链路 + mihomo）#511，批 2（sing-box 近似归属）与批 3（xray access log）#512；D1–D5 按 §10 推荐值落地，实现与本稿的出入见 §11。运维侧用法见[滥用与 P2P 形态检测](../operations/abuse-detection.md)。本设计是滥用检测（#507）的 E 项单独立项：#507 的六项检测全部建立在「源侧」数据上（用户从哪些 IP 来、拉了多少流量），E 是唯一需要「目标侧」数据的检测——用户把流量发去多少个不同的地方。前置阅读：[abuse.go](../../internal/panel/abuse.go)（检测骨架）、[agent.proto](../../api/proto/polaris/v1/agent.proto)（上报协议）。
>
> 一句话方案：**目标侧数据不出节点——Agent 在节点本地按（用户，小时）把连接聚合成三个计数（不同目标 IP 数、连接数、UDP 连接数），面板只存聚合计数、永不存目标明细；数据源分核落地，mihomo 用现成的连接 API 先行，xray 走 access log 尾读后行，sing-box 的近似归属与 hysteria 的不支持各自单独交代。检测挂进既有 checkAbuse 小时任务，只通知不处置，阈值默认关。**

## 1. 背景与定位

BT/P2P 是代理服务的经典滥用形态：版权投诉、机房警告、端口扫描式连接风暴都与它相关。但它的判别特征不在流量大小（大流量可以是合法下载），而在**连接形态**：一个 BT 客户端在一小时内会与数百到数千个互不相关的对端建立连接，其中大量是 UDP（DHT、μTP）。源侧检测看不到这个形态：

- `ip_limit` / ip_churn / ip_multi_country 看的是用户自己的源 IP；
- traffic_spike 看的是字节数，BT 可以低速跑一天仍然满形态；
- 目标侧数据今天在面板上**完全不存在**：Agent 的 `TrafficBatch` 只有 `UserTraffic{user_id, up, down}`，`OnlineIPs` 只有源 IP。

E 的产出与 #507 其余检测同级：一条带证据数字的管理员通知（notify + webhook），不自动封禁、不自动限速。是否处置由管理员看证据后决定。

## 2. 目标与非目标

### 目标

- 面板能对「单用户持续呈现 P2P 连接形态」给出告警，证据包含峰值小时的不同目标 IP 数、连接数、UDP 占比。
- 数据采集对节点的性能与磁盘影响有明确上限，忙节点可预期；不支持的内核静默无数据，不报错、不影响现有流量上报。
- 与 #507 骨架完全同构：小时聚合表 + `checkAbuse` 内一个 `checkXxx` + `abuseSetting` 阈值（0 = 关）+ `alertOnce` 去重 + 统计页「滥用检测」卡加字段。管理员的心智模型零新增。

### 非目标

- 不识别具体协议（不做 DPI、不判「这就是 BitTorrent」）：告警文案只说「流量形态疑似 P2P」，定性留给人。
- 不存、不上报任何目标明细（目标 IP、域名、SNI 一律不出节点，见 §7 红线）。
- 不做实时检测：小时级聚合 + 小时级扫描，与形态本身的时间尺度匹配。
- 不覆盖中转/forwarder 类内核（gost、forwarder）的「入站」：其目标由配置决定、非用户自选，形态无意义。用户自选目标只发生在代理入站上。

## 3. 现状与复用点

- **检测骨架现成**：`checkAbuse`（abuse.go，每小时 cron `0 47 * * * *`，server.go:553）已串起 checkIPChurn / checkMultiCountry / checkSubLeak / checkMultiAccount 与两张记录表的 7 天清理；新检测只需加一个 `checkP2PShape` 调用与一张表的清理。阈值读 `abuseSetting`（seed.go 默认 + api_misc.go 白名单 + Stats.tsx 滥用卡，三处加键的模式与 #507 五键完全一致）。通知走 `s.notify(Event{Kind: ...})`，新 kind 在 webhook.go 的 `kindTypes` 与 `EventTypes` 各登记一行（`p2p_shape` → `user.p2p_shape`），notify.go 的 Kind 注释补一词。
- **小时聚合表范式现成**：`store.SubFetchStat`（models.go:1533）是（user, hour, ip, ua）复合主键 + count 累加、面板侧 `OnConflict` 写、7 天滚动删除。E 的表同构（§6）。
- **上报协议有兼容先例**：`AgentMessage` 是 oneof（Heartbeat / ApplyResult / CommandResult / OnlineIPs / Progress），proto 文件头部注释已确立「新字段老面板忽略、老 Agent 留空面板容忍」的演进纪律（Progress 的注释原文：*Older panels ignore it*）。proto 改动后 `make buf generate` 重新生成 `api/gen` 并随代码提交。
- **Agent 聚合有节流先例**：面板侧 recordSubFetch 用进程内 map 把写库节流到每组合每分钟一次；Agent 侧 OnlineIPs 每 20 秒一发（agent.go:787 的 ticker）。E 的聚合放在 Agent 本地内存、每小时成桶发送，未满桶数据进程重启即丢——与 fetchAt/sightAt 的进程内状态同级，可接受（§5）。
- **内核连接数据的现状差异极大**，这是本设计的主要工作量所在，§4 逐核交代。

## 4. 数据源选型（逐核）

要聚合的三元组是（用户，目标 IP，网络类型）。四个代理内核拿到这三元组的路径完全不同：

| 内核 | 数据源 | 用户归属 | 目标 | 额外成本 | 结论 |
|---|---|---|---|---|---|
| mihomo | Clash 兼容 API `GET /connections`（适配器已在轮询） | `metadata.inboundUser` ✓ | `destinationIP` / `host`、`network` ✓ | 近零：复用既有采样 | **批 1 先行** |
| sing-box（with_v2ray_api 构建） | v2ray_api StatsService | ✓（仅计数） | ✗ 无连接级数据 | — | 不支持 |
| sing-box（官方构建） | Clash API `/connections`（clashapi.go 已在用） | ✗ 连接不带用户（clashapi.go 注释明言 *The API names no user*） | ✓ | 低 | 仅源 IP 近似归属，见 D5 |
| xray | stats API | ✓（仅计数） | ✗ | — | 不支持 |
| xray | access log 文件尾读 | ✓ 日志行带 email | ✓ 行含目标 | **高**：落盘 IO + 解析，见 §4.2 | **批 3，按节点开关** |
| hysteria | 官方 API | ✓（仅流量计数） | ✗ 无连接级接口 | — | **不支持**（明确声明） |
| conntrack（内核无关） | `/proc/net/nf_conntrack` / netlink | ✗ 只有源 IP:端口 | ✓ | 中 | **否决**，见 §4.3 |

### 4.1 mihomo：现成且完整

mihomo 适配器的流量计量本来就在周期性拉 `/connections` 做差分（meter.go 的 sampleTraffic），OnlineIPs 也从同一快照取源 IP。快照的 `connection` 结构今天只解码了 inboundUser / inboundName / sourceIP 三个字段，目标侧字段（destinationIP、host、network、destinationPort）API 本来就返回、只是没人解码。批 1 只需扩结构 + 在采样时顺手喂给形态聚合器，**不新增任何轮询**。唯一口径问题：`/connections` 只列当前活跃连接，两次采样之间开完即关的短连接会漏计——BT 的连接多为长命或反复重连，漏计使计数成为**下限**；告警文案与阈值都按下限理解（§8 的阈值建议已含此折扣）。

### 4.2 xray：只有 access log 一条路，且贵

xray 的 stats API 只有计数器，没有连接概念。要拿到（用户，目标）只能开 access log：当前 xray 渲染配置是 `loglevel: warning` 且未配 access 路径（xray.go:132），开启意味着改渲染配置（加 `access` 文件路径）、Agent 尾读文件并增量解析、处理轮转。成本的大头不是解析（每行一次正则/切分，忙节点每秒数百行量级可控），而是**落盘本身**：BT 场景恰恰是连接数最爆炸的场景，access log 在忙节点可达每天数 GB，必须配轮转上限或 tmpfs，且日志里躺着全体用户的目标明细（§7 的隐私面也随之放大——明细不出节点，但落盘即留痕）。因此 xray 数据源定为：**按节点开关、默认关**（D4），管理员对重点节点单独开启并自担磁盘策略；不开的 xray 节点在 E 上无数据、检测自动跳过该节点的用户时段。

### 4.3 conntrack：否决

conntrack 能看到全部已建立连接的（源，目标，协议），但它不知道「用户」——源只是客户端 IP，与 OnlineIPs 的源 IP 做关联在 NAT、多用户同出口、IPv6 隐私地址下都不可靠，且与内核 API 数据重复。花复杂度买一份更不可靠的同类数据，不值。明确否决，不留降级路径。

### 4.4 sing-box 近似归属（D5，可砍）

官方构建的 Clash API 连接带源 IP 与目标、但不带用户。近似归属规则：某源 IP 在采样时刻恰好只对应一个在线用户（按该节点 OnlineIPs 快照）时，该连接计入此用户；对应零个或多个用户时丢弃。BT 用户往往独占其源 IP，此法对「抓典型」够用，但覆盖率与可信度都低于 mihomo 的原生归属。批 2 是否做、告警文案是否要区分「近似归属」证据，留 D5 拍板；砍掉它不影响批 1、批 3 的任何结构。

## 5. Agent 聚合与上报协议

### 5.1 聚合口径（Agent 本地）

聚合器按（用户，UTC 小时）维护一个桶，采样路径（§4 各数据源）每观察到一条连接喂一次：

- `dst_ip` 加入去重集合——集合存目标 IP 的 64 位哈希，**封顶 4096 个**；超限后停止加入并置 `saturated=true`（此后 distinct 数为下限，文案明示「≥」）。
- `connections` 计数：同一连接 ID 只计一次（mihomo 连接带 ID；采样差分时以「新出现的 ID」计新连接，与 clashTraffic 的差分范式一致）。
- `udp_connections`：`network == udp` 的新连接计数（含 QUIC 类承载，按内核给出的 network 字段原样计）。

内存上限可控：每用户每小时集合 ≤ 4096 × 8B ≈ 32KB 加计数器；节点用户数千级时总量在十 MB 级。桶在整点后第一次采样时封桶发送并释放；Agent 重启丢未封桶（当前小时）数据，检测端按缺失处理（§6 的持续性判定天然容忍个别小时缺失）。

### 5.2 协议变更（agent.proto）

`AgentMessage` oneof 新增分支，老面板自动忽略、老 Agent 永不发送：

```proto
message AgentMessage {
  oneof msg {
    ...
    DestStats dest_stats = 6;
  }
}

// DestStats is one node's per-user destination-shape aggregates for one
// finished UTC hour. Counts only: raw destinations never leave the node.
// Absent from older agents; panels without the table ignore it.
message DestStats {
  int64 hour_start = 1; // unix seconds, UTC hour boundary
  repeated UserDestStat users = 2;
}

message UserDestStat {
  string user_id = 1;
  int64 distinct_dst_ips = 2; // lower bound when dst_saturated
  int64 connections = 3;
  int64 udp_connections = 4;
  bool dst_saturated = 5;
  bool approx = 6;            // 批 2 实现时新增：sing-box 近似归属的桶
}
```

发送通道复用 Connect 双向流（与 OnlineIPs 同路），不走 ReportTraffic：后者是带 epoch/seq 幂等语义的持久队列，为字节计数设计；形态桶是小时级低频数据，丢一桶无伤大局，不值当占用队列与重放语义。

能力可见性：`CoreState` 加 `bool dest_stats = 11`（该内核在本节点是否在产形态数据），面板据此在节点详情与滥用卡显示覆盖情况（实现：随心跳落库为 `Core.DestStats`，节点详情内核卡片显示「目标统计」标记；滥用卡的全局覆盖汇总未做，见 §11）——管理员开着阈值却没有任何节点在产数据时，要能一眼看出是「没人触发」还是「没有数据」。老 Agent 不置位即视为不支持。

## 6. 面板存储与检测

### 6.1 存储

新表 `store.UserDestStat`，照 SubFetchStat 范式（注册进 `store.AllModels()`）：

| 列 | 类型 | 说明 |
|---|---|---|
| user_id | string(32)，复合主键 | |
| hour | time，复合主键 | UTC 整点 |
| node_id | string(32)，复合主键 | 形态产生于哪台节点（定位与覆盖统计都要） |
| dst_ips | int | 该小时不同目标 IP 数（saturated 时为下限） |
| connections | int | 该小时新连接数 |
| udp_connections | int | 其中 UDP 数 |
| saturated | bool | 去重集合是否溢出 |

写入：面板收到 `DestStats` 后按（user, hour, node）`OnConflict` **覆盖**（Agent 封桶后只发一次，覆盖语义下重连重发同值无害；不用 SubFetchStat 的累加，是因为 Agent 发的是桶全量而非增量）。保留 7 天，`checkAbuse` 尾部与另两张表一并清理。

### 6.2 检测规则

`checkP2PShape(now, userNames)` 挂入 `checkAbuse`，双阈值（与 traffic_spike 的 factor+min 双键同风格）：

- `abuse_p2p_dst_1h`：单小时不同目标 IP 数阈值，默认 `0`（关）；
- `abuse_p2p_hours_24h`：近 24 小时内超上阈值的小时数，默认 `0`（关）；两键同时 > 0 才启用。

判定：按用户汇总近 24h 的 UserDestStat 行，数 `dst_ips > abuse_p2p_dst_1h` 的小时数 ≥ `abuse_p2p_hours_24h` 者告警。`alertOnce("p2p:"+userID, 12h)` 去重（本稿原写 24h，实现按 #507 的 ip_churn / sub_leak 口径改为 12h，见 §11）。通知 kind `p2p_shape`，文案带证据峰值：

> 🕸️ 用户 X 近 24 小时有 N 个小时呈现 P2P 式连接形态：峰值单小时连接了 A 个不同目标 IP、共 B 次连接（UDP 占 C%），疑似 BT/P2P 下载

实现细节：同一（用户，小时）来自多台节点时按不同小时计数、连接数跨节点合计；峰值桶 saturated 时 A 显示为「≥A」；任一达标行带 approx 时括号内追加「部分数据为 sing-box 近似归属」。

只通知，不动用户、不动订阅（与 #507 全系一致）。设置键同步进 seed.go 默认表、api_misc.go 白名单、Stats.tsx「滥用检测」卡两字段与 en 词条。

## 7. 隐私与数据红线

1. **原始目标永不出节点**：Agent 上报的只有三个计数与一个溢出标记；目标 IP、域名、端口在聚合后即弃。面板库中不存在可还原用户访问目标的数据。
2. xray access log 是唯一的例外留痕：日志文件在节点本地（含全体用户目标明细），这是 §4.2 把它做成默认关、按节点开的原因之一；开启时文档须提示管理员日志文件的敏感性与轮转/清理责任。
3. 告警文案只含聚合数字，不含任何目标信息；webhook 出站同理。

## 8. 误报分析与阈值建议

合法流量里形态最接近 BT 的几类，逐个看量级与区分点：

| 场景 | 单小时不同目标 IP | 连接数 | UDP 占比 | 与 BT 的区别 |
|---|---|---|---|---|
| 视频点播（YouTube/Netflix 等） | 10–60（CDN 边缘） | 低 | 低（TCP/443 为主，QUIC 场景 UDP 上升但目标仍少） | 目标少一到两个数量级 |
| 视频会议 / 语音 | <10（SFU 单点 + 少量对端） | 低 | 高 | 目标极少 |
| 在线游戏 | 10–100（大厅/对局/语音节点） | 中 | 中高 | 目标仍在百级内 |
| 系统/应用更新、云同步 | <50 | 低 | 低 | 突发型，不持续多小时 |
| 合法爬虫/数据采集 | 可达数百 | 高 | 低（TCP 为主） | 与 BT 最像的一类——靠持续性 + UDP 占比在文案里供人判断，不做自动区分 |
| **BT/P2P（典型）** | **500–5000+** | **千级** | **高（DHT/μTP）** | 三项同时拉满且持续数小时 |

结论：误报防线不靠单一数字，靠**量级 + 持续性**：建议起步阈值（实现中两键 seed 默认仍为 `0` = 关，以下数值是管理员开启时的建议填值） `abuse_p2p_dst_1h = 800`、`abuse_p2p_hours_24h = 3`（D3）——视频/游戏/会议全部落在门外，典型 BT 稳稳在门内；小规模 BT（做种少、慢速）会漏检，这是刻意取舍：E 的定位是抓「形态明显」的滥用，不是抓全。UDP 占比**不作硬条件**（纯 TCP 的 BT 存在），只进文案作证据（D3 一并拍板）。

## 9. 分批实施

三批均已完成：批 1 → #511，批 2 + 批 3 → #512（同一 PR 内分 commit，附带 §5.2 的覆盖落库与节点详情展示）。

- **批 1（全链路 + mihomo）✅ #511**：proto 新增 DestStats 与 CoreState.dest_stats（buf generate）；Agent 聚合器（桶、封顶集合、整点封桶发送）；mihomo 适配器扩 connection 结构并在 sampleTraffic 采样时喂聚合器、置位 dest_stats；面板新表 + 接收落库 + checkP2PShape + 设置键/白名单/统计页字段 + webhook/notify 登记。验收：mihomo 节点上用真实 BT 客户端跑一小时，告警按预期触发且数字量级对得上；xray/sing-box 节点无数据、面板无报错。
- **批 2（sing-box 近似归属）✅ #512**：Clash API 连接按源 IP 唯一归属喂同一聚合器，桶数据带低置信标记（协议加 `approx` 位或面板按节点内核推断），文案区分证据来源。实现选协议位方案；只对官方构建生效（with_v2ray_api 构建不轮询 Clash API、不产数据）。
- **批 3（xray access log）✅ #512**：渲染配置按节点开关加 access 路径与轮转约定；Agent 尾读解析（offset 持久化、防重复计）、喂聚合器；节点设置 UI 加开关与磁盘提示。验收含忙节点磁盘增量实测。实现：节点字段 `xrayAccessLog`（默认关），日志写在 xray 工作目录 `xray-access.log`，Agent 每 2 秒增量读取（单轮上限 4MB），文件超 512MB 自动截断，关闭开关即删除日志与 offset 文件。

每批独立 PR、测试通过才提交（聚合器与检测规则各配单测：封顶溢出、整点封桶、双阈值判定、覆盖写幂等）。

## 10. 决策点（已按推荐值落地）

- **D1 数据源分核策略**：推荐按 §4/§9 分核分批（mihomo 先行、xray 日志后行）。备选：等三核齐备再上线——不推荐，mihomo 的现成链路会被最贵的 xray 日志拖住。
- **D2 只存聚合计数、永不存目标明细**：推荐是（§7 红线 1）。若要保留少量样本目标供人工核验（如峰值小时 top 域名），需在本项明确推翻红线并单独定保留期——默认不做。
- **D3 阈值起步值与 UDP 条件**：推荐 800 / 3 小时起步、UDP 占比只作证据不作硬条件（§8）。
- **D4 xray access log 的开关粒度**：推荐按节点开关、默认关（§4.2）。备选：全局开关——忙节点磁盘风险不可控，不推荐。
- **D5 sing-box 近似归属做不做**：推荐批 2 再议、先不阻塞批 1；其证据可信度低于原生归属，若做，文案必须区分。

## 11. 实现结果与出入（#511、#512）

D1–D5 的实际取舍：

| # | 实际取舍 |
|---|---|
| D1 | 分核分批：mihomo 先行（#511），sing-box 与 xray 随后（#512） |
| D2 | 只存聚合计数：面板表 `user_dest_stats` 只有 dst_ips / connections / udp_connections / saturated / approx，无任何目标明细 |
| D3 | 双阈值 `abuse_p2p_dst_1h` / `abuse_p2p_hours_24h`，**seed 默认均为 `0`（关）**，两键都 > 0 才启用；800 / 3 只作建议填值；UDP 占比只进文案 |
| D4 | xray access log 按节点开关、默认关（节点编辑「Xray 访问日志」） |
| D5 | 做了批 2，告警文案区分近似归属 |

与本稿的出入：

1. **去重窗口 12h**：§6.2 写 24h，实现与 ip_churn / sub_leak 一致用 12h。
2. **approx 走协议位**：`UserDestStat.approx = 6`，精确到桶；面板按节点内核推断在一台节点多内核混跑时会误标，未采用。
3. **覆盖展示只做了节点详情**：`CoreState.dest_stats` 落库为 `Core.DestStats`，节点详情内核卡片显示「目标统计」标记；统计页滥用卡的全局覆盖汇总未做。
4. **sing-box 丢弃计数只在 Agent 本地**：被多用户共享或无主的连接计入适配器内计数，不进协议、不落库，面板不可见。
5. **xray 开关切换走 Reload**：尾读器每轮按当前已渲染 spec 自查开关，开启即接续、关闭即删日志与 offset 文件，不需要重启内核。
