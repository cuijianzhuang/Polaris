import { useState } from 'react'
import { glassOK } from './glass'
import { Icon } from './Icons'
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
  // A native <select> popup is OS-rendered and clashes with the panel, so
  // this uses the panel's own dropdown mechanism (details.menu + the
  // global useMenuDismiss in App): the trigger wears the same surface as
  // GlassSelectField's closed control (glass shell or classic .input),
  // and the open list is the shared .menu-list.
  const glass = glassOK()
  return (
    <span className="small mute" style={{ display: 'inline-flex', alignItems: 'center', gap: 6, flex: 'none', whiteSpace: 'nowrap' }}>
      {t('每页')}
      <details className="menu page-size-menu">
        <summary
          {...(glass ? { 'data-glass-host': '' } : {})}
          className={(glass ? 'gselect' : 'input') + ' page-size-select'}
          aria-label={t('每页条数')}
          aria-haspopup="listbox"
        >
          <span>{value}</span>
          <span aria-hidden="true" className="page-size-chevron"><span><Icon.Chevron /></span></span>
        </summary>
        <div
          className="menu-list page-size-list"
          role="listbox"
          aria-label={t('每页条数')}
          onClick={(e) => { (e.currentTarget.parentElement as HTMLDetailsElement).open = false }}
        >
          {PAGE_SIZE_OPTIONS.map((n) => (
            <button key={n} type="button" role="option" aria-selected={n === value} className={n === value ? 'on' : ''} onClick={() => onChange(n)}>
              <span className="page-size-check" aria-hidden="true">{n === value ? '✓' : ''}</span>
              {n}
            </button>
          ))}
        </div>
      </details>
      {t('条')}
    </span>
  )
}
