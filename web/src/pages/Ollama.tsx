import { useEffect, useState } from 'react'
import { get, post, put } from '../api'
import { Badge, ErrorBox, Field, useLoad, useToast } from '../ui'
import { Tasks } from './Models'

export type _X = 1
const ENV: { k: string; label: string; hint: string; ph?: string; options?: string[] }[] = [
  { k: 'OLLAMA_KEEP_ALIVE', label: '模型常驻时长', hint: '空闲多久后从内存卸载，如 5m、1h、-1（永不卸载）', ph: '5m' },
  { k: 'OLLAMA_NUM_PARALLEL', label: '单模型并发数', hint: 'CPU 机器建议 1；每增加 1 会多占一份上下文内存', ph: '1' },
  { k: 'OLLAMA_MAX_LOADED_MODELS', label: '同时加载模型数', hint: '内存小的机器建议 1', ph: '3' },
  { k: 'OLLAMA_MAX_QUEUE', label: '排队上限', hint: '超出返回 503', ph: '512' },
  { k: 'OLLAMA_CONTEXT_LENGTH', label: '默认上下文长度', hint: '越大越占内存', ph: '4096' },
  { k: 'OLLAMA_FLASH_ATTENTION', label: 'Flash Attention', hint: 'GPU 上可省显存；CPU 一般无需设置', options: ['', '1', '0'] },
  { k: 'OLLAMA_KV_CACHE_TYPE', label: 'KV 缓存类型', hint: 'q8_0 / q4_0 省内存（需开启 Flash Attention）', options: ['', 'f16', 'q8_0', 'q4_0'] },
  { k: 'OLLAMA_MODELS', label: '模型存放目录', hint: '例如 /data/ollama-models。修改后旧目录里的模型不会自动搬过去', ph: '/usr/share/ollama/.ollama/models' },
  { k: 'OLLAMA_NO_CLOUD', label: '禁用云模型', hint: '设为 1 可禁止使用 Ollama 云端模型，纯本地部署建议开启', options: ['', '1'] },
  { k: 'HTTPS_PROXY', label: '拉取模型用的代理', hint: '例如 http://127.0.0.1:7890' },
  { k: 'CUDA_VISIBLE_DEVICES', label: '使用哪些 GPU', hint: '多卡时填 0,1；填 -1 强制只用 CPU' },
]

export default function OllamaPage() {
  const toast = useToast()
  const st = useLoad(() => get('/ollama/status'), [], 5000)
  const cfg = useLoad(() => get('/ollama/config'), [])
  const sys = useLoad(() => get('/system'), [])
  const [env, setEnv] = useState<Record<string, string>>({})
  const [ver, setVer] = useState('')
  const [versions, setVersions] = useState<any[]>([])
  const [logs, setLogs] = useState('')
  const [err, setErr] = useState('')
  const [saving, setSaving] = useState(false)
  useEffect(() => { if (cfg.data) setEnv(cfg.data.env || {}) }, [cfg.data])
  useEffect(() => { get<any[]>('/ollama/latest').then(setVersions).catch(() => {}) }, [])
  const s = st.data
  const latest = versions.find(v => !v.prerelease)?.version
  const svc = async (action: string) => {
    try { await post('/ollama/service', { action }); toast('已执行 ' + action); st.reload() } catch (e: any) { toast(e.message, 'err') }
  }
  const g = sys.data?.gpu
  return (
    <div>
      <h1>Ollama 服务</h1>
      <Tasks types={['install']} onFinish={st.reload} />
      <div className="grid2">
        <div className="card">
          <h3>状态</h3>
          {s && (
            <table className="kv"><tbody>
              <tr><td>安装</td><td>{s.installed ? <>{s.bin_path}</> : <Badge kind="warn">未安装</Badge>}</td></tr>
              <tr><td>服务</td><td>{s.service_active === 'active' ? <Badge kind="ok">{s.managed ? '运行中（面板托管）' : 'active'}</Badge> : s.service_active === 'external' ? <Badge kind="warn">使用已有的 Ollama 进程</Badge> : <Badge kind="err">{s.service_active || 'unknown'}</Badge>}{s.managed && <div className="muted small">容器模式：没有 systemd，Ollama 由面板直接启动</div>}</td></tr>
              <tr><td>版本</td><td>{s.version ? 'v' + s.version : '-'} {latest && s.version && latest !== s.version && <Badge kind="info">最新 v{latest}</Badge>}</td></tr>
              <tr><td>监听</td><td>127.0.0.1:11434 {s.exposed_addrs?.length ? <Badge kind="err">同时暴露在 {s.exposed_addrs.join(', ')}</Badge> : <Badge kind="ok">仅本机</Badge>}</td></tr>
              {s.error && !s.reachable && <tr><td>错误</td><td className="err-text small">{s.error}</td></tr>}
            </tbody></table>
          )}
          <div className="row gap-s">
            <button onClick={() => svc('restart')}>重启</button>
            <button className="ghost" onClick={() => svc('start')}>启动</button>
            <button className="ghost" onClick={() => svc('stop')}>停止</button>
          </div>
        </div>
        <div className="card">
          <h3>安装 / 升级</h3>
          {g && <p>{g.mode === 'cpu' ? <Badge kind="info">将以纯 CPU 模式运行</Badge> : <Badge kind="ok">检测到 {g.mode === 'nvidia' ? 'NVIDIA' : 'AMD'} GPU</Badge>} <span className="muted small">{g.devices.join(', ')} {g.driver}</span></p>}
          {g?.notes?.map((n: string) => <div key={n} className="alert info small">{n}</div>)}
          <p className="muted small">使用 Ollama 官方安装脚本，已安装时会原地升级，模型不受影响。安装后自动锁定只监听 127.0.0.1。</p>
          <Field label="版本" hint="留空安装最新版">
            <select value={ver} onChange={e => setVer(e.target.value)}>
              <option value="">最新稳定版{latest ? `（v${latest}）` : ''}</option>
              {versions.map(v => <option key={v.version} value={v.version}>v{v.version}{v.prerelease ? '（预发布）' : ''}</option>)}
            </select>
          </Field>
          <button className="primary" onClick={async () => {
            if (!confirm(s?.installed ? '升级/重装 Ollama？期间 API 会短暂不可用。' : '开始安装 Ollama？')) return
            try { await post('/ollama/install', { version: ver }); toast('已开始，进度见上方任务') } catch (e: any) { toast(e.message, 'err') }
          }}>{s?.installed ? '升级 / 重装' : '安装 Ollama'}</button>
        </div>
      </div>
      <Account />
      <DiskModels />
      <div className="card">
        <h3>运行参数</h3>
        <p className="muted small">保存后重启 Ollama 生效（普通服务器写入 systemd 覆盖文件；容器模式由面板直接带上这些变量启动）。OLLAMA_HOST 固定为 127.0.0.1:11434，不能修改。</p>
        <div className="grid3">
          {ENV.map(e => (
            <Field key={e.k} label={e.label} hint={<><code>{e.k}</code> · {e.hint}</>}>
              {e.options ? (
                <select value={env[e.k] || ''} onChange={x => setEnv({ ...env, [e.k]: x.target.value })}>
                  {e.options.map(o => <option key={o} value={o}>{o === '' ? '默认' : o}</option>)}
                </select>
              ) : <input value={env[e.k] || ''} placeholder={e.ph} onChange={x => setEnv({ ...env, [e.k]: x.target.value })} />}
            </Field>
          ))}
        </div>
        <ErrorBox error={err} />
        <button className="primary" disabled={saving} onClick={async () => {
          setErr(''); setSaving(true)
          try { await put('/ollama/config', { env }); toast('已保存并重启 Ollama'); st.reload() } catch (e: any) { setErr(e.message) } finally { setSaving(false) }
        }}>{saving ? '保存中…' : '保存并重启'}</button>
      </div>
      <div className="card">
        <div className="row between"><h3>服务日志</h3><button className="ghost small" onClick={async () => { try { setLogs((await get('/ollama/logs')).logs) } catch (e: any) { setLogs(e.message) } }}>加载最近 300 行</button></div>
        {logs && <pre className="log tall">{logs}</pre>}
      </div>
    </div>
  )
}

function Account() {
  const toast = useToast()
  const acc = useLoad(() => get('/ollama/account'), [])
  const [waiting, setWaiting] = useState(false)
  useEffect(() => {
    if (!waiting) return
    const t = setInterval(async () => {
      const a = await get('/ollama/account').catch(() => null)
      if (a?.signed_in) { acc.setData(a); setWaiting(false); toast('已登录 ollama.com') }
    }, 3000)
    return () => clearInterval(t)
  }, [waiting])
  const a = acc.data
  return (
    <div className="card" id="account">
      <div className="row between"><h3>ollama.com 账号</h3><button className="ghost small" onClick={acc.reload}>刷新</button></div>
      <p className="muted small">拉取或调用云端模型（名称带 <code>-cloud</code>）、私有模型时，Ollama 需要把这台服务器关联到你的 ollama.com 账号。普通开源模型不需要登录。</p>
      {!a ? <p className="muted">{acc.error || '查询中…'}</p> : a.signed_in ? (
        <div className="row gap-s">
          <Badge kind="ok">已登录</Badge> <b>{a.user?.name}</b> <span className="muted small">{a.user?.email} {a.user?.plan && `· ${a.user.plan}`}</span>
          <button className="ghost small danger" onClick={async () => { if (confirm('让这台服务器退出 ollama.com 账号？')) { await post('/ollama/signout'); acc.reload() } }}>退出登录</button>
        </div>
      ) : a.signin_url ? (
        <div>
          <p><Badge kind="warn">未登录</Badge></p>
          {a.error && <div className="alert warn small">{a.error}</div>}
          <ol className="small">
            <li>点下面的按钮，在新页面登录 ollama.com 并点 Connect，把这台服务器关联到你的账号</li>
            <li>回到这里，面板会自动检测登录结果</li>
          </ol>
          <a className="btn primary" href={a.signin_url} target="_blank" rel="noreferrer" onClick={() => setWaiting(true)}>登录 ollama.com</a>
          {waiting && <span className="muted small"> 等待登录完成…</span>}
        </div>
      ) : <div className="alert warn small">{a.error}</div>}
    </div>
  )
}

function DiskModels() {
  const toast = useToast()
  const [scan, setScan] = useState<any>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const run = async () => {
    setBusy(true); setErr('')
    try { setScan(await get('/ollama/disk-models')) } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  const svc = scan?.dirs?.find((d: any) => d.is_service)
  const svcSet = new Set(svc?.models || [])
  const others = (scan?.dirs || []).filter((d: any) => !d.is_service)
  const strayProcs = (scan?.procs || []).filter((p: any) => p.user !== 'ollama')
  return (
    <div className="card">
      <div className="row between"><h3>找回终端下载的模型</h3><button onClick={run} disabled={busy}>{busy ? '扫描中…' : '扫描服务器'}</button></div>
      <p className="muted small">如果你在终端里自己运行过 <code>ollama serve</code>（或用其他方式启动过 Ollama），那时 <code>ollama pull</code> 的模型会存到你自己的 <code>~/.ollama/models</code>，而后台服务用的是 <code>{scan?.service_dir || '/usr/share/ollama/.ollama/models'}</code>，所以面板看不到、也调用不了。扫描后可以一键导入到服务目录（同一块磁盘上用硬链接，不占额外空间）。</p>
      <ErrorBox error={err} />
      {scan && (
        <>
          {strayProcs.length > 0 && (
            <div className="alert warn small">
              发现不是由系统服务启动的 Ollama 进程：{strayProcs.map((p: any) => `PID ${p.pid}（用户 ${p.user}，模型目录 ${p.models_dir || '未知'}）`).join('；')}。
              它和后台服务抢同一个 11434 端口，终端命令可能连到的是它。建议在终端里 Ctrl+C 结束它（或 <code>sudo kill {strayProcs.map((p: any) => p.pid).join(' ')}</code>），然后在上方点“重启”。
            </div>
          )}
          <table>
            <thead><tr><th>目录</th><th>所有者</th><th>模型</th><th></th></tr></thead>
            <tbody>
              {svc && <tr><td><code>{svc.path}</code><div><Badge kind="ok">服务正在使用</Badge></div></td><td>{svc.owner}</td><td className="small">{svc.models.length} 个</td><td></td></tr>}
              {others.map((d: any) => {
                const missing = d.models.filter((m: string) => !svcSet.has(m))
                return (
                  <tr key={d.path}>
                    <td><code>{d.path}</code></td><td>{d.owner}</td>
                    <td className="small">
                      {d.models.length} 个，其中 <b>{missing.length}</b> 个服务里没有
                      <div className="model-chips">{missing.map((m: string) => <Badge key={m} kind="warn">{m}</Badge>)}</div>
                    </td>
                    <td>{missing.length > 0 && <button className="primary small" onClick={async () => {
                      if (!confirm(`把 ${d.path} 里的 ${missing.length} 个模型导入到服务目录？原文件不会被删除。`)) return
                      try { await post('/ollama/import-models', { path: d.path }); toast('开始导入，进度见页面顶部任务') } catch (e: any) { toast(e.message, 'err') }
                    }}>导入</button>}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
          {others.length === 0 && <p className="muted small">没有发现其他位置的模型。</p>}
        </>
      )}
    </div>
  )
}
