import { get } from '../api'
import { bytes, datetime } from '../format'
import { t } from '../i18n'
import type { GameCatalog, GameServiceEntry, GameUsage } from '../types'
import { GlassFieldInput } from './glass'
import { Field, Switch, useLoad } from './ui'

// Shared game-acceleration admin pieces (design
// docs/design/game-acceleration.md batch 6): the entitlement field
// group used by the plan editor and the user drawer, the service
// picker, and the per-user usage detail block.

// effectiveCatalog merges the custom directory over the built-ins by
// key, the same rule the server applies when rendering game configs.
// Built-ins the admin deleted (the removed tombstones) drop out; a
// custom entry with the same key still applies on top.
export function effectiveCatalog(cat: GameCatalog): GameServiceEntry[] {
  const removed = new Set(cat.removed ?? [])
  const out = cat.builtin.filter((svc) => !removed.has(svc.key))
  for (const svc of cat.custom) {
    const i = out.findIndex((x) => x.key === svc.key)
    if (i >= 0) out[i] = svc
    else out.push(svc)
  }
  return out
}

export const gameDuration = (sec?: number): string => {
  if (!sec) return '0'
  if (sec >= 3600) return t('{n} 小时', { n: +(sec / 3600).toFixed(1) })
  return t('{n} 分钟', { n: Math.max(1, Math.round(sec / 60)) })
}

export const gameModeLabel = (mode?: string) => (mode === 'time' ? t('按时长') : mode === 'traffic' ? t('按流量') : '')

// GameServiceChips is the multi-select for game / region keys; an
// empty selection means "every service in the catalogue".
export function GameServiceChips({ value, onChange, disabled }: {
  value: string[]; onChange: (v: string[]) => void; disabled?: boolean
}) {
  const cat = useLoad((signal) => get<GameCatalog>('/game/catalog', signal))
  const options = cat.data ? effectiveCatalog(cat.data) : []
  return (
    <div className="row" style={{ flexWrap: 'wrap', gap: 6 }}>
      {options.map((sv) => {
        const on = value.includes(sv.key)
        return (
          <button key={sv.key} type="button" className={'chip' + (on ? ' on' : '')} aria-pressed={on} disabled={disabled}
            onClick={() => onChange(on ? value.filter((x) => x !== sv.key) : [...value, sv.key])}>{sv.name}</button>
        )
      })}
      {cat.data && options.length === 0 && <span className="hint">{t('游戏目录为空')}</span>}
      {value.length === 0 && options.length > 0 && <span className="hint">{t('未选择 = 全部游戏')}</span>}
    </div>
  )
}

export type GameForm = {
  mode: string // '' / 'time' / 'traffic'
  devices: string
  trafficGB: string
  timeHours: string
  unlimited: boolean
  services: string[]
}

// GameEntitlementFields renders the game field group: switching the
// billing mode shows only that mode's quota field (batch 6). The
// services picker is shared between the plan editor and the user
// drawer; node cards use the catalogue their own endpoint returns.
export function GameEntitlementFields({ f, set, disabled, prefix }: {
  f: GameForm
  set: (k: keyof GameForm, v: string | boolean | string[]) => void
  disabled?: boolean
  prefix: string
}) {
  return (
    <>
      <Field label={t('计费模式')} hint={t('游戏流量与时长是独立的一池额度：用完只停游戏加速，不影响账号本身的流量与状态')}>
        <div className="seg">
          <button type="button" className={'opt' + (f.mode === '' ? ' on' : '')} disabled={disabled} onClick={() => set('mode', '')}>{t('不开通')}</button>
          <button type="button" className={'opt' + (f.mode === 'traffic' ? ' on' : '')} disabled={disabled} onClick={() => set('mode', 'traffic')}>{t('按流量')}<small>{t('卖一池流量，节点按字节计量')}</small></button>
          <button type="button" className={'opt' + (f.mode === 'time' ? ' on' : '')} disabled={disabled} onClick={() => set('mode', 'time')}>{t('按时长')}<small>{t('卖一池时长，连接即计费')}</small></button>
        </div>
      </Field>
      {f.mode !== '' && (
        <div className="form-grid">
          {f.mode === 'traffic' && (
            <Field label={t('每周期游戏流量 (GB)')} htmlFor={`${prefix}-game-gb`} hint={f.unlimited ? t('不限量已开启，额度不生效') : t('游戏身份的流量单独计量，不计入账号流量')}>
              <GlassFieldInput inputClassName="mono" id={`${prefix}-game-gb`} inputMode="decimal" disabled={disabled || f.unlimited} value={f.trafficGB} onChange={(e) => set('trafficGB', e.target.value)} />
            </Field>
          )}
          {f.mode === 'time' && (
            <Field label={t('每周期游戏时长（小时）')} htmlFor={`${prefix}-game-hours`} hint={f.unlimited ? t('不限量已开启，额度不生效') : t('按会话计费：不足一分钟按一分钟计；只有上报 game-time-v1 的节点会计时')}>
              <GlassFieldInput inputClassName="mono" id={`${prefix}-game-hours`} inputMode="decimal" disabled={disabled || f.unlimited} value={f.timeHours} onChange={(e) => set('timeHours', e.target.value)} />
            </Field>
          )}
          <Field label={t('不限量')} hint={t('开启后该模式的额度不做判断（到期日仍生效）')}>
            <div className="toggle"><span>{f.unlimited ? t('不限量') : t('按额度')}</span><Switch label={t('游戏不限量')} on={f.unlimited} disabled={disabled} onChange={(v) => set('unlimited', v)} /></div>
          </Field>
          <Field label={t('游戏设备数')} htmlFor={`${prefix}-game-dev`} hint={t('0 为跟随账号的设备数上限')}>
            <GlassFieldInput inputClassName="mono" id={`${prefix}-game-dev`} inputMode="numeric" disabled={disabled} value={f.devices} onChange={(e) => set('devices', e.target.value)} />
          </Field>
        </div>
      )}
      {f.mode !== '' && (
        <Field label={t('覆盖游戏 / 区服')} hint={t('只下发到同样覆盖这些区服的游戏节点；节点侧不选表示全覆盖')}>
          <GameServiceChips value={f.services} disabled={disabled} onChange={(v) => set('services', v)} />
        </Field>
      )}
    </>
  )
}

const closeReasonText: Record<string, string> = { disconnect: t('已断开'), agent_lost: t('节点失联结案'), admin: t('管理员结案') }

// GameUsageDetails is the dual-calibre usage block of the user
// drawer: daily traffic from the game ledger and the recent billed
// sessions, both straight from GET /users/:id/game-usage.
export function GameUsageDetails({ userId }: { userId: string }) {
  const data = useLoad((signal) => get<GameUsage>(`/users/${userId}/game-usage`, signal), [userId])
  const d = data.data
  if (!d) return null
  if (!d.trafficDays.length && !d.sessions.length) return <div className="hint">{t('暂无游戏用量记录')}</div>
  return (
    <details className="more">
      <summary>{t('游戏用量明细（近 30 天流量 · 最近会话）')}{d.openSessions > 0 ? t(' · {n} 个会话进行中', { n: d.openSessions }) : ''}</summary>
      <div style={{ display: 'grid', gap: 10, marginTop: 8 }}>
        {d.trafficDays.length > 0 && (
          <table>
            <thead><tr><th>{t('日期')}</th><th>{t('节点')}</th><th>{t('上行')}</th><th>{t('下行')}</th></tr></thead>
            <tbody>{d.trafficDays.map((r) => (
              <tr key={r.day + r.nodeId}>
                <td className="mono small">{r.day}</td><td className="small">{r.nodeName || r.nodeId}</td>
                <td className="mono small">↑ {bytes(r.up)}</td><td className="mono small">↓ {bytes(r.down)}</td>
              </tr>
            ))}</tbody>
          </table>
        )}
        {d.sessions.length > 0 && (
          <table>
            <thead><tr><th>{t('开始')}</th><th>{t('节点')}</th><th>{t('计费')}</th><th>{t('峰值连接')}</th><th>{t('状态')}</th></tr></thead>
            <tbody>{d.sessions.map((r) => (
              <tr key={r.id}>
                <td className="small">{datetime(r.startedAt)}</td><td className="small">{r.nodeName || r.nodeId}</td>
                <td className="mono small">{t('{n} 分钟', { n: r.billedMin })}</td><td className="mono small">{r.peakConns}</td>
                <td className="small">{r.state === 'open' ? t('进行中') : (closeReasonText[r.closeReason ?? ''] ?? t('已结束'))}</td>
              </tr>
            ))}</tbody>
          </table>
        )}
      </div>
    </details>
  )
}
