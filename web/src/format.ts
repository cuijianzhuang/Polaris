import type { CoreType, Inbound, Protocol, Security, Transport } from './types'
import { t } from './i18n'

export function bytes(n: number | undefined | null): string {
  if (!n) return '0 B'
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  let i = 0
  let v = n
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++ }
  return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(v >= 10 ? 1 : 2)} ${u[i]}`
}

export function bps(n: number | undefined): string {
  if (!n) return '0'
  if (n >= 1e9) return (n / 1e9).toFixed(2) + ' Gbps'
  if (n >= 1e6) return (n / 1e6).toFixed(1) + ' Mbps'
  if (n >= 1e3) return (n / 1e3).toFixed(0) + ' Kbps'
  return n + ' bps'
}

export function ago(iso?: string | null): string {
  if (!iso) return '—'
  const s = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000)
  if (s < 60) return t('{n} 秒前', { n: Math.round(s) })
  if (s < 3600) return t('{n} 分钟前', { n: Math.round(s / 60) })
  if (s < 86400) return t('{n} 小时前', { n: Math.round(s / 3600) })
  return t('{n} 天前', { n: Math.round(s / 86400) })
}

export function date(iso?: string | null): string {
  if (!iso) return '—'
  const d = new Date(iso)
  const p = (x: number) => String(x).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

export function datetime(iso?: string | null): string {
  if (!iso) return '—'
  const d = new Date(iso)
  const p = (x: number) => String(x).padStart(2, '0')
  return `${date(iso)} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

export function daysLeft(iso?: string | null): number | null {
  if (!iso) return null
  return Math.ceil((new Date(iso).getTime() - Date.now()) / 86400000)
}

export function uptime(sec?: number): string {
  if (!sec) return '—'
  const d = Math.floor(sec / 86400)
  if (d > 0) return t('{n} 天', { n: d })
  const h = Math.floor(sec / 3600)
  if (h > 0) return t('{n} 小时', { n: h })
  return t('{n} 分钟', { n: Math.floor(sec / 60) })
}

export const coreLabel: Record<string, string> = {
  xray: 'Xray-core', singbox: 'sing-box', mihomo: 'mihomo', hysteria: 'Hysteria2', forwarder: t('转发器 (realm)'), gost: 'GOST', caddy: t('Caddy 回源'), auto: t('自动'),
  strongswan: 'strongSwan', openvpn: 'OpenVPN', wireguard: 'WireGuard',
}
export const coreShort: Record<string, string> = { xray: 'Xray', singbox: 'sing-box', mihomo: 'mihomo', hysteria: 'Hy2', forwarder: 'realm', gost: 'GOST', caddy: 'Caddy', auto: 'auto', strongswan: 'strongSwan', openvpn: 'OpenVPN', wireguard: 'WireGuard' }
export const coreColor: Record<string, string> = { xray: '#0E7490', singbox: '#6D28D9', mihomo: '#B45309', hysteria: '#15803D', forwarder: '#5B6470', gost: '#9333EA', strongswan: '#0F7668', openvpn: '#B45309', wireguard: '#0E7490' }

export const protoLabel: Record<Protocol, string> = {
  vless: 'VLESS', vmess: 'VMess', trojan: 'Trojan', shadowsocks: 'SS 2022', hysteria2: 'Hysteria2', tuic: 'TUIC v5',
  anytls: 'AnyTLS', snell: 'Snell', shadowtls: 'ShadowTLS', naive: 'Naive', socks: 'SOCKS', http: 'HTTP',
  ikev2: 'IKEv2', l2tp: 'L2TP/IPsec', ipsec: 'IPsec (XAUTH)', openvpn: 'OpenVPN', wireguard: 'WireGuard',
}
export const transLabel: Record<Transport, string> = { tcp: 'TCP', ws: 'WS', grpc: 'gRPC', httpupgrade: 'HTTPUpgrade', xhttp: 'XHTTP', kcp: 'mKCP', quic: 'QUIC', udp: 'UDP' }
export const secLabel: Record<Security, string> = { none: t('无'), tls: 'TLS', reality: 'REALITY' }

export function inboundSummary(i: Pick<Inbound, 'protocol' | 'transport' | 'security'>): string {
  const p = protoLabel[i.protocol.type] + (i.protocol.flow ? ' + Vision' : '')
  return `${p} · ${transLabel[i.transport.type] ?? i.transport.type} · ${secLabel[i.security.type] ?? i.security.type}`
}

// dispatchBlockText turns the panel's machine-readable dispatch
// block code (store.Inbound.dispatchBlock, set when the spec builder
// holds a VPN inbound back) into the localised reason shown next to
// the inbound and on the node's core card.
export function dispatchBlockText(block: string): string {
  if (block.startsWith('feature:')) {
    const feature = block.slice('feature:'.length)
    switch (feature) {
      case 'vpn-openvpn-v1':
        return t('节点未上报 {feature} 能力（需要可用的 OpenVPN ≥ 2.5 与 /dev/net/tun）', { feature })
      case 'vpn-openvpn-dco-v1':
        return t('节点未上报 {feature} 能力（需要节点内核已加载 DCO 模块（主线 ovpn 配 OpenVPN 2.7+，或 ovpn_dco_v2 配 2.6），DCO 入站不会下发到无此模块的节点）', { feature })
      case 'vpn-ikev2-v1':
        return t('节点未上报 {feature} 能力（需要可用的 strongSwan：自建版或系统 charon + swanctl）', { feature })
      case 'vpn-l2tp-v1':
        return t('节点未上报 {feature} 能力（需要 strongSwan 以及 xl2tpd、pppd 系统包）', { feature })
      case 'vpn-wireguard-v1':
        return t('节点未上报 {feature} 能力（需要节点内核已加载 wireguard 模块，或 wireguard-go 与 /dev/net/tun 就位）', { feature })
      default:
        return t('节点未上报 {feature} 能力', { feature })
    }
  }
  switch (block) {
    case 'cert':
      return t('入站未绑定证书或证书材料缺失')
    case 'psk':
      return t('入站缺少预共享密钥（PSK）')
    case 'tlskey':
      return t('入站缺少 tls-crypt 服务器密钥（编辑并保存入站可重新生成）')
    case 'wgkey':
      return t('入站缺少 WireGuard 服务器密钥对（编辑并保存入站可重新生成）')
    case 'protocol':
      return t('入站协议与所属内核不匹配')
    default:
      return block
  }
}

export function portLabel(i: Pick<Inbound, 'port' | 'network'>): string {
  if (i.network === 'udp') return `${i.port}/udp`
  return String(i.port)
}

export function coreTagClass(c: CoreType | string): string {
  return c === 'xray' ? 'tag xray' : c === 'singbox' ? 'tag singbox' : c === 'mihomo' ? 'tag warn' : 'tag'
}

export const nodeStatus: Record<string, { label: string; color: string; cls: string }> = {
  online: { label: t('在线'), color: 'var(--ok)', cls: 'ok' },
  syncing: { label: t('同步中'), color: 'var(--warn)', cls: 'warn' },
  error: { label: t('应用失败'), color: 'var(--bad)', cls: 'bad' },
  offline: { label: t('离线'), color: 'var(--bad)', cls: 'bad' },
  pending: { label: t('待接入'), color: 'var(--faint)', cls: 'off' },
}

export const userStatus: Record<string, { label: string; cls: string }> = {
  active: { label: t('正常'), cls: 'ok' },
  limited: { label: t('已超额'), cls: 'bad' },
  expired: { label: t('已到期'), cls: 'bad' },
  disabled: { label: t('已禁用'), cls: 'off' },
}

export function isOnline(iso?: string | null): boolean {
  return !!iso && Date.now() - new Date(iso).getTime() < 120000
}

export const GB = 1024 ** 3

// netUsed is a node's cycle traffic as its provider bills it.
export function netUsed(n: { netMode?: string; netRx?: number; netTx?: number; netOffset?: number }): number {
  const rx = n.netRx ?? 0, tx = n.netTx ?? 0
  const v = n.netMode === 'up' ? tx : n.netMode === 'down' ? rx : n.netMode === 'max' ? Math.max(rx, tx) : rx + tx
  return v + (n.netOffset ?? 0)
}

export function flag(code?: string): string {
  const c = code?.trim().toUpperCase() ?? ''
  if (!/^[A-Z]{2}$/.test(c)) return ''
  return String.fromCodePoint(0x1f1e6 + c.charCodeAt(0) - 65, 0x1f1e6 + c.charCodeAt(1) - 65)
}

export function errMsg(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

// coreInstalling: the core waits for its install. Older agents never report
// cores without inbounds, so a node that applied its latest revision counts
// its cores as installed.
export function coreInstalling(c: { status: string }, n: { connected: boolean; appliedRev: number; desiredRev: number; progress?: { active: boolean } | null }): boolean {
  return c.status === 'installing' && !(n.connected && n.appliedRev >= n.desiredRev && !n.progress?.active)
}
