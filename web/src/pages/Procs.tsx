import { useEffect, useState } from 'react'
import { get, post, fmtBytes, fmtTime } from '../api'
import { Badge, ErrorBox, useToast } from '../ui'
import { DeviceSelect, q, useDevicePick } from './SysCommon'

export default function Procs() {
  const toast = useToast()
  const [dev, setDev, devs] = useDevicePick()
  const [tab, setTab] = useState<'ps' | 'net'>('ps')
  const [ps, setPs] = useState<any>(null)
  const [net, setNet] = useState<any[]>([])
  const [err, setErr] = useState('')
  const [auto, setAuto] = useState(true)
  const [sort, setSort] = useState<'cpu' | 'mem'>('cpu')
  const [filter, setFilter] = useState('')
  const [all, setAll] = useState(false)
  const [netFilter, setNetFilter] = useState<'all' | 'listen' | 'est'>('all')

  const load = async () => {
    if (!dev) return
    try {
      if (tab === 'ps') setPs(await get(`/sys/ps?${q({ device: dev })}`))
      else setNet((await get(`/sys/net?${q({ device: dev })}`)).conns || [])
      setErr('')
    } catch (e: any) { setErr(e.message) }
  }
  useEffect(() => {
    load()
    if (!auto) return
    const t = setInterval(load, 5000)
    return () => clearInterval(t)
  }, [dev, tab, auto])

  const kill = async (p: any, sig: string) => {
    if (!confirm(`${sig === 'KILL' ? '强制结束（SIGKILL）' : '结束（SIGTERM）'}进程 ${p.pid} ${p.name}？\n${p.cmd}`)) return
    try { await post(`/sys/kill?${q({ device: dev })}`, { pid: p.pid, signal: sig }); toast('已发送信号'); setTimeout(load, 800) } catch (e: any) { toast(e.message, 'err') }
  }

  let procs: any[] = ps?.procs || []
  if (filter) procs = procs.filter(p => (p.name + ' ' + p.cmd + ' ' + p.user + ' ' + p.pid).toLowerCase().includes(filter.toLowerCase()))
  procs = [...procs].sort((a, b) => sort === 'cpu' ? b.cpu - a.cpu || b.rss - a.rss : b.rss - a.rss)
  const shown = all ? procs : procs.slice(0, 60)
  const cpus = ps?.cpus || 1
  const totCPU = (ps?.procs || []).reduce((s: number, p: any) => s + p.cpu, 0)
  const totRSS = (ps?.procs || []).reduce((s: number, p: any) => s + p.rss, 0)

  let conns = net
  if (netFilter === 'listen') conns = conns.filter(c => c.state === 'LISTEN')
  if (netFilter === 'est') conns = conns.filter(c => c.state === 'ESTABLISHED')
  if (filter) conns = conns.filter(c => (c.local + ' ' + c.remote + ' ' + c.proc + ' ' + c.pid).toLowerCase().includes(filter.toLowerCase()))

  return (
    <div>
      <div className="row between wrap"><h1>进程与网络</h1><DeviceSelect dev={dev} setDev={setDev} devs={devs} /></div>
      <div className="tabs">
        <button className={tab === 'ps' ? 'active' : ''} onClick={() => setTab('ps')}>进程（CPU / 内存）</button>
        <button className={tab === 'net' ? 'active' : ''} onClick={() => setTab('net')}>网络连接</button>
      </div>
      <div className="card">
        <div className="row gap-s wrap">
          <input style={{ width: 220 }} placeholder="筛选（名称 / 命令 / 用户 / PID / 地址）" value={filter} onChange={e => setFilter(e.target.value)} />
          <label className="small"><input type="checkbox" checked={auto} onChange={e => setAuto(e.target.checked)} /> 每 5 秒刷新</label>
          <button className="small" onClick={load}>刷新</button>
          {tab === 'ps' && <><span className="muted small">排序</span><span className="seg small">
            <button className={sort === 'cpu' ? 'active' : ''} onClick={() => setSort('cpu')}>CPU</button>
            <button className={sort === 'mem' ? 'active' : ''} onClick={() => setSort('mem')}>内存</button>
          </span></>}
          {tab === 'net' && <span className="seg small">
            <button className={netFilter === 'all' ? 'active' : ''} onClick={() => setNetFilter('all')}>全部</button>
            <button className={netFilter === 'listen' ? 'active' : ''} onClick={() => setNetFilter('listen')}>监听端口</button>
            <button className={netFilter === 'est' ? 'active' : ''} onClick={() => setNetFilter('est')}>已建立</button>
          </span>}
        </div>
        {tab === 'ps' && ps && <div className="small muted" style={{ marginTop: 8 }}>
          {cpus} 核 · 进程合计 CPU {(totCPU / cpus).toFixed(1)}%（{totCPU.toFixed(0)}% 单核）· 内存 {fmtBytes(totRSS)} / {fmtBytes(ps.mem_total)} · 共 {ps.procs.length} 个进程。CPU% 以单核为 100%，多线程程序可以超过 100%。
        </div>}
      </div>
      <ErrorBox error={err} />
      {tab === 'ps' ? (
        <div className="card"><div className="table-wrap"><table>
          <thead><tr><th>PID</th><th>用户</th><th>名称</th><th className="num">CPU%</th><th className="num">内存</th><th className="num">线程</th><th>启动</th><th>命令</th><th></th></tr></thead>
          <tbody>{shown.map(p => (
            <tr key={p.pid}>
              <td className="mono small">{p.pid}</td><td className="small">{p.user}</td>
              <td><b>{p.name}</b>{p.deleted_exe && <> <Badge kind="warn">程序已删除</Badge></>}</td>
              <td className="num" style={{ color: p.cpu >= 80 ? 'var(--err)' : undefined }}>{p.cpu.toFixed(1)}</td>
              <td className="num small nowrap">{fmtBytes(p.rss)} <span className="muted">{p.mem.toFixed(1)}%</span></td>
              <td className="num small">{p.threads}</td>
              <td className="small nowrap">{fmtTime(p.start)}</td>
              <td className="small mono trunc" title={p.cmd} style={{ maxWidth: 300, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{p.cmd}</td>
              <td className="nowrap">
                <button className="ghost small" onClick={() => kill(p, 'TERM')}>结束</button>
                <button className="ghost small danger" onClick={() => kill(p, 'KILL')}>强制</button>
              </td>
            </tr>
          ))}</tbody>
        </table></div>
          {!all && procs.length > 60 && <button className="small ghost" onClick={() => setAll(true)}>显示全部 {procs.length} 个</button>}
          <p className="muted small">「结束」发送 SIGTERM，让程序自己退出；「强制」发送 SIGKILL，立即杀掉（可能丢数据）。PID 1 和面板自身不能结束。结束 ollama 进程会中断正在进行的推理。</p>
        </div>
      ) : (
        <div className="card"><div className="table-wrap"><table>
          <thead><tr><th>协议</th><th>本地地址</th><th>远端地址</th><th>状态</th><th>进程</th></tr></thead>
          <tbody>{conns.slice(0, 500).map((c, i) => (
            <tr key={i}><td className="small">{c.proto}</td><td className="mono small">{c.local}</td><td className="mono small">{c.remote}</td>
              <td className="small">{c.state === 'LISTEN' ? <Badge kind={/^(0\.0\.0\.0|\[::\]|::)/.test(c.local) ? 'warn' : 'muted'}>监听</Badge> : c.state}</td>
              <td className="small">{c.pid ? `${c.proc} (${c.pid})` : '—'}</td></tr>
          ))}</tbody>
        </table></div>
          <p className="muted small">黄色「监听」表示对所有网卡开放（0.0.0.0 / ::），外网可能能直接访问，确认是否需要并在防火墙里限制。</p>
        </div>
      )}
    </div>
  )
}
