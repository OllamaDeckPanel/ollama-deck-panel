import { useEffect, useState } from 'react'
import { get, post, del, fmtTime } from '../api'
import { Badge, Copy, ErrorBox, Field, useLoad, useToast } from '../ui'
import Domains from './Domains'

export default function Tunnel() {
  const toast = useToast()
  const st = useLoad(() => get('/tunnel'), [], 5000)
  const [mode, setMode] = useState<'api' | 'manual'>('api')
  const [test, setTest] = useState<any>(null)
  const [fix, setFix] = useState<string[] | null>(null)
  const [diagOpen, setDiagOpen] = useState(false)
  if (!st.data) return <div><h1>外网访问</h1><ErrorBox error={st.error} /></div>
  const s = st.data
  return (
    <div>
      <h1>外网访问（Cloudflare Tunnel）</h1>
      {!s.cloudflared_installed && <div className="alert warn">没有找到 cloudflared。重新运行 install.sh 会自动安装，或手动放到 /usr/local/bin/cloudflared。</div>}
      <Quick s={s} reload={st.reload} />
      <h2>固定域名（推荐长期使用）</h2>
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
            <tr><td>面板地址</td><td>{s.config.panel_hostname ? <><a href={'https://' + s.config.panel_hostname} target="_blank" rel="noreferrer"><code>https://{s.config.panel_hostname}</code></a> <Copy text={`https://${s.config.panel_hostname}`} /></> : <span className="muted">未绑定</span>}</td></tr>
            <tr><td>模式</td><td>{s.config.mode === 'api' ? 'API 自动创建' : '手动粘贴隧道 Token'}</td></tr>
            {s.config.tunnel_id && <tr><td>隧道 ID</td><td className="small"><code>{s.config.tunnel_id}</code></td></tr>}
            <tr><td>转发到</td><td><code>http://{s.gateway_addr}</code>（OllamaDeck 网关，不是 11434）</td></tr>
            <tr><td>绑定时间</td><td>{fmtTime(s.config.created_at)}</td></tr>
          </tbody></table>
          {s.error && <div className="alert err">{s.error}</div>}
          <div className="row gap-s">
            <button onClick={async () => { const r = await post('/tunnel/test'); setTest(r); toast(r.ok ? r.message : '公网测试失败，见下方说明', r.ok ? 'ok' : 'err') }}>测试公网连通</button>
            <button className="ghost" onClick={async () => { await post('/tunnel/restart'); toast('已重启 cloudflared'); st.reload() }}>重启 cloudflared</button>
            <button className="ghost" onClick={() => setDiagOpen(true)}>一键诊断 502</button>
            <button className="ghost danger" onClick={async () => {
              if (!confirm(s.config.mode === 'api' ? '解除绑定会停止 cloudflared，并删除 Cloudflare 上的隧道和 DNS 记录。继续？' : '解除绑定会停止 cloudflared。继续？')) return
              const r = await del('/tunnel'); r.warnings?.forEach((w: string) => toast(w, 'err')); toast('已解除绑定'); st.reload()
            }}>解除绑定</button>
          </div>
          {test && !test.ok && <div className="alert err small" style={{ marginTop: 8 }}>
            <div>{test.message}</div>
            {test.cf_blocked && test.can_auto && <button className="small primary" style={{ marginTop: 8 }} onClick={async () => {
              try { const r = await post('/tunnel/cf-allow'); setFix(r.steps) } catch (e: any) { setFix([e.message]) }
            }}>自动添加跳过规则</button>}
            {fix && <ul>{fix.map((x, i) => <li key={i}>{x}</li>)}</ul>}
            {fix && <div className="muted">规则生效通常不到 1 分钟，然后再点「测试公网连通」。</div>}
          </div>}
          {s.config.mode === 'manual' && <p className="muted small">手动模式下，请在 Cloudflare 后台把隧道的 Public Hostname 指向 <code>http://{s.gateway_addr}</code>；如果也想用域名打开面板，再加一条 Public Hostname 指向 <code>http://{s.panel_addr}</code>。</p>}
          {diagOpen && <Diagnose onClose={() => setDiagOpen(false)} reload={st.reload} />}
          <PanelHost s={s} reload={st.reload} />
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
      <h2>域名直连（解析到本机 + SSL 证书）</h2>
      <Domains />
    </div>
  )
}

function Quick({ s, reload }: { s: any; reload: () => void }) {
  const toast = useToast()
  const [busy, setBusy] = useState('')
  const q = s.quick || {}
  const toggle = async (kind: string, enabled: boolean) => {
    if (!enabled && kind === 'panel' && location.hostname.endsWith('trycloudflare.com') && !confirm('你现在正是通过这个临时地址访问面板，关闭后页面会立即断开。确定关闭？')) return
    setBusy(kind)
    try { await post('/tunnel/quick', { kind, enabled }); toast(enabled ? '已开启，几秒后会出现临时地址' : '已关闭') } catch (e: any) { toast(e.message, 'err') } finally { setBusy(''); reload() }
  }
  const row = (kind: string, title: string, suffix: string, hint: string) => {
    const t = q[kind] || {}
    return (
      <tr>
        <td><b>{title}</b><div className="muted small">{hint}</div></td>
        <td>
          {t.enabled ? (t.url ? <><a href={t.url + suffix} target="_blank" rel="noreferrer"><code>{t.url + suffix}</code></a> <Copy text={t.url + suffix} /></> : <span className="muted">{t.running ? '正在向 Cloudflare 申请地址…' : '未运行（看下面的日志）'}</span>) : <span className="muted">未开启</span>}
        </td>
        <td style={{ whiteSpace: 'nowrap' }}>
          <button className={t.enabled ? 'ghost' : ''} disabled={!!busy || !s.cloudflared_installed} onClick={() => toggle(kind, !t.enabled)}>{busy === kind ? '…' : t.enabled ? '关闭' : '开启'}</button>
        </td>
      </tr>
    )
  }
  const logs = [...(q.panel?.logs || []), ...(q.api?.logs || [])]
  return (
    <div className="card">
      <h3>临时地址（Cloudflare Quick Tunnel）</h3>
      <p className="small">不需要 Cloudflare 账号和域名，开启后自动得到一个 <code>https://xxx.trycloudflare.com</code> 地址。适合刚装好时先打开面板，或在 Vast.ai 这类没有公网端口的机器上临时使用。</p>
      <table className="kv"><tbody>
        {row('panel', '面板', '', '用来打开这个管理面板')}
        {row('api', 'API', '/v1', '对外调用模型，同样要 API 密钥 + IP 规则')}
      </tbody></table>
      <div className="alert warn small">临时地址每次重启服务都会变，Cloudflare 也不保证可用性和速度（有并发限制，不适合生产）。长期使用请在下面绑定自己的域名，绑好面板域名后可以把临时地址关掉。</div>
      {logs.length > 0 && <details><summary className="small">cloudflared 日志</summary><pre className="log">{logs.join('\n')}</pre></details>}
    </div>
  )
}

function PanelHost({ s, reload }: { s: any; reload: () => void }) {
  const toast = useToast()
  const api = s.config.mode === 'api'
  const zones = useLoad(() => (api ? get('/tunnel/saved-zones') : Promise.resolve({ zones: [] })), [api])
  const curHost: string = s.config.panel_hostname || ''
  const [zone, setZone] = useState<string>(s.config.panel_zone_id || s.config.zone_id || '')
  const zoneName = (zones.data?.zones || []).find((z: any) => z.id === zone)?.name || (s.config.hostname || '').split('.').slice(1).join('.')
  const [sub, setSub] = useState(api ? (curHost.split('.')[0] || 'panel') : curHost)
  const [force, setForce] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [test, setTest] = useState<any>(null)
  const save = async (value: string) => {
    setErr(''); setBusy(true)
    try { const r = await post('/tunnel/panel-host', { subdomain: value, zone_id: api ? zone : '', force }); toast(r.panel_hostname ? '面板域名已设置：' + r.panel_hostname : '已解除面板域名'); reload() } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  const panelAddr = s.panel_local || s.panel_addr || '127.0.0.1:9090'
  return (
    <div style={{ marginTop: 12 }}>
      <h4>面板域名（把管理面板也映射到外网）</h4>
      <p className="muted small">API 走网关端口（{s.gateway_addr}），面板是另一个端口（{panelAddr}）。在这里给面板单独绑一个域名，和 API 共用同一条隧道，不用在服务器上开任何端口。面板暴露到公网后，建议在 Cloudflare Zero Trust → Access 给这个域名加一层登录保护，并给管理员账号设置强密码。</p>
      {api ? (
        <>
          <div className="row gap-s wrap">
            <input value={sub} onChange={e => setSub(e.target.value)} style={{ width: 140 }} />
            <span className="muted">.</span>
            {(zones.data?.zones || []).length > 1
              ? <select style={{ width: 'auto' }} value={zone} onChange={e => setZone(e.target.value)}>{zones.data.zones.map((z: any) => <option key={z.id} value={z.id}>{z.name}</option>)}</select>
              : <span className="muted">{zoneName || '你的域名'}</span>}
            <button className="primary" disabled={busy || !sub} onClick={() => save(sub)}>{busy ? '处理中…' : curHost ? '更换' : '绑定面板域名'}</button>
            {curHost && <button className="ghost danger" disabled={busy} onClick={() => confirm('删除面板域名的 DNS 记录和入口规则？') && save('')}>解除</button>}
          </div>
          <div className="row gap-s small" style={{ marginTop: 4 }}>常用：{['panel', 'admin', 'console', 'ollama', 'deck'].map(x => <button key={x} className="ghost small" onClick={() => setSub(x)}>{x}</button>)}</div>
          <label className="small"><input type="checkbox" checked={force} onChange={e => setForce(e.target.checked)} /> 如果同名 DNS 记录已存在，删除后覆盖</label>
        </>
      ) : (
        <>
          <ol className="small">
            <li>打开 Cloudflare 后台 → Zero Trust → 网络 → 隧道（Tunnels），点你这条隧道 → <b>公共主机名（Public Hostname）</b> → 添加。</li>
            <li>子域填 <code>panel</code>（或 admin、console 等），域选你的域名；服务类型 <b>HTTP</b>，URL 填 <code>{panelAddr}</code> <Copy text={panelAddr} />。</li>
            <li>保存后把完整域名填到下面，点「保存并测试」。</li>
          </ol>
          <div className="row gap-s wrap">
            <input value={sub} onChange={e => setSub(e.target.value)} style={{ width: 260 }} placeholder="panel.example.com" />
            <button className="primary" disabled={busy || !sub.trim()} onClick={async () => { await save(sub.trim()); setTest(await post('/tunnel/test-panel')) }}>保存并测试</button>
            {curHost && <button className="ghost danger" disabled={busy} onClick={() => save('')}>清除</button>}
          </div>
        </>
      )}
      {curHost && <div className="row gap-s" style={{ marginTop: 8 }}>
        <a href={'https://' + curHost} target="_blank" rel="noreferrer"><code>https://{curHost}</code></a> <Copy text={'https://' + curHost} />
        <button className="small" onClick={async () => setTest(await post('/tunnel/test-panel'))}>测试面板域名</button>
      </div>}
      {test && <div className={'alert small ' + (test.ok ? 'info' : 'err')} style={{ marginTop: 8 }}>{test.message}</div>}
      <ErrorBox error={err} />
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
        <li>权限添加两条：<code>Account · Cloudflare Tunnel · Edit</code> 和 <code>Zone · DNS · Edit</code>（可选再加 <code>Account · Account Settings · Read</code>；建议再加 <code>Zone · WAF · Edit</code> 和 <code>Zone · Bot Management · Edit</code>，这样 API 被 Cloudflare 安全功能拦截时面板可以自动添加跳过规则）</li>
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
          <Field label="面板子域名（建议填写）" hint="填写后可以用自己的域名长期打开面板，之后就能关掉临时地址。强烈建议在 Cloudflare Zero Trust 里为它加一层 Access 登录保护。留空则面板不经公网暴露。">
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

const diagIcon: Record<string, string> = { ok: '✅', warn: '⚠️', fail: '❌', skip: '➖' }

function Diagnose({ onClose, reload }: { onClose: () => void; reload: () => void }) {
  const toast = useToast()
  const [d, setD] = useState<any>(null)
  const [busy, setBusy] = useState(false)
  const [done, setDone] = useState<string[] | null>(null)
  const run = async () => {
    setBusy(true); setD(null)
    try { setD(await get('/tunnel/diagnose')) } catch (e: any) { toast(e.message, 'err') }
    setBusy(false)
  }
  useEffect(() => { run() }, [])
  return (
    <div className="card" style={{ marginTop: 12 }}>
      <div className="row between"><h3>隧道诊断</h3><button className="ghost small" onClick={onClose}>关闭</button></div>
      {busy && <p className="muted">正在检查 cloudflared、本机端口、入口规则和公网访问……（最多约 30 秒）</p>}
      {d && <>
        <div className={'alert ' + (d.checks.some((c: any) => c.status === 'fail') ? 'err' : 'ok')}>{d.summary}</div>
        <table className="tbl"><tbody>
          {d.checks.map((c: any) => <tr key={c.key + c.title}>
            <td style={{ width: 28 }}>{diagIcon[c.status]}</td>
            <td><b>{c.title}</b><div className="small">{c.detail}</div>{c.fix && <div className="small muted">处理：{c.fix}</div>}</td>
          </tr>)}
        </tbody></table>
        <div className="row gap-s" style={{ marginTop: 8 }}>
          {d.can_repair && <button className="primary" disabled={busy} onClick={async () => {
            setBusy(true)
            try { const r = await post('/tunnel/repair'); setDone(r.done) } catch (e: any) { toast(e.message, 'err') }
            setBusy(false); reload(); setTimeout(run, 3000)
          }}>自动修复</button>}
          <button className="ghost" disabled={busy} onClick={run}>重新诊断</button>
          {d.checks.some((c: any) => c.key === 'aliases') && <button className="ghost danger small" onClick={async () => { await del('/tunnel/aliases'); toast('已停止额外监听'); run() }}>停止额外监听端口</button>}
        </div>
        {done && <ul className="small">{done.map((x, i) => <li key={i}>{x}</li>)}</ul>}
      </>}
    </div>
  )
}
