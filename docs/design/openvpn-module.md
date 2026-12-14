# OpenVPN 模块（参考 Access Server Admin Web UI）

> 状态：**已批准**（2026-12-14 用户评审通过：§11 七项全部按建议口径；另提出 4 处技术修正——tls-crypt v2 客户端密钥机制、CA 轮换的并行过渡、多设备字段预留、825 天改为内部可调配置——本稿已按修正修订）。按 §9 分批实现；优先级排在 IKEv2 加载链（#607）与 L2TP 之后。
>
> 前置阅读：`docs/design/vpn-protocols.md`（IKEv2 / L2TP，PR #602，已批准并分批实现中）。本稿是它的姊妹篇：沿用同一套底座口径（CoreAdapter 内核、独立 VPN 凭据、能力位 fail-closed、流量进主账本、不设 Pro 门控的建议），只讨论 OpenVPN 这一种协议如何接入。
>
> 一句话方案：**新增一个 OpenVPN「内核」（实现现有 CoreAdapter 契约，CoreType = `openvpn`），节点上以入站形态运行开源 openvpn 社区版守护进程（一进程一入站），面板自建 VPN CA 签发服务端与每用户客户端证书，认证分纯证书（autologin 式）与证书+VPN 密码（user-locked 式）两种模式，状态 / 计量 / 踢人走 openvpn 的 management interface，用户在用户中心下载内嵌证书的单文件 `.ovpn` 导入 OpenVPN Connect 连接；管理体验的信息架构参考 OpenVPN Access Server 官方 Admin Web UI，但实现只基于社区版守护进程。**

## 0. 边界与许可证口径（先说清）

- **OpenVPN Access Server（下称 AS）是 OpenVPN Inc. 的商业专有产品**，按连接数订阅授权，**不能打包、不能随 Polaris 分发、不能在节点上代装**。本模块与 AS 二进制无关：不安装 AS、不调用 AS 的 sacli / confdba、不复制 AS 的界面代码、素材与文案。
- 本模块的服务端只有 **openvpn 社区版守护进程**（GPLv2）。它以节点系统包形态独立安装、独立进程运行，Agent 只做配置渲染与进程托管、**不与之链接**，与 strongSwan 的系统包口径（vpn-protocols D2）完全一致，不产生许可证传染问题。
- **参考的只是信息架构与配置项划分**：AS Admin Web UI 把「状态总览 / 服务器网络 / VPN 设置 / 用户与组 / 访问控制 / 认证 / 证书管理」分开的做法是行业通行经验，Polaris 对照它检查自己的功能落点（见 §2 对照表），页面长相与交互仍走 Polaris 自己的设计语言（teal 令牌体系），不做像素级仿制。
- 名称使用：文档与 UI 中只以「OpenVPN」指协议与社区版守护进程本身（指称性使用）；不出现「Access Server」字样作功能名，不暗示与 OpenVPN Inc. 有任何关系。客户端引导指向官方 OpenVPN Connect 的公开下载页，Polaris 不分发客户端安装包。

## 1. 目标与非目标

### 目标

- 节点可开启 **OpenVPN 服务**：UDP（首版）入站，用户用 OpenVPN Connect（Windows / macOS / iOS / Android）或社区版客户端导入 `.ovpn` 连接；覆盖 IKEv2 的盲区——没有系统原生 IKEv2 的老 Android、部分路由器 / NAS / 软路由、以及习惯 OpenVPN 生态的用户。
- **专线场景复用**：与 IKEv2 同定位（vpn-protocols 的专线定位不变）——用户连专线入口地址、经专线从海外落地出网；`.ovpn` 的 remote 写入口地址（域名或手动绑定的入口 IP）。
- 用户体系打通：有套餐权益的用户自动获得 OpenVPN 资格；客户端证书由面板签发、吊销即断线；停用 / 过期 / 超量即吊销证书 + 踢掉存量连接并摘除下发。
- 计量闭环：按证书 CN（= VPN 用户名）统计每用户流量，进面板主账本（与 vpn-protocols §10 Q1 已定口径一致）；在线连接 / 在线 IP 在节点与用户视图可见。
- 配置下发：用户中心 VPN 分区（vpn-protocols 批 4 建成）内增加 OpenVPN 段：下载 `.ovpn`（两种认证模式各一份形态）、各系统导入步骤、OpenVPN Connect 官方下载链接。

### 非目标（首版刻意不做）

- 不做 Access Server 本身及其集群 / 故障转移 / 订阅授权（商业产品，且与 Polaris 的多节点 spec 体系重复）。
- 不做站点到站点（site-to-site）OpenVPN 与 peer 互联：只做远程接入（remote access），与 vpn-protocols 非目标一致。
- 不做 TCP 443 与现有 mux 的共存分流：OpenVPN over TCP 的首包不是可按 SNI 可靠分流的标准 TLS ClientHello，port-share 也不做；TCP 模式本身后置（见 §11 Q3）。
- 不做 LDAP / RADIUS / SAML 等外部认证源：AS 有这整页，Polaris 的认证面就是面板用户体系，不在本稿范围。
- 不做 DCO（ovpn-dco 内核模块）加速：作为批 4 的评估项，先跑通用户态守护进程。
- 不自研客户端、不分发客户端安装包（见 §0）。

## 2. 参考：Access Server Admin Web UI 信息架构

依据 AS 3.0 官方《Admin Web UI User Manual》总览与其 VPN Server 配置页（来源见附录 A）。AS 3.0 的一级导航与 Polaris 的落点对照如下；AS 2.x 经典布局（Configuration → Network Settings / VPN Settings / Web Server，用户管理 → User Permissions / Group Permissions）是同一套配置项的旧排布，配置项细节以两代的并集为准。

| AS Admin Web UI | 主要配置项 | Polaris 落点 |
|---|---|---|
| **Status**（状态总览） | 服务健康、当前连接、日志、授权状态 | 节点页 openvpn 内核卡（进程状态 + 在线连接数）+ 节点总览；不新建总览页 |
| **VPN Server → Network Settings** | 对外主机名 / IP、监听接口、协议（TCP/UDP）与端口、daemon 数量 | 入站表单：remote 地址（节点域名 / 入口手动 IP）、端口、协议；daemon 数量无对应（一进程一入站，见 D2） |
| **VPN Server → Subnets** | 默认客户端地址池、静态 IP 池 | 入站字段 `VPNPoolV4/V6`（与 IKEv2 共用字段）+ 批后增强的用户静态 IP（首版不做，见 §9） |
| **VPN Server → Routing / Access Controls** | 全隧道还是分流、私有子网经 NAT 还是路由访问、DNS 下发 | 入站字段：全隧道开关（redirect-gateway）、分流路由列表、DNS（`VPNDNS` 共用字段）；出口 NAT 口径见 D7 |
| **VPN Server → Security / Encryption** | 最低 TLS 版本、数据通道密码套件、tls-crypt | 写死安全基线（D10），不给管理员逐项调（Polaris 惯例：安全参数收敛为基线而非开关） |
| **Users / Groups** | 用户 CRUD、组、每用户 More Settings（密码、静态 IP、访问规则、autologin 许可） | 全部复用 Polaris 现有用户 / 分组 / 套餐体系；OpenVPN 特有项（证书状态、重签、吊销）进用户抽屉的 VPN 区（与 IKEv2 凭据区同抽屉分区） |
| **Authentication** | Local / LDAP / RADIUS / SAML / PAM、TOTP MFA | 不做（见非目标）；认证模式只有 D4 两档，放在入站级 |
| **Certificate Management** | 服务端 / 客户端证书的签发、查看、吊销、Web 服务证书 | 面板新 VPN CA（D5）：CA 状态放设置页一个小区块；客户端证书的签发 / 吊销 / 重签在用户抽屉完成；Web 服务证书与 Polaris 无关 |
| **Web Services** | Admin / Client UI 的端口与证书 | 无对应物：Polaris 面板与用户中心就是管理面与自助面，不另起 Web 服务 |
| **Client Web UI**（用户侧） | 登录后下载 user-locked / autologin 两种 profile 与官方客户端 | 用户中心 VPN 分区的 OpenVPN 段（D6）：两种 `.ovpn` 下载 + 导入步骤 |
| **Advanced** | 附加 OpenVPN 指令（server/client directives 透传） | 批 4 评估：入站「高级指令」文本框（管理员自担风险，渲染时追加）；首版不做 |
| **Activation** | AS 订阅与连接数上限 | 无对应物（社区版无授权概念）；连接数上限以入站 `max-clients` 简单字段承接（D10） |

结论：AS 的页面划分里，真正需要 Polaris 新建的只有 **证书管理** 与 **profile 下发** 两块，其余全部能落进现有入站 / 用户 / 节点体系——这也是本模块成本可控的前提。

## 3. 原理与流量路径

1. **连接**：客户端按 `.ovpn` 内的 remote 连节点 UDP 端口 → 与 openvpn 守护进程做 TLS 握手（服务端证书由面板 VPN CA 签发，客户端同时出示自己的客户端证书）→ 纯证书模式到此即完成认证；证书+密码模式再经守护进程的 auth 校验追加 VPN 用户名/密码 → 守护进程从地址池分配虚拟 IP，push 下发路由（全隧道 redirect-gateway 或分流表）与 DNS → 全部（或分流）流量经 tun 设备从节点出口 NAT 出网。
2. **进程模型**：社区版 openvpn 一个进程只服务一份 server 配置（一个 proto + 一个端口 + 一个地址池）。Polaris 的对应关系是 **一个 openvpn 入站 = 一个进程**，由适配器经 `core.Process` 托管，与 hysteria 等单入站多进程内核的既有形态一致；同节点多个 OpenVPN 入站就是多个进程、各占端口。
3. **管理面**：每个进程开启 management interface（unix socket，见 D3）。适配器经它读连接状态与每客户端字节计数、执行踢人；进程的连接 / 断开事件（含断开时的最终字节数）也从该通道回来，计量不靠轮询日志。
4. **用户下发**：与 IKEv2 的 secrets 下发不同，OpenVPN 的用户集**不在服务端配置里逐人列举**：服务端只信任 CA，任何持有效客户端证书者可连。因此「下发」的语义是面板侧的签发与吊销——spec 只下发 CA 证书与最新 CRL 给节点；用户的开通 / 停用体现在证书的签发 / 吊销上（见 D5、D6）。这是本模块与 strongSwan 最大的模型差异，§5 数据模型与 §9 分批都按此展开。
5. **计量**：management interface 的 bytecount 通知按客户端实例（CID）给出累计字节，适配器以证书 CN 聚合、基线差分后回报 `model.TrafficDelta`；断开事件带最终计数结算尾量（口径同 vpn-protocols D5）。

流量路径：OpenVPN Connect →（TLS/UDP 隧道）→ 专线入口节点的 openvpn 进程 → 专线 → 海外落地出口 → 互联网（普通节点直接从节点出网）。控制面同构：面板（签发/CRL）→ spec → Agent → 适配器渲染 server 配置 → management interface 状态与流量回报 → 面板计量与停服。

## 4. 现状与复用点

| 现有机制 | 位置 | 本设计如何用 |
|---|---|---|
| CoreAdapter 契约 | `internal/core/core.go`：Type / Capabilities / Render / Validate / Start / Stop / Reload / AddUsers / RemoveUsers / CollectTraffic / OnlineIPs / Health | openvpn 适配器实现同一契约：Render 出 server 配置、CollectTraffic / OnlineIPs 走 management interface、RemoveUsers 语义 = 对指定 CN 执行 kill（见 D3） |
| 内核注册与进程托管 | `core.Register` + Agent blank import；`core.Process` 进程监督 | 适配器在 `internal/core/openvpn` 新建，init 注册 `CoreOpenVPN`，Agent 加一行 import |
| 入站模型 | `internal/model/inbound.go`：Inbound{Core, Protocol, Transport, Security, Users} | 新增 `ProtoOpenVPN`；Transport 复用 udp / tcp（均在 AllTransports 内，普通入站下拉里出现 openvpn 组合靠 CapSet 组合过滤，与既有机制一致）；地址池 / DNS 复用 vpn-protocols 已加的 `VPNPoolV4 / VPNPoolV6 / VPNDNS` 字段 |
| 能力协商（Agent 特性） | `internal/model/agent_features.go` + `internal/model/vpn.go` 的 `vpn-ikev2-v1 / vpn-l2tp-v1` 先例 | 新增 `vpn-openvpn-v1`，Agent 仅在 openvpn 守护进程就绪时广告，面板 fail-closed |
| 能力协商（内核 CapSet） | `model.CapSet{Combos, Features, HotUsers}` | openvpn CapSet 声明 openvpn/udp（批 3 起加 tcp）组合；HotUsers=false（用户集不在配置里，增删用户不触发 Reload，见 §3.4） |
| 系统包自动安装 | `internal/agent/strongswan_install.go`：charon 缺失时 Agent apt 自动装包 + 停用发行版自带单元 | 同构新增 openvpn 的检测与 apt 安装（`openvpn` 包）；装完停用发行版自带 openvpn@.service 模板单元，避免与面板托管进程抢端口 |
| PKI 能力 | `internal/pki`（自签 CA 能力，vpn-protocols D4 已用其签 IP-SAN 证书） | 在其上扩展 VPN CA 与客户端证书签发（D5）；签发全部在面板侧以 Go x509 完成，节点不装 easy-rsa |
| 证书体系 | Certificates 页 + Certificate 行（ACME / 自签站点证书） | **不复用**：站点证书是给 TLS 入站证明服务器身份用的；OpenVPN 需要一套独立 CA 同时签服务端与客户端证书，走新存储（D5），两套体系互不混用 |
| 加密存储 | secret.Box | CA 私钥、用户客户端私钥均 Box 加密落库；凭据不进日志 / 审计明文（同 vpn-protocols D3 口径） |
| VPN 凭据 | `store.User.VPNUsername / VPNPasswordEnc`（vpn-protocols D3） | 证书+密码模式直接复用同一套 VPN 用户名/密码，IKEv2 与 OpenVPN 共用一份凭据，不再造第二套 |
| spec / fold 体系 | `internal/panel/spec.go`、`internal/panel/traffic.go` | spec 对 openvpn 入站只下发 CA 证书 + CRL + 服务端证书（不下发用户私钥，见 D5）；流量 fold 进主账本 |
| 用户中心分区 | vpn-protocols 批 4 的「VPN」分区 | 同分区加 OpenVPN 段（D6），不新建分区 |
| 专线入口地址 | 节点域名绑定 / 手动固定入口 IP（MKCloud 批） | `.ovpn` 的 remote 与服务端证书 SAN 取入口地址，口径同 IKEv2 自签场景 |

## 5. 关键决策

**D1 守护进程选型：openvpn 社区版（GPLv2），新 CoreType `openvpn`。**
与 strongSwan 之于 IKEv2 的关系同构：社区版 openvpn 是唯一可自由分发、文档完备、有官方 management interface 的 OpenVPN 服务端实现。AS 不在选项内（§0）。适配器只依赖守护进程的稳定面：配置文件指令、management interface 协议、退出码与日志，不依赖任何发行版私有脚本。

**D2 进程模型：一进程一入站。**
社区版 openvpn 单进程只绑一组 proto/端口、只用一个地址池——这是守护进程的原生模型，不是限制的借口：Polaris 入站本来就是「一个监听端点」的单位，hysteria 等内核已有单内核多进程的托管先例。代价是同节点开多个 OpenVPN 入站时进程数线性增长，节点页在内核卡上明示进程数；单节点 OpenVPN 入站数建议上限 8（软提示，不硬拦）。AS 的「多 daemon 分片」是为单机横向扩展，对 Polaris 的节点规模无意义，不做。

**D3 管理接口：management interface 走每进程 unix socket，明文协议绝不监听 TCP。**
渲染配置时为每个进程生成 `--management <WorkDir>/mgmt.sock unix`（socket 在适配器工作目录内、目录 0700、仅 Agent 可达）。management 协议是明文的（官方文档明示无安全层），因此禁止 `--management 127.0.0.1 <port>` 的 TCP 形态在本模块出现。适配器经它实现：
- **在线与状态**：`status 2` 周期快照 → OnlineIPs（CN → 虚拟 IP / 真实来源）与内核卡在线数；
- **计量**：连接后发 `bytecount 5` 订阅 `>BYTECOUNT_CLI` 通知做增量主通道，`status` 快照做对账兜底（见 §3.5 的差分口径）；
- **踢人**：`kill <CN>` 按证书 CN 精确断开（停服与管理员手动断开共用）；`client-kill <CID>` 备用；
- **事件**：`>CLIENT:CONNECT / DISCONNECT` 提供连接审计与断开尾量结算。
AddUsers / RemoveUsers 的语义映射：OpenVPN 的用户准入不在进程配置里，AddUsers 返回 ErrNotSupported（无事可做——新签证书的用户天然可连）；RemoveUsers 实现为对名单内 CN 逐个 `kill`（这是契约里现成的口子：摘除即断开，Agent 的停服路径可直接复用）。

**D4 认证模型：入站级两档——纯证书 / 证书+VPN 密码。**
对照 AS 的两种 profile 形态：
- **纯证书（autologin 式）**：客户端证书即身份，导入即连。适合路由器 / NAS / IoT 等无人值守设备。风险自担提示写进 UI：`.ovpn` 文件本身就是完整凭据，泄露 = 可直连（只能靠吊销止损）。
- **证书+密码（user-locked 式，默认）**：证书之外再校验 VPN 用户名/密码（复用 vpn-protocols D3 的那一份，不新建）。守护进程侧以 `--auth-user-pass-verify` 调用 Agent 本地校验钩子实现：钩子读适配器维护的凭据文件（0600、随 spec 渲染，内容为 VPN 用户名 + 密码校验材料），校验逻辑在钩子脚本内完成，守护进程只得知通过 / 拒绝。注意 CHAP 式的明文约束在此不成立：openvpn 的密码校验可比对哈希，凭据文件存 VPN 密码的哈希而非明文（与 IKEv2 必须下发明文 secrets 的口径区别写清，避免误读为降级）。
两档是入站级开关：同一节点可一个入站给人（证书+密码）、一个入站给设备（纯证书）。

**D5 PKI：面板新建一套 VPN CA，签发在面板侧，节点只拿 CA 证书与 CRL。**
- **CA 归属**：面板级一张 VPN CA（§11 Q1 的建议口径）——用户在任一节点用同一份 `.ovpn` 模板（remote 不同），证书跨节点通用，与 AS「一份 profile 连集群」的体验一致；每节点 CA 的隔离收益抵不过每节点重签发的运维成本。
- **签发**：CA 生成与全部签发动作在面板进程内以 Go `crypto/x509` 完成（`internal/pki` 扩展），不依赖 easy-rsa。服务端证书：每节点每入站一张（CN = 入站标识，SAN = 入口域名 / IP，渲染时随 spec 下发到节点）；客户端证书：每用户一张（CN = VPN 用户名，EKU = clientAuth），签发时机 = 用户开通 OpenVPN 资格时（手动开通或套餐权益生效，见 §7），有效期与 CA 滚动策略见 §10 风险。
- **私钥分布（本模块的安全核心）**：CA 私钥只在面板（Box 加密落库）；用户客户端私钥在面板生成、Box 加密落库，**只经用户中心 `.ovpn` 下载离开面板，永不下发到节点**；节点侧只有 CA 证书、服务端证书 + 私钥、CRL。节点被攻破的损失面 = 该节点服务端身份（可吊销重签），不殃及用户凭据——这比 IKEv2 的明文 secrets 下发模型 strictly 更好，文档与 UI 都应讲清这点。
- **吊销**：吊销 = 面板标记证书 revoked → 重新生成 CRL（序号 + 吊销列表签名）→ spec 下发 CRL，适配器落盘并让守护进程在新连接时校验（`--crl-verify` 指向目录形态以便原子替换）；已在线的连接同时经 D3 的 `kill` 断开。停用 / 过期 / 超量 / 删除用户统一走这一条链，不另设机制。

**D6 客户端配置下发：面板侧生成单文件 `.ovpn`，用户中心下载。**
- 生成在面板侧（材料齐备：CA 证书、用户证书 + 私钥、该用户的 tls-crypt-v2 **客户端密钥**、remote 地址）；文件内嵌 `<ca> / <cert> / <key> / <tls-crypt>`，用户拿到单文件即可导入，不发散件。注意 tls-crypt v2 与 v1 的关键区别：内嵌的不是入站的服务端密钥——服务端密钥永不离开节点与面板（见 D10），每个客户端持有由服务端密钥派生封装的独立 client key。
- 每个用户每个入站可下载与 D4 模式对应的那一种；纯证书文件标注 autologin、证书+密码文件标注 user-locked（沿用 AS 的命名习惯帮助用户对照官方客户端文档，但文件注释头写明由 Polaris 生成）。
- remote 行：优先节点绑定域名；专线裸 IP 场景写手动绑定的入口 IP；多 remote（同节点多入口）首版只写一个主地址，故障切换地址列为批后增强。
- 下载安全：必须登录用户中心、仅本人可下自己的；每次下载记审计（谁、何时、哪个入站，不记内容）；私钥重新下载不限次（同一张证书），重置凭据走「重签」（吊销旧证 + 签新证），不做「找回旧文件」。
- 引导：分区内给 OpenVPN Connect 官方下载链接与 Windows / macOS / iOS / Android 四步导入说明；iOS 需经文件 App / 隔空投送导入的绕路如实写明（OpenVPN Connect 在 iOS 上不能直接读面板下载流是常见卡点）。

**D7 网络模型：tun + NAT 出口为默认，路由模式不做。**
- 设备模式只用 tun（tap 需要二层桥接，与 VPS / 专线节点形态不合，不做）。
- 地址池复用 `VPNPoolV4 / VPNPoolV6`（入站级 CIDR，渲染为 `server` / `server-ipv6` 指令）；IPv6 首版可只下发池不保证出口（节点无 v6 出口时在表单明示）。
- 出口：默认 NAT（MASQUERADE，与 strongSwan 加载链批的 NAT 口径一致：Agent 在 Start 时设转发与规则、Stop 时回收），对应 AS 的「Yes, using NAT」默认路径；AS 的路由（routing）模式要求回程路由配合，专线 / VPS 场景基本不可用，不做。
- 隧道范围：入站级 `redirect-gateway` 全隧道默认开；关掉即分流模式，push 入站配置的路由列表（`OVPNRoutes`）+ DNS。DNS 复用 `VPNDNS`（push dhcp-option）。
- 与 IKEv2 共存：同节点同时开 IKEv2 与 OpenVPN 时地址池不得重叠——面板在 spec 构建期做跨入站池重叠校验（两个模块共用同一校验，vpn-protocols 侧已有池概念，本稿提出校验落在面板 spec 层而非任一适配器内）。

**D8 端口与协议：UDP 优先，TCP 后置且不用 443。**
首版只渲染 UDP（默认 1194，可改）。TCP 模式批 3 以后再议（§11 Q3）：OpenVPN over TCP 有 TCP-over-TCP 熔断问题、且 443 已被 mux 占用而 port-share / SNI 分流均不可行（见非目标），TCP 入站只能占独立端口，收益有限。端口冲突校验走现有入站端口检查（Network() 按 Transport 返回 udp / tcp）。

**D9 安装分发：系统包 + Agent 自动装，能力位 fail-closed。**
与 strongSwan D2 / 自动装先例同构：openvpn 无官方静态二进制分发需求（发行版包质量足够），Agent 检测 `openvpn` 二进制就绪才广告 `vpn-openvpn-v1`；缺失时面板「安装内核」触发 Agent apt 安装 `openvpn` 包（Debian / Ubuntu 首批，其余发行版给手动指引），装后停用发行版自带 `openvpn@*.service` 实例避免抢端口 / 抢 tun。版本基线：openvpn ≥ 2.5（tls-crypt-v2 与 management 行为基线），低于基线在节点页明示。

**D10 安全基线与上限：写死，不逐项开放。**
渲染时固定：TLS ≥ 1.2、`data-ciphers AES-256-GCM:AES-128-GCM:CHACHA20-POLY1305`、`tls-crypt` v2 开启（机制见下条与 §11 Q5）、`auth SHA256`（仅密码模式的 HMAC 层）、`remote-cert-tls server` 写进客户端模板防串连。管理员可调的只有业务项（端口、池、DNS、隧道范围、认证模式、`max-clients` 并发上限——默认 0 = 不限，渲染为 openvpn 同名指令）。
- **tls-crypt v2 密钥机制（评审修正）**：v2 不是一把静态密钥全员共用。服务端持有一把入站级 **server key**（`--tls-crypt-v2 <server key>`），只存在于面板（密封存储）与节点，**永不进 `.ovpn`**；每个客户端在签发时由 server key 派生封装出一把独立的 **client key**（`openvpn --tls-crypt-v2 <server key> --genkey tls-crypt-v2 <client key>`，可绑定客户端元数据），`.ovpn` 内嵌的是这把 client key。client key 随用户证书行存储（见 §6），重签证书时一并重派生；单独轮换某用户的 client key 不需要换证书；轮换 server key = 全部 client key 重新派生 + 全部 `.ovpn` 重新下发，按大动作处理（与 CA 轮换同级，见 §10）。

## 6. 数据模型

- `model` 新增：`CoreOpenVPN CoreType = "openvpn"`、`ProtoOpenVPN Protocol = "openvpn"`、特性常量 `VPNOpenVPNFeature = "vpn-openvpn-v1"`（登记进 `model.AgentFeatures`，`internal/model/vpn.go` 与既有两条 VPN 特性并列）。
- `ProtocolSpec` 新增 OpenVPN 字段（与 VPN 池 / DNS 字段同文件）：`OVPNMode string`（`cert` / `certpass`，D4）、`OVPNRedirectGW bool`（全隧道）、`OVPNRoutes []string`（分流 push 路由，CIDR 列表）、`OVPNMaxClients int`。
- 入站服务端证书**不走** `Security.CertificateID`（那是站点证书体系，D5 已定不复用）：服务端证书由面板在 spec 构建时按入站签发 / 取用，PEM 经 `Security.CertPEM / KeyPEM` 既有通道下发（spec 内临时字段、seal 口径同 IKEv2），管理员在表单上不选证书，只选入口地址来源。
- 新存储（store）：
  - `VPNCa` 单行表（面板级 CA）：`CertPEM`、`KeyEnc`（Box 加密）、`SerialNext`、生成时间；设置页可见其指纹与到期，轮换动作见 §10。
  - `UserOVPNCert`（每用户当前有效客户端证书一行，重签即换行 + 旧行入吊销）：`UserID`、`DeviceID`（**多设备预留**：首版一人一证、本字段留空 = 默认设备；后续多设备时按 (UserID, DeviceID) 多行、CN 编码设备维度，流量统计 / 吊销 / 踢人随之细到设备粒度——批 1 只留字段不实现多设备签发）、`DeviceName`（预留，设备展示名）、`Serial`、`CertPEM`、`KeyEnc`（Box 加密）、`TLSCryptKeyEnc`（该用户的 tls-crypt-v2 client key，Box 加密；签发时由入站 server key 派生，见 D10）、`IssuedAt / ExpiresAt`、`RevokedAt`（非空 = 已吊销）；CRL 由「全部 RevokedAt 非空的 serial 集合」在面板侧现生成，不单独存 CRL 历史。
  - tls-crypt **服务端**密钥：入站级生成，存入站配置的密封字段（口径同 L2TP PSK 的 `VPNPSKEnc` 先例），只用于服务端渲染与 client key 派生，永不进 `.ovpn`。
- 不新建用户字段：VPN 用户名 / 密码复用 vpn-protocols D3 已落的列。

## 7. 面板与前端

- **入站创建**：内核选 openvpn 后协议只列 OpenVPN；表单含传输（首版仅 UDP 可选、TCP 置灰标注「后续批次」）、端口、认证模式（D4 两档单选）、地址池 v4 / v6、DNS、全隧道开关与分流路由（关全隧道时出现）、并发上限。节点未广告 `vpn-openvpn-v1` 时顶部明示缺包且不可保存（fail-closed，后端保存期再校验）。
- **节点页**：openvpn 内核卡显示进程状态、每入站在线连接数（Health 扩展，口径同 strongSwan 批 2 的 SA 数）；多入站时逐入站列进程。
- **用户管理**：用户抽屉 VPN 区在 IKEv2 凭据之外加 OpenVPN 行：证书状态（未签发 / 有效至某日 / 已吊销）、动作按钮「签发 / 重签 / 吊销」；列表筛选「已开通 OpenVPN」与既有「已开通 VPN」合并口径（任一协议开通即命中，列内以徽标区分协议）。
- **用户中心**：VPN 分区内 OpenVPN 段（D6）：按可用入站列卡片（节点名 / 入口地址 / 模式徽标），下载 `.ovpn`、导入步骤、客户端官方链接；用户未签发证书时卡片显示「开通」动作（自助签发，与管理员签发同一入口函数）。
- **设置页**：新增「VPN CA」小区块：CA 指纹、到期、证书总数 / 已吊销数、轮换按钮（轮换流程见 §10，先只展示与统计，轮换动作随批 3 落地）。

## 8. 现实约束

- **客户端要装 App**：OpenVPN 没有任何主流系统的原生客户端，用户必须装 OpenVPN Connect（官方、免费、闭源）或社区客户端。这是它排在 IKEv2（免装）之后、只做补盲区的根本原因，分区文案如实标注，不与 IKEv2 抢定位。
- **证书 CN 即身份**：客户端证书 CN 写死为 VPN 用户名，用户改 VPN 用户名 = 必须重签证书（抽屉里改名动作连动提示重签）；两人共用一张证书在计量上不可分辨，签发策略一人一证、不提供「设备组共享证书」口子。
- **management interface 的连接模型**：每个进程的 unix socket 只接受串行管理会话，适配器内部要串行化命令并处理 `>BYTECOUNT_CLI` 等异步通知与命令响应的交错；进程重启后 bytecount 订阅与基线都要重建（差分基线按 CN 存适配器内存，重启归零后第一轮只建基线不报量，避免重复计费）。
- **CRL 的时效**：吊销生效点 = 新 CRL 下发到节点且守护进程读取它；openvpn 的目录形态 crl-verify 在每次新连接验证时读盘，因此无需为 CRL 更新重启进程——但 spec 下发与适配器落盘之间有秒级窗口，停服链路用 kill 补齐存量连接，文档与 UI 不承诺「吊销毫秒级生效于新连接」。
- **专线入口 NAT**：服务端证书 SAN 与 `.ovpn` 的 remote 都按入口地址（域名或手动 IP）签 / 写；入口 IP 变更的影响与 IKEv2 自签场景相同（重签服务端证书 + 用户重下 `.ovpn`），节点域名绑定改手动 IP 时若该节点有 OpenVPN 入站，面板提示需重新下发配置（与 vpn-protocols §9 的提示口径合并实现）。
- **tun 设备与权限**：守护进程需要节点的 tun 设备可用（容器化节点 / 部分 VPS 需宿主机放行 /dev/net/tun）；能力位广告前 Agent 自检 tun 可打开，不可用时不广告并在节点页明示原因——这是 OpenVPN 独有、IKEv2 没有的落地卡点。

## 9. 实现分批

- **批 1（PKI + 骨架）**：`internal/pki` 扩展 VPN CA（生成 / 签服务端证 / 签客户端证 / CRL 生成）与 store 两张新表；model 常量与能力位登记；openvpn 适配器（Render server 配置含 D10 基线、Validate 用 `openvpn --config --test` 等价的本地校验路径或结构校验、进程托管、management socket 接入与 status 快照）；Agent 注册、tun 自检、featureSet 门控、系统包自动安装；面板签发 / 吊销 / 重签 API 与 spec 的 CA + CRL 下发；入站创建表单（UDP + 纯证书模式先行）。测试：PKI 签发 / 验签 / CRL 命中、Render 金快照、能力位门控、无 CA 时拒绝下发。
- **批 2（计量闭环 + 密码模式）**：bytecount 订阅与基线差分、OnlineIPs、RemoveUsers = kill、停服全链（吊销 + CRL + kill）回归；证书+密码模式（auth 校验钩子与凭据文件渲染、入站模式切换）；内核卡在线数。**批 2 的完成标准是真机闭环跑通**：在一台专线节点上完整走完「签发 → 下载 .ovpn → 导入 OpenVPN Connect → 连接 → 流量计量入账 → 吊销 → 已连接会话被断开」，缺一不算完成。
- **批 3（下发与 UI 收尾）**：用户中心 OpenVPN 段（双形态 `.ovpn` 下载、导入步骤、审计）、用户抽屉证书区与自助签发、设置页 VPN CA 区块与轮换动作、入口 IP 变更提示。
- **批 4（可选增强）**：TCP 模式、分流路由体验完善（常用内网段预设）、用户静态 IP（AS 的 conn_ip 对应物）、高级指令透传、DCO 可行性评估。

每批独立 PR、测试通过才提交；批 1 合并前不对外宣称可用。与 vpn-protocols 的批次互不阻塞，但用户中心 VPN 分区（其批 4）若未落地，本稿批 3 需先建分区骨架再挂 OpenVPN 段，顺序在实施时对齐。

## 10. 风险

- **面板私钥托管面扩大**：面板同时持有 CA 私钥与全体用户的客户端私钥（均 Box 加密），面板数据库 + 密钥同失 = 全部 OpenVPN 身份可冒用——比 IKEv2 的可恢复密码风险更高一档。缓解：Box 口径不变；CA 轮换按并行过渡流程（见下条）；`.ovpn` 下载审计可查；UI 明示纯证书文件的保管责任。
- **CA 到期与轮换（评审修正）**：先纠正一个 PKI 概念——**CRL 撤销的是某 CA 签发的证书，旧 CA 本身不能「进 CRL」被撤销**；CA 轮换只能靠信任迁移。流程定为并行过渡：① 生成新 CA 并开始用它签发新证书（服务端证、客户端证）；② 过渡期节点同时信任新旧两张 CA（服务端 `ca` 配置并列两份证书），旧证书继续可用；③ 旧 CA 立即停止签发，客户端在自然重签 / 到期时迁到新 CA，管理员也可批量重签加速迁移；④ 旧 CA 名下证书全部过期或迁移完成后，从节点信任列表移除旧 CA，旧 CA 私钥归档后销毁；⑤ 过渡期内旧 CA 的 CRL 继续生成与下发（吊销其名下证书仍需它），直至旧 CA 完全退出。证书有效期：CA 10 年、服务端 / 客户端证书默认 825 天——**825 天是产品默认策略，不是行业强制标准**，做成内部配置项（运维可调，不暴露给普通管理员 UI）；到期前 90 天（CA）/ 30 天（客户端证书）在设置页与节点页告警。首版实现「到期告警 + 手动触发并行过渡」，自动迁移编排后置。
- **management socket 暴露面**：socket 文件权限与目录 0700 是唯一防线（协议本身明文无认证）；适配器不得在任何配置下改走 TCP management，代码评审与测试断言里固定这一条。
- **进程数与资源**：一进程一入站下，openvpn 进程内存约数十 MB 级，节点开多个入站 + 多内核并存时资源叠加；节点页明示进程数（D2），不做进程复用 hack。
- **社区版版本跨度**：发行版 openvpn 从 2.4 到 2.6 指令与 management 行为有差异（2.4 的 data-ciphers 不存在、tls-crypt-v2 为 2.5+）；以 ≥ 2.5 为基线（D9），低于基线不广告能力，避免渲染出守护进程不认的配置导致入站整体起不来。
- **GPL 与商标合规**：守护进程系统包独立运行、不链接（§0）；UI 与文档避免使用 AS 的产品名与界面文案。「OpenVPN」字样仅作协议 / 守护进程的指称性使用。

## 11. 决策记录（2026-12-14 用户评审：七项全部按建议通过）

- **Q1 VPN CA 归属：面板级一张还是每节点一张？** **已定：面板级。** 一份证书跨节点通用、用户只管一个 `.ovpn` 模板换 remote；每节点 CA 的隔离收益可由「节点服务端证书可单独吊销」补回大半。
- **Q2 认证默认模式：纯证书还是证书+密码？** **已定：入站级可选、默认证书+密码（user-locked 式）。** 纯证书文件即全权凭据，默认档应多一道密码；设备场景由管理员显式改纯证书。
- **Q3 TCP 模式是否进首版？** **已定：后置（批 4 评估）。** UDP 已覆盖绝大多数场景，TCP 既不能占 443 又有效率问题，进首版只增加端口与文案复杂度。
- **Q4 是否设 Pro 门控？** **已定：不设。** 与 vpn-protocols Q4、游戏加速口径一致，协议支持属基础能力。
- **Q5 tls-crypt 用 v1 还是 v2？** **已定：v2。** 每客户端密钥派生、抗静态密钥泄露面更好，且基线版本（≥2.5）原生支持；代价是老客户端（< 2.5）不可用，与版本基线一并接受。密钥生成 / 存储 / 下发 / 轮换机制以 D10 与 §6 的评审修正为准（server key 永不进 `.ovpn`，每客户端独立 client key）。
- **Q6 用户中心与 IKEv2 共用一个 VPN 分区还是各开一个？** **已定：共用一个分区分协议分段。** 用户的「VPN」心智只有一个入口，凭据区（用户名/密码）本来就共享；分区内按 IKEv2 / L2TP / OpenVPN 分段渲染各自卡片。
- **Q7 客户端证书有效期与重签打扰度？** **已定：客户端证书默认 825 天、到期前 30 天分区内提醒、过期自动停用并引导重签；不做静默自动续签**（私钥托管场景下静默续签会掩盖账号已废弃的事实）。825 天为产品默认策略而非行业标准，实现为内部可调配置、不暴露给普通管理员（见 §10）。

## 附录 A：参考来源（OpenVPN 官方文档）

- Admin Web UI User Manual（Access Server 3.0+）总览——一级导航与各页职责：https://openvpn.net/as-docs/v3/admin-web-ui-3-0-user-manual/
- VPN Server 配置页——Network Settings / Subnets / Clustering & Failover / Security / DCO 的配置项划分：https://openvpn.net/as-docs/v3/vpn-server/
- Tutorial: How to Configure Access Server——Admin / Client Web UI 与 CLI 的关系、配置入口：https://openvpn.net/as-docs/tutorials/tutorial--configure-access-server/
- Managing Access Server's VPN Web Services——Web Server / CWS Settings 页职责：https://openvpn.net/as-docs/web-services/
- Access Server 配置步骤（官方支持库）——Network Settings 主机名、User Permissions 加用户、Client UI 下载 profile 的经典流程：https://support.openvpn.com/hc/en-us/articles/360058933871-Access-Server-What-are-the-configuration-steps-for-OpenVPN-Access-Server
- 社区版 management interface 实现与命令集（status / bytecount / kill / client-kill）——官方源码文档：https://build.openvpn.net/doxygen/manage_8c_source.html
