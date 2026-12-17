import { useEffect, useState } from 'react'
import { get, post, put } from '../api'
import { Badge, ErrorBox, Field, useLoad, useToast } from '../ui'
import { Tasks } from './Models'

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
              <tr><td>服务</td><td>{s.service_active === 'active' ? <Badge kind="ok">active</Badge> : <Badge kind="err">{s.service_active || 'unknown'}</Badge>}</td></tr>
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
      <div className="card">
        <h3>运行参数</h3>
        <p className="muted small">保存后写入 systemd 覆盖文件并重启 Ollama。OLLAMA_HOST 固定为 127.0.0.1:11434，不能修改。</p>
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
