import { useState } from 'react'
import { get, fmtNum } from '../api'
import { Copy, ErrorBox, Progress, useLoad } from '../ui'
import { t, useLang, getLang } from '../i18n'

export const fmtTok = (n: number) => n >= 1e6 ? (n / 1e6).toFixed(n >= 1e8 ? 0 : 2) + 'M' : n >= 1e3 ? (n / 1e3).toFixed(1) + 'K' : String(n || 0)
const fmtDate = (ts: number) => new Date(ts * 1000).toLocaleDateString(getLang())
const usd = (n: number) => new Intl.NumberFormat(getLang(), { style: 'currency', currency: 'USD' }).format(n || 0)

export default function Home({ go }: { go: (p: string) => void }) {
  useLang()
  const { data, error } = useLoad(() => get('/home'), [], 30000)
  if (!data) return <div><h1>{t('home.title')}</h1><ErrorBox error={error} /></div>
  const p = data.plan
  const pp = data.postpaid
  const byDay: Record<string, number> = Object.fromEntries(data.days.map((d: any) => [d.date, d.tokens]))
  const days = Array.from({ length: 30 }, (_, i) => {
    const d = new Date(Date.now() - (29 - i) * 86400000)
    const k = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
    return { date: k, tokens: byDay[k] || 0 }
  })
  const max = Math.max(1, ...days.map(d => d.tokens))
  const blocked = data.blocked_code ? t('err.' + data.blocked_code) : data.blocked
  return (
    <div>
      <h1>{t('home.title')}</h1>
      {blocked && <div className="alert err">{blocked} {['plan_none', 'plan_expired', 'plan_exhausted'].includes(data.blocked_code) && <a href="#/billing">{t('home.get_credits')} →</a>}</div>}
      <div className="grid4">
        {pp ? <div className="stat"><div className="stat-label">{t('home.postpaid')}</div><div className="stat-value">{usd(pp.month_usd)}</div>
          <div className="muted small">{t('home.postpaid_month', { tokens: fmtTok(pp.month_tokens), usd: usd(pp.month_usd) })}{pp.credit_limit_usd > 0 && ' · ' + t('home.postpaid_limit', { usd: usd(pp.credit_limit_usd) })}</div></div> :
          <div className="stat"><div className="stat-label">{t('home.plan')}</div><div className="stat-value">{p ? p.product_name : t('home.none')}</div>
            <div className="muted small">{p ? (p.expires_at ? t('home.expires', { date: fmtDate(p.expires_at) }) : t('home.never')) : data.is_admin ? t('home.admin_unlimited') : <a href="#/billing">{t('home.get_credits')}</a>}</div></div>}
        <div className="stat"><div className="stat-label">{t('home.days_left')}</div>
          <div className={'stat-value' + (p?.expires_at && p.days_left <= 3 ? ' err-text' : '')}>{p && !pp ? (p.expires_at ? (p.expired ? t('home.expired') : t('common.days', { n: p.days_left })) : '∞') : '-'}</div>
          <div className="muted small">{p?.starts_at && !pp ? t('home.started', { date: fmtDate(p.starts_at) }) : ''}</div></div>
        <div className="stat"><div className="stat-label">{t('home.today')}</div><div className="stat-value">{fmtTok(data.today_tokens)}</div><div className="muted small">{t('home.requests', { n: fmtNum(data.today_requests) })}</div></div>
        <div className="stat"><div className="stat-label">{t('home.month')}</div><div className="stat-value">{fmtTok(data.month_tokens)}</div><div className="muted small">tokens</div></div>
      </div>
      {p && !pp && <div className="card">
        <h3>{t('home.quota')}</h3>
        <Quota label={t('home.total_quota')} used={p.used} total={p.token_quota} />
        <Quota label={t('home.month_quota')} used={p.used_month} total={p.monthly_quota} hint={t('home.month_reset')} />
      </div>}
      <div className="card">
        <div className="row between"><h3>{t('home.last30')}</h3><a className="small" href="#/usage">{t('home.details')}</a></div>
        {data.days.length === 0 ? <p className="muted">{t('home.no_usage')}</p> : <div className="bars">
          {days.map(d => <div key={d.date} className="bar" title={`${d.date}: ${fmtNum(d.tokens)} tokens`}><div style={{ height: (d.tokens / max * 100) + '%' }} /><span>{+d.date.slice(8) % 5 === 0 ? +d.date.slice(8) : ''}</span></div>)}
        </div>}
      </div>
      {!data.is_admin && <QuickStart />}
      <div className="row gap-s"><button className="primary" onClick={() => go('chat')}>{t('home.go_chat')}</button><button className="ghost" onClick={() => go('keys')}>{t('home.keys')}</button></div>
    </div>
  )
}

function QuickStart() {
  const eps = useLoad(() => get('/endpoints').catch(() => ({})), [])
  const [tab, setTab] = useState<'curl' | 'python' | 'node'>('curl')
  const base = (eps.data as any)?.endpoints?.[0]?.url || 'https://api.example.com'
  const code = {
    curl: `curl ${base}/v1/chat/completions \\
  -H "Authorization: Bearer $API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"model": "qwen3", "messages": [{"role": "user", "content": "Hello"}]}'`,
    python: `from openai import OpenAI

client = OpenAI(base_url="${base}/v1", api_key="YOUR_API_KEY")
r = client.chat.completions.create(
    model="qwen3",
    messages=[{"role": "user", "content": "Hello"}],
)
print(r.choices[0].message.content)`,
    node: `import OpenAI from "openai";

const client = new OpenAI({ baseURL: "${base}/v1", apiKey: process.env.API_KEY });
const r = await client.chat.completions.create({
  model: "qwen3",
  messages: [{ role: "user", content: "Hello" }],
});
console.log(r.choices[0].message.content);`,
  }[tab]
  return (
    <div className="card">
      <h3>{t('home.quickstart')}</h3>
      <p className="muted small">{t('home.quickstart_desc')}</p>
      <div className="tabs">{(['curl', 'python', 'node'] as const).map(k => <button key={k} className={tab === k ? 'active' : ''} onClick={() => setTab(k)}>{k === 'node' ? 'Node.js' : k === 'python' ? 'Python' : 'curl'}</button>)}</div>
      <div className="row between"><span /><Copy text={code} /></div>
      <pre>{code}</pre>
    </div>
  )
}

function Quota({ label, used, total, hint }: { label: string; used: number; total: number; hint?: string }) {
  return (
    <div style={{ marginBottom: 12 }}>
      <div className="row between small"><span>{label}{hint && <span className="muted"> · {hint}</span>}</span>
        <span>{total > 0 ? t('home.used_of', { used: fmtTok(used), total: fmtTok(total), left: fmtTok(Math.max(0, total - used)) }) : t('home.used_unlimited', { used: fmtTok(used) })}</span></div>
      {total > 0 && <Progress value={Math.min(100, used / total * 100)} />}
    </div>
  )
}
