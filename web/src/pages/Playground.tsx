import { useEffect, useRef, useState } from 'react'
import { get } from '../api'
import { Empty, ErrorBox, useLoad } from '../ui'
import type { Me } from '../App'

// images: full-size base64 (no data: prefix) sent to the model; thumbs: small data URLs for display
type Msg = { role: 'user' | 'assistant' | 'system'; content: string; thinking?: string; stats?: string; images?: string[]; thumbs?: string[]; note?: string }
type Attach = { kind: 'image' | 'video'; name: string; images: string[]; thumbs: string[]; note?: string }

const STORE = 'odk_playground_v2'
// full conversation (with images) survives page switches inside the panel; localStorage keeps text + thumbnails
let memMsgs: Msg[] | null = null

function load() {
  try { return JSON.parse(localStorage.getItem(STORE) || '{}') } catch { return {} }
}

function persist(data: any) {
  try { localStorage.setItem(STORE, JSON.stringify(data)) } catch {
    // quota exceeded: drop thumbnails and try again
    try { localStorage.setItem(STORE, JSON.stringify({ ...data, msgs: data.msgs.map((x: Msg) => ({ ...x, thumbs: undefined })) })) } catch { }
  }
}

export function isVision(m: any) {
  const caps: string[] | undefined = m?.capabilities
  if (caps && caps.length) return caps.includes('vision')
  return /(llava|vision|-vl|vl:|minicpm-v|moondream|gemma3|bakllava|granite3\.2-vision|qwen2\.5vl|qwen3-vl|mistral-small3)/i.test(m?.name || '')
}

function loadImage(src: string): Promise<HTMLImageElement> {
  return new Promise((ok, fail) => { const i = new Image(); i.onload = () => ok(i); i.onerror = () => fail(new Error('图片无法读取')); i.src = src })
}

// draw a source (image or video frame) to a JPEG no larger than max px on the long side
function toJpeg(src: CanvasImageSource, w: number, h: number, max: number, q = 0.85) {
  const k = Math.min(1, max / Math.max(w, h))
  const c = document.createElement('canvas')
  c.width = Math.max(1, Math.round(w * k)); c.height = Math.max(1, Math.round(h * k))
  c.getContext('2d')!.drawImage(src, 0, 0, c.width, c.height)
  return c.toDataURL('image/jpeg', q)
}

async function readImage(f: File): Promise<Attach> {
  const url = URL.createObjectURL(f)
  try {
    const img = await loadImage(url)
    const full = toJpeg(img, img.naturalWidth, img.naturalHeight, 1280)
    const thumb = toJpeg(img, img.naturalWidth, img.naturalHeight, 200, 0.7)
    return { kind: 'image', name: f.name, images: [full.split(',')[1]], thumbs: [thumb] }
  } finally { URL.revokeObjectURL(url) }
}

// Ollama has no video input, so sample frames evenly and send them as images
async function readVideo(f: File, frames: number): Promise<Attach> {
  const url = URL.createObjectURL(f)
  const v = document.createElement('video')
  v.muted = true; v.preload = 'auto'; v.src = url
  try {
    await new Promise<void>((ok, fail) => { v.onloadeddata = () => ok(); v.onerror = () => fail(new Error('浏览器无法解码这个视频（建议 MP4/H.264 或 WebM）')) })
    const dur = isFinite(v.duration) && v.duration > 0 ? v.duration : 0
    const n = dur ? frames : 1
    const images: string[] = [], thumbs: string[] = [], times: string[] = []
    for (let i = 0; i < n; i++) {
      const t = dur ? (dur * (i + 0.5)) / n : 0
      if (dur) await new Promise<void>(ok => { v.onseeked = () => ok(); v.currentTime = t })
      images.push(toJpeg(v, v.videoWidth, v.videoHeight, 768, 0.8).split(',')[1])
      thumbs.push(toJpeg(v, v.videoWidth, v.videoHeight, 160, 0.6))
      times.push(t.toFixed(1) + 's')
    }
    const note = `[视频 ${f.name}，时长 ${dur.toFixed(1)} 秒，按时间顺序抽取了 ${n} 帧，时间点：${times.join('、')}]`
    return { kind: 'video', name: f.name, images, thumbs, note }
  } finally { URL.revokeObjectURL(url) }
}

// a model can chat unless Ollama says it only does embeddings
export function canChat(m: any) {
  const caps: string[] | undefined = m.capabilities
  if (caps && caps.length) return caps.includes('completion')
  return !/(^|[-_/:])(embed|embedding|bge|minilm)/i.test(m.name)
}

const CAP: Record<string, string> = { completion: '文字对话', vision: '看图', tools: '工具调用', thinking: '思考', embedding: '向量', insert: '补全', image: '生成图片' }

export default function Playground({ me }: { me: Me }) {
  const models = useLoad(() => get('/models'), [])
  const saved = load()
  const [model, setModel] = useState<string>(saved.model || '')
  const [system, setSystem] = useState<string>(saved.system || '')
  const [think, setThink] = useState<string>(saved.think || 'default')
  const [msgs, setMsgsRaw] = useState<Msg[]>(memMsgs || saved.msgs || [])
  const setMsgs = (v: Msg[]) => { memMsgs = v; setMsgsRaw(v) }
  const [input, setInput] = useState('')
  const [atts, setAtts] = useState<Attach[]>([])
  const [frames, setFrames] = useState<number>(saved.frames || 6)
  const [reading, setReading] = useState(false)
  const [preview, setPreview] = useState<string | null>(null)
  const fileRef = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const abortRef = useRef<AbortController | null>(null)
  const chatRef = useRef<HTMLDivElement>(null)

  const list = (models.data?.models || []).filter(canChat)
  const m = list.find((x: any) => x.name === model) ? model : list[0]?.name || ''
  const cur = list.find((x: any) => x.name === m)
  const vision = isVision(cur)
  const visionModels = list.filter(isVision).map((x: any) => x.name)

  const addFiles = async (files: FileList | File[] | null) => {
    if (!files) return
    setErr(''); setReading(true)
    try {
      const out: Attach[] = []
      for (const f of Array.from(files)) {
        if (f.type.startsWith('image/')) out.push(await readImage(f))
        else if (f.type.startsWith('video/')) out.push(await readVideo(f, frames))
        else throw new Error(`不支持的文件类型：${f.name}（只支持图片和视频）`)
      }
      setAtts(a => [...a, ...out])
    } catch (e: any) { setErr(e.message) } finally { setReading(false); if (fileRef.current) fileRef.current.value = '' }
  }

  useEffect(() => {
    // keep the conversation when leaving the page (but not while a reply is half-way)
    if (!busy) persist({ model: m, system, think, frames, msgs: msgs.slice(-60).map(x => ({ ...x, images: undefined })) })
  }, [msgs, m, system, think, frames, busy])
  useEffect(() => { chatRef.current?.scrollTo(0, chatRef.current.scrollHeight) }, [msgs])
  useEffect(() => () => abortRef.current?.abort(), [])

  const send = async () => {
    if ((!input.trim() && !atts.length) || !m || busy || reading) return
    if (atts.length && !vision) { setErr(`模型 ${m} 不支持看图。请换一个视觉模型${visionModels.length ? '：' + visionModels.join('、') : '（例如 qwen2.5vl、gemma3、llava、minicpm-v）'}`); return }
    const notes = atts.filter(a => a.note).map(a => a.note)
    const text = input.trim() || (atts.some(a => a.kind === 'video') ? '描述一下这个视频的内容。' : '描述一下这张图片。')
    const userMsg: Msg = { role: 'user', content: text }
    if (atts.length) {
      userMsg.images = atts.flatMap(a => a.images)
      userMsg.thumbs = atts.flatMap(a => a.thumbs)
      if (notes.length) userMsg.note = notes.join('\n')
    }
    const history = [...msgs, userMsg]
    setMsgs([...history, { role: 'assistant', content: '' }])
    setInput(''); setAtts([]); setBusy(true); setErr('')
    const ac = new AbortController()
    abortRef.current = ac
    const started = performance.now()
    let firstTok = 0
    let content = '', thinking = ''
    try {
      const payload = (system ? [{ role: 'system', content: system }] : []).concat(history.map(({ role, content, images, note }) => {
        const o: any = { role, content: note ? note + '\n' + content : content }
        if (images?.length) o.images = images
        return o
      }) as any)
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
          <button className="ghost" disabled={busy} onClick={() => { setMsgs([]); setAtts([]); setErr('') }}>清空对话</button>
          <button className="ghost small" onClick={models.reload}>刷新模型</button>
        </div>
        {cur && <div className="row gap-s wrap small" style={{ marginTop: 8 }}>
          <span className="muted">能力：</span>
          {(cur.capabilities?.length ? cur.capabilities : ['completion']).map((c: string) => <span key={c} className={'badge ' + (c === 'vision' ? 'ok' : 'muted')}>{CAP[c] || c}</span>)}
          {!vision && <span className="muted">· 这个模型只能处理文字。要发图片或视频，请换视觉模型{visionModels.length ? `（已安装：${visionModels.join('、')}）` : '，例如在模型页拉取 qwen2.5vl:3b、gemma3:4b 或 llava'}</span>}
        </div>}
        {me.system_prompt && <p className="small"><span className="badge info">已附加预设提示词</span> <span className="muted">管理员为你的账号设置了预设提示词，每次对话会自动附加在系统提示词后面。</span></p>}
        <p className="muted small">直接调用本机 Ollama，流式输出，不经过网关、不计入用量。对话会保存在这个浏览器里。第一次调用要把模型加载进内存，纯 CPU 机器上可能要等十几秒到一分钟；看图在 CPU 上会更慢。</p>
        <div className="chat" ref={chatRef}>
          {msgs.length === 0 && <Empty>{list.length ? '输入一句话试试' : <>还没有可对话的模型，先去 <a href="#/models">模型</a> 页拉取一个</>}</Empty>}
          {msgs.map((x, i) => (
            <div key={i} className={'bubble-wrap ' + x.role}>
              {x.thinking && <details className="thinking" open={busy && i === msgs.length - 1 && !x.content}><summary>思考过程</summary><div>{x.thinking}</div></details>}
              {(x.content || x.role === 'user' || !x.thinking) && (
                <div className={'bubble ' + x.role}>{x.content || (busy && i === msgs.length - 1 ? <span className="muted">正在生成…</span> : '')}</div>
              )}
              {x.thumbs && x.thumbs.length > 0 && <div className="thumbs">{x.thumbs.map((t, k) => <img key={k} src={t} onClick={() => setPreview(t)} />)}</div>}
              {x.note && <div className="muted small">{x.note}</div>}
              {x.images === undefined && x.thumbs && x.thumbs.length > 0 && x.role === 'user' && !busy && <div className="muted small">（刷新页面后原图不再保留，继续追问时模型看不到这张图，需要重新上传）</div>}
              {x.stats && <div className="muted small">{x.stats}</div>}
            </div>
          ))}
        </div>
        <ErrorBox error={err} />
        {(atts.length > 0 || reading) && <div className="attach-bar">
          {atts.map((a, k) => (
            <div key={k} className="attach">
              <img src={a.thumbs[0]} />
              <span className="small">{a.kind === 'video' ? `🎞 ${a.images.length} 帧` : '🖼'} {a.name}</span>
              <button className="ghost small" onClick={() => setAtts(atts.filter((_, j) => j !== k))}>×</button>
            </div>
          ))}
          {reading && <span className="muted small">正在读取…</span>}
        </div>}
        <div className="row gap-s composer" onDragOver={e => e.preventDefault()} onDrop={e => { e.preventDefault(); addFiles(e.dataTransfer.files) }}>
          <input ref={fileRef} type="file" accept="image/*,video/*" multiple hidden onChange={e => addFiles(e.target.files)} />
          <button className="ghost" title={vision ? '添加图片或视频（也可以直接粘贴或拖进来）' : '当前模型不支持看图'} disabled={busy || reading} onClick={() => fileRef.current?.click()}>＋ 图片/视频</button>
          <textarea rows={2} style={{ flex: 1 }} value={input} onChange={e => setInput(e.target.value)}
            onPaste={e => { const fs = Array.from(e.clipboardData.files || []); if (fs.length) { e.preventDefault(); addFiles(fs) } }}
            onKeyDown={e => { if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); send() } }} placeholder="Enter 发送，Shift+Enter 换行。可以粘贴或拖入图片、视频" />
          {busy ? <button onClick={() => abortRef.current?.abort()}>停止</button> : <button className="primary" disabled={!m || reading || (!input.trim() && !atts.length)} onClick={send}>发送</button>}
        </div>
        <div className="row gap-s wrap small muted" style={{ marginTop: 6 }}>
          <span>视频抽帧</span>
          <select value={frames} onChange={e => setFrames(+e.target.value)}>{[4, 6, 8, 12].map(n => <option key={n} value={n}>{n} 帧</option>)}</select>
          <span>· Ollama 不能直接读视频，面板会在浏览器里均匀截取几帧当作图片发给视觉模型，帧越多越准但越慢。</span>
        </div>
        <p className="muted small">输出方面：Ollama 在 Linux 上目前只能输出文字（包括看图/看视频后的描述、问答、OCR 等），还不能生成图片或视频。Ollama 的文生图目前只是 macOS 上的实验功能，Linux 版会直接报 “image generation models are not currently supported”。</p>
        {preview && <div className="lightbox" onClick={() => setPreview(null)}><img src={preview} /></div>}
      </div>
    </div>
  )
}
