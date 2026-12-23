import { useState } from 'react'
import { get, del, fmtNum, fmtTime } from '../api'
import { Badge, Empty, useLoad, useToast } from '../ui'
import type { Me } from '../App'
import { t, useLang } from '../i18n'

function Bars({ rows }: { rows: any[] }) {
  const max = Math.max(1, ...rows.map(r => r.prompt_tokens + r.completion_tokens))
  if (rows.length === 0) return <Empty>{t('usage.no_usage')}</Empty>
  return (
    <div className="bars">
      {rows.map(r => {
        const total = r.prompt_tokens + r.completion_tokens
        return (
          <div key={r.label} className="bar-col" title={t('usage.bar_tip', { label: r.label, r: r.requests, p: r.prompt_tokens, c: r.completion_tokens })}>
            <div className="bar-stack" style={{ height: (total / max) * 100 + '%' }}>
              <div className="bar-out" style={{ flex: r.completion_tokens || 0 }} />
              <div className="bar-in" style={{ flex: r.prompt_tokens || 0 }} />
            </div>
            <div className="bar-label">{r.label.slice(5)}</div>
          </div>
        )
      })}
    </div>
  )
}

function Table({ rows, title }: { rows: any[]; title: string }) {
  return (
    <div className="card">
      <h3>{title}</h3>
      {rows.length === 0 ? <Empty>{t('usage.no_data')}</Empty> : (
        <table>
          <thead><tr><th>{t('usage.name')}</th><th className="num">{t('usage.requests')}</th><th className="num">{t('usage.in_tokens')}</th><th className="num">{t('usage.out_tokens')}</th><th className="num">{t('usage.total')}</th></tr></thead>
          <tbody>{rows.map(r => (
            <tr key={r.label}><td>{r.label}</td><td className="num">{fmtNum(r.requests)}</td><td className="num">{fmtNum(r.prompt_tokens)}</td><td className="num">{fmtNum(r.completion_tokens)}</td><td className="num"><b>{fmtNum(r.prompt_tokens + r.completion_tokens)}</b></td></tr>
          ))}</tbody>
        </table>
      )}
    </div>
  )
}

export default function Usage({ me }: { me: Me }) {
  useLang()
  const [days, setDays] = useState(30)
  const [tab, setTab] = useState<'usage' | 'requests' | 'audit'>('usage')
  const [onlyErr, setOnlyErr] = useState(false)
  const toast = useToast()
  const isAdmin = me.role === 'admin'
  const clear = async (path: string, what: string, reload: () => void) => {
    if (!confirm(t('usage.clear_confirm', { what }))) return
    try { const r = await del(path); toast(t('usage.cleared', { n: r.deleted })); reload() } catch (e: any) { toast(e.message, 'err') }
  }
  const u = useLoad(() => get(`/usage?days=${days}`), [days])
  const logs = useLoad(() => (tab === 'requests' ? get<any[]>('/logs/requests?limit=300' + (onlyErr ? '&status=error' : '')) : Promise.resolve([])), [tab, onlyErr], tab === 'requests' ? 5000 : 0)
  const audit = useLoad(() => (tab === 'audit' ? get<any[]>('/logs/audit') : Promise.resolve([])), [tab])
  const totals = (u.data?.by_day || []).reduce((a: any, r: any) => ({ req: a.req + r.requests, p: a.p + r.prompt_tokens, c: a.c + r.completion_tokens }), { req: 0, p: 0, c: 0 })
  return (
    <div>
      <h1>{t('usage.title')}</h1>
      <div className="tabs">
        <button className={tab === 'usage' ? 'active' : ''} onClick={() => setTab('usage')}>{t('usage.tab_usage')}</button>
        <button className={tab === 'requests' ? 'active' : ''} onClick={() => setTab('requests')}>{t('usage.tab_requests')}</button>
        {me.role === 'admin' && <button className={tab === 'audit' ? 'active' : ''} onClick={() => setTab('audit')}>{t('usage.tab_audit')}</button>}
      </div>
      {tab === 'usage' && (
        <>
          <div className="card">
            <div className="row between">
              <h3>{t('usage.summary', { d: days, r: fmtNum(totals.req), p: fmtNum(totals.p), c: fmtNum(totals.c) })}</h3>
              <div className="row gap-s">
                <select value={days} onChange={e => setDays(Number(e.target.value))}>{[7, 30, 90].map(n => <option key={n} value={n}>{t('usage.days', { n })}</option>)}</select>
                {isAdmin && <button className="ghost small danger" onClick={() => clear('/usage', t('usage.what_usage'), u.reload)}>{t('usage.clear_usage')}</button>}
              </div>
            </div>
            <Bars rows={u.data?.by_day || []} />
            <div className="legend small"><span className="dot in" /> {t('usage.input')} <span className="dot out" /> {t('usage.output')}</div>
          </div>
          <div className="grid2">
            <Table title={t('usage.by_source')} rows={u.data?.by_source || []} />
            {isAdmin && <Table title={t('usage.by_user')} rows={u.data?.by_user || []} />}
            <Table title={t('usage.by_key')} rows={u.data?.by_key || []} />
            <Table title={t('usage.by_model')} rows={u.data?.by_model || []} />
          </div>
        </>
      )}
      {tab === 'requests' && (
        <div className="card">
          <div className="row between"><h3>{t('usage.recent')}</h3><div className="row gap-s"><label className="small"><input type="checkbox" checked={onlyErr} onChange={e => setOnlyErr(e.target.checked)} /> {t('usage.only_err')}</label>{isAdmin && <button className="ghost small danger" onClick={() => clear('/logs/requests', t('usage.what_requests'), logs.reload)}>{t('usage.clear_requests')}</button>}</div></div>
          <p className="muted small">{t('usage.meta_only')}</p>
          {(logs.data || []).length === 0 ? <Empty>{t('usage.no_requests')}</Empty> : (
            <div className="table-wrap"><table>
              <thead><tr><th>{t('usage.time')}</th><th>{t('usage.key')}</th><th>IP</th><th>{t('usage.entry')}</th><th>{t('usage.path')}</th><th>{t('usage.model')}</th><th>{t('usage.status')}</th><th className="num">{t('usage.latency')}</th><th className="num">{t('usage.tokens_io')}</th></tr></thead>
              <tbody>{(logs.data || []).map(l => (
                <tr key={l.id}>
                  <td className="small">{fmtTime(l.ts)}</td><td className="small">{l.key || '-'}</td><td className="small">{l.ip}</td>
                  <td className="small">{({ tunnel: t('usage.entry_tunnel'), lan: t('usage.entry_lan'), web: t('usage.entry_web'), telegram: 'Telegram', edge: t('usage.entry_edge') } as any)[l.entry] || l.entry}</td>
                  <td className="small"><code>{l.method} {l.path}</code></td><td className="small">{l.model}{l.upstream && <div className="muted">→ {l.upstream}</div>}{l.device && <div className="muted">@ {l.device}</div>}</td>
                  <td>{l.status < 400 ? <Badge kind="ok">{l.status}</Badge> : <Badge kind="err">{l.status}</Badge>}{l.error && <div className="err-text small">{l.error}</div>}</td>
                  <td className="num small">{(l.latency_ms / 1000).toFixed(1)}s</td>
                  <td className="num small">{l.prompt_tokens} / {l.completion_tokens}</td>
                </tr>
              ))}</tbody>
            </table></div>
          )}
        </div>
      )}
      {tab === 'audit' && (
        <div className="card">
          <div className="row between"><h3>{t('usage.tab_audit')}</h3><button className="ghost small danger" onClick={() => clear('/logs/audit', t('usage.what_audit'), audit.reload)}>{t('usage.clear_audit')}</button></div>
          <div className="table-wrap"><table>
            <thead><tr><th>{t('usage.time')}</th><th>{t('usage.user')}</th><th>IP</th><th>{t('usage.action')}</th><th>{t('usage.target')}</th><th>{t('usage.detail')}</th></tr></thead>
            <tbody>{(audit.data || []).map((a, i) => (
              <tr key={i}><td className="small">{fmtTime(a.ts)}</td><td>{a.user}</td><td className="small">{a.ip}</td><td><code>{a.action}</code></td><td>{a.target}</td><td className="small muted trunc">{a.detail}</td></tr>
            ))}</tbody>
          </table></div>
        </div>
      )}
    </div>
  )
}
