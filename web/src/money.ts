import { getLang } from './i18n'

// An amount is always shown with the currency it is stored in. `unit` is for prices per 1M tokens,
// which may have more decimals than the currency.
export function money(n: number, cur: string, lang: string = getLang(), unit = false) {
  return new Intl.NumberFormat(lang, { style: 'currency', currency: cur || 'USD', ...(unit ? { maximumFractionDigits: 6 } : {}) }).format(n || 0)
}
export const amount = (n: number, cur: string, unit = false) => money(n, cur, 'zh-CN', unit) // admin pages are Chinese only

export const decimals = (cur: string) => new Intl.NumberFormat('en', { style: 'currency', currency: cur || 'USD' }).resolvedOptions().maximumFractionDigits ?? 2
export const step = (cur: string) => String(1 / 10 ** decimals(cur))

const names = new Intl.DisplayNames(['zh-CN'], { type: 'currency' })
export const curName = (c: string) => { try { return `${names.of(c)} ${c}` } catch { return c } }
export const fmtRate = (n: number) => new Intl.NumberFormat('en', { maximumSignificantDigits: 6, useGrouping: false }).format(n)

// what a payment method charges: amounts come from the server in minor units, already rounded
export type Quote = { minor: number; currency: string; decimals: number; rate: number; source?: string }
export const quoteText = (q: Quote, lang: string = getLang()) => new Intl.NumberFormat(lang, { style: 'currency', currency: q.currency, minimumFractionDigits: q.decimals, maximumFractionDigits: q.decimals }).format(q.minor / 10 ** q.decimals)
