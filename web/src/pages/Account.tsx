import { useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, ErrorBox, Field, useLoad, useToast } from '../ui'
import { t, useLang, LangPicker, countryName, errText, type Lang } from '../i18n'
import { usePortal } from './Auth'
import { applyTheme } from '../App'

const PROVIDER_NAMES: Record<string, string> = { google: 'Google', github: 'GitHub', line: 'LINE' }

export default function Account() {
  useLang()
  const toast = useToast()
  const portal = usePortal()
  const { data: ac, error, reload } = useLoad(() => get('/account'), [])
  const [name, setName] = useState<string | null>(null)
  const [email, setEmail] = useState<string | null>(null)
  const [pw, setPw] = useState('')
  const [confirm, setConfirm] = useState('')
  const [err, setErr] = useState('')
  const [theme, setTheme] = useState(localStorage.getItem('odk_theme') || 'auto')
  if (!ac) return <div><h1>{t('account.title')}</h1><ErrorBox error={error} /></div>
  const linked = new Set((ac.identities || []).map((i: any) => i.provider))
  const linkedMsg = new URLSearchParams(location.hash.split('?')[1] || '').get('linked')
  const act = async (fn: () => Promise<any>, ok?: string) => {
    setErr('')
    try { await fn(); if (ok) toast(ok); reload() } catch (e) { setErr(errText(e)) }
  }
  return (
    <div>
      <h1>{t('account.title')}</h1>
      {linkedMsg && <div className="alert ok">{PROVIDER_NAMES[linkedMsg] || linkedMsg} · {t('account.linked')}</div>}
      <ErrorBox error={err} />
      <div className="grid2">
        <div className="card">
          <h3>{t('account.profile')}</h3>
          <Field label={t('account.display_name')}>
            <div className="row gap-s"><input value={name ?? ac.display_name} onChange={e => setName(e.target.value)} />
              <button disabled={name === null} onClick={() => act(() => put('/account', { display_name: name }), t('common.saved'))}>{t('common.save')}</button></div>
          </Field>
          <Field label={t('common.email')} hint={email !== null ? t('account.change_email_hint') : undefined}>
            <div className="row gap-s"><input type="email" value={email ?? ac.email} onChange={e => setEmail(e.target.value)} />
              <button disabled={email === null || email === ac.email} onClick={() => act(async () => { await put('/account', { email }); setEmail(null) }, t('verify.sent'))}>{t('common.save')}</button></div>
          </Field>
          {ac.email && <div className="row gap-s small">
            {ac.email_verified ? <Badge kind="ok">{t('account.verified')}</Badge> : <><Badge kind="warn">{t('account.unverified')}</Badge>
              <button className="small" onClick={() => act(() => post('/account/verify/resend'), t('verify.sent'))}>{t('verify.resend')}</button></>}
          </div>}
          {ac.country && <p className="small muted">{t('common.country')}: {countryName(ac.country)}</p>}
        </div>
        <div className="card">
          <h3>{t('account.preferences')}</h3>
          <Field label={t('common.language')}><LangPicker onChange={(l: Lang) => put('/account', { locale: l }).catch(() => {})} /></Field>
          <Field label={t('common.theme')}>
            <select value={theme} onChange={e => { setTheme(e.target.value); localStorage.setItem('odk_theme', e.target.value); applyTheme(e.target.value as any) }}>
              <option value="auto">{t('common.theme_auto')}</option><option value="light">{t('common.theme_light')}</option><option value="dark">{t('common.theme_dark')}</option>
            </select>
          </Field>
        </div>
      </div>
      <div className="card">
        <h3>{t('account.signin')}</h3>
        <div className="row between signin-row">
          <span>{t('common.password')} · <span className="muted">{ac.has_password ? t('account.password_set') : t('account.password_none')}</span></span>
          {!ac.has_password && <div className="row gap-s"><input type="password" placeholder={t('auth.pw_hint')} value={pw} onChange={e => setPw(e.target.value)} style={{ width: 200 }} autoComplete="new-password" />
            <button onClick={() => act(async () => { await post('/account/password', { password: pw }); setPw('') }, t('common.saved'))}>{t('account.set_password')}</button></div>}
        </div>
        {['google', 'github', 'line'].filter(p => linked.has(p) || portal.providers.includes(p)).map(p => {
          const id = (ac.identities || []).find((i: any) => i.provider === p)
          return <div key={p} className="row between signin-row">
            <span>{PROVIDER_NAMES[p]} {id && <span className="muted">· {id.email || id.name} · {fmtTime(id.created_at)}</span>}</span>
            {id ? <button className="small ghost danger" onClick={() => act(() => del('/account/identities/' + p))}>{t('account.unlink')}</button>
              : <a className="button small" href={`/panel/api/auth/oauth/${p}/start?mode=link`}>{t('account.link')}</a>}
          </div>
        })}
      </div>
      <div className="card">
        <h3>{t('account.privacy')}</h3>
        {ac.terms_at > 0 && <p className="small muted">{t('account.terms_accepted', { v: ac.terms_version, date: new Date(ac.terms_at * 1000).toLocaleDateString() })}</p>}
        {ac.source && <label className="small check-line"><input type="checkbox" checked={ac.marketing} onChange={e => act(() => put('/account', { marketing: e.target.checked }), t('common.saved'))} /><span>{t('auth.marketing')}</span></label>}
        <div className="row between signin-row">
          <span>{t('account.export')}<div className="hint">{t('account.export_desc')}</div></span>
          <a className="button small" href="/panel/api/account/export" download>{t('account.export')}</a>
        </div>
        {ac.source && <div className="danger-zone">
          <b>{t('account.delete')}</b>
          <p className="hint">{t('account.delete_desc')}</p>
          <div className="row gap-s"><input value={confirm} onChange={e => setConfirm(e.target.value)} placeholder={t('account.delete_confirm', { name: ac.username })} />
            <button className="danger" disabled={confirm !== ac.username} onClick={() => act(async () => {
              await post('/account/delete', { confirm }); toast(t('account.deleted')); setTimeout(() => { location.hash = '#/'; location.reload() }, 1500)
            })}>{t('account.delete')}</button></div>
        </div>}
      </div>
    </div>
  )
}
