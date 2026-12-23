import { useEffect, useState } from 'react'
import qrcode from 'qrcode-generator'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import type { Me } from '../App'
import { t, useLang, errText } from '../i18n'

const SCOPES: [string, string][] = [['inference', 'keys.scope_inference'], ['embed', 'keys.scope_embed'], ['models:write', 'keys.scope_models']]
const scopeShort = (k: string) => t(k).split(/[（(]/)[0].trim()

export default function Keys({ me }: { me: Me }) {
  useLang()
  const isAdmin = me.role === 'admin'
  const toast = useToast()
  const keys = useLoad(() => get<any[]>('/keys'), [])
  const [edit, setEdit] = useState<any>(null)
  const [secret, setSecret] = useState<{ key: any; secret: string } | null>(null)
  const [reveal, setReveal] = useState<any>(null)
  const ov = useLoad(() => get('/overview'), [])
  const eps = useLoad(() => get('/endpoints'), [])
  const base = eps.data?.endpoints?.[0]?.url || ov.data?.endpoints?.tunnel_url || ov.data?.endpoints?.lan_urls?.[0] || 'http://SERVER_IP:8081'
  const now = Date.now() / 1000
  const gate = keys.error && (keys as any).errorObj
  const need = keys.error && /谷歌验证器/.test(keys.error)
  if (need || gate) return (
    <div>
      <h1>{t('nav.keys')}</h1>
      <TotpGate onDone={() => { keys.reload(); eps.reload() }} />
    </div>
  )
  return (
    <div>
      <div className="row between"><h1>{t('nav.keys')}</h1><button className="primary" onClick={() => setEdit({})}>{t('keys.create')}</button></div>
      <ErrorBox error={keys.error} />
      <Endpoints data={eps.data} />
      <div className="card">
        {keys.data && keys.data.length === 0 ? <Empty>{t('keys.empty')} <code>Authorization: Bearer odk_…</code></Empty> : (
          <div className="table-wrap"><table>
            <thead><tr><th>{t('keys.col_name')}</th><th>{t('keys.col_prefix')}</th>{isAdmin && <th>{t('keys.col_owner')}</th>}<th>{t('keys.col_scopes')}</th><th>{t('keys.col_models')}</th><th>{t('keys.col_limits')}</th><th>{t('keys.col_ips')}</th><th>{t('keys.col_last')}</th><th>{t('keys.col_status')}</th><th></th></tr></thead>
            <tbody>
              {(keys.data || []).map(k => {
                const expired = k.expires_at && k.expires_at < now
                return (
                  <tr key={k.id} className={k.revoked_at ? 'dim' : ''}>
                    <td><b>{k.name}</b></td>
                    <td><code>odk_{k.prefix}_…</code></td>
                    {isAdmin && <td>{k.username}</td>}
                    <td className="small">{k.scopes.map((s: string) => { const f = SCOPES.find(x => x[0] === s); return f ? scopeShort(f[1]) : s }).join(', ')}</td>
                    <td className="small">{k.allowed_models.length ? k.allowed_models.join(', ') : <span className="muted">{t('keys.all')}</span>}{(k.system_prompt || k.user_system_prompt) && <div><Badge kind="info">{t('keys.extra_prompt')}</Badge></div>}</td>
                    <td className="small">{k.rpm_limit ? t('keys.per_min', { n: k.rpm_limit }) : t('keys.unlimited')}{k.max_concurrency ? t('keys.concurrency', { n: k.max_concurrency }) : ''}</td>
                    <td className="small">{k.ip_rules.length ? k.ip_rules.map((r: any) => r.cidr).join(', ') + (k.ip_rules[0].entry !== 'all' ? t(k.ip_rules[0].entry === 'tunnel' ? 'keys.entry_tunnel' : 'keys.entry_lan') : '') : <span className="err-text">{t('keys.no_ips')}</span>}</td>
                    <td className="small">{fmtTime(k.last_used_at)}{k.last_used_ip && <div className="muted">{k.last_used_ip}</div>}</td>
                    <td>{k.revoked_at ? <Badge kind="err">{t('keys.revoked')}</Badge> : expired ? <Badge kind="warn">{t('keys.expired')}</Badge> : <Badge kind="ok">{t('keys.active')}</Badge>}
                      {k.expires_at && !k.revoked_at && <div className="muted small">{t('keys.expires', { d: fmtTime(k.expires_at).split(' ')[0] })}</div>}</td>
                    <td className="actions">
                      {!k.revoked_at && k.can_reveal && <button className="ghost small" onClick={() => setReveal(k)}>{t('keys.reveal')}</button>}
                      {!k.revoked_at && <button className="ghost small" onClick={() => setEdit(k)}>{t('keys.edit')}</button>}
                      {!k.revoked_at && <button className="ghost small danger" onClick={async () => { if (confirm(t('keys.revoke_confirm', { name: k.name }))) { await post(`/keys/${k.id}/revoke`); toast(t('keys.revoked_toast')); keys.reload() } }}>{t('keys.revoke')}</button>}
                      {k.revoked_at && <button className="ghost small" onClick={async () => { if (confirm(t('keys.delete_confirm'))) { await del(`/keys/${k.id}`); keys.reload() } }}>{t('keys.delete')}</button>}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table></div>
        )}
      </div>
      {edit && <KeyEditor me={me} k={edit} onClose={() => setEdit(null)} onSaved={(r) => { setEdit(null); keys.reload(); if (r) setSecret(r) }} />}
      {reveal && <RevealKey k={reveal} onClose={() => setReveal(null)} />}
      {secret && (
        <Modal title={t('keys.created_title')} onClose={() => setSecret(null)} wide>
          <div className="alert warn">{t('keys.created_warn')}</div>
          <div className="secret"><code>{secret.secret}</code> <Copy text={secret.secret} /></div>
          <h4>{t('keys.try_it')}</h4>
          <pre>{`curl ${base}/v1/models -H "Authorization: Bearer ${secret.secret}"`}</pre>
          <p className="muted small">{t('keys.client_hint', { url: base + '/v1' })}</p>
        </Modal>
      )}
    </div>
  )
}

function KeyEditor({ me, k, onClose, onSaved }: { me: Me; k: any; onClose: () => void; onSaved: (r?: any) => void }) {
  const isAdmin = me.role === 'admin'
  const isNew = !k.id
  const models = useLoad(() => get('/models/all').catch(() => ({ models: [] })), [])
  const users = useLoad(() => (isAdmin ? get<any[]>('/users') : Promise.resolve([])), [])
  const [name, setName] = useState(k.name || '')
  const [scopes, setScopes] = useState<string[]>(k.scopes || ['inference', 'embed'])
  const [allModels, setAllModels] = useState(!(k.allowed_models?.length))
  const [selModels, setSelModels] = useState<string[]>(k.allowed_models || [])
  const [rpm, setRpm] = useState(String(k.rpm_limit || ''))
  const [conc, setConc] = useState(String(k.max_concurrency || ''))
  const [exp, setExp] = useState(k.expires_at ? new Date(k.expires_at * 1000).toISOString().slice(0, 10) : '')
  const [ips, setIps] = useState((k.ip_rules || []).map((r: any) => r.cidr).join('\n'))
  const [ipEntry, setIpEntry] = useState(k.ip_rules?.[0]?.entry || 'all')
  const [owner, setOwner] = useState<number>(0)
  const [prompt, setPrompt] = useState(k.system_prompt || '')
  const [code, setCode] = useState('')
  const [err, setErr] = useState('')
  const toggle = (arr: string[], v: string) => (arr.includes(v) ? arr.filter(x => x !== v) : [...arr, v])
  const save = async () => {
    setErr('')
    const body = {
      name, scopes, allowed_models: allModels ? [] : selModels,
      rpm_limit: Number(rpm) || 0, max_concurrency: Number(conc) || 0,
      expires_at: exp ? Math.floor(new Date(exp + 'T23:59:59').getTime() / 1000) : null,
      ip_whitelist: ips.split(/[\n,，\s]+/).map((s: string) => s.trim()).filter(Boolean), ip_entry: ipEntry,
      user_id: owner || undefined,
      system_prompt: prompt,
      totp_code: code,
    }
    if (!body.ip_whitelist.length) { setErr(t('keys.need_ip')); return }
    if (isNew && !/^\d{6}$/.test(code)) { setErr(t('keys.need_code')); return }
    try {
      if (isNew) onSaved(await post('/keys', body))
      else { await put(`/keys/${k.id}`, body); onSaved() }
    } catch (e: any) { setErr(errText(e)) }
  }
  return (
    <Modal title={isNew ? t('keys.new_title') : t('keys.edit_title', { name: k.name })} onClose={onClose} wide>
      <div className="grid2">
        <div>
          <Field label={t('keys.col_name')} hint={t('keys.name_hint')}><input value={name} onChange={e => setName(e.target.value)} autoFocus /></Field>
          {isAdmin && isNew && (
            <Field label={t('keys.owner')}>
              <select value={owner} onChange={e => setOwner(Number(e.target.value))}>
                <option value={0}>{t('keys.myself')}</option>
                {(users.data || []).filter(u => u.id !== me.id).map(u => <option key={u.id} value={u.id}>{u.username}</option>)}
              </select>
            </Field>
          )}
          <Field label={t('keys.col_scopes')}>
            <div className="checks">
              {SCOPES.filter(s => isAdmin || s[0] !== 'models:write').map(([v, l]) => (
                <label key={v}><input type="checkbox" checked={scopes.includes(v)} onChange={() => setScopes(toggle(scopes, v))} /> {t(l)}</label>
              ))}
            </div>
          </Field>
          <Field label={t('keys.models_label')}>
            <label><input type="checkbox" checked={allModels} onChange={e => setAllModels(e.target.checked)} /> {t('keys.all_models')}</label>
            {!allModels && (
              <div className="checks scroll">
                {(models.data?.models || []).map((m: any) => (
                  <label key={m.name}><input type="checkbox" checked={selModels.includes(m.name)} onChange={() => setSelModels(toggle(selModels, m.name))} /> {m.name}{m.title && <span className="muted"> · {m.title}</span>}</label>
                ))}
              </div>
            )}
          </Field>
        </div>
        <div>
          <div className="grid2">
            <Field label={t('keys.rpm')} hint={t('keys.blank_unlimited')}><input type="number" min={0} value={rpm} onChange={e => setRpm(e.target.value)} /></Field>
            <Field label={t('keys.max_conc')} hint={t('keys.conc_hint')}><input type="number" min={0} value={conc} onChange={e => setConc(e.target.value)} /></Field>
          </div>
          <Field label={t('keys.expiry')} hint={t('keys.never')}><input type="date" value={exp} onChange={e => setExp(e.target.value)} /></Field>
          <Field label={t('keys.ips_label')} hint={<>{t('keys.ips_hint')}<MyIP onPick={ip => setIps(ips ? ips + '\n' + ip : ip)} /></>}>
            <textarea rows={4} value={ips} onChange={e => setIps(e.target.value)} placeholder={'203.0.113.10\n198.51.100.0/24\n2001:db8::/32'} />
          </Field>
          <Field label={t('keys.entry_label')}>
            <select value={ipEntry} onChange={e => setIpEntry(e.target.value)}>
              <option value="all">{t('keys.entry_all')}</option>
              <option value="tunnel">{t('keys.entry_tunnel_only')}</option>
              <option value="lan">{t('keys.entry_lan_only')}</option>
            </select>
          </Field>
        </div>
      </div>
      <Field label={t('keys.prompt_label')} hint={<>{t('keys.prompt_hint')}{k.user_system_prompt ? t('keys.prompt_user_hint') : null}</>}>
        <textarea rows={3} value={prompt} onChange={e => setPrompt(e.target.value)} placeholder={t('keys.prompt_ph')} />
      </Field>
      {isNew && <Field label={t('keys.code_label')} hint={t('keys.code_hint')}>
        <input className="otp-input" inputMode="numeric" maxLength={6} value={code} onChange={e => setCode(e.target.value.replace(/\D/g, ''))} placeholder="000000" />
      </Field>}
      <ErrorBox error={err} />
      <button className="primary" onClick={save} disabled={!name}>{isNew ? t('keys.verify_create') : t('keys.save')}</button>
    </Modal>
  )
}

function MyIP({ onPick }: { onPick: (ip: string) => void }) {
  const [ip, setIp] = useState('')
  useEffect(() => { get('/auth/myip').then(r => setIp(r.ip)).catch(() => {}) }, [])
  if (!ip) return null
  return <> {t('keys.my_ip')} <code>{ip}</code> <button className="ghost small" type="button" onClick={() => onPick(ip)}>{t('keys.add')}</button></>
}

export function TotpGate({ onDone, reason }: { onDone: () => void; reason?: string }) {
  const st = useLoad(() => get('/auth/totp'), [])
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null)
  const [code, setCode] = useState('')
  const [err, setErr] = useState('')
  if (!st.data) return <ErrorBox error={st.error} />
  const enabled = st.data.enabled
  const submit = async () => {
    setErr('')
    try {
      if (enabled) await post('/auth/totp/verify', { code })
      else { await post('/auth/totp/enable', { code }) }
      onDone()
    } catch (e: any) { setErr(errText(e)) }
  }
  let qr = ''
  if (setup) { const q = qrcode(0, 'M'); q.addData(setup.uri); q.make(); qr = q.createSvgTag({ cellSize: 4, margin: 2, scalable: true }) }
  return (
    <div className="card" style={{ maxWidth: 560 }}>
      {enabled ? <>
        <h3>{t('keys.totp_verify_title')}</h3>
        <p className="small">{t('keys.totp_verify_desc', { what: reason || t('keys.totp_default_what') })}</p>
      </> : <>
        <h3>{t('keys.totp_bind_title')}</h3>
        <p className="small">{t('keys.totp_bind_desc')}</p>
        {!setup ? <button className="primary" onClick={async () => { try { setSetup(await post('/auth/totp/setup')) } catch (e: any) { setErr(errText(e)) } }}>{t('keys.totp_qr')}</button> : <>
          <ol className="small">
            <li>{t('keys.totp_step1')}<div className="qr" dangerouslySetInnerHTML={{ __html: qr }} /></li>
            <li>{t('keys.totp_step2')} <code>{setup.secret}</code> <Copy text={setup.secret} /></li>
            <li>{t('keys.totp_step3')}</li>
          </ol>
        </>}
      </>}
      {(enabled || setup) && <div className="row gap-s">
        <input className="otp-input" inputMode="numeric" maxLength={6} value={code} autoFocus onChange={e => setCode(e.target.value.replace(/\D/g, ''))} onKeyDown={e => { if (e.key === 'Enter' && code.length === 6) submit() }} placeholder="000000" />
        <button className="primary" disabled={code.length !== 6} onClick={submit}>{enabled ? t('keys.totp_verify') : t('keys.totp_finish')}</button>
      </div>}
      <ErrorBox error={err} />
      <p className="muted small">{t('keys.totp_lost')}</p>
    </div>
  )
}

function RevealKey({ k, onClose }: { k: any; onClose: () => void }) {
  const [code, setCode] = useState('')
  const [secret, setSecret] = useState('')
  const [err, setErr] = useState('')
  const go = async () => {
    setErr('')
    try { const r = await post(`/keys/${k.id}/reveal`, { code }); setSecret(r.secret) } catch (e: any) { setErr(errText(e)) }
  }
  return (
    <Modal title={t('keys.reveal_title', { name: k.name })} onClose={onClose}>
      {secret ? <div className="secret"><code>{secret}</code> <Copy text={secret} /></div> : <>
        <p className="small">{t('keys.reveal_desc')}</p>
        <div className="row gap-s">
          <input className="otp-input" inputMode="numeric" maxLength={6} value={code} autoFocus onChange={e => setCode(e.target.value.replace(/\D/g, ''))} onKeyDown={e => { if (e.key === 'Enter' && code.length === 6) go() }} placeholder="000000" />
          <button className="primary" disabled={code.length !== 6} onClick={go}>{t('keys.reveal_btn')}</button>
        </div>
      </>}
      <ErrorBox error={err} />
    </Modal>
  )
}

function Endpoints({ data }: { data: any }) {
  const list = data?.endpoints || []
  return (
    <div className="card">
      <h3>{t('keys.endpoints')}</h3>
      {list.length === 0 ? <p className="muted small">{t('keys.no_endpoints')} <code>http://SERVER_IP:{data?.lan_port || 8081}</code></p> : list.map((e: any) => (
        <div key={e.url} className="endpoint">
          <div className="row between wrap"><b>{e.label}</b>{e.online ? <Badge kind="ok">{t('keys.online')}</Badge> : <Badge kind="err">{t('keys.offline')}</Badge>}</div>
          <div><code>{e.url}/v1</code> <Copy text={e.url + '/v1'} /> <span className="muted small">{t('keys.openai_native')} <code>{e.url}</code></span></div>
          <div className="muted small">{e.notes}{e.models?.length ? t('keys.models_list', { m: e.models.join(', ') }) : ''}</div>
        </div>
      ))}
      <details open={list.length > 0}>
        <summary className="small">{t('keys.examples')}</summary>
        <pre className="log">{`curl ${list[0]?.url || t('keys.your_domain')}/v1/chat/completions \\
  -H "Authorization: Bearer ${t('keys.your_key')}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"qwen3:1.7b","stream":true,"messages":[{"role":"user","content":"${t('keys.hello')}"}]}'`}</pre>
        <pre className="log">{`# Python (pip install openai)
from openai import OpenAI
client = OpenAI(base_url="${list[0]?.url || t('keys.your_domain')}/v1", api_key="${t('keys.your_key')}")
r = client.chat.completions.create(model="qwen3:1.7b", messages=[{"role":"user","content":"${t('keys.hello')}"}])
print(r.choices[0].message.content)`}</pre>
        <p className="muted small">{t('keys.compat')}</p>
      </details>
      <p className="muted small">{t('keys.cf_note')}</p>
      <details>
        <summary className="small">{t('keys.async_title')}</summary>
        <p className="small">{t('keys.async_desc')}</p>
        <pre className="log">{`BASE=${list[0]?.url || t('keys.your_domain')}
# 1. submit (returns 202 at once)
curl -s $BASE/async/v1/chat/completions -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"qwen2.5:7b","messages":[{"role":"user","content":"${t('keys.async_long_text')}"}]}'
# => {"id":"job_xxx","status":"queued","poll_url":"/async/jobs/job_xxx"}

# 2. result (status: queued / running / done / error / canceled)
curl -s "$BASE/async/jobs/job_xxx?wait=60" -H "Authorization: Bearer $KEY"

# cancel: curl -X DELETE $BASE/async/jobs/job_xxx -H "Authorization: Bearer $KEY"
# my jobs: curl $BASE/async/jobs -H "Authorization: Bearer $KEY"`}</pre>
        <p className="muted small">{t('keys.async_other')}</p>
      </details>
    </div>
  )
}
