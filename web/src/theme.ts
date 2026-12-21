// Panel themes: light / dark / follow-system plus an accent palette,
// stored per browser and applied as data-mode / data-accent on <html>.
// Surface styles are applied as data-style. Only black gold requires the
// paid feature "themes" and forces its own dark palette.
import { useEffect, useState } from 'react'
import { t } from './i18n'

export type ThemeMode = 'light' | 'dark' | 'system'
export type ThemeStyle = 'default' | 'warm' | 'midnight' | 'blackgold'
export interface Theme { mode: ThemeMode; accent: string; style: ThemeStyle }

export const styles: { id: ThemeStyle; label: string; description: string; accent: string; premium: boolean }[] = [
  { id: 'default', label: t('Apple'), description: t('系统蓝 · SF 字体'), accent: 'blue', premium: false },
  { id: 'warm', label: t('暖灰琥珀'), description: t('暖白表面 · 石色层次'), accent: 'amber', premium: false },
  { id: 'midnight', label: t('午夜冰青'), description: t('蓝灰表面 · 冰青强调'), accent: 'ice', premium: false },
  { id: 'blackgold', label: t('黑金'), description: t('深色表面 · 香槟金'), accent: 'slate', premium: true },
]

export const accents: { id: string; label: string; color: string }[] = [
  { id: 'auto', label: t('跟随风格'), color: 'var(--pri)' },
  { id: 'ice', label: t('冰青'), color: '#197C78' },
  { id: 'amber', label: t('琥珀'), color: '#995B16' },
  { id: 'teal', label: t('青碧'), color: '#0E7490' },
  { id: 'blue', label: t('系统蓝'), color: '#0071E3' },
  { id: 'violet', label: t('紫罗兰'), color: '#7C3AED' },
  { id: 'green', label: t('松绿'), color: '#15803D' },
  { id: 'rose', label: t('玫红'), color: '#E11D48' },
  { id: 'orange', label: t('橙'), color: '#C2410C' },
  { id: 'slate', label: t('石墨'), color: '#27272A' },
]

const KEY = 'polaris.theme'
const media = () => window.matchMedia?.('(prefers-color-scheme: dark)')

export function loadTheme(): Theme {
  // No stored choice defaults to follow-system, matching the portal /
  // subscription pages, which read the same polaris.theme object.
  const t: Theme = { mode: 'system', accent: 'auto', style: 'default' }
  try {
    const v = JSON.parse(localStorage.getItem(KEY) || '{}')
    if (v.mode === 'light' || v.mode === 'dark' || v.mode === 'system') t.mode = v.mode
    if (accents.some((a) => a.id === v.accent)) t.accent = v.accent
    if (styles.some((x) => x.id === v.style)) t.style = v.style
  } catch { /* storage unavailable */ }
  return t
}

// premiumOK turns off a paid style once the license is known not to cover
// it; until then the stored choice shows (also on the login page).
let premiumOK = true

export function applyTheme(t: Theme) {
  const style = styles.find((s) => s.id === t.style && (!s.premium || premiumOK))?.id ?? 'default'
  const dark = style === 'blackgold' || t.mode === 'dark' || (t.mode === 'system' && !!media()?.matches)
  const el = document.documentElement
  el.dataset.mode = dark ? 'dark' : 'light'
  el.dataset.accent = t.accent === 'auto' ? styles.find((s) => s.id === style)!.accent : t.accent
  if (style === 'default') delete el.dataset.style
  else el.dataset.style = style
}

export function setPremiumThemes(ok: boolean) {
  if (premiumOK === ok) return
  premiumOK = ok
  applyTheme(current)
}

let current = loadTheme()
const subs = new Set<(t: Theme) => void>()

export function setTheme(t: Theme) {
  current = t
  try { localStorage.setItem(KEY, JSON.stringify(t)) } catch { /* ignore */ }
  applyTheme(t)
  subs.forEach((f) => f(t))
}

// Re-apply when the OS switches between light and dark.
media()?.addEventListener?.('change', () => { if (current.mode === 'system') applyTheme(current) })

export function useTheme(): [Theme, (t: Theme) => void] {
  const [t, set] = useState(current)
  useEffect(() => { subs.add(set); return () => { subs.delete(set) } }, [])
  return [t, setTheme]
}

// isDark reports the mode currently shown.
export const isDark = () => document.documentElement.dataset.mode === 'dark'
