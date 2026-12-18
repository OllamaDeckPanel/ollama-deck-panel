import { get, fmtBytes, fmtNum } from '../api'
import { Badge, Copy, ErrorBox, useLoad } from '../ui'
import type { Me } from '../App'
import { Ring, useMetrics, rate } from './Monitor'

export default function Overview({ me, go }: { me: Me; go: (p: string) => void }) {
  const { data, error } = useLoad(() => get('/overview'), [], 10000)
  const models = useLoad(() => get('/models/all').catch(() => ({ models: [], running: [] })), [])
  const keys = useLoad(() => get('/keys'), [])
  if (!data) return <div><h1>概览</h1><ErrorBox error={error} />{!error && <p className="muted">加载中…</p>}</div>
  const isAdmin = me.role === 'admin'
  const sys = data.system
  const ol = data.ollama
  const ep = data.endpoints
  const tun = data.tunnel
  const nModels = models.data?.models?.length || 0
  const nKeys = data?.key_count ?? (keys.data || []).filter((k: any) => !k.revoked_at).length
  const baseURL = ep.tunnel_url || ep.quick_api_url || ep.lan_urls?.[0] || 'http://服务器IP:8081'

  const steps = isAdmin ? [
    { done: ol?.reachable, label: '安装并启动 Ollama', page: 'ollama' },
    { done: nModels > 0, label: '拉取至少一个模型', page: 'models' },
    { done: nKeys > 0, label: '创建 API 密钥', page: 'keys' },
    { done: !!tun?.configured, label: '（可选）绑定 Cloudflare 域名对外提供 API', page: 'tunnel' },
  ] : []
  const allDone = steps.every(s => s.done)

  return (
    <div>
      <h1>概览</h1>
      {isAdmin && !allDone && (
        <div className="card">
          <h3>快速开始</h3>
          <ol className="steps">
            {steps.map(s => (
              <li key={s.label} className={s.done ? 'done' : ''}>
                <span>{s.done ? '✓' : '○'}</span> {s.label}
                {!s.done && <button className="small" onClick={() => go(s.page)}>去完成</button>}
              </li>
            ))}
          </ol>
        </div>
      )}
      {isAdmin && ol?.exposed_addrs?.length > 0 && (
        <div className="alert err">警告：Ollama 的 11434 端口正在监听非本机地址（{ol.exposed_addrs.join('、')}），任何人都能绕过密钥直接调用。请在「Ollama 服务」页保存一次配置，或检查是否有其他地方设置了 OLLAMA_HOST。</div>
      )}
      <div className="grid4">
        {isAdmin && (
          <div className="stat">
            <div className="stat-label">Ollama</div>
            <div className="stat-value">{ol?.reachable ? <Badge kind="ok">运行中</Badge> : ol?.installed ? <Badge kind="err">未运行</Badge> : <Badge kind="warn">未安装</Badge>}</div>
            <div className="muted small">{ol?.version ? 'v' + ol.version : ol?.service_active || ''}</div>
          </div>
        )}
        {isAdmin && (
          <div className="stat">
            <div className="stat-label">推理方式</div>
            <div className="stat-value">{sys.gpu.mode === 'cpu' ? <Badge kind="info">纯 CPU</Badge> : <Badge kind="ok">{sys.gpu.mode === 'nvidia' ? 'NVIDIA GPU' : 'AMD GPU'}</Badge>}</div>
            <div className="muted small">{sys.gpu.mode === 'cpu' ? `${sys.cpu_cores} 核 · ${sys.cpu_flags?.join(' ') || '无 AVX'}` : `${sys.gpu.devices.join(', ')} · ${(sys.gpu.vram_mb / 1024).toFixed(0)} GB`}</div>
          </div>
        )}
        {isAdmin && data.devices && (
          <div className="stat">
            <div className="stat-label">设备</div>
            <div className="stat-value">{data.devices.online} / {data.devices.total} 在线</div>
            <div className="muted small"><a href="#/devices">管理设备</a> · 数据库 {data.database}</div>
          </div>
        )}
        <div className="stat">
          <div className="stat-label">今日请求</div>
          <div className="stat-value">{fmtNum(data.today.requests)}</div>
          <div className="muted small">输入 {fmtNum(data.today.prompt_tokens)} / 输出 {fmtNum(data.today.completion_tokens)} tokens</div>
        </div>
        <div className="stat">
          <div className="stat-label">已装模型 / 有效密钥</div>
          <div className="stat-value">{nModels} / {nKeys}</div>
          <div className="muted small">运行中 {models.data?.running?.length || 0} 个模型</div>
        </div>
      </div>

      {isAdmin && <MiniMonitor go={go} />}
      {isAdmin && data.container_mode && <div className="alert info small">容器模式（如 Vast.ai）：Ollama 由面板直接启动和管理，没有 systemd。容器重启后会自动恢复（安装脚本已写入启动项）。</div>}
      {isAdmin && (
        <div className="grid2">
          <div className="card">
            <h3>服务器</h3>
            <table className="kv"><tbody>
              <tr><td>主机</td><td>{sys.hostname} · {sys.os} · {sys.arch}</td></tr>
              <tr><td>CPU</td><td>{sys.cpu_model || '-'}（{sys.cpu_cores} 线程）</td></tr>
              <tr><td>内存</td><td>可用 {sys.mem_avail_gb.toFixed(1)} GB / 共 {sys.mem_total_gb.toFixed(1)} GB</td></tr>
              <tr><td>负载</td><td>{sys.load} · 已运行 {sys.uptime}</td></tr>
              {sys.disks?.map((d: any) => <tr key={d.path}><td>磁盘</td><td>{d.path}：剩余 {d.free_gb.toFixed(0)} GB / {d.total_gb.toFixed(0)} GB</td></tr>)}
            </tbody></table>
            {sys.gpu.notes?.map((n: string) => <div key={n} className="alert info small">{n}</div>)}
            {sys.gpu.mode === 'cpu' && !sys.cpu_flags?.includes('avx2') && <div className="alert warn small">CPU 不支持 AVX2，推理会明显变慢；建议只用 1.5B 以下的模型。</div>}
          </div>
          <div className="card">
            <h3>运行中的模型</h3>
            {(data.running?.models || []).length === 0 ? <p className="muted">当前没有加载到内存的模型（第一次请求时会自动加载）。</p> : (
              <table><thead><tr><th>模型</th><th>占用</th><th>显存</th></tr></thead><tbody>
                {data.running.models.map((m: any) => (
                  <tr key={m.name}><td>{m.name}</td><td>{fmtBytes(m.size)}</td><td>{m.size_vram ? fmtBytes(m.size_vram) : <Badge kind="info">CPU</Badge>}</td></tr>
                ))}
              </tbody></table>
            )}
          </div>
        </div>
      )}

      <div className="card">
        <h3>API 地址</h3>
        <table className="kv"><tbody>
          <tr><td>公网（Cloudflare）</td><td>{ep.tunnel_url ? <><code>{ep.tunnel_url}/v1</code> <Copy text={ep.tunnel_url + '/v1'} /></> : <span className="muted">未绑定{isAdmin && <> · <a href="#/tunnel">去绑定</a></>}</span>}</td></tr>
          {ep.panel_url && <tr><td>面板域名</td><td><code>{ep.panel_url}</code> <Copy text={ep.panel_url} /></td></tr>}
          {(ep.quick_panel_url || ep.quick_api_url) && <tr><td>临时地址<div className="muted small">重启后会变</div></td><td>
            {ep.quick_panel_url && <div>面板 <code>{ep.quick_panel_url}</code> <Copy text={ep.quick_panel_url} /></div>}
            {ep.quick_api_url && <div>API <code>{ep.quick_api_url}/v1</code> <Copy text={ep.quick_api_url + '/v1'} /></div>}
          </td></tr>}
          <tr><td>局域网直连</td><td>{ep.lan_enabled ? ep.lan_urls.map((u: string) => <div key={u}><code>{u}/v1</code> <Copy text={u + '/v1'} /></div>) : <span className="muted">已关闭</span>}</td></tr>
        </tbody></table>
        <p className="muted small">兼容 OpenAI 接口（/v1/chat/completions、/v1/embeddings、/v1/models）和 Ollama 原生接口（/api/chat、/api/generate、/api/embed）。</p>
        <h4>调用示例</h4>
        <pre>{`curl ${baseURL}/v1/chat/completions \\
  -H "Authorization: Bearer odk_你的密钥" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"qwen3:1.7b","stream":true,"messages":[{"role":"user","content":"你好"}]}'`}</pre>
        <pre>{`# Python (pip install openai)
from openai import OpenAI
client = OpenAI(base_url="${baseURL}/v1", api_key="odk_你的密钥")
r = client.chat.completions.create(model="qwen3:1.7b", messages=[{"role":"user","content":"你好"}])
print(r.choices[0].message.content)`}</pre>
        {sys?.gpu?.mode === 'cpu' && ep.tunnel_url && <p className="muted small">提示：纯 CPU 推理较慢，经 Cloudflare 访问时请尽量使用 <code>"stream": true</code>，否则超过约 100 秒没有返回会被 Cloudflare 断开（524）。</p>}
      </div>
    </div>
  )
}

function MiniMonitor({ go }: { go: (p: string) => void }) {
  const { samples, disks } = useMetrics(5000)
  const cur = samples[samples.length - 1]
  if (!cur) return null
  const d = disks[0]
  return (
    <div className="card">
      <div className="row between"><h3>资源</h3><button className="ghost small" onClick={() => go('monitor')}>查看图表 →</button></div>
      <div className="rings mini-rings">
        <Ring value={cur.cpu} label="CPU" sub={`负载 ${cur.load1.toFixed(2)}`} />
        <Ring value={cur.mem_total ? cur.mem_used / cur.mem_total * 100 : 0} label="内存" sub={`${fmtBytes(cur.mem_used)} / ${fmtBytes(cur.mem_total)}`} />
        {d && <Ring value={d.total ? d.used / d.total * 100 : 0} label={d.label} sub={`剩余 ${fmtBytes(d.free)}`} />}
        {(cur.gpus || []).map((g, i) => <Ring key={i} value={g.util} label={'GPU' + ((cur.gpus || []).length > 1 ? i : '')} sub={`显存 ${(g.mem_used_mb / 1024).toFixed(1)} GB`} />)}
        <div className="ring"><div className="ring-label" style={{ marginTop: 20 }}>网络</div><div className="small">↓ {rate(cur.net_rx)}</div><div className="small">↑ {rate(cur.net_tx)}</div></div>
      </div>
    </div>
  )
}
