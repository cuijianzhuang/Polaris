// Inbound presets: one-click fills for the strongest protocol
// combinations of each core (design: the 2026-12 S+ matrix) plus a
// common template for every remaining protocol, VPN included. A preset
// only fills the editor draft — REALITY keys / shortIds still come from
// the normal save path, ECH keys auto-generate at save time from the
// SNI, and the two key materials that live in the draft itself (VLESS
// Encryption, REALITY ML-DSA-65) are generated through /tools/* by the
// picker component before it applies the preset.
import type { CapSet, CoreType, ProtocolSpec, SecuritySpec, TransportSpec } from './types'

export interface InboundPreset {
  id: string
  core: CoreType
  name: string
  desc: string
  // Capability features (CapSet.features) the node's core must report.
  features: string[]
  // VLESS Encryption authentication to generate via /tools/vlessenc.
  encAuth?: 'x25519' | 'mlkem768'
  // Generate a REALITY ML-DSA-65 key pair via /tools/mldsa65.
  mldsa65?: boolean
  protocol: ProtocolSpec
  transport: TransportSpec
  security: SecuritySpec
}

// The panel's default REALITY target (SNI pool default since #498).
const REALITY_WIKIPEDIA = { realityDest: 'www.wikipedia.org:443', realityServerNames: ['www.wikipedia.org'] }

// DNS pushed to remote-access VPN clients by the VPN templates.
const VPN_DNS = ['1.1.1.1', '8.8.8.8']

export const INBOUND_PRESETS: InboundPreset[] = [
  {
    id: 'xray-enc-reality-mldsa65', core: 'xray',
    name: 'VLESS ENC + REALITY + ML-DSA-65',
    desc: '后量子组合：ML-KEM-768 认证的 VLESS Encryption + REALITY 的 ML-DSA-65 签名；目标站证书链需 ≥ 约 3.5 KB', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['vless-encryption', 'reality-mldsa65'], encAuth: 'mlkem768', mldsa65: true,
    protocol: { type: 'vless' }, transport: { type: 'tcp' }, security: { type: 'reality', ...REALITY_WIKIPEDIA },
  },
  {
    id: 'xray-enc-reality-vision', core: 'xray',
    name: 'VLESS ENC + REALITY + Vision',
    desc: 'VLESS Encryption（X25519 认证）+ REALITY + xtls-rprx-vision 流控', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['vless-encryption'], encAuth: 'x25519',
    protocol: { type: 'vless', flow: 'xtls-rprx-vision' }, transport: { type: 'tcp' }, security: { type: 'reality', ...REALITY_WIKIPEDIA },
  },
  {
    id: 'xray-enc-xhttp-reality', core: 'xray',
    name: 'VLESS ENC + XHTTP + REALITY',
    desc: 'VLESS Encryption（X25519 认证）+ XHTTP 传输 + REALITY', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['vless-encryption'], encAuth: 'x25519',
    protocol: { type: 'vless' }, transport: { type: 'xhttp' }, security: { type: 'reality', ...REALITY_WIKIPEDIA },
  },
  {
    id: 'xray-enc-xhttp-tls-ech', core: 'xray',
    name: 'VLESS ENC + XHTTP + TLS + ECH',
    desc: 'VLESS Encryption（X25519 认证）+ XHTTP + TLS；ECH 加密真实 SNI，密钥保存时按 SNI 自动生成', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['vless-encryption', 'tls-ech'], encAuth: 'x25519',
    protocol: { type: 'vless' }, transport: { type: 'xhttp' }, security: { type: 'tls', ech: true },
  },
  {
    id: 'xray-enc-xhttp-h3', core: 'xray',
    name: 'VLESS ENC + XHTTP + H3',
    desc: 'VLESS Encryption（X25519 认证）+ XHTTP over QUIC（ALPN h3）；该端口实际为 UDP 监听', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['vless-encryption'], encAuth: 'x25519',
    protocol: { type: 'vless' }, transport: { type: 'xhttp' }, security: { type: 'tls', alpn: ['h3'] },
  },
  {
    id: 'sb-anytls-tls', core: 'singbox',
    name: 'AnyTLS + TLS',
    desc: 'AnyTLS + TLS 1.3；X25519MLKEM768 由新版内核在握手时默认协商，无需设置', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'anytls' }, transport: { type: 'tcp' }, security: { type: 'tls' },
  },
  {
    id: 'sb-anytls-tls-ech', core: 'singbox',
    name: 'AnyTLS + TLS + ECH',
    desc: 'AnyTLS + TLS；ECH 加密真实 SNI，密钥保存时按 SNI 自动生成', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['tls-ech'],
    protocol: { type: 'anytls' }, transport: { type: 'tcp' }, security: { type: 'tls', ech: true },
  },
  {
    id: 'sb-naive-h2', core: 'singbox',
    name: 'Naive + TLS（H2）',
    desc: 'NaiveProxy 监听走 HTTP/2；H3 只有客户端 Cronet 支持，sing-box 监听器不支持，故不提供', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'naive' }, transport: { type: 'tcp' }, security: { type: 'tls' },
  },
  {
    id: 'mh-enc-reality', core: 'mihomo',
    name: 'VLESS ENC + REALITY',
    desc: 'mihomo 的 VLESS Encryption（X25519 认证）+ REALITY', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['vless-encryption'], encAuth: 'x25519',
    protocol: { type: 'vless' }, transport: { type: 'tcp' }, security: { type: 'reality', ...REALITY_WIKIPEDIA },
  },
  {
    id: 'mh-enc-xhttp-reality', core: 'mihomo',
    name: 'VLESS ENC + XHTTP + REALITY',
    desc: 'mihomo 的 VLESS Encryption（X25519 认证）+ XHTTP + REALITY', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['vless-encryption'], encAuth: 'x25519',
    protocol: { type: 'vless' }, transport: { type: 'xhttp' }, security: { type: 'reality', ...REALITY_WIKIPEDIA },
  },
  {
    id: 'mh-enc-xhttp-tls-ech', core: 'mihomo',
    name: 'VLESS ENC + XHTTP + TLS + ECH',
    desc: 'mihomo 的 VLESS Encryption（X25519 认证）+ XHTTP + TLS；ECH 加密真实 SNI，密钥保存时按 SNI 自动生成', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['vless-encryption', 'tls-ech'], encAuth: 'x25519',
    protocol: { type: 'vless' }, transport: { type: 'xhttp' }, security: { type: 'tls', ech: true },
  },
  {
    id: 'mh-anytls-tls-ech', core: 'mihomo',
    name: 'AnyTLS + TLS + ECH',
    desc: 'mihomo 的 AnyTLS + TLS；ECH 加密真实 SNI，密钥保存时按 SNI 自动生成', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: ['tls-ech'],
    protocol: { type: 'anytls' }, transport: { type: 'tcp' }, security: { type: 'tls', ech: true },
  },
  {
    id: 'xray-vless-reality-vision', core: 'xray',
    name: 'VLESS + REALITY + Vision',
    desc: '最常用的自建组合：VLESS + REALITY + xtls-rprx-vision 流控；REALITY 密钥保存时自动生成', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'vless', flow: 'xtls-rprx-vision' }, transport: { type: 'tcp' }, security: { type: 'reality', ...REALITY_WIKIPEDIA },
  },
  {
    id: 'xray-vless-ws-tls', core: 'xray',
    name: 'VLESS + WS + TLS',
    desc: '可套 CDN 的常用组合：VLESS over WebSocket + TLS', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'vless' }, transport: { type: 'ws' }, security: { type: 'tls' },
  },
  {
    id: 'xray-trojan-tls', core: 'xray',
    name: 'Trojan + TLS',
    desc: 'Trojan over TCP + TLS，流量伪装成普通 HTTPS', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'trojan' }, transport: { type: 'tcp' }, security: { type: 'tls' },
  },
  {
    id: 'xray-vmess-ws-tls', core: 'xray',
    name: 'VMess + WS + TLS',
    desc: '经典兼容组合：VMess over WebSocket + TLS，老客户端可用', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'vmess' }, transport: { type: 'ws' }, security: { type: 'tls' },
  },
  {
    id: 'xray-ss2022', core: 'xray',
    name: 'Shadowsocks 2022',
    desc: 'SS 2022-blake3-aes-128-gcm；每个用户自动生成对应长度的 PSK', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'shadowsocks', method: '2022-blake3-aes-128-gcm' }, transport: { type: 'tcp' }, security: { type: 'none' },
  },
  {
    id: 'xray-socks', core: 'xray',
    name: 'SOCKS5',
    desc: 'SOCKS5 代理监听（已允许 UDP）；无传输加密，建议只授权给指定用户', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'socks', udp: true }, transport: { type: 'tcp' }, security: { type: 'none' },
  },
  {
    id: 'xray-http', core: 'xray',
    name: 'HTTP Proxy',
    desc: 'HTTP 代理监听；无传输加密，建议只授权给指定用户', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'http' }, transport: { type: 'tcp' }, security: { type: 'none' },
  },
  {
    id: 'sb-vless-reality-vision', core: 'singbox',
    name: 'VLESS + REALITY + Vision',
    desc: 'sing-box 的 VLESS + REALITY + xtls-rprx-vision 流控；REALITY 密钥保存时自动生成', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'vless', flow: 'xtls-rprx-vision' }, transport: { type: 'tcp' }, security: { type: 'reality', ...REALITY_WIKIPEDIA },
  },
  {
    id: 'sb-hysteria2', core: 'singbox',
    name: 'Hysteria2',
    desc: 'Hysteria2（QUIC）+ TLS；弱网与高延迟线路表现好', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'hysteria2' }, transport: { type: 'quic' }, security: { type: 'tls' },
  },
  {
    id: 'sb-tuic', core: 'singbox',
    name: 'TUIC v5',
    desc: 'TUIC v5（QUIC）+ TLS；拥塞控制 BBR', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'tuic', congestionControl: 'bbr' }, transport: { type: 'quic' }, security: { type: 'tls' },
  },
  {
    id: 'sb-ss2022', core: 'singbox',
    name: 'Shadowsocks 2022',
    desc: 'sing-box 的 SS 2022-blake3-aes-128-gcm；每个用户自动生成对应长度的 PSK', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'shadowsocks', method: '2022-blake3-aes-128-gcm' }, transport: { type: 'tcp' }, security: { type: 'none' },
  },
  {
    id: 'sb-shadowtls', core: 'singbox',
    name: 'ShadowTLS',
    desc: 'ShadowTLS 借真实站点的 TLS 握手做伪装；内层入站标签填一个 SS 2022 入站', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'shadowtls', handshakeServer: 'www.microsoft.com:443' }, transport: { type: 'tcp' }, security: { type: 'none' },
  },
  {
    id: 'sb-snell', core: 'singbox',
    name: 'Snell',
    desc: 'Snell 多用户 userkey 模式；每个用户独立密钥，授权变更会重载内核', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'snell' }, transport: { type: 'tcp' }, security: { type: 'none' },
  },
  {
    id: 'hy-hysteria2', core: 'hysteria',
    name: 'Hysteria2',
    desc: '官方 Hysteria2 服务端（QUIC）+ TLS；弱网与高延迟线路表现好', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'hysteria2' }, transport: { type: 'quic' }, security: { type: 'tls' },
  },
  {
    id: 'mh-vless-reality-vision', core: 'mihomo',
    name: 'VLESS + REALITY + Vision',
    desc: 'mihomo 的 VLESS + REALITY + xtls-rprx-vision 流控；REALITY 密钥保存时自动生成', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'vless', flow: 'xtls-rprx-vision' }, transport: { type: 'tcp' }, security: { type: 'reality', ...REALITY_WIKIPEDIA },
  },
  {
    id: 'mh-trojan-tls', core: 'mihomo',
    name: 'Trojan + TLS',
    desc: 'mihomo 的 Trojan over TCP + TLS，流量伪装成普通 HTTPS', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'trojan' }, transport: { type: 'tcp' }, security: { type: 'tls' },
  },
  {
    id: 'mh-vmess-ws-tls', core: 'mihomo',
    name: 'VMess + WS + TLS',
    desc: 'mihomo 的经典兼容组合：VMess over WebSocket + TLS', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'vmess' }, transport: { type: 'ws' }, security: { type: 'tls' },
  },
  {
    id: 'mh-hysteria2', core: 'mihomo',
    name: 'Hysteria2',
    desc: 'mihomo 的 Hysteria2（QUIC）+ TLS；弱网与高延迟线路表现好', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'hysteria2' }, transport: { type: 'quic' }, security: { type: 'tls' },
  },
  {
    id: 'mh-tuic', core: 'mihomo',
    name: 'TUIC v5',
    desc: 'mihomo 的 TUIC v5（QUIC）+ TLS；拥塞控制 BBR', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'tuic', congestionControl: 'bbr' }, transport: { type: 'quic' }, security: { type: 'tls' },
  },
  {
    id: 'mh-ss2022', core: 'mihomo',
    name: 'Shadowsocks 2022',
    desc: 'mihomo 的 SS 2022-blake3-aes-128-gcm；每个用户自动生成对应长度的 PSK', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'shadowsocks', method: '2022-blake3-aes-128-gcm' }, transport: { type: 'tcp' }, security: { type: 'none' },
  },
  {
    id: 'sw-ikev2', core: 'strongswan',
    name: 'IKEv2',
    desc: 'IKEv2 远程接入：地址池 10.9.0.0/24、下发 DNS 1.1.1.1 / 8.8.8.8；默认用域名证书，专线只有 IP 时再勾面板自签证书', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'ikev2', vpnPoolV4: '10.9.0.0/24', vpnDns: VPN_DNS }, transport: { type: 'udp' }, security: { type: 'tls' },
  },
  {
    id: 'sw-l2tp', core: 'strongswan',
    name: 'L2TP/IPsec',
    desc: 'L2TP/IPsec 远程接入：地址池 10.10.0.0/24；PSK 是节点级共享密钥、在节点上维护，模板不带密钥', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'l2tp', vpnPoolV4: '10.10.0.0/24', vpnDns: VPN_DNS }, transport: { type: 'udp' }, security: { type: 'none' },
  },
  {
    id: 'sw-ipsec-xauth', core: 'strongswan',
    name: 'IPsec (XAUTH)',
    desc: 'IKEv1 + XAUTH（iOS 系统里的「IPSec」类型）：地址池 10.11.0.0/24；组名留空走主模式，需要组 PSK 时再填', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'ipsec', vpnPoolV4: '10.11.0.0/24', vpnDns: VPN_DNS }, transport: { type: 'udp' }, security: { type: 'none' },
  },
  {
    id: 'ovpn-udp-certpass', core: 'openvpn',
    name: 'OpenVPN',
    desc: 'OpenVPN（UDP）+ 证书与密码双重认证：地址池 10.12.0.0/24；用户在用户中心下载 .ovpn 即可连接', // i18n-ignore: translated via t(p.desc) in InboundPresets.tsx
    features: [],
    protocol: { type: 'openvpn', vpnPoolV4: '10.12.0.0/24', vpnDns: VPN_DNS, ovpnMode: 'certpass' }, transport: { type: 'udp' }, security: { type: 'none' },
  },
]

// presetAvailable reports whether the node's capability sets for the
// preset's core carry the exact protocol × transport × security combo
// and every required feature.
export function presetAvailable(p: InboundPreset, caps: CapSet[]): boolean {
  const scoped = caps.filter((c) => c.core === p.core)
  if (!scoped.length) return false
  const combo = scoped.some((c) => c.combos?.some((x) =>
    x.protocol === p.protocol.type && x.transport === p.transport.type && x.security === p.security.type))
  if (!combo) return false
  return p.features.every((f) => scoped.some((c) => c.features?.includes(f)))
}

// presetsFor lists the presets shown for the editor's selected core.
export function presetsFor(core: CoreType, caps: CapSet[]): InboundPreset[] {
  return INBOUND_PRESETS.filter((p) => p.core === core && presetAvailable(p, caps))
}
