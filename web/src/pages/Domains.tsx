import { SettingsGate, readSettings } from '../components/SettingsLoad'
import {GlassButton, GlassFieldInput, GlassSelectField} from '../components/glass'
import { useState } from 'react'
import { del, get, post, put } from '../api'
import { useNodes } from '../App'
import { Empty, ErrorNote, Field, Modal, Switch, useAction, useConfirm, useLoad, useToast, PageHeader } from '../components/ui'
import { ago, datetime } from '../format'
import { t } from '../i18n'
import { ProTag, useFeature } from '../components/License'
import type { DNSProvider, DomainBinding } from '../types'

type ProvForm = { id?: string; name: string; kind: 'cloudflare' | 'webhook'; token: string; endpoint: string; hasToken?: boolean }
type BindForm = { id?: string; nodeId: string; providerId: string; domain: string; family: string; proxied: boolean; ttl: number; setNodeDomain: boolean; manualIPv4: string; manualIPv6: string }

const famLabel: Record<string, string> = { ipv4: 'IPv4 (A)', ipv6: 'IPv6 (AAAA)', dual: t('双栈') }
const statusTag: Record<string, [string, string]> = { synced: [t('已同步'), 'tag ok'], pending: [t('待同步'), 'tag warn'], error: [t('失败'), 'tag bad'] }

export default function Domains() {
  const { nodes, refresh } = useNodes()
  const provs = useLoad((signal) => get<DNSProvider[]>('/dns-providers', signal))
  const binds = useLoad((signal) => get<DomainBinding[]>('/domains', signal))
  const ok = useFeature('ddns')
  const [pf, setPf] = useState<ProvForm | null>(null)
  const [bf, setBf] = useState<BindForm | null>(null)
  const [bfManual, setBfManual] = useState(false) // binding target: manual fixed IPs vs following the node
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const toast = useToast()
  const settings = useLoad(readSettings)
  const [auto, setAuto] = useState<{ provider: string; zone: string; family: string; address: boolean } | null>(null)
  const a = auto ?? {
    provider: settings.data?.ddns_auto_provider ?? '', zone: settings.data?.ddns_auto_zone ?? '',
    family: settings.data?.ddns_auto_family || 'ipv4', address: (settings.data?.ddns_auto_address ?? 'true') !== 'false',
  }
  const saveAuto = () => run(async () => {
    await put('/settings', { ddns_auto_provider: a.provider, ddns_auto_zone: a.zone.trim(), ddns_auto_family: a.family, ddns_auto_address: String(a.address) })
    setAuto(null); settings.reload()
  }, a.provider && a.zone.trim() ? t('已开启：新节点接入时自动绑定域名') : t('已关闭自动绑定'))
  const unbound = nodes.filter((n) => !binds.data?.some((b) => b.nodeId === n.id))
  const bindAll = () => run(async () => {
    const r = await post<{ nodeId: string; domain: string; error?: string }[]>('/domains/auto-bind', {})
    binds.reload(); refresh()
    const failed = r.filter((x) => x.error)
    if (failed.length) toast(t('已绑定 {ok} 个，{n} 个写入 DNS 失败：{err}', { ok: r.length - failed.length, n: failed.length, err: failed[0].error }), true)
    else toast(r.length ? t('已为 {n} 个节点绑定域名', { n: r.length }) : t('所有节点都已有域名'))
  })
  const [syncing, setSyncing] = useState(false)
  const syncAll = () => run(async () => {
    setSyncing(true)
    const r = await post<{ domain: string; status: string; error?: string }[]>('/domains/sync-all', {})
    binds.reload()
    const failed = r.filter((x) => x.status === 'error')
    const pending = r.filter((x) => x.status === 'pending')
    if (failed.length) toast(t('{ok} 条已同步，{n} 条失败：{domain} — {err}', { ok: r.length - failed.length - pending.length, n: failed.length, domain: failed[0].domain, err: failed[0].error }), true)
    else if (pending.length) toast(t('{ok} 条已同步，{n} 条待同步（节点暂无公网 IP）', { ok: r.length - pending.length, n: pending.length }))
    else toast(t('已同步全部 {n} 条记录', { n: r.length }))
  }).finally(() => setSyncing(false))
  const nodeName = (id: string) => nodes.find((n) => n.id === id)?.name ?? id
  const provName = (id: string) => provs.data?.find((p) => p.id === id)?.name ?? '—'

  const saveBinding = (f: BindForm) => run(async () => {
    const r = await (f.id ? put('/domains/' + f.id, f) : post('/domains', f))
    setBf(null); binds.reload(); refresh()
    // warning = the DNS write failed; notice = saved fine, but the admin
    // still has something to do (e.g. a self-signed IKEv2 inbound whose
    // entry IP just moved).
    if (r?.warning && r?.notice) toast(t('已保存，但 DNS 写入失败：{err}', { err: r.warning }) + ' ' + r.notice, true)
    else if (r?.warning) toast(t('已保存，但 DNS 写入失败：{err}', { err: r.warning }), true)
    else if (r?.notice) toast(r.notice, true)
    else toast(t('已绑定并写入 DNS'))
  })

  return (
    <>
      <PageHeader title={<>{t('域名与 DDNS')}<ProTag on={ok} /></>} sub={t('把域名解析到节点的公网 IP；Agent 上报的出口 IP 变化后自动更新记录（每 10 分钟兜底同步一次）')}>
        <GlassButton size="md" onClick={() => setPf({ name: '', kind: 'cloudflare', token: '', endpoint: '' })}>+ {t('DNS 服务商')}</GlassButton>
                <GlassButton size="md" material="tinted" disabled={!ok || !provs.data?.length} onClick={() => { setBfManual(false); setBf({ nodeId: nodes[0]?.id ?? '', providerId: provs.data?.[0]?.id ?? '', domain: '', family: 'ipv4', proxied: false, ttl: 60, setNodeDomain: false, manualIPv4: '', manualIPv6: '' }) }}>+ {t('域名绑定')}</GlassButton>
      </PageHeader>
      {!ok && <div className="note warn">{t('域名绑定和 DDNS 是专业版功能：需要在许可证页面激活专业版许可证。已有的绑定照常自动更新，只是不能再新建或修改。DNS 服务商（CDN 与证书也会用到）不受影响。')}</div>}
      <ErrorNote error={provs.error || binds.error} />

      <section className="card flush scroll">
        <div style={{ padding: '14px 16px 0' }}><h2>{t('DNS 服务商')}</h2></div>
        {provs.data?.length === 0 ? <Empty>{t('先添加一个 DNS 服务商：Cloudflare（API Token，Zone.DNS 编辑权限）或自定义 Webhook。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('名称')}</th><th>{t('类型')}</th><th>{t('凭据 / 地址')}</th><th></th></tr></thead>
            <tbody>
              {(provs.data ?? []).map((p) => (
                <tr key={p.id}>
                  <td className="rt-head" style={{ fontWeight: 500 }}>{p.name}</td>
                  <td data-label={t('类型')}><span className="tag">{p.kind === 'cloudflare' ? 'Cloudflare' : 'Webhook'}</span></td>
                  <td data-label={t('凭据 / 地址')} className="mono small">{p.kind === 'webhook' ? p.endpoint : p.hasToken ? t('Token 已保存') : t('使用系统设置的 DNS Token')}</td>
                  <td className="rt-actions" style={{ textAlign: 'right' }}>
                    <button className="link" type="button" onClick={() => setPf({ id: p.id, name: p.name, kind: p.kind, token: '', endpoint: p.endpoint, hasToken: p.hasToken })}>{t('编辑')}</button>
                    <button className="link" type="button" style={{ color: 'var(--bad)', marginLeft: 12 }} onClick={async () => {
                      if (await confirm(t('删除 DNS 服务商 {name}？', { name: p.name }), { danger: true })) run(async () => { await del('/dns-providers/' + p.id); provs.reload() })
                    }}>{t('删除')}</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <SettingsGate state={settings}><fieldset className="settings-fields" disabled={busy || settings.loading}><section className="card">
        <h2>{t('自动绑定')}</h2>
        <div className="sub" style={{ marginTop: 0 }}>{t('新节点接入时自动绑定「节点名.根域名」（如 bwg-hk.node.example.com），IP 变化后自动更新。节点名里的中文会被去掉，重名自动加序号。')}</div>
        <div className="grid g2" style={{ marginTop: 12 }}>
          <Field label={t('DNS 服务商')}>
            <GlassSelectField value={a.provider} onChange={(e) => setAuto({ ...a, provider: e.target.value })}>
              <option value="">{t('不自动绑定')}</option>
              {(provs.data ?? []).map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
            </GlassSelectField>
          </Field>
          <Field label={t('根域名')} hint={t('需在该服务商下（Cloudflare 里有这个域名的 Zone）')}>
            <GlassFieldInput inputClassName="mono" value={a.zone} placeholder="node.example.com" onChange={(e) => setAuto({ ...a, zone: e.target.value })} />
          </Field>
          <Field label={t('记录类型')}>
            <GlassSelectField value={a.family} onChange={(e) => setAuto({ ...a, family: e.target.value })}>
              {Object.entries(famLabel).map(([k, l]) => <option key={k} value={k}>{l}</option>)}
            </GlassSelectField>
          </Field>
          <label className="row small" style={{ alignSelf: 'end', paddingBottom: 10 }}>
            <Switch label={t('设为节点域名')} on={a.address} onChange={(v) => setAuto({ ...a, address: v })} />{t('设为节点域名：订阅优先用域名（换 IP 后客户端无需更新订阅）')}
          </label>
        </div>
        <div className="row" style={{ marginTop: 8 }}>
          <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !auto} onClick={saveAuto}>{t('保存')}</GlassButton>
          <GlassButton size="md" disabled={busy || !!auto || !settings.data?.ddns_auto_provider || !settings.data?.ddns_auto_zone || unbound.length === 0} onClick={bindAll}
            title={auto ? t('先保存设置') : undefined}>{t('为未绑定的节点补绑')}{unbound.length ? `（${unbound.length}）` : ''}</GlassButton>
        </div>
      </section></fieldset></SettingsGate>

      <section className="card flush scroll">
        <div className="row" style={{ padding: '14px 16px 0', justifyContent: 'space-between' }}>
          <h2 style={{ margin: 0 }}>{t('域名绑定')}</h2>
          {(binds.data?.length ?? 0) > 0 && <GlassButton size="sm" disabled={busy} onClick={syncAll}>{syncing ? <><span className="spinner" />{t('同步中…')}</> : t('全部立即同步')}</GlassButton>}
        </div>
        {binds.data?.length === 0 ? <Empty>{t('还没有域名绑定。绑定后节点的公网 IP 会自动写入 DNS 记录。')}</Empty> : (
          <table className="rtable">
            <thead><tr><th>{t('域名')}</th><th>{t('节点')}</th><th>{t('服务商')}</th><th>{t('记录')}</th><th>{t('当前值')}</th><th>{t('状态')}</th><th>{t('同步时间')}</th><th></th></tr></thead>
            <tbody>
              {(binds.data ?? []).map((b) => {
                const n = nodes.find((x) => x.id === b.nodeId)
                const [sl, sc] = statusTag[b.status] ?? [b.status, 'tag']
                return (
                  <tr key={b.id}>
                    <td className="mono rt-head" style={{ fontWeight: 500 }}>{b.domain}{b.proxied && <span className="tag warn" style={{ marginLeft: 6 }}>{t('CDN 代理')}</span>}</td>
                    <td data-label={t('节点')}>{nodeName(b.nodeId)}{n && !n.ddns && /^[\d.]+$|:/.test(n.address) && <div className="small mute" title={t('节点地址是固定 IP，记录会一直写这个 IP；开启 DDNS 或把地址改成域名后才跟随出口 IP')}>{t('节点地址为固定 IP')}</div>}</td>
                    <td data-label={t('服务商')}>{provName(b.providerId)}</td>
                    <td data-label={t('记录')} className="small">{famLabel[b.family] ?? b.family} · TTL {b.ttl || 'auto'}</td>
                    <td data-label={t('当前值')} className="mono small">{b.current || '—'}{(b.manualIPv4 || b.manualIPv6) && <span className="tag" style={{ marginLeft: 6 }}>{t('手动')}</span>}</td>
                    <td data-label={t('状态')} className="rt-wrap"><span className={sc} title={b.lastError}>{sl}</span>{b.lastError && <div className="small" style={{ color: 'var(--bad)', maxWidth: 220 }}>{b.lastError}</div>}</td>
                    <td data-label={t('同步时间')} className="small" title={datetime(b.syncedAt)}>{ago(b.syncedAt)}</td>
                    <td className="rt-actions" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                      <button className="link" type="button" disabled={busy} onClick={() => run(async () => { await post(`/domains/${b.id}/sync`); binds.reload() }, t('已同步'))}>{t('立即同步')}</button>
                      <button className="link" type="button" style={{ marginLeft: 12 }} onClick={() => { setBfManual(!!(b.manualIPv4 || b.manualIPv6)); setBf({ id: b.id, nodeId: b.nodeId, providerId: b.providerId, domain: b.domain, family: b.family, proxied: b.proxied, ttl: b.ttl, setNodeDomain: false, manualIPv4: b.manualIPv4 ?? '', manualIPv6: b.manualIPv6 ?? '' }) }}>{t('编辑')}</button>
                      <button className="link" type="button" style={{ color: 'var(--bad)', marginLeft: 12 }} onClick={async () => {
                        if (!(await confirm(t('解除绑定 {domain}？', { domain: b.domain }), { danger: true, ok: t('解除') }))) return
                        const purge = await confirm(t('同时删除 DNS 服务商上 {domain} 的 A / AAAA 记录？', { domain: b.domain }), { ok: t('删除记录') })
                        run(async () => { await del(`/domains/${b.id}${purge ? '?purge=1' : ''}`); binds.reload() }, t('已解除'))
                      }}>{t('解除')}</button>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </section>

      <section className="card">
        <h2>{t('节点公网 IP')}</h2>
        <div className="sub" style={{ marginTop: 4 }}>{t('由 Agent 定期探测出口地址并随心跳上报；开启 DDNS 的节点 IP 变化后立即更新其绑定域名并通知 Telegram 管理员。')}</div>
        <div className="scroll" style={{ marginTop: 10 }}>
        <table className="rtable">
          <thead><tr><th>{t('节点')}</th><th>DDNS</th><th>IPv4</th><th>IPv6</th><th>{t('最近变化')}</th></tr></thead>
          <tbody>
            {nodes.map((n) => (
              <tr key={n.id}>
                <td className="rt-head" style={{ fontWeight: 500 }}>{n.name}</td>
                <td data-label="DDNS"><Switch label={`${n.name} DDNS`} on={n.ddns} onChange={(v) => run(async () => { await put(`/nodes/${n.id}`, { name: n.name, address: n.address, domain: n.domain, region: n.region, flag: n.flag, labels: n.labels, defaultCore: n.defaultCore, trafficRate: n.trafficRate, sortOrder: n.sortOrder, noFirewall: n.noFirewall, xrayAccessLog: n.xrayAccessLog ?? false, ddns: v }); refresh() })} /></td>
                <td data-label="IPv4" className="mono small">{n.publicIpv4 || '—'}</td>
                <td data-label="IPv6" className="mono small rt-break">{n.publicIpv6 || '—'}</td>
                <td data-label={t('最近变化')} className="small">{n.ipChangedAt ? ago(n.ipChangedAt) : '—'}</td>
              </tr>
            ))}
          </tbody>
        </table>
        </div>
      </section>

      {pf && (
        <Modal title={pf.id ? t('编辑 DNS 服务商') : t('添加 DNS 服务商')} onClose={() => setPf(null)} footer={<>
          <GlassButton size="md" onClick={() => setPf(null)}>{t('取消')}</GlassButton>
          <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !pf.name} onClick={() => run(async () => {
            await (pf.id ? put('/dns-providers/' + pf.id, pf) : post('/dns-providers', pf)); setPf(null); provs.reload()
          }, t('已保存'))}>{t('保存')}</GlassButton>
        </>}>
          <Field label={t('名称')}><GlassFieldInput value={pf.name} onChange={(e) => setPf({ ...pf, name: e.target.value })} placeholder="cf-main" /></Field>
          <Field label={t('类型')}>
            <div className="seg">
              {(['cloudflare', 'webhook'] as const).map((k) => (
                <button key={k} type="button" className={'opt' + (pf.kind === k ? ' on' : '')} onClick={() => setPf({ ...pf, kind: k })}>
                  {k === 'cloudflare' ? 'Cloudflare' : 'Webhook'}<small>{k === 'cloudflare' ? t('API Token 直接写 A/AAAA 记录') : t('POST JSON 到自定义地址（适配其他 DNS）')}</small>
                </button>
              ))}
            </div>
          </Field>
          {pf.kind === 'cloudflare' ? (
            <Field label="API Token" hint={pf.hasToken ? t('已保存（留空不修改）') : t('可选：留空使用「系统设置」里的 Cloudflare DNS Token；另一个 Cloudflare 账号才需要单独填。权限：Zone.Zone 读取 + Zone.DNS 编辑')}>
              <GlassFieldInput inputClassName="mono" type="password" autoComplete="off" value={pf.token} onChange={(e) => setPf({ ...pf, token: e.target.value })} />
            </Field>
          ) : <>
            <Field label={t('Webhook 地址')} hint={'POST JSON：{"action":"set|delete","domain","type":"A|AAAA","content","ttl","proxied"}'}>
              <GlassFieldInput inputClassName="mono" value={pf.endpoint} onChange={(e) => setPf({ ...pf, endpoint: e.target.value })} placeholder="https://dns.example.com/hook" />
            </Field>
            <Field label={t('Bearer Token（可选）')} hint={pf.hasToken ? t('已保存（留空不修改）') : t('作为 Authorization: Bearer 头发送')}>
              <GlassFieldInput inputClassName="mono" type="password" autoComplete="off" value={pf.token} onChange={(e) => setPf({ ...pf, token: e.target.value })} />
            </Field>
          </>}
        </Modal>
      )}

      {bf && (
        <Modal title={bf.id ? t('编辑域名绑定') : t('域名绑定节点 IP')} onClose={() => setBf(null)} footer={<>
          <GlassButton size="md" onClick={() => setBf(null)}>{t('取消')}</GlassButton>
          <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !bf.domain || !bf.nodeId || !bf.providerId || (bfManual && !bf.manualIPv4 && !bf.manualIPv6)} onClick={() => saveBinding(bf)}>{busy ? t('写入中…') : t('保存并同步')}</GlassButton>
        </>}>
          <Field label={t('域名')}><GlassFieldInput inputClassName="mono" value={bf.domain} onChange={(e) => setBf({ ...bf, domain: e.target.value })} placeholder="jp1.example.com" /></Field>
          <div className="form-grid">
            <Field label={t('节点')}>
              <GlassSelectField value={bf.nodeId} onChange={(e) => setBf({ ...bf, nodeId: e.target.value })}>
                {nodes.map((n) => <option key={n.id} value={n.id}>{n.name} {n.publicIpv4 ? `· ${n.publicIpv4}` : ''}</option>)}
              </GlassSelectField>
            </Field>
            <Field label={t('DNS 服务商')}>
              <GlassSelectField value={bf.providerId} onChange={(e) => setBf({ ...bf, providerId: e.target.value })}>
                {(provs.data ?? []).map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
              </GlassSelectField>
            </Field>
            <Field label={t('记录类型')}>
              <GlassSelectField value={bf.family} onChange={(e) => { const f = e.target.value; setBf({ ...bf, family: f, manualIPv4: f === 'ipv6' ? '' : bf.manualIPv4, manualIPv6: f === 'ipv4' ? '' : bf.manualIPv6 }) }}>
                {Object.entries(famLabel).map(([k, v]) => <option key={k} value={k}>{v}</option>)}
              </GlassSelectField>
            </Field>
            <Field label={t('TTL（秒）')} hint={t('1 或 0 为自动')}><GlassFieldInput inputClassName="mono" inputMode="numeric" value={bf.ttl} onChange={(e) => setBf({ ...bf, ttl: Number(e.target.value) || 0 })} /></Field>
          </div>
          <Field label={t('绑定目标')}>
            <div className="seg">
              <button type="button" className={'opt' + (!bfManual ? ' on' : '')} onClick={() => { setBfManual(false); setBf({ ...bf, manualIPv4: '', manualIPv6: '' }) }}>
                {t('跟随节点 IP')}<small>{t('记录跟随节点公网 IP（DDNS）')}</small>
              </button>
              <button type="button" className={'opt' + (bfManual ? ' on' : '')} onClick={() => setBfManual(true)}>
                {t('手动固定 IP')}<small>{t('专线入口等固定地址填这里')}</small>
              </button>
            </div>
          </Field>
          {bfManual && (
            <div className="form-grid">
              <Field label="IPv4" hint={bf.family === 'ipv6' ? t('记录类型为 IPv6，不发布') : t('留空不发布')}>
                <GlassFieldInput inputClassName="mono" disabled={bf.family === 'ipv6'} value={bf.manualIPv4} onChange={(e) => setBf({ ...bf, manualIPv4: e.target.value.trim() })} placeholder="203.0.113.10" />
              </Field>
              <Field label="IPv6" hint={bf.family === 'ipv4' ? t('记录类型为 IPv4，不发布') : t('留空不发布')}>
                <GlassFieldInput inputClassName="mono" disabled={bf.family === 'ipv4'} value={bf.manualIPv6} onChange={(e) => setBf({ ...bf, manualIPv6: e.target.value.trim() })} placeholder="2001:db8::10" />
              </Field>
            </div>
          )}
          <label className="row small"><Switch label={t('CDN 代理')} on={bf.proxied} onChange={(v) => setBf({ ...bf, proxied: v })} />{t('开启 Cloudflare 代理（橙色云，直连协议请勿开启）')}</label>
          {!bf.id && <label className="row small"><Switch label={t('设为节点域名')} on={bf.setNodeDomain} onChange={(v) => setBf({ ...bf, setNodeDomain: v })} />{t('同时设为该节点的域名（用于证书与 {x} 入口）', { x: '{node.domain}' })}</label>}
        </Modal>
      )}
    </>
  )
}
