import { useEffect, useState } from 'react'
import {GlassButton, GlassFieldInput, GlassSelectField} from '../components/glass'
import { del, get, post, put } from '../api'
import { Drawer, Empty, Field, Switch, fromLines, toLines, useAction, useConfirm, useLoad } from '../components/ui'
import { ago } from '../format'
import { t } from '../i18n'
import type { DNSConfig, DNSServer, DNSSpec, Node, Outbound, RuleSet } from '../types'

// --- rule sets ---

function RuleSetDrawer({ rs, onClose, onSaved }: { rs?: RuleSet; onClose: () => void; onSaved: () => void }) {
  const [f, setF] = useState({
    tag: rs?.tag ?? '', name: rs?.name ?? '', remark: rs?.remark ?? '', sourceUrl: rs?.sourceUrl ?? '',
    domain: toLines(rs?.domain), domainSuffix: toLines(rs?.domainSuffix), domainKeyword: toLines(rs?.domainKeyword), ipCidr: toLines(rs?.ipCidr),
  })
  const [remote, setRemote] = useState(!!rs?.sourceUrl)
  const { busy, run } = useAction()
  const set = (k: keyof typeof f, v: string) => setF({ ...f, [k]: v })
  const save = () => run(async () => {
    const body = {
      tag: f.tag, name: f.name, remark: f.remark, sourceUrl: remote ? f.sourceUrl : '',
      domain: fromLines(f.domain), domainSuffix: fromLines(f.domainSuffix), domainKeyword: fromLines(f.domainKeyword), ipCidr: fromLines(f.ipCidr),
    }
    if (rs) await put(`/rulesets/${rs.id}`, body)
    else await post('/rulesets', body)
    onSaved()
  }, t('规则集已保存，正在下发到节点'))
  return (
    <Drawer title={rs ? t('编辑规则集 {tag}', { tag: rs.tag }) : t('新建规则集')} onClose={onClose} footer={<>
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !f.tag || (remote && !f.sourceUrl)} onClick={save}>{t('保存')}</GlassButton>
    </>}>
      <div className="form-grid">
        <Field label={t('标签')} hint={t('路由规则和 DNS 里用它引用，例如 ruleset:ai')}><GlassFieldInput inputClassName="mono" value={f.tag} onChange={(e) => set('tag', e.target.value.toLowerCase())} placeholder="ai" /></Field>
        <Field label={t('名称')}><GlassFieldInput value={f.name} onChange={(e) => set('name', e.target.value)} placeholder={t('AI 服务')} /></Field>
      </div>
      <Field label={t('来源')}>
        <div className="seg">
          <button type="button" className={'opt' + (!remote ? ' on' : '')} onClick={() => setRemote(false)}>{t('手动填写')}<small>{t('在这里维护列表')}</small></button>
          <button type="button" className={'opt' + (remote ? ' on' : '')} onClick={() => setRemote(true)}>{t('远程列表')}<small>{t('面板每天拉取一次，再下发给所有节点')}</small></button>
        </div>
      </Field>
      {remote ? (
        <Field label={t('列表地址')} hint={t('支持纯域名列表、v2fly 格式（full: / domain: / keyword:）、Clash 规则（DOMAIN-SUFFIX,… / IP-CIDR,…）和 Clash 规则集 payload')}>
          <GlassFieldInput inputClassName="mono" value={f.sourceUrl} onChange={(e) => set('sourceUrl', e.target.value)} placeholder="https://example.com/list.txt" />
        </Field>
      ) : <>
        <Field label={t('域名后缀')} hint={t('每行一个，匹配该域名及其子域名')}><textarea className="input mono" rows={5} value={f.domainSuffix} onChange={(e) => set('domainSuffix', e.target.value)} placeholder={'openai.com\nclaude.ai'} /></Field>
        <Field label={t('完整域名')} hint={t('只匹配这个域名本身')}><textarea className="input mono" rows={3} value={f.domain} onChange={(e) => set('domain', e.target.value)} /></Field>
        <Field label={t('关键词')}><textarea className="input mono" rows={2} value={f.domainKeyword} onChange={(e) => set('domainKeyword', e.target.value)} /></Field>
        <Field label={t('IP 段')} hint={t('CIDR 或单个 IP')}><textarea className="input mono" rows={3} value={f.ipCidr} onChange={(e) => set('ipCidr', e.target.value)} placeholder="1.1.1.0/24" /></Field>
      </>}
      <Field label={t('备注')}><GlassFieldInput value={f.remark} onChange={(e) => set('remark', e.target.value)} /></Field>
    </Drawer>
  )
}

export function RuleSets() {
  const list = useLoad((signal) => get<RuleSet[]>('/rulesets', signal))
  const [drawer, setDrawer] = useState<RuleSet | 'new' | null>(null)
  const { busy, run } = useAction()
  const confirm = useConfirm()
  return (
    <section className="card flush">
      <div className="row" style={{ padding: '12px 16px 4px', justifyContent: 'space-between' }}>
        <div><h2>{t('规则集')}</h2><div className="sub" style={{ margin: 0 }}>{t('在面板统一维护的域名 / IP 列表。路由规则的「规则集」条件和 DNS 分流（ruleset:标签）都可以引用，修改后自动下发到所有节点。')}</div></div>
        <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} onClick={() => setDrawer('new')}>{t('+ 规则集')}</GlassButton>
      </div>
      {list.data?.length === 0 ? <Empty>{t('还没有规则集')}</Empty> : (
        <div className="scroll">
          <table>
            <thead><tr><th>{t('标签')}</th><th>{t('名称')}</th><th>{t('条目')}</th><th>{t('来源')}</th><th>{t('使用位置')}</th><th></th></tr></thead>
            <tbody>
              {(list.data ?? []).map((r) => (
                <tr key={r.id}>
                  <td className="mono">{r.tag}</td>
                  <td>{r.name || '—'}{r.remark && <div className="small mute">{r.remark}</div>}</td>
                  <td className="mono">{r.count}</td>
                  <td style={{ maxWidth: 360 }}>{r.sourceUrl ? <>
                    <div className="mono small" style={{ wordBreak: 'break-all' }}>{r.sourceUrl}</div>
                    <div className="small mute" style={r.fetchError ? { color: 'var(--bad)', wordBreak: 'break-word' } : undefined}>{r.fetchError ? t('拉取失败：{error}', { error: r.fetchError }) : r.fetchedAt ? t('{ago}更新', { ago: ago(r.fetchedAt) }) : t('尚未拉取')}</div>
                  </> : <span className="mute">{t('手动')}</span>}</td>
                  <td>{r.used?.length ? r.used.map((u) => <span key={u} className="tag">{u}</span>) : <span className="mute">{t('未使用')}</span>}</td>
                  <td style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                    {r.sourceUrl && <button className="link" type="button" disabled={busy} onClick={() => run(async () => { await post(`/rulesets/${r.id}/refresh`); list.reload() }, t('已重新拉取'))}>{t('立即更新')}</button>}
                    <button className="link" type="button" style={{ marginLeft: 12 }} onClick={() => setDrawer(r)}>{t('编辑')}</button>
                    <button className="link" type="button" style={{ color: 'var(--bad)', marginLeft: 12 }} onClick={async () => {
                      if (await confirm(t('删除规则集 {tag}？', { tag: r.tag }), { danger: true })) run(async () => { await del(`/rulesets/${r.id}`); list.reload() })
                    }}>{t('删除')}</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {drawer && <RuleSetDrawer rs={drawer === 'new' ? undefined : drawer} onClose={() => setDrawer(null)} onSaved={() => { setDrawer(null); list.reload() }} />}
    </section>
  )
}

// --- DNS ---

const serverPresets: { label: string; s: DNSServer }[] = [
  { label: 'Cloudflare DoH', s: { tag: 'cloudflare', address: 'https://1.1.1.1/dns-query' } },
  { label: 'Google DoH', s: { tag: 'google', address: 'https://8.8.8.8/dns-query' } },
  { label: t('阿里 DNS（国内域名）'), s: { tag: 'alidns', address: '223.5.5.5', domains: ['geosite:cn'] } },
  { label: t('系统 DNS'), s: { tag: 'system', address: 'local' } },
]

const emptySpec = (): DNSSpec => ({ servers: [{ tag: 'cloudflare', address: 'https://1.1.1.1/dns-query' }] })

function hostsText(h?: Record<string, string[]>) {
  return Object.entries(h ?? {}).map(([k, v]) => `${k} ${v.join(' ')}`).join('\n')
}
function parseHosts(s: string): Record<string, string[]> | undefined {
  const out: Record<string, string[]> = {}
  for (const line of s.split('\n')) {
    const [name, ...ips] = line.trim().split(/\s+/)
    if (name && ips.length) out[name] = ips
  }
  return Object.keys(out).length ? out : undefined
}

function SpecEditor({ spec, onChange, tags }: { spec: DNSSpec; onChange: (s: DNSSpec) => void; tags: string[] }) {
  const servers = spec.servers ?? []
  const setServer = (i: number, s: DNSServer) => onChange({ ...spec, servers: servers.map((x, j) => (j === i ? s : x)) })
  const [hosts, setHosts] = useState(hostsText(spec.hosts))
  return <>
    <Field label={t('DNS 服务器')} hint={<>{t('按顺序匹配：填了「域名」的只解析这些域名（分流），第一个不填域名的作为默认。域名写法：geosite:cn、full:a.com、domain:a.com（含子域名）、keyword:a、ruleset:标签。地址写法：8.8.8.8、tcp://…、tls://…（DoT，Xray 不支持）、https://…/dns-query（DoH）、quic://…、local（系统）。')}</>}>
      <div className="dns-servers">
        <div className="dns-row lbl" aria-hidden="true"><span>{t('标签')}</span><span>{t('地址')}</span><span>{t('域名（留空 = 默认）')}</span><span>{t('经由出站')}</span><span /></div>
        {servers.map((s, i) => (
          <div key={i} className="dns-row">
            <GlassFieldInput inputClassName="mono" aria-label={t('标签')} value={s.tag} onChange={(e) => setServer(i, { ...s, tag: e.target.value })} />
            <GlassFieldInput inputClassName="mono" aria-label={t('地址')} value={s.address} onChange={(e) => setServer(i, { ...s, address: e.target.value })} placeholder="https://1.1.1.1/dns-query" />
            <GlassFieldInput inputClassName="mono" aria-label={t('域名')} value={(s.domains ?? []).join(', ')} onChange={(e) => setServer(i, { ...s, domains: fromLines(e.target.value) })} placeholder="geosite:cn, ruleset:ai" />
            <GlassSelectField aria-label={t('经由出站')} value={s.detour ?? ''} onChange={(e) => setServer(i, { ...s, detour: e.target.value || undefined })}>
              <option value="">{t('直接查询')}</option>{tags.map((tg) => <option key={tg} value={tg}>{tg}</option>)}
            </GlassSelectField>
            <GlassButton size="sm" aria-label={t('删除 {tag}', { tag: s.tag })} disabled={servers.length < 2} onClick={() => onChange({ ...spec, servers: servers.filter((_, j) => j !== i) })}>{t('删除')}</GlassButton>
          </div>
        ))}
        <div className="row">
          <GlassButton size="sm" onClick={() => onChange({ ...spec, servers: [...servers, { tag: `dns${servers.length + 1}`, address: '' }] })}>{t('+ 服务器')}</GlassButton>
          {serverPresets.map((p) => (
            <button key={p.label} className="chip" type="button" disabled={servers.some((s) => s.tag === p.s.tag)} onClick={() => onChange({ ...spec, servers: [...servers, p.s] })}>{p.label}</button>
          ))}
        </div>
      </div>
    </Field>
    <div className="form-grid">
      <Field label={t('解析策略')}>
        <GlassSelectField value={spec.strategy ?? ''} onChange={(e) => onChange({ ...spec, strategy: e.target.value || undefined })}>
          <option value="">{t('内核默认')}</option><option value="prefer_ipv4">{t('优先 IPv4')}</option><option value="prefer_ipv6">{t('优先 IPv6')}</option>
          <option value="ipv4_only">{t('只用 IPv4')}</option><option value="ipv6_only">{t('只用 IPv6')}</option>
        </GlassSelectField>
      </Field>
      <Field label={t('路由域名策略')} hint={t('IP 类规则（geoip、IP 段）是否先解析域名再匹配')}>
        <GlassSelectField value={spec.domainStrategy ?? ''} onChange={(e) => onChange({ ...spec, domainStrategy: e.target.value || undefined })}>
          <option value="">{t('不解析（AsIs，默认）')}</option><option value="IPIfNonMatch">{t('域名规则都不匹配时解析（IPIfNonMatch）')}</option><option value="IPOnDemand">{t('遇到 IP 规则就解析（IPOnDemand）')}</option>
        </GlassSelectField>
      </Field>
    </div>
    <Field label="Hosts" hint={t('每行：域名 IP [IP…]')}>
      <textarea className="input mono" rows={3} value={hosts} onChange={(e) => { setHosts(e.target.value); onChange({ ...spec, hosts: parseHosts(e.target.value) }) }} placeholder="panel.internal 10.0.0.2" />
    </Field>
    <Field label="FakeIP" hint={t('只对经由内核 DNS 入口发起的查询生效，一般只在节点作网关 / 透明代理时需要；普通代理节点保持关闭')}>
      <div className="row"><Switch on={!!spec.fakeip} label="FakeIP" onChange={(v) => onChange({ ...spec, fakeip: v ? {} : undefined })} /><span className="small mute">{spec.fakeip ? t('已开启') : t('关闭')}</span></div>
    </Field>
    {spec.fakeip && (
      <div className="form-grid">
        <Field label={t('IPv4 地址段')}><GlassFieldInput inputClassName="mono" value={spec.fakeip.inet4Range ?? ''} placeholder="198.18.0.0/15" onChange={(e) => onChange({ ...spec, fakeip: { ...spec.fakeip, inet4Range: e.target.value || undefined } })} /></Field>
        <Field label={t('IPv6 地址段')}><GlassFieldInput inputClassName="mono" value={spec.fakeip.inet6Range ?? ''} placeholder="fc00::/18" onChange={(e) => onChange({ ...spec, fakeip: { ...spec.fakeip, inet6Range: e.target.value || undefined } })} /></Field>
        <Field label={t('只对这些域名（留空 = 全部）')} full><GlassFieldInput inputClassName="mono" value={(spec.fakeip.domains ?? []).join(', ')} onChange={(e) => onChange({ ...spec, fakeip: { ...spec.fakeip, domains: fromLines(e.target.value) } })} placeholder="geosite:netflix" /></Field>
      </div>
    )}
  </>
}

export function DNSSettings({ nodes }: { nodes: Node[] }) {
  const cfg = useLoad((signal) => get<{ global: DNSConfig; nodes: DNSConfig[] }>('/dns', signal))
  const [scope, setScope] = useState('*')
  const global = scope === '*'
  const outs = useLoad((signal) => (global
    ? Promise.all(nodes.map((n) => get<Outbound[]>(`/nodes/${n.id}/outbounds`))).then((ls) => [...new Set(ls.flat().map((o) => o.tag))])
    : get<Outbound[]>(`/nodes/${scope}/outbounds`, signal).then((ls) => ls.map((o) => o.tag))), [scope, nodes.length])
  const current = global ? cfg.data?.global : cfg.data?.nodes.find((n) => n.scope === scope)
  const [mode, setMode] = useState('off')
  const [spec, setSpec] = useState<DNSSpec>(emptySpec())
  const [ver, setVer] = useState(0) // remounts the editor when the loaded config changes
  useEffect(() => {
    if (!cfg.data) return
    const g = cfg.data.global
    if (global) {
      setMode(g.mode || 'off')
      setSpec(g.spec?.servers?.length ? g.spec : emptySpec())
    } else {
      setMode(current?.mode || 'inherit')
      setSpec(current?.spec?.servers?.length ? current.spec : g.spec?.servers?.length ? g.spec : emptySpec())
    }
    setVer((v) => v + 1)
  }, [cfg.data, scope])
  const { busy, run } = useAction()
  const save = () => run(async () => { await put(`/dns/${scope}`, { mode, spec }); cfg.reload() }, t('DNS 设置已保存并下发'))
  const editing = global ? mode === 'on' : mode === 'custom'
  const tags = ['direct', ...(outs.data ?? [])]
  return (
    <section className="card">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <div><h2>{t('内核 DNS')}</h2><div className="sub" style={{ margin: 0 }}>{t('统一配置节点上 Xray / sing-box / mihomo 的 DNS：DoH / DoT、按域名分流、FakeIP；Hysteria2 只使用默认服务器和解析策略。关闭时内核使用系统解析。')}</div></div>
        <select className="input" style={{ width: 'auto', minWidth: 200 }} value={scope} onChange={(e) => setScope(e.target.value)} aria-label={t('范围')}>
          <option value="*">{t('全局（所有节点）')}</option>
          {nodes.map((n) => {
            const o = cfg.data?.nodes.find((x) => x.scope === n.id)
            return <option key={n.id} value={n.id}>{n.name}{o ? (o.mode === 'off' ? t('（关闭）') : t('（单独配置）')) : ''}</option>
          })}
        </select>
      </div>
      <div style={{ marginTop: 12 }}>
        {global ? (
          <div className="row"><Switch on={mode === 'on'} label={t('启用内核 DNS')} onChange={(v) => setMode(v ? 'on' : 'off')} /><span>{mode === 'on' ? t('已启用，下发到所有未单独配置的节点') : t('未启用（使用系统解析）')}</span></div>
        ) : (
          <div className="seg">
            {([['inherit', t('跟随全局'), cfg.data?.global.mode === 'on' ? t('使用全局 DNS 配置') : t('全局未启用：系统解析')], ['custom', t('单独配置'), t('只对这个节点生效')], ['off', t('关闭'), t('这个节点用系统解析')]] as const).map(([k, l, d]) => (
              <button key={k} type="button" className={'opt' + (mode === k ? ' on' : '')} onClick={() => setMode(k)}>{l}<small>{d}</small></button>
            ))}
          </div>
        )}
      </div>
      {editing && <div style={{ marginTop: 16 }}><SpecEditor key={`${scope}-${ver}`} spec={spec} onChange={setSpec} tags={tags} /></div>}
      <div className="row" style={{ marginTop: 16, justifyContent: 'flex-end' }}>
        <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !cfg.data} onClick={save}>{t('保存并下发')}</GlassButton>
      </div>
    </section>
  )
}
