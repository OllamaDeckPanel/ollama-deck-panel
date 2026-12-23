import { LibraryTab, LibEdit, MarkBadge, MarkModal, markOf, postForce, useMarks } from './ModelLib'
import React, { useEffect, useState } from 'react'
import { get, post, api, fmtBytes, fmtTime, setCurrentDevice, getCurrentDevice } from '../api'
import { Badge, Empty, ErrorBox, Field, Modal, Progress, useLoad, useToast } from '../ui'
import { useHashTab } from '../SettingsSearch'
import type { Me } from '../App'
import { KindIcons } from './ModelKind'
import { t as tr, useLang, getLang } from '../i18n'

export function Tasks({ types, onFinish }: { types?: string[]; onFinish?: () => void }) {
  const [tasks, setTasks] = useState<any[]>([])
  const [open, setOpen] = useState<string>('')
  useEffect(() => {
    let prevRunning = 0
    let stop = false
    const tick = async () => {
      try {
        const t = await get<any[]>('/tasks')
        const list = types ? t.filter(x => types.includes(x.type)) : t
        const running = list.filter(x => x.status === 'running').length
        if (prevRunning > running && onFinish) onFinish()
        prevRunning = running
        if (!stop) setTasks(list.slice(0, 8))
      } catch { }
      if (!stop) setTimeout(tick, 1500)
    }
    tick()
    return () => { stop = true }
  }, [])
  if (tasks.length === 0) return null
  return (
    <div className="card">
      <div className="row between"><h3>后台任务</h3>{tasks.some(t => t.status !== 'running') && <button className="ghost small" onClick={async () => { await post('/tasks/clear'); setTasks(tasks.filter(t => t.status === 'running')) }}>清除已完成</button>}</div>
      {tasks.map(t => (
        <div key={t.id} className="task">
          <div className="row between">
            <div>
              <b>{t.title}</b>{' '}
              {t.status === 'running' ? <Badge kind="info">进行中</Badge> : t.status === 'success' ? <Badge kind="ok">完成</Badge> : t.status === 'cancelled' ? <Badge>已取消</Badge> : <Badge kind="err">失败</Badge>}
            </div>
            <div className="row gap-s">
              {t.log?.length > 0 && <button className="ghost small" onClick={() => setOpen(open === t.id ? '' : t.id)}>日志</button>}
              {t.status === 'running' && <button className="ghost small" onClick={() => post(`/tasks/${t.id}/cancel`)}>取消</button>}
            </div>
          </div>
          {t.status === 'running' && <Progress value={t.progress} />}
          <div className={'small ' + (t.status === 'failed' ? 'err-text' : 'muted')}>{t.message}</div>
          {t.type === 'pull' && t.status === 'failed' && /^拉取模型 /.test(t.title) && <button className="small" onClick={async () => {
            const n = t.title.replace(/^拉取模型 /, '').replace(/ → .*$/, '')
            try { await postForce('/models/pull-cli', { name: n }) } catch (e: any) { alert(e.message) }
          }}>用命令行重试</button>}
          {t.need_signin && <a className="btn primary small" href="#/ollama" onClick={() => setTimeout(() => document.getElementById('account')?.scrollIntoView(), 300)}>去登录 ollama.com</a>}
          {open === t.id && <pre className="log">{t.log.join('\n')}</pre>}
        </div>
      ))}
    </div>
  )
}

export default function Models({ me }: { me: Me }) {
  useLang()
  const isAdmin = me.role === 'admin'
  const [tab, setTab] = useHashTab(['installed', 'pull', 'library', 'create', 'import'])
  const devs = useLoad(() => (isAdmin ? get('/devices') : Promise.resolve(null)), [])
  const [dev, setDev] = useState<number>(() => { const v = Number(localStorage.getItem('odk_model_device') || 0); localStorage.removeItem('odk_model_device'); return v || getCurrentDevice() })
  useEffect(() => {
    if (!isAdmin || !devs.data) return
    const ok = devs.data.devices.find((d: any) => d.id === dev)
    const id = ok ? dev : devs.data.local_id
    setCurrentDevice(id); setDev(id)
  }, [devs.data])
  useEffect(() => () => setCurrentDevice(0), [])
  const ready = !isAdmin || (devs.data && getCurrentDevice() === dev && dev > 0)
  const m = useLoad(() => (ready ? get(isAdmin ? '/models' : '/models/all') : new Promise(() => { })), [ready, dev])
  const cur = devs.data?.devices.find((d: any) => d.id === dev)
  return (
    <div>
      <div className="row between wrap">
        <h1>{tr('models.title')}</h1>
        {isAdmin && devs.data && (
          <div className="row gap-s">
            <span className="muted small">管理设备</span>
            <select value={dev} onChange={e => { const id = Number(e.target.value); setCurrentDevice(id); setDev(id) }}>
              {devs.data.devices.map((d: any) => <option key={d.id} value={d.id}>{d.name}{d.group_name ? ` · ${d.group_name}` : ''}{!d.enabled ? '（已停用）' : d.status?.online ? '' : '（离线）'}</option>)}
            </select>
            <a className="btn small ghost" href="#/devices">设备管理</a>
          </div>
        )}
      </div>
      {isAdmin && cur && !cur.status?.online && <div className="alert warn small">{cur.name} 当前不在线{cur.status?.error ? '：' + cur.status.error : ''}。到「设备」页检查连接或安装 Ollama。</div>}
      {isAdmin && (
        <div className="tabs">
          {([['installed', '已安装'], ['pull', '拉取模型'], ['library', '常用库 / 不适合记录'], ['create', '自定义模型'], ['import', '导入 GGUF']] as const).map(([id, l]) => (
            <button key={id} className={tab === id ? 'active' : ''} onClick={() => setTab(id)}>{l}</button>
          ))}
        </div>
      )}
      {isAdmin && <Tasks types={['pull', 'create', 'import', 'load', 'bench']} onFinish={m.reload} />}
      {tab === 'installed' && <Installed m={m} isAdmin={isAdmin} />}
      {tab === 'pull' && <Pull onStarted={() => {}} installed={m.data?.models || []} />}
      {tab === 'library' && <LibraryTab />}
      {tab === 'create' && <Create models={m.data?.models || []} />}
      {tab === 'import' && <ImportGGUF />}
    </div>
  )
}

function Installed({ m, isAdmin }: { m: ReturnType<typeof useLoad<any>>; isAdmin: boolean }) {
  const toast = useToast()
  const [show, setShow] = useState<any>(null)
  const [copyFrom, setCopyFrom] = useState('')
  const [copyTo, setCopyTo] = useState('')
  const marks = useMarks()
  const [markFor, setMarkFor] = useState<string>('')
  const [libAdd, setLibAdd] = useState<any>(null)
  if (m.error) return <ErrorBox error={tr('models.load_fail') + m.error} />
  if (!m.data) return <p className="muted">{tr('models.loading')}</p>
  const running: Record<string, any> = {}
  for (const r of m.data.running) running[r.name] = r
  const act = async (fn: () => Promise<any>, ok: string) => {
    try { await fn(); toast(ok); m.reload() } catch (e: any) { toast(e.message, 'err') }
  }
  return (
    <div className="card">
      <div className="row between"><h3>{tr(isAdmin ? 'models.installed' : 'models.available', { n: m.data.models.length })}</h3><button className="ghost small" onClick={m.reload}>{tr('models.refresh')}</button></div>
      {isAdmin && <p className="muted small">在终端用 <code>ollama pull</code> 下载的模型这里看不到？到 <a href="#/ollama">Ollama 服务 → 找回终端下载的模型</a> 扫描并导入。</p>}
      {m.data.models.length === 0 ? <Empty>{tr(m.data.empty_reason ? 'models.none_' + m.data.empty_reason : 'models.empty')}{isAdmin && '到「拉取模型」选一个，纯 CPU 机器推荐 qwen3:1.7b 或 qwen2.5:1.5b。'}</Empty> : (
        <div className="table-wrap"><table>
          <thead><tr><th>{tr('models.name')}</th><th>{tr('models.params')}</th><th>{tr('models.quant')}</th><th>{tr('models.size')}</th><th>{tr('models.modified')}</th><th>{tr('models.status')}</th>{isAdmin && <th></th>}</tr></thead>
          <tbody>
            {m.data.models.map((x: any) => {
              const r = running[x.name]
              return (
                <tr key={x.name}>
                  <td>{x.icon ? x.icon + ' ' : <KindIcons kinds={x.kinds} />}<b>{x.title || x.name}</b> {x.title && <code>{x.name}</code>} <MarkBadge mark={markOf(marks.data, x.name)} />{x.description && <div className="muted small">{x.description}</div>}<div className="muted small">{x.details?.family} <CapBadges m={x} /></div></td>
                  <td>{x.details?.parameter_size}</td>
                  <td>{x.details?.quantization_level}</td>
                  <td>{x.size ? fmtBytes(x.size) : '-'}</td>
                  <td className="small">{x.modified_at ? new Date(x.modified_at).toLocaleString(getLang(), { hour12: false }) : '-'}</td>
                  <td>{r ? <Badge kind="ok">{tr('models.loaded')}{r.size_vram ? ' · GPU ' + fmtBytes(r.size_vram) : ' · CPU'}</Badge> : <Badge>{tr('models.idle')}</Badge>}</td>
                  {isAdmin && (
                    <td className="actions">
                      <button className="ghost small" onClick={async () => setShow({ name: x.name, ...(await post('/models/show', { name: x.name })) })}>详情</button>
                      {r ? <button className="ghost small" onClick={() => act(() => post('/models/unload', { name: x.name }), '已卸载')}>卸载</button>
                        : <button className="ghost small" onClick={() => act(() => post('/models/load', { name: x.name }), '开始加载')}>预加载</button>}
                      <button className="ghost small" onClick={() => { setCopyFrom(x.name); setCopyTo(x.name.split(':')[0] + '-copy') }}>复制</button>
                      <button className="ghost small" title="加入常用模型库" onClick={() => setLibAdd({ name: x.name, note: '', tags: '' })}>☆</button>
                      <button className="ghost small" onClick={() => setMarkFor(x.name)}>{markOf(marks.data, x.name) ? '改标记' : '标记不适合'}</button>
                      <button className="ghost small danger" onClick={() => confirm(`删除模型 ${x.name}？${markOf(marks.data, x.name) ? '' : '\n\n提示：如果是因为不适合这台设备而删除，可以先点「标记不适合」记下原因，以后避免重复安装。'}`) && act(() => post('/models/delete', { name: x.name }), '已删除')}>删除</button>
                    </td>
                  )}
                </tr>
              )
            })}
          </tbody>
        </table></div>
      )}
      {show && (
        <Modal title={show.name} onClose={() => setShow(null)} wide>
          <table className="kv"><tbody>
            <tr><td>能力</td><td>{(show.capabilities || []).join(', ') || '-'}</td></tr>
            <tr><td>参数</td><td><pre className="inline">{show.parameters || '-'}</pre></td></tr>
            <tr><td>上下文</td><td>{Object.entries(show.model_info || {}).filter(([k]) => k.endsWith('context_length')).map(([, v]) => String(v)).join('') || '-'}</td></tr>
          </tbody></table>
          <h4>Modelfile</h4>
          <pre className="log">{show.modelfile}</pre>
        </Modal>
      )}
      {markFor && <MarkModal model={markFor} device={getCurrentDevice()} mark={markOf(marks.data, markFor)} onClose={ch => { setMarkFor(''); if (ch) marks.reload() }} />}
      {libAdd && <LibEdit item={libAdd} onClose={() => setLibAdd(null)} />}
      {copyFrom && (
        <Modal title={'复制 ' + copyFrom} onClose={() => setCopyFrom('')}>
          <Field label="新名称"><input value={copyTo} onChange={e => setCopyTo(e.target.value)} /></Field>
          <button className="primary" onClick={() => act(() => post('/models/copy', { source: copyFrom, destination: copyTo }), '已复制').then(() => setCopyFrom(''))}>复制</button>
        </Modal>
      )}
    </div>
  )
}

function PullURL() {
  const toast = useToast()
  const [url, setUrl] = useState('')
  const [name, setName] = useState('')
  const [err, setErr] = useState('')
  const go = async () => {
    setErr('')
    try { const r = await postForce('/models/pull-url', { url: url.trim(), name: name.trim() }); if (!r) return; toast('开始拉取 ' + r.model); setUrl(''); setName('') } catch (e: any) { setErr(e.message) }
  }
  return (
    <div className="card">
      <h3>通过链接拉取（Hugging Face / GGUF 直链）</h3>
      <div className="row gap-s wrap">
        <input style={{ flex: 3, minWidth: 260 }} placeholder="https://huggingface.co/用户/仓库/blob/main/xxx-Q4_K_M.gguf" value={url} onChange={e => setUrl(e.target.value)} />
        <input style={{ flex: 1, minWidth: 140 }} placeholder="模型名（直链时可选）" value={name} onChange={e => setName(e.target.value)} />
        <button className="primary" disabled={!url.trim()} onClick={go}>拉取</button>
      </div>
      <ErrorBox error={err} />
      <ul className="muted small">
        <li>Hugging Face 仓库或 <code>.gguf</code> 文件链接会自动转换成 Ollama 原生的 <code>hf.co/用户/仓库:量化</code> 拉取（文件名里的 Q4_K_M、Q8_0 等就是量化标签）。</li>
        <li>只能拉取 <b>GGUF</b> 格式。只有 safetensors 的仓库 Ollama 无法直接运行，请在仓库的 “Quantizations” 里找对应的 GGUF 版本（常见发布者：bartowski、unsloth、Qwen 官方 *-GGUF）。</li>
        <li>其他网站的 <code>.gguf</code> 直链：由所选设备自己下载后导入，不经过管理端，适合 Vast 等带宽大的机器。</li>
        <li>拉不下来多半是服务器访问 huggingface.co 不通：可在「设置」里填 Hugging Face 镜像地址（只对直链下载生效），或给 Ollama 配置代理。</li>
      </ul>
    </div>
  )
}

function Pull({ installed }: { onStarted: () => void; installed: any[] }) {
  const toast = useToast()
  const cat = useLoad(() => get<any[]>('/catalog'), [])
  const sys = useLoad(() => get('/system'), [])
  const [name, setName] = useState('')
  const [kind, setKind] = useState('all')
  const marks = useMarks()
  const have = new Set(installed.map((m: any) => m.name))
  const pull = async (n: string) => {
    try { if (await postForce('/models/pull', { name: n })) toast('开始拉取 ' + n) } catch (e: any) { toast(e.message, 'err') }
  }
  const pullCLI = async (n: string) => {
    try { const r = await postForce('/models/pull-cli', { name: n }); if (r) toast('开始命令行拉取 ' + r.model) } catch (e: any) { toast(e.message, 'err') }
  }
  const mem = sys.data?.mem_total_gb || 0
  const cpu = sys.data?.gpu?.mode === 'cpu'
  const vram = (sys.data?.gpu?.vram_mb || 0) / 1024
  const fit = (c: any) => {
    if (!cpu && vram >= c.min_ram_gb) return { kind: 'ok' as const, text: 'GPU 可跑' }
    if (mem && mem < c.min_ram_gb) return { kind: 'err' as const, text: '内存不足' }
    if (cpu) return c.cpu === 'good' ? { kind: 'ok' as const, text: 'CPU 流畅' } : c.cpu === 'ok' ? { kind: 'info' as const, text: 'CPU 可用' } : { kind: 'warn' as const, text: 'CPU 较慢' }
    return { kind: 'info' as const, text: '部分放 GPU' }
  }
  return (
    <>
      <div className="card">
        <h3>按名称拉取</h3>
        <div className="row gap-s">
          <input placeholder="例如 qwen3:4b、llama3.2:3b、hf.co/用户/仓库:Q4_K_M" value={name} onChange={e => setName(e.target.value)} style={{ flex: 1 }} />
          <button className="primary" disabled={!name.trim()} onClick={() => pull(name.trim())}>拉取</button>
          <button disabled={!name.trim()} title="在设备上执行 ollama pull 命令，和在终端里操作一样" onClick={() => pullCLI(name.trim())}>命令行拉取</button>
        </div>
        <p className="muted small">可以直接粘贴 <code>ollama pull …</code> / <code>ollama run …</code> 命令或 ollama.com 的模型网址，会自动提取模型名。拉取失败时，后台任务里会显示原因；如果在终端里能拉取成功，试试「命令行拉取」，它在设备上执行同样的 <code>ollama pull</code> 命令并显示完整输出。</p>
        <p className="muted small">名称带 <code>-cloud</code> 的云端模型和私有模型需要先在 <a href="#/ollama">Ollama 服务</a> 页登录 ollama.com 账号。模型名可在 <a href="https://ollama.com/library" target="_blank" rel="noreferrer">ollama.com/library</a> 查找；也支持 Hugging Face 上的 GGUF 仓库（hf.co/…）。</p>
      </div>
      <PullURL />
      <div className="card">
        <div className="row between">
          <h3>推荐模型 {cpu && <Badge kind="info">本机为纯 CPU，已按 CPU 体验标注</Badge>}</h3>
          <select value={kind} onChange={e => setKind(e.target.value)}>
            <option value="all">全部</option><option value="chat">对话</option><option value="reasoning">推理</option>
            <option value="code">代码</option><option value="vision">视觉</option><option value="embed">向量</option>
          </select>
        </div>
        <div className="table-wrap"><table>
          <thead><tr><th>模型</th><th>说明</th><th>下载</th><th>建议内存</th><th>本机</th><th></th></tr></thead>
          <tbody>
            {(cat.data || []).filter(c => kind === 'all' || c.kind === kind).map(c => {
              const f = fit(c)
              return (
                <tr key={c.name}>
                  <td><b>{c.name}</b></td><td>{c.desc}</td><td>{c.size_gb} GB</td><td>{c.min_ram_gb} GB</td>
                  <td><Badge kind={f.kind}>{f.text}</Badge></td>
                  <td>{have.has(c.name) || have.has(c.name + ':latest') ? <Badge kind="ok">已安装</Badge> : <>{markOf(marks.data, c.name) && <><MarkBadge mark={markOf(marks.data, c.name)} /> </>}<button className="small" onClick={() => pull(c.name)}>拉取</button></>}</td>
                </tr>
              )
            })}
          </tbody>
        </table></div>
      </div>
    </>
  )
}

const PARAMS = [
  { k: 'temperature', label: 'temperature（随机性）', ph: '0.8' },
  { k: 'num_ctx', label: 'num_ctx（上下文长度）', ph: '4096' },
  { k: 'top_p', label: 'top_p', ph: '0.9' },
  { k: 'top_k', label: 'top_k', ph: '40' },
  { k: 'repeat_penalty', label: 'repeat_penalty', ph: '1.1' },
  { k: 'num_predict', label: 'num_predict（最大输出）', ph: '-1' },
  { k: 'num_thread', label: 'num_thread（CPU 线程数）', ph: '自动' },
]

function Create({ models }: { models: any[] }) {
  const toast = useToast()
  const [mode, setMode] = useState<'form' | 'modelfile'>('form')
  const [name, setName] = useState('')
  const [from, setFrom] = useState('')
  const [system, setSystem] = useState('')
  const [params, setParams] = useState<Record<string, string>>({})
  const [stop, setStop] = useState('')
  const [mf, setMf] = useState('FROM qwen3:1.7b\nSYSTEM """你是一个乐于助人的中文助手。"""\nPARAMETER temperature 0.7\nPARAMETER num_ctx 8192\n')
  const [err, setErr] = useState('')
  const preview = () => {
    let s = `FROM ${from || '<基础模型>'}\n`
    if (system) s += `SYSTEM """${system}"""\n`
    for (const p of PARAMS) if (params[p.k]) s += `PARAMETER ${p.k} ${params[p.k]}\n`
    for (const x of stop.split('\n').map(x => x.trim()).filter(Boolean)) s += `PARAMETER stop "${x}"\n`
    return s
  }
  const submit = async () => {
    setErr('')
    try {
      if (mode === 'modelfile') await post('/models/create', { name, modelfile: mf })
      else {
        const p: Record<string, any> = {}
        for (const x of PARAMS) if (params[x.k]) p[x.k] = Number(params[x.k])
        const st = stop.split('\n').map(x => x.trim()).filter(Boolean)
        if (st.length) p.stop = st
        await post('/models/create', { name, from, system, parameters: p })
      }
      toast('开始创建 ' + name)
    } catch (e: any) { setErr(e.message) }
  }
  return (
    <div className="card">
      <div className="row between"><h3>自定义模型</h3>
        <div className="seg">
          <button className={mode === 'form' ? 'active' : ''} onClick={() => setMode('form')}>表单</button>
          <button className={mode === 'modelfile' ? 'active' : ''} onClick={() => setMode('modelfile')}>Modelfile</button>
        </div>
      </div>
      <p className="muted small">在已有模型基础上设置系统提示词和参数，生成一个新名字的模型。不会复制权重文件，几乎不占额外磁盘。</p>
      <Field label="新模型名称" hint="例如 my-assistant 或 support-bot:v1"><input value={name} onChange={e => setName(e.target.value)} /></Field>
      {mode === 'form' ? (
        <div className="grid2">
          <div>
            <Field label="基础模型">
              <select value={from} onChange={e => setFrom(e.target.value)}>
                <option value="">请选择</option>
                {models.map(m => <option key={m.name}>{m.name}</option>)}
              </select>
            </Field>
            <Field label="系统提示词（SYSTEM）"><textarea rows={5} value={system} onChange={e => setSystem(e.target.value)} /></Field>
            <div className="grid2">
              {PARAMS.map(p => (
                <Field key={p.k} label={p.label}><input placeholder={p.ph} value={params[p.k] || ''} onChange={e => setParams({ ...params, [p.k]: e.target.value })} /></Field>
              ))}
            </div>
            <Field label="停止词（每行一个）"><textarea rows={2} value={stop} onChange={e => setStop(e.target.value)} /></Field>
          </div>
          <div><Field label="Modelfile 预览"><pre className="log">{preview()}</pre></Field></div>
        </div>
      ) : (
        <Field label="Modelfile" hint="支持 FROM / SYSTEM / TEMPLATE / PARAMETER / MESSAGE / LICENSE"><textarea className="mono" rows={14} value={mf} onChange={e => setMf(e.target.value)} /></Field>
      )}
      <ErrorBox error={err} />
      <button className="primary" disabled={!name} onClick={submit}>创建模型</button>
    </div>
  )
}

function ImportGGUF() {
  const toast = useToast()
  const [name, setName] = useState('')
  const [file, setFile] = useState<File | null>(null)
  const [path, setPath] = useState('')
  const [system, setSystem] = useState('')
  const [quant, setQuant] = useState('')
  const [pct, setPct] = useState(-2)
  const [err, setErr] = useState('')
  const upload = async () => {
    if (!file) return
    setErr('')
    // send in 32 MB pieces: Cloudflare rejects single requests over 100 MB
    const id = Array.from(crypto.getRandomValues(new Uint8Array(12))).map(b => b.toString(16).padStart(2, '0')).join('')
    const CH = 32 << 20
    setPct(0)
    try {
      for (let off = 0; off < file.size; off += CH) {
        const blob = file.slice(off, Math.min(off + CH, file.size))
        let tries = 0
        for (;;) {
          try {
            await api('POST', `/models/upload-chunk?upload=${id}&offset=${off}`, undefined, blob, { 'Content-Type': 'application/octet-stream' })
            break
          } catch (e: any) {
            if (++tries >= 3) throw e
            await new Promise(r => setTimeout(r, 1500))
          }
        }
        setPct(Math.min(off + CH, file.size) / file.size)
      }
      const q = new URLSearchParams({ filename: file.name, system, quantize: quant })
      await api('POST', '/models/import-gguf?' + q.toString(), { name, upload: id })
      toast('上传完成，正在导入')
    } catch (e: any) { setErr('上传失败: ' + e.message) } finally { setPct(-2) }
  }
  const fromPath = async () => {
    setErr('')
    try { await api('POST', '/models/import-gguf', { name, path }); toast('开始导入') } catch (e: any) { setErr(e.message) }
  }
  return (
    <div className="card">
      <h3>导入 GGUF 文件</h3>
      <p className="muted small">把自己下载或量化好的 .gguf 文件变成 Ollama 模型。单文件模型直接导入；分卷 GGUF 请先合并。</p>
      <Field label="模型名称"><input value={name} onChange={e => setName(e.target.value)} placeholder="例如 my-gguf-model" /></Field>
      <Field label="系统提示词（可选）"><input value={system} onChange={e => setSystem(e.target.value)} /></Field>
      <Field label="重新量化（可选）" hint="只对 F16/F32 的 GGUF 有效">
        <select value={quant} onChange={e => setQuant(e.target.value)}>
          <option value="">不量化</option><option>q4_K_M</option><option>q4_K_S</option><option>q8_0</option>
        </select>
      </Field>
      <div className="grid2">
        <div className="sub-card">
          <h4>方式一：从浏览器上传</h4>
          <input type="file" accept=".gguf" onChange={e => setFile(e.target.files?.[0] || null)} />
          {pct >= 0 && <Progress value={pct} />}
          <button className="primary" disabled={!name || !file || pct >= 0} onClick={upload}>上传并导入</button>
        </div>
        <div className="sub-card">
          <h4>方式二：服务器上已有文件</h4>
          <input placeholder="/data/models/xxx.gguf" value={path} onChange={e => setPath(e.target.value)} />
          <p className="muted small">文件需要能被 ollamadeck 用户读取。</p>
          <button className="primary" disabled={!name || !path} onClick={fromPath}>导入</button>
        </div>
      </div>
      <ErrorBox error={err} />
    </div>
  )
}

export const _unused = fmtTime
export type _R = React.ReactNode

const CAP_LABEL: Record<string, string> = { completion: '对话', vision: '看图', tools: '工具', thinking: '思考', embedding: '向量', insert: '补全', image: '生成图片' }
export function modelCaps(m: any): string[] {
  const caps: string[] = m?.capabilities || []
  if (caps.length) return caps
  if (/bert/i.test(m?.details?.family || '') || /(^|[-_/:])(embed|embedding|bge|minilm)/i.test(m?.name || '')) return ['embedding']
  return ['completion']
}
export function CapBadges({ m }: { m: any }) {
  const caps = modelCaps(m)
  const embedOnly = !caps.includes('completion') && caps.includes('embedding')
  return <>{caps.filter(c => c !== 'insert').map(c => <span key={c} className={'badge ' + (c === 'embedding' ? 'warn' : c === 'vision' ? 'ok' : 'muted')} title={embedOnly ? tr('cap.embed_only') : ''}>{CAP_LABEL[c] ? tr('cap.' + c) : c}{embedOnly && c === 'embedding' ? tr('cap.no_chat') : ''}</span>)}</>
}
