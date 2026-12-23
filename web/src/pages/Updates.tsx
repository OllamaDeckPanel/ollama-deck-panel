import { useEffect, useRef, useState } from 'react'
import { get, post, put, fmtTime } from '../api'
import { Badge, ErrorBox, Modal, Progress, useToast } from '../ui'
import Markdown from './Markdown'

type Release = { tag: string; published_at: string; url: string; notes: string; ready: boolean }
type Status = { state: 'running' | 'success' | 'failed' | 'rolled_back'; step: string; progress: number; from: string; to: string; error?: string; log: string[] | null; started_at: number; finished_at?: number }
type Info = {
  version: string; channel: 'main' | 'commercial'; container: boolean
  check: { checked_at: number; error: string; newer: Release[] | null }
  settings: { auto_check: boolean; notify: boolean }
  status: Status | null; running_tasks: number; quick_panel: boolean
}

export const newestTag = (u: Info) => u.check.newer?.[0]?.tag || ''
const pubDate = (s: string) => fmtTime(Math.floor(Date.parse(s) / 1000))

export default function Updates({ onInfo }: { onInfo: (u: Info) => void }) {
  const toast = useToast()
  const [d, setD] = useState<Info | null>(null)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const [confirm, setConfirm] = useState<Release | null>(null)
  const [offline, setOffline] = useState(false)
  const [reload, setReload] = useState(false)
  const loadedVersion = useRef('') // version this page's scripts belong to

  const take = (u: Info) => {
    if (!loadedVersion.current) loadedVersion.current = u.version
    setD(u); onInfo(u); setErr(''); setOffline(false)
    if (u.version !== loadedVersion.current && u.status?.state !== 'running') setReload(true)
  }
  useEffect(() => { get<Info>('/update').then(take).catch(e => setErr(e.message)) }, [])

  // the panel is unreachable for a while during the restart: keep asking
  const running = d?.status?.state === 'running'
  useEffect(() => {
    if (!running) return
    const timer = setInterval(() => { get<Info>('/update').then(take).catch(() => setOffline(true)) }, 2000)
    return () => clearInterval(timer)
  }, [running])

  if (!d) return <div><h1>系统更新</h1><ErrorBox error={err} /></div>
  const act = async (fn: () => Promise<Info>) => {
    setBusy(true)
    try { take(await fn()); return true } catch (e: any) { toast(e.message, 'err'); return false } finally { setBusy(false) }
  }
  const newer = d.check.newer || []
  const latest = newer[0]
  const s = d.status
  const save = (p: Partial<Info['settings']>) => act(() => put('/update', { ...d.settings, ...p }))

  return (
    <div>
      <h1>系统更新</h1>
      <div className="card">
        <div className="row between wrap">
          <div>
            <h3 style={{ marginBottom: 6 }}>OllamaDeck v{d.version} <Badge kind="muted">{d.channel === 'commercial' ? '商用版' : '正式版'}</Badge></h3>
            <div className="small muted">
              {latest ? <>有新版本 <b>{latest.tag}</b>，发布于 {pubDate(latest.published_at)}</>
                : d.check.checked_at && !d.check.error ? '已是最新版本' : '还没有检查结果'}
              {d.check.checked_at > 0 && <> · 上次检查 {fmtTime(d.check.checked_at)}</>}
            </div>
          </div>
          <div className="row gap-s">
            <button disabled={busy || running} onClick={() => act(() => post('/update/check'))}>检查更新</button>
            {latest && <button className="primary" disabled={busy || running || !latest.ready} onClick={() => setConfirm(latest)}>一键更新到 {latest.tag}</button>}
          </div>
        </div>
        {d.check.error && <div className="alert warn">检查更新失败：{d.check.error}。服务器访问 GitHub 不稳定时，可以在「设置」里填写 HTTP 代理。</div>}
        {latest && !latest.ready && <div className="alert info">{latest.tag} 刚发布，安装包还在编译，一般需要 3–5 分钟。稍后再点“检查更新”。</div>}
        <div className="row wrap" style={{ gap: 16, marginTop: 12 }}>
          <label className="small"><input type="checkbox" checked={d.settings.auto_check} disabled={busy} onChange={e => save({ auto_check: e.target.checked })} /> 每 6 小时自动检查</label>
          <label className="small"><input type="checkbox" checked={d.settings.notify} disabled={busy} onChange={e => save({ notify: e.target.checked })} /> 有新版本和更新结果时用 Telegram 通知管理员</label>
        </div>
      </div>

      {s && <div className="card">
        <div className="row between wrap">
          <h3>{s.state === 'running' ? '正在更新' : '最近一次更新'}：v{s.from} 到 v{s.to}</h3>
          {s.state === 'running' ? <Badge kind="info">进行中</Badge> : s.state === 'success' ? <Badge kind="ok">成功</Badge>
            : s.state === 'rolled_back' ? <Badge kind="warn">已恢复旧版本</Badge> : <Badge kind="err">失败</Badge>}
        </div>
        {s.state === 'running' && <>
          <div className="small" style={{ marginBottom: 6 }}>{offline ? '面板正在重启，恢复后这里会自动继续…' : s.step}</div>
          <Progress value={offline ? -1 : s.progress} />
        </>}
        {reload && s.state === 'success' && <div className="alert ok row between wrap">已更新到 v{d.version}。<button className="small" onClick={() => location.reload()}>刷新页面使用新版本</button></div>}
        {s.error && <div className="alert err">{s.error}</div>}
        {!!s.log?.length && <pre className="log">{s.log.join('\n')}</pre>}
        {!!s.finished_at && <div className="small muted">{fmtTime(s.finished_at)}</div>}
      </div>}

      {newer.length > 0 && <div className="card">
        <h3>更新内容</h3>
        {newer.map(r => <div key={r.tag} style={{ marginBottom: 14 }}>
          <div className="row between wrap"><b>{r.tag}</b><a className="small" href={r.url} target="_blank" rel="noreferrer">在 GitHub 查看</a></div>
          {r.notes ? <Markdown text={r.notes} /> : <div className="small muted">没有填写更新说明</div>}
        </div>)}
      </div>}

      {confirm && <Modal title={'更新到 ' + confirm.tag} onClose={() => setConfirm(null)}>
        <p>面板会自动下载、校验并重启，数据和配置都保留。新版本启动失败时会自动恢复到 v{d.version}。</p>
        <ul>
          <li>重启期间（一般不到一分钟）面板和 API 会中断，正在进行的对话会断开。</li>
          {d.container && <li>这台机器由面板管理 Ollama，Ollama 会一起重启，模型需要重新加载。</li>}
          {d.running_tasks > 0 && <li><b>现在有 {d.running_tasks} 个任务在运行（例如拉取模型），更新会打断它们。</b></li>}
        </ul>
        {d.quick_panel && <div className="alert warn">面板开着 trycloudflare 临时地址，重启后这个地址会变。如果你正通过它访问，请先确认有别的入口，例如自己的域名或局域网地址。绑定了接收预警的 Telegram 会收到新地址，也可以在服务器上运行 <code>cat /var/lib/ollamadeck/quick-tunnel-panel</code> 查看。</div>}
        <div className="row gap-s" style={{ marginTop: 12 }}>
          <button className="primary" disabled={busy} onClick={async () => { await act(() => post('/update/apply', { tag: confirm.tag })); setConfirm(null) }}>{busy ? '正在开始…' : '开始更新'}</button>
          <button className="ghost" onClick={() => setConfirm(null)}>取消</button>
        </div>
      </Modal>}
    </div>
  )
}
