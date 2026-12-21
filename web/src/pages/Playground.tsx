import { useEffect, useRef, useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, Empty, ErrorBox, Modal, useLoad, useToast } from '../ui'
import Markdown from './Markdown'
import type { Me } from '../App'

// images: full-size base64 (no data: prefix) sent to the model; thumbs: small data URLs for display
type Msg = { role: 'user' | 'assistant' | 'system'; content: string; thinking?: string; stats?: string; images?: string[]; thumbs?: string[]; note?: string }
type Attach = { kind: 'image' | 'video'; name: string; images: string[]; thumbs: string[]; note?: string }

// settings per user (never shared between accounts on the same browser)
const storeKey = (uid: number) => 'odk_chat_v3_' + uid
// the open conversation (with full images) survives page switches; it is reset when the account changes
let mem: { uid: number; convId: number; msgs: Msg[] } | null = null

function load(uid: number) {
  try { return JSON.parse(localStorage.getItem(storeKey(uid)) || '{}') } catch { return {} }
}

function persist(uid: number, data: any) {
  const STORE = storeKey(uid)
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
  const toast = useToast()
  const models = useLoad(() => get('/models/all'), [])
  const convs = useLoad(() => get<any[]>('/chat/conversations'), [])
  const saved = load(me.id)
  if (mem && mem.uid !== me.id) mem = null
  const [mode, setMode] = useState<'chat' | 'embed'>('chat')
  const [model, setModel] = useState<string>(saved.model || '')
  const [system, setSystem] = useState<string>(saved.system || '')
  const [think, setThink] = useState<string>(saved.think || 'default')
  const [convId, setConvIdRaw] = useState<number>(mem?.convId || 0)
  const [msgs, setMsgsRaw] = useState<Msg[]>(mem?.msgs || [])
  const setMsgs = (v: Msg[]) => { mem = { uid: me.id, convId: mem?.convId || 0, msgs: v }; setMsgsRaw(v) }
  const setConvId = (id: number) => { mem = { uid: me.id, convId: id, msgs: mem?.msgs || [] }; setConvIdRaw(id) }
  const [input, setInput] = useState('')
  const [atts, setAtts] = useState<Attach[]>([])
  const [frames, setFrames] = useState<number>(saved.frames || 6)
  const [reading, setReading] = useState(false)
  const [preview, setPreview] = useState<string | null>(null)
  const [showMem, setShowMem] = useState(false)
  const fileRef = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const abortRef = useRef<AbortController | null>(null)
  const chatRef = useRef<HTMLDivElement>(null)
  const taRef = useRef<HTMLTextAreaElement>(null)
  const [showOpts, setShowOpts] = useState(false)
  useEffect(() => { // grow the input with its text, up to ~8 lines
    const t = taRef.current; if (!t) return
    t.style.height = 'auto'; t.style.height = Math.min(t.scrollHeight, 200) + 'px'
  }, [input])

  const all = models.data?.models || []
  const list = all.filter(canChat)
  const embedModels = all.filter((x: any) => !canChat(x))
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

  useEffect(() => { persist(me.id, { model: m, system, think, frames }) }, [m, system, think, frames])
  useEffect(() => { chatRef.current?.scrollTo(0, chatRef.current.scrollHeight) }, [msgs])
  useEffect(() => () => abortRef.current?.abort(), [])

  const openConv = async (id: number) => {
    if (busy) return
    try {
      const r = await get(`/chat/conversations/${id}`)
      setMsgs(r.messages || []); setConvId(id); setErr('')
      if (r.conversation?.model) setModel(r.conversation.model)
    } catch (e: any) { setErr(e.message) }
  }
  const newConv = () => { if (busy) return; setMsgs([]); setConvId(0); setAtts([]); setErr('') }
  const saveConv = async (all: Msg[], id: number) => {
    const body = { title: (all.find(x => x.role === 'user')?.content || '新对话').slice(0, 40), model: m, messages: all.map(x => ({ ...x, images: undefined })) }
    try {
      if (id) await put(`/chat/conversations/${id}`, body)
      else { const r = await post('/chat/conversations', body); setConvId(r.id); id = r.id }
      convs.reload()
    } catch { /* saving is best effort */ }
    return id
  }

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
    let content = '', thinking = '', device = ''
    let final: Msg[] = history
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
      device = decodeURIComponent(res.headers.get('X-OllamaDeck-Device') || '')
      const reader = res.body.getReader()
      const dec = new TextDecoder()
      let buf = ''
      let fin: any = null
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
          if (j.done) fin = j
          setMsgs([...history, { role: 'assistant', content, thinking }])
        }
      }
      let stats = ''
      if (fin) {
        const tps = fin.eval_count && fin.eval_duration ? (fin.eval_count / (fin.eval_duration / 1e9)).toFixed(1) : '-'
        const load = fin.load_duration > 1e9 ? ` · 加载模型 ${(fin.load_duration / 1e9).toFixed(1)}s` : ''
        stats = `${m}${device ? ' @ ' + device : ''} · 首字 ${((firstTok - started) / 1000).toFixed(1)}s · 共 ${((performance.now() - started) / 1000).toFixed(1)}s · 输出 ${fin.eval_count || 0} tokens · ${tps} tokens/秒${load}`
      }
      final = [...history, { role: 'assistant', content, thinking, stats }]
      setMsgs(final)
    } catch (e: any) {
      if (e.name === 'AbortError') {
        final = [...history, { role: 'assistant', content: content + (content ? '\n\n' : '') + '（已停止）', thinking }]
      } else {
        setErr(e.message)
        final = content || thinking ? [...history, { role: 'assistant', content, thinking }] : history
      }
      setMsgs(final)
    } finally {
      setBusy(false)
      abortRef.current = null
    }
    if (final.length) await saveConv(final, convId)
  }

  const remember = async (text: string) => {
    try { await post('/chat/memories', { content: text.slice(0, 500) }); toast('已加入我的记忆') } catch (e: any) { toast(e.message, 'err') }
  }
  const copyText = (t: string) => navigator.clipboard && window.isSecureContext ? navigator.clipboard.writeText(t) : Promise.resolve((() => { const ta = document.createElement('textarea'); ta.value = t; document.body.appendChild(ta); ta.select(); document.execCommand('copy'); ta.remove() })())
  const opt = (x: any) => `${x.name}${x.tps ? ` · ${x.tps.toFixed(1)} tok/s` : ''}${x.strengths ? ' · ' + x.strengths : ''}`

  return (
    <div>
      <div className="row between wrap"><h1>对话</h1>
        <div className="seg">
          <button className={mode === 'chat' ? 'active' : ''} onClick={() => setMode('chat')}>对话</button>
          <button className={mode === 'embed' ? 'active' : ''} onClick={() => setMode('embed')}>向量测试{embedModels.length ? `（${embedModels.length}）` : ''}</button>
        </div>
      </div>
      {mode === 'embed' ? <EmbedTest models={embedModels} /> : (
      <div className="chat-layout">
        <div className="card">
          <button className="primary block" disabled={busy} onClick={newConv}>＋ 新对话</button>
          <div className="chat-list" style={{ marginTop: 8 }}>
            {(convs.data || []).length === 0 && <span className="muted small">对话会自动保存到你的账号，换浏览器也能看到。</span>}
            {(convs.data || []).map((c: any) => (
              <a key={c.id} href="#/chat" className={c.id === convId ? 'active' : ''} onClick={e => { e.preventDefault(); openConv(c.id) }} title={fmtTime(c.updated_at)}>
                <span className="t">{c.title || '新对话'}</span>
                <button className="ghost small" onClick={async e => { e.stopPropagation(); e.preventDefault(); if (confirm('删除这个对话？')) { await del('/chat/conversations/' + c.id); if (c.id === convId) newConv(); convs.reload() } }}>×</button>
              </a>
            ))}
          </div>
          <button className="ghost small block" style={{ marginTop: 8 }} onClick={() => setShowMem(true)}>我的画像与记忆</button>
        </div>
        <div className="card chat-main">
          <div className="chat-top">
            <select className="model-pick" value={m} onChange={e => setModel(e.target.value)} disabled={busy}>
              {list.length === 0 && <option value="">没有可对话的模型</option>}
              {list.map((x: any) => <option key={x.name} value={x.name}>{opt(x)}</option>)}
            </select>
            {cur && <span className="row gap-s small">
              {(cur.capabilities?.length ? cur.capabilities : ['completion']).filter((c: string) => c !== 'completion').map((c: string) => <span key={c} className={'badge ' + (c === 'vision' ? 'ok' : 'muted')}>{CAP[c] || c}</span>)}
              {cur.tps > 0 && <span className="badge info">{cur.tps.toFixed(1)} tok/s</span>}
            </span>}
            <span style={{ flex: 1 }} />
            <button className={'ghost small' + (showOpts ? ' active' : '')} onClick={() => setShowOpts(!showOpts)}>⚙ 设置</button>
          </div>
          {showOpts && <div className="chat-opts">
            <div className="row gap-s wrap">
              <select value={think} onChange={e => setThink(e.target.value)} title="对 qwen3、deepseek-r1 等推理模型有效">
                <option value="default">思考：模型默认</option>
                <option value="on">思考：开</option>
                <option value="off">思考：关（更快）</option>
              </select>
              <span className="small muted">视频抽帧</span>
              <select value={frames} onChange={e => setFrames(+e.target.value)}>{[4, 6, 8, 12].map(n => <option key={n} value={n}>{n} 帧</option>)}</select>
              <button className="ghost small" onClick={models.reload}>刷新模型</button>
            </div>
            <textarea rows={2} placeholder="系统提示词（可选），例如：你是一名资深 Go 工程师，回答简洁" value={system} onChange={e => setSystem(e.target.value)} />
            <div className="small muted">
              {cur?.strengths && <div>擅长：{cur.strengths}</div>}
              {!vision && <div>当前模型只能处理文字{visionModels.length ? `，发图片请换：${visionModels.join('、')}` : ''}。</div>}
              {embedModels.length > 0 && <div>{embedModels.map((x: any) => x.name).join('、')} 是向量模型，不能对话，可在右上角「向量测试」试用。</div>}
              {me.system_prompt && <div>管理员为你的账号设置了预设提示词，会自动附加在系统提示词后面。</div>}
              <div>请求会自动发到有这个模型、速度最快且空闲的设备；对话用量计入你的套餐。视频会在浏览器里均匀截取几帧发给视觉模型。</div>
            </div>
          </div>}
          <div className="chat" ref={chatRef}>
            {msgs.length === 0 && <div className="chat-empty">
              <div className="chat-hello">有什么可以帮你？</div>
              {list.length ? <div className="chips">
                {['用三句话解释什么是大语言模型', '帮我写一封请假邮件', '把下面这段话翻译成英文：', '写一个 Python 函数判断素数'].map(t => <button key={t} className="chip" onClick={() => setInput(t)}>{t}</button>)}
              </div> : <p className="muted">还没有可对话的模型，先去 <a href="#/models">模型</a> 页拉取一个</p>}
            </div>}
            {msgs.map((x, i) => (
              <div key={i} className={'msg ' + x.role}>
                {x.role === 'assistant' && <div className="avatar">AI</div>}
                <div className="msg-body">
                  {x.thinking && <details className="thinking" open={busy && i === msgs.length - 1 && !x.content}><summary>思考过程</summary><div>{x.thinking}</div></details>}
                  {x.thumbs && x.thumbs.length > 0 && <div className="thumbs">{x.thumbs.map((t, k) => <img key={k} src={t} onClick={() => setPreview(t)} />)}</div>}
                  {(x.content || x.role === 'user' || !x.thinking) && (
                    x.role === 'assistant'
                      ? <div className="md">{x.content ? <Markdown text={x.content} /> : busy && i === msgs.length - 1 ? <span className="typing"><i /><i /><i /></span> : null}</div>
                      : x.content ? <div className="bubble user">{x.content}</div> : null
                  )}
                  {x.note && <div className="muted small">{x.note}</div>}
                  {x.images === undefined && x.thumbs && x.thumbs.length > 0 && x.role === 'user' && !busy && <div className="muted small">（历史对话里的原图不再保留，继续追问需要重新上传）</div>}
                  {!(busy && i === msgs.length - 1) && <div className="msg-actions">
                    {x.stats && <span>{x.stats}</span>}
                    {x.content && <button className="ghost small" onClick={() => copyText(x.content).then(() => toast('已复制'))}>复制</button>}
                    {x.role === 'user' && <button className="ghost small" onClick={() => remember(x.content)}>记住这条</button>}
                  </div>}
                </div>
              </div>
            ))}
          </div>
          <ErrorBox error={err} />
          <div className="composer-box" onDragOver={e => e.preventDefault()} onDrop={e => { e.preventDefault(); addFiles(e.dataTransfer.files) }}>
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
            <textarea ref={taRef} rows={1} value={input} onChange={e => setInput(e.target.value)}
              onPaste={e => { const fs = Array.from(e.clipboardData.files || []); if (fs.length) { e.preventDefault(); addFiles(fs) } }}
              onKeyDown={e => { if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); send() } }}
              placeholder={m ? `给 ${m} 发消息（Enter 发送，Shift+Enter 换行）` : '先选择模型'} />
            <div className="composer-row">
              <input ref={fileRef} type="file" accept="image/*,video/*" multiple hidden onChange={e => addFiles(e.target.files)} />
              <button className="icon-btn" title={vision ? '添加图片或视频（也可以直接粘贴或拖进来）' : '当前模型不支持看图'} disabled={busy || reading || !vision} onClick={() => fileRef.current?.click()}>📎</button>
              <span style={{ flex: 1 }} />
              {busy ? <button className="send-btn stop" title="停止" onClick={() => abortRef.current?.abort()}>■</button>
                : <button className="send-btn" title="发送" disabled={!m || reading || (!input.trim() && !atts.length)} onClick={send}>↑</button>}
            </div>
          </div>
          {preview && <div className="lightbox" onClick={() => setPreview(null)}><img src={preview} /></div>}
        </div>
      </div>)}
      {showMem && <MemoryPanel onClose={() => setShowMem(false)} />}
    </div>
  )
}

function MemoryPanel({ onClose }: { onClose: () => void }) {
  const toast = useToast()
  const d = useLoad(() => get('/chat/profile'), [])
  const [profile, setProfile] = useState<string | null>(null)
  const [add, setAdd] = useState('')
  const p = profile ?? d.data?.profile ?? ''
  return (
    <Modal title="我的画像与记忆" onClose={onClose} wide>
      <p className="small">这些内容只属于你的账号，每次在「对话」里提问时会自动作为背景信息发给模型；其他用户（包括管理员的对话）看不到、也不会用到。通过 API 密钥调用时不附加。</p>
      <h4>用户画像</h4>
      <textarea rows={4} value={p} onChange={e => setProfile(e.target.value)} placeholder="例如：我是后端工程师，常用 Go 和 PostgreSQL；回答请用简体中文，先给结论。" />
      <button className="small" onClick={async () => { try { await put('/chat/profile', { profile: p }); toast('已保存') } catch (e: any) { toast(e.message, 'err') } }}>保存画像</button>
      <h4>记忆（{d.data?.memories?.length || 0}/100）</h4>
      <ul className="mem-list">
        {(d.data?.memories || []).map((x: any) => <li key={x.id}><span>{x.content}</span><button className="ghost small danger" onClick={async () => { await del('/chat/memories/' + x.id); d.reload() }}>删除</button></li>)}
      </ul>
      <div className="row gap-s">
        <input value={add} onChange={e => setAdd(e.target.value)} placeholder="添加一条记忆，例如：我的项目叫 OllamaDeck" />
        <button disabled={!add.trim()} onClick={async () => { try { await post('/chat/memories', { content: add }); setAdd(''); d.reload() } catch (e: any) { toast(e.message, 'err') } }}>添加</button>
      </div>
    </Modal>
  )
}

function EmbedTest({ models }: { models: any[] }) {
  const [model, setModel] = useState(models[0]?.name || '')
  const [a, setA] = useState('今天天气很好，适合出去散步。')
  const [b, setB] = useState('外面阳光明媚，很适合户外活动。')
  const [r, setR] = useState<any>(null)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  if (!models.length) return <div className="card"><Empty>还没有向量模型。需要做知识库检索（RAG）时，可以在「模型」页拉取 bge-m3、mxbai-embed-large 或 nomic-embed-text。</Empty></div>
  const run = async () => {
    setErr(''); setBusy(true)
    try { setR(await post('/playground/embed', { model, input: [a, b].filter(x => x.trim()) })) } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <div className="card">
      <p className="small">向量模型（embedding）把一段文字转成一串数字（向量），意思相近的文字向量也相近。它们用在知识库检索、相似度搜索、去重等场景，<b>不能对话</b>。在 Open WebUI 等客户端里把它设成“嵌入模型”，或调用 <code>/v1/embeddings</code>、<code>/api/embed</code> 接口使用。</p>
      <select value={model} onChange={e => setModel(e.target.value)}>{models.map((x: any) => <option key={x.name} value={x.name}>{x.name}</option>)}</select>
      <div className="grid-2" style={{ marginTop: 8 }}>
        <textarea rows={3} value={a} onChange={e => setA(e.target.value)} placeholder="文字 1" />
        <textarea rows={3} value={b} onChange={e => setB(e.target.value)} placeholder="文字 2（可选，用来算相似度）" />
      </div>
      <button className="primary" disabled={busy || !a.trim()} onClick={run}>{busy ? '计算中…' : '生成向量'}</button>
      <ErrorBox error={err} />
      {r && <div className="small" style={{ marginTop: 8 }}>
        <div>维度：<b>{r.dims}</b> · 耗时 {r.ms} ms · 设备 {r.device}</div>
        <div className="muted">前 8 个数值：{(r.preview || []).map((v: number) => v.toFixed(4)).join(', ')} …</div>
        {r.similarity !== undefined && <div>两段文字的相似度（余弦）：<Badge kind={r.similarity > 0.75 ? 'ok' : r.similarity > 0.5 ? 'warn' : 'muted'}>{r.similarity.toFixed(3)}</Badge> <span className="muted">越接近 1 越相似</span></div>}
      </div>}
    </div>
  )
}
