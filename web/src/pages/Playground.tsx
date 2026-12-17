import { useState } from 'react'
import { get, post } from '../api'
import { Empty, ErrorBox, useLoad } from '../ui'

type Msg = { role: 'user' | 'assistant' | 'system'; content: string }

export default function Playground() {
  const models = useLoad(() => get('/models'), [])
  const [model, setModel] = useState('')
  const [system, setSystem] = useState('')
  const [msgs, setMsgs] = useState<Msg[]>([])
  const [input, setInput] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [stat, setStat] = useState('')
  const list = (models.data?.models || []).filter((m: any) => !/embed|bge|bert/i.test(m.name + (m.details?.family || '')))
  const m = model || list[0]?.name || ''
  const send = async () => {
    if (!input.trim() || !m) return
    const next = [...msgs, { role: 'user' as const, content: input }]
    setMsgs(next); setInput(''); setBusy(true); setErr(''); setStat('')
    try {
      const payload = system ? [{ role: 'system', content: system }, ...next] : next
      const r = await post('/playground', { model: m, messages: payload })
      setMsgs([...next, { role: 'assistant', content: r.message?.content || '' }])
      const tps = r.eval_count && r.eval_duration ? (r.eval_count / (r.eval_duration / 1e9)).toFixed(1) : '-'
      setStat(`耗时 ${(r.elapsed_ms / 1000).toFixed(1)} 秒 · 输入 ${r.prompt_eval_count || 0} / 输出 ${r.eval_count || 0} tokens · ${tps} tokens/秒`)
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <div>
      <h1>试一试</h1>
      <div className="card">
        <div className="row gap-s wrap">
          <select value={m} onChange={e => setModel(e.target.value)}>{list.map((x: any) => <option key={x.name}>{x.name}</option>)}</select>
          <input style={{ flex: 1, minWidth: 200 }} placeholder="系统提示词（可选）" value={system} onChange={e => setSystem(e.target.value)} />
          <button className="ghost" onClick={() => { setMsgs([]); setStat('') }}>清空</button>
        </div>
        <p className="muted small">直接调用本机 Ollama 测试模型效果和速度，不经过网关、不计入用量。第一次调用需要把模型加载进内存，会慢一些。</p>
        <div className="chat">
          {msgs.length === 0 && <Empty>{list.length ? '输入一句话试试' : '还没有可对话的模型，先去「模型」页拉取一个'}</Empty>}
          {msgs.map((x, i) => <div key={i} className={'bubble ' + x.role}>{x.content}</div>)}
          {busy && <div className="bubble assistant muted">思考中…（CPU 机器上可能需要几十秒）</div>}
        </div>
        {stat && <p className="muted small">{stat}</p>}
        <ErrorBox error={err} />
        <div className="row gap-s">
          <textarea rows={2} style={{ flex: 1 }} value={input} onChange={e => setInput(e.target.value)}
            onKeyDown={e => { if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); send() } }} placeholder="Enter 发送，Shift+Enter 换行" />
          <button className="primary" disabled={busy || !m} onClick={send}>发送</button>
        </div>
      </div>
    </div>
  )
}
