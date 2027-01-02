# 传统 VPN 协议支持（IKEv2 / IPsec / L2TP）

> 状态：已批准（2026-12-14，用户「做吧」），§10 按建议口径执行。按 §8 分批实现。
>
> 2026-12-14 修订（场景定位）：**主要使用场景是专线机器**（用户拍板）——IPLC / IEPL 专线节点以 IKEv2 / L2TP 作为接入方式：用户连专线入口（多为裸 IP，或指向入口 IP 的域名，如 MKCloud 线的 jp 域名手动绑定入口 IP），流量经专线从海外落地出网。这正是专线产品的通行交付形态（系统原生客户端免装 App 连入口）。普通节点开启同一能力只是复用，不改变设计。受此影响的口径：证书补「自签 + IP SAN + 描述文件钉扎」一条（见 D4），入口 IP 变更列入风险（见 §9）。
>
> 一句话方案：**新增一个 strongSwan「内核」（实现现有 CoreAdapter 契约，CoreType = `strongswan`），节点上以入站形态提供 IKEv2（EAP 用户名/密码）与 L2TP/IPsec（PSK + PPP 账号）两种系统原生 VPN；用户凭面板派发的 VPN 凭据、用操作系统自带客户端免装 App 连接；用户下发、停服、计量全部沿用现有 spec / fold 体系，证书复用面板 ACME（专线裸 IP 时自签兜底）。**

## 1. 目标与非目标

### 目标

- **首要场景（专线节点）**：专线节点（IPLC / IEPL 入口 → 海外落地）以 IKEv2 / L2TP 作为用户接入方式，用户连入口地址、从落地出口出网；同一能力在普通节点上开启是复用，口径一致。
- 节点可开启 **IKEv2** 服务：iOS / macOS / Windows / Android 系统原生客户端直接连接，EAP-MSCHAPv2 用户名+密码认证，服务端证书走面板 ACME 签发的域名证书（公有 CA 链，系统直接信任）；专线入口只有裸 IP 时走自签 IP-SAN 证书 + 描述文件钉扎（见 D4）。
- 节点可开启 **L2TP/IPsec** 服务：IPsec 传输模式（PSK）+ xl2tpd + PPP，CHAP 用户名+密码认证，覆盖不支持 IKEv2 的老设备与部分路由器。
- 用户体系打通：有套餐权益的用户自动获得 VPN 资格；VPN 凭据（用户名/密码）独立于登录密码，用户中心可查看与重置；停用 / 过期 / 超量即摘除凭据并断开存量会话。
- 计量闭环：IKEv2 按 EAP 身份、L2TP 按 PPP 会话统计每用户流量，进面板账本（账本口径见 §10 Q1）；在线 IP / 在线会话可见。
- 客户端配置下发：用户中心新增「VPN」分区——服务器信息、账号、L2TP PSK 展示；iOS / macOS 提供一键 `.mobileconfig` 描述文件下载；Windows / Android 给系统设置参数。

### 非目标（首版刻意不做）

- 不做 OpenVPN / WireGuard 入站 / SSTP / SoftEther / PPTP：PPTP 已被证明不安全，明确不做；其余协议不在本稿范围（WireGuard 出站落地已有 WARP 路径，不在此列）。
- 不做站点到站点（site-to-site）IPsec 与企业网关对接：本稿只做远程接入（remote access），GRE / IPIP 等组网隧道不做。
- 不做 EAP-TLS 证书认证：首版只做 EAP-MSCHAPv2（IKEv2）与 CHAP（L2TP）；证书认证列为后续增强。
- 不接入订阅渲染：Clash / sing-box 等客户端不消费 IKEv2 / L2TP 配置，订阅体系零改动；配置下发只走用户中心 VPN 分区。
- 不做自研客户端：全部用操作系统原生 VPN 客户端。

## 2. 原理与流量路径

IKEv2 与 L2TP/IPsec 是两套独立的接入方式，共享同一个 strongSwan 进程与同一套用户凭据：

1. **IKEv2**：客户端 → 节点 UDP 500（IKE_SA_INIT / AUTH）→ NAT 场景漂移到 UDP 4500（NAT-T）。服务端用证书证明身份，客户端以 EAP-MSCHAPv2 提交用户名/密码；strongSwan 分配虚拟 IP（地址池），全部流量经 IPsec 隧道从节点出口出网。strongSwan 的 swanctl / VICI 接口提供连接管理（列举 / 断开 SA）与每 SA 字节计数。
2. **L2TP/IPsec**：客户端先以共享 PSK 建立 IPsec 传输模式 SA（UDP 500/4500），再在其中跑 L2TP（UDP 1701，只接受经 IPsec 保护的会话）与 PPP，CHAP 校验同一套用户名/密码，pppd 分配虚拟 IP。
3. **用户下发**：面板 spec 把「有 VPN 资格的用户集 + 其 VPN 凭据」下发给节点 Agent；strongSwan 适配器渲染为 swanctl 的 EAP secrets 与 PPP 的 chap-secrets，热加载，不重启进程。停服靠不下发 + 主动 terminate 存量 SA / PPP 会话实现（IKEv2 可经 VICI 精确断开指定身份的 SA，比 Hysteria2 的「摘除后自然结束」更彻底）。
4. **计量**：Agent 周期经 VICI 读取每个 IKE SA / child SA 的 bytes-in/out，按 EAP 身份聚合为 `model.TrafficDelta` 回报面板 fold；L2TP 侧读 PPP 会话接口计数按 chap 身份归属。增量算法需处理 SA 重连换 ID：以（身份 → 累计字节）基线差分，SA 消失时结算尾量（见 D5）。

流量路径：系统原生客户端 →（IPsec 隧道）→ 专线入口节点的 strongSwan / xl2tpd → 专线 → 海外落地出口 → 互联网（普通节点则直接从节点出口出网）。控制面与现有内核完全同构：面板 → spec → Agent → 适配器渲染 / 热加载 → 状态与流量回报 → 面板计量与停服。

## 3. 现状与复用点

| 现有机制 | 位置 | 本设计如何用 |
|---|---|---|
| CoreAdapter 契约 | `internal/core/core.go`：Type / Capabilities / Render / Validate / Start / Stop / Reload / AddUsers / RemoveUsers / CollectTraffic / OnlineIPs / Health；加内核 = 加一个适配器，面板与前端不变 | strongSwan 适配器实现同一契约：Render 出 swanctl 配置、AddUsers 走 swanctl 热加载、CollectTraffic 走 VICI 计数 |
| 内核注册与进程托管 | `core.Register` + `internal/agent/agent.go` 的 blank import；`core.Process` 进程监督 | 适配器在 `internal/core/strongswan` 新建，init 注册 `CoreStrongswan`，Agent 加一行 import |
| 入站模型 | `internal/model/inbound.go`：Inbound{Core, Protocol, Transport, Security, Users}；`Security.CertificateID / CertPEM / KeyPEM` 在 spec 构建时解析 | 新增 `ProtoIKEv2 / ProtoL2TP`；IKEv2 入站的证书直接用 CertificateID 路径，与 TLS 入站一致；`Inbound.Network()` 两协议返回 udp |
| 能力协商（Agent 特性） | `internal/model/agent_features.go` 注册表 + Agent `featureSet()` 门控（如 GameTimeFeature） | 新增 `vpn-ikev2-v1` / `vpn-l2tp-v1` 两条，Agent 仅在 strongSwan（及 xl2tpd）就绪时广告；面板 fail-closed：节点未广告能力时不下发对应入站 |
| 能力协商（内核 CapSet） | `model.CapSet{Combos, Features, HotUsers}`，适配器按版本计算 | strongSwan CapSet 声明 ikev2 / l2tp 组合与 HotUsers=true |
| spec 用户集 | `internal/panel/spec.go` `inboundUsers`：按入站决定 served 用户集，停服靠不下发 | VPN 入站走单独分支：served = 有 VPN 资格（active 且已设 VPN 密码）的用户，下发身份用 VPN 用户名、凭据用 VPN 密码（见 D3） |
| 计量 fold | `internal/panel/traffic.go`：TrafficDelta → fold 进用户账本 | VPN 流量按 D5/Q1 口径进主账本，不新建账本 |
| 证书体系 | 面板 ACME 证书（Certificates 页）+ `internal/pki`（自签 CA 能力） | ACME 证书供公有信任场景；专线裸 IP 场景用 pki 自签 IP-SAN 证书 + 描述文件钉扎（D4） |
| 加密存储 | secret.Box（许可证密钥、Snell PSK 等均用此加密落库） | VPN 密码与节点 PSK 用 Box 加密存储（D3 的可恢复存储口径） |
| 用户中心分区 | `renderPortalSection` + 导航条件挂载（商店 / 游戏 / 解锁等同模式） | 新增「VPN」分区：凭据管理 + 连接信息 + mobileconfig 下载 |
| 内核分发 | Agent installer 按 CoreType 管理版本与二进制 | strongSwan 无官方静态二进制——分发口径见 D2，这是本设计最大的落地约束 |

## 4. 关键决策

**D1 守护进程选型：strongSwan（swanctl / VICI），L2TP 配 xl2tpd + pppd。**
IKEv2 与 IPsec 用 strongSwan：swanctl 的声明式配置（connections / pools / secrets）与适配器 Render 模型天然同构，VICI 提供 SA 列举、按身份 terminate、每 SA 字节计数——用户热更新与计量都有官方接口。备选 LibreSwan 的 ipsec.conf + NSS 证书库在热更新与计数上都更弱，不选。L2TP 由 xl2tpd 承接 L2TP 层、pppd 承接 PPP/CHAP，IPsec 传输模式仍由同一个 strongSwan 提供。

**D2 接入形态：新 CoreType `strongswan`，二进制走节点系统包，能力位 fail-closed。**
strongSwan 官方不发布静态二进制，适配器不自带二进制：Agent 检测节点系统包（Debian/Ubuntu 的 strongswan-swanctl + charon-systemd，或 strongswan-starter）是否就绪，就绪才广告 `vpn-ikev2-v1`；xl2tpd + ppp 就绪才广告 `vpn-l2tp-v1`。安装指引进节点页与文档（一条 apt 命令）；面板在节点未广告能力时拒绝下发并明示缺什么包。不把系统包打进 Agent 安装包（体积与发行版差异都不划算）。

**D3 用户凭据：独立 VPN 用户名/密码，可恢复加密存储。**
协议硬约束：EAP-MSCHAPv2 服务端需要明文或 NT-Hash、PPP CHAP 需要明文，登录密码的单向哈希无法复用。方案：`store.User` 新增 `VPNUsername`（默认 = 面板用户名，允许改，需全局唯一）与 `VPNPasswordEnc`（Box 加密的可恢复密码）；用户中心自设/重置，管理员可代重置。spec 下发时解密进 `model.User` 的 VPN 字段供适配器渲染 secrets，凭据不进日志、不进审计明文（审计只记「已变更」）。安全口径明示：这是与登录密码不同等级的凭据，UI 上提示用户不要与重要密码复用；节点侧 secrets 文件 0600、仅 Agent 可读。

**D4 证书来源：ACME 优先，自签 IP-SAN 兜底，均 fail-closed。**
IKEv2 入站优先引用面板 ACME 证书（`Security.CertificateID`，spec 构建时解析为 CertPEM / KeyPEM，与现有 TLS 入站同一路径）；适配器把证书链与私钥写入工作目录供 charon 加载，本地 ID 取证书 CN/SAN。**专线入口只有裸 IP、没有可用域名证书时**，入站可改选「面板自签」：用 `internal/pki` 为入口 IP 签一张带 IP SAN 的证书，公有链信任不成立，靠批 4 的 `.mobileconfig` 把该证书作为受信根钉扎交付（Apple 全系可走通；Windows / Android 需手动导入证书，该路径在分区里明示步骤与代价）。两种来源都缺失时面板在 spec 构建期拒绝下发该入站（fail-closed），节点页明示原因。L2TP 的 IPsec 阶段用 PSK、不依赖证书。

**D5 计量：VICI / PPP 计数按身份归属，进主账本。**
IKEv2：适配器 CollectTraffic 周期经 VICI 列举 IKE SA，取 child SA 的 bytes-in/out，以 EAP 身份（= VPN 用户名 → 映射回用户 ID）聚合；增量 = 本轮累计 − 上轮基线，SA 消失时用最后读数结算，避免重连丢尾量。L2TP：读各 PPP 会话接口（pppd 的 ip-up/ip-down 钩子写会话文件记录身份与接口名）的收发计数，同法差分。归属不明的流量（理论上不应出现）记节点总量、不扣用户。账本口径见 §10 Q1（已定：进主流量池）。

**D6 停服与并发：摘除凭据 + 主动断开。**
用户被停用 / 过期 / 超量 / 删除时，下一轮 spec 不再包含该用户：适配器 Reload 移除其 EAP secret / chap 条目，并经 VICI terminate 其名下全部 IKE SA、经 xl2tpd 控制通道断开其 PPP 会话——存量连接立即断开（与游戏加速方案 A 的「自然结束」不同，VPN 场景可精确断开，就按精确口径做）。并发连接数限制首版不做（§10 外，后续如需再议）。

**D7 客户端配置下发：用户中心 VPN 分区 + mobileconfig。**
分区展示：服务器地址（节点域名或入口 IP）、IKEv2 远程 ID、自己的 VPN 用户名、L2TP PSK（节点级，见 Q5）；提供iOS / macOS `.mobileconfig` 下载（VPN payload 预填服务器/账号/远程 ID，自签场景内嵌钉扎证书），Windows / Android 给原生设置步骤。密码不回显（只可重置）。PSK 对有 VPN 资格的用户可见（L2TP 的安全性主要靠 PPP 账号，PSK 定位为「服务器门票」）。各协议的导出格式矩阵与 `.mobileconfig` / `.sswan` / `.ps1` / `.txt` 文件生成实现在子包 `internal/panel/vpnexport`（纯函数，只吃组装好的参数）；资格校验、凭据恢复、证书查找与 HTTP 下发仍在 `internal/panel`。格式口径以用户手册[传统 VPN](../user-guide/vpn.md)的「订阅用户：连接与导出」为准。

**D8 端口与共存。**
UDP 500 / 4500（IKEv2 与 L2TP-IPsec 共用）、UDP 1701（L2TP，仅接受 IPsec 内）。与 443 mux、现有内核端口无冲突；端口占用校验走现有入站端口冲突检查（Network()=udp）。节点防火墙放行由管理员在系统层处理（Agent 不动系统防火墙，与现有口径一致），节点页对 VPN 入站明示需放行的端口。

## 5. 数据模型

- `store.User` 新增：`VPNUsername string`（唯一索引，空 = 未开通）、`VPNPasswordEnc string`（Box 加密，空 = 未设密码；两者齐备才算有 VPN 凭据）。
- `model.User`（spec 内）新增：`VPNUsername / VPNPassword string`（仅 strongswan 入站的用户集填充，渲染 secrets 用）。
- `model` 新增：`CoreStrongswan CoreType = "strongswan"`、`ProtoIKEv2 / ProtoL2TP Protocol`、`TransUDP`（不进 AllTransports，避免出现在普通入站的传输下拉里）、特性常量 `VPNIKEv2Feature = "vpn-ikev2-v1"`、`VPNL2TPFeature = "vpn-l2tp-v1"`（登记进 `model.AgentFeatures`）。
- `ProtocolSpec` 新增 VPN 字段：`VPNPoolV4 / VPNPoolV6 string`（虚拟地址池 CIDR，入站级）、`VPNDNS []string`（下发给客户端的 DNS）、`VPNPSKEnc string`（L2TP 节点级 PSK，Box 加密，随入站配置存）、`VPNCertSelfSigned bool`（证书来源选择：false = CertificateID，true = 面板自签 IP-SAN）。
- 不新建表：VPN 服务就是 strongswan 内核上的入站行，节点级状态走现有 CoreState 心跳。

## 6. 面板与前端

- 入站创建：内核选 strongswan 后协议只列 IKEv2 / L2TP；IKEv2 表单含证书选择（ACME 证书或自签）、地址池、DNS；L2TP 表单含 PSK（生成/填写）、地址池、DNS。节点未广告对应能力位时表单顶部明示缺包提示且不允许保存（与 fail-closed 一致，保存期后端再校验一次）。
- 用户管理：用户编辑抽屉加 VPN 区（用户名、密码重置、开通/关闭）；用户列表可筛选「已开通 VPN」。
- 用户中心：新增「VPN」分区（D7），显隐 = 用户已开通 VPN 凭据且至少一个节点有可用 VPN 入站。
- 节点页：strongSwan 内核卡显示进程状态与当前 SA 数（Health 扩展字段，批 2）。

## 7. 现实约束

- **Windows 原生 IKEv2 的套件协商**：Windows 内置客户端默认提议偏旧（3DES / MODP1024 起步），strongSwan 默认提议与其交集处理不好会直接协商失败。渲染时连接的 proposals 必须显式包含 Windows 可接受的组合（aes256-sha256-modp2048 起，并保留 aes128-sha1-modp1024 兼容项），这是 IKEv2 落地最常见的坑，批 1 就要带上并写进测试断言。
- **iOS 对证书的要求**：服务器证书 SAN 必须包含客户端填写的服务器地址（域名或 IP），远程 ID 与之相同；自签场景必须靠 mobileconfig 钉扎，手动填参数连不上会在分区里明示「请用描述文件」。
- **L2TP 在新系统上的地位**：iOS / macOS / Windows 仍内置支持，Android 12 起原生 L2TP/IPsec 被移除（仅剩 IKEv2）——L2TP 的实际价值是老设备与路由器，分区文案如实标注。
- **专线入口的 NAT**：部分专线入口是映射地址（入口 IP ≠ 落地机真实地址），strongSwan 跑在落地机上时 IKE 的本地 ID 与证书 SAN 要按入口地址签/填，NAT-T 强制开启（encap = yes / forceencaps）。

## 8. 实现分批

- **批 1（IKEv2 骨架）**：model 常量与能力位登记；strongswan 适配器（Render swanctl 配置含 Windows 兼容 proposals、Validate、进程托管、证书文件落盘、AddUsers/RemoveUsers 走 Reload 兜底）；Agent 注册与 featureSet 门控（检测系统包）；面板 spec 的 VPN 用户集分支 + 证书 fail-closed；store.User 凭据字段与管理员侧 API；入站创建表单（IKEv2）。测试：Render 金快照、proposals 断言、无证书拒绝下发、凭据加解密与 spec 分支。
- **批 2（计量闭环）**：VICI 流量采集与基线差分、OnlineIPs、停服 terminate、内核卡 SA 数；fold 主账本回归测试。
- **批 3（L2TP/IPsec）**：xl2tpd / pppd 渲染与托管、chap-secrets 下发、PSK 管理、PPP 会话计量与断开、能力位 vpn-l2tp-v1、入站表单补 L2TP。
- **批 4（配置下发与 UI 收尾）**：用户中心 VPN 分区（凭据自设/重置、连接信息、PSK 展示）、mobileconfig 生成（含自签钉扎）、Windows/Android 步骤文案、用户抽屉 VPN 区与列表筛选。

每批独立 PR、测试通过才提交；批 1 合并前不对外宣称可用（真机联调在批 2 后用一台专线节点验收 IKEv2 全链路）。

## 9. 风险

- **strongSwan 分发依赖节点系统包**：版本跨度大（发行版从 5.9 到 6.x），swanctl 配置语法有个别差异；以 5.9+ 为基线渲染，能力位只认「包就绪」，版本过低在节点页明示。真机联调前这是最大不确定项。
- **凭据可恢复存储**：VPN 密码加密落库仍属可恢复凭据，数据库 + 密钥同时泄露即等于明文。缓解：Box 密钥与数据库分离部署的现有口径不变；UI 明示勿复用重要密码；后续可加 EAP-TLS 免密路线。
- **PSK 泄露面**：节点级 PSK 共享给全部 VPN 用户，泄露后只能整节点轮换（轮换即全员重配 L2TP）。定位已在 D7 写明（门票而非身份凭据），IKEv2 不受 PSK 影响。
- **专线入口 IP 变更**：换入口 IP 后自签证书 SAN、mobileconfig 与用户已存配置同时失效；域名证书场景只需改解析。节点域名绑定改手动 IP 时若该节点有 IKEv2 自签入站，面板应提示需重新下发配置（批 4 带上这个提示）。
- **UDP 500/4500 被网络封锁**：个别网络对 IPsec 端口不友好，无解法（协议固有），文案如实说明；这也是保留 L2TP 批（同端口，无改善）与代理协议并存的理由。

## 10. 待拍板问题（2026-12-14 用户「做吧」批准，全部按建议口径执行）

- **Q1 VPN 流量进主流量池还是独立账本？** 建议进主池：VPN 是同一批用户的另一种接入，套餐流量统一扣减最符合直觉；独立账本要再造一套权益/封顶状态机，不值。**已定：进主池。**
- **Q2 VPN 密码与登录密码分开还是同步？** 建议分开：协议要求可恢复存储，与登录密码同步等于把登录密码也变成可恢复，安全降级不可接受。**已定：独立凭据。**
- **Q3 L2TP 是否首版必带？** 建议后置到批 3：IKEv2 已覆盖全部现代系统原生客户端，L2TP 只剩老设备/路由器，先跑通主链再补。**已定：批 3。**
- **Q4 是否设 Pro 门控？** 建议不设：与游戏加速口径一致，协议支持属基础能力。**已定：不设门控。**
- **Q5 L2TP PSK 节点级共享还是每用户一个？** 建议节点级：IPsec PSK 本就是设备级门票，每用户 PSK 要给每人单独渲染连接、运维成本高且安全收益低（身份靠 PPP 账号）。**已定：节点级。**

## 11. 实现注记：内核日志落盘（2026-12-16）

面板日志链路的底座是 `core.Process` 的内存环形缓冲（每进程最近 500 行）。strongSwan 与 OpenVPN 的连接排障常发生在 Agent 重启之后，500 行内存窗口不够用，2026-12-16 用户拍板给这两个内核加落盘保留层（OpenVPN 侧同机制，见 openvpn-module——其适配器经同一 `core.LogStore` 接入）：

- **机制**：`internal/core` 的通用 `LogStore`。进程输出泵在喂环形缓冲的同时把同一批行 tee 进 store（每行加泵侧时间戳，RFC 3339 毫秒），不给守护进程另配文件日志；任何内核都可通过 `Options.LogStore` + 进程 `Persist` 字段接入，本批只接 strongSwan（charon / xl2tpd 两个源）与 OpenVPN（每入站一个源）。
- **文件组织**：`<DataDir>/run/<内核>/logs/<源>-<日期>.log`，按天切分。
- **保留口径（用户定）**：最近 **7 天** + 每内核总量 **≤50MB** 双闸，哪个先到按哪个清，从最旧删起；正在写入的文件永不删。清理时机：store 打开时、跨天滚动时、每写入约 4MB 时顺带执行，不设独立调度器。
- **读取口径**：接了 store 的进程 `Logs()` 以 store 为准——store 收到的行与环形缓冲严格同源同序，其尾部即环形缓冲内容加上已被环形缓冲淘汰的历史，无重复、无断档；行首带泵侧时间戳。store 为空（如目录不可用）时回退环形缓冲，落盘故障不影响内核运行与内存日志。
