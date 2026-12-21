import { useEffect, useRef, useState } from 'react'
import { Terminal as XTerm } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { ApiError, post } from '../api'
import { TotpGate } from './Keys'

export default function TerminalView({ dev }: { dev: any }) {
  const box = useRef<HTMLDivElement>(null)
  const [needTotp, setNeedTotp] = useState(false)
  const [err, setErr] = useState('')
  const [gen, setGen] = useState(0)
  const [status, setStatus] = useState('连接中…')
  useEffect(() => {
    let ws: WebSocket | null = null
    let term: XTerm | null = null
    let ro: ResizeObserver | null = null
    let closed = false
    ;(async () => {
      let ticket = ''
      try { ticket = (await post(`/devices/${dev.id}/terminal`)).ticket } catch (e: any) {
        if (e instanceof ApiError && e.status === 428) setNeedTotp(true); else setErr(e.message)
        return
      }
      if (closed || !box.current) return
      term = new XTerm({ cursorBlink: true, fontSize: 13, fontFamily: 'ui-monospace, Menlo, Consolas, monospace', theme: { background: '#0d1117' }, scrollback: 5000 })
      const fit = new FitAddon()
      term.loadAddon(fit)
      term.open(box.current)
      fit.fit()
      const proto = location.protocol === 'https:' ? 'wss' : 'ws'
      ws = new WebSocket(`${proto}://${location.host}/panel/api/terminal/ws?ticket=${ticket}&cols=${term.cols}&rows=${term.rows}`)
      ws.binaryType = 'arraybuffer'
      ws.onopen = () => { setStatus('已连接'); term!.focus() }
      ws.onclose = () => setStatus('已断开')
      ws.onerror = () => setStatus('连接失败（如果面板在 Cloudflare 后面，确认没有关闭 WebSocket）')
      ws.onmessage = ev => term!.write(typeof ev.data === 'string' ? ev.data : new Uint8Array(ev.data))
      term.onData(d => ws?.readyState === 1 && ws.send(JSON.stringify({ t: 'i', d })))
      term.onResize(({ cols, rows }) => ws?.readyState === 1 && ws.send(JSON.stringify({ t: 'r', c: cols, r: rows })))
      ro = new ResizeObserver(() => { try { fit.fit() } catch { /* hidden */ } })
      ro.observe(box.current)
    })()
    return () => { closed = true; ro?.disconnect(); ws?.close(); term?.dispose() }
  }, [dev.id, gen])
  if (needTotp) return <TotpGate reason="打开 root 终端" onDone={() => { setNeedTotp(false); setGen(g => g + 1) }} />
  return (
    <div>
      <div className="row between small" style={{ marginBottom: 6 }}>
        <span>{dev.name} · <span className="muted">{status}</span></span>
        <span className="row gap-s"><span className="muted">root 权限，所有会话会记录到审计日志</span><button className="ghost small" onClick={() => { setStatus('连接中…'); setGen(g => g + 1) }}>重连</button></span>
      </div>
      {err ? <div className="alert err">{err}</div> : <div ref={box} className="term-box" />}
    </div>
  )
}
