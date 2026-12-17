import { useEffect, useRef, useState } from 'react'
import { get, fmtBytes } from '../api'
import { ErrorBox } from '../ui'

export type Sample = {
  ts: number; cpu: number; cpus: number; mem_used: number; mem_total: number; swap_used: number; swap_total: number
  net_rx: number; net_tx: number; disk_read: number; disk_write: number; load1: number
  gpus?: { name: string; util: number; mem_used_mb: number; mem_total_mb: number; temp: number }[]
}
type Disk = { path: string; label: string; total: number; used: number; free: number }

const KEEP = 600

// shared poller: keeps the last 30 minutes of samples while the page is open
export function useMetrics(intervalMs = 3000) {
  const [samples, setSamples] = useState<Sample[]>([])
  const [disks, setDisks] = useState<Disk[]>([])
  const [cgroup, setCgroup] = useState(false)
  const [error, setError] = useState('')
  const last = useRef(0)
  useEffect(() => {
    let alive = true
    const tick = async () => {
      try {
        const r = await get(`/metrics?since=${last.current}`)
        if (!alive) return
        const list: Sample[] = r.samples || []
        if (list.length) last.current = list[list.length - 1].ts
        setSamples(s => [...s, ...list].slice(-KEEP))
        setDisks(r.disks || []); setCgroup(!!r.cgroup); setError('')
      } catch (e: any) { if (alive) setError(e.message) }
    }
    tick()
    const t = setInterval(tick, intervalMs)
    return () => { alive = false; clearInterval(t) }
  }, [intervalMs])
  return { samples, disks, cgroup, error }
}

const pct = (a: number, b: number) => (b > 0 ? (a / b) * 100 : 0)
const color = (p: number) => (p >= 90 ? 'var(--err)' : p >= 70 ? 'var(--warn)' : 'var(--primary)')
export const rate = (b: number) => fmtBytes(b) + '/s'

export function Ring({ value, label, sub }: { value: number; label: string; sub?: string }) {
  const r = 36, c = 2 * Math.PI * r
  const v = Math.max(0, Math.min(100, value || 0))
  return (
    <div className="ring">
      <svg viewBox="0 0 90 90" width="96" height="96">
        <circle cx="45" cy="45" r={r} fill="none" stroke="var(--border)" strokeWidth="8" />
        <circle cx="45" cy="45" r={r} fill="none" stroke={color(v)} strokeWidth="8" strokeLinecap="round"
          strokeDasharray={`${(v / 100) * c} ${c}`} transform="rotate(-90 45 45)" style={{ transition: 'stroke-dasharray .4s' }} />
        <text x="45" y="50" textAnchor="middle" fontSize="17" fontWeight="600" fill="currentColor">{v.toFixed(0)}%</text>
      </svg>
      <div className="ring-label">{label}</div>
      {sub && <div className="muted small">{sub}</div>}
    </div>
  )
}

type Series = { name: string; color: string; values: number[] }

function Chart({ title, series, ts, fmt, max, height = 140 }: { title: string; series: Series[]; ts: number[]; fmt: (v: number) => string; max?: number; height?: number }) {
  const [hover, setHover] = useState<number | null>(null)
  const W = 600, H = height, pad = 4
  const n = ts.length
  const top = max ?? Math.max(1, ...series.flatMap(s => s.values)) * 1.15
  const x = (i: number) => (n <= 1 ? W : (i / (n - 1)) * W)
  const y = (v: number) => H - pad - (Math.min(v, top) / top) * (H - pad * 2)
  const path = (vals: number[]) => vals.map((v, i) => `${i ? 'L' : 'M'}${x(i).toFixed(1)},${y(v).toFixed(1)}`).join('')
  const idx = hover ?? n - 1
  return (
    <div className="chart">
      <div className="row between small">
        <b>{title}</b>
        <span className="row gap-s">
          {series.map(s => <span key={s.name}><i className="dot" style={{ background: s.color }} />{s.name} {n ? fmt(s.values[idx] ?? 0) : '-'}</span>)}
        </span>
      </div>
      <svg viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" className="chart-svg"
        onMouseMove={e => { const b = (e.currentTarget as SVGElement).getBoundingClientRect(); const i = Math.round(((e.clientX - b.left) / b.width) * (n - 1)); setHover(Math.max(0, Math.min(n - 1, i))) }}
        onMouseLeave={() => setHover(null)}>
        {[0.25, 0.5, 0.75].map(g => <line key={g} x1="0" x2={W} y1={H * g} y2={H * g} stroke="var(--border)" strokeDasharray="3 4" vectorEffect="non-scaling-stroke" />)}
        {n > 1 && series.map(s => (
          <g key={s.name}>
            <path d={path(s.values) + `L${W},${H}L0,${H}Z`} fill={s.color} opacity={0.12} />
            <path d={path(s.values)} fill="none" stroke={s.color} strokeWidth="1.8" vectorEffect="non-scaling-stroke" />
          </g>
        ))}
        {hover !== null && n > 1 && <line x1={x(hover)} x2={x(hover)} y1="0" y2={H} stroke="var(--muted)" vectorEffect="non-scaling-stroke" />}
      </svg>
      <div className="row between muted small">
        <span>{n ? new Date(ts[0] * 1000).toLocaleTimeString('zh-CN', { hour12: false }) : ''}</span>
        <span>{hover !== null && n ? new Date(ts[hover] * 1000).toLocaleTimeString('zh-CN', { hour12: false }) : '峰值 ' + fmt(Math.max(0, ...series.flatMap(s => s.values)))}</span>
        <span>{n ? '现在' : ''}</span>
      </div>
    </div>
  )
}

export default function Monitor() {
  const { samples, disks, cgroup, error } = useMetrics()
  const cur = samples[samples.length - 1]
  const ts = samples.map(s => s.ts)
  const gpus = cur?.gpus || []
  return (
    <div>
      <h1>资源监控</h1>
      <ErrorBox error={error} />
      {!cur && !error && <p className="muted">正在采集数据（每 3 秒一次）…</p>}
      {cur && <>
        <div className="card">
          <div className="rings">
            <Ring value={cur.cpu} label="CPU" sub={`${cur.cpus % 1 ? cur.cpus.toFixed(1) : cur.cpus} 核 · 负载 ${cur.load1.toFixed(2)}`} />
            <Ring value={pct(cur.mem_used, cur.mem_total)} label="内存" sub={`${fmtBytes(cur.mem_used)} / ${fmtBytes(cur.mem_total)}`} />
            {disks.slice(0, 2).map(d => <Ring key={d.path} value={pct(d.used, d.total)} label={d.label} sub={`剩余 ${fmtBytes(d.free)}`} />)}
            {gpus.map((g, i) => <Ring key={i} value={g.util} label={`GPU${gpus.length > 1 ? i : ''}`} sub={`显存 ${(g.mem_used_mb / 1024).toFixed(1)} / ${(g.mem_total_mb / 1024).toFixed(0)} GB · ${g.temp}°C`} />)}
          </div>
          {cgroup && <p className="muted small">检测到容器资源限制（如 Vast.ai），CPU 和内存按容器可用的额度计算。</p>}
        </div>
        <div className="grid2">
          <div className="card"><Chart title="CPU 使用率" ts={ts} max={100} fmt={v => v.toFixed(0) + '%'} series={[{ name: 'CPU', color: '#2563eb', values: samples.map(s => s.cpu) }]} /></div>
          <div className="card"><Chart title="内存" ts={ts} max={cur.mem_total} fmt={v => fmtBytes(v)} series={[
            { name: '已用', color: '#7c3aed', values: samples.map(s => s.mem_used) },
            ...(cur.swap_total > 0 ? [{ name: 'Swap', color: '#f59e0b', values: samples.map(s => s.swap_used) }] : []),
          ]} /></div>
          <div className="card"><Chart title="网络" ts={ts} fmt={rate} series={[
            { name: '下行', color: '#059669', values: samples.map(s => s.net_rx) },
            { name: '上行', color: '#ea580c', values: samples.map(s => s.net_tx) },
          ]} /></div>
          <div className="card"><Chart title="磁盘读写" ts={ts} fmt={rate} series={[
            { name: '读', color: '#0891b2', values: samples.map(s => s.disk_read) },
            { name: '写', color: '#db2777', values: samples.map(s => s.disk_write) },
          ]} /></div>
          {gpus.map((g, i) => (
            <div className="card" key={i}><Chart title={`GPU${gpus.length > 1 ? i : ''} · ${g.name}`} ts={ts} max={100} fmt={v => v.toFixed(0) + '%'} series={[
              { name: '利用率', color: '#16a34a', values: samples.map(s => s.gpus?.[i]?.util || 0) },
              { name: '显存', color: '#9333ea', values: samples.map(s => pct(s.gpus?.[i]?.mem_used_mb || 0, s.gpus?.[i]?.mem_total_mb || 1)) },
            ]} /></div>
          ))}
        </div>
        <div className="card">
          <h3>磁盘空间</h3>
          {disks.map(d => (
            <div key={d.path} className="disk-row">
              <div className="row between small"><span><b>{d.label}</b> <code>{d.path}</code></span><span>{fmtBytes(d.used)} / {fmtBytes(d.total)}（剩余 {fmtBytes(d.free)}）</span></div>
              <div className="bar"><div style={{ width: pct(d.used, d.total) + '%', background: color(pct(d.used, d.total)) }} /></div>
            </div>
          ))}
          {gpus.length === 0 && <p className="muted small">没有检测到 NVIDIA GPU（或没有 nvidia-smi），当前按纯 CPU 推理。</p>}
          <p className="muted small">图表显示最近 30 分钟，页面打开期间每 3 秒刷新。</p>
        </div>
      </>}
    </div>
  )
}
