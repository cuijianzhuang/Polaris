import { useState } from 'react'
import { get, put } from '../api'
import { t } from '../i18n'
import { GlassButton, GlassFieldInput, GlassSelectField } from './glass'
import { Empty, Field, Switch, useAction, useLoad } from './ui'

// Self-hosted DNS unlock (design docs/design/dns-unlock.md): a node can
// serve as an unlock backend (SNI egress + steering resolver) and/or
// consume another backend's unlock via injected kernel DNS policy.

export type UnlockBulk = { nodes: Record<string, { backend: boolean; consumerOf: string }> }

type UnlockView = {
  nodeId: string; backendEnabled: boolean; dnsPort: number; egressHttpsPort: number; egressHttpPort: number; consumerOf: string
  consumers: { nodeId: string; name: string }[]; agentSupported: boolean; domainCount: number; listVersion: string
  publicService: boolean; publicEnabled: boolean; clientCount: number
  serviceEnabled: boolean
  backends: { nodeId: string; name: string; region?: string; proxySupported?: boolean }[]
  consumerRoutes: Record<string, string>
  consumerModes: Record<string, string>
  templates: Record<string, string[]>
  effectiveRoutes: Record<string, string>
  failedOver: string[]
  services: { key: string; name: string; domains: number }[]
}

// UnlockBadges marks backend / consumer roles in the node list.
export function UnlockBadges({ data, names }: { data?: { backend: boolean; consumerOf: string }; names?: Record<string, string> }) {
  if (!data) return null
  return (
    <>
      {data.backend && <span className="mbadge ok" title={t('该节点是 DNS 解锁后端')}>{t('解锁后端')}</span>}
      {data.consumerOf && <span className="mbadge" title={t('流媒体域名经后端节点解锁')}>{t('解锁')} → {names?.[data.consumerOf] ?? data.consumerOf}</span>}
    </>
  )
}

export function NodeUnlockCard({ node }: { node: { id: string; name: string } }) {
  const view = useLoad((signal) => get<UnlockView>(`/nodes/${node.id}/unlock`, signal), [node.id])
  const [port, setPort] = useState('')
  const [routes, setRoutes] = useState<Record<string, string> | null>(null)
  const save = useAction()
  const v = view.data
  const [modes, setModes] = useState<Record<string, string> | null>(null)
  const [egress, setEgress] = useState<{ https: string; http: string } | null>(null)
  const modeVal = modes ?? v?.consumerModes ?? {}
  if (view.loading) return <section className="card"><h2>{t('DNS 解锁')}</h2><Empty>{t('加载中…')}</Empty></section>
  if (!v) return null
  const portVal = port === '' ? String(v.dnsPort) : port
  const egressVal = egress ?? { https: v.egressHttpsPort ? String(v.egressHttpsPort) : '', http: v.egressHttpPort ? String(v.egressHttpPort) : '' }
  const routeVal = routes ?? v.consumerRoutes
  const applyRoutes = (next: Record<string, string>) => { setRoutes(next); apply({ consumerRoutes: next }) }
  const allServices = v.services.filter((sv) => sv.domains > 0).map((sv) => sv.key)
  const applyAll = (backendId: string) => {
    const next: Record<string, string> = {}
    for (const k of allServices) next[k] = backendId
    applyRoutes(next)
  }
  // Common template: route each service to the first backend in its
  // preferred regions (maintained in settings → unlock service);
  // services without a regional match keep their current choice.
  const applyRegionTemplate = () => {
    const next = { ...routeVal }
    for (const k of allServices) {
      const prefs = v.templates?.[k] ?? []
      const hit = prefs.map((r) => v.backends.find((b) => (b.region ?? '').toUpperCase() === r)).find(Boolean)
      if (hit) next[k] = hit.nodeId
    }
    applyRoutes(next)
  }
  const apply = (patch: Record<string, unknown>) => save.run(async () => {
    await put(`/nodes/${node.id}/unlock`, patch)
    view.reload()
  }, t('已保存，配置将下发到节点'))
  return (
    <section className="card">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <h2 style={{ margin: 0 }}>{t('DNS 解锁')}</h2>
        <span className="tag">{t('域名列表')} v{v.listVersion} · {v.domainCount} {t('个域名')}</span>
      </div>
      <div style={{ marginTop: 10 }}>
        <Field label={t('解锁服务（本节点总开关）')} hint={t('关闭后本节点不作后端、也不作消费节点，配置保留；消费它的节点会自动故障切换或回落直连')}>
          <label className="row small">
            <Switch label={t('解锁服务（本节点总开关）')} on={v.serviceEnabled} disabled={save.busy} onChange={(x) => apply({ serviceEnabled: x })} />
            {v.serviceEnabled ? t('已开启') : t('已关闭')}
          </label>
        </Field>
        {v.serviceEnabled && (<>
        <Field label={t('作解锁后端')} hint={v.agentSupported ? t('开启后本节点对外提供 SNI 出口与解锁 DNS，消费节点的流媒体流量将从本节点出网') : t('当前 Agent 不支持（需升级 Agent）')}>
          <label className="row small">
            <Switch label={t('作解锁后端')} on={v.backendEnabled} disabled={!v.agentSupported || save.busy} onChange={(x) => apply({ backendEnabled: x })} />
            {v.backendEnabled ? t('已开启') : t('开启')}
          </label>
        </Field>
        {v.backendEnabled && (
          <Field label={t('对外提供解锁服务')} hint={v.publicEnabled ? t('在用户中心向用户开放：用户授权其公网 IP 后可直接使用本后端的解锁 DNS 与出口') : t('需先在设置 → 解锁服务里开启「对外解锁服务」')}>
            <label className="row small">
              <Switch label={t('对外提供解锁服务')} on={v.publicService} disabled={save.busy} onChange={(x) => apply({ publicService: x })} />
              {v.publicService ? t('已开启') : t('开启')}{v.clientCount > 0 ? ` · ${v.clientCount} ${t('个授权用户')}` : ''}
            </label>
          </Field>
        )}
        {v.backendEnabled && (
          <Field label={t('出口监听端口')} hint={t('留空 = 默认 443 / 80。改成其他端口后，服务流量仍到 443/80，需在机器上按用户指南做按来源重定向（或改走代理模式）')} htmlFor="unlock-egress-https">
            <span className="row small">
              <span className="mute">HTTPS</span>
              <GlassFieldInput id="unlock-egress-https" type="number" min={0} max={65535} style={{ width: 100 }} value={egressVal.https} placeholder="443" onChange={(e) => setEgress({ ...egressVal, https: e.target.value })} />
              <span className="mute">HTTP</span>
              <GlassFieldInput id="unlock-egress-http" type="number" min={0} max={65535} style={{ width: 100 }} value={egressVal.http} placeholder="80" onChange={(e) => setEgress({ ...egressVal, http: e.target.value })} />
              <GlassButton size="sm" disabled={save.busy} onClick={() => apply({ egressHttpsPort: Number(egressVal.https || 0), egressHttpPort: Number(egressVal.http || 0) })}>{t('保存')}</GlassButton>
            </span>
          </Field>
        )}
        {v.backendEnabled && (
          <Field label={t('解锁 DNS 端口')} htmlFor="unlock-dns-port">
            <span className="row small">
              <GlassFieldInput id="unlock-dns-port" type="number" min={1} max={65535} style={{ width: 110 }} value={portVal} onChange={(e) => setPort(e.target.value)} />
              <GlassButton size="sm" disabled={save.busy || portVal === String(v.dnsPort)} onClick={() => apply({ dnsPort: Number(portVal) })}>{t('保存')}</GlassButton>
            </span>
          </Field>
        )}
        {v.backendEnabled && (
          <p className="small mute" style={{ margin: '4px 0 0' }}>
            {v.consumers.length ? `${t('消费节点')}：${v.consumers.map((x) => x.name).join('、')}` : t('尚无消费节点使用本后端')}
          </p>
        )}
        <div style={{ marginTop: 14 }}>
          <div className="small" style={{ fontWeight: 600 }}>{t('作消费节点（按服务分流）')}</div>
          <p className="small mute" style={{ margin: '2px 0 8px' }}>{t('每个服务可指向不同地区的后端，一个节点同时解锁多地区（sing-box / mihomo / xray 生效）')}</p>
          {v.backends.length > 0 && (
            <div className="row small" style={{ gap: 8, flexWrap: 'wrap', margin: '0 0 6px' }}>
              <GlassButton size="sm" disabled={save.busy} onClick={applyRegionTemplate}>{t('常用模板：按地区自动匹配')}</GlassButton>
              <GlassSelectField aria-label={t('全部走同一后端')} style={{ width: 200 }} value="" disabled={save.busy}
                onChange={(e) => { if (e.target.value) applyAll(e.target.value) }}>
                <option value="">{t('全部走同一后端…')}</option>
                {v.backends.map((b) => <option key={b.nodeId} value={b.nodeId}>{b.name}{(b.region ?? '') ? ` · ${b.region}` : ''}</option>)}
              </GlassSelectField>
              <GlassButton size="sm" disabled={save.busy} onClick={() => applyAll('')}>{t('全部清空')}</GlassButton>
            </div>
          )}
          {v.services.filter((sv) => sv.domains > 0).map((sv) => (
            <div key={sv.key} className="row small" style={{ justifyContent: 'space-between', marginTop: 6 }}>
              <span>{sv.name}<span className="mute"> · {sv.domains} {t('个域名')}</span>{v.failedOver.includes(sv.key) && v.effectiveRoutes[sv.key] ? <span style={{ color: 'var(--warn)' }}> · {t('已故障切换至')} {v.backends.find((b) => b.nodeId === v.effectiveRoutes[sv.key])?.name ?? v.effectiveRoutes[sv.key]}</span> : null}</span>
              <span className="row small" style={{ gap: 6 }}>
                <GlassSelectField aria-label={sv.name} style={{ width: 200 }} value={routeVal[sv.key] ?? ''} disabled={save.busy}
                  onChange={(e) => { const next = { ...routeVal, [sv.key]: e.target.value }; setRoutes(next); applyRoutes(next) }}>
                  <option value="">{t('不使用解锁后端')}</option>
                  {v.backends.map((b) => <option key={b.nodeId} value={b.nodeId}>{b.name}{(b.region ?? '') ? ` · ${b.region}` : ''}</option>)}
                </GlassSelectField>
                {(routeVal[sv.key] ?? '') !== '' && (
                  <GlassSelectField aria-label={t('解锁模式')} style={{ width: 92 }} value={modeVal[sv.key] ?? 'dns'} disabled={save.busy}
                    onChange={(e) => { const next = { ...modeVal, [sv.key]: e.target.value }; setModes(next); apply({ consumerModes: next }) }}>
                    <option value="dns">DNS</option>
                    <option value="proxy" disabled={!v.backends.find((b) => b.nodeId === routeVal[sv.key])?.proxySupported}>{t('代理')}</option>
                  </GlassSelectField>
                )}
              </span>
            </div>
          ))}
        </div>
        </>)}
      </div>
    </section>
  )
}
