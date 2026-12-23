import { lazy, Suspense, useState } from 'react'
import { get, post, put, del, fmtBytes, fmtTime } from '../api'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import { useHashTab } from '../SettingsSearch'
import { Tasks } from './Models'
import Vast from './Vast'
import SSHHarden from './SSHHarden'

const TerminalView = lazy(() => import('./Terminal'))

const pct = (a: number, b: number) => (b > 0 ? Math.round((a / b) * 100) : 0)

function Bar({ label, value, text }: { label: string; value: number; text: string }) {
  const c = value >= 90 ? 'var(--err)' : value >= 70 ? 'var(--warn)' : 'var(--primary)'
  return (
    <div className="mini-bar">
      <div className="row between small"><span>{label}</span><span className="muted">{text}</span></div>
      <div className="bar"><div style={{ width: Math.min(100, value) + '%', background: c }} /></div>
    </div>
  )
}

export default function Devices() {
  const [tab, setTab] = useHashTab(['list', 'vast'])
  return (
    <div>
      <div className="tabs">
        <button className={tab === 'list' ? 'active' : ''} onClick={() => setTab('list')}>设备与设备组</button>
        <button className={tab === 'vast' ? 'active' : ''} onClick={() => setTab('vast')}>Vast.ai 租机</button>
      </div>
      {tab === 'list' ? <DeviceList /> : <Vast />}
    </div>
  )
}

function DeviceList() {
  const toast = useToast()
  const [edge, setEdge] = useState<any>(null)
  const d = useLoad(() => get('/devices'), [], 10000)
  const [edit, setEdit] = useState<any>(null)
  const [term, setTerm] = useState<any>(null)
  const [harden, setHarden] = useState<any>(null)
  const [group, setGroup] = useState<any>(null)
  const [logs, setLogs] = useState<{ name: string; lines: string[] } | null>(null)
  const [busy, setBusy] = useState<number>(0)
  if (!d.data) return <div><h1>设备</h1><ErrorBox error={d.error} /></div>
  const { devices, groups, public_key } = d.data
  const act = async (dev: any, action: string) => {
    if (action === 'stop' && !confirm(`停止 ${dev.name} 上的 Ollama？`)) return
    setBusy(dev.id)
    try {
      if (action === 'logs') { const r = await post(`/devices/${dev.id}/action`, { action }); setLogs({ name: dev.name, lines: r.logs }) }
      else { const r = await post(`/devices/${dev.id}/action`, { action }); if (action === 'test') toast(r.online ? `${dev.name} 在线，Ollama ${r.version}` : (r.error || '离线'), r.online ? 'ok' : 'err'); else if (action === 'resethostkey') toast('已重置，下次连接会重新记录主机密钥'); else toast('已开始，进度见下方后台任务') }
      d.reload()
    } catch (e: any) { toast(e.message, 'err') } finally { setBusy(0) }
  }
  return (
    <div>
      <div className="row between"><h1>设备</h1>
        <div className="row gap-s"><button onClick={() => setGroup({})}>＋ 设备组</button><button className="primary" onClick={() => setEdit({ auth: 'manager_key', port: 22, username: 'root', ollama_port: 11434 })}>＋ 添加设备</button></div>
      </div>
      <div className="card">
        <p className="small">面板可以装在一台单独的 VPS 上做管理端，通过 SSH 管理多台机器（独立服务器、GPU 服务器、Vast.ai 租用机）：远程安装 Ollama、拉取和管理模型、查看资源。远程的 Ollama 只监听它自己的 127.0.0.1，管理端经 SSH 隧道访问，<b>不需要在远程机器上开放任何端口</b>。API 请求会自动分配到有这个模型、速度最快且空闲的设备。</p>
        <details>
          <summary className="small">管理端公钥（用“公钥登录”时，把它加到目标机 <code>~/.ssh/authorized_keys</code>，或 Vast.ai 账号的 SSH Keys 里）</summary>
          <pre className="log">{public_key}</pre>
          <Copy text={public_key} label="复制公钥" />
          <pre>{`# 在目标机上执行（root）：
mkdir -p ~/.ssh && echo '${public_key}' >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys`}</pre>
        </details>
      </div>
      <Tasks types={['device', 'pull', 'bench']} onFinish={d.reload} />
      {groups.length > 0 && (
        <div className="card">
          <h3>设备组</h3>
          <div className="row gap-s wrap">
            {groups.map((g: any) => (
              <span key={g.id} className="chip">
                <b>{g.name}</b> <span className="muted small">{g.devices} 台{g.description ? ' · ' + g.description : ''}</span>
                <button className="ghost small" onClick={() => setGroup(g)}>编辑</button>
                <button className="ghost small danger" onClick={async () => { if (confirm(`删除设备组 ${g.name}？组内设备会变成“未分组”。`)) { await del('/groups/' + g.id); d.reload() } }}>×</button>
              </span>
            ))}
          </div>
          <p className="muted small">用户可以在「模型排行」里选择自己使用哪些设备组、按什么顺序；选了设备组的用户，请求只会发到这些组里的设备。</p>
        </div>
      )}
      {devices.length === 0 && <Empty>还没有设备</Empty>}
      <div className="device-grid">
        {devices.map((x: any) => {
          const st = x.status || {}
          const info = st.info
          return (
            <div key={x.id} className={'card device' + (x.enabled ? '' : ' dim')}>
              <div className="row between">
                <div>
                  <h3 style={{ margin: 0 }}>{x.name} {x.kind === 'local' && <Badge kind="info">本机</Badge>}</h3>
                  <div className="muted small">{x.kind === 'ssh' ? `${x.username}@${x.host}:${x.port}` : '面板所在的服务器'}{x.group_name && <> · 组：{x.group_name}</>}</div>
                </div>
                {!x.enabled ? <Badge>已停用</Badge> : st.online ? <Badge kind="ok">在线 · Ollama {st.version}</Badge> : <Badge kind="err">离线</Badge>}
              </div>
              {x.enabled && !st.online && st.error && <div className="alert err small">{st.error}</div>}
              {info && (
                <div className="device-info">
                  <Bar label={`CPU · ${info.cpus} 核`} value={info.cpu} text={`${info.cpu.toFixed(0)}% · 负载 ${info.load1.toFixed(2)}`} />
                  <Bar label="内存" value={pct(info.mem_used, info.mem_total)} text={`${fmtBytes(info.mem_used)} / ${fmtBytes(info.mem_total)}`} />
                  <Bar label="磁盘" value={pct(info.disk_used, info.disk_total)} text={`剩余 ${fmtBytes(info.disk_total - info.disk_used)}`} />
                  {(info.gpus || []).map((g: any, i: number) => <Bar key={i} label={`GPU ${g.name}`} value={g.util} text={`${g.util}% · 显存 ${(g.mem_used_mb / 1024).toFixed(1)}/${(g.mem_total_mb / 1024).toFixed(0)} GB · ${g.temp}°C`} />)}
                  <div className="muted small">{info.os}{info.gpus?.length ? '' : ' · 纯 CPU'}{!info.systemd && ' · 无 systemd（容器）'}{!info.ollama_installed && ' · 未安装 Ollama'}</div>
                </div>
              )}
              {st.online && <div className="small">模型（{st.models.length}）：{st.models.length ? st.models.join('、') : <span className="muted">还没有，到「模型」页选择这台设备拉取</span>}{st.running > 0 && <span className="muted"> · 已加载 {st.running} 个</span>}{st.inflight > 0 && <span className="muted"> · 处理中 {st.inflight} 个请求</span>}</div>}
              {x.kind === 'ssh' && (
                <div className="edge-box small">
                  <b>直连入口</b>{' '}
                  {x.edge_mode ? <>
                    <Badge kind={x.edge_url ? 'ok' : 'warn'}>{({ quick: '临时隧道', token: '自有隧道', api: '自动隧道' } as any)[x.edge_mode]}</Badge>{' '}
                    {x.edge_url ? <><code>{x.edge_url}</code> <Copy text={x.edge_url} /></> : <span className="muted">地址生成中…</span>}
                    {x.edge_error && <div className="alert err small">{x.edge_error}</div>}
                    {x.edge_synced_at > 0 && <span className="muted"> · 同步于 {fmtTime(x.edge_synced_at)}</span>}
                  </> : <span className="muted">未开启（API 流量经面板服务器转发）</span>}
                  <button className="small ghost" onClick={() => setEdge(x)}>{x.edge_mode ? '设置' : '开启'}</button>
                </div>
              )}
              {x.vast_id > 0 && <div className="muted small">Vast.ai 实例 {x.vast_id} · ${x.vast_dph.toFixed(3)}/小时（在「Vast.ai 租机」里停机或销毁）</div>}
              {x.note && <div className="muted small">备注：{x.note}</div>}
              <div className="row gap-s wrap" style={{ marginTop: 8 }}>
                <button className="small" disabled={busy === x.id} onClick={() => act(x, 'test')}>{busy === x.id ? '…' : '检测'}</button>
                {x.kind === 'ssh' && <>
                  <button className="small" onClick={() => act(x, 'install')}>{info?.ollama_installed ? '升级/修复 Ollama' : '安装 Ollama'}</button>
                  <button className="small ghost" onClick={() => act(x, 'restart')}>重启 Ollama</button>
                  <button className="small ghost" onClick={() => act(x, 'stop')}>停止</button>
                  <button className="small ghost" onClick={() => act(x, 'logs')}>日志</button>
                </>}
                <a className="btn small ghost" href="#/models" onClick={() => localStorage.setItem('odk_model_device', String(x.id))}>管理模型</a>
                <button className="small ghost" onClick={() => setTerm(x)}>终端</button>
                <button className="small ghost" onClick={() => setHarden(x)}>SSH 加固</button>
                <button className="small ghost" onClick={() => setEdit(x)}>编辑</button>
                {x.kind === 'ssh' && <button className="small ghost danger" onClick={async () => { if (confirm(`删除设备 ${x.name}？不会动远程机器上的任何东西。`)) { await del('/devices/' + x.id); d.reload() } }}>删除</button>}
              </div>
              {st.checked_at > 0 && <div className="muted small">检测于 {fmtTime(st.checked_at)}</div>}
            </div>
          )
        })}
      </div>
      {harden && <SSHHarden dev={harden} onClose={ch => { setHarden(null); if (ch) d.reload() }} />}
      {term && <Modal title={'终端 · ' + term.name} onClose={() => setTerm(null)} wide><Suspense fallback={<p>加载终端…</p>}><TerminalView dev={term} /></Suspense></Modal>}
      {edit && <DeviceEditor dev={edit} groups={groups} pub={public_key} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); d.reload() }} />}
      {edge && <EdgeEditor dev={edge} onClose={() => setEdge(null)} onDone={() => { setEdge(null); d.reload() }} />}
      {group && <GroupEditor g={group} onClose={() => setGroup(null)} onSaved={() => { setGroup(null); d.reload() }} />}
      {logs && <Modal title={logs.name + ' · Ollama 日志'} onClose={() => setLogs(null)} wide><pre className="log tall">{logs.lines.join('\n') || '（空）'}</pre></Modal>}
    </div>
  )
}

function DeviceEditor({ dev, groups, pub, onClose, onSaved }: { dev: any; groups: any[]; pub: string; onClose: () => void; onSaved: () => void }) {
  const isNew = !dev.id
  const local = dev.kind === 'local'
  const [f, setF] = useState<any>({ ...dev, secret: '', ssh_command: '', group_id: dev.group_id ?? null })
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const set = (k: string, v: any) => setF({ ...f, [k]: v })
  const save = async () => {
    setErr(''); setBusy(true)
    try {
      const body = { ...f, port: Number(f.port) || 22, ollama_port: Number(f.ollama_port) || 11434 }
      if (isNew) {
        const r = await post('/devices', body)
        if (!r.status?.online) setErr('设备已添加，但暂时连不上 Ollama：' + (r.status?.error || '') + '。如果是新机器，请在设备卡片上点“安装 Ollama”。')
        else onSaved()
        if (!r.status?.online) setTimeout(onSaved, 4000)
      } else { await put('/devices/' + dev.id, body); onSaved() }
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <Modal title={isNew ? '添加设备' : '编辑 ' + dev.name} onClose={onClose} wide>
      {!local && <>
        <Field label="快速填写：粘贴 SSH 连接命令（可选）" hint="例如 Vast.ai 实例页面的 “ssh -p 41234 root@ssh5.vast.ai -L 8080:localhost:8080”，会自动识别主机、端口和用户名">
          <input value={f.ssh_command} onChange={e => set('ssh_command', e.target.value)} placeholder="ssh -p 端口 用户@主机" />
        </Field>
        <div className="grid2">
          <Field label="主机（IP 或域名）"><input value={f.host || ''} onChange={e => set('host', e.target.value)} placeholder="1.2.3.4" /></Field>
          <div className="grid2">
            <Field label="SSH 端口"><input type="number" value={f.port} onChange={e => set('port', e.target.value)} /></Field>
            <Field label="用户名" hint="非 root 需要免密 sudo"><input value={f.username} onChange={e => set('username', e.target.value)} /></Field>
          </div>
        </div>
        <Field label="登录方式">
          <div className="seg">
            {[['manager_key', '管理端公钥（推荐）'], ['password', '密码'], ['private_key', '私钥']].map(([k, l]) => <button key={k} className={f.auth === k ? 'active' : ''} onClick={() => set('auth', k)}>{l}</button>)}
          </div>
        </Field>
        {f.auth === 'manager_key' && <div className="small">把这段公钥加到目标机的 <code>~/.ssh/authorized_keys</code>（Vast.ai：Account → SSH Keys 添加后新建实例即可）：<pre className="log">{pub}</pre><Copy text={pub} label="复制公钥" /></div>}
        {f.auth === 'password' && <Field label={isNew ? 'SSH 密码' : 'SSH 密码（留空不修改）'}><input type="password" value={f.secret} onChange={e => set('secret', e.target.value)} autoComplete="new-password" /></Field>}
        {f.auth === 'private_key' && <Field label={isNew ? 'SSH 私钥' : 'SSH 私钥（留空不修改）'} hint="OpenSSH 格式、未加密的私钥（-----BEGIN OPENSSH PRIVATE KEY-----）。用本机主密钥加密保存。"><textarea className="mono" rows={5} value={f.secret} onChange={e => set('secret', e.target.value)} /></Field>}
      </>}
      <div className="grid2">
        <Field label="名称"><input value={f.name || ''} onChange={e => set('name', e.target.value)} placeholder="例如 vast-4090-1" /></Field>
        <Field label="设备组">
          <select value={f.group_id ?? ''} onChange={e => set('group_id', e.target.value ? Number(e.target.value) : null)}>
            <option value="">未分组</option>
            {groups.map(g => <option key={g.id} value={g.id}>{g.name}</option>)}
          </select>
        </Field>
      </div>
      {!local && <Field label="远程 Ollama 端口" hint="远程机器上 Ollama 监听的本机端口，一般不用改"><input type="number" value={f.ollama_port} onChange={e => set('ollama_port', e.target.value)} /></Field>}
      <Field label="备注"><input value={f.note || ''} onChange={e => set('note', e.target.value)} /></Field>
      {!isNew && <label className="small"><input type="checkbox" checked={f.enabled} onChange={e => set('enabled', e.target.checked)} /> 启用（停用后不会再分配请求）</label>}
      {!isNew && !local && <div><button className="ghost small" onClick={async () => { await post(`/devices/${dev.id}/action`, { action: 'resethostkey' }); setErr('已重置主机密钥') }}>重置主机密钥</button> <span className="muted small">重装系统或换了机器、提示“主机密钥不一致”时使用</span></div>}
      <ErrorBox error={err} />
      <button className="primary" disabled={busy} onClick={save}>{busy ? '连接中…' : isNew ? '添加并连接' : '保存'}</button>
    </Modal>
  )
}

function GroupEditor({ g, onClose, onSaved }: { g: any; onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState(g.name || '')
  const [desc, setDesc] = useState(g.description || '')
  const [err, setErr] = useState('')
  return (
    <Modal title={g.id ? '编辑设备组' : '新建设备组'} onClose={onClose}>
      <Field label="组名"><input value={name} onChange={e => setName(e.target.value)} placeholder="例如 GPU 集群、Vast 租用、CPU 备用" /></Field>
      <Field label="说明"><input value={desc} onChange={e => setDesc(e.target.value)} /></Field>
      <ErrorBox error={err} />
      <button className="primary" onClick={async () => { try { await post('/groups', { id: g.id, name, description: desc }); onSaved() } catch (e: any) { setErr(e.message) } }}>保存</button>
    </Modal>
  )
}

function EdgeEditor({ dev, onClose, onDone }: { dev: any; onClose: () => void; onDone: () => void }) {
  const toast = useToast()
  const [mode, setMode] = useState(dev.edge_mode || 'quick')
  const [token, setToken] = useState('')
  const [host, setHost] = useState(dev.edge_hostname || '')
  const [sub, setSub] = useState(dev.name.toLowerCase().replace(/[^a-z0-9-]/g, '-'))
  const [err, setErr] = useState('')
  const go = async (m: string) => {
    setErr('')
    if (m === 'off' && !confirm(`关闭 ${dev.name} 的直连入口？用这个地址的客户端将无法访问${dev.edge_mode === 'api' ? '，自动创建的 Cloudflare 隧道和 DNS 记录也会删除' : ''}。`)) return
    try { await post(`/devices/${dev.id}/edge`, { mode: m, token, hostname: host, subdomain: sub }); toast('已开始，进度见后台任务'); onDone() } catch (e: any) { setErr(e.message) }
  }
  return (
    <Modal title={'直连入口 · ' + dev.name} onClose={onClose} wide>
      <p className="small">开启后，这台远程机会运行一个精简网关和它自己的 Cloudflare 隧道，用户可以直接调用这台机器，<b>流量不再经过面板服务器</b>，也分摊了单条隧道的并发和流量限制。用户、密钥、IP 白名单、预设提示词由面板自动同步过去（每 20 秒检查一次），请求记录定期拉回面板统计。只有设备组包含这台设备的用户（或没有限制设备组的用户）能在这个入口使用。</p>
      <div className="seg">
        {[['quick', '临时隧道（免域名）'], ['api', '自动创建（用面板的 CF Token）'], ['token', '自己的隧道 Token']].map(([k, l]) => <button key={k} className={mode === k ? 'active' : ''} onClick={() => setMode(k)}>{l}</button>)}
      </div>
      {mode === 'quick' && <div className="alert warn small">trycloudflare 临时地址：重启后会变（面板会自动更新显示），每条最多 200 个并发请求，<b>不支持 /v1 接口的 SSE 流式输出</b>（Ollama 原生 /api 流式可用）。正式使用请选另外两种。</div>}
      {mode === 'api' && <Field label="子域名" hint="会在「外网访问」里绑定的同一个域名下创建，如 gpu1 → gpu1.你的域名。需要先在「外网访问」用 API Token 方式绑定过面板隧道。">
        <input value={sub} onChange={e => setSub(e.target.value)} />
      </Field>}
      {mode === 'token' && <>
        <Field label="隧道 Token" hint="Cloudflare Zero Trust → Networks → Tunnels → 新建隧道，复制安装命令里的 token（也可以整条命令粘贴）"><textarea rows={3} className="mono" value={token} onChange={e => setToken(e.target.value)} /></Field>
        <Field label="公共主机名" hint={<>在隧道的 Public Hostname 里把它指向 <code>http://127.0.0.1:18090</code></>}><input value={host} onChange={e => setHost(e.target.value)} placeholder="gpu1.example.com" /></Field>
      </>}
      <div className="alert info small">Cloudflare 限制：单个请求 100 秒内没有任何返回会报 524。网关对非流式请求会提前返回 200 并发送空白心跳（JSON 前的空格是合法的），对 /v1 流式请求发送 SSE 注释心跳，长回答和 CPU 机器加载模型都不会被断开。请求体上限 100 MB。</div>
      <ErrorBox error={err} />
      <div className="row gap-s">
        <button className="primary" onClick={() => go(mode)}>{dev.edge_mode ? '重新部署' : '开启'}</button>
        {dev.edge_mode && <button className="danger" onClick={() => go('off')}>关闭直连入口</button>}
      </div>
    </Modal>
  )
}
