import { useEffect, useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import type { Me } from '../App'
import { canChat } from './Playground'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import { errText, t, useLang } from '../i18n'
import TelegramGroup from './TelegramGroup'

export type TgLink = any
export const isGroup = (l: TgLink) => l.chat_type === 'group' || l.chat_type === 'supergroup'
export const linkPath = (l: TgLink) => `/telegram/${l.bot_id ? 'bot-links' : 'links'}/${l.id}`
export const linkKey = (l: TgLink) => (l.bot_id ? 'b' : 's') + l.id
export const linkName = (l: TgLink) => l.label || l.tg_name || t('tg.tg_account')

const groupParam = () => new URLSearchParams(location.hash.split('?')[1] || '').get('group') || ''

export default function Telegram({ me }: { me: Me }) {
  useLang()
  const toast = useToast()
  const isAdmin = me.role === 'admin'
  const [group, setGroup] = useState(groupParam)
  const [all, setAll] = useState(false)
  const d = useLoad(() => get('/telegram/links' + (all ? '?all=1' : '')), [all], 5000)
  const b = useLoad(() => get('/telegram/bots'), [], 10000)
  const models = useLoad(() => get('/models/all'), [])
  const [bind, setBind] = useState<any>(null)
  const [edit, setEdit] = useState<TgLink>(null)
  const [adding, setAdding] = useState(false)
  const chatModels: string[] = (models.data?.models || []).filter(canChat).map((m: any) => m.name)

  useEffect(() => {
    const on = () => setGroup(groupParam())
    window.addEventListener('hashchange', on)
    return () => window.removeEventListener('hashchange', on)
  }, [])

  // close the bind dialog once the new chat shows up
  const links: TgLink[] = d.data?.links || []
  const keys = links.map(l => linkKey(l) + l.created_at).join()
  useEffect(() => {
    if (!bind) return
    const added = links.find(l => !bind.before.includes(linkKey(l)) && l.bot_id === bind.bot)
    if (added) { setBind(null); toast(t('tg.bound')); if (isGroup(added)) location.hash = '#/telegram?group=' + linkKey(added) }
  }, [keys]) // eslint-disable-line

  if (!d.data || !b.data) return <div><h1>Telegram</h1><ErrorBox error={d.error || b.error} /></div>

  const bots: any[] = b.data.bots
  const mine = links.filter(l => l.user_id === me.id)
  if (group) {
    const link = mine.find(l => linkKey(l) === group && isGroup(l))
    const botName = link?.bot_id ? bots.find(x => x.id === link.bot_id)?.username : d.data.bot_name
    return <TelegramGroup key={group} link={link} bot={botName || ''} others={mine.filter(l => isGroup(l) && l !== link)} chatModels={chatModels} isAdmin={isAdmin} onSaved={d.reload} />
  }

  const startBind = async (bot: number, kind: 'group' | 'private') => {
    try {
      const code = await post('/telegram/bind-code?bot=' + bot)
      setBind({ ...code, bot, kind, before: links.map(linkKey) })
    } catch (e: any) { toast(errText(e), 'err') }
  }
  const call = async (f: () => Promise<any>, ok?: string) => {
    try { await f(); if (ok) toast(ok) } catch (e: any) { toast(errText(e), 'err') }
    b.reload(); d.reload()
  }
  const botOf = (l: TgLink) => {
    if (!l.bot_id) return d.data.bot_name ? '@' + d.data.bot_name : '—'
    const x = bots.find(x => x.id === l.bot_id)
    return x ? '@' + x.username : '#' + l.bot_id
  }
  const off = (l: TgLink) => !l.bot_id && d.data.shared_off
  const summary = (l: TgLink) => {
    const r = l.rules
    if (!r) return ''
    if (r.other === 'all') return t('tg.s_all')
    const p = [r.mention && t('tg.s_mention'), r.reply && t('tg.s_reply'), r.keywords.length > 0 && t('tg.s_keywords', { n: r.keywords.length }), r.other === 'questions' && t('tg.s_questions')].filter(Boolean)
    return p.join(' · ') || t('tg.s_none')
  }
  const table = (rows: TgLink[], groups: boolean) => (
    <div className="table-wrap"><table>
      <thead><tr>{all && <th>{t('tg.user')}</th>}<th>{t('tg.name')}</th><th>{t('tg.bot')}</th>{groups && <th>{t('tg.answers')}</th>}<th>{t('tg.model')}</th><th>{t('tg.status')}</th><th>{t('tg.created')}</th><th></th></tr></thead>
      <tbody>{rows.map(l => (
        <tr key={linkKey(l)}>
          {all && <td className="small">#{l.user_id}</td>}
          <td style={{ minWidth: 110 }}><b>{linkName(l)}</b>{l.tg_username ? <div className="muted small">@{l.tg_username}</div> : l.label && l.tg_name && l.label !== l.tg_name && <div className="muted small">{l.tg_name}</div>}</td>
          <td className="small">{botOf(l)}</td>
          {groups && <td className="small">{summary(l)}{l.rules?.who !== 'all' && <div className="muted">{t('tr.w_' + l.rules?.who)}</div>}</td>}
          <td className="small">{l.model || <span className="muted">{t('tg.auto')}</span>}</td>
          <td>{off(l) ? null : l.enabled ? <Badge kind="ok">{t('tg.enabled')}</Badge> : <Badge kind="muted">{t('tg.disabled')}</Badge>}{off(l) && <div className="err-text small">{t('err.tg_shared_off')}</div>}{l.alerts && <> <Badge kind="warn">{t('tg.alerts')}</Badge></>}</td>
          <td className="small nowrap">{fmtTime(l.created_at)}</td>
          <td className="nowrap">
            {l.user_id === me.id && <>
              {groups ? <a className="btn small" href={'#/telegram?group=' + linkKey(l)}>{t('tg.rules')}</a>
                : <button className="ghost small" onClick={() => setEdit({ ...l })}>{t('tg.settings')}</button>}
              {!off(l) && <button className="ghost small" onClick={() => call(() => post(linkPath(l) + '/test'), t('tg.test_sent'))}>{t('tg.test')}</button>}
              <button className="ghost small danger" onClick={() => { if (confirm(t('tg.unbind_confirm', { name: linkName(l) }))) call(() => del(linkPath(l))) }}>{t('tg.unbind')}</button>
            </>}
          </td>
        </tr>
      ))}</tbody>
    </table></div>
  )
  const groups = links.filter(isGroup), accounts = links.filter(l => !isGroup(l))
  const bindButtons = (id: number) => <>
    <button className="small" onClick={() => startBind(id, 'group')}>{t('tg.bind_group')}</button>
    <button className="small" onClick={() => startBind(id, 'private')}>{t('tg.bind_private')}</button>
  </>
  return (
    <div>
      <div className="row between wrap"><h1>Telegram</h1>
        {isAdmin && <label className="small"><input type="checkbox" checked={all} onChange={e => setAll(e.target.checked)} /> {t('tg.show_all')}</label>}
      </div>
      <p className="muted small">{t('tg.intro')}</p>
      <div className="card">
        <div className="row between wrap"><h3>{t('tg.bots')}</h3>
          {b.data.allowed && bots.length < b.data.max && <button className="primary small" onClick={() => setAdding(true)}>{t('tg.add_bot')}</button>}
        </div>
        {!d.data.bot_ready && bots.length === 0 && <Empty>{t(b.data.allowed ? 'tg.no_bots' : 'tg.no_bots_off')}</Empty>}
        {d.data.bot_ready && <div className="tg-bot">
          <div><b>@{d.data.bot_name}</b> <Badge kind="muted">{t('tg.shared')}</Badge></div>
          <div className="row gap-s wrap">{bindButtons(0)}</div>
        </div>}
        {bots.map(x => (
          <div className="tg-bot" key={x.id}>
            <div>
              <b>@{x.username}</b> <Badge kind="info">{t('tg.mine')}</Badge>{' '}
              {!x.enabled || !b.data.allowed ? <Badge kind="muted">{t('tg.disabled')}</Badge> : x.error ? <Badge kind="err">!</Badge> : <Badge kind={x.running ? 'ok' : 'warn'}>{t(x.running ? 'tg.running' : 'tg.starting')}</Badge>}
              {x.enabled && x.error && <div className="err-text small">{t('err.tg_' + x.error)}</div>}
              {!b.data.allowed && <div className="err-text small">{t('err.tg_own_off')}</div>}
            </div>
            <div className="row gap-s wrap">
              {x.enabled && b.data.allowed && bindButtons(x.id)}
              {b.data.allowed && <button className="ghost small" onClick={() => setAdding(true)}>{t('tg.new_token')}</button>}
              <button className="ghost small" onClick={() => call(() => put('/telegram/bots/' + x.id, { enabled: !x.enabled }))}>{t(x.enabled ? 'tg.turn_off' : 'tg.turn_on')}</button>
              <button className="ghost small danger" onClick={() => { if (confirm(t('tg.delete_bot', { bot: x.username }))) call(() => del('/telegram/bots/' + x.id)) }}>{t('tg.delete')}</button>
            </div>
          </div>
        ))}
        {isAdmin && !d.data.bot_ready && <p className="muted small">{t('tg.shared_admin')}</p>}
      </div>
      <div className="card"><h3>{t('tg.groups')}</h3>{groups.length ? table(groups, true) : <Empty>{t('tg.no_groups')}</Empty>}</div>
      <div className="card"><h3>{t('tg.accounts')}</h3>{accounts.length ? table(accounts, false) : <Empty>{t('tg.no_accounts')}</Empty>}
        <p className="muted small">{t('tg.commands')}{isAdmin ? t('tg.cmd_status') : ''}</p>
      </div>

      {adding && <AddBot onClose={() => setAdding(false)} onDone={name => { setAdding(false); toast(t('tg.add_ok', { bot: name })); b.reload() }} />}
      {bind && (bind.kind === 'group' ? (
        <Modal title={t('tg.bg_title', { bot: bind.bot_name })} onClose={() => setBind(null)}>
          <p className="small">{t('tg.bg_1')}</p>
          <p style={{ wordBreak: 'break-all' }}><a href={bind.group_link} target="_blank" rel="noreferrer">{bind.group_link}</a> <Copy text={bind.group_link} /></p>
          <p className="small">{t('tg.bg_2')}</p>
          <pre className="log">/bind@{bind.bot_name} {bind.code}</pre><Copy text={`/bind@${bind.bot_name} ${bind.code}`} />
          <p className="muted small">{t('tg.code_note')}</p>
        </Modal>
      ) : (
        <Modal title={t('tg.bp_title', { bot: bind.bot_name })} onClose={() => setBind(null)}>
          <p className="small">{t('tg.bp_1')}</p>
          <p style={{ wordBreak: 'break-all' }}><a href={bind.link} target="_blank" rel="noreferrer">{bind.link}</a> <Copy text={bind.link} /></p>
          <p className="small">{t('tg.bp_2')}</p>
          <pre className="log">/bind {bind.code}</pre><Copy text={'/bind ' + bind.code} />
          <p className="muted small">{t('tg.code_note')}</p>
        </Modal>
      ))}
      {edit && (
        <Modal title={t('tg.edit_title', { name: linkName(edit) })} onClose={() => setEdit(null)} wide>
          <LinkBasics link={edit} set={v => setEdit({ ...edit, ...v })} chatModels={chatModels} isAdmin={isAdmin} />
          <div className="row gap-s" style={{ marginTop: 12 }}>
            <button className="primary" onClick={async () => {
              try { await put(linkPath(edit), edit); toast(t('tg.saved')); setEdit(null); d.reload() } catch (e: any) { toast(errText(e), 'err') }
            }}>{t('tg.save')}</button>
          </div>
        </Modal>
      )}
    </div>
  )
}

/** Name, model, prompt and switches: the same for accounts and groups. */
export function LinkBasics({ link, set, chatModels, isAdmin }: { link: TgLink; set: (v: any) => void; chatModels: string[]; isAdmin: boolean }) {
  return <>
    <Field label={t('tg.label')}><input value={link.label} onChange={e => set({ label: e.target.value })} placeholder={t('tg.label_ph')} /></Field>
    <Field label={t('tg.model')} hint={t('tg.model_hint')}>
      <select value={link.model} onChange={e => set({ model: e.target.value })}>
        <option value="">{t('tg.auto')}</option>
        {chatModels.map(m => <option key={m} value={m}>{m}</option>)}
        {link.model && !chatModels.includes(link.model) && <option value={link.model}>{link.model}{t('tg.unavailable')}</option>}
      </select>
    </Field>
    <Field label={t('tg.prompt_label')} hint={t('tg.prompt_hint')}>
      <textarea rows={5} value={link.prompt} onChange={e => set({ prompt: e.target.value })} placeholder={t('tg.prompt_ph')} />
    </Field>
    <label className="block small"><input type="checkbox" checked={link.enabled} onChange={e => set({ enabled: e.target.checked })} /> {t('tg.enable')}</label>
    {isAdmin && <label className="block small"><input type="checkbox" checked={link.alerts} onChange={e => set({ alerts: e.target.checked })} /> {t('tg.alerts_opt')}</label>}
  </>
}

function AddBot({ onClose, onDone }: { onClose: () => void; onDone: (name: string) => void }) {
  const [token, setToken] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const save = async (takeOver = false) => {
    setBusy(true); setErr('')
    try {
      const r = await post('/telegram/bots', { token: token.trim(), take_over: takeOver })
      onDone(r.username)
    } catch (e: any) {
      setBusy(false)
      if (e?.data?.code === 'tg_webhook') { if (confirm(t('tg.take_over'))) save(true) }
      else setErr(errText(e))
    }
  }
  return (
    <Modal title={t('tg.add_bot').replace(/^＋ /, '')} onClose={onClose}>
      <form onSubmit={e => { e.preventDefault(); save() }}>
        <ol className="small"><li>{t('tg.add_1')} <a href="https://t.me/BotFather" target="_blank" rel="noreferrer">t.me/BotFather</a></li><li>{t('tg.add_2')}</li></ol>
        <Field label="Token" hint={t('tg.add_note')}><input type="password" autoComplete="off" autoFocus value={token} onChange={e => setToken(e.target.value)} placeholder="123456789:AA…" /></Field>
        <ErrorBox error={err} />
        <button className="primary" disabled={busy || !token.trim()}>{t('tg.save')}</button>
      </form>
    </Modal>
  )
}
