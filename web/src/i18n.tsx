// Customer-facing UI translations. Order of choice: the language picked in the app (saved in the
// browser and the account) → the browser's languages (navigator.languages) → English.
import { useEffect, useState } from 'react'
import en from './locales/en'
import ja from './locales/ja'
import zhCN from './locales/zh-CN'
import zhTW from './locales/zh-TW'
import ko from './locales/ko'
import pageKeys from './locales/pages/keys'
import pageUsage from './locales/pages/usage'
import pageModels from './locales/pages/models'
import pageRank from './locales/pages/rank'
import pageTelegram from './locales/pages/telegram'
import pagePay from './locales/pages/pay'

export type Lang = 'ja' | 'en' | 'zh-CN' | 'zh-TW' | 'ko'
export const LANGS: { id: Lang; label: string }[] = [
  { id: 'ja', label: '日本語' },
  { id: 'en', label: 'English' },
  { id: 'zh-CN', label: '简体中文' },
  { id: 'zh-TW', label: '繁體中文' },
  { id: 'ko', label: '한국어' },
]
const DICTS: Record<Lang, Record<string, string>> = { en, ja, 'zh-CN': zhCN, 'zh-TW': zhTW, ko }
// per-page tables keep all five languages side by side: [en, ja, zh-CN, zh-TW, ko]
export type PageTable = Record<string, [string, string, string, string, string]>
const ORDER: Lang[] = ['en', 'ja', 'zh-CN', 'zh-TW', 'ko']
for (const tbl of [pageKeys, pageUsage, pageModels, pageRank, pageTelegram, pagePay] as PageTable[])
  for (const k in tbl) ORDER.forEach((l, i) => { DICTS[l][k] = tbl[k][i] })

export function matchLang(tag: string | null | undefined): Lang | null {
  if (!tag) return null
  const t = tag.toLowerCase()
  if (t.startsWith('zh')) return /tw|hk|mo|hant/.test(t) ? 'zh-TW' : 'zh-CN'
  if (t.startsWith('ja')) return 'ja'
  if (t.startsWith('ko')) return 'ko'
  if (t.startsWith('en')) return 'en'
  return null
}

export function detectLang(): Lang {
  const saved = matchLang(localStorage.getItem('odk_lang'))
  if (saved) return saved
  for (const l of navigator.languages || [navigator.language]) {
    const m = matchLang(l)
    if (m) return m
  }
  return 'en'
}

let current: Lang = detectLang()
const listeners = new Set<(l: Lang) => void>()
document.documentElement.lang = current

export const getLang = () => current
export function setLang(l: Lang, persist = true) {
  current = l
  if (persist) localStorage.setItem('odk_lang', l)
  document.documentElement.lang = l
  listeners.forEach(f => f(l))
}

/** t('home.title') or t('billing.valid_for', { n: 30 }) */
export function t(key: string, vars?: Record<string, string | number>): string {
  let s = DICTS[current][key] ?? en[key] ?? key
  if (vars) for (const k in vars) s = s.split('{' + k + '}').join(String(vars[k]))
  return s
}
export const has = (key: string) => key in en

/** re-render when the language changes */
export function useLang(): Lang {
  const [l, setL] = useState(current)
  useEffect(() => { listeners.add(setL); return () => { listeners.delete(setL) } }, [])
  return l
}

export function LangPicker({ onChange, className }: { onChange?: (l: Lang) => void; className?: string }) {
  const l = useLang()
  return (
    <select className={className} value={l} aria-label="Language" onChange={e => { setLang(e.target.value as Lang); onChange?.(e.target.value as Lang) }}>
      {LANGS.map(x => <option key={x.id} value={x.id}>{x.label}</option>)}
    </select>
  )
}

// ISO 3166-1 alpha-2 codes; names come from Intl.DisplayNames in the user's language
const COUNTRIES = ('AD AE AF AG AI AL AM AO AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BW BY BZ CA CD CF CG CH CI CK CL CM CN CO CR CU CV CW CY CZ ' +
  'DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GT GU GW GY HK HN HR HT HU ID IE IL IM IN IQ IR IS IT JE JM JO JP ' +
  'KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NG NI NL NO NP NR NU NZ ' +
  'OM PA PE PF PG PH PK PL PM PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TG TH TJ TK TL TM TN TO TR TT TV TW TZ ' +
  'UA UG US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW').split(' ')

export function countryName(code: string, lang: Lang = current) {
  try { return new (Intl as any).DisplayNames([lang], { type: 'region' }).of(code) || code } catch { return code }
}

export function CountrySelect({ value, onChange, blocked = [] }: { value: string; onChange: (c: string) => void; blocked?: string[] }) {
  const lang = useLang()
  const list = COUNTRIES.filter(c => !blocked.includes(c)).map(c => ({ c, n: countryName(c, lang) })).sort((a, b) => a.n.localeCompare(b.n, lang))
  return (
    <select value={value} onChange={e => onChange(e.target.value)} required>
      <option value="">{t('common.select')}</option>
      {list.map(x => <option key={x.c} value={x.c}>{x.n}</option>)}
    </select>
  )
}

/** a guess for the country select: Cloudflare's country, else the browser's region */
export function guessCountry(cf?: string): string {
  if (cf && COUNTRIES.includes(cf)) return cf
  for (const l of navigator.languages || []) {
    const m = l.match(/-([A-Z]{2})$/i)
    if (m && COUNTRIES.includes(m[1].toUpperCase())) return m[1].toUpperCase()
  }
  return ''
}

/** the API's error code, translated when we have it */
export function errText(e: any): string {
  const code = e?.data?.code
  if (code && has('err.' + code)) return t('err.' + code)
  return e?.message || String(e)
}
