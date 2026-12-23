import React, { lazy, Suspense, useEffect, useState } from 'react'
import { get, post, ApiError } from './api'
import { Field, ErrorBox, useToast } from './ui'
import Models from './pages/Models'
import Keys from './pages/Keys'
import Home from './pages/Home'
import Usage from './pages/Usage'
import Playground from './pages/Playground'
import Rank from './pages/Rank'
import Telegram from './pages/Telegram'
import Account from './pages/Account'
import Billing from './pages/Billing'
import Legal from './pages/Legal'
import { AuthScreen, OnboardScreen, ResetScreen, VerifyScreen } from './pages/Auth'
import { t, useLang, setLang, matchLang } from './i18n'
import { SettingsSearch, useFindTarget } from './SettingsSearch'

// management pages are separate files under assets/admin/, which the customer domain does not serve
const Products = lazy(() => import('./pages/Products'))
const Tunnel = lazy(() => import('./pages/Tunnel'))
const Access = lazy(() => import('./pages/Access'))
const OllamaPage = lazy(() => import('./pages/Ollama'))
const Users = lazy(() => import('./pages/Users'))
const Settings = lazy(() => import('./pages/Settings'))
const Monitor = lazy(() => import('./pages/Monitor'))
const Devices = lazy(() => import('./pages/Devices'))
const ModelRoutes = lazy(() => import('./pages/ModelRoutes'))
const Files = lazy(() => import('./pages/Files'))
const Procs = lazy(() => import('./pages/Procs'))
const Security = lazy(() => import('./pages/Security'))
const Commercial = lazy(() => import('./pages/Commercial'))
const Updates = lazy(() => import('./pages/Updates'))
const Overview = lazy(() => import('./pages/Overview'))

// not in Updates.tsx, so that page stays out of the main file
const newestTag = (u: any): string => u.check.newer?.[0]?.tag || ''

export type Me = { id: number; username: string; role: 'admin' | 'user'; system_prompt?: string; allowed_models?: string[]; totp_enabled?: boolean }

const NAV: { id: string; label: string; admin?: boolean; icon: string }[] = [
  { id: 'chat', label: '对话', icon: '✎' },
  { id: 'overview', label: '概览', icon: '◎' },
  { id: 'monitor', label: '资源监控', admin: true, icon: '▦' },
  { id: 'devices', label: '设备', admin: true, icon: '▣' },
  { id: 'procs', label: '进程与网络', admin: true, icon: '≋' },
  { id: 'files', label: '文件管理', admin: true, icon: '▭' },
  { id: 'security', label: '安全中心', admin: true, icon: '⛉' },
  { id: 'models', label: '模型', icon: '◆' },
  { id: 'routes', label: '模型调配', admin: true, icon: '⇄' },
  { id: 'rank', label: '模型排行', icon: '↯' },
  { id: 'telegram', label: 'Telegram', icon: '✈' },
  { id: 'keys', label: 'API 密钥', icon: '⚿' },
  { id: 'products', label: '商品套餐', admin: true, icon: '$' },
  { id: 'commercial', label: '商用设置', admin: true, icon: '¥' },
  { id: 'access', label: 'IP 访问控制', admin: true, icon: '⛨' },
  { id: 'tunnel', label: '外网访问', admin: true, icon: '☁' },
  { id: 'usage', label: '用量与日志', icon: '▤' },
  { id: 'ollama', label: 'Ollama 服务', admin: true, icon: '⚙' },
  { id: 'users', label: '用户', admin: true, icon: '☺' },
  { id: 'settings', label: '设置', admin: true, icon: '≡' },
  { id: 'updates', label: '系统更新', admin: true, icon: '⬆' },
  { id: 'billing', label: '购买与账单', icon: '¤' },
  { id: 'account', label: '账户', icon: '☺' },
]

function useHash(): [string, (s: string) => void] {
  const read = () => (location.hash.replace(/^#\/?/, '') || 'chat').split('?')[0]
  const [h, setH] = useState(read())
  useEffect(() => {
    const on = () => setH(read())
    window.addEventListener('hashchange', on)
    return () => window.removeEventListener('hashchange', on)
  }, [])
  return [h, (s: string) => { location.hash = '#/' + s }]
}

export default function App() {
  const [me, setMe] = useState<Me | null>(null)
  const [state, setState] = useState<'loading' | 'setup' | 'login' | 'ready'>('loading')
  const [version, setVersion] = useState('')
  const [brand, setBrand] = useState<Brand>(defaultBrand)
  const [page, go] = useHash()
  const [userURL, setUserURL] = useState('')
  const [navOpen, setNavOpen] = useState(false)
  const [account, setAccount] = useState<any>(null)
  const [newVersion, setNewVersion] = useState('') // newest OllamaDeck release, '' = up to date
  useLang()
  useFindTarget(state === 'ready' && me?.role === 'admin')

  const check = async () => {
    try {
      const s = await get('/setup/status')
      if (s.brand) { setBrand(s.brand); applyBrand(s.brand) }
      // old links to customer pages on what is now the admin domain
      const at = location.hash.replace(/^#\/?/, '').split(/[?/]/)[0]
      if (s.site === 'admin' && s.user_url && ['signup', 'verify', 'billing'].includes(at)) { location.replace(s.user_url + '/' + location.hash); return }
      setUserURL(s.user_url || '')
      if (s.needs_setup) { setState('setup'); return }
      const u = await get<Me>('/auth/me')
      const ac = await get('/account').catch(() => null)
      // the account's language applies unless this browser picked one
      if (ac?.locale && !localStorage.getItem('odk_lang')) { const l = matchLang(ac.locale); if (l) setLang(l, false) }
      setAccount(ac)
      setMe(u)
      if (u.role === 'admin') get('/version').then(v => setVersion(v.version)).catch(() => {})
      setState('ready')
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) setState('login')
      else setState('login')
    }
  }
  useEffect(() => {
    check()
    const on = () => { setMe(null); setState('login') }
    window.addEventListener('odk-unauthorized', on)
    return () => window.removeEventListener('odk-unauthorized', on)
  }, [])

  // new-version mark in the sidebar; the server itself asks GitHub every few hours
  const watchUpdates = state === 'ready' && me?.role === 'admin'
  useEffect(() => {
    if (!watchUpdates) return
    const load = () => get('/update').then(u => setNewVersion(newestTag(u))).catch(() => {})
    load()
    const timer = setInterval(load, 30 * 60 * 1000)
    return () => clearInterval(timer)
  }, [watchUpdates])

  // public pages that work signed in or out
  if (page.startsWith('legal/')) return <Legal kind={page.slice(6)} />
  if (state === 'loading') return <div className="center-screen">{t('common.loading')}</div>
  if (page === 'verify') return <VerifyScreen brand={brand} />
  if (page === 'reset') return <ResetScreen brand={brand} />
  if (state === 'setup') return <SetupScreen onDone={check} brand={brand} />
  if (state === 'login' || !me) return <AuthScreen onDone={check} brand={brand} userURL={userURL} initial={page === 'signup' ? 'signup' : 'login'} />
  if (account && (account.needs_onboarding || account.needs_terms)) return <OnboardScreen brand={brand} account={account} onDone={check} />

  const isAdmin = me.role === 'admin'
  const nav = NAV.filter(n => (!n.admin || isAdmin) && !(n.id === 'billing' && isAdmin))
    .map(n => ({ ...n, label: t(n.id === 'overview' && !isAdmin ? 'nav.home' : 'nav.' + n.id) }))
  const pg = page === 'playground' ? 'chat' : page
  const current = nav.find(n => n.id === pg) ? pg : 'chat'
  const pages: Record<string, React.ReactNode> = {
    overview: isAdmin ? <Overview me={me} go={go} /> : <Home go={go} />,
    products: <Products />,
    models: <Models me={me} />,
    chat: <Playground me={me} />,
    devices: <Devices />,
    procs: <Procs />,
    files: <Files />,
    security: <Security />,
    telegram: <Telegram me={me} />,
    routes: <ModelRoutes />,
    rank: <Rank me={me} />,
    monitor: <Monitor />,
    keys: <Keys me={me} />,
    access: <Access />,
    tunnel: <Tunnel />,
    usage: <Usage me={me} />,
    ollama: <OllamaPage />,
    users: <Users me={me} />,
    settings: <Settings />,
    updates: <Updates onInfo={u => setNewVersion(newestTag(u))} />,
    commercial: <Commercial />,
    billing: <Billing />,
    account: <Account />,
  }
  const menu = (
    <nav>
      {nav.map(n => (
        <a key={n.id} className={current === n.id ? 'active' : ''} href={'#/' + n.id} onClick={() => setNavOpen(false)}>
          <span className="nav-icon">{n.icon}</span>{n.label}{n.id === 'updates' && newVersion && <span className="nav-new">{newVersion}</span>}
        </a>
      ))}
    </nav>
  )
  return (
    <div className="layout">
      <aside className={'sidebar' + (navOpen ? ' open' : '')}>
        <div className="brand"><Logo brand={brand} /> {brand.name}</div>
        {isAdmin ? <SettingsSearch nav={nav} onOpen={() => setNavOpen(false)} onFocusKey={() => setNavOpen(true)}>{menu}</SettingsSearch> : menu}
        <div className="sidebar-foot">
          <div>{account?.display_name || me.username} · {isAdmin ? t('common.admin') : t('common.user')}</div>
          <div className="row gap-s">
            {(!account || account.has_password) && <PasswordButton />}
            <ThemeButton />
            <button className="ghost small" onClick={async () => { await post('/auth/logout'); setMe(null); setAccount(null); setState('login') }}>{t('common.logout')}</button>
          </div>
          {version && <div className="muted small">v{version}</div>}
        </div>
      </aside>
      <main>
        <button className="menu-btn ghost" onClick={() => setNavOpen(!navOpen)}>☰</button>
        {account?.source && account.email && !account.email_verified && <VerifyBanner email={account.email} />}
        <Suspense fallback={<div className="muted">{t('common.loading')}</div>}>{pages[current]}</Suspense>
      </main>
    </div>
  )
}

type Theme = 'auto' | 'light' | 'dark'
export function applyTheme(t?: Theme) {
  const v = t || (localStorage.getItem('odk_theme') as Theme) || 'auto'
  if (v === 'auto') document.documentElement.removeAttribute('data-theme')
  else document.documentElement.setAttribute('data-theme', v)
}
function ThemeButton() {
  const [th, setTh] = useState<Theme>((localStorage.getItem('odk_theme') as Theme) || 'auto')
  const next: Record<Theme, Theme> = { auto: 'light', light: 'dark', dark: 'auto' }
  const label: Record<Theme, string> = { auto: t('common.theme_auto'), light: t('common.theme_light'), dark: t('common.theme_dark') }
  return <button className="ghost small" title={t('common.theme')} onClick={() => {
    const n = next[th]; setTh(n); localStorage.setItem('odk_theme', n); applyTheme(n)
  }}>{label[th]}</button>
}

function PasswordButton() {
  const [open, setOpen] = useState(false)
  const [o, setO] = useState(''); const [n, setN] = useState(''); const [err, setErr] = useState('')
  const toast = useToast()
  if (!open) return <button className="ghost small" onClick={() => setOpen(true)}>{t('common.change_password')}</button>
  return (
    <div className="modal-bg">
      <div className="modal">
        <div className="modal-head"><h3>修改密码</h3><button className="ghost" onClick={() => setOpen(false)}>✕</button></div>
        <div className="modal-body">
          <Field label="原密码"><input type="password" value={o} onChange={e => setO(e.target.value)} /></Field>
          <Field label="新密码（至少 8 位）"><input type="password" value={n} onChange={e => setN(e.target.value)} /></Field>
          <ErrorBox error={err} />
          <button className="primary" onClick={async () => {
            try { await post('/auth/password', { old: o, new: n }); toast('密码已修改'); setOpen(false) } catch (e: any) { setErr(e.message) }
          }}>保存</button>
        </div>
      </div>
    </div>
  )
}

function SetupScreen({ onDone, brand }: { onDone: () => void; brand: Brand }) {
  const params = new URLSearchParams(location.search)
  const [code, setCode] = useState(params.get('code') || '')
  const [u, setU] = useState('admin')
  const [p, setP] = useState('')
  const [p2, setP2] = useState('')
  const [err, setErr] = useState('')
  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (p !== p2) { setErr('两次密码不一致'); return }
    try {
      await post('/setup', { code, username: u, password: p })
      history.replaceState(null, '', '/')
      onDone()
    } catch (e: any) { setErr(e.message) }
  }
  return (
    <div className="center-screen">
      <form className="card auth-card" onSubmit={submit}>
        <h2><Logo brand={brand} /> 初始化 {brand.name}</h2>
        <p className="muted">创建第一个管理员账号。初始化码在安装完成时打印在终端里，也可以在服务器上运行 <code>sudo ollamadeck setup-code</code> 查看。</p>
        <Field label="初始化码"><input value={code} onChange={e => setCode(e.target.value)} required /></Field>
        <Field label="管理员用户名"><input value={u} onChange={e => setU(e.target.value)} required /></Field>
        <Field label="密码（至少 8 位）"><input type="password" value={p} onChange={e => setP(e.target.value)} required minLength={8} /></Field>
        <Field label="确认密码"><input type="password" value={p2} onChange={e => setP2(e.target.value)} required /></Field>
        <ErrorBox error={err} />
        <button className="primary block" type="submit">创建管理员</button>
      </form>
    </div>
  )
}

function VerifyBanner({ email }: { email: string }) {
  const toast = useToast()
  return <div className="alert warn row between wrap">{t('verify.banner', { email })}
    <button className="small" onClick={async () => { try { await post('/account/verify/resend'); toast(t('verify.sent')) } catch (e: any) { toast(e.message, 'err') } }}>{t('verify.resend')}</button></div>
}

export type Brand = { name: string; slogan: string; logo: string; notice?: string }
const defaultBrand: Brand = { name: 'OllamaDeck', slogan: '', logo: '' }

// applyBrand updates the browser tab title and icon right away (the server also puts them into index.html).
export function applyBrand(b: Brand) {
  document.title = b.name
  let link = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
  if (!link) { link = document.createElement('link'); link.rel = 'icon'; document.head.appendChild(link) }
  link.href = b.logo || '/favicon.ico?v=' + Date.now()
}

export function Logo({ brand, big }: { brand: Brand; big?: boolean }) {
  if (brand.logo) return <img className={'logo-img' + (big ? ' big' : '')} src={brand.logo} alt="" />
  const t = (brand.name || 'OD').replace(/\s+/g, '')
  const initials = /^[A-Za-z]/.test(t) ? (t.match(/[A-Z]/g)?.slice(0, 2).join('') || t.slice(0, 2)).toUpperCase() : t.slice(0, 1)
  return <span className={'logo' + (big ? ' big' : '')}>{initials}</span>
}
