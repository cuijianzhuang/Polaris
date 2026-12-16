import { useState } from 'react'
import { GlassSelectField } from './glass'
import { t } from '../i18n'

export const PAGE_SIZE_OPTIONS = [20, 50, 100]
const KEY = 'polaris.pageSize'

// Shared list page size: default 20, adjustable per admin, persisted in
// localStorage so every paginated list (users, node users, OpenVPN roster)
// opens with the same page size.
export function usePageSize(): [number, (n: number) => void] {
  const [size, setSizeState] = useState<number>(() => {
    try {
      const v = parseInt(localStorage.getItem(KEY) || '', 10)
      return PAGE_SIZE_OPTIONS.includes(v) ? v : 20
    } catch {
      return 20
    }
  })
  const setSize = (n: number) => {
    setSizeState(n)
    try {
      localStorage.setItem(KEY, String(n))
    } catch {
      /* storage unavailable */
    }
  }
  return [size, setSize]
}

export function PageSizeSelect({ value, onChange }: { value: number; onChange: (n: number) => void }) {
  return (
    <label className="small mute" style={{ display: 'inline-flex', alignItems: 'center', gap: 6, flex: 'none', whiteSpace: 'nowrap' }}>
      {t('每页')}
      <GlassSelectField className="page-size-select" value={String(value)} onChange={(e) => onChange(parseInt(e.target.value, 10))} aria-label={t('每页条数')}>
        {PAGE_SIZE_OPTIONS.map((n) => (
          <option key={n} value={n}>
            {n}
          </option>
        ))}
      </GlassSelectField>
      {t('条')}
    </label>
  )
}
