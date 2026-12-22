import './Inbound.css'
import SnellSetup from '../components/SnellSetup'
import {GlassButton, GlassFieldInput, GlassSelectField} from '../components/glass'
import { AIInbound } from '../components/AIAssistant'
import OutboundIPField from '../components/OutboundIPField'
import RelayManager, { RelayAccessFields } from '../components/RelayManager'
import { useEffect, useMemo, useRef, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { Icon } from '../components/Icons'
import { CloneModal, ImportInboundModal } from '../components/InboundTools'
import { downloadJSON } from '../components/UserTools'
import { del, download, get, post, put } from '../api'
import { useNodes } from '../App'
import InboundFields, { normalizeDraft, type InboundDraft } from '../components/InboundFields'
import { Drawer, Empty, Field, Modal, PageHeader, Switch, Toolbar, useAction, useConfirm, useLoad, useToast, Section, useUndo } from '../components/ui'
import { bytes, coreLabel, coreShort, coreTagClass, dispatchBlockText, errMsg, inboundSummary, portLabel } from '../format'
import type { TagTrafficRow } from '../components/TagTraffic'
import type { CapSet, CDNCheck, CDNProfile, Certificate, Chain, CoreType, Endpoint, Fallback, Group, Inbound, InboundHealth, MuxGroup, Node, Outbound } from '../types'
import { t, tr } from '../i18n'
import { cdnClientPort, cdnOriginTLSAt, cdnOriginPort, cdnPorts, cdnScheme } from '../cdn'

const emptyDraft = (): InboundDraft => ({
  core: 'xray',
  protocol: { type: 'vless', flow: 'xtls-rprx-vision' },
  transport: { type: 'tcp' },
  security: { type: 'reality', realityDest: 'www.wikipedia.org:443' },
  sniffing: { enabled: true },
})

// The drawer's tag naming convention for a draft combo: the protocol,
// then the security layer on TCP, else the transport — vless + reality
// becomes "vless-reality", trojan + ws becomes "trojan-ws".
const autoInboundTag = (d: InboundDraft) => `${d.protocol.type}-${d.transport.type === 'tcp' ? d.security.type : d.transport.type}`

function Endpoints({ inbound, onChanged, onPendingChange, onManageRelay, relayVersion }: { inbound: Inbound; onChanged: () => void; onPendingChange: (pending: boolean) => void; onManageRelay: () => void; relayVersion: number }) {
  const { nodes } = useNodes()
  const confirmEndpoint = useConfirm()
  const eps = useLoad((signal) => get<Endpoint[]>(`/inbounds/${inbound.id}/endpoints`, signal), [inbound.id, relayVersion])
  const cdn = useLoad((signal) => get<CDNProfile[]>('/cdn-profiles', signal))
  const chains = useLoad((signal) => get<Chain[]>('/chains', signal), [relayVersion])
  const [kind, setKind] = useState<'direct' | 'cdn' | 'relay'>(inbound.cdnCapable ? 'cdn' : 'direct')
  const [form, setForm] = useState({ cdnProfileId: '', relayChainId: '', address: '', port: '', sni: '', host: '', path: '', remark: '' })
  const [dirty, setDirty] = useState(false)
  useEffect(() => { onPendingChange(dirty) }, [dirty, onPendingChange])
  const availableChains = (chains.data ?? []).filter((c) => {
    const landing = c.hops[c.hops.length - 1]
    return c.mode === 'l4' && !c.disabled && c.hops.length >= 2 && landing?.inboundId === inbound.id && landing.nodeId === inbound.nodeId
      && !(eps.data ?? []).some((e) => e.kind === 'relay' && e.relayChainId === c.id)
  })
  const selectedChain = availableChains.find((c) => c.id === form.relayChainId)
  const entryNode = nodes.find((n) => n.id === selectedChain?.hops[0]?.nodeId)
  const landingNode = nodes.find((n) => n.id === inbound.nodeId)
  const entryAddress = entryNode?.domain || entryNode?.address || entryNode?.publicIpv4 || entryNode?.publicIpv6 || ''
  const landingSNI = inbound.security.serverName || landingNode?.domain || landingNode?.address || landingNode?.publicIpv4 || landingNode?.publicIpv6 || ''
  const { busy, run } = useAction()
  // The form below adds another entry; existing ones are listed above it.
  const [adding, setAdding] = useState(false)
  useEffect(() => { if (eps.data && eps.data.length === 0) setAdding(true) }, [eps.data])
  const firstProfile = cdn.data?.[0]?.id ?? ''
  useEffect(() => { if (!form.cdnProfileId && firstProfile) setForm((f) => ({ ...f, cdnProfileId: firstProfile })) }, [firstProfile, form.cdnProfileId])
  const add = () => run(async () => {
    await post(`/inbounds/${inbound.id}/endpoints`, { kind, ...form, port: Number(form.port) || 0 })
    setForm({ cdnProfileId: firstProfile, relayChainId: '', address: '', port: '', sni: '', host: '', path: '', remark: '' })
    setAdding(false)
    setDirty(false)
    eps.reload()
    onChanged()
  }, t('入口已添加'))
  const [checks, setChecks] = useState<Record<string, CDNCheck>>({})
  const [checking, setChecking] = useState('')
  const check = async (e: Endpoint) => {
    setChecking(e.id)
    try {
      const r = await post<CDNCheck>(`/inbounds/${inbound.id}/endpoints/${e.id}/check`)
      setChecks((c) => ({ ...c, [e.id]: r }))
    } catch (err) {
      setChecks((c) => ({ ...c, [e.id]: { ok: false, message: String((err as Error)?.message ?? err), steps: [] } }))
    } finally { setChecking('') }
  }
  const label = (e: Endpoint) => e.kind === 'direct' ? t('直连') : e.kind === 'cdn' ? 'CDN · ' + (cdn.data?.find((c) => c.id === e.cdnProfileId)?.name ?? e.cdnProfileId) + ' · ' + (e.target?.scheme ?? 'https').toUpperCase() : t('中转') + ' · ' + (chains.data?.find((c) => c.id === e.relayChainId)?.name ?? e.relayChainId)
  return (
    <section className="field">
      <span className="lbl">{t('入口（订阅里每个入口生成一个节点）')}</span>
      <div className="card flush">
        {eps.error && <div className="note bad">{tr(eps.error)}<button className="link" type="button" onClick={eps.reload}>{t('重试')}</button></div>}
        {(eps.data ?? []).map((e, i) => (
          <div key={e.id} style={{ padding: '12px 14px', borderTop: i ? '1px solid var(--line-2)' : undefined, display: 'grid', gap: 6, minWidth: 0 }}>
            <div className="row" style={{ gap: 8, flexWrap: 'wrap', alignItems: 'center' }}>
              <b style={{ flex: '1 1 auto', minWidth: 0, overflowWrap: 'anywhere' }}>{label(e)}</b>
              <span className="row" style={{ gap: 6, flex: 'none' }}>
                {e.kind === 'cdn' && <GlassButton size="sm" disabled={checking === e.id} onClick={() => check(e)}>{checking === e.id ? t('检测中…') : t('检测')}</GlassButton>}
                <GlassButton size="sm" danger onClick={async () => { if (await confirmEndpoint(t('删除入口「{name}」？使用它的订阅节点会消失，客户端需要更新订阅。', { name: label(e) }), { danger: true, ok: t('删除') })) run(async () => { await del(`/inbounds/${inbound.id}/endpoints/${e.id}`); eps.reload() }) }}>{t('删除')}</GlassButton>
              </span>
            </div>
            <div className="mono small mute" style={{ overflowWrap: 'anywhere' }} title={e.target ? t('客户端经 CDN 连接的地址；SNI / Host / 路径') : undefined}>{e.target
              ? <>{e.target.scheme ?? 'https'}://{e.target.server}:{e.target.port} · {e.target.sni === e.target.host ? e.target.sni : `${e.target.sni} / ${e.target.host}`} · {e.target.path}{e.target.originPort && e.target.originPort !== e.target.port ? ` · ${t('回源端口')} ${e.target.originPort}` : ''}</>
              : [e.address, e.port || '', e.host].filter(Boolean).join(' · ') || t('默认')}</div>
            {(e.warnings ?? []).map((w, j) => <div key={j} className="hint" style={{ color: 'var(--warn)', overflowWrap: 'anywhere' }}>{tr(w)}</div>)}
            {checks[e.id] && <CheckResult r={checks[e.id]} />}
          </div>
        ))}
        {eps.data?.length === 0 && <div className="mute" style={{ padding: '12px 14px' }}>{inbound.relayOnly ? t('暂无发布入口，订阅中隐藏此入站') : t('无入口：订阅按直连生成')}</div>}
      </div>
      {!adding && <div><GlassButton size="sm" onClick={() => setAdding(true)}>{t('+ 添加入口')}</GlassButton></div>}
      {adding && <div className="card" style={{ display: 'grid', gap: 10, background: 'var(--soft)' }}>
      <div className="row" style={{ justifyContent: 'space-between' }}><b>{t('添加入口')}</b>
        <button className="link" type="button" onClick={() => { setAdding(false); setDirty(false); setForm({ cdnProfileId: firstProfile, relayChainId: '', address: '', port: '', sni: '', host: '', path: '', remark: '' }) }}>{t('取消添加')}</button></div>
      <div className="seg c3">
        {(['direct', 'cdn', 'relay'] as const).map((k) => (
          <button key={k} type="button" className={'opt' + (kind === k ? ' on' : '')} disabled={k === 'cdn' && !inbound.cdnCapable} onClick={() => { setKind(k); setDirty(true) }}>
            {k === 'direct' ? t('直连') : k === 'cdn' ? 'CDN' : t('中转')}{k === 'cdn' && !inbound.cdnCapable && <small>{t('{combo} 不能走 CDN', { combo: cdnBlocker(inbound) })}</small>}
          </button>
        ))}
      </div>
      {!inbound.cdnCapable && kind !== 'relay' && <CDNSibling inbound={inbound} profiles={cdn.data ?? []} onDone={onChanged} />}
      <div className="form-grid" onChange={() => setDirty(true)}>
        {kind === 'cdn' && (
          <Field label={t('CDN 配置档')} full>
            <GlassSelectField value={form.cdnProfileId} onChange={(e) => setForm({ ...form, cdnProfileId: e.target.value })}>
              <option value="">{t('选择配置档')}</option>
              {(cdn.data ?? []).map((c) => <option key={c.id} value={c.id}>{c.name} · {cdnScheme(c).toUpperCase()} · {c.originDomain}</option>)}
            </GlassSelectField>
          </Field>
        )}
        {kind === 'relay' && (
          <Field label={t('中转链路')} full hint={t('仅显示落地为当前入站、已启用且尚未添加的线路。中转不会转换协议或替换落地认证。')}>
            <GlassSelectField aria-label={t('中转链路')} disabled={chains.loading || !!chains.error} value={selectedChain?.id ?? ''} onChange={(e) => setForm({ ...form, relayChainId: e.target.value })}>
              <option value="">{t('选择链路')}</option>
              {availableChains.map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
            </GlassSelectField>
            {chains.error && <div className="note bad">{tr(chains.error)}<button className="link" type="button" onClick={chains.reload}>{t('重试')}</button></div>}
            {!chains.loading && !chains.error && availableChains.length === 0 && <div className="hint">{t('没有可添加的中转线路。请在中转管理中为当前入站创建或启用线路；新建线路会自动发布入口。')}</div>}
            {selectedChain && <div className="note small" style={{ overflowWrap: 'anywhere' }}>
              {t('连接入口')}：{form.address || entryAddress}:{form.port || selectedChain.hops[0].port} → {inbound.tag}:{inbound.port}
              {inbound.security.type === 'tls' && <div>TLS SNI: {form.sni || landingSNI}</div>}
            </div>}
            <div><GlassButton size="sm" onClick={onManageRelay}>{t('中转管理')}</GlassButton></div>
          </Field>
        )}
        <Field label={t('地址（可选）')}><GlassFieldInput inputClassName="mono" value={form.address} onChange={(e) => setForm({ ...form, address: e.target.value })} placeholder={t('覆盖默认地址')} /></Field>
        <Field label={t('端口（可选）')} hint={kind === 'cdn' ? t('填写客户端连接 CDN 的端口；与回源入站端口不同且未用 Caddy 时，需先配置 CDN 回源端口改写规则。') : undefined}><GlassFieldInput inputClassName="mono" value={form.port} onChange={(e) => setForm({ ...form, port: e.target.value })} /></Field>
        {kind === 'relay' && inbound.security.type === 'tls' && <Field label="TLS SNI" hint={t('留空沿用落地的证书名称，不使用中转机域名。')}><GlassFieldInput inputClassName="mono" aria-label="TLS SNI" placeholder={landingSNI} value={form.sni} onChange={(e) => setForm({ ...form, sni: e.target.value })} /></Field>}
        <Field label={t('Host（可选）')}><GlassFieldInput inputClassName="mono" value={form.host} onChange={(e) => setForm({ ...form, host: e.target.value })} /></Field>
        <Field label={t('备注')}><GlassFieldInput value={form.remark} onChange={(e) => setForm({ ...form, remark: e.target.value })} /></Field>
      </div>
      <div className="hint">{t('点击「添加入口」后立即保存；底部「保存并下发」只保存入站配置。')}</div>
      <div><GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || eps.loading || !!eps.error || (kind === 'cdn' && !form.cdnProfileId) || (kind === 'relay' && (!selectedChain || chains.loading || !!chains.error))} onClick={add}>{t('添加入口')}</GlassButton></div>
      </div>}
    </section>
  )
}

// CheckResult shows what the panel saw connecting like a CDN client.
function CheckResult({ r }: { r: CDNCheck }) {
  return (
    <div className={'note small ' + (r.ok ? 'ok-note' : r.partial ? 'warn' : 'bad')} style={{ marginTop: 6, overflowWrap: 'anywhere' }}>
      <b>{r.ok ? t('传输检测通过') : r.partial ? t('检测部分完成') : t('检测未通过')}</b>：{tr(r.message)}
      {r.steps.length > 0 && <div className="mono" style={{ marginTop: 4, opacity: 0.8 }}>{r.steps.map((x, i) => <div key={i}>{tr(x)}</div>)}</div>}
    </div>
  )
}

// NewCDNEntry publishes a new inbound through a CDN profile as it is created.
function NewCDNEntry({ value, onChange, grpc, tls, port }: { value: { profileId: string; only: boolean }; onChange: (v: { profileId: string; only: boolean }, tunnel?: boolean) => void; grpc: boolean; tls: boolean; port: number }) {
  const cdn = useLoad((signal) => get<CDNProfile[]>('/cdn-profiles', signal))
  const p = cdn.data?.find((c) => c.id === value.profileId)
  const clientPort = p ? cdnClientPort(p, port) : 0
  return (
    <Field label={t('CDN 入口')} hint={t('可选：创建时同时加一个 CDN 入口，订阅里多出一个经 CDN 的节点。之后也可以在编辑里添加。')}>
      <GlassSelectField value={value.profileId} onChange={(e) => { const tunnel = cdn.data?.find((x) => x.id === e.target.value)?.originMode === 'tunnel'; onChange({ ...value, profileId: e.target.value, only: tunnel || value.only }, tunnel) }}>
        <option value="">{t('不走 CDN')}</option>
        {(cdn.data ?? []).map((c) => <option key={c.id} value={c.id}>{c.name} · {cdnScheme(c).toUpperCase()} · {c.originDomain}</option>)}
      </GlassSelectField>
      {cdn.data?.length === 0 && <div className="hint">{t('还没有 CDN 配置档，先在「CDN」页添加。')}</div>}
      {p && <Switch disabled={p.originMode === 'tunnel'} on={value.only} onChange={(v) => onChange({ ...value, only: v })} label={t('只走 CDN（订阅里不出现直连节点，不暴露节点 IP）')} />}
      {p && <div className="hint">{t('客户端经 CDN 连 {scheme}://{domain}:{port}', { scheme: cdnScheme(p), domain: p.originDomain, port: clientPort })}</div>}
      {p?.originMode === 'tunnel' && <p className="hint">{t('Tunnel 已选：使用 WS、127.0.0.1 明文回源，并且只发布 CDN 入口。客户端使用 HTTPS 443。')}</p>}
      {p?.originMode !== 'tunnel' && <>
      {p && p.provider === 'cloudflare' && !p.caddyFronting && port !== cdnOriginPort(p, clientPort) && <div className="note warn small">{t('入站端口与 CDN 实际回源端口不一致，请调整入站端口、使用 Caddy，或在已有回源改写规则的入口中明确指定客户端端口。')}</div>}
      {p && p.provider === 'cloudflare' && cdnScheme(p) === 'http' && tls && <div className="note warn small">{t('HTTP CDN 使用 HTTP 回源，此入站应关闭 TLS，或改用 HTTPS 配置档。')}</div>}
      {p && p.provider === 'cloudflare' && cdnScheme(p) === 'https' && p.tlsMode === 'flexible' && clientPort === 443 && tls && <div className="note warn small">{t('配置档的 SSL 模式是 Flexible：Cloudflare 用明文 HTTP 回源，开了 TLS 的入站接不上。把配置档改为 Full。')}</div>}
      {p && p.provider === 'cloudflare' && cdnOriginTLSAt(p, clientPort) && !tls && <div className="note warn small">{t('配置档的 SSL 模式是 Full：Cloudflare 用 HTTPS 回源，这个入站需要开启 TLS。')}</div>}
      {p && p.provider === 'cloudflare' && grpc && (cdnScheme(p) === 'http' || clientPort !== 443) && <div className="note warn small">{cdnScheme(p) === 'http' ? t('Cloudflare 的 gRPC 入口必须使用 HTTPS 和 443 端口。') : t('Cloudflare 只在 443 端口代理 gRPC：把入站端口改为 443、开启配置档的「Caddy 统一回源」，或改用 WS。')}</div>}
      {p && p.provider === 'cloudflare' && cdnScheme(p) === 'https' && (p.tlsMode || 'full_strict') === 'full_strict' && <div className="hint">{t('配置档的 SSL 模式是 Full (strict)：入站证书需要包含 {domain}，否则 Cloudflare 报 526。可在配置档点「同步 DNS」换成 Origin 证书，或改用 Full。', { domain: p.originDomain })}</div>}
      </>}
    </Field>
  )
}

// cdnBlocker names what keeps an inbound off a CDN, e.g. "TCP + REALITY".
const cdnBlocker = (i: Inbound) => {
  if (i.security.type === 'reality') return `${(i.transport.type || 'tcp').toUpperCase()} + REALITY`
  if (i.network === 'udp') return inboundSummary(i).split(' · ')[0]
  return (i.transport.type || 'tcp').toUpperCase()
}

/** CDNSibling explains why this inbound cannot use a CDN and creates a
 * VLESS + WS + TLS inbound on the same node that can. */
function CDNSibling({ inbound, profiles, onDone }: { inbound: Inbound; profiles: CDNProfile[]; onDone: () => void }) {
  const [profile, setProfile] = useState('')
  const [made, setMade] = useState<{ tag: string; port: number; profile: string; needSync: boolean; addedPort: boolean } | null>(null)
  const { busy, run } = useAction()
  const pid = profile || (profiles.length === 1 ? profiles[0].id : '')
  return (
    <div className="note" style={{ display: 'grid', gap: 8, margin: '10px 0' }}>
      <div>{t('这个入站是 {combo}，不能直接走 CDN。可按所选配置档新建 VLESS + WS 入站，自动选择 HTTP/HTTPS 端口和回源安全方式，并沿用用户分组。', { combo: cdnBlocker(inbound) })}</div>
      {made ? (
        <div className="small">
          {t('已新建入站 {tag}，端口 {port}，走 CDN 配置档 {profile}，正在下发。', { tag: made.tag, port: made.port, profile: made.profile })}
          {made.addedPort && ' ' + t('端口 {port} 已加入配置档的可用端口。', { port: made.port })}
          {' ' + t('下一步：确认回源域名已解析到节点并开启 CDN 代理；可在配置档中同步 DNS。HTTPS 回源还需正确配置 SSL 模式与证书。')}
        </div>
      ) : profiles.length === 0 ? (
        <div className="small">{t('还没有 CDN 配置档，先在「链路与路由 → CDN 配置档」新建一个。')}</div>
      ) : (
        <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
          <select className="input" style={{ flex: '1 1 200px', minWidth: 0 }} value={pid} aria-label={t('CDN 配置档')} onChange={(e) => setProfile(e.target.value)}>
            <option value="">{t('选择配置档')}</option>
            {profiles.map((c) => <option key={c.id} value={c.id}>{c.name} · {cdnScheme(c).toUpperCase()} · {c.originDomain}</option>)}
          </select>
          <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !pid} onClick={() => run(async () => {
            const r = await post<{ inbound: Inbound; port: number; profile: string; needSync: boolean; addedPort: boolean }>(`/inbounds/${inbound.id}/cdn-sibling`, { cdnProfileId: pid })
            setMade({ tag: r.inbound.tag, port: r.port, profile: r.profile, needSync: r.needSync, addedPort: r.addedPort }); onDone()
          }, t('已新建 CDN 入站'))}>{t('新建 CDN 入站')}</GlassButton>
        </div>
      )}
    </div>
  )
}

const loopback = (l?: string) => l === 'localhost' || /^127\./.test(l ?? '') || l === '::1'

/** Fallbacks: other protocols on this inbound's port, routed by path / ALPN. */
function FallbackEditor({ value, onChange, candidates, selfId }: { value: Fallback[]; onChange: (v: Fallback[]) => void; candidates: Inbound[]; selfId?: string }) {
  const usable = candidates.filter((i) => i.id !== selfId && i.security.type === 'none' && loopback(i.listen))
  const set = (i: number, p: Partial<Fallback>) => onChange(value.map((f, j) => (j === i ? { ...f, ...p } : f)))
  return (
    <section className="field">
      <span className="lbl">{t('回落（同一端口承载多个协议）')}</span>
      <div className="hint">{t('不是本入站协议的连接，按路径 / ALPN 转给子入站。子入站需在同一节点、监听 127.0.0.1、不开 TLS；客户端链接自动使用本入站的端口与 TLS。')}</div>
      {value.map((f, i) => (
        <div key={i} className="fb-row">
          <GlassSelectField value={f.inboundId} onChange={(e) => set(i, { inboundId: e.target.value })} aria-label={t('子入站')}>
            <option value="">{t('选择子入站')}</option>
            {usable.map((c) => <option key={c.id} value={c.id}>{c.tag} · {inboundSummary(c)} · :{c.port}</option>)}
          </GlassSelectField>
          <GlassFieldInput inputClassName="mono" value={f.path ?? ''} placeholder={t('路径，如 /ws（空 = 不限）')} onChange={(e) => set(i, { path: e.target.value || undefined })} aria-label={t('路径')} />
          <GlassSelectField value={f.alpn ?? ''} onChange={(e) => set(i, { alpn: e.target.value || undefined })} aria-label="ALPN">
            <option value="">{t('ALPN 不限')}</option><option value="h2">h2</option><option value="http/1.1">http/1.1</option>
          </GlassSelectField>
          <button className="icon-btn" type="button" aria-label={t('删除回落')} onClick={() => onChange(value.filter((_, j) => j !== i))}>×</button>
        </div>
      ))}
      <div className="row">
        <GlassButton size="sm" disabled={!usable.length} onClick={() => onChange([...value, { inboundId: usable[0]?.id ?? '' }])}>{t('+ 添加回落')}</GlassButton>
        {!usable.length && <span className="hint">{t('该节点还没有可作回落目标的入站：新建一个监听 127.0.0.1、不开 TLS 的入站（如 VLESS-WS、Trojan）')}</span>}
      </div>
    </section>
  )
}

type BulkResult = { id: string; tag: string; node: string; port?: number; error?: string }

// BulkModal: change ports or the speed limit of the selected inbounds.
function BulkModal({ kind, ids, onClose, onDone }: { kind: 'port' | 'speed'; ids: string[]; onClose: () => void; onDone: () => void }) {
  const [mode, setMode] = useState<'sequential' | 'offset' | 'random'>('random')
  const [v, setV] = useState({ start: '30000', offset: '1', min: '20000', max: '60000', mbps: '' })
  const [res, setRes] = useState<BulkResult[] | null>(null)
  const { busy, run } = useAction()
  const num = (x: string) => Number(x) || 0
  const go = () => run(async () => {
    const body = kind === 'speed' ? { ids, action: 'speed', mbps: num(v.mbps) }
      : { ids, action: 'port', mode, start: num(v.start), offset: num(v.offset), min: num(v.min), max: num(v.max) }
    const r = await post<BulkResult[]>('/inbounds/bulk', body)
    setRes(r); onDone()
  })
  const failed = res?.filter((r) => r.error) ?? []
  return (
    <Modal title={kind === 'port' ? t('修改端口（{n} 个入站）', { n: ids.length }) : t('设置限速（{n} 个入站）', { n: ids.length })} onClose={onClose} footer={res
      ? <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} onClick={onClose}>{t('完成')}</GlassButton>
      : <><GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton><GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy} onClick={go}>{t('应用并下发')}</GlassButton></>}>
      {res ? (
        <div style={{ display: 'grid', gap: 6 }}>
          <div className={'note' + (failed.length ? ' warn' : '')}>{t('{n} 个已修改', { n: res.length - failed.length })}{failed.length ? t('，{n} 个未改（见下）', { n: failed.length }) : ''}{t('；节点会自动重新下发，防火墙端口随之更新。')}</div>
          {res.map((r) => <div key={r.id} className="row small" style={{ flexWrap: 'nowrap' }}>
            <span style={{ flex: 1, minWidth: 0 }}>{r.node} · {r.tag}</span>
            {r.error ? <span style={{ color: 'var(--bad)' }}>{r.error}</span> : r.port ? <span className="mono">→ {r.port}</span> : <span className="mute">✓</span>}
          </div>)}
        </div>
      ) : kind === 'speed' ? (
        <Field label={t('限速（Mbps）')} hint={t('每个入站端口各自的上下行上限，所有用户共享；0 或留空为不限速')}>
          <GlassFieldInput inputClassName="mono" inputMode="numeric" autoFocus placeholder={t('不限速')} value={v.mbps} onChange={(e) => setV({ ...v, mbps: e.target.value.replace(/\D/g, '') })} />
        </Field>
      ) : (
        <div style={{ display: 'grid', gap: 12 }}>
          <div className="seg c3">
            {([['random', t('随机'), t('在范围内随机换一个空闲端口，常用于端口被封')], ['sequential', t('顺序编号'), t('从起始端口开始依次分配')], ['offset', t('整体偏移'), t('每个端口加上同一个数')]] as const).map(([k, l, h]) => (
              <button key={k} type="button" className={'opt' + (mode === k ? ' on' : '')} onClick={() => setMode(k)}>{l}<small>{h}</small></button>
            ))}
          </div>
          {mode === 'random' && <div className="form-grid">
            <Field label={t('最小端口')}><GlassFieldInput inputClassName="mono" inputMode="numeric" value={v.min} onChange={(e) => setV({ ...v, min: e.target.value })} /></Field>
            <Field label={t('最大端口')}><GlassFieldInput inputClassName="mono" inputMode="numeric" value={v.max} onChange={(e) => setV({ ...v, max: e.target.value })} /></Field>
          </div>}
          {mode === 'sequential' && <Field label={t('起始端口')} hint={t('按列表顺序依次 +1')}><GlassFieldInput inputClassName="mono" inputMode="numeric" value={v.start} onChange={(e) => setV({ ...v, start: e.target.value })} /></Field>}
          {mode === 'offset' && <Field label={t('偏移量')} hint={t('可为负数，如 -1000')}><GlassFieldInput inputClassName="mono" value={v.offset} onChange={(e) => setV({ ...v, offset: e.target.value })} /></Field>}
          <div className="hint">{t('与同节点其他入站冲突的会跳过并列出原因。改端口后用户需要更新订阅（客户端自动更新时无需操作）。')}</div>
        </div>
      )}
    </Modal>
  )
}

type VPNExportInfo = { users: { id: string; username: string; vpnUsername: string }[]; formats: string[]; protocol: string }
const vpnFormatLabel = (f: string) => {
  switch (f) {
    case 'mobileconfig': return t('Apple 描述文件 (.mobileconfig)')
    case 'sswan': return t('Android 配置 (.sswan)')
    case 'ps1': return t('Windows 脚本 (.ps1)')
    case 'txt': return t('参数卡 (.txt)')
    case 'ovpn': return t('OpenVPN 配置 (.ovpn)')
    default: return f
  }
}
const VPN_FORMAT_EXT: Record<string, string> = { mobileconfig: 'mobileconfig', sswan: 'sswan', ps1: 'ps1', txt: 'txt', ovpn: 'ovpn' }
const isVPNInbound = (i: Inbound) => ['ikev2', 'l2tp', 'ipsec', 'openvpn'].includes(i.protocol.type)

// VPNExportModal: download a per-user client configuration (profile /
// script / parameter card) for a VPN inbound, on behalf of one of
// its entitled users.
function VPNExportModal({ inbound, onClose }: { inbound: Inbound; onClose: () => void }) {
  const info = useLoad((signal) => get<VPNExportInfo>(`/inbounds/${inbound.id}/vpn-export/users`, signal), [inbound.id])
  const [userId, setUserId] = useState('')
  const [format, setFormat] = useState('')
  const { busy, run } = useAction()
  const users = info.data?.users ?? []
  const formats = info.data?.formats ?? []
  const effUser = userId || users[0]?.id || ''
  const effFormat = format || formats[0] || ''
  const go = () => run(async () => {
    await download(`/inbounds/${inbound.id}/vpn-export?userId=${encodeURIComponent(effUser)}&format=${encodeURIComponent(effFormat)}`, `${inbound.tag}.${VPN_FORMAT_EXT[effFormat] ?? 'txt'}`)
  }, t('已导出'))
  return (
    <Modal title={t('导出客户端配置')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !effUser || !effFormat} onClick={go}>{t('下载')}</GlassButton>
    </>}>
      <div style={{ display: 'grid', gap: 12 }}>
        <div className="hint">{t('为有权使用该入站的用户导出其专属客户端配置；.sswan 与参数卡含该用户的 VPN 密码明文，请妥善交付。')}</div>
        <Field label={t('用户')}>
          <GlassSelectField value={effUser} onChange={(e) => setUserId(e.target.value)}>
            {users.map((u) => <option key={u.id} value={u.id}>{u.username}{u.vpnUsername ? ` · VPN ${u.vpnUsername}` : ''}</option>)}
          </GlassSelectField>
        </Field>
        {!info.loading && !users.length && <div className="note warn">{t('该入站暂无有权使用的用户')}</div>}
        <Field label={t('导出格式')}>
          <GlassSelectField value={effFormat} onChange={(e) => setFormat(e.target.value)}>
            {formats.map((f) => <option key={f} value={f}>{vpnFormatLabel(f)}</option>)}
          </GlassSelectField>
        </Field>
      </div>
    </Modal>
  )
}

// HealthDot: the panel's latest reachability probe of an inbound.
function HealthDot({ h }: { h?: InboundHealth }) {
  if (!h || !h.checkedAt) return null
  if (h.error && h.ok) return <span className="small mute" title={h.error} style={{ marginLeft: 6 }}>UDP</span>
  const tip = `${h.ok ? t('可连接，延迟 {ms} ms', { ms: h.latencyMs }) : t('无法连接：{err}（连续 {n} 次）', { err: h.error, n: h.fails })} · ${t('检查于 {time}', { time: new Date(h.checkedAt).toLocaleTimeString() })}`
  return <span title={tip} style={{ marginLeft: 6, whiteSpace: 'nowrap', fontSize: 12, color: h.ok ? 'var(--ok)' : 'var(--bad)' }}>● {h.ok ? `${h.latencyMs}ms` : t('不通')}</span>
}

type RelayAccessPolicy = NonNullable<Inbound['relayAccess']>
const normalizeRelayAccess = (policy: RelayAccessPolicy): RelayAccessPolicy => ({
  enabled: policy.enabled,
  proxyProtocol: policy.proxyProtocol || 0,
  sourceOverrides: Object.fromEntries(Object.entries(policy.sourceOverrides ?? {}).sort(([a], [b]) => a.localeCompare(b)).map(([id, sources]) => [id, sources.map((x) => x.trim()).filter(Boolean)])),
})

function InboundDrawer({ nodes, editing, snellNode, onClose, onSaved, onDelete }: { nodes: Node[]; editing?: Inbound; snellNode?: string; onClose: () => void; onSaved: () => void; onDelete: (i: Inbound) => void }) {
  const [nodeId, setNodeId] = useState(editing?.nodeId ?? snellNode ?? nodes[0]?.id ?? '')
  const node = nodes.find((n) => n.id === nodeId)
  const caps = useLoad((signal) => (nodeId ? get<CapSet[]>('/capabilities?node=' + nodeId, signal) : Promise.resolve([])), [nodeId])
  const certs = useLoad((signal) => get<Certificate[]>('/certificates', signal))
  const groups = useLoad((signal) => get<Group[]>('/groups', signal))
  const muxGroups = useLoad((signal) => (nodeId ? get<MuxGroup[]>('/mux-groups?node=' + nodeId, signal) : Promise.resolve([])), [nodeId])
  const nodeInbounds = useLoad((signal) => (nodeId ? get<Inbound[]>('/inbounds?node=' + nodeId, signal) : Promise.resolve([])), [nodeId])
  const [draft, setDraft] = useState<InboundDraft>(() => editing ? {
    core: editing.core, protocol: editing.protocol, transport: editing.transport, security: editing.security, sniffing: editing.sniffing,
  } : snellNode ? { ...emptyDraft(),core: 'singbox', protocol: {type:'snell',snellVersion:5,snellAuth:'psk'},transport:{type:'tcp'},security:{type:'none'} } : emptyDraft())
  const [tag, setTag] = useState(editing?.tag ?? '')
  const [muxGroupId, setMuxGroupId] = useState(editing?.muxGroupId ?? '')
  const [port, setPort] = useState(String(editing?.port ?? 443))
  // Auto tag / port bookkeeping (new inbounds only): each stops for good
  // once the admin sets a value deliberately — typing in the field, a mux
  // group, CDN one-click or an AI plan.
  const tagEdited = useRef(false)
  const portEdited = useRef(false)
  const nodeIdRef = useRef(nodeId)
  useEffect(() => { nodeIdRef.current = nodeId }, [nodeId])
  const portPickSeq = useRef(0)
  // pickFreePort fills in a random unused port on a node: the same lookup
  // as the 随机 button. Stale responses are dropped — the admin switched
  // nodes (a newer pick supersedes) or, for automatic picks, typed a port
  // while the request was in flight.
  const pickFreePort = (forNode: string, auto = false) => {
    const seq = ++portPickSeq.current
    return get<{ port: number }>(`/nodes/${forNode}/free-port`).then((r) => {
      if (!r.port || seq !== portPickSeq.current || nodeIdRef.current !== forNode) return
      if (auto && portEdited.current) return
      setPort(String(r.port))
    })
  }
  // A new inbound starts on a random free port and follows node switches,
  // until the admin picks a port themselves. Failures keep the default.
  useEffect(() => {
    if (editing || !nodeId || portEdited.current) return
    pickFreePort(nodeId, true).catch(() => {})
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [nodeId])
  const [listen, setListen] = useState(editing?.listen && editing.listen !== '::' ? editing.listen : '')
  const [groupIds, setGroupIds] = useState<string[]>(editing?.groupIds ?? [])
  // New inbounds join the default group(s), so existing users can use them right away.
  useEffect(() => {
    if (!editing && groups.data) setGroupIds((x) => (x.length ? x : groups.data!.filter((g) => g.isDefault).map((g) => g.id)))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [groups.data])
  const [extra, setExtra] = useState(editing?.extra ? JSON.stringify(editing.extra, null, 2) : '')
  const [enabled, setEnabled] = useState(editing?.enabled ?? true)
  const [remark, setRemark] = useState(editing?.remark ?? '')
  const [ipStrategy, setIPStrategy] = useState<import('../types').OutboundIPStrategy>(editing?.outboundIPStrategy || 'auto')
  const [relayOnly, setRelayOnly] = useState(!!editing?.relayOnly)
  const [relayAccess, setRelayAccess] = useState<RelayAccessPolicy>(editing?.relayAccess ?? { enabled: false, proxyProtocol: 0 })
  // Keep the server policy separate from the draft: applying it must not reset
  // other edits or let the generic inbound save send a stale policy back.
  const [savedRelayAccess, setSavedRelayAccess] = useState(relayAccess)
  const [relayPolicySaved, setRelayPolicySaved] = useState(false)
  const [relayPolicyError, setRelayPolicyError] = useState('')
  const relayPolicyDirty = !!editing && JSON.stringify(normalizeRelayAccess(relayAccess)) !== JSON.stringify(normalizeRelayAccess(savedRelayAccess))
  const [relaysOpen, setRelaysOpen] = useState(false)
  const [endpointPending, setEndpointPending] = useState(false)
  const [relayVersion, setRelayVersion] = useState(0)
  const protocolChains = useLoad((signal) => editing ? get<Chain[]>('/chains', signal) : Promise.resolve([] as Chain[]), [editing?.id])
  const boundChains = (protocolChains.data ?? []).filter((c) => c.mode === 'proxy' && c.hops.slice(0, -1).some((h) => h.inboundId === editing?.id))
  const [outboundTag, setOutboundTag] = useState(editing?.outboundTag ?? '')
  const [speedLimit, setSpeedLimit] = useState(editing?.speedLimitMbps ? String(editing.speedLimitMbps) : '')
  const [newCDN, setNewCDN] = useState({ profileId: '', only: false })
  const cdnProfiles = useLoad((signal) => (editing ? Promise.resolve([] as CDNProfile[]) : get<CDNProfile[]>('/cdn-profiles', signal)), [editing?.id])
  const draftCDNCapable = draft.security.type !== 'reality' && ['ws', 'httpupgrade', 'grpc', 'xhttp'].includes(draft.transport.type)
  const outbounds = useLoad((signal) => (nodeId ? get<Outbound[]>(`/nodes/${nodeId}/outbounds`, signal) : Promise.resolve([])), [nodeId])
  const [preview, setPreview] = useState('')
  const { busy, run } = useAction()
  const toast = useToast()

  const proxyCores = (caps.data ?? []).filter((c) => (c.combos?.length ?? 0) > 0)
  const coreCaps = proxyCores.filter((c) => c.core === draft.core)
  useEffect(() => {
    // Pick a valid core when the node changes.
    if (!caps.data || editing) return
    if (!proxyCores.find((c) => c.core === draft.core) && proxyCores[0]) {
      setDraft((d) => normalizeDraft({ ...d, core: proxyCores[0].core }, [proxyCores[0]]))
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [caps.data])
  // The tag follows the combo (protocol, transport and security changes
  // alike) while the admin has not typed a tag of their own.
  useEffect(() => {
    if (editing || tagEdited.current) return
    setTag(autoInboundTag(draft))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [draft.protocol.type, draft.transport.type, draft.security.type])

  const net = draft.protocol.type === 'hysteria2' || draft.protocol.type === 'tuic' || draft.protocol.type === 'ikev2' || draft.protocol.type === 'l2tp' || draft.transport.type === 'kcp' ? 'udp' : draft.protocol.type === 'shadowsocks' ? 'tcp,udp' : 'tcp'
  const muxEligibleDraft = draft.transport.type === 'tcp' && (draft.security.type === 'tls' || draft.security.type === 'reality')
  const conflict = (nodeInbounds.data ?? []).find((i) => i.id !== editing?.id && i.port === Number(port) && !(muxGroupId && i.muxGroupId === muxGroupId) && (i.network.split(',').some((n) => net.includes(n))))
  const coreHot = coreCaps[0]?.hotUsers
  const body = () => {
    let ex: any = undefined
    if (extra.trim()) ex = JSON.parse(extra)
    return { nodeId, core: draft.core, tag, port: Number(port), listen: listen || undefined, protocol: draft.protocol, transport: draft.transport,
      security: draft.security, sniffing: draft.sniffing, extra: ex, enabled, remark, groupIds, outboundTag, outboundIPStrategy: ipStrategy, relayOnly, muxGroupId,
      ...(!editing ? { relayAccess: normalizeRelayAccess(relayAccess) } : {}), speedLimitMbps: Math.max(0, Math.round(Number(speedLimit) || 0)),
      ...(!editing && draftCDNCapable && newCDN.profileId ? { cdnProfileId: newCDN.profileId, cdnOnly: newCDN.only } : {}) }
  }
  // oneClickCDN turns the new inbound into one clients reach through a CDN:
  // a CDN-capable protocol and transport, matching origin security and a free
  // HTTP/HTTPS port from the profile, CDN entry only.
  const oneClickCDN = () => {
    const profiles = cdnProfiles.data ?? []
    const p = profiles.find((x) => x.id === newCDN.profileId) ?? profiles[0]
    if (!p) { toast(t('还没有 CDN 配置档：先在「链路与 CDN」页添加一个'), true); return }
    const usedTCP = new Set((nodeInbounds.data ?? []).filter((i) => i.network.includes('tcp')).map((i) => i.port))
    const proto = ['vless', 'vmess', 'trojan'].includes(draft.protocol.type) ? draft.protocol.type : 'vless'
    let trans = ['ws', 'httpupgrade', 'grpc', 'xhttp'].includes(draft.transport.type) ? draft.transport.type : 'ws'
    if (p.provider === 'cloudflare' && trans === 'grpc' && (cdnScheme(p) === 'http' || usedTCP.has(443))) trans = 'ws'
    if (p.originMode === 'tunnel') trans = 'ws'
    const candidates = p.originMode === 'tunnel' ? Array.from({ length: 1000 }, (_, i) => 18080 + i) : p.provider === 'cloudflare' && trans === 'grpc' ? [443] : cdnScheme(p) === 'http' ? cdnPorts('http') : [2053, 2083, 2087, 2096, 8443, 443]
    const free = candidates.find((x) => !usedTCP.has(cdnOriginPort(p,x)) && (p.originMode === 'tunnel' || cdnClientPort(p,cdnOriginPort(p,x)) === x))
    if (!free) { toast(t('这台节点上 {scheme} CDN 支持的端口都已被占用', { scheme: cdnScheme(p).toUpperCase() }), true); return }
    const rnd = () => Math.random().toString(36).slice(2, 10)
    setDraft((d) => normalizeDraft({ ...d, protocol: { ...d.protocol, type: proto as typeof d.protocol.type },
      transport: { ...d.transport, type: trans as typeof d.transport.type,
        ...(trans === 'grpc' ? { serviceName: d.transport.serviceName || rnd() } : { path: d.transport.path || '/' + rnd() }) },
      security: { ...d.security, type: cdnOriginTLSAt(p,free) ? 'tls' : 'none', serverName: cdnOriginTLSAt(p,free) ? p.originDomain : undefined } }, coreCaps))
    tagEdited.current = true
    portEdited.current = true
    setPort(String(cdnOriginPort(p,free)))
    if (p.originMode === 'tunnel') setListen('127.0.0.1')
    const tags = new Set((nodeInbounds.data ?? []).map((i) => i.tag))
    let newTag = `${proto}-${trans}-cdn`
    for (let i = 2; tags.has(newTag); i++) newTag = `${proto}-${trans}-cdn-${i}`
    setTag(newTag)
    setNewCDN({ profileId: p.id, only: true })
    toast(t('已配置：{proto} + {trans}，{scheme} CDN，端口 {port}。检查无误后点「保存并下发」', { proto: proto.toUpperCase(), trans: trans.toUpperCase(), scheme: cdnScheme(p).toUpperCase(), port: free }))
  }

  const applyRelayPolicy = () => run(async () => {
    if (!editing || !relayPolicyDirty) return
    setRelayPolicyError('')
    setRelayPolicySaved(false)
    try {
      const policy = await put<RelayAccessPolicy>(`/inbounds/${editing.id}/relay-access`, normalizeRelayAccess(relayAccess))
      setSavedRelayAccess(policy)
      setRelayAccess(policy)
      if (policy.enabled) setRelayOnly(true)
      setRelayPolicySaved(true)
      setRelayVersion((v) => v + 1)
      onSaved()
    } catch (e) {
      setRelayPolicyError(errMsg(e))
      throw e
    }
  })

  const save = () => run(async () => {
    if (relayPolicyDirty) throw new Error(t('请先应用访问策略，或恢复策略修改，再保存入站配置。'))
    if (editing) await put('/inbounds/' + editing.id, body())
    else await post('/inbounds', body())
    onSaved()
  }, editing ? t('已保存并下发') : t('入站已创建，正在下发'))

  return (
    <Drawer className="ib-drawer" title={editing ? t('编辑入站 · {tag}', { tag: editing.tag }) : t('新建入站')} onClose={onClose} footer={<>
      {editing && <GlassButton size="md" danger style={{ marginRight: 'auto' }} onClick={() => onDelete(editing)}>{t('删除')}</GlassButton>}
      {editing && <GlassButton size="md" disabled={busy} title={t('从面板连接这个入站（TCP，TLS / REALITY 再握手）')} onClick={() => run(async () => {
        const h = await post<InboundHealth>(`/inbounds/${editing.id}/probe`)
        if (h.error && h.ok) toast(h.error)
        else if (h.ok) toast(t('可以连接，延迟 {ms} ms', { ms: h.latencyMs }))
        else toast(t('无法连接：{err}', { err: h.error }), true)
      })}>{t('探测')}</GlassButton>}
      <GlassButton size="md" disabled={busy} onClick={() => run(async () => {
        const r = await post<{ config: string }>('/inbounds/preview' + (editing ? '?id=' + editing.id : ''), body())
        setPreview(r.config)
      })}>{t('预览内核配置')}</GlassButton>
      {endpointPending && <span className="hint" role="status">{t('请先添加入口，或取消本次添加，再保存入站。')}</span>}
      {relayPolicyDirty && <span className="hint" role="status">{t('请先应用访问策略，或恢复策略修改，再保存入站配置。')}</span>}
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || endpointPending || relayPolicyDirty || !tag || !nodeId || (draft.protocol.type === 'snell' && draft.protocol.snellAuth === 'psk' && !draft.protocol.snellUserId)} onClick={save}>{t('保存并下发')}</GlassButton>
    </>}>
      <AIInbound nodeId={nodeId} inboundId={editing?.id} draft={{ core: draft.core, protocol: draft.protocol.type, transport: draft.transport.type, security: draft.security.type, port: Number(port), tag, serverName: draft.security.serverName || draft.security.realityServerNames?.[0] || draft.security.realityDest?.replace(/:\d+$/, '') }} onApply={(plan) => {
        setDraft({ core: plan.core, protocol: { type: plan.protocol }, transport: { type: plan.transport }, security: plan.security === 'reality' ? { type: 'reality', realityDest: plan.serverName + ':443', realityServerNames: [plan.serverName || ''] } : { type: plan.security, serverName: plan.serverName, certificateId: plan.certificateId }, sniffing: { enabled: true } })
        tagEdited.current = true; portEdited.current = true
        setTag(plan.tag || tag); setPort(String(plan.port)); toast(t('AI 草稿已填入，请核对后保存'))
      }} />
      {!editing && <div className="note row" style={{ justifyContent: 'space-between', gap: 10, flexWrap: 'wrap' }}>
        <span style={{ flex: '1 1 200px' }}>{t('一键按 CDN 配置档设置协议、传输、回源安全和可用端口，订阅仅发布 CDN 入口。')}</span>
        <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} onClick={oneClickCDN}>{t('一键配置 CDN')}</GlassButton>
      </div>}
      {boundChains.length > 0 && <div className="note small"><b>{t('协议中转绑定')}</b>：{boundChains.map((c) => c.name).join(' · ')}<div>{t('这是链路复用的入口入站；客户端仍使用本入站的协议、端口与用户凭据。')}</div><Link className="link" to="/chains">{t('查看链路')}</Link></div>}
      <Section step={1} title={t('基础')} summary={[node?.name, tag, port && ':' + port, enabled ? '' : t('已停用')].filter(Boolean).join(' · ')}>
        <Field label={t('节点')} htmlFor="ib-node">
          <GlassSelectField id="ib-node" value={nodeId} disabled={!!editing} onChange={(e) => setNodeId(e.target.value)}>
            {nodes.map((n) => <option key={n.id} value={n.id}>{n.name} · {t('已装 {cores}', { cores: n.cores.map((c) => `${coreShort[c.type]} ${c.version === 'system' ? t('系统包') : 'v' + c.version}`).join(' / ') || t('无内核') })}</option>)}
          </GlassSelectField>
        </Field>
        <div className="form-grid">
          <Field label={t('标签')} htmlFor="ib-tag"><GlassFieldInput inputClassName="mono" id="ib-tag" value={tag} onChange={(e) => { tagEdited.current = true; setTag(e.target.value) }} /></Field>
          <Field label={t('端口')} htmlFor="ib-port" hint={t('点「随机」选一个节点上未被占用的端口（含其他程序占用的端口）；保存后自动在节点防火墙放行')}>
            <div className="joined">
              <input className="input mono" id="ib-port" value={port} onChange={(e) => { portEdited.current = true; setPort(e.target.value) }} inputMode="numeric" />
              <GlassButton size="md" disabled={!nodeId} onClick={() => run(async () => { await pickFreePort(nodeId) })}>{t('随机')}</GlassButton>
            </div>
          </Field>
          <Field label={t('监听地址')} htmlFor="ib-listen"><GlassFieldInput inputClassName="mono" id="ib-listen" value={listen} onChange={(e) => setListen(e.target.value)} placeholder={t(':: (全部)')} /></Field>
          <Field label={t('备注')} htmlFor="ib-remark"><GlassFieldInput id="ib-remark" value={remark} onChange={(e) => setRemark(e.target.value)} /></Field>
        </div>
        {muxEligibleDraft && (
          <Field label={t('SNI 复用组')} htmlFor="ib-mux" hint={t('加入后与同组入站共用组端口，节点按 ClientHello 的 SNI 分流（不解密）；端口自动与组一致。仅 TCP + TLS / REALITY 可加入')}>
            <GlassSelectField id="ib-mux" value={muxGroupId} onChange={(e) => {
 setMuxGroupId(e.target.value)
 const g = (muxGroups.data ?? []).find((x) => x.id === e.target.value)
 if (g) { portEdited.current = true; setPort(String(g.port)) }
 }}>
              <option value="">{t('不加入（独占端口）')}</option>
              {(muxGroups.data ?? []).filter((g) => g.enabled || g.id === editing?.muxGroupId).map((g) => (
                <option key={g.id} value={g.id}>{g.name} · :{g.port}{g.enabled ? '' : t('（已停用）')}</option>
              ))}
            </GlassSelectField>
          </Field>
        )}
        <div className="toggle"><span>{t('启用')}</span><Switch label={t('启用')} on={enabled} onChange={setEnabled} /></div>
      </Section>
      <Section step={2} title={t('协议与传输')} summary={[draft.protocol.type, draft.transport.type, draft.security.type].filter((x) => x && x !== 'none').join(' · ')}>
        {proxyCores.length === 0 ? <div className="note warn">{t('该节点还没有可承载入站的内核，请先在「节点与内核」安装。')}</div> : (
          <InboundFields showPresets draft={draft} onChange={setDraft} caps={coreCaps} allCaps={proxyCores} certs={certs.data} nodeId={nodeId}
            coreChoices={proxyCores.map((c) => ({ core: c.core, version: c.version, hint: `${c.version === 'system' ? t('系统包') : 'v' + c.version} · ${c.hotUsers ? t('支持热增删用户') : t('用户变更需重载')}` }))} />
        )}
        {draft.core === 'xray' && (draft.protocol.type === 'vless' || draft.protocol.type === 'trojan') && draft.transport.type === 'tcp' &&
          (draft.security.type === 'tls' || draft.security.type === 'reality') && (
          <FallbackEditor value={draft.protocol.fallbacks ?? []} candidates={nodeInbounds.data ?? []} selfId={editing?.id}
            onChange={(fallbacks) => setDraft((d) => ({ ...d, protocol: { ...d.protocol, fallbacks: fallbacks.length ? fallbacks : undefined } }))} />
        )}
      </Section>
      <Section step={3} title={t('授权与出口')} summary={[groupIds.length ? t('{n} 个分组', { n: groupIds.length }) : t('未授权分组'), outboundTag ? t('出口 {tag}', { tag: outboundTag }) : t('按路由规则'), Number(speedLimit) > 0 ? t('限速 {n} Mbps', { n: speedLimit }) : ''].filter(Boolean).join(' · ')}>
        <Field label={t('授权分组')} hint={t('分组内的用户获得此入站')}>
          <div className="row">
            {(groups.data ?? []).map((g) => (
              <button key={g.id} type="button" className={'chip' + (groupIds.includes(g.id) ? ' on' : '')} aria-pressed={groupIds.includes(g.id)}
                onClick={() => setGroupIds((x) => x.includes(g.id) ? x.filter((y) => y !== g.id) : [...x, g.id])}>{g.name}</button>
            ))}
            {groups.data?.length === 0 && <span className="hint">{t('还没有分组，可在「用户」页创建')}</span>}
          </div>
        </Field>
        <Field label={t('出口')} htmlFor="ib-out" hint={t('绑定后此入站的全部流量走指定出站（含负载均衡组），不再经过路由规则；默认由路由规则决定')}>
          <GlassSelectField id="ib-out" value={outboundTag} onChange={(e) => setOutboundTag(e.target.value)}>
            <option value="">{t('按路由规则')}</option>
            <option value="direct">{t('direct · 直连')}</option>
            <option value="block">{t('block · 拦截')}</option>
            {(outbounds.data ?? []).map((o) => <option key={o.id} value={o.tag}>{o.tag} · {o.type === 'balancer' ? t('负载均衡') : o.type}</option>)}
          </GlassSelectField>
        </Field>
        <OutboundIPField value={ipStrategy} onChange={setIPStrategy} />
        <Field label={t('限速（Mbps）')} htmlFor="ib-speed" hint={t('节点用 tc 限制这个端口的上传、下载带宽，所有用户共享；留空或 0 不限速。需要节点有 tc（iproute2）')}>
          <GlassFieldInput inputClassName="mono" id="ib-speed" inputMode="numeric" placeholder={t('不限速')} value={speedLimit} onChange={(e) => setSpeedLimit(e.target.value.replace(/[^0-9]/g, ''))} />
        </Field>
      </Section>
      <section className="card ops-stack">
        <h3>{t('中转与访问控制')}</h3>
        <fieldset className="ops-stack" disabled={busy} style={{ border: 0, padding: 0, margin: 0, minWidth: 0 }}>
          <RelayAccessFields value={relayAccess} relayOnly={relayOnly} nodes={nodes.filter((n) => n.id !== nodeId)} onChange={(only, policy) => { setRelayOnly(only); setRelayAccess(policy); setRelayPolicySaved(false); setRelayPolicyError('') }} />
          {editing && <>
            <div className="hint">{t('访问策略单独应用到已保存的入站和受管中转线路；底部「保存并下发」不保存来源限制、PROXY 协议或来源地址。其他入站修改仍需另行保存。')}</div>
            <div><GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={!relayPolicyDirty} onClick={applyRelayPolicy}>{t('应用访问策略并下发')}</GlassButton></div>
          </>}
        </fieldset>
        {editing && relayPolicyDirty && <div className="note warn" role="status">{t('访问策略有未应用的修改。启用后会同时将已保存的入站设为仅通过中转提供；请确认现有线路与来源地址。')}</div>}
        {editing && relayPolicySaved && !relayPolicyDirty && <div className="note ok-note" role="status">{t('访问策略已保存，等待节点应用。此操作不保存其他入站修改；请在「中转管理」确认各节点的应用状态。')}</div>}
        {relayPolicyError && <div className="note bad" role="alert">{t('访问策略未保存：{error}', { error: relayPolicyError })}</div>}
        {editing && <GlassButton size="md" disabled={busy} onClick={() => setRelaysOpen(true)}>{t('中转管理')}</GlassButton>}
      </section>
      <Section step={4} title={t('高级')} defaultOpen={!!extra.trim()} summary={extra.trim() ? t('已设置 Extra') : t('Extra（原样合并进内核配置）')}>
        <Field label="Extra" hint={t('原样合并进内核配置的 JSON')}>
          <textarea className="input" value={extra} onChange={(e) => setExtra(e.target.value)} placeholder='{"sniffing": {"routeOnly": true}}' />
        </Field>
      </Section>
      {conflict ? <div className="note bad">{t('端口 {port} 与 {node} 上的入站 {tag} 冲突', { port, node: node?.name, tag: conflict.tag })}</div> : (
        <div className="note">{t('与 {node} 上已有入站无端口冲突 · 预计下发方式：', { node: node?.name ?? t('节点') })}{editing ? (draft.core === 'xray' ? t('结构变更，重启 Xray') : draft.core === 'singbox' ? t('结构变更，SIGHUP 重载') : t('重载')) : t('新增入站需重载内核')}{t('；之后的用户增删')}{coreHot ? t('走热更新') : t('会触发重载')}</div>
      )}
      {draft.core === 'singbox' && node?.cores.find((c) => c.type === 'singbox')?.noUserTraffic && (
        <div className="note warn">{t('该节点运行的是官方版 sing-box（不含 v2ray_api），暂时只能统计入站总流量，用户的已用流量不会增加。Polaris 会自动构建带统计功能的同版本 sing-box，发布后 Agent 下次启动时自动替换；也可以在「节点」页把 sing-box 切换到已构建的版本。')}</div>
      )}
      {editing && <Endpoints inbound={editing} onChanged={onSaved} onPendingChange={setEndpointPending} onManageRelay={() => setRelaysOpen(true)} relayVersion={relayVersion} />}
      {!editing && (draftCDNCapable
        ? <NewCDNEntry value={newCDN} onChange={(v, tunnel) => { setNewCDN(v); if (tunnel) { setListen('127.0.0.1'); setDraft((d) => normalizeDraft({ ...d, transport: { ...d.transport, type: 'ws', path: d.transport.path || '/ws' }, security: { type: 'none' } }, coreCaps)) } }} grpc={draft.transport.type === 'grpc'} tls={draft.security.type === 'tls'} port={Number(port) || 0} />
        : <Field label={t('CDN 入口')} hint={t('当前是 {combo}，不能走 CDN：CDN 只转发 WS、gRPC、HTTPUpgrade、XHTTP，而且不能用 REALITY。', { combo: `${draft.transport.type.toUpperCase()} + ${draft.security.type.toUpperCase()}` })}>
          <div><GlassButton size="sm" onClick={oneClickCDN}>{t('一键配置 CDN')}</GlassButton></div>
        </Field>)}
      {editing && relaysOpen && <RelayManager inbound={editing} nodes={nodes} onClose={() => setRelaysOpen(false)} onChanged={() => { setRelayVersion((v) => v + 1); onSaved() }} />}
      {preview && <Modal title={t('{core} 原生配置预览', { core: coreLabel[draft.core] })} onClose={() => setPreview('')} wide><div className="code">{preview}</div></Modal>}
    </Drawer>
  )
}

// MuxGroupModal: create / edit one SNI mux group.
function MuxGroupModal({ nodes, inbounds, editing, presetNode, onClose, onDone }: { nodes: Node[]; inbounds: Inbound[]; editing?: MuxGroup; presetNode?: string; onClose: () => void; onDone: () => void }) {
  const [nodeId, setNodeId] = useState(editing?.nodeId ?? presetNode ?? nodes[0]?.id ?? '')
  const [name, setName] = useState(editing?.name ?? '')
  const [listen, setListen] = useState(editing?.listen ?? '')
  const [port, setPort] = useState(String(editing?.port ?? 443))
  const [enabled, setEnabled] = useState(editing?.enabled ?? true)
  const [kind, setKind] = useState<string>(editing?.fallbackKind ?? 'external')
  const [fbInbound, setFbInbound] = useState(editing?.fallbackInboundId ?? '')
  const [fbTarget, setFbTarget] = useState(editing?.fallbackTarget ?? '')
  const { busy, run } = useAction()
  const hasMembers = (editing?.memberCount ?? 0) > 0
  const memberCandidates = inbounds.filter((i) => i.nodeId === nodeId && (!i.muxGroupId || i.muxGroupId === editing?.id))
  const save = () => run(async () => {
    const body = { nodeId, name, listen, port: Number(port), enabled,
      fallbackKind: kind, fallbackInboundId: kind === 'member' ? fbInbound : '', fallbackTarget: kind === 'external' || kind === 'local' ? fbTarget.trim() : '' }
    if (editing) await put('/mux-groups/' + editing.id, body)
    else await post('/mux-groups', body)
    onDone()
  }, editing ? t('复用组已保存，正在下发') : t('复用组已创建'))
  return (
    <Modal title={editing ? t('编辑复用组 · {name}', { name: editing.name }) : t('新建 SNI 复用组')} onClose={onClose} footer={<>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !name.trim() || !nodeId} onClick={save}>{t('保存并下发')}</GlassButton>
    </>}>
      <div className="form-grid">
        <Field label={t('节点')} htmlFor="mx-node">
          <GlassSelectField id="mx-node" value={nodeId} disabled={!!editing} onChange={(e) => setNodeId(e.target.value)}>
            {nodes.filter((n) => !n.ownerId).map((n) => <option key={n.id} value={n.id}>{n.name}</option>)}
          </GlassSelectField>
        </Field>
        <Field label={t('名称')} htmlFor="mx-name"><GlassFieldInput id="mx-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="443-main" /></Field>
        <Field label={t('端口')} htmlFor="mx-port" hint={hasMembers ? t('已有成员，不能改端口') : t('任意端口，默认 443；同节点同端口至多一组')}>
          <GlassFieldInput inputClassName="mono" id="mx-port" value={port} disabled={hasMembers} onChange={(e) => setPort(e.target.value.replace(/[^0-9]/g, ''))} inputMode="numeric" />
        </Field>
        <Field label={t('监听地址')} htmlFor="mx-listen"><GlassFieldInput inputClassName="mono" id="mx-listen" value={listen} onChange={(e) => setListen(e.target.value)} placeholder={t(':: (全部)')} /></Field>
      </div>
      <Field label={t('未命中回落')} hint={t('SNI 对不上任何成员（或没有 SNI、不是 TLS）时的去向；透传到外部真站时对方看到的是探测流量，风险见手册')}>
        <GlassSelectField value={kind} onChange={(e) => setKind(e.target.value)}>
          <option value="external">{t('外部真站透传')}</option>
          <option value="local">{t('本机服务（回环）')}</option>
          <option value="member">{t('组内成员兜底')}</option>
          <option value="">{t('不回落（直接断开）')}</option>
        </GlassSelectField>
      </Field>
      {kind === 'external' && (
        <Field label={t('真站目标')} htmlFor="mx-target" hint={t('host:port，例如 www.example.com:443')}>
          <GlassFieldInput inputClassName="mono" id="mx-target" value={fbTarget} onChange={(e) => setFbTarget(e.target.value)} placeholder="www.example.com:443" />
        </Field>
      )}
      {kind === 'local' && (
        <Field label={t('本机服务目标')} htmlFor="mx-target" hint={t('回环地址 host:port，例如把本机 OpenResty 挪到 127.0.0.1:8443 后填它，分流器接管 443、网站照常')}>
          <GlassFieldInput inputClassName="mono" id="mx-target" value={fbTarget} onChange={(e) => setFbTarget(e.target.value)} placeholder="127.0.0.1:8443" />
        </Field>
      )}
      {kind === 'member' && (
        <Field label={t('兜底成员')} htmlFor="mx-member" hint={memberCandidates.length === 0 ? t('先把入站加入本组，再回来选兜底成员') : undefined}>
          <GlassSelectField id="mx-member" value={fbInbound} onChange={(e) => setFbInbound(e.target.value)}>
            <option value="">{t('请选择')}</option>
            {memberCandidates.map((i) => <option key={i.id} value={i.id}>{i.tag}</option>)}
          </GlassSelectField>
        </Field>
      )}
      <div className="toggle"><span>{t('启用')}</span><Switch label={t('启用')} on={enabled} onChange={setEnabled} /></div>
      {hasMembers && !enabled && <div className="hint">{t('已有成员时不能停用，请先把成员移出组')}</div>}
    </Modal>
  )
}

// MuxGroupsPanel: the node's SNI mux groups, under the inbound list.
function MuxGroupsPanel({ nodes, inbounds, groups, presetNode, onChanged }: { nodes: Node[]; inbounds: Inbound[]; groups: MuxGroup[]; presetNode?: string; onChanged: () => void }) {
  const [nodeId, setNodeId] = useState(presetNode ?? '')
  const [modal, setModal] = useState<MuxGroup | 'new' | null>(null)
  const confirm = useConfirm()
  const { run } = useAction()
  const adminNodes = nodes.filter((n) => !n.ownerId)
  const effNode = nodeId || presetNode || adminNodes[0]?.id || ''
  const rows = groups.filter((g) => g.nodeId === effNode)
  const fbLabel = (g: MuxGroup) => g.fallbackKind === 'external' || g.fallbackKind === 'local' ? g.fallbackTarget
    : g.fallbackKind === 'member' ? (inbounds.find((i) => i.id === g.fallbackInboundId)?.tag ?? '—') : t('不回落')
  return (
    <div className="card ib-mux" style={{ marginTop: 14 }}>
      <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
        <div>
          <b>{t('SNI 复用组（端口复用）')}</b>
          <div className="hint">{t('同组入站共用一个公网端口，节点 Agent 按 SNI 透传分流、不解密；成员各自使用自己的证书。')}</div>
        </div>
        <div className="row">
          <select className="input" style={{ width: 'auto' }} value={effNode} onChange={(e) => setNodeId(e.target.value)} aria-label={t('节点')}>
            {adminNodes.map((n) => <option key={n.id} value={n.id}>{n.name}</option>)}
          </select>
          <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={!adminNodes.length} onClick={() => setModal('new')}>{t('+ 新建复用组')}</GlassButton>
        </div>
      </div>
      {rows.length === 0 ? <Empty>{t('该节点还没有复用组')}</Empty> : (
        <table className="rtable">
          <thead><tr><th>{t('名称')}</th><th>{t('端口')}</th><th>{t('成员')}</th><th>{t('未命中回落')}</th><th>{t('状态')}</th><th /></tr></thead>
          <tbody>
            {rows.map((g) => (
              <tr key={g.id}>
                <td style={{ fontWeight: 500 }}>{g.name}</td>
                <td className="mono">{g.listen ? `${g.listen}:` : ''}{g.port}</td>
                <td>{inbounds.filter((i) => i.muxGroupId === g.id).map((i) => i.tag).join('、') || <span className="mute">{t('暂无成员（在入站编辑里加入）')}</span>}</td>
                <td className="mono small">{fbLabel(g)}</td>
                <td>{g.enabled ? t('启用') : t('已停用')}</td>
                <td className="rt-actions">
                  <div className="row" style={{ gap: 2 }}>
                    <GlassButton size="sm" onClick={() => setModal(g)}>{t('编辑')}</GlassButton>
                    <GlassButton size="sm" danger onClick={() => run(async () => {
                      if (!(await confirm(t('删除复用组「{name}」？', { name: g.name }), { danger: true, ok: t('删除') }))) return
                      await del('/mux-groups/' + g.id)
                      onChanged()
                    }, t('已删除'))}>{t('删除')}</GlassButton>
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {modal && <MuxGroupModal nodes={nodes} inbounds={inbounds} editing={modal === 'new' ? undefined : modal} presetNode={effNode}
        onClose={() => setModal(null)} onDone={() => { setModal(null); onChanged() }} />}
    </div>
  )
}

export default function Inbounds() {
  const { nodes } = useNodes()
  const [params] = useSearchParams()
  const [filter, setFilter] = useState<{ core?: CoreType; node?: string }>(params.get('node') ? { node: params.get('node')! } : {})
  const list = useLoad((signal) => get<Inbound[]>('/inbounds', signal))
  const muxList = useLoad((signal) => get<MuxGroup[]>('/mux-groups', signal))
  const muxNameOf = useMemo(() => { const m = new Map<string, string>(); for (const g of muxList.data ?? []) m.set(g.id, g.name); return m }, [muxList.data])
  const [hidden, setHidden] = useState<string[]>([])
  const undo = useUndo()
  const removeInbound = (i: Inbound) => {
    setHidden((h) => [...h, i.id])
    setDrawer(null)
    undo(t('已删除入站 {tag}', { tag: i.tag }), async () => { await del('/inbounds/' + i.id); list.reload() }, () => setHidden((h) => h.filter((x) => x !== i.id)))
  }
  const tagStats = useLoad((signal) => get<TagTrafficRow[]>('/stats/tags?kind=inbound', signal).catch(() => [] as TagTrafficRow[]))
  const trafficOf = useMemo(() => {
    const m = new Map<string, { up: number; down: number }>()
    for (const r of tagStats.data ?? []) m.set(r.nodeId + '/' + r.tag, { up: r.up, down: r.down })
    return m
  }, [tagStats.data])
  const [drawer, setDrawer] = useState<Inbound | 'new' | null>(null)
  const linkedInbound = params.get('inbound')
  const openedInbound = useRef<string | null>(null)
  useEffect(() => {
    if (!linkedInbound) { openedInbound.current = null; return }
    if (openedInbound.current === linkedInbound || !list.data) return
    const inbound = list.data.find((i) => i.id === linkedInbound)
    if (inbound) { openedInbound.current = linkedInbound; setDrawer(inbound) }
  }, [linkedInbound, list.data])
  const [snellSetup,setSnellSetup] = useState(false)
  const [snellNode,setSnellNode] = useState<string>()
  const [relayInbound, setRelayInbound] = useState<Inbound>()
  const [vpnExport, setVPNExport] = useState<Inbound>()
  const [cloning, setCloning] = useState<Inbound | null>(null)
  const [importing, setImporting] = useState(false)
  const [q, setQ] = useState('')
  const [sort, setSort] = useState<{ k: string; desc: boolean }>({ k: '', desc: false })
  const [sel, setSel] = useState<Set<string>>(new Set())
  const [bulk, setBulk] = useState<'port' | 'speed' | null>(null)
  const toast = useToast()
  const confirm = useConfirm()
  const { run } = useAction()
  const traffic = (i: Inbound) => { const t = trafficOf.get(i.nodeId + '/' + i.tag); return t ? t.up + t.down : 0 }
  const rows = useMemo(() => {
    const s = q.trim().toLowerCase()
    const out = (list.data ?? []).filter((i) => !hidden.includes(i.id) && (!filter.core || i.core === filter.core) && (!filter.node || i.nodeId === filter.node) &&
      (!s || [i.tag, i.remark ?? '', String(i.port), i.nodeName, i.protocol.type, i.transport.type].some((x) => x.toLowerCase().includes(s))))
    const key: Record<string, (i: Inbound) => string | number> = { tag: (i) => i.tag, node: (i) => i.nodeName, port: (i) => i.port, users: (i) => i.userCount, traffic }
    if (sort.k && key[sort.k]) {
      const f = key[sort.k]
      out.sort((a, b) => { const x = f(a), y = f(b); const r = x < y ? -1 : x > y ? 1 : 0; return sort.desc ? -r : r })
    }
    return out
  }, [list.data, filter, q, sort, trafficOf, hidden]) // eslint-disable-line react-hooks/exhaustive-deps
  const th = (k: string, label: string, title?: string) => (
    <th className="sortable" aria-sort={sort.k === k ? (sort.desc ? 'descending' : 'ascending') : 'none'} title={title}
      onClick={() => setSort((s) => (s.k === k ? { k, desc: !s.desc } : { k, desc: k === 'users' || k === 'traffic' }))}>
      {label}<span className="sort-ind">{sort.k === k ? (sort.desc ? <Icon.ArrowDown /> : <Icon.ArrowUp />) : <Icon.Sort />}</span>
    </th>
  )
  const totals = rows.reduce((a, i) => { const t = trafficOf.get(i.nodeId + '/' + i.tag); return t ? { up: a.up + t.up, down: a.down + t.down } : a }, { up: 0, down: 0 })
  const exportOne = (i: Inbound) => run(async () => downloadJSON(`inbound-${i.tag}.json`, await get(`/inbounds/${i.id}/export`)), t('已导出'))
  const resetTraffic = async (i?: Inbound) => {
    if (!(await confirm(i ? t('清零入站 {tag} 的流量统计？', { tag: i.tag }) : t('清零全部入站的流量统计？'), { danger: !i, ok: t('清零') }))) return
    run(async () => { await post('/stats/tags/reset', i ? { kind: 'inbound', nodeId: i.nodeId, tag: i.tag } : { kind: 'inbound' }); tagStats.reload() }, t('已清零'))
  }
  const usedCores = [...new Set((list.data ?? []).map((i) => i.core))]
  const masterOf = useMemo(() => {
    const m: Record<string, string> = {}
    for (const i of list.data ?? []) for (const f of i.protocol.fallbacks ?? []) m[f.inboundId] = i.tag
    return m
  }, [list.data])

  const toggle = async (i: Inbound) => {
    try {
      await put('/inbounds/' + i.id, { ...i, enabled: !i.enabled, groupIds: undefined })
      list.reload()
    } catch (e) { toast(String(e), true) }
  }

  return (
    <>
      <PageHeader title={t('入站')} sub={t('一个入站 = 节点 × 内核 × 协议 × 传输 × 安全')}>
          <details className="menu">
            <summary className="btn">{t('更多')}</summary>
            <div className="menu-list" onClick={(e) => { (e.currentTarget.parentElement as HTMLDetailsElement).open = false }}>
              <button type="button" disabled={!nodes.length} onClick={() => setImporting(true)}>{t('导入入站 JSON')}</button>
              <button type="button" disabled={!rows.length} onClick={() => run(async () => downloadJSON('polaris-inbounds.json', await Promise.all(rows.map((i) => get(`/inbounds/${i.id}/export`)))), t('已导出'))}>{t('导出当前列表')}</button>
              <button type="button" onClick={() => resetTraffic()}>{t('清零全部入站流量')}</button>
            </div>
          </details>
          <GlassButton size="md" disabled={!nodes.length} onClick={() => setSnellSetup(true)}>{t('Snell 入站')}</GlassButton>
          <GlassButton size="md" material="tinted" disabled={!nodes.length} onClick={() => {setSnellNode(undefined);setDrawer('new')}}>{t('+ 新建入站')}</GlassButton>
      </PageHeader>
      <Toolbar className="ib-toolbar" label={t('筛选')}>
        {sel.size > 0 ? (
          <>
            <b>{t('已选 {n} 个', { n: sel.size })}</b><span className="spacer" />
            <GlassButton size="sm" onClick={() => setBulk('port')}>{t('修改端口')}</GlassButton>
            <GlassButton size="sm" onClick={() => setBulk('speed')}>{t('设置限速')}</GlassButton>
            <GlassButton size="sm" onClick={() => run(async () => { await post('/inbounds/bulk', { ids: [...sel], action: 'enable' }); list.reload() }, t('已启用'))}>{t('启用')}</GlassButton>
            <GlassButton size="sm" onClick={() => run(async () => { await post('/inbounds/bulk', { ids: [...sel], action: 'disable' }); list.reload() }, t('已停用'))}>{t('停用')}</GlassButton>
            <GlassButton size="sm" ghost onClick={() => setSel(new Set())}>{t('取消选择')}</GlassButton>
          </>
        ) : (
          <>
            <input className="input search" placeholder={t('搜索标签 / 备注 / 端口 / 节点')} value={q} onChange={(e) => setQ(e.target.value)} style={{ width: 'auto' }} aria-label={t('搜索入站')} />
            <div className="chips">
              <button className={'chip' + (!filter.core && !filter.node ? ' on' : '')} type="button" onClick={() => setFilter({})}>{t('全部')}</button>
              {usedCores.map((c) => <button key={c} className={'chip' + (filter.core === c ? ' on' : '')} type="button" onClick={() => setFilter({ core: c })}>{coreLabel[c]}</button>)}
              {nodes.map((n) => <button key={n.id} className={'chip' + (filter.node === n.id ? ' on' : '')} type="button" onClick={() => setFilter({ node: n.id })}>{n.name}</button>)}
            </div>
          </>
        )}
      </Toolbar>
      <div className="card flush scroll ib-list">
        {rows.length === 0 ? <Empty>{list.loading ? t('加载中…') : t('还没有入站')}</Empty> : (
          <table className="rtable">
            <thead><tr><th style={{ width: 32 }} onClick={(e) => e.stopPropagation()}><input type="checkbox" aria-label={t('全选')} checked={rows.length > 0 && rows.every((i) => sel.has(i.id))}
              onChange={(e) => setSel(e.target.checked ? new Set(rows.map((i) => i.id)) : new Set())} /></th>{th('tag', t('标签'))}{th('node', t('节点 / 内核'))}<th>{t('协议')}</th><th>{t('传输 · 安全')}</th>{th('port', t('端口'))}{th('users', t('授权用户'))}{th('traffic', t('流量'), t('全部入站流量 ↑{up} ↓{down}', { up: bytes(totals.up), down: bytes(totals.down) }))}<th /></tr></thead>
            <tbody>
              {rows.map((i) => (
                <tr key={i.id} className="clickable" onClick={() => setDrawer(i)}>
                  <td className="rt-check" onClick={(e) => e.stopPropagation()}><input type="checkbox" aria-label={t('选择 {tag}', { tag: i.tag })} checked={sel.has(i.id)}
                    onChange={(e) => setSel((x) => { const n = new Set(x); if (e.target.checked) n.add(i.id); else n.delete(i.id); return n })} /></td>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{i.tag}{i.templateId && <span className="tag" style={{ marginLeft: 6 }}>{t('模板')}</span>}
                    {(i.protocol.fallbacks?.length ?? 0) > 0 && <span className="tag xray" style={{ marginLeft: 6 }}>{t('{n} 个回落', { n: i.protocol.fallbacks!.length })}</span>}
                    {i.muxGroupId && <span className="tag" style={{ marginLeft: 6 }}>{t('复用组 {name}', { name: muxNameOf.get(i.muxGroupId) ?? '' })}</span>}
                    {masterOf[i.id] && <span className="tag" style={{ marginLeft: 6 }}>{t('经 {tag} 回落', { tag: masterOf[i.id] })}</span>}
                    {i.speedLimitMbps > 0 && <span className="tag" style={{ marginLeft: 6 }}>{t('限速 {n}M', { n: i.speedLimitMbps })}</span>}
                    {i.dispatchBlock && <div className="small" style={{ color: 'var(--bad)', marginTop: 3 }}>⚠ {t('未下发：{reason}', { reason: dispatchBlockText(i.dispatchBlock) })}</div>}</td>
                  <td data-label={t('节点')}><div>{i.nodeName} <span className={coreTagClass(i.core)}>{coreShort[i.core]}</span></div></td>
                  <td data-label={t('协议')}>{inboundSummary(i).split(' · ')[0]}</td>
                  <td data-label={t('传输 · 安全')}>{inboundSummary(i).split(' · ').slice(1).join(' · ')}</td>
                  <td data-label={t('端口')} className="mono">{portLabel(i)}<HealthDot h={i.health} /></td>
                  <td data-label={t('授权用户')} className="mono">{i.userCount}</td>
                  <td data-label={t('流量')} className="mono small">{(() => { const t = trafficOf.get(i.nodeId + '/' + i.tag); return t ? <>↑ {bytes(t.up)}<br />↓ {bytes(t.down)}</> : '—' })()}</td>
                  <td className="rt-actions" onClick={(e) => e.stopPropagation()}>
                    <div className="row" style={{ flexWrap: 'wrap', gap: 2, alignItems: 'center' }}>
                      <Switch label={t('启用')} on={i.enabled} onChange={() => toggle(i)} />
                      <GlassButton size="sm" onClick={() => setRelayInbound(i)}>{t('中转')}</GlassButton>
                      {isVPNInbound(i) && <GlassButton size="sm" onClick={() => setVPNExport(i)}>{t('客户端配置')}</GlassButton>}
                      <button className="icon-btn" type="button" title={t('复制到…（同节点或其他节点）')} aria-label={t('复制入站')} onClick={() => setCloning(i)}><Icon.Copy /></button>
                      <button className="icon-btn" type="button" title={t('导出 JSON')} aria-label={t('导出入站')} onClick={() => exportOne(i)}><Icon.Download /></button>
                      <button className="icon-btn" type="button" title={t('清零流量统计')} aria-label={t('清零流量')} onClick={() => resetTraffic(i)}><Icon.Reset /></button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
      <MuxGroupsPanel nodes={nodes} inbounds={list.data ?? []} groups={muxList.data ?? []} presetNode={filter.node} onChanged={() => { muxList.reload(); list.reload() }} />
      {relayInbound && <RelayManager inbound={relayInbound} nodes={nodes} onClose={() => setRelayInbound(undefined)} onChanged={list.reload} />}
      {vpnExport && <VPNExportModal inbound={vpnExport} onClose={() => setVPNExport(undefined)} />}
      {bulk && <BulkModal kind={bulk} ids={[...sel]} onClose={() => setBulk(null)} onDone={() => list.reload()} />}
      {cloning && <CloneModal inbound={cloning} nodes={nodes} onClose={() => setCloning(null)} onDone={() => { setCloning(null); list.reload() }} />}
      {importing && <ImportInboundModal nodes={nodes} onClose={() => setImporting(false)} onDone={() => { setImporting(false); list.reload() }} />}
      {snellSetup && <SnellSetup nodes={nodes} initialNode={filter.node} onClose={() => setSnellSetup(false)} onCreate={(id) => {setSnellNode(id);setSnellSetup(false);setDrawer('new')}} />}
      {drawer && <InboundDrawer nodes={nodes} snellNode={drawer === 'new' ? snellNode : undefined} editing={drawer === 'new' ? undefined : drawer} onClose={() => setDrawer(null)} onSaved={() => { list.reload(); muxList.reload(); if (drawer === 'new') setDrawer(null) }} onDelete={removeInbound} />}
    </>
  )
}
