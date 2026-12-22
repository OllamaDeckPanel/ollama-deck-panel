import { useEffect, useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import type { Me } from '../App'
import { canChat } from './Playground'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import { t, useLang } from '../i18n'

export default function Telegram({ me }: { me: Me }) {
  useLang()
  const toast = useToast()
  const isAdmin = me.role === 'admin'
  const [all, setAll] = useState(false)
  const d = useLoad(() => get('/telegram/links' + (all ? '?all=1' : '')), [all], 10000)
  const models = useLoad(() => get('/models/all'), [])
  const [bind, setBind] = useState<any>(null)
  const [edit, setEdit] = useState<any>(null)
  const chatModels: string[] = (models.data?.models || []).filter(canChat).map((m: any) => m.name)

  const newCode = async () => {
    try { setBind(await post('/telegram/bind-code')) } catch (e: any) { toast(e.message, 'err') }
  }
  // close the bind dialog once the new account shows up
  const n = d.data?.links?.length || 0
  const [n0, setN0] = useState(-1)
  useEffect(() => { if (bind && n0 >= 0 && n > n0) { setBind(null); toast(t('tg.bound')) } }, [n])
  useEffect(() => { if (bind) setN0(n) }, [bind])

  if (!d.data) return <div><h1>Telegram</h1><ErrorBox error={d.error} /></div>
  const links: any[] = d.data.links
  return (
    <div>
      <div className="row between wrap"><h1>Telegram</h1>
        <div className="row gap-s">
          {isAdmin && <label className="small"><input type="checkbox" checked={all} onChange={e => setAll(e.target.checked)} /> {t('tg.show_all')}</label>}
          <button className="primary" disabled={!d.data.bot_ready} onClick={newCode}>{t('tg.bind_btn')}</button>
        </div>
      </div>
      {!d.data.bot_ready && <div className="alert warn small">{isAdmin ? t('tg.no_bot_admin') : t('tg.no_bot')}</div>}
      <div className="card">
        <p className="small">{t('tg.intro', { bot: t('tg.the_bot') + (d.data.bot_name ? ' @' + d.data.bot_name : '') })}</p>
        <p className="muted small">{t('tg.commands')}{isAdmin ? t('tg.cmd_status') : ''}</p>
      </div>
      {links.length === 0 ? <Empty>{t('tg.empty')}</Empty> : (
        <div className="card"><div className="table-wrap"><table>
          <thead><tr>{all && <th>{t('tg.user')}</th>}<th>{t('tg.name')}</th><th>{t('tg.account')}</th><th>{t('tg.model')}</th><th>{t('tg.prompt')}</th><th>{t('tg.status')}</th><th>{t('tg.created')}</th><th></th></tr></thead>
          <tbody>{links.map(l => (
            <tr key={l.id}>
              {all && <td className="small">#{l.user_id}</td>}
              <td><b>{l.label || '—'}</b></td>
              <td className="small">{(l.chat_type === 'group' || l.chat_type === 'supergroup') ? <><Badge kind="info">{t('tg.group')}</Badge> {l.tg_name}<div className="muted">{l.reply_mode === 'all' ? t('tg.reply_all') : t('tg.reply_mention')}{l.allow_all ? '' : t('tg.owner_only')}</div></> : <>{l.tg_name}{l.tg_username && <span className="muted"> @{l.tg_username}</span>}</>}</td>
              <td className="small">{l.model || <span className="muted">{t('tg.auto')}</span>}</td>
              <td className="small trunc" style={{ maxWidth: 280 }} title={l.prompt}>{l.prompt || <span className="muted">—</span>}</td>
              <td>{l.enabled ? <Badge kind="ok">{t('tg.enabled')}</Badge> : <Badge kind="muted">{t('tg.disabled')}</Badge>}{l.alerts && <> <Badge kind="warn">{t('tg.alerts')}</Badge></>}</td>
              <td className="small nowrap">{fmtTime(l.created_at)}</td>
              <td className="nowrap">
                {(!all || l.user_id === me.id) && <>
                  <button className="ghost small" onClick={() => setEdit({ ...l })}>{t('tg.settings')}</button>
                  <button className="ghost small" onClick={async () => { try { await post(`/telegram/links/${l.id}/test`); toast(t('tg.test_sent')) } catch (e: any) { toast(e.message, 'err') } }}>{t('tg.test')}</button>
                  <button className="ghost small danger" onClick={async () => { if (confirm(t('tg.unbind_confirm'))) { await del(`/telegram/links/${l.id}`); d.reload() } }}>{t('tg.unbind')}</button>
                </>}
              </td>
            </tr>
          ))}</tbody>
        </table></div></div>
      )}
      {bind && (
        <Modal title={t('tg.bind_title')} onClose={() => setBind(null)}>
          <p className="small">{t('tg.way1')}</p>
          <p><a href={bind.link} target="_blank" rel="noreferrer">{bind.link}</a> <Copy text={bind.link} /></p>
          <p className="small">{t('tg.way2', { bot: bind.bot_name })}</p>
          <pre className="log">/bind {bind.code}</pre><Copy text={'/bind ' + bind.code} />
          <h4>{t('tg.bind_group')}</h4>
          <ol className="small">
            <li>{t('tg.g1', { bot: bind.bot_name })}</li>
            <li>{t('tg.g2')} <code>/bind@{bind.bot_name} {bind.code}</code> <Copy text={`/bind@${bind.bot_name} ${bind.code}`} /></li>
            <li>{t('tg.g3', { bot: bind.bot_name })}</li>
          </ol>
          <p className="muted small">{t('tg.code_note')}</p>
        </Modal>
      )}
      {edit && (
        <Modal title={t('tg.edit_title', { name: edit.label || edit.tg_name || t('tg.tg_account') })} onClose={() => setEdit(null)} wide>
          <Field label={t('tg.label')}><input value={edit.label} onChange={e => setEdit({ ...edit, label: e.target.value })} placeholder={t('tg.label_ph')} /></Field>
          <Field label={t('tg.model')} hint={t('tg.model_hint')}>
            <select value={edit.model} onChange={e => setEdit({ ...edit, model: e.target.value })}>
              <option value="">{t('tg.auto')}</option>
              {chatModels.map(m => <option key={m} value={m}>{m}</option>)}
              {edit.model && !chatModels.includes(edit.model) && <option value={edit.model}>{edit.model}{t('tg.unavailable')}</option>}
            </select>
          </Field>
          <Field label={t('tg.prompt_label')} hint={t('tg.prompt_hint')}>
            <textarea rows={6} value={edit.prompt} onChange={e => setEdit({ ...edit, prompt: e.target.value })} placeholder={t('tg.prompt_ph')} />
          </Field>
          {(edit.chat_type === 'group' || edit.chat_type === 'supergroup') && <>
            <Field label={t('tg.when_label')} hint={t('tg.when_hint')}>
              <select value={edit.reply_mode} onChange={e => setEdit({ ...edit, reply_mode: e.target.value })}>
                <option value="mention">{t('tg.when_mention')}</option>
                <option value="all">{t('tg.when_all')}</option>
              </select>
            </Field>
            <label className="small"><input type="checkbox" checked={edit.allow_all} onChange={e => setEdit({ ...edit, allow_all: e.target.checked })} /> {t('tg.allow_all')}</label>
            <p className="muted small">{t('tg.group_note')}</p>
          </>}
          <label className="small"><input type="checkbox" checked={edit.enabled} onChange={e => setEdit({ ...edit, enabled: e.target.checked })} /> {t('tg.enable')}</label>
          {isAdmin && <div><label className="small"><input type="checkbox" checked={edit.alerts} onChange={e => setEdit({ ...edit, alerts: e.target.checked })} /> {t('tg.alerts_opt')}</label></div>}
          <div className="row gap-s" style={{ marginTop: 12 }}>
            <button className="primary" onClick={async () => {
              try { await put(`/telegram/links/${edit.id}`, edit); toast(t('tg.saved')); setEdit(null); d.reload() } catch (e: any) { toast(e.message, 'err') }
            }}>{t('tg.save')}</button>
          </div>
        </Modal>
      )}
    </div>
  )
}
