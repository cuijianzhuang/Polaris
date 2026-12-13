# 传统 VPN 协议支持（IKEv2 / IPsec / L2TP）

> 状态：设计稿，待批准。批准后按 §8 分批实现，本稿不含任何代码变更。
>
> 一句话方案：**新增一个 strongSwan「内核」（实现现有 CoreAdapter 契约，CoreType = `strongswan`），节点上以入站形态提供 IKEv2（EAP 用户名/密码）与 L2TP/IPsec（PSK + PPP 账号）两种系统原生 VPN；用户凭面板派发的 VPN 凭据、用操作系统自带客户端免装 App 连接；用户下发、停服、计量全部沿用现有 spec / fold 体系，证书复用面板 ACME。**

## 1. 目标与非目标

### 目标

- 节点可开启 **IKEv2** 服务：iOS / macOS / Windows / Android 系统原生客户端直接连接，EAP-MSCHAPv2 用户名+密码认证，服务端证书走面板 ACME 签发的域名证书（公有 CA 链，系统直接信任）。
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

1. **IKEv2**：客户端 → 节点 UDP 500（IKE_SA_INIT / AUTH）→ NAT 场景漂移到 UDP 4500（NAT-T）。服务端用域名证书证明身份，客户端以 EAP-MSCHAPv2 提交用户名/密码；strongSwan 分配虚拟 IP（地址池），全部流量经 IPsec 隧道从节点出口出网。strongSwan 的 swanctl / VICI 接口提供连接管理（列举 / 断开 SA）与每 SA 字节计数。
2. **L2TP/IPsec**：客户端先以共享 PSK 建立 IPsec 传输模式 SA（UDP 500/4500），再在其中跑 L2TP（UDP 1701，只接受经 IPsec 保护的会话）与 PPP，CHAP 校验同一套用户名/密码，pppd 分配虚拟 IP。
3. **用户下发**：面板 spec 把「有 VPN 资格的用户集 + 其 VPN 凭据」下发给节点 Agent；strongSwan 适配器渲染为 swanctl 的 EAP secrets 与 PPP 的 chap-secrets，热加载（swanctl --load-all / xl2tpd 重读），不重启进程。停服靠不下发 + 主动 terminate 存量 SA / PPP 会话实现（IKEv2 可经 VICI 精确断开指定身份的 SA，比 Hysteria2 的「摘除后自然结束」更彻底）。
4. **计量**：Agent 周期经 VICI 读取每个 IKE SA / child SA 的 bytes-in/out，按 EAP 身份聚合为 `model.TrafficDelta` 回报面板 fold；L2TP 侧读 PPP 会话接口计数按 chap 身份归属。增量算法需处理 SA 重连换 ID：以（身份 → 累计字节）基线差分，SA 消失时结算尾量（见 D5）。

流量路径：系统原生客户端 →（IPsec 隧道）→ 节点 strongSwan / xl2tpd → 节点出口 → 互联网。控制面与现有内核完全同构：面板 → spec → Agent → 适配器渲染 / 热加载 → 状态与流量回
...[truncated 8732 chars]