import { useState } from 'react'
import { get, del, fmtNum, fmtTime } from '../api'
import { Badge, Empty, useLoad, useToast } from '../ui'
import type { Me } from '../App'

function Bars({ rows }: { rows: any[] }) {
  const max = Math.max(1, ...rows.map(r => r.prompt_tokens + r.completion_tokens))
  if (rows.length === 0) return <Empty>这段时间没有用量。</Empty>
  return (
    <div className="bars">
      {rows.map(r => {
        const total = r.prompt_tokens + r.completion_tokens
        return (
          <div key={r.label} className="bar-col" title={`${r.label}\n请求 ${r.requests}\n输入 ${r.prompt_tokens} / 输出 ${r.completion_tokens} tokens`}>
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
      {rows.length === 0 ? <Empty>暂无数据</Empty> : (
        <table>
          <thead><tr><th>名称</th><th className="num">请求</th><th className="num">输入 tokens</th><th className="num">输出 tokens</th><th className="num">合计</th></tr></thead>
          <tbody>{rows.map(r => (
            <tr key={r.label}><td>{r.label}</td><td className="num">{fmtNum(r.requests)}</td><td className="num">{fmtNum(r.prompt_tokens)}</td><td className="num">{fmtNum(r.completion_tokens)}</td><td className="num"><b>{fmtNum(r.prompt_tokens + r.completion_tokens)}</b></td></tr>
          ))}</tbody>
        </table>
      )}
    </div>
  )
}

export default function Usage({ me }: { me: Me }) {
  const [days, setDays] = useState(30)
  const [tab, setTab] = useState<'usage' | 'requests' | 'audit'>('usage')
  const [onlyErr, setOnlyErr] = useState(false)
  const toast = useToast()
  const isAdmin = me.role === 'admin'
  const clear = async (path: string, what: string, reload: () => void) => {
    if (!confirm(`确定清空全部${what}？此操作不可恢复。`)) return
    try { const r = await del(path); toast(`已清空 ${r.deleted} 条${what}`); reload() } catch (e: any) { toast(e.message, 'err') }
  }
  const u = useLoad(() => get(`/usage?days=${days}`), [days])
  const logs = useLoad(() => (tab === 'requests' ? get<any[]>('/logs/requests?limit=300' + (onlyErr ? '&status=error' : '')) : Promise.resolve([])), [tab, onlyErr], tab === 'requests' ? 5000 : 0)
  const audit = useLoad(() => (tab === 'audit' ? get<any[]>('/logs/audit') : Promise.resolve([])), [tab])
  const totals = (u.data?.by_day || []).reduce((a: any, r: any) => ({ req: a.req + r.requests, p: a.p + r.prompt_tokens, c: a.c + r.completion_tokens }), { req: 0, p: 0, c: 0 })
  return (
    <div>
      <h1>用量与日志</h1>
      <div className="tabs">
        <button className={tab === 'usage' ? 'active' : ''} onClick={() => setTab('usage')}>Token 用量</button>
        <button className={tab === 'requests' ? 'active' : ''} onClick={() => setTab('requests')}>请求日志</button>
        {me.role === 'admin' && <button className={tab === 'audit' ? 'active' : ''} onClick={() => setTab('audit')}>操作审计</button>}
      </div>
      {tab === 'usage' && (
        <>
          <div className="card">
            <div className="row between">
              <h3>最近 {days} 天：{fmtNum(totals.req)} 次请求 · 输入 {fmtNum(totals.p)} · 输出 {fmtNum(totals.c)} tokens</h3>
              <div className="row gap-s">
                <select value={days} onChange={e => setDays(Number(e.target.value))}><option value={7}>7 天</option><option value={30}>30 天</option><option value={90}>90 天</option></select>
                {isAdmin && <button className="ghost small danger" onClick={() => clear('/usage', '用量统计', u.reload)}>清空用量统计</button>}
              </div>
            </div>
            <Bars rows={u.data?.by_day || []} />
            <div className="legend small"><span className="dot in" /> 输入 <span className="dot out" /> 输出</div>
          </div>
          <div className="grid2">
            <Table title="按来源" rows={u.data?.by_source || []} />
            {isAdmin && <Table title="按用户（API + 网页对话 + Telegram）" rows={u.data?.by_user || []} />}
            <Table title="按密钥 / 网页对话 / Telegram" rows={u.data?.by_key || []} />
            <Table title="按模型" rows={u.data?.by_model || []} />
          </div>
        </>
      )}
      {tab === 'requests' && (
        <div className="card">
          <div className="row between"><h3>最近请求</h3><div className="row gap-s"><label className="small"><input type="checkbox" checked={onlyErr} onChange={e => setOnlyErr(e.target.checked)} /> 只看失败</label>{isAdmin && <button className="ghost small danger" onClick={() => clear('/logs/requests', '请求日志', logs.reload)}>清空请求日志</button>}</div></div>
          <p className="muted small">只记录元数据，不保存提示词和回复内容。</p>
          {(logs.data || []).length === 0 ? <Empty>暂无请求</Empty> : (
            <div className="table-wrap"><table>
              <thead><tr><th>时间</th><th>密钥</th><th>IP</th><th>入口</th><th>接口</th><th>模型</th><th>状态</th><th className="num">耗时</th><th className="num">tokens 入/出</th></tr></thead>
              <tbody>{(logs.data || []).map(l => (
                <tr key={l.id}>
                  <td className="small">{fmtTime(l.ts)}</td><td className="small">{l.key || '-'}</td><td className="small">{l.ip}</td>
                  <td className="small">{({ tunnel: '公网', lan: '局域网', web: '网页对话', telegram: 'Telegram', edge: '直连' } as any)[l.entry] || l.entry}</td>
                  <td className="small"><code>{l.method} {l.path}</code></td><td className="small">{l.model}</td>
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
          <div className="row between"><h3>操作审计</h3><button className="ghost small danger" onClick={() => clear('/logs/audit', '审计日志', audit.reload)}>清空审计日志</button></div>
          <div className="table-wrap"><table>
            <thead><tr><th>时间</th><th>用户</th><th>IP</th><th>操作</th><th>对象</th><th>详情</th></tr></thead>
            <tbody>{(audit.data || []).map((a, i) => (
              <tr key={i}><td className="small">{fmtTime(a.ts)}</td><td>{a.user}</td><td className="small">{a.ip}</td><td><code>{a.action}</code></td><td>{a.target}</td><td className="small muted trunc">{a.detail}</td></tr>
            ))}</tbody>
          </table></div>
        </div>
      )}
    </div>
  )
}
