import { SettingsGate, readSettings } from '../components/SettingsLoad'
import {GlassButton, GlassFieldInput, GlassSelectField} from '../components/glass'
import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { api, API, ApiError, del, get, post, put } from '../api'
import { useNodes } from '../App'
import { copyText, Drawer, Empty, Field, Modal, Switch, fromLines, toLines, useAction, useConfirm, useLoad, useToast } from '../components/ui'
import { cdnPorts, cdnScheme } from '../cdn'
import { ago, coreShort, inboundSummary, protoLabel } from '../format'
import { t, tr } from '../i18n'
import CDNAddressTools from '../components/CDNAddressTools'
import CDNTunnelConfig from '../components/CDNTunnelConfig'
import CDNTunnelAgent from '../components/CDNTunnelAgent'
import CDNRegionSelect from '../components/CDNRegionSelect'
import GeoPicker from '../components/GeoPicker'
import WarpDialog from '../components/WarpDialog'
import type { CapSet, CDNProfile, Chain, ChainHop, Inbound, Node, Outbound, RouteMatch, RoutingRule, RulePreset, RuleSet, SourceNode } from '../types'
import { DNSSettings, RuleSets } from './DNSRules'

type Tab = 'chains' | 'cdn' | 'routing' | 'rulesets' | 'dns'

function hopInbound(ins: Inbound[], id?: string) { return ins.find((i) => i.id === id) }

function ChainCard({ c, nodes, inbounds, chains, onEdit, onChanged }: { c: Chain; nodes: Node[]; inbounds: Inbound[]; chains: Chain[]; onEdit: () => void; onChanged: () => void }) {
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const name = (id: string) => nodes.find((n) => n.id === id)?.name ?? id
  const landing = c.hops[c.hops.length - 1]
  const landIn = hopInbound(inbounds, landing?.inboundId)
  const firstIn = c.mode === 'proxy' ? hopInbound(inbounds, c.hops[0]?.inboundId) : landIn
  const probe = (i: number) => c.probe?.find((p) => p.nodeId === c.hops[i]?.nodeId)
  const allOk = c.probe?.length === c.hops.length && c.hops.every((h) => c.probe?.some((p) => p.nodeId === h.nodeId && p.ok && !p.skipped))
  const anyBad = c.probe?.some((p) => !p.ok && !p.skipped)
  const participants = c.hops.map((h) => nodes.find((n) => n.id === h.nodeId))
  const conflicting = c.mode === 'proxy' && (c.hops.slice(0, -1).some((h) => hopInbound(inbounds, h.inboundId)?.outboundTag) || chains.some((other) => other.id !== c.id && other.mode === 'proxy' && !other.disabled && other.hops.slice(0, -1).some((h) => c.hops.slice(0, -1).some((own) => own.inboundId === h.inboundId))))
  const deployment = c.disabled ? t('已停用') : c.configurationIssues?.length ? t('配置不兼容') : c.published === false ? t('未发布到订阅') : conflicting ? t('路由冲突') : participants.some((n) => !n || n.status !== 'online') ? t('节点离线') : participants.some((n) => n?.lastError) ? t('下发失败') : participants.some((n) => n && n.appliedRev < n.desiredRev) ? t('等待配置应用') : ''
  return (
    <article className="card" aria-label={c.name} style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <div>
          <h2>{c.mode === 'l4' ? t('{from} ⇢ {to}（L4 转发）', { from: name(c.hops[0].nodeId), to: name(landing.nodeId) }) : c.hops.map((h) => name(h.nodeId)).join(' → ')}</h2>
          <div className="sub">{c.mode === 'l4' ? t('端口转发 · {from}:{port} → {to}:{toPort} · 不解密', { from: name(c.hops[0].nodeId), port: c.hops[0].port, to: name(landing.nodeId), toPort: landIn?.port ?? '?' }) : t('协议中转 · 默认订阅名称包含「{name}」', { name: c.name })}{c.remark ? ' · ' + c.remark : ''}</div>
        </div>
        <span className={'st ' + (deployment || anyBad ? 'warn' : allOk ? 'ok' : 'off')}>{deployment || (allOk ? t('● 网络检查通过') : anyBad ? t('● 部分跳异常') : t('未完成网络检查'))}</span>
      </div>
      <div className="path">
        <div className="hop"><b>{t('客户端')}</b><span>{firstIn ? `${protoLabel[firstIn.protocol.type]}-${firstIn.transport.type}` : '—'}</span></div>
        {c.hops.map((h, i) => {
          const ib = hopInbound(inbounds, h.inboundId)
          const last = i === c.hops.length - 1
          const p = i === 0 ? undefined : probe(i - 1)
          return (
            <span key={i} style={{ display: 'contents' }}>
              <div className="arrow" title={p?.error} aria-hidden="true"><span>{p && !p.skipped ? (p.ok ? `${p.latencyMs} ms` : t('失败')) : '—'}</span><i className="arr-glyph">→</i></div>
              <div className={'hop' + (last ? ' land' : '')}>
                <b>{name(h.nodeId)}</b>
                <span>{c.mode === 'l4' && !last ? t('转发器 · realm') : ib ? `${ib.tag} · ${coreShort[ib.core]}` : '—'}</span>
              </div>
            </span>
          )
        })}
        <div className="arrow" aria-hidden="true"><span>{probe(c.hops.length - 1)?.ok ? `${probe(c.hops.length - 1)!.latencyMs} ms` : '—'}</span><i className="arr-glyph">→</i></div>
        <div className="hop"><b>{t('出口')}</b><span>{t('见落地节点路由')}</span></div>
      </div>
      {!!c.configurationIssues?.length && <div className="note bad" role="status">
        <b>{t('配置不兼容')}</b>
        {c.configurationIssues.map((issue, i) => <div key={i} style={{ overflowWrap: 'anywhere' }}>{tr(issue)}</div>)}
        <div>{t('请更换兼容的落地入站，或调整入口内核后重新保存下发。')}</div>
      </div>}
      {c.mode === 'proxy' && <div className="note small">
        {t('复用已选入站，不会新增监听端口。客户端连接入口入站，后续跳使用服务账号；订阅可见性取决于入口入站的用户授权。')}
        <div>{t('入口仅随链路发布；删除链路或撤销入口后，订阅不再展示，也不会自动恢复直连。')}</div>
        {firstIn && <div><b>{t('客户端入口')}</b>：{name(firstIn.nodeId)} / {firstIn.tag} · {protoLabel[firstIn.protocol.type]} · :{firstIn.port}</div>}
        {firstIn?.userCount === 0 && <div>{t('入口尚无授权用户，请检查入口入站的用户分组或直接授权。')}</div>}
        {conflicting && <div>{t('入口被重复绑定或已指定其他出站，链路路由可能被覆盖。请为不同协议链路使用独立入站，并解除入口的出站绑定。')}</div>}
      </div>}
      <div className="hint">{t('探测仅检查节点间端口和落地自身出口，未验证客户端入口、代理认证或整条链路的数据传输。')}</div>
      <div className="row">
        {firstIn && <Link className="btn sm" to={`/inbounds?node=${encodeURIComponent(firstIn.nodeId)}&inbound=${encodeURIComponent(firstIn.id)}`}>{t('打开入口入站')}</Link>}
        {landIn && landIn.id !== firstIn?.id && <Link className="btn sm" to={`/inbounds?node=${encodeURIComponent(landIn.nodeId)}&inbound=${encodeURIComponent(landIn.id)}`}>{t('打开落地入站')}</Link>}
        <GlassButton size="sm" disabled={busy} onClick={() => run(async () => { await post(`/chains/${c.id}/probe`); onChanged() }, t('探测完成'))}>{t('立即探测')}</GlassButton>
        <GlassButton size="sm" onClick={onEdit}>{t('编辑')}</GlassButton>
        <GlassButton size="sm" danger onClick={async () => {
          run(async () => {
            const preview = await post<{ etag: string; blocked: boolean; references: { kind: string; resourceId: string }[]; warnings: string[]; nodes: { name: string }[]; endpointIds: string[]; outboundIds: string[]; routingRuleIds: string[]; serviceUserIds: string[] }>(`/chains/${c.id}/change-preview`, { action: 'delete' })
            if (preview.blocked) throw new Error(t('仍有外部引用，解除引用后才能执行。') + '\n' + preview.references.map((r) => `${r.kind}: ${r.resourceId}`).join('\n'))
            const detail = [t('删除链路 {name}？相关出站、路由和服务账号会一并回收。', { name: c.name }), preview.nodes.map((n) => n.name).join(' → '), `${t('涉及发布入口')} ${preview.endpointIds.length} · ${t('出站')} ${preview.outboundIds.length} · ${t('路由规则')} ${preview.routingRuleIds.length} · ${t('服务身份')} ${preview.serviceUserIds.length}`, ...preview.warnings].join('\n')
            if (await confirm(detail, { danger: true })) { await api('DELETE', '/chains/' + c.id, undefined, { 'If-Match': preview.etag }); onChanged() }
          })
        }}>{t('删除')}</GlassButton>
        {c.probedAt && <span className="small mute">{t('上次探测 {ago}', { ago: ago(c.probedAt) })}</span>}
      </div>
    </article>
  )
}

function ChainDrawer({ chain, nodes, inbounds, onClose, onSaved }: { chain?: Chain; nodes: Node[]; inbounds: Inbound[]; onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState(chain?.name ?? '')
  const [mode, setMode] = useState<'l4' | 'proxy'>(chain?.mode ?? 'l4')
  const [hops, setHops] = useState<ChainHop[]>(chain?.hops ?? [{ nodeId: '', port: 30000 }, { nodeId: '' }])
  const [remark, setRemark] = useState(chain?.remark ?? '')
  const { busy, run } = useAction()
  const setHop = (i: number, h: Partial<ChainHop>) => setHops((x) => x.map((y, j) => (j === i ? { ...y, ...h } : y)))
  const nodeIns = (id: string) => inbounds.filter((i) => i.nodeId === id)
  return (
    <Drawer title={chain ? t('编辑链路') : t('新建链路')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !name} onClick={() => run(async () => {
        const body = { name, mode, remark, hops: hops.map((h, i) => ({ nodeId: h.nodeId, inboundId: i === hops.length - 1 || mode === 'proxy' ? h.inboundId : undefined, port: mode === 'l4' && i < hops.length - 1 ? Number(h.port) : undefined })) }
        if (chain) await put('/chains/' + chain.id, body)
        else await post('/chains', body)
        onSaved()
      }, t('已保存并下发'))}>{t('保存')}</GlassButton>
    </>}>
      <Field label={t('名称')} htmlFor="ch-name"><GlassFieldInput id="ch-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="hk-relay → jp" /></Field>
      <Field label={t('模式')}>
        <div className="seg">
          <button type="button" className={'opt' + (mode === 'l4' ? ' on' : '')} onClick={() => setMode('l4')}>{t('L4 端口转发')}<small>{t('不解密，REALITY / Hy2 原样透传；在落地统计')}</small></button>
          <button type="button" className={'opt' + (mode === 'proxy' ? ' on' : '')} onClick={() => setMode('proxy')}>{t('协议中转')}<small>{t('中转跑入站解密再转发；可在中转分流')}</small></button>
        </div>
      </Field>
      {hops.map((h, i) => {
        const last = i === hops.length - 1
        return (
          <div key={i} className="card" style={{ padding: 14, display: 'flex', flexDirection: 'column', gap: 10 }}>
            <div className="row" style={{ justifyContent: 'space-between' }}>
              <b>{last ? t('落地') : t('中转 {n}', { n: i + 1 })}</b>
              {!last && hops.length > 2 && <button className="link" type="button" onClick={() => setHops((x) => x.filter((_, j) => j !== i))}>{t('移除')}</button>}
            </div>
            <div className="form-grid">
              <Field label={t('节点')}>
                <GlassSelectField value={h.nodeId} onChange={(e) => setHop(i, { nodeId: e.target.value, inboundId: undefined })}>
                  <option value="">{t('选择节点')}</option>
                  {nodes.map((n) => <option key={n.id} value={n.id}>{n.name}</option>)}
                </GlassSelectField>
              </Field>
              {mode === 'l4' && !last ? (
                <Field label={t('转发监听端口')}><GlassFieldInput inputClassName="mono" value={h.port ?? ''} onChange={(e) => setHop(i, { port: Number(e.target.value) || undefined })} /></Field>
              ) : (
                <Field label={last ? t('落地入站') : t('中转入站')}>
                  <GlassSelectField value={h.inboundId ?? ''} onChange={(e) => setHop(i, { inboundId: e.target.value })}>
                    <option value="">{t('选择入站')}</option>
                    {nodeIns(h.nodeId).map((ib) => <option key={ib.id} value={ib.id} disabled={!ib.enabled || (!last && !!ib.outboundTag)}>{ib.tag} · {inboundSummary(ib)}{!ib.enabled ? ` · ${t('已停用')}` : !last && ib.outboundTag ? ` · ${t('已绑定出站')}` : ''}</option>)}
                  </GlassSelectField>
                </Field>
              )}
            </div>
          </div>
        )
      })}
      {hops.length < 4 && <div><GlassButton size="sm" onClick={() => setHops((x) => [...x.slice(0, -1), { nodeId: '', port: 30000 }, x[x.length - 1]])}>{t('+ 增加中转跳（最多 3 跳）')}</GlassButton></div>}
      <Field label={t('备注')} htmlFor="ch-remark"><GlassFieldInput id="ch-remark" value={remark} onChange={(e) => setRemark(e.target.value)} /></Field>
      {mode === 'proxy' && <div className="hint">{t('下一跳的协议和传输必须受上游内核支持。sing-box 不支持 XHTTP 出站；保留 AnyTLS 入口时，可选择兼容的 WS / gRPC 落地。')}</div>}
      <div className="note">{mode === 'l4' ? t('保存后自动在落地入站上添加「中转」入口，订阅里生成「[中转名] → [落地名]」节点。') : <>{t('协议中转复用所选入站，并为其创建出站、路由和服务账号，不会新增入站。需要独立入口时，请先克隆入站并授权用户；同一入站只能用于一条协议中转路径。')}<div>{t('入口仅随链路发布；删除链路或撤销入口后，订阅不再展示，也不会自动恢复直连。')}</div></>}</div>
    </Drawer>
  )
}

function CDNDrawer({ profile, others = [], onClose, onSaved }: { profile?: CDNProfile; others?: CDNProfile[]; onClose: () => void; onSaved: () => void }) {
  const [f, setF] = useState({
    originMode: profile?.originMode || 'direct', tunnelId: profile?.tunnelId || '',
    scheme: cdnScheme(profile), name: profile?.name ?? '', provider: profile?.provider ?? 'cloudflare', originDomain: profile?.originDomain ?? '', tlsMode: profile?.tlsMode ?? 'full_strict',
    ports: (profile?.ports ?? cdnPorts(cdnScheme(profile))).join(', '), preferredIps: toLines(profile?.preferredIps.filter((a) => !(profile.pinnedHosts ?? []).includes(a))), pinnedHosts: toLines(profile?.pinnedHosts), ipSourceUrl: profile?.ipSourceUrl ?? '',
    ipTopN: String(profile?.ipTopN ?? 0), expandPerIp: profile?.expandPerIp ?? false, autoDns: profile?.autoDns ?? false, caddyFronting: profile?.caddyFronting ?? false, apiToken: '',
    nodeCheck: profile?.nodeCheck ?? false, staleHours: String(profile?.staleHours ?? 24), carrierSplit: profile?.carrierSplit ?? false, regionSplit: profile?.regionSplit ?? false,
  })
  const [automaticEdited, setAutomaticEdited] = useState(false)
  const fixedCount = new Set(fromLines(f.pinnedHosts)).size
  const automaticCount = new Set(fromLines(f.preferredIps)).size
  const set = (k: string, v: unknown) => setF((x) => ({ ...x, [k]: v }))
  const { busy, run } = useAction()
  // Profiles to copy preferred IPs from: those that have any.
  const sources = others.filter((o) => o.id !== profile?.id && (o.preferredIps.length > 0 || (o.pinnedHosts ?? []).length > 0 || o.ipSourceUrl))
  const copyFrom = (id: string) => {
    const o = sources.find((x) => x.id === id)
    // Copy retained addresses separately; source domains come from the copied URL.
    const isIP = (a: string) => /^[\d.]+$/.test(a) || a.includes(':')
    if (o) { setAutomaticEdited(true); setF((x) => ({ ...x, preferredIps: toLines(o.preferredIps.filter((a) => isIP(a) && !(o.pinnedHosts ?? []).includes(a))), pinnedHosts: toLines(o.pinnedHosts), ipSourceUrl: o.ipSourceUrl, ipTopN: String(o.ipTopN || 0), expandPerIp: o.expandPerIp })) }
  }
  return (
    <Drawer title={profile ? t('CDN 配置档 · {name}', { name: profile.name }) : t('新建 CDN 配置档')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !f.name || !f.originDomain} onClick={() => run(async () => {
        const body = { ...f, ports: f.ports.split(/[,\s]+/).map(Number).filter(Boolean), preferredIps: !profile || automaticEdited ? fromLines(f.preferredIps) : undefined, pinnedHosts: fromLines(f.pinnedHosts), ipTopN: Number(f.ipTopN) || 0, staleHours: Number(f.staleHours) || 0 }
        if (profile) await put('/cdn-profiles/' + profile.id, body)
        else await post('/cdn-profiles', body)
        onSaved()
      }, t('已保存'))}>{t('保存')}</GlassButton>
    </>}>
      <div className="form-grid">
        <Field label={t('名称')} htmlFor="cdn-name"><GlassFieldInput id="cdn-name" value={f.name} onChange={(e) => set('name', e.target.value)} placeholder="cf-main" /></Field>
        <Field label={t('服务商')}>
          <GlassSelectField disabled={f.originMode === 'tunnel'} value={f.provider} onChange={(e) => set('provider', e.target.value)}><option value="cloudflare">Cloudflare</option><option value="other">{t('其他')}</option></GlassSelectField>
        </Field>
        <Field label={t('回源方式')} htmlFor="cdn-origin-mode" full>
          <GlassSelectField id="cdn-origin-mode" disabled={!!profile?.tunnelManaged} value={f.originMode} onChange={(e) => setF((x) => ({ ...x, originMode: e.target.value as 'direct' | 'tunnel', ...(e.target.value === 'tunnel' ? { provider: 'cloudflare', scheme: 'https', ports: '443', caddyFronting: false } : {}) }))}>
            <option value="direct">{t('公网回源')}</option><option value="tunnel">Cloudflare Tunnel (Argo)</option>
          </GlassSelectField>
        </Field>
        {f.originMode === 'tunnel' && <Field label="Tunnel UUID" htmlFor="cdn-tunnel-id" full hint={t('填写已有命名隧道的 UUID，不是 Token。每个配置档只关联同一台节点；保存后可选择 Agent 托管。')}><GlassFieldInput inputClassName="mono" id="cdn-tunnel-id" disabled={!!profile?.tunnelManaged} value={f.tunnelId} onChange={(e) => set('tunnelId', e.target.value)} placeholder="00000000-0000-0000-0000-000000000000" /></Field>}
        <Field label={t('回源域名')} htmlFor="cdn-origin" full hint={t('使用相同 CDN 协议的节点可共用配置档；HTTP 和 HTTPS 分别建档。共享节点会自动分配回源域名，可在「服务节点」查看。')}><GlassFieldInput inputClassName="mono" id="cdn-origin" value={f.originDomain} onChange={(e) => set('originDomain', e.target.value)} placeholder="sub.example.com" /></Field>
        <Field label={t('CDN 协议')} htmlFor="cdn-scheme" full hint={t('选择客户端到 CDN 的 HTTP 或 HTTPS 协议；回源 SSL 模式单独设置。切换协议后重置可用端口，可再调整顺序。')}>
          <GlassSelectField id="cdn-scheme" disabled={f.originMode === 'tunnel'} value={f.scheme} onChange={(e) => setF((x) => ({ ...x, scheme: e.target.value as 'http' | 'https', ports: cdnPorts(e.target.value).join(', '), caddyFronting: e.target.value === 'http' ? false : x.caddyFronting }))}>
            <option value="https">{t('HTTPS（TLS）')}</option><option value="http">{t('HTTP（明文）')}</option>
          </GlassSelectField>
        </Field>
        {f.scheme === 'http' && <div className="note warn" style={{ gridColumn: '1 / -1' }}>{t('HTTP CDN 使用明文连接和 HTTP 回源，Cloudflare 入站应关闭 TLS。若站点开启强制 HTTPS 或重定向规则，HTTP 节点将无法连接。')}</div>}
        {f.originMode !== 'tunnel' && <Field label={t('TLS 模式')} htmlFor="cdn-origin-tls">
          <GlassSelectField id="cdn-origin-tls" disabled={f.scheme === 'http'} value={f.tlsMode} onChange={(e) => set('tlsMode', e.target.value)}><option value="full_strict">Full (strict)</option><option value="full">Full</option><option value="flexible">Flexible</option></GlassSelectField>
        </Field>}
        {f.originMode !== 'tunnel' && f.provider === 'cloudflare' && f.scheme === 'https' && <div className="hint" style={{ gridColumn: '1 / -1' }}>{
          f.tlsMode === 'full_strict' ? t('Full (strict)：Cloudflare 校验节点证书，证书必须包含回源域名（或用「同步 DNS」签发的 Origin 证书），否则报 526。')
            : f.tlsMode === 'full' ? t('Full：Cloudflare 用 HTTPS 回源但不校验证书，节点上任意证书都行，入站必须开 TLS。')
              : t('Flexible 仅在 HTTPS 443 使用 HTTP 80 回源；其他 HTTPS 端口回落到 Full，需要 TLS。')}
          {' '}{t('这里的设置要和 Cloudflare 后台「SSL/TLS」一致：点「同步 DNS」会替你改（对整个域名生效）。')}</div>}
        <Field label={t('可用端口')} htmlFor="cdn-ports" hint={f.provider === 'cloudflare' ? t('Cloudflare 的 {scheme} 端口：{ports}。第一个为默认连接端口。', { scheme: f.scheme.toUpperCase(), ports: cdnPorts(f.scheme).join('、') }) : undefined}><GlassFieldInput inputClassName="mono" id="cdn-ports" disabled={f.originMode === 'tunnel'} value={f.ports} onChange={(e) => set('ports', e.target.value)} /></Field>
        {profile?.tokenSource === 'profile' && <Field label="Cloudflare API Token" full hint={t('这个配置档有单独保存的 Token（旧版本填写），留空保持不变。新配置档统一用「CDN 配置档」页的 CDN Token')}>
          <GlassFieldInput inputClassName="mono" type="password" value={f.apiToken} onChange={(e) => set('apiToken', e.target.value)} autoComplete="off" />
        </Field>}
        {sources.length > 0 && <Field label={t('从其他配置档复制优选 IP')} full hint={t('复制所选配置档的优选 IP、固定优选地址（IP / 域名）、来源 URL 和订阅展开设置，保存后生效')}>
          <GlassSelectField value="" onChange={(e) => copyFrom(e.target.value)} aria-label={t('从其他配置档复制优选 IP')}>
            <option value="">{t('选择配置档…')}</option>
            {sources.map((o) => <option key={o.id} value={o.id}>{o.name}（{t('{n} 个 IP', { n: o.preferredIps.length })}{o.ipSourceUrl ? ' · ' + t('有来源 URL') : ''}）</option>)}
          </GlassSelectField>
        </Field>}
        <section className="cdn-editor-section" aria-label={t('公共优选地址池')}>
          <div className="cdn-editor-heading"><h3>{t('公共优选地址池')}</h3><span className="sub">{t('{fixed} 个固定 · {automatic} 个自动／临时', { fixed: fixedCount, automatic: automaticCount })}</span></div>
          <p className="hint">{t('此处维护配置档的公共地址。用户可在用户中心维护个人池；个人池无可用地址时使用这里的公共池。')}</p>
          <div className="toggle"><span>{t('订阅按优选 IP 展开（一个 IP 一个节点）')}</span><Switch label={t('展开')} on={f.expandPerIp} onChange={(v) => set('expandPerIp', v)} /></div>
          {!f.expandPerIp && <p className="note warn" role="status">{t('尚未开启订阅展开，下面的地址会保存，但当前订阅仍使用入口指定地址或回源域名。')}</p>}
          <Field label={t('固定优选地址（IP / 域名）')} htmlFor="cdn-pinned-hosts" hint={t('手动长期保留，一行一个公网 IP 或完整域名，不带协议、端口或路径。来源刷新和测速上报不会覆盖。')}>
            <textarea id="cdn-pinned-hosts" className="input mono" rows={6} value={f.pinnedHosts} onChange={(e) => set('pinnedHosts', e.target.value)} placeholder={'104.16.1.1\n2606:4700::1\nbest.example.com'} />
          </Field>
          <div className="cdn-editor-divider"><h3>{t('自动来源与临时地址')}</h3><p className="hint">{t('来源 URL 和测速点会更新这部分地址。需要保留的地址请移入上方固定列表。')}</p></div>
          <Field label={t('优选 IP 来源 URL')} htmlFor="cdn-ip-source" hint={t('每 6 小时拉取；每行一个 IP 或域名，支持 ip:port / CSV')}><GlassFieldInput inputClassName="mono" id="cdn-ip-source" type="url" value={f.ipSourceUrl} onChange={(e) => set('ipSourceUrl', e.target.value)} placeholder="https://example.com/addresses.txt" /></Field>
          <Field label={t('临时优选地址')} htmlFor="cdn-preferred-ips" hint={t('未编辑时，保存配置会保留服务器最新测速结果；手动修改后会替换当前自动列表，之后仍可能被来源刷新或测速上报替换。')}>
            <textarea id="cdn-preferred-ips" className="input mono" rows={5} value={f.preferredIps} onChange={(e) => { setAutomaticEdited(true); set('preferredIps', e.target.value) }} />
          </Field>
          <div className="cdn-editor-actions"><span className="hint">{automaticEdited ? t('自动列表已编辑，保存后替换当前内容。') : t('自动列表未编辑，保存时保留服务器最新内容。')}</span><GlassButton size="sm" disabled={!automaticCount} onClick={() => {
            setF((x) => ({ ...x, pinnedHosts: toLines([...new Set([...fromLines(x.pinnedHosts), ...fromLines(x.preferredIps)])]), preferredIps: '' }))
            setAutomaticEdited(true)
          }}>{t('全部转为固定地址')}</GlassButton></div>
          <div className="form-grid">
            <Field label={t('订阅取前 N 个')} htmlFor="cdn-top-n" hint={t('只限制自动地址，0 为全部；固定地址不占名额。')}><GlassFieldInput inputClassName="mono" id="cdn-top-n" type="number" min={0} step={1} value={f.ipTopN} onChange={(e) => set('ipTopN', e.target.value)} /></Field>
            <Field label={t('测速点多久没上报就告警（小时）')} htmlFor="cdn-stale-hours" hint={t('只在有测速点上报过时生效；过期后遵循地址策略')}><GlassFieldInput inputClassName="mono" id="cdn-stale-hours" type="number" min={0} max={720} step={1} value={f.staleHours} onChange={(e) => set('staleHours', e.target.value)} /></Field>
          </div>
          <p className="hint">{t('公共池订阅顺序：通过筛选的前 N 个自动地址，再追加全部固定地址；禁用或检测失败的地址会过滤。入口已指定连接地址时，继续使用入口设置。')}</p>
        </section>
      </div>
      <div className="toggle"><span>{t('节点检测：每 30 分钟由在线节点连接各优选 IP，所有节点都连不上的不放进订阅')}</span><Switch label={t('节点检测')} on={f.nodeCheck} onChange={(v) => set('nodeCheck', v)} /></div>
      <Field label={t('优选地址分配')} hint={t('用户个人列表优先；共享结果按所选方式匹配。地区无结果时先回退同运营商，最后使用合并列表。')}>
        <GlassSelectField aria-label={t('优选地址分配')} value={f.regionSplit ? 'region' : f.carrierSplit ? 'carrier' : 'merged'} onChange={(e) => setF((x) => ({ ...x, regionSplit: e.target.value === 'region', carrierSplit: e.target.value !== 'merged' }))}>
          <option value="merged">{t('合并列表')}</option><option value="carrier">{t('按运营商')}</option><option value="region">{t('按省份／地区＋运营商')}</option>
        </GlassSelectField>
      </Field>
      {f.originMode === 'tunnel' && <p className="note small">{t('当前支持 WS、HTTPS 443 和同机回源。入站需监听 127.0.0.1 并关闭 TLS；优选 IP 仍可使用。隧道隐藏回源入口，不改变出口 IP，也不能保证域名或连接不被阻断。')}</p>}
      <div className="toggle"><span>{f.originMode === 'tunnel' ? t('自动同步隧道 DNS：把入口域名指向 Tunnel，不写入 VPS IP，不修改域名 SSL 模式。') : t('自动同步 DNS 记录（开启代理）：需要 API Token；新加 CDN 入口时和每 6 小时把记录指向节点 IP，不改 SSL 模式和证书')}</span><Switch label="DNS" on={f.autoDns} onChange={(v) => set('autoDns', v)} /></div>
      {f.originMode !== 'tunnel' && <div className="toggle"><span>{t('Agent 内置 Caddy 统一回源（多个 WS/gRPC/HTTPUpgrade 入站共享第一个端口，按路径分流；入站需开 TLS；该端口被其他入站占用时不生效）')}</span><Switch label="Caddy" disabled={f.scheme === 'http'} on={f.caddyFronting} onChange={(v) => set('caddyFronting', v)} /></div>}
    </Drawer>
  )
}

function CDNHostsEditor({ p, onClose, onSaved }: { p: CDNProfile; onClose: () => void; onSaved: () => void }) {
  const [hosts, setHosts] = useState(toLines(p.pinnedHosts))
  const { busy, run } = useAction()
  return <Modal title={t('维护固定优选地址')} onClose={onClose} footer={<>
    <GlassButton size="md" disabled={busy} onClick={onClose}>{t('取消')}</GlassButton>
    <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy} onClick={() => run(async () => {
      await put(`/cdn-profiles/${p.id}/pinned-hosts`, { pinnedHosts: fromLines(hosts) })
      onSaved()
    }, t('已保存'))}>{t('保存')}</GlassButton>
  </>}>
    <Field label={t('固定优选地址（IP / 域名）')} htmlFor="cdn-maintained-hosts" hint={t('一行一个公网 IP 或完整域名，不带协议、端口或路径。自动刷新会保留；启用订阅展开后，追加到前 N 个自动地址之后，不占用 N 的名额。')}>
      <textarea id="cdn-maintained-hosts" className="input mono" rows={6} value={hosts} onChange={(e) => setHosts(e.target.value)} placeholder={'104.16.1.1\n2606:4700::1\nbest.example.com'} />
    </Field>
    <p className="hint">{t('留空保存可取消固定；自动来源仍包含的地址可能在下次刷新时再次出现。')}</p>
  </Modal>
}

function CDNAside({ p, onEdit, onDelete, onChanged }: { p: CDNProfile; onEdit: () => void; onDelete: () => void; onChanged: () => void }) {
  const [tunnelConfig, setTunnelConfig] = useState(false)
  const [tunnelAgent, setTunnelAgent] = useState(false)
  const { busy, run } = useAction()
  const [editingHosts, setEditingHosts] = useState(false)
  const [synced, setSynced] = useState<{ records: string[]; sslMode?: string; cert?: string; split?: string[] } | null>(null)
  const confirm = useConfirm()
  const reported = new Set(p.reports.map((r) => r.source))
  const waiting = (p.probes ?? []).filter((w) => !reported.has(w.source))
  const paired = new Set((p.probes ?? []).map((w) => w.source))
  const remove = async (source: string) => {
    const msg = paired.has(source) ? t('移除测速点 {name}？它上报的 IP 会从列表中去掉，专用令牌同时作废，那台机器上的程序之后会上报失败。', { name: source }) : t('移除测速点 {name}？它上报的 IP 会从列表中去掉。', { name: source })
    if (await confirm(msg, { danger: true, ok: t('移除') })) run(async () => { await del(`/cdn-profiles/${p.id}/ip-reports/${encodeURIComponent(source)}`); onChanged() }, t('已移除'))
  }
  return (
    <>
      <section className="card">
        <div className="row" style={{ justifyContent: 'space-between' }}><h2>{t('CDN 配置档 · {name}', { name: p.name })}</h2><span className="tag" style={{ margin: 0 }}>{p.provider === 'cloudflare' ? 'Cloudflare' : t('其他')} · {cdnScheme(p).toUpperCase()}</span></div>
        <dl className="kv" style={{ margin: '16px 0 0' }}>
          <dt>{t('回源域名')}</dt><dd className="mono">{p.originDomain}</dd>
          <dt>{t('CDN 协议')}</dt><dd>{cdnScheme(p).toUpperCase()}</dd>
          <dt>{t('回源方式')}</dt><dd>{p.originMode === 'tunnel' ? 'Cloudflare Tunnel (Argo)' : t('公网回源')}</dd>
          {p.originMode === 'tunnel' ? <><dt>Tunnel UUID</dt><dd className="mono" style={{ overflowWrap: 'anywhere' }}>{p.tunnelId}</dd></> : <><dt>{t('TLS 模式')}</dt><dd>{cdnScheme(p) === 'http' ? t('HTTP 回源（不使用此设置）') : p.tlsMode === 'full_strict' ? 'Full (strict)' : p.tlsMode}</dd></>}
          <dt>{t('可用端口')}</dt><dd>{p.ports.map((x) => <span key={x} className="tag">{x}</span>)}</dd>
          <dt>{t('服务节点')}</dt><dd>{(p.serves ?? []).length === 0 ? <span className="sub">{t('还没有入站使用：在「入站」里给入站添加这个配置档的 CDN 入口')}</span> : (p.serves ?? []).map((x) => (
            <div key={x.node + x.tag} className="small"><b>{x.node}</b> · {x.tag} → <span className="mono">{x.host}</span></div>))}</dd>
          <dt>API Token</dt><dd>{({ profile: t('配置档单独的 Token'), cdn: t('CDN Token'), dns: t('系统设置的 DNS Token（只能写 DNS 记录，同步 DNS 改 SSL、签证书需要 CDN Token）') } as Record<string, string>)[p.tokenSource] ?? t('未配置（仅生成订阅）')}</dd>
        </dl>
        {p.lastError && <div className="note bad" style={{ marginTop: 12 }}>{p.lastError}</div>}
        <div className="row" style={{ marginTop: 16 }}>
          <GlassButton size="sm" onClick={onEdit}>{t('编辑')}</GlassButton>
          {p.originMode === 'tunnel' && <GlassButton size="sm" onClick={() => setTunnelConfig(true)}>{t('隧道回源配置')}</GlassButton>}
          {p.originMode === 'tunnel' && <GlassButton size="sm" onClick={() => setTunnelAgent(true)}>{t('Agent 托管')}</GlassButton>}
          <GlassButton size="sm" disabled={busy || !p.hasToken} onClick={() => run(async () => {
            setSynced(await post<{ records: string[]; sslMode?: string; cert?: string; split?: string[] }>(`/cdn-profiles/${p.id}/sync-dns`)); onChanged()
          }, t('DNS 已同步'))}>{t('同步 DNS')}</GlassButton>
          <GlassButton size="sm" danger style={{ marginLeft: 'auto' }} disabled={busy} onClick={onDelete}>{t('删除')}</GlassButton>
        </div>
        {synced && <div className="note small" style={{ marginTop: 12, overflowWrap: 'anywhere' }}>
          {t('DNS 记录：{list}', { list: synced.records.join('；') || t('无（还没有入站用这个配置档）') })}
          {(synced.split ?? []).length > 0 && <div>{t('多台节点共用了回源域名，已给这些入口换成各自的域名：{list}', { list: synced.split!.join('；') })}</div>}
          {synced.sslMode && <div>{t('Cloudflare SSL 模式已设为 {mode}（对整个域名生效）', { mode: synced.sslMode })}</div>}
          {synced.cert && <div>{tr(synced.cert)}</div>}
        </div>}
      </section>
      {editingHosts && <CDNHostsEditor key={p.id + "-hosts"} p={p} onClose={() => setEditingHosts(false)} onSaved={() => { setEditingHosts(false); onChanged() }} />}
      {tunnelConfig && <CDNTunnelConfig profileId={p.id} managed={p.tunnelManaged} credentialMode={p.tunnelCredentialMode} onClose={() => setTunnelConfig(false)} />}
      {tunnelAgent && <CDNTunnelAgent profile={p} onClose={() => setTunnelAgent(false)} onSaved={() => { setTunnelAgent(false); onChanged() }} />}
      <section className="card">
        <div className="row" style={{ justifyContent: 'space-between' }}><h2>{t('测速点')}</h2><span className="sub">{t('超过 {h} 小时没上报会告警', { h: p.staleHours || 24 })}</span></div>
        {p.provider === 'cloudflare' && <div className="sub small" style={{ marginTop: 6 }}>{(p.shared ?? []).length > 0 ? t('相同 CDN 协议与测速端口的 Cloudflare 配置档共用测速点：本配置档也在用 {list} 的上报结果', { list: (p.shared ?? []).join('、') }) : t('只有相同 CDN 协议与测速端口的 Cloudflare 配置档共用测速点，各自固定地址保留。')}</div>}
        {p.reports.length === 0 && waiting.length === 0 ? (p.shared ?? []).length > 0 ? null : <div className="sub">{t('还没有测速点上报。在用户所在地区的机器上安装测速程序（见下方「添加测速点」），或用带「上报 CDN 优选 IP」权限的 API 令牌调用 POST /cdn-profiles/{id}/preferred-ips。', { id: p.id })}</div> : (
          <div style={{ marginTop: 10 }}>{p.reports.map((r) => {
            const stale = Date.now() - new Date(r.at).getTime() > (p.staleHours || 24) * 3600e3
            const best = r.ips[0]
            return (
              <div key={r.source} className="row" style={{ flexWrap: 'nowrap', justifyContent: 'space-between', alignItems: 'flex-start', gap: 8, padding: '8px 0', borderTop: '1px solid var(--line)' }}>
                <div style={{ minWidth: 0 }}>
                  <div><b>{r.source}</b>{r.region && <span className="tag">{r.region}</span>}<span className="tag" style={{ marginLeft: 6 }}>{(r.scheme || 'https').toUpperCase()}:{r.port || 443}{!r.port ? ' · ' + t('旧默认') : ''}</span>{r.carrier && <span className="tag" style={{ marginLeft: 6 }}>{carrierLabel(r.carrier)}</span>} <span className="sub" style={stale ? { color: 'var(--bad)' } : undefined}>· {ago(r.at)}</span></div>
                  <div className="mono small" style={{ overflowWrap: 'anywhere' }}>{best ? `${best.ip}${best.colo ? ` · ${best.colo}` : ''} · ${Math.round(best.latencyMs)} ms${best.speed ? ` · ${best.speed.toFixed(1)} MB/s` : ''}${best.loss > 0 ? ` · ${t('丢包')} ${Math.round(best.loss * 100)}%` : ''}` : '—'} <span className="sub">{t('共 {n} 个', { n: r.ips.length })}</span></div>
                </div>
                <GlassButton size="sm" disabled={busy} onClick={() => remove(r.source)}>{t('移除')}</GlassButton>
              </div>
            )
          })}
          {waiting.map((w) => (
            <div key={'w-' + w.source} className="row" style={{ flexWrap: 'nowrap', justifyContent: 'space-between', alignItems: 'flex-start', gap: 8, padding: '8px 0', borderTop: '1px solid var(--line)' }}>
              <div style={{ minWidth: 0 }}>
                <div><b>{w.source}</b>{w.region && <span className="tag">{w.region}</span>} <span className="tag">{cdnScheme(p).toUpperCase()}:{w.port || 443}</span> <span className="tag warn" style={{ marginLeft: 6 }}>{t('等待首次上报')}</span></div>
                <div className="sub">{t('{when}生成安装命令', { when: ago(w.createdAt) })}{w.lastUsedAt ? ' · ' + t('最近连接 {when}', { when: ago(w.lastUsedAt) }) : ''}</div>
              </div>
              <GlassButton size="sm" disabled={busy} onClick={() => remove(w.source)}>{t('移除')}</GlassButton>
            </div>
          ))}</div>
        )}
        <ProbeInstall key={p.id} profile={p} onPaired={onChanged} />
      </section>
      <CDNAddressTools key={p.id + "-tools"} p={p} onMaintain={() => setEditingHosts(true)} onChanged={onChanged} />
    </>
  )
}

const RESERVED = ['direct', 'block']

const lbStrategies: [string, string, string][] = [
  ['leastPing', t('延迟最低'), t('持续探测，选最快')], ['leastLoad', t('最稳定'), t('延迟 + 抖动综合（Xray）')], ['fallback', t('故障转移'), t('按顺序选第一个可用')],
  ['roundRobin', t('轮询'), t('逐连接轮换（仅 Xray）')], ['random', t('随机'), t('逐连接随机（仅 Xray）')],
]

function dependsOn(tag: string, target: string, outbounds: Outbound[], seen = new Set<string>()): boolean {
  if (tag === target) return true
  if (seen.has(tag)) return false
  seen.add(tag)
  const o = outbounds.find((o) => o.tag === tag)
  if (!o) return false
  const group = ['balancer', 'urltest', 'selector'].includes(o.type)
  return [o.detour, ...(group ? [...(o.settings?.members ?? []), o.settings?.fallback] : [])]
    .some((next) => next && dependsOn(next, target, outbounds, seen))
}

function fallbackPath(tag: string, fallback: string, outbounds: Outbound[]): string {
  const path = [tag || '?']
  const seen = new Set(path)
  let next = fallback
  while (next && !seen.has(next)) {
    path.push(next)
    seen.add(next)
    next = outbounds.find((o) => o.tag === next)?.settings?.fallback ?? ''
  }
  return path.join(' → ')
}

function OutboundDrawer({ node, outbound, inbounds, outbounds, onClose, onSaved }: { node: Node; outbound?: Outbound; inbounds: Inbound[]; outbounds: Outbound[]; onClose: () => void; onSaved: () => void }) {
  const s = outbound?.settings ?? {}
  const [f, setF] = useState({
    tag: outbound?.tag ?? '', type: outbound?.type ?? 'socks', sourceNodeId: outbound?.sourceNodeId ?? '', nodeRefInboundId: outbound?.nodeRefInboundId ?? '', detour: outbound?.detour ?? '', remark: outbound?.remark ?? '',
    server: s.server ?? '', port: String(s.port ?? ''), username: s.username ?? '', password: s.password ?? '', uuid: s.uuid ?? '', method: s.method ?? '2022-blake3-aes-128-gcm',
    privateKey: s.privateKey ?? '', peerPublicKey: s.peerPublicKey ?? '', localAddress: (s.localAddress ?? []).join(', '), reserved: (s.reserved ?? []).join(','),
    members: (s.members ?? []) as string[], sni: s.security?.serverName ?? '', tls: !!s.security,
    strategy: s.strategy ?? 'leastPing', testUrl: s.testUrl ?? '', interval: s.interval ?? '', tolerance: String(s.tolerance ?? ''), fallback: s.fallback ?? '',
  })
  const set = (k: string, v: unknown) => setF((x) => ({ ...x, [k]: v }))
  const { busy, run } = useAction()
  const settings = () => {
    switch (f.type) {
      case 'socks': case 'http': return { server: f.server, port: Number(f.port), username: f.username || undefined, password: f.password || undefined }
      case 'shadowsocks': return { server: f.server, port: Number(f.port), method: f.method, password: f.password }
      case 'trojan': case 'hysteria2': return { server: f.server, port: Number(f.port), password: f.password, security: { type: 'tls', serverName: f.sni || undefined } }
      case 'vless': case 'vmess': return { server: f.server, port: Number(f.port), uuid: f.uuid, security: f.tls ? { type: 'tls', serverName: f.sni || undefined } : undefined }
      case 'wireguard': return { server: f.server, port: Number(f.port), privateKey: f.privateKey, peerPublicKey: f.peerPublicKey, localAddress: fromLines(f.localAddress), reserved: f.reserved ? f.reserved.split(',').map(Number) : undefined }
      case 'selector': return { members: f.members }
      case 'urltest': return { members: f.members, fallback: f.fallback || undefined, testUrl: f.testUrl || undefined, interval: f.interval || undefined, tolerance: Number(f.tolerance) || undefined }
      case 'balancer': return { members: f.members, strategy: f.strategy, testUrl: f.testUrl || undefined, interval: f.interval || undefined, tolerance: Number(f.tolerance) || undefined, fallback: f.fallback || undefined }
      default: return {}
    }
  }
  const remote = inbounds.filter((i) => i.nodeId !== node.id)
  const sourceNodes = useLoad((signal) => get<SourceNode[]>('/sub-source-nodes', signal))
  const caps = useLoad((signal) => get<CapSet[]>('/capabilities?node=' + node.id, signal), [node.id]).data ?? []
  const hasSingbox = node.cores.some((c) => c.type === 'singbox')
  const hasMihomo = node.cores.some((c) => c.type === 'mihomo')
  const isAutoGroup = f.type === 'balancer' || f.type === 'urltest'
  const fallbackUnsupported = isAutoGroup && !!f.fallback && (hasSingbox || (hasMihomo && f.fallback === 'block'))
  const fallbackChoices = outbounds.filter((o) => o.tag !== f.tag && !f.members.includes(o.tag) && !dependsOn(o.tag, outbound?.tag ?? f.tag, outbounds))

  return (
    <Drawer title={outbound ? t('编辑出站 · {tag}', { tag: outbound.tag }) : t('新建出站')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !f.tag || fallbackUnsupported} onClick={() => run(async () => {
        const body = { tag: f.tag, type: f.type, sourceNodeId: f.type === 'source_ref' ? f.sourceNodeId : '', nodeRefInboundId: f.type === 'node_ref' ? f.nodeRefInboundId : '', detour: f.detour, remark: f.remark, settings: f.type === 'node_ref' || f.type === 'source_ref' ? undefined : settings() }
        if (outbound) await put(`/nodes/${node.id}/outbounds/${outbound.id}`, body)
        else await post(`/nodes/${node.id}/outbounds`, body)
        onSaved()
      }, t('已保存并下发'))}>{t('保存')}</GlassButton>
    </>}>
      <div className="form-grid">
        <Field label={t('标签')}><GlassFieldInput inputClassName="mono" value={f.tag} onChange={(e) => set('tag', e.target.value)} placeholder="warp" /></Field>
        <Field label={t('类型')}>
          <GlassSelectField value={f.type} onChange={(e) => set('type', e.target.value)}>
            <option value="socks">{t('SOCKS5（住宅代理等）')}</option><option value="http">HTTP</option><option value="wireguard">WireGuard（WARP）</option>
            <option value="shadowsocks">Shadowsocks</option><option value="vless">VLESS</option><option value="vmess">VMess</option><option value="trojan">Trojan</option>
            <option value="hysteria2">{t('Hysteria2（仅 sing-box）')}</option><option value="node_ref">{t('面板内另一节点')}</option><option value="source_ref">{t('外部订阅节点')}</option>
            <option value="balancer">{t('负载均衡组')}</option><option value="urltest">{t('自动选择组（延迟最低）')}</option><option value="selector">{t('手动选择组')}</option><option value="direct">{t('直连')}</option>
          </GlassSelectField>
        </Field>
      </div>
      {f.type === 'source_ref' ? <Field label={t('来源节点')} hint={t('凭据跟随来源刷新，不复制到出站；已移除或停用时阻断连接。')}><GlassSelectField value={f.sourceNodeId} onChange={(e) => set('sourceNodeId', e.target.value)}><option value="">{t('选择来源节点')}</option>{(sourceNodes.data ?? []).filter((n) => (n.available && n.supported) || n.id === f.sourceNodeId).map((n) => <option key={n.id} value={n.id}>{n.source} · {n.name} · {n.protocol}{!n.available ? ' · ' + t('不可用') : ''}</option>)}</GlassSelectField>{sourceNodes.error && <div className="hint">{sourceNodes.error}</div>}</Field> : f.type === 'node_ref' ? (
        <Field label={t('目标入站')} hint={t('地址与服务账号由主控自动填写')}>
          <GlassSelectField value={f.nodeRefInboundId} onChange={(e) => set('nodeRefInboundId', e.target.value)}>
            <option value="">{t('选择其他节点的入站')}</option>
            {remote.map((i) => <option key={i.id} value={i.id}>{i.nodeName} · {i.tag} · {inboundSummary(i)}</option>)}
          </GlassSelectField>
        </Field>
      ) : f.type === 'urltest' || f.type === 'selector' || f.type === 'balancer' ? (<>
        <Field label={t('成员出站')} hint={t('点击选择，按选择顺序排列（故障转移按此顺序）；健康检查失败的成员自动移出、恢复后加回')}>
          <div className="row">
            {outbounds.filter((o) => o.tag !== f.tag && o.type !== 'balancer' && o.type !== 'urltest' && o.type !== 'selector').map((o) => {
              const i = f.members.indexOf(o.tag)
              return <button key={o.id} type="button" className={'chip' + (i >= 0 ? ' on' : '')} aria-pressed={i >= 0}
                onClick={() => set('members', i >= 0 ? f.members.filter((m) => m !== o.tag) : [...f.members, o.tag])}>{i >= 0 ? `${i + 1}. ` : ''}{o.tag}</button>
            })}
            {['direct'].map((t) => {
              const i = f.members.indexOf(t)
              return <button key={t} type="button" className={'chip' + (i >= 0 ? ' on' : '')} onClick={() => set('members', i >= 0 ? f.members.filter((m) => m !== t) : [...f.members, t])}>{i >= 0 ? `${i + 1}. ` : ''}{t}</button>
            })}
          </div>
        </Field>
        {f.type === 'balancer' && (
          <Field label={t('均衡策略')} hint={caps.find((c) => c.core === 'singbox') && !caps.find((c) => c.core === 'xray') ? t('sing-box 仅支持延迟最低 / 最稳定 / 故障转移') : t('Xray 支持全部策略；sing-box 节点上随机 / 轮询不可用')}>
            <div className="seg c3">
              {lbStrategies.map(([k, l, h]) => (
                <button key={k} type="button" className={'opt' + (f.strategy === k ? ' on' : '')} onClick={() => set('strategy', k)}>{l}<small>{h}</small></button>
              ))}
            </div>
          </Field>
        )}
        {f.type !== 'selector' && (
          <div className="form-grid">
            <Field label={t('探测地址')} hint={t('默认 gstatic generate_204')}><GlassFieldInput inputClassName="mono" value={f.testUrl} onChange={(e) => set('testUrl', e.target.value)} placeholder="https://www.gstatic.com/generate_204" /></Field>
            <Field label={t('探测间隔')}><GlassFieldInput inputClassName="mono" value={f.interval} onChange={(e) => set('interval', e.target.value)} placeholder="1m" /></Field>
            <Field label={t('容差（ms）')} hint={t('延迟差小于此值不切换')}><GlassFieldInput inputClassName="mono" value={f.tolerance} onChange={(e) => set('tolerance', e.target.value)} placeholder="50" /></Field>
            <Field label={t('兜底出站 / 均衡组')} hint={t('主组全部不可用时切换备用组；恢复后新连接回到主组。支持多级回退，禁止成环。')}>
              <GlassSelectField aria-label={t('兜底出站 / 均衡组')} value={f.fallback} onChange={(e) => set('fallback', e.target.value)}>
                <option value="">{t('无')}</option><option value="direct" disabled={hasSingbox}>direct</option><option value="block" disabled={hasSingbox || hasMihomo}>block</option>
                <optgroup label={t('备用均衡组')}>
                  {fallbackChoices.filter((o) => ['balancer', 'urltest', 'selector'].includes(o.type)).map((o) => <option key={o.id} value={o.tag} disabled={hasSingbox}>{o.tag}</option>)}
                </optgroup>
                <optgroup label={t('备用出站')}>
                  {fallbackChoices.filter((o) => !['balancer', 'urltest', 'selector'].includes(o.type)).map((o) => <option key={o.id} value={o.tag} disabled={hasSingbox}>{o.tag}</option>)}
                </optgroup>
                {f.fallback && !RESERVED.includes(f.fallback) && !fallbackChoices.some((o) => o.tag === f.fallback) && <option value={f.fallback} disabled>{f.fallback} · {t('不可用，请重新选择')}</option>}
              </GlassSelectField>
              {f.fallback && <div className="hint mono">{t('回退路径：{path}', { path: fallbackPath(f.tag, f.fallback, outbounds) })}</div>}
              {hasSingbox && <div className="hint">{t('sing-box 暂不支持组间兜底；请清除兜底或使用 Xray / mihomo。')}</div>}
              {hasMihomo && <div className="hint">{t('mihomo 支持备用组或出站，不支持 block 兜底。')}</div>}
            </Field>
          </div>
        )}
      </>) : f.type !== 'direct' && (
        <div className="form-grid">
          <Field label={t('服务器')}><GlassFieldInput inputClassName="mono" value={f.server} onChange={(e) => set('server', e.target.value)} /></Field>
          <Field label={t('端口')}><GlassFieldInput inputClassName="mono" value={f.port} onChange={(e) => set('port', e.target.value)} /></Field>
          {(f.type === 'socks' || f.type === 'http') && <Field label={t('用户名')}><GlassFieldInput inputClassName="mono" value={f.username} onChange={(e) => set('username', e.target.value)} /></Field>}
          {['socks', 'http', 'shadowsocks', 'trojan', 'hysteria2'].includes(f.type) && <Field label={t('密码')}><GlassFieldInput inputClassName="mono" value={f.password} onChange={(e) => set('password', e.target.value)} /></Field>}
          {f.type === 'shadowsocks' && <Field label={t('加密方式')}><GlassFieldInput inputClassName="mono" value={f.method} onChange={(e) => set('method', e.target.value)} /></Field>}
          {(f.type === 'vless' || f.type === 'vmess') && <Field label="UUID" full><GlassFieldInput inputClassName="mono" value={f.uuid} onChange={(e) => set('uuid', e.target.value)} /></Field>}
          {['vless', 'vmess', 'trojan', 'hysteria2'].includes(f.type) && <Field label="SNI"><GlassFieldInput inputClassName="mono" value={f.sni} onChange={(e) => set('sni', e.target.value)} /></Field>}
          {(f.type === 'vless' || f.type === 'vmess') && <label className="chk"><input type="checkbox" checked={f.tls} onChange={(e) => set('tls', e.target.checked)} />TLS</label>}
          {f.type === 'wireguard' && <>
            <Field label={t('私钥')} full><GlassFieldInput inputClassName="mono" value={f.privateKey} onChange={(e) => set('privateKey', e.target.value)} /></Field>
            <Field label={t('对端公钥')} full><GlassFieldInput inputClassName="mono" value={f.peerPublicKey} onChange={(e) => set('peerPublicKey', e.target.value)} /></Field>
            <Field label={t('本地地址')}><GlassFieldInput inputClassName="mono" value={f.localAddress} onChange={(e) => set('localAddress', e.target.value)} placeholder="172.16.0.2/32" /></Field>
            <Field label="Reserved"><GlassFieldInput inputClassName="mono" value={f.reserved} onChange={(e) => set('reserved', e.target.value)} placeholder="0,0,0" /></Field>
          </>}
        </div>
      )}
      <Field label={t('下一跳（detour）')} hint={t('经由另一个出站发出，串起来就是出口链；保存时检查成环与跳数')}>
        <GlassSelectField value={f.detour} onChange={(e) => set('detour', e.target.value)}>
          <option value="">{t('无（直接发出）')}</option>
          {outbounds.filter((o) => o.tag !== f.tag).map((o) => <option key={o.id} value={o.tag}>{o.tag}</option>)}
        </GlassSelectField>
      </Field>
      <Field label={t('备注')}><GlassFieldInput value={f.remark} onChange={(e) => set('remark', e.target.value)} /></Field>
    </Drawer>
  )
}

const matchKeys: { k: keyof RouteMatch; label: string }[] = [
  { k: 'geosite', label: 'geosite' }, { k: 'geoip', label: 'geoip' }, { k: 'domain', label: 'domain' }, { k: 'domainSuffix', label: 'domain_suffix' },
  { k: 'domainKeyword', label: 'keyword' }, { k: 'ipCidr', label: 'ip_cidr' }, { k: 'ruleSets', label: t('规则集') }, { k: 'port', label: 'port' }, { k: 'protocol', label: t('协议嗅探') }, { k: 'inbound', label: 'inbound' }, { k: 'userGroups', label: t('用户分组') },
]

function matchText(m: RouteMatch, groupName: (id: string) => string) {
  const parts: string[] = []
  for (const { k, label } of matchKeys) {
    const v = m[k]
    if (Array.isArray(v) && v.length) parts.push(`${label}: ${k === 'userGroups' ? v.map(groupName).join(',') : v.join(',')}`)
  }
  if (m.network) parts.push('network: ' + m.network)
  return parts.length ? parts : [t('默认')]
}

function Routing({ nodes }: { nodes: Node[] }) {
  const [nodeId, setNodeId] = useState(nodes[0]?.id ?? '')
  const global = nodeId === '*'
  const node = nodes.find((n) => n.id === nodeId)
  const outs = useLoad((signal) => (global
    ? Promise.all(nodes.map((n) => get<Outbound[]>(`/nodes/${n.id}/outbounds`, signal))).then((ls) => {
      const seen = new Set<string>()
      return ls.flat().filter((o) => !o.chainId && !seen.has(o.tag) && !!seen.add(o.tag))
    })
    : nodeId ? get<Outbound[]>(`/nodes/${nodeId}/outbounds`, signal) : Promise.resolve([])), [nodeId, nodes.length])
  const presets = useLoad((signal) => get<RulePreset[]>('/routing/presets', signal))
  const [preset, setPreset] = useState<{ key: string; outbound: string; nodeIds: string[] } | null>(null)
  const rules = useLoad((signal) => (nodeId ? get<RoutingRule[]>(`/nodes/${nodeId}/routing`, signal) : Promise.resolve([])), [nodeId])
  const inbounds = useLoad((signal) => get<Inbound[]>('/inbounds', signal))
  const groups = useLoad((signal) => get<{ id: string; name: string }[]>('/groups', signal))
  const ruleSets = useLoad((signal) => get<RuleSet[]>('/rulesets', signal))
  const [drawer, setDrawer] = useState<Outbound | 'new' | null>(null)
  const [geoPick, setGeoPick] = useState<'geosite' | 'geoip' | null>(null)
  const [warp, setWarp] = useState(false)
  const [draft, setDraft] = useState<{ priority: number; outboundTag: string; key: keyof RouteMatch; value: string } | null>(null)
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const gname = (id: string) => groups.data?.find((g) => g.id === id)?.name ?? id
  const manual = (rules.data ?? []).filter((r) => !r.chainId)
  const saveRules = (list: { match: RouteMatch; outboundTag: string; priority: number; remark?: string }[]) =>
    run(async () => { await put(`/nodes/${nodeId}/routing`, list); rules.reload() }, t('路由已保存并下发'))
  const tags = [...RESERVED, ...(outs.data ?? []).map((o) => o.tag)]
  const nodeHasHysteria = (inbounds.data ?? []).some((i) => i.core === 'hysteria' && (global || i.nodeId === nodeId))
  return (
    <>
      <div className="row">
        <label className="lbl" htmlFor="rt-node">{t('节点')}</label>
        <select id="rt-node" className="input" style={{ width: 'auto', minWidth: 200 }} value={nodeId} onChange={(e) => setNodeId(e.target.value)}>
          <option value="*">{t('全局规则（所有节点）')}</option>
          {nodes.map((n) => <option key={n.id} value={n.id}>{n.name}</option>)}
        </select>
        <span className="spacer" />
        <GlassButton size="md" onClick={() => setPreset({ key: presets.data?.[0]?.key ?? '', outbound: '', nodeIds: [nodeId] })}>{t('应用规则预设')}</GlassButton>
        <GlassButton size="md" disabled={!node} onClick={() => setWarp(true)} title={t('一键注册 Cloudflare WARP 并添加为出站')}>{t('+ WARP')}</GlassButton>
        <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={!node} onClick={() => setDrawer('new')}>{t('+ 出站')}</GlassButton>
      </div>
      {warp && node && <WarpDialog nodeId={node.id} nodeName={node.name} taken={(outs.data ?? []).map((o) => o.tag)} onClose={() => setWarp(false)}
        onDone={() => { setWarp(false); outs.reload(); rules.reload() }} />}
      {global && <div className="note">{t('全局规则下发到每个节点，排在节点自身规则之后（同优先级时节点规则优先）；引用的出站在某节点不存在时，该节点自动跳过这条规则。')}</div>}
      {nodeHasHysteria && <div className="note">{t('这个节点有 Hysteria2 入站：Hysteria2 只能走 直连 / 拦截 / SOCKS5 / HTTP 出站，按用户、关键词的规则和指向其他出站的规则对它不生效；用到 geosite / geoip 时由 Hysteria2 自行下载规则文件。')}</div>}
      {!global && <section className="card flush">
        <div className="ctitle" style={{ padding: '12px 16px 4px' }}><span>{t('出站 · {name}', { name: node?.name })}</span><span className="sub" style={{ margin: 0 }}>{t('detour 串成出口链（Xray: dialerProxy · sing-box: detour）')}</span></div>
        <table>
          <thead><tr><th>{t('标签')}</th><th>{t('类型')}</th><th>{t('目标')}</th><th>{t('下一跳')}</th><th></th></tr></thead>
          <tbody>
            <tr><td className="mono">direct</td><td>{t('直连')}</td><td className="mute">{t('落地本机 IP')}</td><td>—</td><td /></tr>
            <tr><td className="mono">block</td><td>{t('拦截')}</td><td className="mute">—</td><td>—</td><td /></tr>
            {(outs.data ?? []).map((o) => (
              <tr key={o.id}>
                <td className="mono">{o.tag}{o.chainId && <span className="tag" style={{ marginLeft: 6 }}>{t('链路')}</span>}</td>
                <td>{o.type}</td>
                <td className="mono small">{o.type === 'source_ref' ? t('来源节点 · {id}', { id: o.sourceNodeId }) : o.type === 'node_ref' ? (inbounds.data?.find((i) => i.id === o.nodeRefInboundId)?.nodeName ?? '') + ' · ' + (inbounds.data?.find((i) => i.id === o.nodeRefInboundId)?.tag ?? '') : o.settings?.server ? `${o.settings.server}:${o.settings.port}` : o.settings?.members?.join(', ') ?? '—'}{o.settings?.fallback && <div className="hint">{t('兜底：{tag}', { tag: o.settings.fallback })}</div>}</td>
                <td className="mono">{o.detour || '—'}</td>
                <td style={{ textAlign: 'right' }}>{!o.chainId && <>
                  <button className="link" type="button" onClick={() => setDrawer(o)}>{t('编辑')}</button>
                  <button className="link" type="button" style={{ color: 'var(--bad)', marginLeft: 12 }} onClick={async () => {
                    if (await confirm(t('删除出站 {tag}？', { tag: o.tag }), { danger: true })) run(async () => { await del(`/nodes/${nodeId}/outbounds/${o.id}`); outs.reload() })
                  }}>{t('删除')}</button></>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>}
      <section className="card">
        <div className="row" style={{ justifyContent: 'space-between' }}><h2>{t('路由规则 · {name}', { name: global ? t('全局') : node?.name })}</h2>
          <GlassButton size="sm" onClick={() => setDraft({ priority: (manual[manual.length - 1]?.priority ?? 0) + 10, outboundTag: tags[2] ?? 'direct', key: 'geosite', value: '' })}>{t('+ 规则')}</GlassButton></div>
        <div className="scroll" style={{ marginTop: 8 }}>
          <table>
            <thead><tr><th>{t('优先级')}</th><th>{t('匹配条件')}</th><th>{t('出口')}</th><th></th></tr></thead>
            <tbody>
              {(rules.data ?? []).map((r) => (
                <tr key={r.id}>
                  <td className="mono">{r.priority}</td>
                  <td>{matchText(r.match, gname).map((t) => <span key={t} className="tag">{t}</span>)}{r.chainId && <span className="tag xray">{t('链路自动')}</span>}</td>
                  <td>{r.outboundTag === 'block' ? t('拦截') : r.outboundTag === 'direct' ? t('直连') : r.outboundTag}{r.remark && <div className="small mute">{r.remark}</div>}</td>
                  <td style={{ textAlign: 'right' }}>{!r.chainId && <button className="link" type="button" style={{ color: 'var(--bad)' }} onClick={() =>
                    saveRules(manual.filter((x) => x.id !== r.id).map((x) => ({ match: x.match, outboundTag: x.outboundTag, priority: x.priority, remark: x.remark })))}>{t('删除')}</button>}</td>
                </tr>
              ))}
              {rules.data?.length === 0 && <tr><td colSpan={4} className="mute">{t('无规则：全部直连')}</td></tr>}
            </tbody>
          </table>
        </div>
        {draft && (
          <div className="form-grid rule-draft">
            <Field label={t('优先级')}><GlassFieldInput inputClassName="mono" value={draft.priority} onChange={(e) => setDraft({ ...draft, priority: Number(e.target.value) })} /></Field>
            <Field label={t('条件')}>
              <GlassSelectField value={draft.key} onChange={(e) => setDraft({ ...draft, key: e.target.value as keyof RouteMatch, value: '' })}>
                {matchKeys.map((m) => <option key={m.k} value={m.k}>{m.label}</option>)}<option value="network">network</option><option value="users">{t('（默认规则）')}</option>
              </GlassSelectField>
            </Field>
            <Field label={t('值（逗号分隔）')}>
              {draft.key === 'userGroups' ? (
                <GlassSelectField value={draft.value} onChange={(e) => setDraft({ ...draft, value: e.target.value })}>
                  <option value="">{t('选择分组')}</option>{(groups.data ?? []).map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
                </GlassSelectField>
              ) : draft.key === 'ruleSets' ? (
                <GlassSelectField value={draft.value} onChange={(e) => setDraft({ ...draft, value: e.target.value })}>
                  <option value="">{ruleSets.data?.length ? t('选择规则集') : t('先在「规则集」页新建')}</option>{(ruleSets.data ?? []).map((r) => <option key={r.id} value={r.tag}>{r.tag}{r.name ? ` · ${r.name}` : ''}（{r.count}）</option>)}
                </GlassSelectField>
              ) : draft.key === 'geosite' || draft.key === 'geoip' ? (
                <div className="joined">
                  <input className="input mono" value={draft.value} onChange={(e) => setDraft({ ...draft, value: e.target.value })} placeholder={draft.key === 'geosite' ? 'netflix, openai' : 'cn, private'} />
                  <GlassButton size="md" onClick={() => setGeoPick(draft.key as 'geosite' | 'geoip')}>{t('浏览')}</GlassButton>
                </div>
              ) : <GlassFieldInput inputClassName="mono" disabled={draft.key === 'users'} value={draft.value} onChange={(e) => setDraft({ ...draft, value: e.target.value })} />}
              {geoPick && <GeoPicker kind={geoPick} value={fromLines(draft.value)} onChange={(v) => setDraft({ ...draft, value: v.join(', ') })} onClose={() => setGeoPick(null)} />}
            </Field>
            <Field label={t('出口')}>
              <GlassSelectField value={draft.outboundTag} onChange={(e) => setDraft({ ...draft, outboundTag: e.target.value })}>{tags.map((t) => <option key={t}>{t}</option>)}</GlassSelectField>
            </Field>
            <div className="row">
              <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy} onClick={() => {
                const match: RouteMatch = {}
                if (draft.key === 'network') match.network = draft.value
                else if (draft.key !== 'users') (match as any)[draft.key] = fromLines(draft.value)
                saveRules([...manual.map((x) => ({ match: x.match, outboundTag: x.outboundTag, priority: x.priority, remark: x.remark })), { match, outboundTag: draft.outboundTag, priority: draft.priority }])
                setDraft(null)
              }}>{t('添加')}</GlassButton>
              <GlassButton size="sm" onClick={() => setDraft(null)}>{t('取消')}</GlassButton>
            </div>
          </div>
        )}
      </section>
      {preset && (() => {
        const p = presets.data?.find((x) => x.key === preset.key)
        return (
          <Modal title={t('应用规则预设')} onClose={() => setPreset(null)} footer={<>
            <GlassButton size="md" onClick={() => setPreset(null)}>{t('取消')}</GlassButton>
            <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !p || (!p.outbound && !preset.outbound) || !preset.nodeIds.length} onClick={() => run(async () => {
              await post('/routing/presets/apply', preset); setPreset(null); rules.reload()
            }, t('规则已追加并下发'))}>{t('应用')}</GlassButton>
          </>}>
            <Field label={t('预设')}>
              <div className="seg">
                {(presets.data ?? []).map((x) => (
                  <button key={x.key} type="button" className={'opt' + (preset.key === x.key ? ' on' : '')} onClick={() => setPreset({ ...preset, key: x.key, outbound: '' })}>{x.name}<small>{x.description}</small></button>
                ))}
              </div>
            </Field>
            <Field label={t('出口')} hint={p?.outbound ? t('默认 {tag}，可覆盖', { tag: p.outbound }) : t('该预设需要指定出口，例如解锁流媒体的落地或负载均衡组')}>
              <GlassSelectField value={preset.outbound} onChange={(e) => setPreset({ ...preset, outbound: e.target.value })}>
                <option value="">{p?.outbound ? t('默认（{tag}）', { tag: p.outbound }) : t('选择出口')}</option>
                {tags.map((t) => <option key={t} value={t}>{t}</option>)}
              </GlassSelectField>
            </Field>
            <Field label={t('应用到')} hint={t('选择「全局」则写入全局规则')}>
              <div className="row">
                {[{ id: '*', name: t('全局') }, ...nodes].map((n) => {
                  const on = preset.nodeIds.includes(n.id)
                  return <button key={n.id} type="button" className={'chip' + (on ? ' on' : '')} aria-pressed={on}
                    onClick={() => setPreset({ ...preset, nodeIds: n.id === '*' ? (on ? [] : ['*']) : on ? preset.nodeIds.filter((x) => x !== n.id) : [...preset.nodeIds.filter((x) => x !== '*'), n.id] })}>{n.name}</button>
                })}
              </div>
            </Field>
          </Modal>
        )
      })()}
      {drawer && node && <OutboundDrawer node={node} outbound={drawer === 'new' ? undefined : drawer} inbounds={inbounds.data ?? []} outbounds={outs.data ?? []}
        onClose={() => setDrawer(null)} onSaved={() => { setDrawer(null); outs.reload() }} />}
    </>
  )
}

export default function Chains() {
  const { nodes } = useNodes()
  const [tab, setTab] = useState<Tab>('chains')
  const chains = useLoad((signal) => get<Chain[]>('/chains', signal))
  const cdn = useLoad((signal) => get<CDNProfile[]>('/cdn-profiles', signal))
  const inbounds = useLoad((signal) => get<Inbound[]>('/inbounds', signal))
  const [chainDrawer, setChainDrawer] = useState<Chain | 'new' | null>(null)
  const [cdnDrawer, setCdnDrawer] = useState<CDNProfile | 'new' | null>(null)
  const [cdnSel, setCdnSel] = useState<string | null>(null)
  const confirm = useConfirm()
  const toast = useToast()
  const { run } = useAction()
  // removeProfile deletes a profile; one in use is confirmed again with
  // the inbounds it would change.
  const removeProfile = async (prof: CDNProfile) => {
    if (!await confirm(t('删除配置档 {name}？', { name: prof.name }), { danger: true })) return
    try {
      await del('/cdn-profiles/' + prof.id)
      cdn.reload()
    } catch (e) {
      const usage = (e instanceof ApiError && e.status === 409 ? e.data?.usage : null) as { tag: string; node: string; cdnOnly: boolean }[] | null
      if (!usage) { toast(String((e as Error).message), true); return }
      const only = usage.filter((u) => u.cdnOnly).map((u) => `${u.node} / ${u.tag}`)
      const msg = t('{n} 个入站在用这个配置档：{list}。继续删除会同时删掉它们的 CDN 入口。', { n: usage.length, list: usage.map((u) => `${u.node} / ${u.tag}`).join('、') })
        + (only.length ? ' ' + t('其中这些入站只有 CDN 入口，会被停用（以免订阅改为直连、暴露节点 IP）：{list}', { list: only.join('、') }) : '')
      if (await confirm(msg, { danger: true, ok: t('仍然删除') })) run(async () => {
        const r = await del<{ disabled: string[] }>('/cdn-profiles/' + prof.id + '?force=1')
        cdn.reload()
        if (r.disabled?.length) toast(t('已删除，停用了 {n} 个入站', { n: r.disabled.length }))
      }, t('已删除'))
    }
  }
  const selCDN = useMemo(() => cdn.data?.find((c) => c.id === cdnSel) ?? cdn.data?.[0], [cdn.data, cdnSel])

  return (
    <>
      <div className="top">
        <div><h1>{t('链路与 CDN')}</h1><div className="sub">{t('入口 → 落地 → 出口；L4 发布中转入口，协议中转使用所选入站的协议和用户授权')}</div></div>
        <div className="row">
          {tab === 'cdn' && <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} onClick={() => setCdnDrawer('new')}>{t('+ CDN 配置档')}</GlassButton>}
          {tab === 'chains' && <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={nodes.length < 2} title={nodes.length < 2 ? t('至少需要两个节点') : undefined} onClick={() => setChainDrawer('new')}>{t('+ 新建链路')}</GlassButton>}
        </div>
      </div>
      <div className="tabs" role="tablist" aria-label={t('视图')}>
        {([['chains', t('链路')], ['cdn', t('CDN 配置档')], ['routing', t('出站与路由')], ['rulesets', t('规则集')], ['dns', 'DNS']] as [Tab, string][]).map(([k, l]) => (
          <button key={k} className={'tab' + (tab === k ? ' on' : '')} type="button" role="tab" aria-selected={tab === k} onClick={() => setTab(k)}>{l}</button>
        ))}
      </div>
      {tab === 'chains' && (
        <div className="chain-list">
            {(chains.data ?? []).map((c) => <ChainCard key={c.id} c={c} nodes={nodes} inbounds={inbounds.data ?? []} chains={chains.data ?? []} onEdit={() => setChainDrawer(c)} onChanged={chains.reload} />)}
            {chains.data?.length === 0 && <div className="card"><Empty>{t('还没有链路。L4 转发适合线路优化；协议中转可在中转节点分流或换协议。')}</Empty></div>}
        </div>
      )}
      {tab === 'cdn' && (
        <div className="cdn-page">
            <section className="note">{t('REALITY、Hysteria2、TUIC 不能走 CDN；添加 CDN 入口时只列出 WS / gRPC / HTTPUpgrade / XHTTP 入站。')}</section>
            <CFTokenCard onSaved={cdn.reload} />
            <ShodanCard onSaved={cdn.reload} />
            <div className="card flush scroll">
              {cdn.data?.length === 0 ? <Empty>{t('还没有 CDN 配置档')}</Empty> : (
                <table className="rtable">
                  <thead><tr><th>{t('名称')}</th><th>{t('服务商')}</th><th>{t('回源域名')}</th><th>{t('优选 IP')}</th><th>{t('服务节点')}</th><th></th></tr></thead>
                  <tbody>
                    {(cdn.data ?? []).map((p) => (
                      <tr key={p.id} className={'clickable' + (p.id === selCDN?.id ? ' sel' : '')} onClick={() => setCdnSel(p.id)} aria-selected={p.id === selCDN?.id}>
                        <td className="rt-head" style={{ fontWeight: 500 }}>{p.name}</td><td data-label={t('服务商')}>{p.provider} · {cdnScheme(p).toUpperCase()}</td><td data-label={t('回源域名')} className="mono rt-break">{p.originDomain}</td>
                        <td data-label={t('优选 IP')} className="mono">{p.preferredIps.length}</td><td data-label={t('服务节点')} className="small">{(p.serves ?? []).length === 0 ? <span className="sub">{t('未使用')}</span> : <div>{(p.serves ?? []).map((x) => <div key={x.node + x.tag}>{x.node} → <span className="mono">{x.host}</span></div>)}</div>}</td>
                        <td className="rt-actions" style={{ textAlign: 'right' }} onClick={(e) => e.stopPropagation()}>
                          <button className="link" type="button" onClick={() => setCdnDrawer(p)}>{t('编辑')}</button>
                          <button className="link" type="button" style={{ color: 'var(--bad)', marginLeft: 12 }} onClick={() => removeProfile(p)}>{t('删除')}</button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </div>
            {selCDN && <div className="cdn-detail"><CDNAside p={selCDN} onEdit={() => setCdnDrawer(selCDN)} onDelete={() => removeProfile(selCDN)} onChanged={cdn.reload} /></div>}
            <div className="note">{t('给入站添加 CDN 入口：在「入站」页打开入站 → 入口 → CDN。Cloudflare 的 gRPC 需在控制台开启。经 Cloudflare 时 Xray 按 CF-Connecting-IP 识别用户真实 IP；Cloudflare 节点地址不计入 IP 数限制。')}</div>
        </div>
      )}
      {tab === 'routing' && (nodes.length ? <Routing nodes={nodes} /> : <div className="card"><Empty>{t('还没有节点')}</Empty></div>)}
      {tab === 'rulesets' && <RuleSets />}
      {tab === 'dns' && <DNSSettings nodes={nodes} />}
      {chainDrawer && <ChainDrawer chain={chainDrawer === 'new' ? undefined : chainDrawer} nodes={nodes} inbounds={inbounds.data ?? []} onClose={() => setChainDrawer(null)} onSaved={() => { setChainDrawer(null); chains.reload() }} />}
      {cdnDrawer && <CDNDrawer profile={cdnDrawer === 'new' ? undefined : cdnDrawer} others={cdn.data ?? []} onClose={() => setCdnDrawer(null)} onSaved={() => { setCdnDrawer(null); cdn.reload() }} />}
    </>
  )
}

// ProbeInstall pairs a cf-ip-probe speed-test point: the panel creates a
// token that may only report for this profile under this name, and shows the
// complete install command once.
function ProbeInstall({ profile: p, onPaired }: { profile: CDNProfile; onPaired: () => void }) {
  const [source, setSource] = useState('')
  const [carrier, setCarrier] = useState('')
 const [region, setRegion] = useState('')
  const [port, setPort] = useState('')
  const probePort = Number(port) || p.ports[0] || (cdnScheme(p) === 'http' ? 80 : 443)
  const [made, setMade] = useState<{ port?: number; source: string; token: string; mirror: string; scheme?: string; instance?: string; region?: string; carrier?: string } | null>(null)
  const { busy, run } = useAction()
  const toast = useToast()
  const apiUrl = new URL(API, window.location.href).href
  const script = 'https://github.com/cuijianzhuang/polaris-plugins/releases/latest/download/install.sh'
  const q = (v: string) => /^[A-Za-z0-9._:/@-]+$/.test(v) ? v : `'${v.replace(/'/g, `'\\''`)}'`
  const cmd = made && [
    `curl -fsSL ${made.mirror ? made.mirror + '/' : ''}${script} | sudo sh -s --`,
    `--api ${q(apiUrl)} --profile ${p.id} --host ${q(p.originDomain)}`,
    `--token ${made.token} --source ${q(made.source)}`,
    `--args ${q('-scheme ' + (made.scheme || cdnScheme(p)) + ' -port ' + (made.port || probePort))}`,
    made.instance ? `--instance ${q(made.instance)}` : '',
    (made.carrier || carrier) ? `--carrier ${made.carrier || carrier}` : '',
    (made.region || region) ? `--region ${q(made.region || region)}` : '',
    made.mirror ? `--mirror ${q(made.mirror + '/')}` : '',
  ].filter(Boolean).join(' ')
  const manual = `curl -fsSL ${script} | sudo sh -s -- --api ${apiUrl} --profile ${p.id} --host ${p.originDomain} --token <${t('令牌')}> --source <${t('测速点名称')}> --instance <${t('实例名称')}> --args '-scheme ${cdnScheme(p)} -port ${probePort}'`

  return (
    <details style={{ marginTop: 10 }} open={!!made}>
      <summary className="sub" style={{ cursor: 'pointer' }}>{t('添加测速点（一键安装 cf-ip-probe）')}</summary>
      <div className="sub" style={{ margin: '8px 0' }}>{t('填写测速点名称，面板会生成一个只能给这个配置档、以这个名称上报的专用令牌，并给出完整的安装命令。在用户所在地区的 Linux 机器（国内 VPS、树莓派、OpenWrt 路由器）上以 root 运行；OpenWrt 上去掉 sudo。')}</div>
      <p className="hint">{t('同机多端口请使用不同测速点名称；每个安装命令使用独立实例，不覆盖其他测速点。')}</p>
      {!made ? (
        <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
          <input className="input" style={{ flex: '1 1 160px', minWidth: 0 }} value={source} maxLength={40} placeholder={t('测速点名称，例如 上海电信')} aria-label={t('测速点名称')} onChange={(e) => setSource(e.target.value)} />
          <select className="input" style={{ flex: '0 0 auto', width: 'auto' }} value={String(probePort)} aria-label={t('测速端口')} onChange={(e) => setPort(e.target.value)}>
            {Array.from(new Set([...p.ports, ...cdnPorts(cdnScheme(p))])).map((port) => <option key={port} value={String(port)}>{cdnScheme(p).toUpperCase()}:{port}</option>)}
          </select>
          <CDNRegionSelect value={region} onChange={setRegion} label={t('测速点地区')} emptyLabel={t('地区：从名称识别')} />
          <select className="input" style={{ flex: '0 0 auto', width: 'auto' }} value={carrier} aria-label={t('运营商')} onChange={(e) => setCarrier(e.target.value)}>
            <option value="">{t('运营商：从名称识别')}</option>
            <option value="ct">{t('电信')}</option><option value="cu">{t('联通')}</option><option value="cm">{t('移动')}</option>
          </select>
          <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !source.trim()} onClick={() => run(async () => {
            const r = await post<{ port?: number; source: string; token: string; mirror: string; scheme?: string; instance?: string; region?: string; carrier?: string }>(`/cdn-profiles/${p.id}/probes`, { source: source.trim(), port: probePort, ...(region ? { region } : {}), ...(carrier ? { carrier } : {}) })
            setMade(r); onPaired()
          })}>{t('生成安装命令')}</GlassButton>
        </div>
      ) : (
        <div style={{ display: 'grid', gap: 8 }}>
          <div className="note warn small">{t('命令里含有专用令牌，只显示这一次。再次生成同名测速点会让旧令牌失效。')}</div>
          <div className="row" style={{ flexWrap: 'nowrap', alignItems: 'flex-start' }}><code className="small" style={{ flex: 1, wordBreak: 'break-all' }}>{cmd}</code><GlassButton size="sm" onClick={async () => { await copyText(cmd!); toast(t('已复制')) }}>{t('复制')}</GlassButton></div>
          <div><GlassButton size="sm" onClick={() => { setMade(null); setSource(''); setCarrier(''); setRegion('') }}>{t('再添加一个')}</GlassButton></div>
        </div>
      )}
      <details style={{ marginTop: 8 }}>
        <summary className="hint" style={{ cursor: 'pointer' }}>{t('使用已有的 API 令牌')}</summary>
        <div className="row" style={{ flexWrap: 'nowrap', alignItems: 'flex-start', marginTop: 6 }}><code className="small" style={{ flex: 1, wordBreak: 'break-all' }}>{manual}</code><GlassButton size="sm" onClick={() => copyText(manual)}>{t('复制')}</GlassButton></div>
      </details>
    </details>
  )
}

const carrierLabel = (c: string) => ({ ct: t('电信'), cu: t('联通'), cm: t('移动') } as Record<string, string>)[c] ?? c

// CFTokenCard sets the CDN token (cdn_cf_token): the Cloudflare token every
// CDN profile uses. It needs more permissions than the DNS token in 系统设置.
function CFTokenCard({ onSaved }: { onSaved: () => void }) {
  const settings = useLoad(readSettings)
  const { busy, run } = useAction()
  const [editing, setEditing] = useState(false)
  const [token, setToken] = useState('')
  const set = !!settings.data?.cdn_cf_token_set
  const dnsOnly = !set && !!settings.data?.acme_cf_token_set
  const save = () => run(async () => {
    await put('/settings', { cdn_cf_token: token.trim() })
    setToken(''); setEditing(false); settings.reload(); onSaved()
  }, t('已保存'))
  if (!settings.data || settings.error) return <SettingsGate state={settings} />
  return (
    <fieldset className="settings-fields" disabled={busy || settings.loading}><section className="card cdn-token">
      <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
        <div>
          <b>{t('Cloudflare CDN Token')}</b>
          <div className="sub small">{set ? t('已配置：所有 CDN 配置档共用') : dnsOnly ? t('未配置：暂用「系统设置」的 DNS Token，只能写 DNS 记录；同步 DNS 改 SSL 模式、签 Origin 证书需要在这里填 CDN Token') : t('未配置：填一次，所有 CDN 配置档共用')}</div>
        </div>
        {!editing && <GlassButton size="sm" onClick={() => setEditing(true)}>{set ? t('更换') : t('填写')}</GlassButton>}
      </div>
      {editing && (
        <div style={{ marginTop: 12 }}>
          <GlassFieldInput inputClassName="mono" type="password" autoComplete="off" value={token} onChange={(e) => setToken(e.target.value)} placeholder={t('粘贴 Cloudflare API Token')} aria-label="Cloudflare API Token" />
          <div className="sub small" style={{ marginTop: 6 }}>{t('权限：Zone.Zone 读取、Zone.DNS 编辑、Zone.Zone Settings 编辑、Zone.SSL and Certificates 编辑。用于同步 DNS 记录、设置 SSL 模式、签发 Origin 证书')}</div>
          <div className="row" style={{ marginTop: 10, gap: 8 }}>
            <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !token.trim()} onClick={save}>{t('保存')}</GlassButton>
            <GlassButton size="sm" onClick={() => { setEditing(false); setToken('') }}>{t('取消')}</GlassButton>
          </div>
        </div>
      )}
    </section></fieldset>
  )
}

type ShodanView = { enabled: boolean; query: string; defaultQuery: string; pages: number; keySet: boolean; count: number; total: number; at: string; error: string; sample: string[] }

// ShodanCard turns on third-party reverse proxies found with Shodan as extra
// candidates for the speed-test points (they test and report the good ones).
function ShodanCard({ onSaved }: { onSaved: () => void }) {
  const v = useLoad((signal) => get<ShodanView>('/cdn-shodan', signal))
  const { busy, run } = useAction()
  const [open, setOpen] = useState(false)
  const [f, setF] = useState<{ query: string; pages: number } | null>(null)
  const d = v.data
  if (!d) return null
  const save = (enabled: boolean) => run(async () => {
    await put('/cdn-shodan', { enabled, query: f?.query ?? d.query, pages: f?.pages ?? d.pages })
    setOpen(false); setF(null); v.reload(); onSaved()
  }, enabled ? t('已开启，已搜索一次') : t('已关闭'))
  const at = d.at && !d.at.startsWith('0001') ? ago(d.at) : ''
  return (
    <section className="card cdn-token">
      <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
        <div style={{ minWidth: 0, flex: '1 1 260px' }}>
          <b>{t('第三方反代 IP（Shodan）')}</b> <span className="tag" style={{ marginLeft: 4 }}>{t('可选')}</span>
          <div className="sub small">{d.enabled
            ? t('已开启：搜到 {n} 个候选{at}，测速点会和官方 IP 一起测，只上报能用且更快的', { n: d.count, at: at ? ' · ' + at : '' })
            : t('用 Shodan 搜第三方架设、转发到 Cloudflare 的服务器，交给测速点一起测。国内常比官方 IP 快，但流量会经过陌生人的机器（TLS 仍直达 Cloudflare，对方能看到域名和流量大小），也可能随时失效')}</div>
          {d.error && <div className="note bad small" style={{ marginTop: 8 }}>{t('上次搜索失败：{err}', { err: d.error })}</div>}
          {!d.keySet && <div className="sub small" style={{ marginTop: 4 }}>{t('需要先在「系统设置 → 常规 → Shodan」填写 Shodan API Key（每天搜索一次，每页消耗 1 个查询额度）')} <Link to="/settings#general" className="link">{t('去设置')}</Link></div>}
        </div>
        <div className="row" style={{ gap: 8 }}>
          {d.enabled && <GlassButton size="sm" disabled={busy} onClick={() => run(async () => { await post('/cdn-shodan/refresh'); v.reload() }, t('已搜索'))}>{t('立即搜索')}</GlassButton>}
          <GlassButton size="sm" onClick={() => setOpen(!open)}>{t('设置')}</GlassButton>
          <Switch label={t('第三方反代 IP')} on={d.enabled} onChange={(on) => { if (!busy && (d.keySet || !on)) save(on) }} />
        </div>
      </div>
      {open && (
        <div className="form-grid" style={{ marginTop: 12 }}>
          <Field label={t('Shodan 查询条件')} full hint={t('默认：{q}。官方 Cloudflare IP 会自动排除', { q: d.defaultQuery })}>
            <GlassFieldInput inputClassName="mono" value={f?.query ?? d.query} onChange={(e) => setF({ query: e.target.value, pages: f?.pages ?? d.pages })} />
          </Field>
          <Field label={t('每次搜索页数')} hint={t('每页 100 个结果、消耗 1 个查询额度')}>
            <GlassSelectField value={f?.pages ?? d.pages} onChange={(e) => setF({ query: f?.query ?? d.query, pages: Number(e.target.value) })}>{[1, 2, 3].map((n) => <option key={n} value={n}>{n}</option>)}</GlassSelectField>
          </Field>
          <div className="row" style={{ gap: 8, alignItems: 'flex-end' }}>
            <GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !d.keySet} onClick={() => save(true)}>{t('保存并搜索')}</GlassButton>
            <GlassButton size="sm" onClick={() => { setOpen(false); setF(null) }}>{t('取消')}</GlassButton>
          </div>
          {d.sample.length > 0 && <div className="sub small mono" style={{ gridColumn: '1 / -1' }}>{t('候选示例：')}{d.sample.join('  ')}</div>}
        </div>
      )}
    </section>
  )
}
