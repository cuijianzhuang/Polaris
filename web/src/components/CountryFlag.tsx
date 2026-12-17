import { Fragment } from 'react'
import { flag } from '../format'
import taiwanFlag from '../../../internal/flags/taiwan.svg?inline'

// Bundled 3x2 flag images (country-flag-icons, MIT). They are emitted as
// separate assets and fetched only for the codes a page actually shows.
const flagImageModules = import.meta.glob('../../node_modules/country-flag-icons/3x2/*.svg', { eager: true, query: '?url', import: 'default' }) as Record<string, string>
const flagImageByCode: Record<string, string> = {}
for (const [path, url] of Object.entries(flagImageModules)) {
  const m = /\/([A-Z]{2})\.svg$/.exec(path)
  if (m) flagImageByCode[m[1]] = url
}

const flagImgStyle = { display: 'inline-block', width: '1.5em', height: '1em', verticalAlign: '-.125em', flexShrink: 0 } as const

// A bundled image avoids OS/locale-dependent suppression of the Taiwan emoji.
function TaiwanFlag() {
  return <img className="country-flag" src={taiwanFlag} alt="TW" draggable={false} style={flagImgStyle} />
}

function FlagImg({ code }: { code: string }) {
  if (code === 'TW') return <TaiwanFlag />
  const src = flagImageByCode[code]
  if (!src) return <>{code}</>
  return <img className="country-flag" src={src} alt={code} draggable={false} style={flagImgStyle} />
}

// flagEmojiSupported probes once whether this platform renders flag emoji
// as real (coloured) glyphs. Windows' emoji font ships no flags at all and
// falls back to monochrome letters, so a saturated pixel in a test
// rendering of the US flag is the tell. Any doubt keeps the emoji path.
let flagEmojiOK: boolean | null = null
function flagEmojiSupported(): boolean {
  if (flagEmojiOK !== null) return flagEmojiOK
  flagEmojiOK = true
  try {
    const c = document.createElement('canvas')
    c.width = 64
    c.height = 48
    const ctx = c.getContext('2d', { willReadFrequently: true })
    if (!ctx) return flagEmojiOK
    ctx.font = '40px serif'
    ctx.fillText('\u{1F1FA}\u{1F1F8}', 0, 40)
    const d = ctx.getImageData(0, 0, 64, 48).data
    flagEmojiOK = false
    for (let i = 0; i < d.length; i += 4) {
      if (d[i + 3] > 0 && Math.max(d[i], d[i + 1], d[i + 2]) - Math.min(d[i], d[i + 1], d[i + 2]) > 40) { flagEmojiOK = true; break }
    }
  } catch { flagEmojiOK = true }
  return flagEmojiOK
}

const RI_PAIR = /^[\u{1F1E6}-\u{1F1FF}]{2}$/u

function codeOfSymbol(sym: string): string {
  if (!RI_PAIR.test(sym)) return ''
  const a = sym.codePointAt(0) ?? 0
  const b = sym.codePointAt(2) ?? 0
  return String.fromCharCode(a - 0x1f1e6 + 65, b - 0x1f1e6 + 65)
}

export function FlagText({ children }: { children: string }) {
  if (!flagEmojiSupported()) {
    // No flag glyphs on this platform: swap every flag emoji in the text
    // for its bundled image, the way the Taiwan flag is always shown.
    return <>{children.split(/([\u{1F1E6}-\u{1F1FF}]{2})/u).map((part, i) => {
      const iso = codeOfSymbol(part)
      return <Fragment key={i}>{iso ? <FlagImg code={iso} /> : part}</Fragment>
    })}</>
  }
  return <>{children.split('🇹🇼').map((part, i) => <Fragment key={i}>{i > 0 && <TaiwanFlag />}{part}</Fragment>)}</>
}

export default function CountryFlag({ code, fallback = '' }: { code?: string; fallback?: string }) {
  const value = code?.trim() ?? ''
  const symbol = RI_PAIR.test(value) ? value : flag(value)
  const iso = /^[A-Za-z]{2}$/.test(value) ? value.toUpperCase() : codeOfSymbol(symbol)
  if (iso && !flagEmojiSupported()) return <FlagImg code={iso} />
  return <FlagText>{symbol || fallback}</FlagText>
}
