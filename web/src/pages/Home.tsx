import { get, fmtNum } from '../api'
import { ErrorBox, Progress, useLoad } from '../ui'

export const fmtTok = (n: number) => n >= 1e6 ? (n / 1e6).toFixed(n >= 1e8 ? 0 : 2) + 'M' : n >= 1e3 ? (n / 1e3).toFixed(1) + 'K' : String(n || 0)
const fmtDate = (ts: number) => new Date(ts * 1000).toLocaleDateString('zh-CN')

export default function Home({ go }: { go: (p: string) => void }) {
  const { data, error } = useLoad(() => get('/home'), [], 30000)
  if (!data) return <div><h1>我的用量</h1><ErrorBox error={error} /></div>
  const p = data.plan
  const byDay: Record<string, number> = Object.fromEntries(data.days.map((d: any) => [d.date, d.tokens]))
  const days = Array.from({ length: 30 }, (_, i) => {
    const t = new Date(Date.now() - (29 - i) * 86400000)
    const k = `${t.getFullYear()}-${String(t.getMonth() + 1).padStart(2, '0')}-${String(t.getDate()).padStart(2, '0')}`
    return { date: k, tokens: byDay[k] || 0 }
  })
  const max = Math.max(1, ...days.map(d => d.tokens))
  return (
    <div>
      <h1>我的用量</h1>
      {data.blocked && <div className="alert err">{data.blocked}</div>}
      <div className="grid4">
        <div className="stat"><div className="stat-label">套餐</div><div className="stat-value">{p ? p.product_name : '未开通'}</div>
          <div className="muted small">{p ? (p.expires_at ? `到期 ${fmtDate(p.expires_at)}` : '长期有效') : data.is_admin ? '管理员不受限制' : '联系管理员开通'}</div></div>
        <div className="stat"><div className="stat-label">剩余天数</div>
          <div className={'stat-value' + (p?.expires_at && p.days_left <= 3 ? ' err-text' : '')}>{p ? (p.expires_at ? (p.expired ? '已到期' : p.days_left + ' 天') : '∞') : '-'}</div>
          <div className="muted small">{p?.starts_at ? `开通于 ${fmtDate(p.starts_at)}` : ''}</div></div>
        <div className="stat"><div className="stat-label">今日</div><div className="stat-value">{fmtTok(data.today_tokens)}</div><div className="muted small">{fmtNum(data.today_requests)} 次请求</div></div>
        <div className="stat"><div className="stat-label">本月</div><div className="stat-value">{fmtTok(data.month_tokens)}</div><div className="muted small">tokens</div></div>
      </div>
      {p && <div className="card">
        <h3>额度</h3>
        <Quota label="套餐总额度" used={p.used} total={p.token_quota} />
        <Quota label="本月额度" used={p.used_month} total={p.monthly_quota} hint="每月 1 日重置" />
      </div>}
      <div className="card">
        <div className="row between"><h3>最近 30 天</h3><a className="small" href="#/usage">查看明细 →</a></div>
        {data.days.length === 0 ? <p className="muted">还没有用量</p> : <div className="bars">
          {days.map(d => <div key={d.date} className="bar" title={`${d.date}：${fmtNum(d.tokens)} tokens`}><div style={{ height: (d.tokens / max * 100) + '%' }} /><span>{+d.date.slice(8) % 5 === 0 ? +d.date.slice(8) : ''}</span></div>)}
        </div>}
      </div>
      <div className="row gap-s"><button className="primary" onClick={() => go('chat')}>去对话</button><button className="ghost" onClick={() => go('keys')}>API 密钥与接入地址</button></div>
    </div>
  )
}

function Quota({ label, used, total, hint }: { label: string; used: number; total: number; hint?: string }) {
  return (
    <div style={{ marginBottom: 12 }}>
      <div className="row between small"><span>{label}{hint && <span className="muted"> · {hint}</span>}</span>
        <span>{total > 0 ? <>已用 <b>{fmtTok(used)}</b> / {fmtTok(total)} · 剩余 <b>{fmtTok(Math.max(0, total - used))}</b></> : <>已用 <b>{fmtTok(used)}</b> · 不限</>}</span></div>
      {total > 0 && <Progress value={Math.min(100, used / total * 100)} />}
    </div>
  )
}
