// S+ inbound presets: one-click fills for the strongest protocol
// combinations of each core (design: the 2026-12 S+ matrix). A preset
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
