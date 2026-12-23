import React, { useEffect, useState } from 'react'
import { get, post } from '../api'
import { Field, ErrorBox } from '../ui'
import { t, useLang, LangPicker, CountrySelect, guessCountry, errText, getLang } from '../i18n'
import type { Brand } from '../App'
import { Logo } from '../App'

export type Portal = { signup: boolean; email_signup: boolean; mail?: boolean; providers: string[]; legal: Record<string, boolean>; country: string; blocked: string[]; terms: string }
const noPortal: Portal = { signup: false, email_signup: false, providers: [], legal: {}, country: '', blocked: [], terms: '1' }

export function usePortal() {
  const [p, setP] = useState<Portal>(noPortal)
  useEffect(() => { get<Portal>('/portal').then(setP).catch(() => {}) }, [])
  return p
}

const PROVIDER_NAMES: Record<string, string> = { google: 'Google', github: 'GitHub', line: 'LINE' }

export function hashParams(): URLSearchParams {
  const h = location.hash.replace(/^#\/?/, '')
  const i = h.indexOf('?')
  return new URLSearchParams(i >= 0 ? h.slice(i + 1) : '')
}

function AuthShell({ brand, children, notice }: { brand: Brand; children: React.ReactNode; notice?: boolean }) {
  useLang()
  return (
    <div className="center-screen">
      <div className="auth-lang"><LangPicker /></div>
      <div className="card auth-card">
        <div className="login-head">
          <Logo brand={brand} big />
          <h2>{brand.name}</h2>
          {brand.slogan && <p className="muted login-slogan">{brand.slogan}</p>}
        </div>
        {children}
      </div>
      {notice && brand.notice && <p className="login-notice">{brand.notice}</p>}
      <LegalLinks />
    </div>
  )
}

export function LegalLinks() {
  const [legal, setLegal] = useState<Record<string, boolean>>({})
  useEffect(() => { get<Portal>('/portal').then(p => setLegal(p.legal || {})).catch(() => {}) }, [])
  const kinds = ['terms', 'privacy', 'aup', 'tokushoho'].filter(k => legal[k])
  if (!kinds.length) return null
  return <p className="legal-links small">{kinds.map((k, i) => <React.Fragment key={k}>{i > 0 && ' · '}<a href={'#/legal/' + k} target="_blank" rel="noopener">{t('auth.' + k)}</a></React.Fragment>)}</p>
}

function OAuthButtons({ providers }: { providers: string[] }) {
  if (!providers.length) return null
  return (
    <div className="oauth-list">
      {providers.map(p => (
        <a key={p} className={'oauth-btn oauth-' + p} href={`/panel/api/auth/oauth/${p}/start?lang=${encodeURIComponent(getLang())}`}>
          <span className="oauth-mark">{p === 'google' ? 'G' : p === 'github' ? '⌥' : 'L'}</span>{t('auth.continue_with', { p: PROVIDER_NAMES[p] || p })}
        </a>
      ))}
    </div>
  )
}

function Divider() {
  return <div className="auth-or"><span>{t('auth.or')}</span></div>
}

function TermsCheck({ checked, onChange, legal }: { checked: boolean; onChange: (b: boolean) => void; legal: Record<string, boolean> }) {
  const link = (k: string) => legal[k] ? <a href={'#/legal/' + k} target="_blank" rel="noopener">{t('auth.' + k)}</a> : t('auth.' + k)
  return (
    <label className="small check-line"><input type="checkbox" checked={checked} onChange={e => onChange(e.target.checked)} required />
      <span>{t('auth.accept_prefix')} {link('terms')}{t('auth.and')}{link('privacy')}{t('auth.and')}{link('aup')}</span></label>
  )
}

export function AuthScreen({ brand, onDone, initial, userURL }: { brand: Brand; onDone: () => void; userURL?: string; initial?: 'login' | 'signup' | 'forgot' }) {
  const portal = usePortal()
  const [mode, setMode] = useState<'login' | 'signup' | 'forgot'>(initial || 'login')
  const oauthErr = hashParams().get('oauth_error')
  const [err, setErr] = useState(oauthErr ? t('err.' + oauthErr) : '')
  const [info, setInfo] = useState('')
  const [busy, setBusy] = useState(false)
  const [u, setU] = useState('')
  const [p, setP] = useState('')
  const [p2, setP2] = useState('')
  const [name, setName] = useState('')
  const [country, setCountry] = useState('')
  const [accept, setAccept] = useState(false)
  const [marketing, setMarketing] = useState(false)
  useEffect(() => { if (!country) setCountry(guessCountry(portal.country)) }, [portal.country])
  useEffect(() => { if (oauthErr) history.replaceState(null, '', location.pathname + '#/') }, [])
  const switchTo = (m: typeof mode) => { setMode(m); setErr(''); setInfo('') }

  const run = (fn: () => Promise<void>) => async (e: React.FormEvent) => {
    e.preventDefault()
    setBusy(true); setErr('')
    try { await fn() } catch (e: any) { setErr(errText(e)) } finally { setBusy(false) }
  }

  if (mode === 'forgot') return (
    <AuthShell brand={brand}>
      <form onSubmit={run(async () => { await post('/auth/forgot', { email: u, locale: getLang() }); setInfo(t('auth.forgot_sent')) })}>
        <h3>{t('auth.forgot_title')}</h3>
        <p className="muted small">{t('auth.forgot_desc')}</p>
        <Field label={t('common.email')}><input type="email" value={u} onChange={e => setU(e.target.value)} autoFocus required /></Field>
        <ErrorBox error={err} />
        {info ? <div className="alert ok">{info}</div> : <button className="primary block" disabled={busy}>{t('auth.send_link')}</button>}
        <p className="center small"><a href="#" onClick={e => { e.preventDefault(); switchTo('login') }}>{t('auth.back_to_login')}</a></p>
      </form>
    </AuthShell>
  )

  if (mode === 'signup') return (
    <AuthShell brand={brand}>
      <h3 className="center">{t('auth.signup_title')}</h3>
      <OAuthButtons providers={portal.providers} />
      {portal.providers.length > 0 && <p className="hint center">{t('auth.oauth_note')}</p>}
      {portal.email_signup && <>
        {portal.providers.length > 0 && <Divider />}
        <form onSubmit={run(async () => {
          if (p !== p2) throw new Error(t('auth.pw_mismatch'))
          await post('/auth/signup', { email: u, password: p, name, country, accept, marketing, locale: getLang() })
          onDone()
        })}>
          <Field label={t('common.email')}><input type="email" value={u} onChange={e => setU(e.target.value)} required autoComplete="email" /></Field>
          <Field label={t('common.name') + ' (' + t('common.optional') + ')'}><input value={name} onChange={e => setName(e.target.value)} autoComplete="name" /></Field>
          <Field label={t('common.password')} hint={t('auth.pw_hint')}><input type="password" value={p} onChange={e => setP(e.target.value)} required minLength={8} autoComplete="new-password" /></Field>
          <Field label={t('common.confirm_password')}><input type="password" value={p2} onChange={e => setP2(e.target.value)} required autoComplete="new-password" /></Field>
          <Field label={t('common.country')}><CountrySelect value={country} onChange={setCountry} blocked={portal.blocked} /></Field>
          <TermsCheck checked={accept} onChange={setAccept} legal={portal.legal} />
          <label className="small check-line"><input type="checkbox" checked={marketing} onChange={e => setMarketing(e.target.checked)} /><span>{t('auth.marketing')}</span></label>
          <ErrorBox error={err} />
          <button className="primary block" disabled={busy || !accept}>{busy ? t('auth.signing_up') : t('auth.signup')}</button>
        </form>
      </>}
      {!portal.email_signup && <ErrorBox error={err} />}
      <p className="center small">{t('auth.have_account')} <a href="#" onClick={e => { e.preventDefault(); switchTo('login') }}>{t('auth.login')}</a></p>
    </AuthShell>
  )

  return (
    <AuthShell brand={brand} notice>
      {userURL && <p className="center small muted">{t('auth.admin_only')} <a href={userURL}>{t('auth.go_user_site')}</a></p>}
      <form onSubmit={run(async () => { await post('/auth/login', { username: u, password: p }); onDone() })}>
        <Field label={t('auth.username_or_email')}><input value={u} onChange={e => setU(e.target.value)} autoFocus required autoComplete="username" /></Field>
        <Field label={t('common.password')}><input type="password" value={p} onChange={e => setP(e.target.value)} required autoComplete="current-password" /></Field>
        <ErrorBox error={err} />
        <button className="primary block" type="submit" disabled={busy}>{busy ? t('auth.logging_in') : t('auth.login')}</button>
        {portal.mail && <p className="center small"><a href="#" onClick={e => { e.preventDefault(); switchTo('forgot') }}>{t('auth.forgot')}</a></p>}
      </form>
      {portal.providers.length > 0 && <><Divider /><OAuthButtons providers={portal.providers} /></>}
      {portal.signup && <p className="center small">{t('auth.no_account')} <a href="#" onClick={e => { e.preventDefault(); switchTo('signup') }}>{t('auth.create_account')}</a></p>}
    </AuthShell>
  )
}

/** #/reset?token=… (works signed in or out) */
export function ResetScreen({ brand }: { brand: Brand }) {
  const [p, setP] = useState(''); const [p2, setP2] = useState('')
  const [err, setErr] = useState(''); const [done, setDone] = useState(false)
  const token = hashParams().get('token') || ''
  return (
    <AuthShell brand={brand}>
      <h3>{t('auth.reset_title')}</h3>
      {done ? <><div className="alert ok">{t('auth.reset_done')}</div><a className="block-link" href="#/">{t('auth.back_to_login')}</a></> :
        <form onSubmit={async e => {
          e.preventDefault()
          if (p !== p2) { setErr(t('auth.pw_mismatch')); return }
          try { await post('/auth/reset', { token, password: p }); setDone(true) } catch (e) { setErr(errText(e)) }
        }}>
          <Field label={t('auth.new_password')} hint={t('auth.pw_hint')}><input type="password" value={p} onChange={e => setP(e.target.value)} required minLength={8} autoComplete="new-password" autoFocus /></Field>
          <Field label={t('common.confirm_password')}><input type="password" value={p2} onChange={e => setP2(e.target.value)} required autoComplete="new-password" /></Field>
          <ErrorBox error={err} />
          <button className="primary block">{t('common.save')}</button>
        </form>}
    </AuthShell>
  )
}

/** #/verify?token=… */
export function VerifyScreen({ brand }: { brand: Brand }) {
  const [state, setState] = useState<'busy' | 'ok' | 'err'>('busy')
  const [err, setErr] = useState('')
  useEffect(() => {
    post('/auth/verify', { token: hashParams().get('token') || '' }).then(() => setState('ok')).catch(e => { setErr(errText(e)); setState('err') })
  }, [])
  return (
    <AuthShell brand={brand}>
      <h3>{t('auth.verify_title')}</h3>
      {state === 'busy' && <p className="muted">{t('auth.verifying')}</p>}
      {state === 'ok' && <div className="alert ok">{t('auth.verified')}</div>}
      <ErrorBox error={err} />
      {state !== 'busy' && <a className="block-link" href="#/">{t('auth.continue')}</a>}
    </AuthShell>
  )
}

/** shown after sign-in while the account still needs a country and accepted terms */
export function OnboardScreen({ brand, account, onDone }: { brand: Brand; account: any; onDone: () => void }) {
  const portal = usePortal()
  const [country, setCountry] = useState(account.country || '')
  const [accept, setAccept] = useState(false)
  const [marketing, setMarketing] = useState(!!account.marketing)
  const [err, setErr] = useState('')
  useEffect(() => { if (!country) setCountry(guessCountry(portal.country)) }, [portal.country])
  return (
    <AuthShell brand={brand}>
      <h3>{account.needs_terms ? t('auth.terms') : t('onboard.title')}</h3>
      <p className="muted small">{account.needs_terms ? t('onboard.terms_updated') : t('onboard.desc')}</p>
      <form onSubmit={async e => {
        e.preventDefault()
        try { await post('/account/onboard', { country, accept, marketing, locale: getLang() }); onDone() } catch (e) { setErr(errText(e)) }
      }}>
        {!account.needs_terms && <Field label={t('common.country')}><CountrySelect value={country} onChange={setCountry} blocked={portal.blocked} /></Field>}
        <TermsCheck checked={accept} onChange={setAccept} legal={portal.legal} />
        {!account.needs_terms && <label className="small check-line"><input type="checkbox" checked={marketing} onChange={e => setMarketing(e.target.checked)} /><span>{t('auth.marketing')}</span></label>}
        <ErrorBox error={err} />
        <button className="primary block" disabled={!accept}>{t('onboard.continue')}</button>
      </form>
      <p className="center small"><a href="#" onClick={async e => { e.preventDefault(); await post('/auth/logout'); location.hash = '#/'; location.reload() }}>{t('common.logout')}</a></p>
    </AuthShell>
  )
}
