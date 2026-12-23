import type React from 'react'
import { useEffect, useMemo, useRef, useState } from 'react'
import { t } from './i18n'
import type { SettingItem } from './settingsIndex'

const hashParam = (k: string) => new URLSearchParams(location.hash.split('?')[1] || '').get(k)

/** Tab state kept in the address (#/page?tab=x), so search results and links can open a tab directly. */
export function useHashTab<T extends string>(tabs: readonly T[]): [T, (t: T) => void] {
  const read = () => tabs.find(x => x === hashParam('tab')) || tabs[0]
  const [tab, setTab] = useState<T>(read)
  useEffect(() => {
    const on = () => setTab(read())
    window.addEventListener('hashchange', on)
    return () => window.removeEventListener('hashchange', on)
  }, []) // eslint-disable-line
  return [tab, (x: T) => {
    history.replaceState(null, '', location.hash.split('?')[0] + '?tab=' + x)
    setTab(x)
  }]
}

function openItem(it: SettingItem) {
  const p = new URLSearchParams()
  if (it.tab) p.set('tab', it.tab)
  p.set('find', it.find)
  const h = `#/${it.page}?${p}`
  // picking the same result twice does not change the address, but should still jump
  if (location.hash === h) window.dispatchEvent(new HashChangeEvent('hashchange'))
  else location.hash = h
}

function locate(text: string): HTMLElement | null {
  const els = [...document.querySelectorAll<HTMLElement>('main :is(h1, h2, h3, h4, b, label, .field-label, summary, button)')]
  const txt = (e: HTMLElement) => (e.textContent || '').trim()
  const el = els.find(e => txt(e) === text) || els.find(e => txt(e).startsWith(text))
  if (!el) return null
  const box = el.closest<HTMLElement>('.field, label') || (/^(H3|H4|B)$/.test(el.tagName) ? el.closest<HTMLElement>('.sub-card, .card') : null)
  return box || el
}

/** Scrolls to and highlights the setting named by ?find= once its page has loaded. */
export function useFindTarget(enabled: boolean) {
  useEffect(() => {
    if (!enabled) return
    let timer = 0
    let marked: HTMLElement | null = null
    const clear = () => { clearTimeout(timer); marked?.classList.remove('find-hit'); marked = null }
    const start = () => {
      clear()
      const text = hashParam('find')
      if (!text) return
      const until = Date.now() + 10000
      const show = (el: HTMLElement) => el.scrollIntoView({ block: el.offsetHeight > innerHeight * 0.8 ? 'start' : 'center' })
      const look = () => {
        const el = locate(text)
        if (!el) { if (Date.now() < until) timer = window.setTimeout(look, 100); return }
        const d = el.closest('details')
        if (d) d.open = true
        marked = el
        el.classList.add('find-hit')
        show(el)
        // cards above may still be loading and push it away
        timer = window.setTimeout(() => { if (el.isConnected) show(el); timer = window.setTimeout(clear, 2200) }, 500)
      }
      timer = window.setTimeout(look, 50)
    }
    start()
    window.addEventListener('hashchange', start)
    return () => { clear(); window.removeEventListener('hashchange', start) }
  }, [enabled])
}

type NavItem = { id: string; label: string; icon: string }

export function SettingsSearch({ nav, onOpen, onFocusKey, children }: { nav: NavItem[]; onOpen: () => void; onFocusKey: () => void; children: React.ReactNode }) {
  const [q, setQ] = useState('')
  const [sel, setSel] = useState(0)
  // loaded on demand: a lazy chunk is a management file, which the customer domain does not serve
  const [index, setIndex] = useState<typeof import('./settingsIndex') | null>(null)
  useEffect(() => { import('./settingsIndex').then(setIndex).catch(() => {}) }, [])
  const input = useRef<HTMLInputElement>(null)
  const list = useRef<HTMLDivElement>(null)
  const byId = useMemo(() => new Map(nav.map(n => [n.id, n])), [nav])
  const query = q.trim().toLowerCase()
  const pages = query ? nav.filter(n => n.label.toLowerCase().includes(query)) : []
  const items = index ? index.searchSettings(index.SETTINGS.filter(s => byId.has(s.page)), q, p => byId.get(p)?.label || '') : []
  const rows = [
    ...pages.map(n => ({ key: 'p:' + n.id, icon: n.icon, title: n.label, path: '', open: () => { location.hash = '#/' + n.id } })),
    ...items.map(s => ({
      key: `${s.page}/${s.tab}/${s.label}`, icon: byId.get(s.page)!.icon, title: s.label,
      path: byId.get(s.page)!.label + (s.tabLabel ? ' › ' + s.tabLabel : ''), open: () => openItem(s),
    })),
  ]
  const pick = (i: number) => { const r = rows[i]; if (!r) return; setQ(''); input.current?.blur(); r.open(); onOpen() }

  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'k') {
        e.preventDefault(); onFocusKey(); input.current?.focus(); input.current?.select()
      }
    }
    window.addEventListener('keydown', on)
    return () => window.removeEventListener('keydown', on)
  }, []) // eslint-disable-line
  useEffect(() => { list.current?.querySelector('.active')?.scrollIntoView({ block: 'nearest' }) }, [sel, q])

  return <>
    <div className="nav-search">
      <input ref={input} type="search" value={q} placeholder={t('nav.search')} aria-label={t('nav.search')} autoComplete="off"
        onChange={e => { setQ(e.target.value); setSel(0) }}
        onKeyDown={e => {
          if (e.nativeEvent.isComposing) return // Enter that confirms Chinese / Japanese input
          if (e.key === 'ArrowDown') { e.preventDefault(); setSel(Math.min(sel + 1, rows.length - 1)) }
          else if (e.key === 'ArrowUp') { e.preventDefault(); setSel(Math.max(sel - 1, 0)) }
          else if (e.key === 'Enter') { e.preventDefault(); pick(sel) }
          else if (e.key === 'Escape') { setQ(''); input.current?.blur() }
        }} />
    </div>
    {!query ? children : <nav className="nav-results" ref={list}>
      {rows.length === 0 && <div className="nav-none">{t('nav.search_none')}</div>}
      {rows.map((r, i) => <button key={r.key} type="button" className={i === sel ? 'active' : ''} onClick={() => pick(i)}>
        <span className="nav-icon">{r.icon}</span><span className="nav-hit"><span>{r.title}</span>{r.path && <small>{r.path}</small>}</span>
      </button>)}
    </nav>}
  </>
}
