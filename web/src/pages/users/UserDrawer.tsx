import { ProTag, useFeature } from '../../components/License'
import { GlassButton } from '../../components/glass'
import { useState } from 'react'
import TrafficChart from '../../components/TrafficChart'
import UserTrafficSources from '../../components/UserTrafficSources'
import { UserOnlineDetails } from '../../components/UserOnline'
import { del, download, get, post, put } from '../../api'
import { useNodes } from '../../App'
import { Copy, Drawer, Field, QR, Switch, useAction, useConfirm, useLoad, Section } from '../../components/ui'
import { ago, bytes, date, datetime, GB } from '../../format'
import type { Group, Inbound, NodeQuota, User, UserDevice } from '../../types'
import { TrafficEdit } from '../../components/UserTools'
import { t, tr } from '../../i18n'
import { planSummary, UserPlanModal } from '../../components/Plans'
import { GameEntitlementFields, GameUsageDetails, gameDuration, type GameForm } from '../../components/Game'
import { toggle } from './shared'
import { GlassFieldInput, GlassSelectField } from '../../components/glass'

/** Authorisation: whole nodes, groups and single inbounds; shows what that adds up to. */
export function Access({ groups, nodeIds, groupIds, inboundIds, onChange }: {
  groups: Group[]; nodeIds: string[]; groupIds: string[]; inboundIds: string[]
  onChange: (k: 'nodeIds' | 'groupIds' | 'inboundIds', v: string[]) => void
}) {
  const { nodes } = useNodes()
  const inbounds = useLoad((signal) => get<Inbound[]>('/inbounds', signal))
  const ins = (inbounds.data ?? []).filter((i) => i.enabled)
  const viaGroup = new Set(groups.filter((g) => groupIds.includes(g.id)).flatMap((g) => g.inboundIds))
  const effective = ins.filter((i) => nodeIds.includes(i.nodeId) || viaGroup.has(i.id) || inboundIds.includes(i.id))
  const effNodes = new Set(effective.map((i) => i.nodeId))
  const [showIns, setShowIns] = useState(inboundIds.length > 0)
  return (
    <section className="access">
      <div className="access-head">
        <b>{t('授权')}</b>
        <span className="small mute">{t('可用')} <b className="mono">{effective.length}</b> {t('个入站')} · <b className="mono">{effNodes.size}</b> {t('个节点')}</span>
      </div>
      <Field label={t('节点')} hint={t('绑定整台节点：包含其全部入站，以后新增的入站也自动生效')}>
        <div className="row">
          {nodes.map((n) => (
            <button key={n.id} type="button" className={'chip' + (nodeIds.includes(n.id) ? ' on' : '')} aria-pressed={nodeIds.includes(n.id)}
              onClick={() => onChange('nodeIds', toggle(nodeIds, n.id))}>
              <span className="dot" style={{ background: n.status === 'online' ? 'var(--ok)' : 'var(--input-strong)' }} />{n.name}
            </button>
          ))}
          {nodes.length === 0 && <span className="hint">{t('还没有节点')}</span>}
        </div>
      </Field>
      <Field label={t('分组')} hint={t('按分组授权：分组里的入站对组内所有用户生效')}>
        <div className="row">
          {groups.map((g) => (
            <button key={g.id} type="button" className={'chip' + (groupIds.includes(g.id) ? ' on' : '')} aria-pressed={groupIds.includes(g.id)}
              onClick={() => onChange('groupIds', toggle(groupIds, g.id))}>{tr(g.name)}<span className="mute small" style={{ marginLeft: 4 }}>{g.inboundIds.length}</span></button>
          ))}
          {groups.length === 0 && <span className="hint">{t('还没有分组')}</span>}
        </div>
      </Field>
      <div>
        <button type="button" className="link" onClick={() => setShowIns(!showIns)}>{showIns ? t('收起') : t('单独授权入站')}{inboundIds.length > 0 && t('（{n}）', { n: inboundIds.length })}</button>
        {showIns && (
          <div className="access-ins">
            {nodes.filter((n) => ins.some((i) => i.nodeId === n.id)).map((n) => (
              <div key={n.id} className="access-node">
                <div className="small" style={{ fontWeight: 600 }}>{n.name}{nodeIds.includes(n.id) && <span className="tag info-tag" style={{ marginLeft: 6 }}>{t('已整台绑定')}</span>}</div>
                <div className="row">
                  {ins.filter((i) => i.nodeId === n.id).map((i) => {
                    const covered = nodeIds.includes(n.id) || viaGroup.has(i.id)
                    const on = inboundIds.includes(i.id)
                    return (
                      <button key={i.id} type="button" disabled={covered && !on} title={covered ? t('已通过节点或分组授权') : ''}
                        className={'chip sm' + (on || covered ? ' on' : '')} onClick={() => onChange('inboundIds', toggle(inboundIds, i.id))}>
                        {i.tag}<span className="mono small" style={{ marginLeft: 4, opacity: .7 }}>:{i.port}</span>
                      </button>
                    )
                  })}
                </div>
              </div>
            ))}
          </div>
        )}
      </div>
    </section>
  )
}

export type SubCheckResult = {
  status: string; problems: string[]; formats: Record<string, number>; url: string
  inbounds: { id: string; tag: string; node: string; via: string[]; included: boolean; reason?: string }[]
}

export const viaText = (v: string) => (v === 'node' ? t('整台节点') : v === 'inbound' ? t('单独授权') : t('分组 {name}', { name: v.replace(/^group:/, '') }))

/** Explains what the user's subscription contains, and why something is missing. */
export function SubCheck({ userId }: { userId: string }) {
  const [res, setRes] = useState<SubCheckResult | null>(null)
  const { busy, run } = useAction()
  const check = () => run(async () => setRes(await get<SubCheckResult>(`/users/${userId}/sub-check`)))
  const fmts: [string, string][] = [['links', t('通用')], ['clash', 'Clash'], ['singbox', 'sing-box'], ['surge', 'Surge'], ['loon', 'Loon'], ['quanx', 'QX']]
  return (
    <section className="field">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <span className="lbl">{t('订阅诊断')}</span>
        <GlassButton size="sm" disabled={busy} onClick={check}>{res ? t('重新检查') : t('检查订阅')}</GlassButton>
      </div>
      {res && (
        <div className="subcheck">
          {res.problems.length === 0
            ? <div className="note ok-note">{t('订阅正常：共 {n} 个节点', { n: res.formats.links ?? 0 })}</div>
            : res.problems.map((p) => <div key={p} className="note bad">{p}</div>)}
          <div className="row small">{fmts.map(([k, l]) => <span key={k} className={'tag' + ((res.formats[k] ?? 0) === 0 ? ' warn' : '')}>{l} {res.formats[k] ?? 0}</span>)}</div>
          {res.inbounds.length > 0 && (
            <table>
              <thead><tr><th>{t('入站')}</th><th>{t('节点')}</th><th>{t('授权来源')}</th><th>{t('状态')}</th></tr></thead>
              <tbody>{res.inbounds.map((i) => (
                <tr key={i.id}>
                  <td className="mono">{i.tag}</td><td>{i.node || '—'}</td>
                  <td className="small">{i.via.map(viaText).join(t('、'))}</td>
                  <td className="small">{i.included ? (i.reason ? <span style={{ color: 'var(--warn-ink)' }}>⚠ {i.reason}</span> : '✓ ' + t('包含')) : <span style={{ color: 'var(--bad)' }}>✗ {i.reason}</span>}</td>
                </tr>
              ))}</tbody>
            </table>
          )}
          <div className="hint">{t('某个客户端格式为 0 表示该格式不支持这些协议组合（如 Surge 不支持 VLESS / REALITY）。')}</div>
        </div>
      )}
    </section>
  )
}

export function UserDrawer({ user, groups: all, onClose, onSaved, onDelete }: { user?: User; groups: Group[]; onClose: () => void; onSaved: () => void; onDelete: (u: User) => void }) {
  const speedOK = useFeature('speed_limit')
  const addonsOK = useFeature('plan_addons')
  const groups = all.filter((g) => !g.plan)
  const plans = all.filter((g) => g.plan)
  const [planModal, setPlanModal] = useState(false)
  const sp = plans.length > 0 || user?.planId ? 1 : 0 // the plan section shifts the step numbers
  const initLimitGB = user?.trafficLimit ? String(+(user.trafficLimit / GB).toFixed(2)) : ''
  const initFwdGB = user?.fwdTraffic ? String(+(user.fwdTraffic / GB).toFixed(2)) : ''
  // A plan-managed forwarding quota is read-only until the admin converts
  // it into a direct grant (user-relay-quota D2).
  const fwdPlanManaged = user?.fwdSource === 'plan'
  const [fwdConvert, setFwdConvert] = useState(false)
  const fwdRO = fwdPlanManaged && !fwdConvert
  // Same for the game entitlement (game-acceleration D4): plan-managed
  // is read-only until converted into a direct grant.
  const initGameGB = user?.game_traffic ? String(+(user.game_traffic / GB).toFixed(2)) : ''
  const initGameHours = user?.game_time_limit_sec ? String(+(user.game_time_limit_sec / 3600).toFixed(2)) : ''
  const gamePlanManaged = user?.game_source === 'plan'
  const [gameConvert, setGameConvert] = useState(false)
  const gameRO = gamePlanManaged && !gameConvert
  // Same discipline for the remote-desktop entitlement
  // (remote-desktop §5): plan-managed is read-only until converted.
  const rdPlanManaged = user?.rd_source === 'plan'
  const [rdConvert, setRdConvert] = useState(false)
  const rdRO = rdPlanManaged && !rdConvert
  const confirm = useConfirm()
  const [f, setF] = useState({
    username: user?.username ?? '', limitGB: initLimitGB,
    expire: user?.expireAt ? date(user.expireAt) : '', ipLimit: String(user?.ipLimit ?? 0), resetPolicy: user?.resetPolicy ?? 'none',
    resetDay: String(user?.resetDay ?? 1), remark: user?.remark ?? '', status: user?.status === 'disabled' ? 'disabled' : 'active',
    groupIds: user?.groupIds ?? groups.filter((g) => g.isDefault).map((g) => g.id), afterDays: String(user?.expireAfterDays || ''),
    nodeIds: user?.nodeIds ?? [], inboundIds: user?.inboundIds ?? [], telegramId: user?.telegramId ? String(user.telegramId) : '', email: user?.email ?? '',
    expireMode: !user?.expireAt && user?.expireAfterDays ? 'first' : 'date',
    renewDays: user?.renewDays ? String(user.renewDays) : '', renewMax: user?.renewMax ? String(user.renewMax) : '',
    fwdMax: user?.fwdMax ? String(user.fwdMax) : '', fwdPortLo: user?.fwdPortLo ? String(user.fwdPortLo) : '', fwdPortHi: user?.fwdPortHi ? String(user.fwdPortHi) : '',
    fwdGB: initFwdGB, fwdRate: user?.fwdRate ? String(user.fwdRate) : '', fwdSpeed: user?.fwdSpeedMbps ? String(user.fwdSpeedMbps) : '',
    fwdResetDay: String(user?.fwdResetDay ?? 0), fwdExpire: user?.fwdExpireAt ? date(user.fwdExpireAt) : '',
    gameMode: user?.game_billing_mode ?? '', gameDevices: String(user?.game_devices ?? 0),
    gameGB: initGameGB, gameHours: initGameHours, gameUnlimited: !!user?.game_unlimited,
    gameServices: user?.game_services ?? [] as string[],
    gameResetDay: String(user?.game_reset_day ?? 0), gameExpire: user?.game_expire_at ? date(user.game_expire_at) : '',
    rdEnabled: !!user?.rd_enabled, rdMax: user?.rd_max_sessions ? String(user.rd_max_sessions) : '',
    rdExpire: user?.rd_expire_at ? date(user.rd_expire_at) : '',
    loginPw: '', clearLoginPw: false,
    vpnName: user?.vpnUsername ?? '', vpnPw: '', clearVpn: false, ovpnMode: user?.ovpnModeOverride ?? '',
    deviceLimit: String(user?.deviceLimit ?? 0),
    speedUp: user?.speedUpMbps ? String(user.speedUpMbps) : '', speedDown: user?.speedDownMbps ? String(user.speedDownMbps) : '',
    planId: user?.planId ?? '',
  })
  // Picking a plan fills in its limits; they can still be edited.
  const pickPlan = (id: string) => {
    const p = plans.find((x) => x.id === id)
    setF((x) => {
      if (!p) return { ...x, planId: id }
      const exp = new Date()
      exp.setDate(exp.getDate() + (p.days ?? 0))
      return {
        ...x, planId: id, limitGB: p.trafficLimit ? String(+(p.trafficLimit / GB).toFixed(2)) : '', ipLimit: String(p.ipLimit ?? 0),
        deviceLimit: String(p.deviceLimit ?? 0), resetPolicy: p.resetPolicy || 'none', resetDay: String(p.resetDay || 1),
        expireMode: 'date', expire: p.days ? date(exp.toISOString()) : '', speedUp: '', speedDown: '',
      }
    })
  }
  const set = (k: string, v: unknown) => setF((x) => ({ ...x, [k]: v }))
  const setGame = (k: keyof GameForm, v: string | boolean | string[]) => set(
    { mode: 'gameMode', devices: 'gameDevices', trafficGB: 'gameGB', timeHours: 'gameHours', unlimited: 'gameUnlimited', services: 'gameServices' }[k], v)
  // The game grant group goes out only when the admin actually changed
  // it (or converted it): an untouched group would still be applied by
  // the server and leave an audit entry on every unrelated save.
  const gameDirty = !!user && (gameConvert || JSON.stringify({
    m: f.gameMode, d: f.gameDevices, gb: f.gameGB, h: f.gameHours, u: f.gameUnlimited, s: f.gameServices, r: f.gameResetDay, e: f.gameExpire,
  }) !== JSON.stringify({
    m: user.game_billing_mode ?? '', d: String(user.game_devices ?? 0), gb: initGameGB, h: initGameHours, u: !!user.game_unlimited,
    s: user.game_services ?? [], r: String(user.game_reset_day ?? 0), e: user.game_expire_at ? date(user.game_expire_at) : '',
  }))
  // Same dirty discipline as the game group: an untouched RD group
  // would still be applied by the server and audited on every save.
  const rdDirty = !!user && (rdConvert || JSON.stringify({
    e: f.rdEnabled, m: f.rdMax, x: f.rdExpire,
  }) !== JSON.stringify({
    e: !!user.rd_enabled, m: user.rd_max_sessions ? String(user.rd_max_sessions) : '', x: user.rd_expire_at ? date(user.rd_expire_at) : '',
  }))
  const { busy, run } = useAction()
  const save = () => run(async () => {
    const body = {
      username: f.username,
      // The field shows a rounded value: keep the exact quota unless it was edited.
      trafficLimit: user && f.limitGB === initLimitGB ? user.trafficLimit : Math.round(Number(f.limitGB || 0) * GB), ipLimit: Number(f.ipLimit) || 0,
      expireAt: f.expireMode === 'date' && f.expire ? new Date(f.expire + 'T23:59:59').toISOString() : null,
      expireAfterDays: f.expireMode === 'first' ? Number(f.afterDays) || 0 : 0, resetPolicy: f.resetPolicy, resetDay: Number(f.resetDay) || 0,
      remark: f.remark, status: f.status, groupIds: f.groupIds, nodeIds: f.nodeIds, inboundIds: f.inboundIds,
      telegramId: Number(f.telegramId.trim()) || 0, email: f.email.trim(),
      renewDays: Number(f.renewDays) || 0, renewMax: Number(f.renewMax) || 0, deviceLimit: Number(f.deviceLimit) || 0,
      speedUpMbps: Number(f.speedUp) || 0, speedDownMbps: Number(f.speedDown) || 0, planId: f.planId,
      // Only sent when the admin typed a new sign-in password or asked
      // to clear it; absent means unchanged.
      ...(user && (f.loginPw || f.clearLoginPw) ? { loginPassword: f.clearLoginPw ? '' : f.loginPw } : {}),
      ...((f.clearVpn || f.vpnPw || f.vpnName !== (user?.vpnUsername ?? '')) ? { vpnClear: f.clearVpn, vpnUsername: f.vpnName, ...(f.vpnPw ? { vpnPassword: f.vpnPw } : {}) } : {}),
      // Per-user OpenVPN auth mode override: sent only when changed.
      ...(user && f.ovpnMode !== (user.ovpnModeOverride ?? '') ? { ovpnModeOverride: f.ovpnMode } : {}),
      // The forwarding grant group goes out only when it is editable:
      // a plan-managed quota the admin did not convert stays untouched.
      ...(user && !fwdRO ? {
        fwd: {
          max: Number(f.fwdMax) || 0, portLo: Number(f.fwdPortLo) || 0, portHi: Number(f.fwdPortHi) || 0,
          // Same exactness rule as the traffic quota: untouched means
          // the stored bytes, not a GB round-trip.
          traffic: f.fwdGB === initFwdGB ? (user.fwdTraffic ?? 0) : Math.round(Number(f.fwdGB || 0) * GB),
          rate: Number(f.fwdRate) || 0, speedMbps: Number(f.fwdSpeed) || 0,
          resetDay: Number(f.fwdResetDay) || 0,
          expireAt: f.fwdExpire ? new Date(f.fwdExpire + 'T23:59:59').toISOString() : null,
          convert: fwdConvert,
        },
      } : {}),
      ...(user && !gameRO && gameDirty ? {
        game: {
          billingMode: f.gameMode, devices: Number(f.gameDevices) || 0, services: f.gameServices,
          // Same exactness rule as the traffic quota: untouched means
          // the stored value, not a unit round-trip.
          traffic: f.gameGB === initGameGB ? (user.game_traffic ?? 0) : Math.round(Number(f.gameGB || 0) * GB),
          timeLimitSec: f.gameHours === initGameHours ? (user.game_time_limit_sec ?? 0) : Math.round(Number(f.gameHours || 0) * 3600),
          unlimited: f.gameUnlimited, resetDay: Number(f.gameResetDay) || 0,
          expireAt: f.gameExpire ? new Date(f.gameExpire + 'T23:59:59').toISOString() : null,
          convert: gameConvert,
        },
      } : {}),
      // The RD grant group, same rule as the game group above.
      // Switching the toggle off is the revocation entry: the
      // server clears the source and audits it (rd.grant_update).
      ...(user && !rdRO && rdDirty ? {
        rd: {
          enabled: f.rdEnabled, maxSessions: Number(f.rdMax) || 0,
          expireAt: f.rdExpire ? new Date(f.rdExpire + 'T23:59:59').toISOString() : null,
          convert: rdConvert,
        },
      } : {}),
    }
    if (f.telegramId.trim() && !/^\d{4,15}$/.test(f.telegramId.trim())) throw new Error(t('Telegram User ID 应为纯数字'))
    if (user) await put('/users/' + user.id, body)
    else await post('/users', body)
    onSaved()
  }, user ? t('已保存') : t('用户已创建'))
  const extend = (days: number) => {
    const cur = f.expire ? new Date(f.expire + 'T00:00:00') : null // local midnight, not UTC
    const base = cur && cur > new Date() ? cur : new Date()
    base.setDate(base.getDate() + days)
    set('expire', date(base.toISOString()))
  }
  return (
    <Drawer title={user ? t('编辑用户 · {name}', { name: user.username }) : t('新建用户')} onClose={onClose} footer={<>
      {user && <GlassButton size="md" danger style={{ marginRight: 'auto' }} onClick={() => onDelete(user)}>{t('删除')}</GlassButton>}
      <GlassButton size="md" onClick={onClose}>{t('取消')}</GlassButton>
      <GlassButton size="md" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !f.username} onClick={save}>{t('保存')}</GlassButton>
    </>}>
      <Section step={1} title={t('基本信息')} summary={[f.username || t('未命名'), f.status === 'disabled' ? t('已禁用') : t('启用'), f.remark].filter(Boolean).join(' · ')}>
        <div className="form-grid">
          <Field label={t('用户名')} htmlFor="u-name" full><GlassFieldInput id="u-name" value={f.username} onChange={(e) => set('username', e.target.value)} /></Field>
          <Field label={t('备注')} htmlFor="u-remark" full><GlassFieldInput id="u-remark" value={f.remark} onChange={(e) => set('remark', e.target.value)} /></Field>
        </div>
        <Field label={t('状态')}>
          <div className="seg">
            <button type="button" className={'opt' + (f.status === 'active' ? ' on' : '')} onClick={() => set('status', 'active')}>{t('启用')}</button>
            <button type="button" className={'opt' + (f.status === 'disabled' ? ' on' : '')} onClick={() => set('status', 'disabled')}>{t('禁用')}</button>
          </div>
        </Field>
      </Section>
      {(plans.length > 0 || user?.planId) && (
        <Section step={2} title={t('套餐')} summary={plans.find((p) => p.id === f.planId)?.name ?? t('无套餐')}>
          <div className="form-grid">
            <Field label={t('套餐')} htmlFor="u-plan" full hint={t('选择后自动填入套餐的流量、到期、设备数等，可再单独修改；套餐决定可用节点')}>
              <GlassSelectField id="u-plan" value={f.planId} onChange={(e) => pickPlan(e.target.value)}>
                <option value="">{t('无套餐')}</option>
                {plans.map((p) => <option key={p.id} value={p.id}>{p.name} · {planSummary(p)}</option>)}
              </GlassSelectField>
            </Field>
          </div>
          {user && <GlassButton size="sm" onClick={() => setPlanModal(true)}>{t('开通 / 续费套餐…')}</GlassButton>}
          {planModal && user && <UserPlanModal ids={[user.id]} current={user.planId} onClose={() => setPlanModal(false)} onDone={() => { setPlanModal(false); onSaved() }} />}
        </Section>
      )}
      <Section step={2 + sp} title={t('流量与限制')} summary={[Number(f.limitGB) ? f.limitGB + ' GB' : t('不限流量'), Number(f.ipLimit) ? t('{n} 个 IP', { n: f.ipLimit }) : '', Number(f.deviceLimit) ? t('{n} 台设备', { n: f.deviceLimit }) : '', Number(f.speedUp) || Number(f.speedDown) ? t('限速 ↑{up} ↓{down} Mbps', { up: Number(f.speedUp) || '∞', down: Number(f.speedDown) || '∞' }) : '', { none: '', daily: t('每日重置'), weekly: t('每周重置'), monthly: t('每月重置'), cycle: t('周期重置') }[f.resetPolicy as 'none']].filter(Boolean).join(' · ')}>
        <div className="form-grid">
          <Field label={t('流量配额 (GB)')} htmlFor="u-limit" hint={t('留空或 0 为不限')}><GlassFieldInput inputClassName="mono" id="u-limit" value={f.limitGB} onChange={(e) => set('limitGB', e.target.value)} inputMode="decimal" /></Field>
          <Field label={t('同时在线 IP 数')} htmlFor="u-ip" hint={t('0 为不限；受信任地址（设置中配置）不计入')}><GlassFieldInput inputClassName="mono" id="u-ip" value={f.ipLimit} onChange={(e) => set('ipLimit', e.target.value)} inputMode="numeric" /></Field>
          <Field label={<>{t('限速 上行 / 下行 (Mbps)')}<ProTag on={speedOK} /></>} hint={t('每个节点上该用户所有连接合计；留空跟随分组套餐，都没有则不限。Hysteria2 入站不支持')}>
            <div className="row" style={{ flexWrap: 'nowrap' }}>
              <GlassFieldInput inputClassName="mono" aria-label={t('上行 Mbps')} disabled={!speedOK} value={f.speedUp} placeholder={t('上行')} onChange={(e) => set('speedUp', e.target.value)} inputMode="numeric" />
              <GlassFieldInput inputClassName="mono" aria-label={t('下行 Mbps')} disabled={!speedOK} value={f.speedDown} placeholder={t('下行')} onChange={(e) => set('speedDown', e.target.value)} inputMode="numeric" />
            </div>
          </Field>
          <Field label={t('设备数（HWID）')} htmlFor="u-dev" hint={t('0 为不限；按 Happ、v2RayTun 等客户端拉订阅时上报的设备 ID 计数')}><GlassFieldInput inputClassName="mono" id="u-dev" value={f.deviceLimit} onChange={(e) => set('deviceLimit', e.target.value)} inputMode="numeric" /></Field>
          <Field label={t('流量重置')} htmlFor="u-reset">
            <GlassSelectField id="u-reset" value={f.resetPolicy} onChange={(e) => set('resetPolicy', e.target.value)}>
              <option value="none">{t('不重置')}</option><option value="daily">{t('每天')}</option><option value="weekly">{t('每周固定日')}</option>
              <option value="monthly">{t('每月固定日')}</option><option value="cycle">{t('按周期滚动')}</option>
            </GlassSelectField>
          </Field>
          {f.resetPolicy === 'weekly' && (
            <Field label={t('每周几')} htmlFor="u-rday">
              <GlassSelectField id="u-rday" value={f.resetDay} onChange={(e) => set('resetDay', e.target.value)}>
                {[t('周一'), t('周二'), t('周三'), t('周四'), t('周五'), t('周六'), t('周日')].map((d, i) => <option key={i} value={String(i + 1)}>{d}</option>)}
              </GlassSelectField>
            </Field>
          )}
          {(f.resetPolicy === 'monthly' || f.resetPolicy === 'cycle') && (
            <Field label={f.resetPolicy === 'monthly' ? t('每月几号') : t('周期（天）')} htmlFor="u-rday" hint={f.resetPolicy === 'monthly' ? t('29–31 在小月按月末') : undefined}>
              <GlassFieldInput inputClassName="mono" id="u-rday" value={f.resetDay} onChange={(e) => set('resetDay', e.target.value)} inputMode="numeric" />
            </Field>
          )}
        </div>
      </Section>
      <Section step={3 + sp} title={t('有效期与续订')} summary={f.expireMode === 'first' ? t('首次使用后 {n} 天', { n: f.afterDays || '?' }) : f.expire ? t('{date} 到期', { date: f.expire }) : t('永不到期')}>
        <div className="form-grid">
          <Field label={t('有效期')} full>
            <div className="seg">
              <button type="button" className={'opt' + (f.expireMode === 'date' ? ' on' : '')} onClick={() => set('expireMode', 'date')}>{t('固定到期日')}<small>{t('留空为永不到期')}</small></button>
              <button type="button" className={'opt' + (f.expireMode === 'first' ? ' on' : '')} onClick={() => set('expireMode', 'first')}>{t('首次使用后开始计时')}<small>{t('产生第一笔流量时才开始算天数')}</small></button>
            </div>
          </Field>
          {f.expireMode === 'date' ? <>
            <Field label={t('到期日期')} htmlFor="u-exp" hint={t('留空为永不到期')}><input id="u-exp" className="input mono" type="date" value={f.expire} onChange={(e) => set('expire', e.target.value)} /></Field>
            <Field label={t('快捷续期')}>
              <div className="row">{[30, 90, 365].map((d) => <button key={d} type="button" className="btn sm" onClick={() => extend(d)}>{t('+{n} 天', { n: d })}</button>)}</div>
            </Field>
          </> : (
            <Field label={t('有效天数')} htmlFor="u-after" hint={t('首次连接后生效，到期日自动写入')}><GlassFieldInput inputClassName="mono" id="u-after" inputMode="numeric" value={f.afterDays} onChange={(e) => set('afterDays', e.target.value)} placeholder="30" /></Field>
          )}
          <Field label={t('到期自动续订（天）')} htmlFor="u-renew" hint={t('到期时自动顺延这么多天并清零流量；留空不续订')}>
            <GlassFieldInput inputClassName="mono" id="u-renew" value={f.renewDays} onChange={(e) => set('renewDays', e.target.value)} inputMode="numeric" placeholder={t('例如 30')} />
          </Field>
          <Field label={t('最多续订次数')} htmlFor="u-rmax" hint={user?.renewDays ? t('已续订 {n} 次；留空不限', { n: user.renewCount }) : t('留空不限')}>
            <GlassFieldInput inputClassName="mono" id="u-rmax" value={f.renewMax} disabled={!f.renewDays} onChange={(e) => set('renewMax', e.target.value)} inputMode="numeric" />
          </Field>
        </div>
      </Section>
      {user && (
        <Section step={4 + sp} title={t('中转额度')} summary={[
          fwdPlanManaged ? t('套餐 · {name}', { name: plans.find((p) => p.id === user.planId)?.name ?? user.planId }) : user.fwdSource === 'grant' ? t('管理员直授') : (user.fwdMax ?? 0) > 0 ? t('来源未知') : t('未开通'),
          Number(f.fwdMax) ? t('{n} 条', { n: Number(f.fwdMax) }) : '',
          user.fwdExpireAt ? t('中转 {date} 到期', { date: date(user.fwdExpireAt) }) : '',
        ].filter(Boolean).join(' · ')}>
          <div className="row" style={{ justifyContent: 'space-between' }}>
            <span className="small mute">
              {t('本周期已用计费流量')} <b className="mono">{bytes(user.fwdUsed ?? 0)}</b>
              {user.fwdTraffic ? <> / <span className="mono">{bytes(user.fwdTraffic)}</span></> : t('（不限）')}
              {user.fwdCapped && <span style={{ color: 'var(--bad)' }}> · {t('已触顶停发')}</span>}
              {' · '}<FwdRuleCount userId={user.id} />
            </span>
            {fwdPlanManaged && !fwdConvert && (
              <GlassButton size="sm" onClick={async () => {
                if (await confirm(t('转为直授后，这份中转额度与套餐脱钩、按下方的填值执行；之后套餐续费或重新开通会整组覆盖它，并留下审计记录。'), { ok: t('转为直授') })) setFwdConvert(true)
              }}>{t('转为直授')}</GlassButton>
            )}
            {fwdConvert && <span className="tag info-tag">{t('已转为直授，保存后生效')}</span>}
          </div>
          {fwdRO && <div className="hint">{t('这份额度由套餐管理，此处只读；要单独调整，先转为直授。')}</div>}
          {!fwdPlanManaged && (user.fwdMax ?? 0) > 0 && !user.fwdSource && <div className="hint">{t('来源未知（早期数据），保存后即认领为直授。')}</div>}
          <div className="form-grid">
            <Field label={t('最多条数')} htmlFor="u-fwd-max" hint={t('0 为不开放（收回额度）')}><GlassFieldInput inputClassName="mono" id="u-fwd-max" inputMode="numeric" disabled={fwdRO || !addonsOK} value={f.fwdMax} onChange={(e) => set('fwdMax', e.target.value)} placeholder="0" /></Field>
            <Field label={t('每周期转发流量 (GB)')} htmlFor="u-fwd-gb" hint={t('计费流量：原始字节 × 节点倍率 × 转发倍率；留空为不限')}><GlassFieldInput inputClassName="mono" id="u-fwd-gb" inputMode="decimal" disabled={fwdRO || !addonsOK} value={f.fwdGB} onChange={(e) => set('fwdGB', e.target.value)} /></Field>
            <Field label={t('入口端口范围')} hint={t('留空为 10000–60000')}>
              <div className="row" style={{ flexWrap: 'nowrap' }}>
                <GlassFieldInput inputClassName="mono" inputMode="numeric" aria-label={t('起始端口')} disabled={fwdRO || !addonsOK} placeholder="10000" value={f.fwdPortLo} onChange={(e) => set('fwdPortLo', e.target.value)} />
                <span className="mute">–</span>
                <GlassFieldInput inputClassName="mono" inputMode="numeric" aria-label={t('结束端口')} disabled={fwdRO || !addonsOK} placeholder="60000" value={f.fwdPortHi} onChange={(e) => set('fwdPortHi', e.target.value)} />
              </div>
            </Field>
            <Field label={t('转发倍率')} htmlFor="u-fwd-rate" hint={t('在节点倍率之上再乘；留空为 1')}><GlassFieldInput inputClassName="mono" id="u-fwd-rate" inputMode="decimal" disabled={fwdRO || !addonsOK} placeholder="1" value={f.fwdRate} onChange={(e) => set('fwdRate', e.target.value)} /></Field>
            <Field label={t('每条限速 (Mbps)')} htmlFor="u-fwd-speed" hint={t('上下行各自限速；留空为不限。直授建议设置：计量有 10–30 秒延迟，限速能把超量压住')}><GlassFieldInput inputClassName="mono" id="u-fwd-speed" inputMode="numeric" disabled={fwdRO || !addonsOK} value={f.fwdSpeed} onChange={(e) => set('fwdSpeed', e.target.value)} /></Field>
            <Field label={t('中转重置日')} htmlFor="u-fwd-reset">
              <GlassSelectField id="u-fwd-reset" disabled={fwdRO || !addonsOK} value={f.fwdResetDay} onChange={(e) => set('fwdResetDay', e.target.value)}>
                <option value="0">{t('跟随账号周期')}</option>
                {Array.from({ length: 28 }, (_, i) => <option key={i + 1} value={String(i + 1)}>{t('每月 {n} 日（独立）', { n: i + 1 })}</option>)}
              </GlassSelectField>
            </Field>
            <Field label={t('中转到期')} htmlFor="u-fwd-exp" hint={t('留空为跟随账号到期；设置后与账号到期取先到者，只停中转不停账号')}><input id="u-fwd-exp" className="input mono" type="date" disabled={fwdRO || !addonsOK} value={f.fwdExpire} onChange={(e) => set('fwdExpire', e.target.value)} /></Field>
          </div>
        </Section>
      )}
      {user && (
        <Section step={5 + sp} title={t('游戏加速')} summary={[
          gamePlanManaged ? t('套餐 · {name}', { name: plans.find((p) => p.id === user.planId)?.name ?? user.planId }) : user.game_source === 'grant' ? t('管理员直授') : user.game_billing_mode ? t('来源未知') : t('未开通'),
          user.game_billing_mode === 'traffic' ? t('流量 {used} / {total}', { used: bytes(user.game_used ?? 0), total: user.game_unlimited ? t('不限量') : bytes(user.game_traffic ?? 0) }) : '',
          user.game_billing_mode === 'time' ? t('时长 {used} / {total}', { used: gameDuration(user.game_time_used_sec), total: user.game_unlimited ? t('不限量') : gameDuration(user.game_time_limit_sec) }) : '',
          user.game_expire_at ? t('游戏 {date} 到期', { date: date(user.game_expire_at) }) : '',
        ].filter(Boolean).join(' · ')}>
          <div className="row" style={{ justifyContent: 'space-between' }}>
            <span className="small mute">
              {user.game_billing_mode === 'traffic' && <>{t('本周期已用游戏流量')} <b className="mono">{bytes(user.game_used ?? 0)}</b>{user.game_capped && <span style={{ color: 'var(--bad)' }}> · {t('已触顶停发')}</span>}</>}
              {user.game_billing_mode === 'time' && <>{t('本周期已用游戏时长')} <b className="mono">{gameDuration(user.game_time_used_sec)}</b>{user.game_exhausted_at && <span style={{ color: 'var(--bad)' }}> · {t('已耗尽')}</span>}</>}
              {!user.game_billing_mode && t('尚未开通游戏加速')}
            </span>
            <span className="row" style={{ gap: 6 }}>
              {gamePlanManaged && !gameConvert && (
                <GlassButton size="sm" onClick={async () => {
                  if (await confirm(t('转为直授后，这份游戏权益与套餐脱钩、按下方的填值执行；之后套餐续费或重新开通会整组覆盖它，并留下审计记录。'), { ok: t('转为直授') })) setGameConvert(true)
                }}>{t('转为直授')}</GlassButton>
              )}
              {gameConvert && <span className="tag info-tag">{t('已转为直授，保存后生效')}</span>}
              {!!user.game_billing_mode && <>
                <GlassButton size="sm" disabled={busy} onClick={async () => {
                  if (await confirm(t('清零该用户的游戏用量（流量与时长计数、触顶与耗尽标记）？下一轮下发即恢复游戏服务。'), { ok: t('清零用量') }))
                    run(async () => { await post(`/users/${user.id}/reset-game-usage`); onSaved() }, t('游戏用量已清零'))
                }}>{t('清零用量')}</GlassButton>
                <GlassButton size="sm" disabled={busy} onClick={async () => {
                  if (await confirm(t('重置游戏令牌？用户已下载的游戏配置立即失效，需要在用户中心重新获取；普通订阅不受影响。'), { danger: true, ok: t('重置令牌') }))
                    run(async () => { await post(`/users/${user.id}/reset-game-token`); onSaved() }, t('游戏令牌已重置'))
                }}>{t('重置游戏令牌')}</GlassButton>
              </>}
            </span>
          </div>
          {gameRO && <div className="hint">{t('这份权益由套餐管理，此处只读；要单独调整，先转为直授。')}</div>}
          {!gamePlanManaged && !!user.game_billing_mode && !user.game_source && <div className="hint">{t('来源未知（早期数据），保存后即认领为直授。')}</div>}
          <GameEntitlementFields prefix="u" disabled={gameRO}
            f={{ mode: f.gameMode, devices: f.gameDevices, trafficGB: f.gameGB, timeHours: f.gameHours, unlimited: f.gameUnlimited, services: f.gameServices }}
            set={setGame} />
          <div className="form-grid">
            <Field label={t('游戏重置日')} htmlFor="u-game-reset">
              <GlassSelectField id="u-game-reset" disabled={gameRO} value={f.gameResetDay} onChange={(e) => set('gameResetDay', e.target.value)}>
                <option value="0">{t('跟随账号周期')}</option>
                {Array.from({ length: 28 }, (_, i) => <option key={i + 1} value={String(i + 1)}>{t('每月 {n} 日（独立）', { n: i + 1 })}</option>)}
              </GlassSelectField>
            </Field>
            <Field label={t('游戏到期')} htmlFor="u-game-exp" hint={t('留空为跟随账号到期；设置后与账号到期取先到者，只停游戏不停账号')}><input id="u-game-exp" className="input mono" type="date" disabled={gameRO} value={f.gameExpire} onChange={(e) => set('gameExpire', e.target.value)} /></Field>
          </div>
          {!!user.game_billing_mode && <GameUsageDetails userId={user.id} />}
        </Section>
      )}
      {user && (
        <Section step={6 + sp} title={t('远程桌面')} summary={[
          rdPlanManaged ? t('套餐 · {name}', { name: plans.find((p) => p.id === user.planId)?.name ?? user.planId }) : user.rd_source === 'grant' ? t('管理员直授') : user.rd_enabled ? t('来源未知') : t('未开通'),
          user.rd_enabled ? t('并发上限 {n} 路', { n: user.rd_max_sessions || 2 }) : '',
          user.rd_expire_at ? t('远程桌面 {date} 到期', { date: date(user.rd_expire_at) }) : '',
        ].filter(Boolean).join(' · ')}>
          <div className="row" style={{ justifyContent: 'space-between' }}>
            <span className="small mute">
              {user.rd_enabled ? t('已开通远程桌面') : t('尚未开通远程桌面')}
            </span>
            <span className="row" style={{ gap: 6 }}>
              {rdPlanManaged && !rdConvert && (
                <GlassButton size="sm" onClick={async () => {
                  if (await confirm(t('转为直授后，这份远程桌面权益与套餐脱钩、按下方的填值执行；之后套餐续费或重新开通会整组覆盖它，并留下审计记录。'), { ok: t('转为直授') })) setRdConvert(true)
                }}>{t('转为直授')}</GlassButton>
              )}
              {rdConvert && <span className="tag info-tag">{t('已转为直授，保存后生效')}</span>}
            </span>
          </div>
          {rdRO && <div className="hint">{t('这份权益由套餐管理，此处只读；要单独调整，先转为直授。')}</div>}
          {!rdPlanManaged && !!user.rd_enabled && !user.rd_source && <div className="hint">{t('来源未知（早期数据），保存后即认领为直授。')}</div>}
          <div className="form-grid">
            <div className="toggle"><span>{t('允许远程桌面')}</span><Switch label={t('允许远程桌面')} on={f.rdEnabled} disabled={rdRO} onChange={(v) => set('rdEnabled', v)} /></div>
            <Field label={t('并发会话上限（路）')} htmlFor="u-rd-max" hint={t('该用户同时进行的主控 + 被控会话总数；留空为默认 2 路')}>
              <GlassFieldInput inputClassName="mono" id="u-rd-max" inputMode="numeric" disabled={rdRO} placeholder="2" value={f.rdMax} onChange={(e) => set('rdMax', e.target.value)} />
            </Field>
            <Field label={t('远程桌面到期')} htmlFor="u-rd-exp" hint={t('留空为跟随账号到期；设置后与账号到期取先到者，只停远程桌面不停账号')}><input id="u-rd-exp" className="input mono" type="date" disabled={rdRO} value={f.rdExpire} onChange={(e) => set('rdExpire', e.target.value)} /></Field>
          </div>
          <div className="hint">{t('关闭「允许远程桌面」并保存即撤销这份直授，来源随之清空并记入审计；套餐重新开通会整组覆盖直授，同样留痕。')}</div>
        </Section>
      )}
      <Section step={7 + sp} title={t('节点授权')}>
        <Access groups={groups} nodeIds={f.nodeIds} groupIds={f.groupIds} inboundIds={f.inboundIds}
          onChange={(k, v) => set(k, v)} />
      </Section>
      <Section step={8 + sp} title={t('Telegram 与邮箱')} defaultOpen={!!user?.telegramId || !!user?.email}
        summary={[f.telegramId ? t('已绑定 {id}', { id: f.telegramId }) : t('未绑定'), f.email].filter(Boolean).join(' · ')}>
          <Field label="Telegram User ID" htmlFor="u-tg" full hint={user?.telegramId ? t('已绑定 · 清空即解绑；用户可在机器人中查询流量、到期并接收提醒') : t('纯数字，用户在机器人里发 /whoami 可查看；也可让用户发「/bind 订阅链接」自行绑定')}>
            <GlassFieldInput inputClassName="mono" id="u-tg" inputMode="numeric" value={f.telegramId} onChange={(e) => set('telegramId', e.target.value.replace(/[^\d]/g, ''))} placeholder={t('例如 123456789')} />
          </Field>
          <Field label={t('邮箱')} htmlFor="u-mail" full hint={t('配置邮件发送通道后，提醒和订单开通通知也会发到这个邮箱；留空表示不发邮件')}>
            <GlassFieldInput inputClassName="mono" id="u-mail" type="email" autoComplete="off" value={f.email} onChange={(e) => set('email', e.target.value)} placeholder="user@example.com" />
          </Field>
          {user && <Field label={t('登录密码')} htmlFor="u-loginpw" full hint={t('只用于登录用户中心和面板，与下面的订阅密码是两个不同的密码；留空不改，设置或清除后该用户所有登录都会失效')}>
            <GlassFieldInput id="u-loginpw" type="password" autoComplete="new-password" value={f.loginPw} disabled={f.clearLoginPw} onChange={(e) => set('loginPw', e.target.value)} placeholder={user.hasLoginPassword ? t('已设置 · 输入新密码可重置') : t('未设置 · 输入可代为设置')} />
            {user.hasLoginPassword && <label className="row small" style={{ marginTop: 6 }}><input type="checkbox" checked={f.clearLoginPw} onChange={(e) => set('clearLoginPw', e.target.checked)} />{t('清除登录密码')}</label>}
          </Field>}
          <Field label={t('VPN 凭据（IKEv2 / L2TP）')} htmlFor="u-vpnname" full hint={t('传统 VPN 协议专用，与登录密码、订阅密码相互独立；密码留空不改。用户名与密码都齐备的用户才会被下发到 VPN 入站')}>
            <div style={{ display: 'grid', gap: 6 }}>
              <GlassFieldInput inputClassName="mono" id="u-vpnname" autoComplete="off" value={f.vpnName} disabled={f.clearVpn} onChange={(e) => set('vpnName', e.target.value)} placeholder={t('VPN 用户名')} />
              <GlassFieldInput id="u-vpnpw" type="password" autoComplete="new-password" value={f.vpnPw} disabled={f.clearVpn} onChange={(e) => set('vpnPw', e.target.value)} placeholder={user?.vpnUsername ? t('VPN 密码已设置 · 输入新密码可重置') : t('设置 VPN 密码')} />
            </div>
            {user?.vpnUsername && <label className="row small" style={{ marginTop: 6 }}><input type="checkbox" checked={f.clearVpn} onChange={(e) => set('clearVpn', e.target.checked)} />{t('清除 VPN 凭据')}</label>}
          </Field>
          {user && <Field label={t('OpenVPN 认证模式覆盖')} htmlFor="u-ovpnmode" full hint={t('仅对 OpenVPN 入站生效，覆盖入站的认证模式：跟随入站为默认；改为「证书 + 密码」后该用户必须用上面的 VPN 密码连接（未设置 VPN 密码则连不上）；改为「仅证书」后该用户在证书 + 密码入站上免密连接。入站开启 TOTP 时，「仅证书」覆盖不绕过 TOTP，该用户仍须按证书 + 密码 + 动态码连接')}>
            <GlassSelectField id="u-ovpnmode" value={f.ovpnMode} onChange={(e) => set('ovpnMode', e.target.value)}>
              <option value="">{t('跟随入站')}</option>
              <option value="certonly">{t('仅证书（免密）')}</option>
              <option value="certpass">{t('证书 + 密码')}</option>
            </GlassSelectField>
          </Field>}
      </Section>
      {user && <UserLinks userId={user.id} />}
      {user && <OVPNCertSection key={'ovpn-' + user.id} userId={user.id} />}
      {user && <WGKeySection key={'wg-' + user.id} userId={user.id} />}
      {user && <WGClientNetSection key={'wgnet-' + user.id} userId={user.id} />}
      {user && <OVPNClientNetSection key={'ovpnnet-' + user.id} userId={user.id} />}
      {user && <NodeQuotas userId={user.id} planName={plans.find((p) => p.id === user.planId)?.name} />}
      {user && <Devices userId={user.id} limit={user.deviceLimit} />}
      {user && <SubCheck userId={user.id} />}
      {user && <div className="field"><TrafficChart query={'user=' + user.id} title={t('流量统计')} /></div>}
      {user && <UserTrafficSources key={user.id} userId={user.id} />}
      {user && (
        <div className="kv">
          <dt>UUID</dt><dd className="mono">{user.uuid}</dd>
          <dt>{t('订阅密码')}</dt><dd className="mono">{user.password}</dd>
          <dt>{t('登录密码')}</dt><dd>{user.hasLoginPassword ? t('已设置') : t('未设置')}</dd>
          <dt>{t('登录方式')}</dt><dd>{[
            user.email ? t('邮箱') : '',
            user.hasLoginPassword ? t('密码') : '',
            user.telegramId ? 'Telegram' : '',
            user.hasGithub ? `GitHub${user.githubLogin ? `（${user.githubLogin}）` : ''}` : '',
            user.passkeyCount ? `${t('通行密钥')}（${user.passkeyCount}）` : '',
            user.ssoCount ? `SSO（${user.ssoCount}）` : '',
          ].filter(Boolean).join(' · ') || t('无')}</dd>
          {(user.extraTraffic ?? 0) > 0 && <><dt>{t('流量包')}</dt><dd className="mono">+{bytes(user.extraTraffic!)} <span className="mute small">{t('（本周期有效，已计入流量配额）')}</span></dd></>}
          <dt>{t('已用')}</dt><dd className="mono">↑ {bytes(user.usedUp)} · ↓ {bytes(user.usedDown)} <TrafficEdit user={user} onSaved={onSaved} /></dd>
          <dt>{t('在线 IP')}</dt>
          <dd className="small">
            <UserOnlineDetails key={user.id} user={user} />
          </dd>
          <dt>{t('最近拉取订阅')}</dt><dd className="small">{user.lastSubAt ? `${datetime(user.lastSubAt)} · ${user.lastSubUa || '—'}` : '—'}</dd>
        </div>
      )}
    </Drawer>
  )
}

// FwdRuleCount shows how many self-service forward rules the user has
// built against their quota (the rules themselves live on the Forwards
// page, filterable by owner).
export function FwdRuleCount({ userId }: { userId: string }) {
  const data = useLoad((signal) => get<unknown[]>(`/forwards?user=${userId}`, signal), [userId])
  if (!data.data) return null
  return <>{t('已建 {n} 条', { n: data.data.length })}</>
}

// UserLinks lists one share link per node with copy and QR code.
export function UserLinks({ userId }: { userId: string }) {
  const data = useLoad((signal) => get<{ links: { name: string; uri: string }[] | null }>(`/users/${userId}/links`, signal), [userId])
  const [qr, setQr] = useState<string | null>(null)
  const links = data.data?.links ?? []
  return (
    <details className="more">
      <summary>{t('节点链接与二维码（{n}）', { n: links.length })}</summary>
      <div style={{ display: 'grid', gap: 6, marginTop: 8 }}>
        {links.length === 0 && <div className="sub">{t('没有可用节点（见下方「订阅诊断」）')}</div>}
        {links.map((l) => (
          <div key={l.uri} className="row" style={{ flexWrap: 'nowrap' }}>
            <span className="small" style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={l.name}>{l.name}</span>
            <Copy text={l.uri} />
            <GlassButton size="sm" onClick={() => setQr(qr === l.uri ? null : l.uri)}>{t('二维码')}</GlassButton>
          </div>
        ))}
        {qr && <div style={{ justifySelf: 'center' }}><QR text={qr} size={200} /></div>}
      </div>
    </details>
  )
}

type OVPNClientNetRow = { inboundId: string; inboundTag: string; nodeId: string; staticIp?: string; subnets: string[]; pushRoutes: string[]; pushDns: string[] }

// OVPNClientNetSection edits the per-user, per-inbound group
// networking config: subnets the user's client announces into the
// tunnel (iroute) and extra push options (routes / DNS). The panel
// validates CIDRs and rejects overlaps with the pool and other
// users' announced subnets.
export function OVPNClientNetSection({ userId }: { userId: string }) {
  const data = useLoad((signal) => get<{ ovpnClientNet: OVPNClientNetRow[] }>(`/users/${userId}/ovpn-client-net`, signal), [userId])
  const inbounds = useLoad((signal) => get<{ id: string; tag: string }[]>('/inbounds?core=openvpn', signal))
  const [inboundId, setInboundId] = useState('')
  const [subnets, setSubnets] = useState('')
  const [routes, setRoutes] = useState('')
  const [dns, setDns] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [saved, setSaved] = useState(false)
  const rows = data.data?.ovpnClientNet ?? []
  const split = (v: string) => v.split(',').map((x) => x.trim()).filter(Boolean)
  const pick = (id: string) => {
    setInboundId(id); setSaved(false)
    const r = rows.find((x) => x.inboundId === id)
    setSubnets((r?.subnets ?? []).join(','))
    setRoutes((r?.pushRoutes ?? []).join(','))
    setDns((r?.pushDns ?? []).join(','))
  }
  const save = async () => {
    setBusy(true); setErr(''); setSaved(false)
    try {
      await put(`/users/${userId}/ovpn-client-net`, { inboundId, subnets: split(subnets), pushRoutes: split(routes), pushDns: split(dns) })
      setSaved(true); data.reload()
    } catch (e) { setErr(e instanceof Error ? e.message : String(e)) } finally { setBusy(false) }
  }
  return (
    <details className="more" open={rows.length > 0}>
      <summary>{t('OpenVPN 组网（子网宣告 / 用户级推送）')}</summary>
      <div style={{ display: 'grid', gap: 6, marginTop: 8 }}>
        <div className="hint">{t('子网宣告：该用户客户端背后的局域网段（如家里 192.168.1.0/24），经隧道可被其他客户端访问（需入站开启客户端互访）；不能与地址池或其他用户的宣告重叠。推送路由 / DNS 只对该用户生效。逗号分隔，清空保存即删除。')}</div>
        <GlassSelectField value={inboundId} onChange={(e) => pick(e.target.value)}>
          <option value="">{t('选择 OpenVPN 入站')}</option>
          {(inbounds.data ?? []).map((i) => <option key={i.id} value={i.id}>{i.tag}</option>)}
        </GlassSelectField>
        <GlassFieldInput inputClassName="mono" value={subnets} onChange={(e) => setSubnets(e.target.value)} placeholder={t('宣告子网，如 192.168.1.0/24')} disabled={!inboundId} />
        <GlassFieldInput inputClassName="mono" value={routes} onChange={(e) => setRoutes(e.target.value)} placeholder={t('推送路由 CIDR，如 10.20.0.0/16')} disabled={!inboundId} />
        <GlassFieldInput inputClassName="mono" value={dns} onChange={(e) => setDns(e.target.value)} placeholder={t('推送 DNS，如 192.168.1.1')} disabled={!inboundId} />
        <div className="row">
          <GlassButton size="sm" material="tinted" disabled={busy || !inboundId} onClick={save}>{t('保存组网配置')}</GlassButton>
          {saved && <span className="sub">{t('已保存')}</span>}
        </div>
        {err && <div className="sub" style={{ color: 'var(--danger, #c0392b)' }}>{err}</div>}
      </div>
    </details>
  )
}

type OVPNDeviceRow = {
  id: string; serial: string; issuedAt: string; expiresAt: string
  revokedAt?: string | null; deviceId?: string; deviceName?: string
  status: 'active' | 'revoked' | 'expired'
}

// OVPNCertSection lists the user's OpenVPN devices (batch 2): one
// row per device certificate from GET /users/:id/ovpn-cert's
// ovpnCerts, with per-device reissue / revoke (by certId, so only
// that device is touched) and rename (display name only). Adding a
// device and issuing the default device stay on the same endpoint.
export function OVPNCertSection({ userId }: { userId: string }) {
  const data = useLoad((signal) => get<{ ovpnCerts?: OVPNDeviceRow[] }>(`/users/${userId}/ovpn-cert`, signal), [userId])
  const rows = data.data?.ovpnCerts ?? []
  // One row per device: the endpoint returns every certificate row,
  // so keep the newest row of each device.
  const devices: OVPNDeviceRow[] = []
  const seenDevice = new Set<string>()
  for (const r of rows) {
    const k = r.deviceId ?? ''
    if (seenDevice.has(k)) continue
    seenDevice.add(k)
    devices.push(r)
  }
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [newName, setNewName] = useState('')
  const [editKey, setEditKey] = useState<string | null>(null)
  const [editName, setEditName] = useState('')
  const act = async (fn: () => Promise<unknown>) => {
    setBusy(true); setErr('')
    try { await fn(); data.reload() } catch (e) { setErr(e instanceof Error ? e.message : String(e)) } finally { setBusy(false) }
  }
  const label = (r: OVPNDeviceRow) => r.deviceName || (r.deviceId ? t('未命名设备') : t('默认设备'))
  const statusText = (r: OVPNDeviceRow) => r.status === 'active' ? t('有效') : r.status === 'revoked' ? t('已吊销') : t('已过期')
  return (
    <details className="more" open={devices.length > 0}>
      <summary>{t('OpenVPN 设备（{n}）', { n: devices.length })}</summary>
      <div style={{ display: 'grid', gap: 6, marginTop: 8 }}>
        {devices.length === 0 && <>
          <div className="sub">{t('尚未签发。签发后用户可在用户中心下载 .ovpn 配置；签发需要先设置 VPN 用户名。')}</div>
          <div className="row"><GlassButton size="sm" material="tinted" disabled={busy} onClick={() => act(() => post(`/users/${userId}/ovpn-cert`, {}))}>{t('签发证书')}</GlassButton></div>
        </>}
        {devices.map((r) => (
          <div key={r.deviceId ?? ''} className="row" style={{ flexWrap: 'nowrap', alignItems: 'flex-start' }}>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div className="small" style={{ fontWeight: 500 }}>{label(r)}{r.deviceId && <span className="mute mono"> · ~{r.deviceId}</span>}</div>
              <div className="hint">{statusText(r)} · {t('序列号')} <span className="mono">{r.serial.slice(0, 12)}…</span> · {t('到期')} {r.expiresAt ? date(r.expiresAt) : ''}</div>
            </div>
            {editKey === (r.deviceId ?? '') ? <>
              <GlassFieldInput value={editName} onChange={(e) => setEditName(e.target.value)} placeholder={t('设备名')} style={{ width: 130 }} onKeyDown={(e) => { if (e.key === 'Enter') { const name = editName; setEditKey(null); act(() => put(`/users/${userId}/ovpn-cert/device-name`, { deviceId: r.deviceId ?? '', deviceName: name })) } if (e.key === 'Escape') setEditKey(null) }} />
              <GlassButton size="sm" material="tinted" disabled={busy} onClick={() => { const name = editName; setEditKey(null); act(() => put(`/users/${userId}/ovpn-cert/device-name`, { deviceId: r.deviceId ?? '', deviceName: name })) }}>{t('保存')}</GlassButton>
              <GlassButton size="sm" disabled={busy} onClick={() => setEditKey(null)}>{t('取消')}</GlassButton>
            </> : (
              <GlassButton size="sm" disabled={busy} onClick={() => { setEditKey(r.deviceId ?? ''); setEditName(r.deviceName ?? '') }}>{t('改名')}</GlassButton>
            )}
            {r.status === 'active' && <>
              <GlassButton size="sm" disabled={busy} onClick={() => act(() => post(`/users/${userId}/ovpn-cert/reissue`, { certId: r.id }))}>{t('重签')}</GlassButton>
              <GlassButton size="sm" danger disabled={busy} onClick={() => act(() => del(`/users/${userId}/ovpn-cert`, { certId: r.id }))}>{t('吊销')}</GlassButton>
            </>}
          </div>
        ))}
        {devices.length > 0 && <div className="row">
          <GlassFieldInput value={newName} onChange={(e) => setNewName(e.target.value)} placeholder={t('新设备名，如 我的 iPhone')} />
          <GlassButton size="sm" material="tinted" disabled={busy} onClick={() => act(async () => { await post(`/users/${userId}/ovpn-cert`, { deviceName: newName }); setNewName('') })}>{t('新增设备')}</GlassButton>
        </div>}
        {err && <div className="sub" style={{ color: 'var(--danger, #c0392b)' }}>{err}</div>}
      </div>
    </details>
  )
}

type WGKeyRow = {
  deviceId?: string; deviceName?: string
  pubKey: string; fingerprint: string
  // keySource: 'panel' (panel-generated, .conf downloadable) or
  // 'client' (self-built client, private key never left the device).
  keySource?: string
  issuedAt: string; revokedAt?: string | null
  status: 'active' | 'revoked'
}

// WGKeySection lists the user's WireGuard devices (batch 1): one
// row per device key from GET /users/:id/wg-key's wgKeys, with
// per-device reissue / revoke / rename (the rename is shared with
// the device's OpenVPN side), per-inbound .conf downloads and
// one-time links. Devices and the device cap are shared with
// OpenVPN — a device holding both credentials counts once.
export function WGKeySection({ userId }: { userId: string }) {
  const data = useLoad((signal) => get<{ wgKeys?: WGKeyRow[] }>(`/users/${userId}/wg-key`, signal), [userId])
  const wgInbounds = useLoad((signal) => get<Inbound[]>(`/inbounds?core=wireguard`, signal), [])
  const rows = data.data?.wgKeys ?? []
  const ins = wgInbounds.data ?? []
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [newName, setNewName] = useState('')
  const [editKey, setEditKey] = useState<string | null>(null)
  const [editName, setEditName] = useState('')
  const [link, setLink] = useState('')
  const [regCode, setRegCode] = useState('')
  const act = async (fn: () => Promise<unknown>) => {
    setBusy(true); setErr('')
    try { await fn(); data.reload() } catch (e) { setErr(e instanceof Error ? e.message : String(e)) } finally { setBusy(false) }
  }
  const label = (r: WGKeyRow) => r.deviceName || (r.deviceId ? t('未命名设备') : t('默认设备'))
  const statusText = (r: WGKeyRow) => r.status === 'active' ? t('有效') : t('已吊销')
  return (
    <details className="more" open={rows.length > 0}>
      <summary>{t('WireGuard 设备（{n}）', { n: rows.length })}</summary>
      <div style={{ display: 'grid', gap: 6, marginTop: 8 }}>
        {rows.length === 0 && <>
          <div className="sub">{t('尚未签发。签发后用户可在用户中心下载 .conf 配置；WireGuard 不需要 VPN 用户名。')}</div>
          <div className="row"><GlassButton size="sm" material="tinted" disabled={busy} onClick={() => act(() => post(`/users/${userId}/wg-key`, {}))}>{t('签发密钥')}</GlassButton></div>
        </>}
        {rows.map((r) => (
          <div key={r.deviceId ?? ''} className="row" style={{ flexWrap: 'wrap', alignItems: 'flex-start' }}>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div className="small" style={{ fontWeight: 500 }}>{label(r)}{r.deviceId && <span className="mute mono"> · ~{r.deviceId}</span>}{r.keySource === 'client' && <span className="tag" style={{ marginLeft: 6 }}>{t('自研客户端')}</span>}</div>
              <div className="hint">{statusText(r)} · {t('指纹')} <span className="mono">{r.fingerprint.slice(0, 16)}…</span> · {t('签发')} {r.issuedAt ? date(r.issuedAt) : ''}</div>
              {r.keySource === 'client' && <div className="hint">{t('自研客户端设备：私钥在设备本地，无 .conf 可下载；换密钥由客户端重新登记完成，面板只可改名 / 吊销')}</div>}
              {r.status === 'active' && r.keySource !== 'client' && ins.length > 0 && (
                <div className="hint" style={{ display: 'flex', gap: 10, flexWrap: 'wrap' }}>
                  {ins.map((i) => (
                    <span key={i.id}>
                      <button type="button" className="link" disabled={busy} onClick={() => act(() => download(`/wireguard/peers/download?userId=${userId}&inboundId=${i.id}&deviceId=${r.deviceId ?? ''}`, i.tag.replace(/[^a-zA-Z0-9-_]/g, '-') + '.conf'))}>{t('下载 .conf（{tag}）', { tag: i.tag })}</button>
                      <button type="button" className="link" style={{ marginLeft: 8 }} disabled={busy} onClick={() => act(async () => {
                        const out = await post<{ url: string }>('/wireguard/peers/token-link', { userId, inboundId: i.id, deviceId: r.deviceId ?? '' })
                        setLink(out.url)
                      })}>{t('一次性链接')}</button>
                    </span>
                  ))}
                </div>
              )}
            </div>
            {editKey === (r.deviceId ?? '') ? <>
              <GlassFieldInput value={editName} onChange={(e) => setEditName(e.target.value)} placeholder={t('设备名')} style={{ width: 130 }} onKeyDown={(e) => { if (e.key === 'Enter') { const name = editName; setEditKey(null); act(() => put(`/users/${userId}/wg-key/device-name`, { deviceId: r.deviceId ?? '', deviceName: name })) } if (e.key === 'Escape') setEditKey(null) }} />
              <GlassButton size="sm" material="tinted" disabled={busy} onClick={() => { const name = editName; setEditKey(null); act(() => put(`/users/${userId}/wg-key/device-name`, { deviceId: r.deviceId ?? '', deviceName: name })) }}>{t('保存')}</GlassButton>
              <GlassButton size="sm" disabled={busy} onClick={() => setEditKey(null)}>{t('取消')}</GlassButton>
            </> : (
              <GlassButton size="sm" disabled={busy} onClick={() => { setEditKey(r.deviceId ?? ''); setEditName(r.deviceName ?? '') }}>{t('改名')}</GlassButton>
            )}
            {r.status === 'active' && r.keySource !== 'client' && <>
              <GlassButton size="sm" disabled={busy} onClick={() => act(() => post(`/users/${userId}/wg-key/reissue`, { deviceId: r.deviceId ?? '' }))}>{t('重签')}</GlassButton>
              <GlassButton size="sm" danger disabled={busy} onClick={() => act(() => del(`/users/${userId}/wg-key`, { deviceId: r.deviceId ?? '' }))}>{t('吊销')}</GlassButton>
            </>}
            {r.status === 'active' && r.keySource === 'client' && <>
              <GlassButton size="sm" danger disabled={busy} onClick={() => act(() => del(`/users/${userId}/wg-key`, { deviceId: r.deviceId ?? '' }))}>{t('吊销')}</GlassButton>
            </>}
            {r.status === 'revoked' && r.keySource !== 'client' && <>
              <GlassButton size="sm" disabled={busy} onClick={() => act(() => post(`/users/${userId}/wg-key/reissue`, { deviceId: r.deviceId ?? '' }))}>{t('重新签发')}</GlassButton>
            </>}
          </div>
        ))}
        {link && <div className="sub" style={{ wordBreak: 'break-all' }}>{t('一次性链接（5 分钟内有效、只能下载一次）：')}<span className="mono">{link}</span> <Copy text={link} /></div>}
        <div className="row">
          <GlassButton size="sm" disabled={busy} onClick={() => act(async () => { const out = await post<{ code: string }>(`/users/${userId}/wg-key/register-code`, {}); setRegCode(out.code) })}>{t('生成自研客户端登记码')}</GlassButton>
          {regCode && <span className="sub mono" style={{ letterSpacing: 1 }}>{regCode}</span>}
        </div>
        {regCode && <div className="sub">{t('登记码 10 分钟内有效、只能用一次，生成新码会作废旧码；让用户在自研客户端里填面板地址与此码完成登记。登记的设备私钥只在设备本地，面板只登记公钥')}</div>}
        {rows.length > 0 && <div className="row">
          <GlassFieldInput value={newName} onChange={(e) => setNewName(e.target.value)} placeholder={t('新设备名，如 我的 iPhone')} />
          <GlassButton size="sm" material="tinted" disabled={busy} onClick={() => act(async () => { await post(`/users/${userId}/wg-key`, { deviceName: newName }); setNewName('') })}>{t('新增设备')}</GlassButton>
        </div>}
        {err && <div className="sub" style={{ color: 'var(--danger, #c0392b)' }}>{err}</div>}
      </div>
    </details>
  )
}

type WGClientNetRow = { inboundId: string; inboundTag: string; nodeId: string; deviceId: string; staticIp?: string; subnets: string[] }

// WGClientNetSection edits the per-device, per-inbound WireGuard
// subnet announcements (batch 3): the LAN segments behind a device
// that the mesh may reach through it. One CIDR per line. The panel
// validates and rejects overlaps with the pool and with other
// devices' announcements on the same inbound; the error surfaces
// inline. Saving re-dispatches the inbound's spec.
export function WGClientNetSection({ userId }: { userId: string }) {
  const data = useLoad((signal) => get<{ wgClientNet: WGClientNetRow[] }>(`/users/${userId}/wg-client-net`, signal), [userId])
  const keys = useLoad((signal) => get<{ wgKeys?: WGKeyRow[] }>(`/users/${userId}/wg-key`, signal), [userId])
  const inbounds = useLoad((signal) => get<Inbound[]>(`/inbounds?core=wireguard`, signal), [])
  const [deviceId, setDeviceId] = useState('')
  const [inboundId, setInboundId] = useState('')
  const [subnets, setSubnets] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [saved, setSaved] = useState(false)
  const rows = data.data?.wgClientNet ?? []
  const devices = keys.data?.wgKeys ?? []
  const ins = inbounds.data ?? []
  const deviceIDs: string[] = []
  for (const d of [...devices.map((k) => k.deviceId ?? ''), ...rows.map((r) => r.deviceId)]) {
    if (!deviceIDs.includes(d)) deviceIDs.push(d)
  }
  if (!deviceIDs.includes('')) deviceIDs.unshift('')
  const devLabel = (id: string) => {
    const k = devices.find((x) => (x.deviceId ?? '') === id)
    const base = k?.deviceName || (id ? t('未命名设备') : t('默认设备'))
    return id ? `${base} · ~${id}` : base
  }
  const pick = (dev: string, inb: string) => {
    setDeviceId(dev); setInboundId(inb); setSaved(false)
    const r = rows.find((x) => x.inboundId === inb && x.deviceId === dev)
    setSubnets((r?.subnets ?? []).join('\n'))
  }
  const save = async () => {
    setBusy(true); setErr(''); setSaved(false)
    try {
      await put(`/users/${userId}/wg-client-net`, { inboundId, deviceId, subnets: subnets.split(/[\n,]/).map((x) => x.trim()).filter(Boolean) })
      setSaved(true); data.reload()
    } catch (e) { setErr(e instanceof Error ? e.message : String(e)) } finally { setBusy(false) }
  }
  const cur = rows.find((x) => x.inboundId === inboundId && x.deviceId === deviceId)
  return (
    <details className="more" open={rows.length > 0}>
      <summary>{t('WireGuard 组网（子网宣告）')}</summary>
      <div style={{ display: 'grid', gap: 6, marginTop: 8 }}>
        <div className="hint">{t('子网宣告：该设备背后的局域网段（如家里 192.168.1.0/24），经隧道可被有权互通的设备访问（需入站开启客户端互访；有分组时跟随设备所属分组）。不能与地址池或同入站其他设备的宣告重叠。每行一个 CIDR，清空保存即取消宣告。')}</div>
        <GlassSelectField value={deviceId} onChange={(e) => pick(e.target.value, inboundId)}>
          {deviceIDs.map((id) => <option key={id} value={id}>{devLabel(id)}</option>)}
        </GlassSelectField>
        <GlassSelectField value={inboundId} onChange={(e) => pick(deviceId, e.target.value)}>
          <option value="">{t('选择 WireGuard 入站')}</option>
          {ins.map((i) => <option key={i.id} value={i.id}>{i.tag}</option>)}
        </GlassSelectField>
        {cur?.staticIp && <div className="hint">{t('钉住地址')} <span className="mono">{cur.staticIp}</span></div>}
        <textarea className="input mono" rows={3} value={subnets} onChange={(e) => setSubnets(e.target.value)} placeholder={'192.168.1.0/24'} disabled={!inboundId} />
        <div className="row">
          <GlassButton size="sm" material="tinted" disabled={busy || !inboundId} onClick={save}>{t('保存组网配置')}</GlassButton>
          {saved && <span className="sub">{t('已保存')}</span>}
        </div>
        {err && <div className="sub" style={{ color: 'var(--danger, #c0392b)' }}>{err}</div>}
      </div>
    </details>
  )
}

// NodeQuotas: per-node traffic packs (node-only, spent before the account
// quota, one-off) and per-node caps (each traffic period). A cap's source
// says who owns it: "plan" caps are materialised from the user's plan and
// stay read-only here until the admin converts the row to a manual one;
// the pack is always the admin's, whatever the cap's source.
export function NodeQuotas({ userId, planName }: { userId: string; planName?: string }) {
  const data = useLoad((signal) => get<NodeQuota[]>(`/users/${userId}/node-quotas`, signal), [userId])
  const { nodes } = useNodes()
  const { busy, run } = useAction()
  const confirm = useConfirm()
  const [f, setF] = useState({ nodeId: '', add: '', limit: '' })
  // Node id whose plan cap is loaded into the form for conversion to a
  // manual setting; saving the form with a limit flips the row's source.
  const [takeover, setTakeover] = useState('')
  const qs = data.data ?? []
  const gb = (v: string) => Math.round((Number(v) || 0) * GB)
  const save = () => run(async () => {
    const body: Record<string, number> = {}
    if (f.add) body.addExtra = gb(f.add)
    if (f.limit !== '') body.limit = gb(f.limit)
    await put(`/users/${userId}/node-quotas/${f.nodeId}`, body)
    setF({ nodeId: '', add: '', limit: '' }); setTakeover(''); data.reload()
  }, t('已保存'))
  return (
    <details className="more" open={qs.length > 0}>
      <summary>{t('节点流量（{n}）', { n: qs.length })}</summary>
      <div style={{ display: 'grid', gap: 8, marginTop: 8 }}>
        <div className="hint">{t('流量包：只能在该节点使用，先于总流量扣除，总流量用完后仍可用，用完为止（重置流量不补回）。节点上限：每个流量周期在该节点最多用多少，超出后只停这个节点。按节点倍率换算。')}</div>
        <div className="hint">{t('带「套餐」标注的上限由用户所在套餐下发；手工设置的不受套餐同步影响。')}</div>
        {qs.map((q) => {
          const fromPlan = q.source === 'plan'
          return (
          <div key={q.nodeId} className="row" style={{ flexWrap: 'nowrap' }}>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div className="small" style={{ fontWeight: 500 }}>{q.nodeName || q.nodeId}{fromPlan && <span className="tag info-tag" style={{ marginLeft: 6 }}>{t('套餐下发')}</span>}</div>
              <div className="hint">
                {q.extra > 0 && <>{t('流量包 剩余 {left} / {total}', { left: bytes(Math.max(q.extra - q.extraUsed, 0)), total: bytes(q.extra) })}</>}
                {q.extra > 0 && q.limit > 0 && ' · '}
                {q.limit > 0 && <span style={q.used >= q.limit ? { color: 'var(--bad)' } : fromPlan ? { color: 'var(--mute)' } : undefined}>{t('本期 {used} / {limit}', { used: bytes(q.used), limit: bytes(q.limit) })}{q.used >= q.limit ? t('（已停用该节点）') : ''}</span>}
                {!q.extra && !q.limit && t('未设置')}
                {fromPlan && q.limit > 0 && <div>{planName ? t('由套餐「{name}」下发，在套餐编辑里修改', { name: planName }) : t('由套餐下发，在套餐编辑里修改')}</div>}
              </div>
            </div>
            {q.limit > 0 && q.used > 0 && <GlassButton size="sm" disabled={busy} onClick={() => run(async () => { await put(`/users/${userId}/node-quotas/${q.nodeId}`, { resetUsed: true }); data.reload() }, t('已清零'))}>{t('清零本期')}</GlassButton>}
            {fromPlan ? <>
              <GlassButton size="sm" onClick={() => { setTakeover(''); setF({ nodeId: q.nodeId, add: '', limit: '' }) }}>{t('加流量包')}</GlassButton>
              <GlassButton size="sm" onClick={() => { setTakeover(q.nodeId); setF({ nodeId: q.nodeId, add: '', limit: q.limit ? String(+(q.limit / GB).toFixed(2)) : '' }) }}>{t('改为手工')}</GlassButton>
              <GlassButton size="sm" danger disabled={busy} onClick={async () => {
                if (await confirm(t('清掉这条的套餐上限？流量包会保留，该条转为手工设置，之后套餐同步不会再覆盖它。'), { danger: true, ok: t('清掉上限') }))
                  run(async () => { await put(`/users/${userId}/node-quotas/${q.nodeId}`, { limit: 0 }); data.reload() }, t('已清掉'))
              }}>{t('移除')}</GlassButton>
            </> : <>
              <GlassButton size="sm" onClick={() => { setTakeover(''); setF({ nodeId: q.nodeId, add: '', limit: q.limit ? String(+(q.limit / GB).toFixed(2)) : '' }) }}>{t('编辑')}</GlassButton>
              <GlassButton size="sm" danger disabled={busy} onClick={() => run(async () => { await del(`/users/${userId}/node-quotas/${q.nodeId}`); data.reload() }, t('已移除'))}>{t('移除')}</GlassButton>
            </>}
          </div>
          )
        })}
        {takeover && f.nodeId === takeover && <div className="note bad">{t('保存后该条转为手工设置，套餐再改上限不会同步到这条。')}</div>}
        <div className="form-grid">
          <Field label={t('节点')}>
            <GlassSelectField value={f.nodeId} onChange={(e) => setF({ ...f, nodeId: e.target.value })}>
              <option value="">{t('选择节点')}</option>
              {nodes.map((n) => <option key={n.id} value={n.id}>{n.name}</option>)}
            </GlassSelectField>
          </Field>
          <Field label={t('增加流量包（GB）')}><GlassFieldInput inputClassName="mono" inputMode="decimal" placeholder={t('不增加')} value={f.add} onChange={(e) => setF({ ...f, add: e.target.value.replace(/[^0-9.]/g, '') })} /></Field>
          <Field label={t('节点上限（GB / 周期）')}><GlassFieldInput inputClassName="mono" inputMode="decimal" placeholder={t('不变；0 为不限')} value={f.limit} onChange={(e) => setF({ ...f, limit: e.target.value.replace(/[^0-9.]/g, '') })} /></Field>
        </div>
        <div><GlassButton size="sm" material="tinted" style={{ background: 'var(--pri)', color: 'var(--on-pri)' }} disabled={busy || !f.nodeId || (!f.add && f.limit === '')} onClick={save}>{t('保存')}</GlassButton></div>
      </div>
    </details>
  )
}

// Devices lists the HWIDs that fetched the subscription.
export function Devices({ userId, limit }: { userId: string; limit: number }) {
  const data = useLoad((signal) => get<UserDevice[]>(`/users/${userId}/devices`, signal), [userId])
  const { run } = useAction()
  const confirm = useConfirm()
  const ds = data.data ?? []
  if (!ds.length && !limit) return null
  return (
    <details className="more">
      <summary>{t('设备（{n}）', { n: limit ? `${ds.length} / ${limit}` : ds.length })}</summary>
      <div style={{ display: 'grid', gap: 6, marginTop: 8 }}>
        {ds.length === 0 && <div className="sub">{t('还没有客户端上报设备 ID')}</div>}
        {ds.map((d) => (
          <div key={d.id} className="row" style={{ flexWrap: 'nowrap' }}>
            <div style={{ flex: 1, minWidth: 0 }}>
              <div className="small">{[d.model, d.os].filter(Boolean).join(' · ') || d.userAgent || t('未知设备')}</div>
              <div className="hint mono">{d.hwid.slice(0, 16)}… · {d.ip} · {ago(d.lastSeen)}</div>
            </div>
            <GlassButton size="sm" danger onClick={() => run(async () => { await del(`/users/${userId}/devices/${d.id}`); data.reload() }, t('已移除'))}>{t('移除')}</GlassButton>
          </div>
        ))}
        {ds.length > 1 && <div><GlassButton size="sm" onClick={async () => { if (await confirm(t('清空这个用户的全部 {n} 台设备？客户端下次更新订阅时会重新登记。', { n: ds.length }), { danger: true, ok: t('清空全部设备') })) run(async () => { await del(`/users/${userId}/devices/all`); data.reload() }, t('已清空')) }}>{t('清空全部设备')}</GlassButton></div>}
      </div>
    </details>
  )
}
