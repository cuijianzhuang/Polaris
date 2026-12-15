import type { ReactNode } from 'react'
import { t } from '../i18n'
import { Icon } from './Icons'
import { useTheme, type ThemeMode } from '../theme'

// AppearanceSwitch is the three-state light / dark / follow-system
// segmented capsule from DHTSearch's header switcher: a grey pill with
// sun / moon / monitor icon buttons, the active one on a raised round
// chip. It lives in the account menu's 外观与语言 row and drives the
// same theme state as everything else (polaris.theme, shared with the
// portal pages). An exclusive surface style (black gold) pins the
// palette to dark, so — like the settings page — the switch then shows
// dark selected and is disabled.
export default function AppearanceSwitch({ themesOK }: { themesOK: boolean }) {
  const [th, setTh] = useTheme()
  const special = th.style === 'blackgold' && themesOK
  const shown = special ? 'dark' : th.mode
  const modes: { id: ThemeMode; label: string; icon: ReactNode }[] = [
    { id: 'light', label: t('浅色'), icon: <Icon.Sun /> },
    { id: 'dark', label: t('深色'), icon: <Icon.Moon /> },
    { id: 'system', label: t('跟随系统'), icon: <Icon.Monitor /> },
  ]
  return (
    <div className="appearance-switch" role="group" aria-label={t('外观切换')}
      title={special ? t('当前专属主题固定使用深色及专属配色，切换到基础主题后可调整。') : undefined}>
      {modes.map((m) => (
        <button key={m.id} type="button" className={shown === m.id ? 'on' : ''} aria-pressed={shown === m.id}
          title={m.label} disabled={special} onClick={() => setTh({ ...th, mode: m.id })}>
          {m.icon}<span className="sr">{m.label}</span>
        </button>
      ))}
    </div>
  )
}
