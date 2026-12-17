import { useEffect, useRef, useState } from 'react'
import { get } from '../api'
import { Empty, ErrorBox, useLoad } from '../ui'

type Msg = { role: 'user' | 'assistant' | 'system'; content: string; thinking?: string; stats?: string }

const STORE = 'odk_playground_v2'

function load() {
  try { return JSON.parse(localStorage.getItem(STORE) || '{}') } catch { return {} }
}

// a model can chat unless Ollama says it only does embeddings
export function canChat(m: any) {
  const caps: string[] | undefined = m.capabilities
  if (caps && caps.length) return caps.includes('completion')
  return !/(^|[-_/:])(embed|embedding|bge|minilm)/i.test(m.name)
}

export default function Playground() {
  const models = useLoad(() => get('/models'), [])
  const saved = load()
  const [model, setModel] = useState<string>(saved.model || '')
  const [system, setSystem] = useState<string>(saved.system || '')
  const [think, setThink] = useState<string>(saved.think || 'default')
  const [msgs, setMsgs] = useState<Msg[]>(saved.msgs || [])
  const [input, setInput] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const abortRef = useRef<AbortController | null>(null)
  const chatRef = useRef<HTMLDivElement>(null)

  const list = (models.data?.models || []).filter(canChat)
  const m = list.find((x: any) => x.name === model) ? model : list[0]?.name || ''

  useEffect(() => {
    // keep the conversation when leaving the page (but not while a reply is half-way)
    if (!busy) localStorage.setItem(STORE, JSON.stringify({ model: m, system, think, msgs: msgs.slice(-60) }))
  }, [msgs, m, system, think, busy])
  useEffect(() => { chatRef.current?.scrollTo(0, chatRef.current.scrollHeight) }, [msgs])
  useEffect(() => () => abortRef.current?.abort(), [])

  const send = async () => {
    if (!input.trim() || !m || busy) return
    const history = [...msgs, { role: 'user' as const, content: input }]
    setMsgs([...history, { role: 'assistant', content: '' }])
    setInput(''); setBusy(true); setErr('')
    const ac = new AbortController()
    abortRef.current = ac
    const started = performance.now()
    let firstTok = 0
    let content = '', thinking = ''
    try {
      const payload = (system ? [{ role: 'system', content: system }] : []).concat(history.map(({ role, content }) => ({ role, content })) as any)
      const res = await fetch('/panel/api/playground', {
        method: 'POST', signal: ac.signal, credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-OllamaDeck': '1' },
        body: JSON.stringify({ model: m, messages: payload, think: think === 'default' ? undefined : think === 'on' }),
      })
      if (!res.ok || !res.body) {
        let msg = res.statusText
        try { msg = (await res.json()).error } catch { }
        throw new Error(msg)
      }
      const reader = res.body.getReader()
      const dec = new TextDecoder()
      let buf = ''
      let final: any = null
      for (;;) {
        const { value, done } = await reader.read()
        if (done) break
        buf += dec.decode(value, { stream: true })
        let i
        while ((i = buf.indexOf('\n')) >= 0) {
          const line = buf.slice(0, i).trim(); buf = buf.slice(i + 1)
          if (!line) continue
          let j: any
          try { j = JSON.parse(line) } catch { continue }
          if (j.error) throw new Error(j.error)
          const c = j.message?.content || ''
          const t = j.message?.thinking || ''
          if ((c || t) && !firstTok) firstTok = performance.now()
          content += c; thinking += t
          if (j.done) final = j
          setMsgs([...history, { role: 'assistant', content, thinking }])
        }
      }
      let stats = ''
      if (final) {
        const tps = final.eval_count && final.eval_duration ? (final.eval_count / (final.eval_duration / 1e9)).toFixed(1) : '-'
        const load = final.load_duration ? ` · 加载模型 ${(final.load_duration / 1e9).toFixed(1)}s` : ''
        stats = `首字 ${((firstTok - started) / 1000).toFixed(1)}s · 共 ${((performance.now() - started) / 1000).toFixed(1)}s · 输出 ${final.eval_count || 0} tokens · ${tps} tokens/秒${load}`
      }
      setMsgs([...history, { role: 'assistant', content, thinking, stats }])
    } catch (e: any) {
      if (e.name === 'AbortError') {
        setMsgs([...history, { role: 'assistant', content: content + (content ? '\n\n' : '') + '（已停止）', thinking }])
      } else {
        setErr(e.message)
        setMsgs(content || thinking ? [...history, { role: 'assistant', content, thinking }] : history)
      }
    } finally {
      setBusy(false)
      abortRef.current = null
    }
  }

  return (
    <div>
      <h1>试一试</h1>
      <div className="card">
        <div className="row gap-s wrap">
          <select value={m} onChange={e => setModel(e.target.value)} disabled={busy}>
            {list.length === 0 && <option value="">没有可对话的模型</option>}
            {list.map((x: any) => <option key={x.name} value={x.name}>{x.name}</option>)}
          </select>
          <select value={think} onChange={e => setThink(e.target.value)} title="对 qwen3、deepseek-r1 等推理模型有效">
            <option value="default">思考：模型默认</option>
            <option value="on">思考：开</option>
            <option value="off">思考：关（更快）</option>
          </select>
          <input style={{ flex: 1, minWidth: 200 }} placeholder="系统提示词（可选）" value={system} onChange={e => setSystem(e.target.value)} />
          <button className="ghost" disabled={busy} onClick={() => { setMsgs([]); setErr('') }}>清空对话</button>
          <button className="ghost small" onClick={models.reload}>刷新模型</button>
        </div>
        <p className="muted small">直接调用本机 Ollama，流式输出，不经过网关、不计入用量。对话会保存在这个浏览器里。第一次调用要把模型加载进内存，纯 CPU 机器上可能要等十几秒到一分钟。</p>
        <div className="chat" ref={chatRef}>
          {msgs.length === 0 && <Empty>{list.length ? '输入一句话试试' : <>还没有可对话的模型，先去 <a href="#/models">模型</a> 页拉取一个</>}</Empty>}
          {msgs.map((x, i) => (
            <div key={i} className={'bubble-wrap ' + x.role}>
              {x.thinking && <details className="thinking" open={busy && i === msgs.length - 1 && !x.content}><summary>思考过程</summary><div>{x.thinking}</div></details>}
              {(x.content || x.role === 'user' || !x.thinking) && (
                <div className={'bubble ' + x.role}>{x.content || (busy && i === msgs.length - 1 ? <span className="muted">正在生成…</span> : '')}</div>
              )}
              {x.stats && <div className="muted small">{x.stats}</div>}
            </div>
          ))}
        </div>
        <ErrorBox error={err} />
        <div className="row gap-s">
          <textarea rows={2} style={{ flex: 1 }} value={input} onChange={e => setInput(e.target.value)}
            onKeyDown={e => { if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); send() } }} placeholder="Enter 发送，Shift+Enter 换行" />
          {busy ? <button onClick={() => abortRef.current?.abort()}>停止</button> : <button className="primary" disabled={!m || !input.trim()} onClick={send}>发送</button>}
        </div>
      </div>
    </div>
  )
}
