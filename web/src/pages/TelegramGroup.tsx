import { useEffect, useState } from 'react'
import { post, put } from '../api'
import { Badge, ErrorBox, Field, useToast } from '../ui'
import { errText, t } from '../i18n'
import { LinkBasics, linkKey, linkName, linkPath, type TgLink } from './Telegram'

const lines = (s: string) => s.split('\n').map(x => x.trim()).filter(Boolean)
const OTHER = ['ignore', 'context', 'questions', 'all']

/** Rules page of one group. */
export default function TelegramGroup({ link, bot, others, chatModels, isAdmin, onSaved }: { link?: TgLink; bot: string; others: TgLink[]; chatModels: string[]; isAdmin: boolean; onSaved: () => void }) {
  const toast = useToast()
  const [l, setL] = useState<TgLink>(link)
  const [dirty, setDirty] = useState(false)
  const [busy, setBusy] = useState(false)
  const [lists, setLists] = useState(() => toLists(link?.rules))
  const [check, setCheck] = useState<any>(null)
  const [checkErr, setCheckErr] = useState('')

  const runCheck = async () => {
    setCheck(null); setCheckErr('')
    try { setCheck(await post(linkPath(link) + '/check')) } catch (e: any) { setCheckErr(errText(e)) }
  }
  useEffect(() => { if (link) runCheck() }, []) // eslint-disable-line
  useEffect(() => {
    if (!dirty) return
    const on = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener('beforeunload', on)
    return () => window.removeEventListener('beforeunload', on)
  }, [dirty])

  const back = <p><a href="#/telegram">{t('tr.back')}</a></p>
  if (!link || !l) return <div>{back}<div className="alert warn">{t('tr.gone')}</div></div>

  const r = l.rules
  const change = (v: any) => { setL({ ...l, ...v }); setDirty(true) }
  const set = (v: any) => change({ rules: { ...r, ...v } })
  const list = (k: keyof ReturnType<typeof toLists>) => ({ value: lists[k], onChange: (e: any) => { setLists({ ...lists, [k]: e.target.value }); setDirty(true) } })
  const rules = { ...r, keywords: lines(lists.keywords), block_words: lines(lists.block_words), block_users: lines(lists.block_users) }
  const box = (k: string, label: string) => <label className="block small"><input type="checkbox" checked={r[k]} onChange={e => set({ [k]: e.target.checked })} /> {label}</label>
  const num = (k: string, label: string, max: number, hint?: string) => <Field label={label} hint={hint}><input type="number" min={0} max={max} value={r[k]} onChange={e => set({ [k]: Math.max(0, Math.min(max, Math.floor(+e.target.value || 0))) })} /></Field>
  const text = (k: string, label: string, ph: string) => <Field label={label} hint={t('tr.empty_silent')}><input value={r[k]} maxLength={1000} placeholder={ph} onChange={e => set({ [k]: e.target.value })} /></Field>
  const needAll = r.other !== 'ignore' || rules.keywords.length > 0

  const save = async () => {
    setBusy(true)
    try { await put(linkPath(l), { ...l, rules }); setDirty(false); toast(t('tg.saved')); onSaved() } catch (e: any) { toast(errText(e), 'err') } finally { setBusy(false) }
  }
  return (
    <div style={{ maxWidth: 860 }}>
      {back}
      <div className="row between wrap"><h1>{t('tr.title', { name: linkName(link) })}</h1>
        {others.length > 0 && <select className="small" value="" onChange={e => { const o = others.find(x => linkKey(x) === e.target.value); if (o) { change({ rules: { ...o.rules } }); setLists(toLists(o.rules)) } }}>
          <option value="">{t('tr.copy')}</option>
          {others.map(o => <option key={linkKey(o)} value={linkKey(o)}>{linkName(o)}</option>)}
        </select>}
      </div>
      <div className={'alert small ' + (checkErr || check && !check.in_group ? 'err' : check && !check.sees_all && needAll ? 'warn' : 'info')}>
        @{bot} · {checkErr || (!check ? t('tr.checking') : !check.in_group ? t('tr.not_in') : check.sees_all ? t('tr.sees_all') : t('tr.sees_some') + (needAll ? ' ' + t('tr.need_all') : ''))}
        {(check || checkErr) && <> <button className="ghost small" onClick={runCheck}>{t('tr.recheck')}</button></>}
      </div>

      <div className="card"><h3>{t('tr.when')}</h3>
        {box('mention', t('tr.mention', { bot }))}
        {box('reply', t('tr.reply'))}
        <Field label={t('tr.keywords')} hint={t('tr.per_line')}><textarea rows={3} placeholder={t('tr.keywords_ph')} {...list('keywords')} /></Field>
      </div>

      <div className="card"><h3>{t('tr.other')}</h3>
        {OTHER.map(o => <label key={o} className="tg-opt"><input type="radio" name="other" checked={r.other === o} onChange={() => set({ other: o })} /><span>{t('tr.o_' + o)}<span className="hint">{t('tr.o_' + o + '_h')}</span></span></label>)}
        {(r.other === 'questions' || r.other === 'all' || rules.keywords.length > 0) && <div className="sub-card" style={{ marginTop: 10 }}>
          <b className="small">{t('tr.except')}</b>
          <div>
            {box('skip_forward', t('tr.x_forward'))}
            {box('skip_others', t('tr.x_others'))}
            {box('skip_links', t('tr.x_links'))}
          </div>
          {num('min_len', t('tr.x_min'), 1000)}
        </div>}
        <h4>{t('tr.media')}</h4>
        {box('caption', t('tr.caption'))}
        {text('media_reply', t('tr.media_reply'), t('tr.media_ph'))}
      </div>

      <div className="card"><h3>{t('tr.never')}</h3>
        <div className="grid-2">
          <Field label={t('tr.block_words')} hint={t('tr.per_line')}><textarea rows={3} {...list('block_words')} /></Field>
          <Field label={t('tr.block_users')} hint={t('tr.block_users_h')}><textarea rows={3} placeholder="@name" {...list('block_users')} /></Field>
        </div>
        {text('block_reply', t('tr.block_reply'), t('tr.block_ph'))}
      </div>

      <div className="card"><h3>{t('tr.who')}</h3>
        <div className="grid-2">
          <Field label={t('tr.who_l')}><select value={r.who} onChange={e => set({ who: e.target.value })}>{['all', 'admins', 'owner'].map(w => <option key={w} value={w}>{t('tr.w_' + w)}</option>)}</select></Field>
          <Field label={t('tr.cmds')} hint={t('tr.cmds_h')}><select value={r.commands} onChange={e => set({ commands: e.target.value })}><option value="all">{t('tr.c_all')}</option><option value="owner">{t('tr.w_owner')}</option></select></Field>
          {num('user_hour', t('tr.user_hour'), 10000, t('tr.user_hour_h'))}
          {num('group_day', t('tr.group_day'), 10000)}
        </div>
        {text('limit_reply', t('tr.limit_reply'), t('tr.limit_ph'))}
      </div>

      <div className="card"><h3>{t('tr.basic')}</h3>
        <LinkBasics link={l} set={change} chatModels={chatModels} isAdmin={isAdmin} />
        <h4>{t('tr.style')}</h4>
        {box('quote', t('tr.quote'))}
        {box('footer', t('tr.footer'))}
        <p className="muted small">{t('tg.group_note')}</p>
      </div>

      <TryRules rules={rules} />

      <div className="sticky-save row gap-s">
        <button className="primary" disabled={busy || !dirty} onClick={save}>{t('tg.save')}</button>
        {dirty && <span className="muted small">{t('tr.unsaved')}</span>}
      </div>
    </div>
  )
}

const toLists = (r: any) => ({ keywords: (r?.keywords || []).join('\n'), block_words: (r?.block_words || []).join('\n'), block_users: (r?.block_users || []).join('\n') })

function TryRules({ rules }: { rules: any }) {
  const [text, setText] = useState('')
  const [kind, setKind] = useState('plain')
  const [media, setMedia] = useState(false)
  const [res, setRes] = useState<any>(null)
  const [err, setErr] = useState('')
  const key = JSON.stringify([rules, text, kind, media])
  useEffect(() => {
    if (!text.trim() && !media) { setRes(null); return }
    let stale = false
    const timer = setTimeout(async () => {
      try { const d = await post('/telegram/rules/try', { rules, text, kind, media }); if (!stale) { setRes(d); setErr('') } } catch (e: any) { if (!stale) { setRes(null); setErr(errText(e)) } }
    }, 300)
    return () => { stale = true; clearTimeout(timer) }
  }, [key]) // eslint-disable-line
  return (
    <div className="card"><h3>{t('tr.try')}</h3>
      <p className="muted small">{t('tr.try_h')}</p>
      <div className="row gap-s wrap">
        <input style={{ flex: '1 1 240px' }} value={text} onChange={e => setText(e.target.value)} placeholder={t('tr.try_ph')} />
        <select value={kind} onChange={e => setKind(e.target.value)}>{['plain', 'mention', 'reply', 'to_someone', 'forward'].map(k => <option key={k} value={k}>{t('tr.k_' + k)}</option>)}</select>
        <label className="small"><input type="checkbox" checked={media} onChange={e => setMedia(e.target.checked)} /> {t('tr.with_media')}</label>
      </div>
      <ErrorBox error={err} />
      {res && <p><Badge kind={res.action === 'answer' ? 'ok' : res.action === 'ignore' ? 'muted' : 'info'}>{t('tr.a_' + res.action, { text: res.reply || '' })}</Badge> <span className="muted small">{t('tr.y_' + res.why)}</span></p>}
    </div>
  )
}
