import { useState } from 'react'
import { get, post, del, fmtTime } from '../api'
import { Badge, Copy, ErrorBox, Field, useLoad, useToast } from '../ui'

export default function Tunnel() {
  const toast = useToast()
  const st = useLoad(() => get('/tunnel'), [], 5000)
  const [mode, setMode] = useState<'api' | 'manual'>('api')
  if (!st.data) return <div><h1>外网访问</h1><ErrorBox error={st.error} /></div>
  const s = st.data
  return (
    <div>
      <h1>外网访问（Cloudflare Tunnel）</h1>
      {!s.cloudflared_installed && <div className="alert warn">没有找到 cloudflared。重新运行 install.sh 会自动安装，或手动放到 /usr/local/bin/cloudflared。</div>}
      {s.configured ? (
        <div className="card">
          <div className="row between">
            <h3>已绑定：{s.config.hostname ? <a href={'https://' + s.config.hostname + '/health'} target="_blank" rel="noreferrer">{s.config.hostname}</a> : '（手动模式，未填写域名）'}</h3>
            <div className="row gap-s">
              {s.connected ? <Badge kind="ok">已连接 Cloudflare</Badge> : s.running ? <Badge kind="warn">连接中</Badge> : <Badge kind="err">未运行</Badge>}
              {s.cf_status && <Badge kind={s.cf_status === 'healthy' ? 'ok' : 'warn'}>CF: {s.cf_status}</Badge>}
            </div>
          </div>
          <table className="kv"><tbody>
            <tr><td>API 地址</td><td>{s.config.hostname ? <><code>https://{s.config.hostname}/v1</code> <Copy text={`https://${s.config.hostname}/v1`} /></> : '-'}</td></tr>
            {s.config.panel_hostname && <tr><td>面板地址</td><td><code>https://{s.config.panel_hostname}</code></td></tr>}
            <tr><td>模式</td><td>{s.config.mode === 'api' ? 'API 自动创建' : '手动粘贴隧道 Token'}</td></tr>
            {s.config.tunnel_id && <tr><td>隧道 ID</td><td className="small"><code>{s.config.tunnel_id}</code></td></tr>}
            <tr><td>转发到</td><td><code>http://{s.gateway_addr}</code>（OllamaDeck 网关，不是 11434）</td></tr>
            <tr><td>绑定时间</td><td>{fmtTime(s.config.created_at)}</td></tr>
          </tbody></table>
          {s.error && <div className="alert err">{s.error}</div>}
          <div className="row gap-s">
            <button onClick={async () => { const r = await post('/tunnel/test'); toast(r.message, r.ok ? 'ok' : 'err') }}>测试公网连通</button>
            <button className="ghost" onClick={async () => { await post('/tunnel/restart'); toast('已重启 cloudflared'); st.reload() }}>重启 cloudflared</button>
            <button className="ghost danger" onClick={async () => {
              if (!confirm(s.config.mode === 'api' ? '解除绑定会停止 cloudflared，并删除 Cloudflare 上的隧道和 DNS 记录。继续？' : '解除绑定会停止 cloudflared。继续？')) return
              const r = await del('/tunnel'); r.warnings?.forEach((w: string) => toast(w, 'err')); toast('已解除绑定'); st.reload()
            }}>解除绑定</button>
          </div>
          {s.config.mode === 'manual' && <p className="muted small">手动模式下，请在 Cloudflare 后台把隧道的 Public Hostname 指向 <code>http://{s.gateway_addr}</code>。</p>}
          <h4>cloudflared 日志</h4>
          <pre className="log">{s.logs.join('\n') || '（暂无）'}</pre>
        </div>
      ) : (
        <>
          <div className="card">
            <p>通过 Cloudflare Tunnel 把 API 发布到你的域名（例如 <code>https://ai.example.com/v1</code>）。服务器<b>不需要公网 IP，也不用开放端口</b>。外部请求先到 OllamaDeck 网关，经过 IP 规则和密钥校验后才会到 Ollama。</p>
            <p className="muted small">前提：域名已经托管在 Cloudflare（NS 已切换到 Cloudflare）。</p>
            <div className="seg">
              <button className={mode === 'api' ? 'active' : ''} onClick={() => setMode('api')}>自动配置（推荐）</button>
              <button className={mode === 'manual' ? 'active' : ''} onClick={() => setMode('manual')}>手动粘贴隧道 Token</button>
            </div>
          </div>
          {mode === 'api' ? <ApiWizard onDone={st.reload} /> : <Manual onDone={st.reload} gateway={s.gateway_addr} />}
        </>
      )}
    </div>
  )
}

function ApiWizard({ onDone }: { onDone: () => void }) {
  const toast = useToast()
  const [token, setToken] = useState('')
  const [zones, setZones] = useState<any[] | null>(null)
  const [zone, setZone] = useState('')
  const [sub, setSub] = useState('ai')
  const [panelSub, setPanelSub] = useState('')
  const [force, setForce] = useState(false)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const [steps, setSteps] = useState<string[]>([])
  const verify = async () => {
    setErr(''); setBusy(true)
    try { const r = await post('/tunnel/cf/zones', { api_token: token }); setZones(r.zones); if (r.zones.length) setZone(r.zones[0].id); else setErr('这个 Token 看不到任何已激活的域名，请检查 Token 的 Zone 权限') } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  const setup = async () => {
    setErr(''); setBusy(true); setSteps([])
    try {
      const z = zones!.find(z => z.id === zone)
      const r = await post('/tunnel/cf/setup', { api_token: token, zone_id: zone, account_id: z?.account?.id, subdomain: sub, panel_subdomain: panelSub, force })
      setSteps(r.steps); toast('绑定成功：' + r.hostname); onDone()
    } catch (e: any) { setErr(e.message); setSteps(e.data?.steps || []) } finally { setBusy(false) }
  }
  const zoneName = zones?.find(z => z.id === zone)?.name || 'example.com'
  return (
    <div className="card">
      <h3>第 1 步：创建 Cloudflare API Token</h3>
      <ol className="small">
        <li>打开 <a href="https://dash.cloudflare.com/profile/api-tokens" target="_blank" rel="noreferrer">dash.cloudflare.com/profile/api-tokens</a> → Create Token → Create Custom Token</li>
        <li>权限添加两条：<code>Account · Cloudflare Tunnel · Edit</code> 和 <code>Zone · DNS · Edit</code>（可选再加 <code>Account · Account Settings · Read</code>）</li>
        <li>Zone Resources 选 “Specific zone” 并选中你要用的域名（更安全）</li>
      </ol>
      <Field label="API Token"><input type="password" value={token} onChange={e => setToken(e.target.value)} placeholder="粘贴 Token" /></Field>
      <button onClick={verify} disabled={!token || busy}>{busy && !zones ? '验证中…' : '验证并列出域名'}</button>
      {zones && zones.length > 0 && (
        <>
          <h3>第 2 步：选择域名</h3>
          <div className="grid2">
            <Field label="域名"><select value={zone} onChange={e => setZone(e.target.value)}>{zones.map(z => <option key={z.id} value={z.id}>{z.name}</option>)}</select></Field>
            <Field label="API 子域名" hint={<>API 地址将是 <code>https://{sub || '?'}.{zoneName}/v1</code></>}><input value={sub} onChange={e => setSub(e.target.value)} /></Field>
          </div>
          <Field label="面板子域名（可选）" hint="留空则面板不经公网暴露（推荐只在内网或通过 SSH 隧道访问面板）。如果填写，强烈建议在 Cloudflare Zero Trust 里为它加一层 Access 登录保护。">
            <input value={panelSub} onChange={e => setPanelSub(e.target.value)} placeholder="例如 panel" />
          </Field>
          <label className="small"><input type="checkbox" checked={force} onChange={e => setForce(e.target.checked)} /> 如果同名 DNS 记录已存在，删除后覆盖</label>
          <div><button className="primary" onClick={setup} disabled={busy || !sub}>{busy ? '配置中…' : '创建隧道并绑定'}</button></div>
        </>
      )}
      {steps.length > 0 && <pre className="log">{steps.map(s => '✓ ' + s).join('\n')}</pre>}
      <ErrorBox error={err} />
      <p className="muted small">Token 使用本机主密钥加密保存，用于之后查询隧道状态和解除绑定时清理。</p>
    </div>
  )
}

function Manual({ onDone, gateway }: { onDone: () => void; gateway: string }) {
  const [token, setToken] = useState('')
  const [host, setHost] = useState('')
  const [err, setErr] = useState('')
  return (
    <div className="card">
      <ol className="small">
        <li>在 Cloudflare Zero Trust → Networks → Tunnels 创建一个 Cloudflared 隧道</li>
        <li>在 “Public Hostname” 里添加你的域名，Service 填 <code>HTTP</code> + <code>{gateway}</code> <Copy text={gateway} /></li>
        <li>复制安装命令里 <code>--token</code> 后面那一长串（整条命令粘贴进来也可以）</li>
      </ol>
      <Field label="隧道 Token"><textarea rows={3} value={token} onChange={e => setToken(e.target.value)} /></Field>
      <Field label="域名（用于显示和连通测试）"><input value={host} onChange={e => setHost(e.target.value)} placeholder="ai.example.com" /></Field>
      <ErrorBox error={err} />
      <button className="primary" disabled={!token} onClick={async () => { setErr(''); try { await post('/tunnel/manual', { token, hostname: host }); onDone() } catch (e: any) { setErr(e.message) } }}>保存并启动</button>
    </div>
  )
}
