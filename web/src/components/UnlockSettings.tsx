import { useEffect, useState } from 'react'
import { get, put } from '../api'
import { t } from '../i18n'
import { SettingsSaveBar, useSettingsDraft, useSettingsSave } from './SettingsDrafts'
import { Field, Switch, useLoad } from './ui'
import { bytes } from '../format'
import { GlassButton, GlassFieldInput } from './glass'

// Unlock service card (settings → unlock service): master switch,
// public-service gate, custom domains, and the maintained streaming
// service registry — built-in platforms' domain lists and region
// templates are editable, and operators can register additional
// platforms (steering only; built-in platforms also have media
// checkers).

const BUILTIN_SERVICES: { key: string; name: string }[] = [
  { key: 'netflix', name: 'Netflix' },
  { key: 'disney', name: 'Disney+' },
  { key: 'youtube', name: 'YouTube' },
  { key: 'tiktok', name: 'TikTok' },
  { key: 'chatgpt', name: 'ChatGPT' },
  { key: 'bilibili', name: 'Bilibili' },
  { key: 'hbo', name: 'HBO / Max' },
]

type SvcRow = { key: string; name: string; builtin: boolean; domainsText: string; regionsText: string; probeText: string }
type UnlockForm = { enabled: boolean; pub: boolean; domains: string; services: SvcRow[] }

function parseMap(raw: unknown): Record<string, string[]> {
  try {
    const m = JSON.parse(String(raw ?? '{}'))
    return typeof m === 'object' && m !== null ? m : {}
  } catch { return {} }
}

function slugify(name: string): string {
  return name.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 32)
}

// One-click platform presets. Domain lists follow the public NF
// (nfdns.top) collection, tightened: platform-owned domains, API
// hosts and named CDN hosts only — no whole-CDN suffixes
// (cloudfront.net / akamaized.net), no ad/analytics domains, no
// shared-infrastructure domains (digicert.com, challenges.cloudflare.com).
const PRESETS: { label: string; name: string; key: string; domains: string; regions: string }[] = [
  { label: 'DMM', name: 'DMM', key: 'dmm', domains: 'dmm.com\ndmm.co.jp\ndmm-extension.com\ndmmapis.com\nvideomarket.jp\np-smith.com\nvmdash-cenc.akamaized.net\nimg.vm-movie.jp', regions: 'JP' },
  { label: 'Hulu', name: 'Hulu', key: 'hulu', domains: 'hulu.com\nhulu.jp\nhappyon.jp\nhjholdings.jp\nhuluim.com\nhulustream.com\nhuluad.com', regions: 'US, JP' },
  { label: 'Prime Video', name: 'Prime Video', key: 'primevideo', domains: 'primevideo.com\natv-ps.amazon.com\natv-ext.amazon.com\natv-ps-fe.amazon.com\natv-ps-fe.amazon.co.jp\natv-ext-fe.amazon.com\natv-ps-eu.amazon.com\natv-ext-eu.amazon.com\naiv-cdn.net\naiv-delivery.net\npv-cdn.net\nmedia-amazon.com\nfls-na.amazon.com\nd25xi40x97liuc.cloudfront.net\nd27xxe7juh1us6.cloudfront.net\nd1v5ir2lpwr8os.cloudfront.net\nd22qjgkvxw22r6.cloudfront.net\ndmqdd6hw24ucf.cloudfront.net', regions: 'US, JP' },
  { label: 'DAZN', name: 'DAZN', key: 'dazn', domains: 'dazn.com\ndazn-api.com\ndazndn.com\nindazn.com\nd151l6v8er5bdm.cloudfront.net\nd1sgwhnao7452x.cloudfront.net\ndcalivedazn.akamaized.net\ndcblivedazn.akamaized.net', regions: 'JP, DE' },
  { label: 'Claude', name: 'Claude', key: 'claude', domains: 'anthropic.com\nclaude.ai\nclaude.com\nclau.de\nclaudeusercontent.com', regions: 'US' },
  { label: 'Gemini', name: 'Gemini', key: 'gemini', domains: 'gemini.google.com\ngemini.google\nproactivebackend-pa.googleapis.com\nrobinfrontend-pa.googleapis.com\naisandbox-pa.googleapis.com\nsignaler-pa.clients6.google.com\ngeminiweb-pa.clients.google.com\ngeminiweb-pa.clients6.google.com\nwebchannel-alkalimakersuite-pa.clients6.google.com', regions: 'US' },
  { label: 'Grok', name: 'Grok', key: 'grok', domains: 'grok.com', regions: 'US' },
  { label: 'Abema', name: 'Abema', key: 'abema', domains: 'abema.io\nabema.tv\nabema-tv.com\nds-linear-abematv.akamaized.net\nlinear-abematv.akamaized.net\nds-vod-abematv.akamaized.net\nvod-abematv.akamaized.net\nvod-playout-abematv.akamaized.net\nhayabusa.io\nhayabusa.media', regions: 'JP' },
  { label: 'NicoNico', name: 'NicoNico', key: 'niconico', domains: 'nicovideo.jp\nnimg.jp\nsocdm.com\ndmc.nico', regions: 'JP' },
  { label: 'U-NEXT', name: 'U-NEXT', key: 'unext', domains: 'unext.jp\nnxtv.jp', regions: 'JP' },
  { label: 'TVer', name: 'TVer', key: 'tver', domains: 'tver.jp\nedge.api.brightcove.com\nplayers.brightcove.net', regions: 'JP' },
  { label: 'Viu', name: 'Viu', key: 'viu', domains: 'viu.com\nviu.tv\nviu.now.com\nd1k2us671qcoau.cloudfront.net\nd2anahhhmp1ffz.cloudfront.net\ndfp6rglgjqszk.cloudfront.net\nd3o7oi00quuwqu.cloudfront.net', regions: 'HK, SG' },
  { label: 'Bahamut', name: 'Bahamut', key: 'bahamut', domains: 'gamer.com.tw\nbahamut.com.tw\nbahamut.akamaized.net\ngamer-cds.cdn.hinet.net\nviblast.com', regions: 'TW' },
  { label: 'KKTV', name: 'KKTV', key: 'kktv', domains: 'kktv.com.tw\nkktv.me\nkk.stream', regions: 'TW' },
  { label: 'MyTVSuper', name: 'MyTVSuper', key: 'mytvsuper', domains: 'mytvsuper.com\ntvb.com\ntvbanywhere.com', regions: 'HK' },
  { label: 'Paramount+', name: 'Paramount+', key: 'paramount', domains: 'paramountplus.com\ncbsaavideo.com\ncbsivideo.com\npplusstatic.com\nlink.theplatform.com', regions: 'US' },
  { label: 'Peacock', name: 'Peacock', key: 'peacock', domains: 'peacocktv.com\npeacock.com', regions: 'US' },
  { label: 'Discovery+', name: 'Discovery+', key: 'discoveryplus', domains: 'discoveryplus.com\ndiscovery.com\ndisco-api.com\ndiscovery.uplynk.com\nx-default-stgec.uplynk.com\ncontent-ause1-ur-discovery1.uplynk.com', regions: 'US, GB' },
]

export function UnlockSettings() {
  const info = useLoad((signal) => get<Record<string, any>>('/settings', signal))
  const [form, setForm] = useState<UnlockForm | null>(null)
  const [baseline, setBaseline] = useState('')
  const [openKey, setOpenKey] = useState<string>('')
  const [draft, setDraft] = useState({ name: '', key: '', domains: '', regions: '' })
  const [addError, setAddError] = useState('')
  const saver = useSettingsSave()
  useEffect(() => {
    if (info.data) {
      const effD = parseMap(info.data.unlock_domains_effective)
      const effT = parseMap(info.data.unlock_templates_effective)
      let customs: { key: string; name: string }[] = []
      try { const p = JSON.parse(String(info.data.unlock_services_custom ?? '[]')); customs = Array.isArray(p) ? p : [] } catch { customs = [] }
      const effP = (() => { try { return JSON.parse(String(info.data.unlock_probes_effective ?? '{}')) as Record<string, string> } catch { return {} } })()
      const mk = (key: string, name: string, builtin: boolean): SvcRow => ({
        key, name, builtin,
        domainsText: (effD[key] ?? []).join('\n'),
        regionsText: (effT[key] ?? []).join(', '),
        probeText: effP[key] ?? '',
      })
      const next: UnlockForm = {
        enabled: (info.data.unlock_enabled ?? 'true') === 'true',
        pub: (info.data.unlock_public_enabled ?? 'false') === 'true',
        domains: info.data.unlock_custom_domains ?? '',
        services: [
          ...BUILTIN_SERVICES.map((sv) => mk(sv.key, sv.name, true)),
          ...customs.map((sv) => mk(sv.key, sv.name, false)),
        ],
      }
      setForm(next)
      setBaseline(JSON.stringify(next))
    }
  }, [info.data])
  const dirty = !!form && !!baseline && JSON.stringify(form) !== baseline
  const save = async () => {
    if (!dirty || !form) return true
    if (saver.busy || info.loading) return false
    return saver.run(async () => {
      await put('/settings', {
        unlock_enabled: String(form.enabled),
        unlock_public_enabled: String(form.pub),
        unlock_custom_domains: form.domains,
        unlock_service_domains: JSON.stringify(Object.fromEntries(form.services.map((sv) => [
          sv.key,
          sv.domainsText.split(/\n+/).map((x) => x.trim()).filter(Boolean),
        ]))),
        unlock_route_templates: JSON.stringify(Object.fromEntries(form.services.map((sv) => [
          sv.key,
          sv.regionsText.split(/[,，\s]+/).map((x) => x.trim().toUpperCase()).filter(Boolean),
        ]))),
        unlock_service_names: JSON.stringify(Object.fromEntries(form.services.filter((sv) => !sv.builtin).map((sv) => [sv.key, sv.name]))),
        unlock_service_probes: JSON.stringify(Object.fromEntries(form.services.filter((sv) => !sv.builtin && sv.probeText.trim()).map((sv) => [sv.key, sv.probeText.trim()]))),
      })
      setBaseline(JSON.stringify(form))
      info.reload()
    })
  }
  useSettingsDraft({
    label: t('解锁服务'), dirty, busy: saver.busy, save,
    discard: () => { if (baseline) setForm(JSON.parse(baseline)) },
  })
  const v = form
  const setSvc = (key: string, patch: Partial<SvcRow>) => {
    if (!v) return
    setForm({ ...v, services: v.services.map((sv) => (sv.key === key ? { ...sv, ...patch } : sv)) })
  }
  const addService = (preset?: typeof PRESETS[number]) => {
    if (!v) return
    const name = (preset?.name ?? draft.name).trim()
    const key = (preset?.key ?? (draft.key.trim() || slugify(name)))
    const domains = preset?.domains ?? draft.domains
    const regions = preset?.regions ?? draft.regions
    if (!name) { setAddError(t('请填写平台名称')); return }
    if (!/^[a-z0-9][a-z0-9_-]{1,31}$/.test(key)) { setAddError(t('平台标识不合法（小写字母/数字/-/_）')); return }
    if (v.services.some((sv) => sv.key === key)) { setAddError(t('该平台标识已存在')); return }
    if (!domains.trim()) { setAddError(t('请至少填写一个域名')); return }
    setAddError('')
    setForm({ ...v, services: [...v.services, { key, name, builtin: false, domainsText: domains, regionsText: regions, probeText: '' }] })
    setDraft({ name: '', key: '', domains: '', regions: '' })
    setOpenKey(key)
  }
  return (
    <section className="card ops-stack">
      <div className="ctitle"><h2>{t('解锁服务')}</h2></div>
      <div className="hint">{t('自建 DNS 解锁：把某些节点设为解锁后端，其他节点（或外部用户）经它解锁流媒体。后端与消费关系在各节点详情的「DNS 解锁」卡里配置。')}</div>
      {info.error && <div className="note warn" role="alert">{info.error}</div>}
      <fieldset className="settings-fields" disabled={saver.busy || info.loading || !v}>
        <Field label={t('解锁服务总开关')} hint={t('关闭后所有后端的解锁 DNS 与 SNI 出口立即停止下发，消费节点回落直连解析；节点上的角色配置保留，重新开启即恢复')}>
          <label className="row small">
            <Switch label={t('解锁服务总开关')} on={v?.enabled ?? true} onChange={(x) => v && setForm({ ...v, enabled: x })} />
            {v?.enabled ? t('已开启') : t('已关闭')}
          </label>
        </Field>
        <Field label={t('对外解锁服务')} hint={t('开放后，用户中心出现「解锁服务」：用户可授权自己的公网 IP，使用已开启对外服务的解锁后端（节点详情里逐个开启）')}>
          <label className="row small">
            <Switch label={t('对外解锁服务')} on={v?.pub ?? false} disabled={!v?.enabled} onChange={(x) => v && setForm({ ...v, pub: x })} />
            {t('开启')}
          </label>
        </Field>
        <Field label={t('解锁自定义域名')} hint={t('追加到内置解锁域名列表（每行一个域名，含子域名）')} htmlFor="unlock-domains">
          <GlassFieldInput id="unlock-domains" value={v?.domains ?? ''} disabled={!v?.enabled} onChange={(e) => v && setForm({ ...v, domains: e.target.value })} placeholder="example.com" />
        </Field>
      </fieldset>
      {info.data && (
        <p className="small mute">
          {t('当前状态')}：{info.data.unlock_backends ?? 0} {t('个解锁后端')} · {info.data.unlock_consumers ?? 0} {t('个消费节点')} · {info.data.unlock_clients ?? 0} {t('个对外授权用户')}
        </p>
      )}

      <div className="ctitle" style={{ marginTop: 4 }}><h3>{t('流媒体平台')}</h3></div>
      <div className="hint">{t('每个平台用于解锁分流的域名列表与地区偏好（模板）。保存后替换该平台的内置列表，改动立即下发到所有解锁后端与消费节点。自定义平台只参与分流，不带流媒体检测。')}</div>
      <fieldset className="settings-fields" disabled={saver.busy || info.loading || !v}>
        {(v?.services ?? []).map((sv) => {
          const domainCount = sv.domainsText.split(/\n+/).map((x) => x.trim()).filter(Boolean).length
          const open = openKey === sv.key
          return (
            <div key={sv.key} style={{ borderTop: '1px solid var(--border, #e5e7eb)', padding: '8px 0' }}>
              <div className="row small" style={{ justifyContent: 'space-between' }}>
                <span>
                  <strong>{sv.name}</strong>
                  {!sv.builtin && <span className="mute"> · {t('自定义')}</span>}
                  <span className="mute"> · {domainCount} {t('个域名')}</span>
                  {sv.regionsText && <span className="mute"> · {sv.regionsText}</span>}
                </span>
                <span className="row small" style={{ gap: 6 }}>
                  <GlassButton size="sm" onClick={() => setOpenKey(open ? '' : sv.key)}>{open ? t('收起') : t('编辑')}</GlassButton>
                  {!sv.builtin && (
                    <GlassButton size="sm" onClick={() => v && setForm({ ...v, services: v.services.filter((x) => x.key !== sv.key) })}>{t('删除')}</GlassButton>
                  )}
                </span>
              </div>
              {open && (
                <div style={{ marginTop: 8 }}>
                  {!sv.builtin && (
                    <Field label={t('平台名称')} htmlFor={`usvc-name-${sv.key}`}>
                      <GlassFieldInput id={`usvc-name-${sv.key}`} value={sv.name} onChange={(e) => setSvc(sv.key, { name: e.target.value })} />
                    </Field>
                  )}
                  <Field label={t('域名列表')} hint={t('每行一个域名，含子域名')} htmlFor={`usvc-domains-${sv.key}`}>
                    <textarea id={`usvc-domains-${sv.key}`} className="input mono" rows={4} style={{ width: '100%', fontSize: 12 }}
                      value={sv.domainsText} onChange={(e) => setSvc(sv.key, { domainsText: e.target.value })} />
                  </Field>
                  {!sv.builtin && (
                    <Field label={t('检测地址')} hint={t('填一个该平台的 https 地址，流媒体检测会用通用探活测它（留空则该平台不参与检测）')} htmlFor={`usvc-probe-${sv.key}`}>
                      <GlassFieldInput id={`usvc-probe-${sv.key}`} value={sv.probeText} onChange={(e) => setSvc(sv.key, { probeText: e.target.value })} placeholder="https://www.example.com/" />
                    </Field>
                  )}
                  <Field label={t('地区偏好')} hint={t('模板「按地区自动匹配」的优先顺序（两位地区代码，逗号分隔）')} htmlFor={`usvc-regions-${sv.key}`}>
                    <GlassFieldInput id={`usvc-regions-${sv.key}`} value={sv.regionsText} onChange={(e) => setSvc(sv.key, { regionsText: e.target.value })} placeholder="SG, US, JP" />
                  </Field>
                </div>
              )}
            </div>
          )
        })}
        <div style={{ borderTop: '1px solid var(--border, #e5e7eb)', paddingTop: 10 }}>
          <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}>
            <strong>{t('添加平台')}</strong>
            {PRESETS.map((p) => (
              <GlassButton key={p.key} size="sm" onClick={() => addService(p)}>+ {p.label}</GlassButton>
            ))}
          </div>
          <Field label={t('平台名称')} htmlFor="usvc-new-name">
            <GlassFieldInput id="usvc-new-name" value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value, key: slugify(e.target.value) })} placeholder="Prime Video" />
          </Field>
          <Field label={t('平台标识')} hint={t('小写字母/数字/-/_，保存后不可修改')} htmlFor="usvc-new-key">
            <GlassFieldInput id="usvc-new-key" value={draft.key} onChange={(e) => setDraft({ ...draft, key: e.target.value })} placeholder="primevideo" />
          </Field>
          <Field label={t('域名列表')} hint={t('每行一个域名，含子域名')} htmlFor="usvc-new-domains">
            <textarea id="usvc-new-domains" className="input mono" rows={3} style={{ width: '100%', fontSize: 12 }}
              value={draft.domains} onChange={(e) => setDraft({ ...draft, domains: e.target.value })} placeholder={'primevideo.com\namazonvideo.com'} />
          </Field>
          <Field label={t('地区偏好')} htmlFor="usvc-new-regions">
            <GlassFieldInput id="usvc-new-regions" value={draft.regions} onChange={(e) => setDraft({ ...draft, regions: e.target.value })} placeholder="US, JP" />
          </Field>
          {addError && <div className="note warn" role="alert">{addError}</div>}
          <GlassButton size="sm" onClick={() => addService()}>{t('添加平台')}</GlassButton>
        </div>
        <div>
          <button type="button" className="btn" disabled={!v || saver.busy} onClick={() => {
            if (!v || !info.data) return
            const bd = parseMap(info.data.unlock_domains_builtin)
            const bt = parseMap(info.data.unlock_templates_builtin)
            setForm({
              ...v,
              services: v.services.map((sv) => sv.builtin
                ? { ...sv, domainsText: (bd[sv.key] ?? []).join('\n'), regionsText: (bt[sv.key] ?? []).join(', ') }
                : sv),
            })
          }}>{t('恢复内置域名与模板')}</button>
        </div>
      </fieldset>
      <SettingsSaveBar loading={info.loading} dirty={dirty} busy={saver.busy} error={saver.error || info.error} disabled={info.loading || !info.data} onSave={save} />
      <UnlockOverview />
    </section>
  )
}

type OverviewData = {
  day: string
  backends: {
    nodeId: string; name: string; region?: string; serviceOn: boolean; public: boolean
    health?: { dns: boolean; egress443: boolean; egress80: boolean; shared443: boolean; shared80: boolean; proxy: boolean }
    domainCount: number; consumers: number; clients: number
    traffic: { consumerKey: string; up: number; down: number }[]
  }[]
  consumers: { nodeId: string; name: string; routes: Record<string, { backend: string; backendName: string; mode: string; failedOver: boolean }> }[]
}

function UnlockOverview() {
  const ov = useLoad((signal) => get<OverviewData>('/nodes/unlock-overview', signal))
  const d = ov.data
  return (
    <div style={{ marginTop: 18 }}>
      <div className="ctitle"><h3>{t('解锁总览')}</h3></div>
      {ov.loading && <div className="hint">{t('加载中…')}</div>}
      {d && d.backends.length === 0 && <div className="hint">{t('尚无解锁后端。')}</div>}
      {d && d.backends.map((b) => {
        const serving = b.health ? (b.health.dns && (b.health.egress443 || b.health.shared443)) : null
        const totUp = b.traffic.reduce((a, r) => a + r.up, 0)
        const totDown = b.traffic.reduce((a, r) => a + r.down, 0)
        return (
          <div key={b.nodeId} style={{ borderTop: '1px solid var(--border, #e5e7eb)', padding: '8px 0' }}>
            <div className="row small" style={{ justifyContent: 'space-between' }}>
              <span><strong>{b.name}</strong>{b.region ? <span className="mute"> · {b.region}</span> : null}
                <span className="mute"> · {b.domainCount} {t('个域名')} · {b.consumers} {t('个消费')} · {b.clients} {t('个授权用户')}</span></span>
              <span className="mute">
                {!b.serviceOn ? t('本节点已停用') : serving === null ? t('暂无健康报告') : serving ? t('健康') : t('监听异常')}
                {b.health?.proxy ? ' · SOCKS ✓' : ''}
              </span>
            </div>
            {(totUp > 0 || totDown > 0) && (
              <div className="small mute" style={{ marginTop: 2 }}>
                {t('今日流量')} ↑{bytes(totUp)} ↓{bytes(totDown)}
                {b.traffic.map((r) => (
                  <span key={r.consumerKey}> · {r.consumerKey}：↑{bytes(r.up)} ↓{bytes(r.down)}</span>
                ))}
              </div>
            )}
          </div>
        )
      })}
      {d && d.consumers.length > 0 && (
        <div style={{ marginTop: 10 }}>
          <div className="small"><strong>{t('消费关系')}</strong></div>
          {d.consumers.map((cu) => (
            <div key={cu.nodeId} className="small mute" style={{ marginTop: 2 }}>
              {cu.name}: {Object.entries(cu.routes).map(([svc, r]) => `${svc} → ${r.backendName}${r.mode === 'proxy' ? ` (${t('代理')})` : ''}${r.failedOver ? ` (${t('已切换')})` : ''}`).join('; ')}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
