import { useEffect, useState } from 'react'
import { get, put } from '../api'
import { t } from '../i18n'
import type { GameCatalog, GameServiceEntry } from '../types'
import { GAME_TEMPLATES } from '../gameTemplates'
import { SettingsSaveBar, useSettingsDraft, useSettingsSave } from './SettingsDrafts'
import { Field, Switch, useLoad } from './ui'
import { GlassButton, GlassFieldInput, GlassSelectField } from './glass'

// Game acceleration settings (settings → game acceleration): the
// master switch and the game directory. The directory is one unified
// list over the built-in entries: editing a built-in writes a custom
// entry with the same key (an override), deleting a built-in records
// a tombstone the admin can undo, and custom entries live alongside.
// Saving replaces the custom table and the tombstone list together
// and the server validates everything — an invalid process name,
// domain or CIDR rejects the save and stores nothing. The directory
// is client-config material only (process names, domain suffixes, IP
// ranges spliced into generated TUN configs).

type Row = { key: string; name: string; processText: string; domainText: string; cidrText: string }
type Form = { enabled: boolean; custom: Row[]; removed: string[] }

const toRow = (sv: GameServiceEntry): Row => ({
  key: sv.key, name: sv.name,
  processText: (sv.processNames ?? []).join('\n'),
  domainText: (sv.domainSuffixes ?? []).join('\n'),
  cidrText: (sv.ipCidrs ?? []).join('\n'),
})
const lines = (s: string) => s.split(/\n+/).map((x) => x.trim()).filter(Boolean)
const countsOf = (proc: number, dom: number, cidr: number) => `${proc} ${t('个进程')} · ${dom} ${t('个域名')} · ${cidr} ${t('个 IP 段')}`

export function GameSettings() {
  const info = useLoad((signal) => get<Record<string, any>>('/settings', signal))
  const catalog = useLoad((signal) => get<GameCatalog>('/game/catalog', signal))
  const [form, setForm] = useState<Form | null>(null)
  const [baseline, setBaseline] = useState('')
  const [openKey, setOpenKey] = useState('')
  const [draft, setDraft] = useState({ key: '', name: '', tpl: '' })
  const [addError, setAddError] = useState('')
  const saver = useSettingsSave()
  useEffect(() => {
    if (info.data && catalog.data) {
      const next: Form = {
        enabled: (info.data.game_accel_enabled ?? 'false') === 'true',
        custom: catalog.data.custom.map(toRow),
        removed: [...(catalog.data.removed ?? [])],
      }
      setForm(next)
      setBaseline(JSON.stringify(next))
    }
  }, [info.data, catalog.data])
  const dirty = !!form && !!baseline && JSON.stringify(form) !== baseline
  const save = async () => {
    if (!dirty || !form) return true
    if (saver.busy || info.loading) return false
    return saver.run(async () => {
      const entries: GameServiceEntry[] = form.custom.map((r) => ({
        key: r.key.trim(), name: r.name.trim(),
        processNames: lines(r.processText), domainSuffixes: lines(r.domainText), ipCidrs: lines(r.cidrText),
      }))
      await put('/settings', {
        game_accel_enabled: String(form.enabled),
        game_custom_services: JSON.stringify(entries),
        game_removed_builtins: JSON.stringify(form.removed),
      })
      setBaseline(JSON.stringify(form))
      info.reload()
      catalog.reload()
    })
  }
  useSettingsDraft({
    label: t('游戏加速'), dirty, busy: saver.busy, save,
    discard: () => { if (baseline) setForm(JSON.parse(baseline)) },
  })
  const v = form
  const builtin = catalog.data?.builtin ?? []
  const builtinKeys = new Set(builtin.map((b) => b.key))
  const setRow = (key: string, patch: Partial<Row>) => {
    if (!v) return
    setForm({ ...v, custom: v.custom.map((r) => (r.key === key ? { ...r, ...patch } : r)) })
  }
  const editBuiltin = (b: GameServiceEntry) => {
    if (!v) return
    setForm({ ...v, custom: [...v.custom, toRow(b)], removed: v.removed.filter((k) => k !== b.key) })
    setOpenKey(b.key)
  }
  const removeRow = (key: string) => {
    if (!v) return
    // A custom row (override or standalone) just goes away — for an
    // override the built-in underneath comes back. A plain built-in
    // leaves a tombstone instead, so the deletion is undoable.
    if (v.custom.some((r) => r.key === key)) {
      setForm({ ...v, custom: v.custom.filter((r) => r.key !== key) })
    } else if (builtinKeys.has(key)) {
      setForm({ ...v, removed: [...v.removed, key] })
    }
    if (openKey === key) setOpenKey('')
  }
  const restoreBuiltin = (key: string) => {
    if (!v) return
    setForm({ ...v, removed: v.removed.filter((k) => k !== key) })
  }
  const pickTemplate = (tplKey: string) => {
    const tpl = GAME_TEMPLATES.find((x) => x.key === tplKey)
    if (!tpl) { setDraft({ key: '', name: '', tpl: '' }); return }
    setDraft({ key: tpl.key, name: tpl.name, tpl: tplKey })
  }
  const addEntry = () => {
    if (!v) return
    const key = draft.key.trim()
    const name = draft.name.trim()
    if (!name) { setAddError(t('请填写显示名')); return }
    if (!/^[a-z0-9][a-z0-9-]{0,63}$/.test(key)) { setAddError(t('游戏键不合法（小写字母、数字与连字符）')); return }
    if (v.custom.some((r) => r.key === key)) { setAddError(t('该游戏键已在自定义目录中')); return }
    const tpl = GAME_TEMPLATES.find((x) => x.key === draft.tpl)
    const row: Row = tpl && tpl.key === key ? toRow(tpl) : { key, name, processText: '', domainText: '', cidrText: '' }
    row.name = name
    setAddError('')
    setForm({ ...v, custom: [...v.custom, row], removed: v.removed.filter((k) => k !== key) })
    setDraft({ key: '', name: '', tpl: '' })
    setOpenKey(key)
  }
  const editor = (r: Row) => (
    <div style={{ marginTop: 8 }}>
      <Field label={t('显示名')} htmlFor={`gsvc-name-${r.key}`}>
        <GlassFieldInput id={`gsvc-name-${r.key}`} value={r.name} onChange={(e) => setRow(r.key, { name: e.target.value })} />
      </Field>
      <Field label={t('进程名')} hint={t('每行一个客户端可执行文件名，如 TslGame.exe')} htmlFor={`gsvc-proc-${r.key}`}>
        <textarea id={`gsvc-proc-${r.key}`} className="input mono" rows={3} style={{ width: '100%', fontSize: 12 }}
          value={r.processText} onChange={(e) => setRow(r.key, { processText: e.target.value })} placeholder="Game.exe" />
      </Field>
      <Field label={t('域名后缀')} hint={t('每行一个小写域名后缀，如 example.com（含子域名）')} htmlFor={`gsvc-dom-${r.key}`}>
        <textarea id={`gsvc-dom-${r.key}`} className="input mono" rows={3} style={{ width: '100%', fontSize: 12 }}
          value={r.domainText} onChange={(e) => setRow(r.key, { domainText: e.target.value })} placeholder="example.com" />
      </Field>
      <Field label={t('IP 段')} hint={t('每行一个 CIDR 或单个 IP；游戏服务器在动态云地址上时留空，靠进程名匹配')} htmlFor={`gsvc-cidr-${r.key}`}>
        <textarea id={`gsvc-cidr-${r.key}`} className="input mono" rows={2} style={{ width: '100%', fontSize: 12 }}
          value={r.cidrText} onChange={(e) => setRow(r.key, { cidrText: e.target.value })} placeholder="203.0.113.0/24" />
      </Field>
    </div>
  )
  const rowShell = (key: string, title: React.ReactNode, badge: string, counts: string, actions: React.ReactNode, dimmed?: boolean) => (
    <div key={key} style={{ borderTop: '1px solid var(--border, #e5e7eb)', padding: '8px 0', opacity: dimmed ? 0.55 : 1 }}>
      <div className="row small" style={{ justifyContent: 'space-between' }}>
        <span><strong>{title}</strong><span className="mute"> · {key} · {counts}</span><span className="mute"> · {badge}</span></span>
        <span className="row small" style={{ gap: 6 }}>{actions}</span>
      </div>
      {openKey === key && v?.custom.find((r) => r.key === key) ? editor(v.custom.find((r) => r.key === key)!) : null}
    </div>
  )
  return (
    <section className="card ops-stack">
      <div className="ctitle"><h2>{t('游戏加速')}</h2></div>
      <div className="hint">{t('在游戏节点上给用户开游戏专线（Hysteria2 / TUIC / Shadowsocks）：套餐或直授游戏权益后，用户在用户中心领取独立的游戏配置（sing-box TUN，只把游戏流量送进节点）。')}</div>
      {(info.error || catalog.error) && <div className="note warn" role="alert">{info.error || catalog.error}</div>}
      <fieldset className="settings-fields" disabled={saver.busy || info.loading || !v}>
        <Field label={t('游戏加速总开关')} hint={t('关闭后用户中心不再显示游戏分区，游戏身份停止下发（普通订阅不受影响）；节点角色、套餐与权益配置保留，重新开启即恢复')}>
          <label className="row small">
            <Switch label={t('游戏加速总开关')} on={v?.enabled ?? false} onChange={(x) => v && setForm({ ...v, enabled: x })} />
            {v?.enabled ? t('已开启') : t('已关闭')}
          </label>
        </Field>
      </fieldset>

      <div className="ctitle" style={{ marginTop: 4 }}><h3>{t('游戏目录')}</h3></div>
      <div className="hint">{t('目录是生成游戏配置时的分流素材（进程名、域名后缀、IP 段），保存后立即对之后生成的配置生效；用户已导入的配置在下次更新时刷新。内置条目可直接编辑（保存为同键自定义覆盖）或删除（可恢复）；保存会整表替换，任一条目不合法（进程名、域名或 IP 段格式错误）整表拒绝保存。')}</div>
      <fieldset className="settings-fields" disabled={saver.busy || info.loading || !v}>
        {builtin.map((b) => {
          const custom = v?.custom.find((r) => r.key === b.key)
          if (custom) {
            const counts = countsOf(lines(custom.processText).length, lines(custom.domainText).length, lines(custom.cidrText).length)
            return rowShell(b.key, custom.name || b.key, t('自定义覆盖'), counts, <>
              <GlassButton size="sm" onClick={() => setOpenKey(openKey === b.key ? '' : b.key)}>{openKey === b.key ? t('收起') : t('编辑')}</GlassButton>
              <GlassButton size="sm" onClick={() => removeRow(b.key)}>{t('删除')}</GlassButton>
            </>)
          }
          const counts = countsOf((b.processNames ?? []).length, (b.domainSuffixes ?? []).length, (b.ipCidrs ?? []).length)
          if (v?.removed.includes(b.key)) {
            return rowShell(b.key, b.name, t('已删除'), counts, <GlassButton size="sm" onClick={() => restoreBuiltin(b.key)}>{t('恢复')}</GlassButton>, true)
          }
          return rowShell(b.key, b.name, t('内置'), counts, <>
            <GlassButton size="sm" onClick={() => editBuiltin(b)}>{t('编辑')}</GlassButton>
            <GlassButton size="sm" onClick={() => removeRow(b.key)}>{t('删除')}</GlassButton>
          </>)
        })}
        {(v?.custom ?? []).filter((r) => !builtinKeys.has(r.key)).map((r) => {
          const counts = countsOf(lines(r.processText).length, lines(r.domainText).length, lines(r.cidrText).length)
          return rowShell(r.key, r.name || r.key, t('自定义'), counts, <>
            <GlassButton size="sm" onClick={() => setOpenKey(openKey === r.key ? '' : r.key)}>{openKey === r.key ? t('收起') : t('编辑')}</GlassButton>
            <GlassButton size="sm" onClick={() => removeRow(r.key)}>{t('删除')}</GlassButton>
          </>)
        })}
        <div style={{ borderTop: '1px solid var(--border, #e5e7eb)', paddingTop: 10 }}>
          <div className="row small" style={{ gap: 6, flexWrap: 'wrap' }}><strong>{t('添加游戏')}</strong></div>
          <div className="form-grid">
            <Field label={t('常用模版')} hint={t('选模版自动带出进程名与域名，添加后可再调整')} htmlFor="gsvc-new-tpl">
              <GlassSelectField id="gsvc-new-tpl" value={draft.tpl} onChange={(e) => pickTemplate(e.target.value)}>
                <option value="">{t('空白（从零填写）')}</option>
                {GAME_TEMPLATES.map((tpl) => <option key={tpl.key} value={tpl.key}>{tpl.name}</option>)}
              </GlassSelectField>
            </Field>
            <Field label={t('游戏键')} hint={t('小写字母、数字与连字符，保存后不可修改；与内置同键表示覆盖内置条目')} htmlFor="gsvc-new-key">
              <GlassFieldInput id="gsvc-new-key" value={draft.key} onChange={(e) => setDraft({ ...draft, key: e.target.value })} placeholder="my-game" />
            </Field>
            <Field label={t('显示名')} htmlFor="gsvc-new-name">
              <GlassFieldInput id="gsvc-new-name" value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value })} placeholder={t('例如：PUBG · 亚洲服')} />
            </Field>
          </div>
          {addError && <div className="note warn" role="alert">{addError}</div>}
          <GlassButton size="sm" onClick={addEntry}>{t('添加游戏')}</GlassButton>
        </div>
      </fieldset>
      <SettingsSaveBar loading={info.loading || catalog.loading} dirty={dirty} busy={saver.busy} error={saver.error || info.error || catalog.error} disabled={info.loading || !info.data} onSave={save} />
    </section>
  )
}
