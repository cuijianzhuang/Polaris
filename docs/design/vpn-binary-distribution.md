# VPN 守护进程二进制分发（strongSwan / OpenVPN 告别系统包）

> 状态：**已落地**（2026-12-15：§11 决策点按建议值确认，§10 四批全部完成——批 1 构建线 #634、批 2 strongSwan 切换 #636、批 3 OpenVPN 切换 #637、批 4 迁移收尾与文档。一处与 §10 批 4 原文的偏差：Q5 取「保留 apt 兜底」分支，`Installed()` 的 `system` 特判与 `ensure*` 的系统包兜底未摘除——自建优先、系统兜底、`system` 逃生口长期保留，是否摘除待 prerelease 发布后的真机回退数据积累后再定；批 4 另补了回退后自动重试切换与心跳如实上报运行版本。xl2tpd / pppd 按 §8 长期使用系统包。）
>
> 前置阅读：`docs/design/vpn-protocols.md` 的 D2 与 `docs/design/openvpn-module.md` 的 D9——两稿当时都定了「守护进程用节点系统包、Agent 只做检测与 apt 代装」的口径。**本稿就是来推翻这两条的**：分发形态改为与 xray / sing-box 完全相同的版本化二进制（本仓库自建、Release 分发、Agent 下载校验安装），D2 / D9 的其余口径（能力位 fail-closed、独立 VPN 凭据、计量进主账本、不设 Pro 门控）全部不变。
>
> 一句话方案：**在 CI 里以老 glibc 基线容器把固定版本的 strongSwan（`--enable-monolithic`）与 OpenVPN 构建成自包含 tarball，按 sing-box 自建构建的先例发布为本仓库的独立 Release（`strongswan-v<版本>` / `openvpn-v<版本>`），Agent 的 Installer 新增这两类内核的 release 描述，走既有的下载 → SHA-256 校验 → 解压到 `cores/{type}/{version}/` → `current` 符号链接切换 → 一键回退全流程；面板版本目录登记这两个类型后，版本选择、默认版本、回退 UI 全部复用现成机制。apt 路径在迁移期保留为兜底，L2TP 的 xl2tpd / pppd 首批不动（见 §8）。**

## 0. 背景：apt 路径的三次事故

本稿不是预防性重构，是同一根因连续咬了三次之后的结论：**发行版包的形态（拆分、包名、默认配置布局、单元文件）一直在漂移，而面板对守护进程的预期是固定的**，每次漂移都以节点上不可诊断的失败形式爆出来。

- **事故一（2026-12-14 真机，#632 审计坐实）**：旧安装集 `strongswan-swanctl + charon-systemd` 根本不含经典 charon——两个包都不依赖 `strongswan-charon`（apt 元数据与包内容实证）。Agent 一直拿只往 systemd journal 写日志的 charon-systemd 当经典 charon 拉，启动失败时面板侧日志全空，用户只能看到 `exit status 66`，无从下手。
- **事故二（同上）**：生成的 `strongswan.conf` 沿用发行版布局（`load_modular = yes` + include `strongswan.d/charon/*.conf` 片段逐插件 `load = yes`），而 Agent 的工作目录里没有这些片段，nonce / sha1 等关键插件从不加载，关键特性不满足，charon 初始化中止——exit 66 即源码的 `SS_RC_INITIALIZATION_FAILED`。#630 先修好 include 展开这一层，失败点随即移到插件加载层，#632 才把包集与自包含配置一起修齐。两次修复本质上都是在追发行版的形态。
- **事故三（2026-12-15 真机）**：#632 合并、v0.1.360 发布后，东京节点上 strongSwan 与 OpenVPN 仍然报「无法安装」（apt 环节失败）。包集修对了，apt 本身的可用性（节点软件源、网络、发行版代际差异）仍在面板控制之外。

对照组是同节点的 xray / sing-box：同为版本化二进制分发，从未出过安装问题。结论：把这两个守护进程也搬进同一条分发线，版本、插件集、配置预期全部由构建线钉死，节点上装不上只剩「下载不到」一种失败模式，而那条路径（GitHub 直连 → 镜像前缀 → 面板 Relay 中转）已经为其他内核久经考验。

## 1. 目标与非目标

### 目标

- **全网节点版本一致**：同一内核版本在所有节点上是同一个二进制、同一插件集、同一行为；面板显示真实版本号，不再有 `vsystem` 这种不可比对的占位。
- **安装成败与发行版无关**：不再依赖节点 apt 源、包名拆分、发行版自带 systemd 单元与默认配置目录；Debian / Ubuntu / 其他 apt 系与非 apt 系节点的安装路径完全一致（Agent 本就只在 Linux 上广告 VPN 能力位，非 apt 节点今天是「手工装包」提示，改造后与 apt 节点同权）。
- **失败可诊断**：构建产物在 CI 里先过冒烟门禁（§4.4）才发布；节点侧失败只剩下载 / 校验 / glibc 基线三类，每类在面板上有明确报错，不再出现「exit 66 且日志为空」。
- **复用既有机制**：下载、校验、版本目录、`current` 切换、回退、面板版本目录与默认版本设置全部复用 Installer 与 `coreversions.go` 的现成实现，不另起第二套内核管理。

### 非目标

- 不改协议面：IKEv2 / L2TP / XAUTH / OpenVPN 的入站模型、渲染配置、能力位（`vpn-ikev2-v1` / `vpn-l2tp-v1` / `vpn-openvpn-v1`）、计量与停服语义全部不动。
- 不自研客户端、不动用户中心导出矩阵（#627 已交付）。
- 不做 DCO（ovpn-dco）与 strongSwan 内核态加速评估：仍依赖宿主机内核的 XFRM 与 `/dev/net/tun`（见 §9）。
- 首批不二进制化 xl2tpd / pppd（§8 单列评估），L2TP 能力位在过渡期照实反映这一依赖。
- 不支持非 Linux 节点（现状即如此，能力位已门控）。

## 2. 现状与复用点

| 现有机制 | 位置 | 本设计如何用 |
|---|---|---|
| 内核下载安装器 | `internal/agent/installer.go`：`Installer` 下载到 `<data>/cores/{type}/{version}/`，SHA-256 校验（GitHub API digest / `.dgst` / hashes.txt / 代码内钉死值四种来源），解压后翻 `current` 符号链接切换版本，回退即翻链接 | 两类新内核各加一条 `releaseFor` 描述即接入全流程；校验走 GitHub API digest（自建 Release 的资产自带 digest 字段） |
| 下载通道 | 同上：GitHub 直连 → `Installer.Mirror` 镜像前缀 → 面板 Relay 中转（直连失败后整轮走面板） | 零改动复用；国内节点的可达性策略与 xray / sing-box 完全同源同策（§9） |
| 自建内核构建先例 | `.github/workflows/singbox.yml` / `mihomo.yml`：本仓库自建构建以 `sing-box-v<版本>` / `mihomo-v<版本>` 为 tag 发布独立 Release（prerelease、`--latest=false`），Agent 优先自建、官方兜底，产物旁放 marker 文件 | 两条新构建线同构：`strongswan-v<版本>` / `openvpn-v<版本>`；发布守卫（仅 cuijianzhuang 名下发布）与资产命名习惯照抄 |
| 面板版本目录 | `internal/panel/coreversions.go`：`coreRepos`（类型 → 仓库 + tag 前缀）驱动版本选择器与 latest 解析，`fallbackVersions` 离线兜底，`coreDefaultKeys` 默认版本设置，升级失败自动回退（`revertFailedUpgrades`）与回退 API | `coreRepos` 加两行（仓库均为本仓库，前缀 `strongswan-v` / `openvpn-v`），`fallbackVersions` 加两个钉死版本；版本选择、默认版本、回退 UI 全部自动点亮 |
| 二进制路径布局 | `Installer.BinPath` 已把 `CoreStrongswan → charon`、`CoreOpenVPN → openvpn` 登记在案 | 产物内可执行文件名与之对齐即可，安装目录布局零设计成本 |
| 解压实现 | `installer.go` 的 `extract()`：tar.gz / zip 全文件**按 basename 扁平**落入版本目录，只收常规文件（符号链接被跳过） | 产物布局必须适配这条约束，见 §3——这是产物形态最重要的设计输入 |
| apt 安装（现状） | `internal/agent/strongswan_install.go`（#632 后：`strongswan-charon + strongswan-swanctl + libcharon-extra-plugins + xl2tpd + ppp`，装后停用发行版单元、swanctl 缺失报 partial install）、`openvpn_install.go`（`openvpn` 单包，装后停用模板单元） | 迁移期保留为兜底路径（§7），`Installed()` 的 `"system"` 特判在迁移批才摘除 |
| 能力位门控 | `internal/agent/vpn.go`：`vpnIKEv2Supported`（charon 解析 + swanctl 在 PATH）、`vpnL2TPSupported`（再加 xl2tpd / pppd 在 PATH）、`openvpnSupported`（二进制 + ≥2.5 + `/dev/net/tun`） | 判据从「系统 PATH」改为「已安装的自建版本目录」（§5），语义仍是 fail-closed |
| 适配器 | `internal/core/strongswan`：charon 经 `core.Process` 以 `BinPath` 启动，env `STRONGSWAN_CONF=<工作目录>/strongswan.conf`；配置已自包含（#632）；VICI socket 写死 `/var/run/charon.vici`（`vici.go`）；`swanctl` 与 `xl2tpd` 目前走 PATH 查找 | charon 本体零改动；swanctl 改「charon 同级目录优先」的解析（§5）；构建线必须保证 VICI socket 仍落在 `/var/run/charon.vici`（§4.2） |
| OpenVPN 适配器 | `internal/core/openvpn`：一入站一进程，`BinPath` 驱动，management unix socket 在入站目录内；`openvpnVersion()` 解析 `--version` 做 ≥2.5 门控 | 零改动：它本来就是按「给路径就跑」设计的，系统包只是当前路径来源 |

## 3. 产物设计

两个 tarball，命名与 sing-box 自建资产对齐（`<名>-<版本>-linux-<架构>.tar.gz`）：

| 产物 | tag | 资产 | 内容（扁平，无子目录） |
|---|---|---|---|
| strongSwan | `strongswan-v<版本>` | `strongswan-<版本>-linux-{amd64,arm64}.tar.gz` | `charon`、`swanctl`、自带共享库的 soname 文件（如 `libstrongswan.so.0`、`libcharon.so.0`、`libvici.so.0`，以链接实际需要为准）、`polaris-build.json` |
| OpenVPN | `openvpn-v<版本>` | `openvpn-<版本>-linux-{amd64,arm64}.tar.gz` | `openvpn`、`polaris-build.json`（OpenSSL 静态链接后原则上无自带库；如有残余动态依赖按 strongSwan 同法带 soname 文件） |

布局约束（全部来自 §2 的 `extract()` 与运行时现实，构建线必须逐条满足）：

1. **扁平**：`extract()` 只按 basename 落文件，子目录会被拍平——产物内不许有子目录，所有文件平铺。
2. **不要符号链接**：解压只收常规文件，`libfoo.so → libfoo.so.0` 这类链接会被丢弃。只打包 soname 实体文件（`.so.0` 等），开发期 `.so` 链接不进产物；二进制链接期记录的 soname 就是 `.so.0`，运行期不需要 `.so`。
3. **自带库靠 `$ORIGIN` 找**：charon / swanctl / openvpn 以 `-Wl,-rpath,$ORIGIN` 链接，运行期在自身所在目录（即版本目录）找自带库，不写 `LD_LIBRARY_PATH`、不动系统库路径。这也让多版本目录并存天然隔离。
4. **清单文件 `polaris-build.json`**：记录上游版本、构建基线（如 `glibc-2.31`）、构建时间、插件清单摘要与最低 glibc 要求。用途：Agent 安装后预检（§5）与面板排障时一眼看到产物构成；charon 没有 `--version` 可问，版本真相以清单 + 目录名为准。
5. **校验**：资产 SHA-256 走 GitHub Release 资产的 digest 字段（`githubDigest` 现成路径），不另发 checksums 文件；构建 workflow 仍在 dist 目录生成 `checksums.txt` 随 Release 附带，供人工核验。

## 4. 构建线

新增两条 workflow（`.github/workflows/strongswan.yml`、`openvpn.yml`），骨架照 `singbox.yml`：`workflow_dispatch`（版本输入）+ workflow 文件变更时自触发；发布守卫 `github.repository_owner == 'cuijianzhuang'`；产物以 prerelease、`--latest=false` 发布，不占主 Release 的位置。与 sing-box 的关键区别：**版本不自动追上游最新**——VPN 守护进程的行为面（提议、插件、配置语义）比代理内核敏感，版本写死在 workflow 输入默认值里，升级 = 一条改默认值的 PR + 一次手动触发，评审与回滚都走现成流程（决策点 Q2 / Q3）。

### 4.1 构建基线

两个守护进程共用一个基线容器：**Debian bullseye（glibc 2.31）**，覆盖 Debian 11+ / Ubuntu 20.04+ / 同期及更新的衍生发行版。老于基线的节点（如 CentOS 7，glibc 2.17）在 Agent 预检阶段明确报错（§5），不静默失败——这是拿覆盖面换确定性的自觉取舍（决策点 Q1）。

双架构：amd64 与 arm64 **各用原生 runner**（arm64 用 GitHub 的 `ubuntu-24.04-arm` 标签，在基线容器内构建）。C 代码构建在 QEMU 模拟下慢 3–5 倍且偶发怪问题，原生 runner 把这条风险直接消掉；若实施时 arm 原生 runner 不可用，QEMU 兜底并接受时长（见 §4.5 估算）。

OpenSSL 由构建线从固定版本源码**静态编译**后链进两个守护进程（strongSwan 的 openssl 插件与 OpenVPN 共用同一份），不依赖基线容器自带的 OpenSSL 版本：加密栈的版本从此也由构建线钉死，安全更新走「升 OpenSSL 钉死版本 → 重建 → 发新内核版本」的既定节奏，不再看发行版脸色。

### 4.2 strongSwan 构建配方

- 源码：strongswan.org 官方 tarball（构建时校验其官方签名 / 哈希，workflow 内钉死）。
- 配置要点（configure 级别，具体参数实施时以该版本 `--help` 为准）：
  - `--enable-monolithic`：插件静态编入，不再有运行期插件目录与逐插件加载清单——事故二的根源（模块化加载靠外部片段枚举插件）在构建形态上被根除。
  - 前缀收敛到产物目录：`--prefix` 指向打包暂存区，`--with-…` 系列把 charon 的 pid / socket 目录钉回系统默认语义——**VICI socket 必须仍是 `/var/run/charon.vici`**（适配器 `vici.go` 写死此路径），构建后冒烟阶段实测断言（§4.4）。
  - 加密后端：openssl 插件为主（证书解析、RSA / EC、DH、AES-GCM），内置 aes / gcm / sha1 / sha2 / random / nonce / kdf 保留（体积小，避免单一后端决定全部算法可用性）。
  - 明确关掉：`stroke`（无 starter / ipsec.conf 面）、`pki` 等命令行工具不打包（证书全在面板侧签发，节点只需要 charon + swanctl 两个可执行文件）。
- **插件保留清单**（monolithic 的取舍依据，逐个对应现有渲染配置与代码路径；基线 = 该版本编译期默认清单做减法，下表是必须在的）：

| 插件 | 用途（代码依据） |
|---|---|
| `vici` | swanctl `--load-all` 下发连接 / 池 / 密钥；`meter.go` 的手写 VICI 客户端读 SA 与流量、停服 terminate |
| `kernel-netlink` | XFRM 策略 / SA 落宿主机内核（§9 的内核边界） |
| `socket-default` | UDP 500 / 4500 监听 |
| `pubkey` `x509` `pem` `pkcs1` `pkcs8` | IKEv2 服务端证书认证：证书与私钥经 VICI 加载后的解析链（`renderIKEv2` 的 pubkey + certs） |
| `eap-identity` `eap-mschapv2` | IKEv2 远程认证 `auth = eap-mschapv2`（`strongswan.go` 渲染原文），用户 VPN 凭据校验 |
| `xauth-generic` | XAUTH 入站的第二轮认证 `auth = xauth`（`ipsec.go`），密钥段 `xauth-*` |
| `nonce` `random` | IKE 必备关键特性（事故二里缺的就是这类：NONCE_GEN 不满足即初始化中止） |
| `aes` `gcm` `sha1` `sha2` `kdf` | 渲染提议的算法面：IKE `aes256-sha256-modp2048` 至兼容尾 `aes128-sha1-modp1024`、ESP `aes256gcm16-…`、IKEv1 / L2TP 的 3des / sha1 组合（DES 与 MD4 见下方门禁注记） |
| `openssl` | 主加密后端（证书 / 签名 / DH / GCM 的另一实现），与内置实现互为冗余 |
| `counters` 等默认小件 | 不点名：默认清单里与上述无关的小插件保留与否不影响功能，实施时以「默认清单 − 明确关掉项」为准，不逐个审计 |

- **已知雷区（构建门禁，不拍脑袋）**：MS-CHAPv2 依赖 MD4 + DES，IKEv1 / L2TP 提议含 3DES；OpenSSL 3 的默认 provider 不提供 MD4 / DES（在 legacy provider 里）。monolithic + 静态 OpenSSL 时这两个算法到底由谁提供（strongSwan 内置 `des` 插件、自带 MD4 实现、还是静态链入 legacy provider），**必须在 CI 冒烟里以真实握手或插件特性断言证明**（§4.4），证明不了就不许发布——这是把事故二的教训前移到构建线：插件集是否满足渲染配置，由 CI 回答，不由用户节点回答。

### 4.3 OpenVPN 构建配方

- 源码：OpenVPN 官方 tarball（GitHub `OpenVPN/openvpn` release，构建时校验官方哈希）。
- 配置要点：静态链入 §4.1 的 OpenSSL；关掉渲染配置用不上的组件——`--disable-lzo --disable-lz4`（面板渲染的 server.conf 与客户端文件不启用压缩）、`--disable-plugin-auth-pam`（认证走自有 auth 脚本 + management 口径，见 openvpn-module 设计）、`--disable-plugin-down-root`、pkcs11 与 systemd 集成关掉（进程由 Agent 的 `core.Process` 托管）；DCO 不启用（2.5+ 内置 sitnl 做路由，不依赖 iproute2；DCO 是 openvpn-module 已定的非目标）。
- 产物就是单个 `openvpn` 二进制（+ 清单）：`openvpnVersion()` 的 `--version` 解析与 ≥2.5 门控直接对它工作，tls-crypt-v2（2.5+）与 data-ciphers（AES-256-GCM / AES-128-GCM / CHACHA20-POLY1305，客户端文件已在用）由静态 OpenSSL 提供。

### 4.4 CI 冒烟门禁（发布前置，缺一不可）

两条构建线在 publish 步骤之前各跑一组冒烟，任何一条红就不发布（workflow 失败即无 Release，Agent 侧看到的仍是上一个好版本）：

1. **基线外运行**：产物解压到一个比基线新的干净环境（如 ubuntu-24.04 容器）与一个基线环境各跑一次，证明不是「只能在构建机上跑」。
2. **strongSwan 全协议加载**：用适配器同款自包含 `strongswan.conf` 启动 charon，再用产物里的 swanctl 对一份覆盖 IKEv2（pubkey + eap-mschapv2）/ L2TP（IKEv1 PSK 传输模式）/ XAUTH（psk + xauth、aggressive）的渲染样例配置 `--load-all`，断言：退出码 0、无 `critical plugin features` 不满足字样、`/var/run/charon.vici` 出现、`swanctl --list-conns` 能列出三条连接。EAP-MSCHAPv2 的 MD4 / DES 可用性在此以特性断言形式覆盖（§4.2 雷区）。
3. **OpenVPN 真启**：用面板同款渲染的 server.conf（测试证书现场签）启动产物 openvpn，断言进程存活且 management socket 对 `version` / `status` 有应答；`/dev/net/tun` 在 runner 上不可用时，接受「明确死于 tun 打开失败且日志可见」为通过（证明二进制与配置链是通的，tun 是宿主机边界，见 §9）。
4. **清单自洽**：`polaris-build.json` 的版本 / 基线字段与本次构建输入一致，SHA-256 与 dist 的 `checksums.txt` 对得上。

### 4.5 时长与体积估算（实施前量级判断，非承诺）

| 项 | amd64 原生 | arm64 原生 | 备注 |
|---|---|---|---|
| OpenSSL 静态构建 | ~4–6 分钟 | ~4–6 分钟 | 两条线共用同一钉死版本，可做成前置 job 产物复用 |
| strongSwan 全量构建 | ~8–12 分钟 | ~8–12 分钟 | monolithic 链接较慢；QEMU 兜底时 ×3–5 |
| OpenVPN 构建 | ~3–5 分钟 | ~3–5 分钟 | 单二进制， autotools 全量 |
| 产物大小 | strongSwan ~6–10 MB、OpenVPN ~2–4 MB（gz 后） | 同量级 | 与 sing-box 资产同量级，节点下载无压力 |

## 5. Agent 改造

- **`releaseFor` 新增两条**（`installer.go`）：`CoreStrongswan` → 本仓库 `strongswan-v<版本>` 的对应架构资产，`binary: "charon"`，digest 走 `githubDigest`；`CoreOpenVPN` → `openvpn-v<版本>`，`binary: "openvpn"`。兜底链：首批**不设** upstream fallback（strongSwan / OpenVPN 上游不发可直接用的同形态二进制，没有可兜底的对象）；失败语义就是安装失败、面板可见——与现有「无 digest 不装」的 fail-closed 一致。
- **`Ensure` / `Installed` 去特判**（迁移批，§7）：删掉 strongswan / openvpn 的 `"system"` 特判分支，两类内核与 xray 走同一条 `cores/{type}/{version}/` 路径；`BinPath` 现成映射不用改。
- **swanctl 同级解析**（`internal/core/strongswan`）：`loadAll` 现在走 PATH 找 swanctl；改为优先 charon 二进制同目录（即版本目录里的 swanctl），PATH 兜底（迁移期系统装的节点仍能用）。xl2tpd 的 PATH 查找不动（§8）。
- **能力位判据换源**（`internal/agent/vpn.go`）：`vpnIKEv2Supported` 改为「自建 strongSwan 已安装且 charon + swanctl 在版本目录里齐备」（迁移期：或系统路径齐备）；`openvpnSupported` 改为对已安装的自建二进制跑现有 `openvpnVersion()`（逻辑现成，换二进制来源）+ tun 检查；`vpnL2TPSupported` 在 IKEv2 判据之上仍要求 xl2tpd / pppd 在系统 PATH（§8 的分期如实写进判据，不假装 L2TP 已脱离系统包）。
- **glibc 预检**：解压完成后、翻 `current` 之前，Agent 读 `polaris-build.json` 的最低 glibc 要求与本机 `ldd --version` 比对，低于基线直接报「节点 glibc x.xx 低于产物基线 2.31」并保持旧版本不动。预检失败是一种明确失败，不是静默降级。
- **进程托管零改动**：charon 仍由 `core.Process` 以 `BinPath` + `STRONGSWAN_CONF` 启动（自包含配置在 #632 已落地）；OpenVPN 一入站一进程的形态不变。发行版自带单元的停用逻辑（`ensureStrongswan` / `ensureOpenVPN` 里的 disable 步骤）在迁移期保留——自建 charon 起来后，系统那份若被发行版单元拉活仍会抢 UDP 500/4500 与 VICI socket。

## 6. 面板改造

- `coreRepos` 加两行：`CoreStrongswan: {StatsBuildRepo, "strongswan-v"}`、`CoreOpenVPN: {StatsBuildRepo, "openvpn-v"}`（StatsBuildRepo 即本仓库常量，installer.go 已在用）。版本选择器、latest 解析、升级失败自动回退、回退 API 全部自动覆盖这两类内核，无新 API。
- `fallbackVersions` 加钉死兜底（GitHub 不可达时新节点仍有确定版本可装）：值与构建线首发版本一致，随构建线升版时同步改（决策点 Q2 / Q3）。
- `coreDefaultKeys` 可选加 `default_strongswan` / `default_openvpn` 设置键（与其余内核的默认版本设置体验对齐）；不加也能跑（走 latest 解析），建议加——VPN 内核的版本推进节奏应该比代理解耦更保守，默认钉死比追 latest 更合适，实施时二选一在 PR 里说明。
- 节点页内核卡：版本从 `vsystem` 变真实版本后既有 UI 直接显示，无前端改动；「已安装」列表从 `Installed()` 返回真实版本目录后，回退按钮（回退到 vX.Y.Z 的既有形态）对这两类内核自动可用。
- 文档同步（2026-12-15 规矩）：`docs/user-guide.md` 的 VPN 专题与故障排查里关于 apt 安装的条目，在迁移批里改写为二进制分发口径（exit 66 条目保留为历史成因并注明自建版本已根除），与代码同 PR 交付。

## 7. 迁移与共存

已用 apt 装好的节点（#632 后的包集）不能一夜切换，按下面的顺序平滑迁移，任何一步失败都停在旧状态、不影响在跑的隧道之外的新增连接（切换本身要重启 charon / openvpn 进程，存量隧道会断一次——与今天升版本重启内核的既有语义相同，运维预期一致）：

1. **共存期（批 2 / 批 3 内）**：`Ensure` 的解析顺序 = 自建版本目录优先、系统路径兜底。节点没装自建版时行为与今天完全一致（用系统 charon / openvpn），面板版本列仍显示 `system`。
2. **切换触发**：管理员在节点页给内核选自建版本（或默认版本设置生效后对账触发），Agent 下载校验、预检 glibc、翻 `current`，下一次进程（重）启动即用自建二进制；swanctl 随之切到同级解析。渲染配置、工作目录、VICI socket、证书落盘位置全不变，配置面零迁移。
3. **旧包处置**：**不自动卸载**。系统 strongSwan / OpenVPN 包留在节点上无害（发行版单元已被停用，不会自启抢端口），自动 apt remove 的风险（连带依赖、xl2tpd / ppp 被误卸）大于收益。手册里给一条可选的手工清理命令即可；唯一例外是 charon-systemd——它同样被单元停用压着，留着不碍事，文档注明不要手工启用它。
4. **逃生口**：共存期内把内核版本选回 `system` 即回 apt 路径（`Installed()` 的特判在共存期保留就是为了这个）。批 4 根据共存期实际回退次数再决定是否彻底摘除 apt 路径（决策点 Q5）。
5. **L2TP 的诚实标注**：迁走 charon 后，L2TP 仍依赖系统 xl2tpd / pppd——节点页与手册在过渡期如实标注「L2TP 附属程序仍为系统包」，能力位判据也照此（§5），不给用户造成「全部脱离系统包」的错觉。

## 8. L2TP 附属程序处置（xl2tpd / pppd）

单列一节的原因：这两个程序与 charon 不是一类东西，硬绑进首批会把构建线的风险面放大数倍。

- **xl2tpd**：单个小型 C 程序，依赖面薄（libpcap 可选、其余基本只有 libc）。技术上可以低成本打进 strongSwan 的 tarball 做第三个可执行文件，适配器 `syncL2TP` 的 PATH 查找改同级解析即可。**但它不是首批的失败来源**——这轮三次事故没有一次出在 xl2tpd 上。
- **pppd**：真正的硬骨头。它的插件目录按编译期路径找（`/usr/lib/pppd/<版本>/*.so`）、`chap-secrets` 被代码写死在 `/etc/ppp/chap-secrets`（适配器里 `chapSecretsPath` 的注释写得很清楚：pppd 没有改这个路径的选项）、ip-up / ip-down 钩子在 `/etc/ppp`（计量钩子 `installPPPHooks` 就装在这里）、还要宿主机内核的 ppp_generic 模块。二进制化 pppd 等于要么整棵插件树跟着搬家且逐项验证路径覆盖，要么接受一半文件仍落在 `/etc/ppp`——后者说明它本来就是系统形态的程序，强行搬运的收益（L2TP 是老设备 / 路由器兼容面，优先级在 IKEv2 / OpenVPN 之后）撑不起这个成本。
- **分期建议**：首批只二进制化 charon + swanctl 与 openvpn；xl2tpd / pppd 维持 apt（包名 `xl2tpd`、`ppp` 在 Debian 各代际稳定，没有发生过 strongSwan 式的拆分漂移，风险等级不同）。后续若真机证明 xl2tpd 也出问题，单独一小批把它打进 strongSwan tarball（半天量级）；pppd 维持系统包作为**长期口径**写进文档，不再反复评估。

## 9. 风险与边界

- **glibc 基线选错的表现**：产物在老节点上是动态链接器直接拒绝（`version 'GLIBC_2.xx' not found`），进程根本起不来——这正是 §5 预检要拦在翻 `current` 之前的原因：拦住了就是一条面板红字，拦不住就是又一次「内核无法启动」。基线取 bullseye（2.31）是覆盖面与构建便利的平衡点；若将来真出现大批 CentOS 7 类节点需求，解法是加一条更老基线的构建变体，不是把基线无限下探。
- **内核能力仍是宿主机的**：二进制化只解决用户态程序分发。IPsec 仍要宿主机内核的 XFRM、OpenVPN / L2TP 仍要 `/dev/net/tun` 与 ppp 模块、NAT 仍要 iptables / nft 可用——这些检查（tun 检测、能力位 fail-closed）全部保留，构建线再完美也替代不了节点内核。手册口径不变：能力位不广告就是不支持，不静默降级。
- **下载可达性**：与现有内核同源（本仓库 Release）同策（直连 → 镜像前缀 → 面板 Relay），没有新增暴露面；多一条心智负担是 Release 清理策略——自建内核 Release 与面板 Release 共享同一命名空间，清理范围必须严格隔离：主发版线的 prune 只按面板版本标签形态（`v<semver>`）计数与删除，保留最近 10 个面板版本，内核产物（`sing-box-v*` / `strongswan-v*` / `openvpn-v*` / `mihomo-v*`）一律不计数、不删除。**这一条曾按「共享命名空间、设计上接受」落地，结果 prune 把 sing-box-v\* 预发布删光，节点升 sing-box 1.14.9 时拿不到自建版、回退官方二进制（无 with_v2ray_api）被 Snell 逐用户计费校验拒绝回滚——共享口径已被事故推翻，现行口径为按标签隔离。** 内核产物自身的清理由各自构建线负责（重跑即按版本重建/覆盖）。
- **mirror 同步**：构建 Release 与 tag 会经现有 mirror 同步到 PolarisPanelOrg/Polaris（release 资产在同步范围内，`mirror.yml` 的 workflow_run 触发列表实施时加上两条新构建线）；Agent 永远只从主仓库（cuijianzhuang/Polaris）下载，镜像仓的副本只是组织侧留存，不产生双源不一致问题——与 sing-box 构建的现状完全一致。
- **构建线维护成本**：多两条 workflow 与一个 OpenSSL 钉死版本。日常成本只在升版时发生（改输入、看冒烟、发版）；真正的长期成本是上游安全公告的跟进——strongSwan / OpenVPN 出 CVE 时要有人走一遍升版流程。这与 sing-box / mihomo 自建构建的既有负担同类，不新增机制，只新增条目。
- **monolithic 的代价**：插件静态编入后单二进制体积变大（估算见 §4.5）、不能单独换某个插件；换来的是插件集在构建期完全确定。对面板这种「配置由自己渲染、插件需求封闭」的场景，确定性远比可插拔重要——事故二已经证明运行期插件枚举是纯粹的负债。

## 10. 实现分批

每批独立 PR、测试通过才提交；批 1 合并前不对外宣称任何节点行为变化（该批对用户不可见）。

- **批 1（构建线）**：两条 workflow + OpenSSL 静态构建前置 + §4.4 冒烟门禁全套；产物以 prerelease 形式上线。用一台测试节点手工解压验证：charon 以适配器同款配置起得来、swanctl 三协议 `--load-all` 过、openvpn 真启过管理口。**不动 Agent 与面板任何代码。**
- **批 2（strongSwan 切换）**：`releaseFor` 新增 strongswan 条目；swanctl 同级解析；能力位判据换源（共存期双路）；glibc 预检；`coreRepos` / `fallbackVersions` 登记；`Installed()` 共存期保留 `system`。真机验收：东京节点（事故现场）切自建版本后 IKEv2 真机连通 + 计量入账。
- **批 3（OpenVPN 切换）**：`releaseFor` 新增 openvpn 条目；`openvpnSupported` 换源；面板登记同批带上。真机验收：OpenVPN 签发 → 下载 → 导入 → 连接 → 计量 → 吊销闭环（沿用 openvpn-module 的验收清单）。
- **批 4（迁移收尾与文档）**：全网节点默认版本切到自建版本后的观察期结束，摘除 `Installed()` 的 `system` 特判与 `ensure*` 的 apt 兜底（或按决策点 Q5 的结论保留）；`docs/user-guide.md` VPN 专题与故障排查改写为二进制分发口径；L2TP「附属程序仍为系统包」的标注落进手册与节点页提示。

## 11. 待拍板问题（每项给建议值）

- **Q1 构建基线选哪个？** 建议 **Debian bullseye 容器（glibc 2.31）统一基线**，双守护进程共用。备选 musl 全静态（Alpine）：覆盖面更广，但 strongSwan 在 musl 上的构建与插件行为要另开一条验证线，两个守护进程共用一条 glibc 基线的心智成本最低；覆盖不了的老节点由预检明确拒绝（§9）。
- **Q2 strongSwan 固定哪个版本？** 建议 **实施时最新稳定 6.x**（撰稿时为 6.2.0，2026-12-07 发布；渲染配置自 5.9 起的 swanctl 语义在 6.x 连续，CI 冒烟的样例配置就是兼容性证明），且**版本钉死在 workflow 输入里、人工升版**，不学 sing-box 自动追最新——VPN 守护进程要的是可预测。
- **Q3 OpenVPN 固定哪个版本？** 建议 **2.6 线最新补丁**（撰稿时 2.6.22）：与当前各发行版包的行为面最接近（节点现跑的多半就是 2.6），客户端兼容已由真机验证过；2.7 线（撰稿时 2.7.10）留待后续专项评估再升，不在首批同时换大版本与换分发形态——一次只变一个变量。
- **Q4 产物托管放哪？** 建议 **本仓库独立 Release（`strongswan-v*` / `openvpn-v*`，prerelease）**，与 sing-box / mihomo 自建构建同构。不建议塞进主面板 Release 的资产：内核升版节奏与面板发版解耦，且主 Release 已有「只留最近 10 个」的清理策略，混在一起会让面板回退版本与内核资产互相干扰。
- **Q5 apt 路径保留还是移除？** 建议 **共存期保留为兜底**（`Ensure` 自建优先、系统兜底，`system` 可选回），**批 4 视回退使用情况再定摘除**；xl2tpd / ppp 的 apt 安装逻辑无论 Q5 结论如何都保留（§8）。
- **Q6 xl2tpd 要不要顺手打进 strongSwan tarball？** 建议**首批不做**：它没出过事，首批只动 charon + swanctl，把变量收敛到最小；后续单开小批评估（§8）。
- **Q7 strongSwan 加密后端怎么定？** 建议 **openssl 插件为主 + 内置 aes/gcm/sha 保留**，OpenSSL 静态链入（与 OpenVPN 共用钉死版本）；**发布前置条件**是 §4.4 冒烟证明 MD4 / DES（MS-CHAPv2 与 3DES 提议的命脉）确实可用——证明不了就先补 strongSwan 内置 `des` 等提供方再发布，不许带病上线。
- **Q8 VICI socket 路径怎么办？** 建议 **构建时钉回 `/var/run/charon.vici`**（发行版默认语义），适配器零改动；备选是把 socket 改到工作目录并改 `vici.go` 的写死路径——多动一处代码、多一份存量节点切换时的状态不一致风险，不值得。
