import { useEffect, useState } from 'react'
import { get, post, put } from '../api'
import { Badge, Copy, ErrorBox, Field, useLoad, useToast } from '../ui'

const SOURCE: Record<string, string> = { tunnel: 'Cloudflare 隧道', domain: '域名直连', manual: '自己的反向代理' }
const lines = (s: string) => s.split(/[\s,，]+/).filter(Boolean)

/** which domains lead to the admin panel and which to the customer site */
export default function Sites() {
  const toast = useToast()
  const { data: d, error, reload } = useLoad(() => get('/admin/sites'), [], 10000)
  const [admin, setAdmin] = useState('')
  const [user, setUser] = useState('')
  const [err, setErr] = useState('')
  const [res, setRes] = useState<Record<string, any>>({})
  const adminSaved = (d?.admin_hosts || []).join('\n')
  const userSaved = (d?.user_hosts || []).join('\n')
  useEffect(() => { setAdmin(adminSaved) }, [adminSaved])
  useEffect(() => { setUser(userSaved) }, [userSaved])
  if (!d) return <ErrorBox error={error} />
  const save = async (off: boolean) => {
    setErr('')
    try { await put('/admin/sites', { off, admin_hosts: lines(admin), user_hosts: lines(user) }); toast('已保存'); reload() } catch (e: any) { setErr(e.message) }
  }
  const hasUser = d.hosts.some((h: any) => h.role === 'user')
  return (
    <div className="card">
      <div className="row between wrap">
        <h3>当前状态 {d.split ? <Badge kind="ok">已分离</Badge> : <Badge kind="muted">{d.off && hasUser ? '已暂停' : '未分离'}</Badge>}</h3>
        {hasUser && <button className="ghost" onClick={() => (d.off || confirm('暂停后，所有域名都能同时打开后台和用户端。继续？')) && save(!d.off)}>{d.off ? '重新开启分离' : '暂停分离'}</button>}
      </div>
      <p className="small">添加第一个用户端域名后自动分离：用户端域名打不开后台，也调不到后台接口，管理员账号不能在那里登录；后台域名只允许管理员登录，不能注册。用服务器 IP 打开的始终是后台。</p>
      {!hasUser && <div className="alert info small">还没有用户端域名。在上面的「用户端域名」（隧道）或「域名直连」里添加，指向选“用户端”；用自己的 nginx 等反向代理时，在下面填写。</div>}
      {d.hosts.length > 0 && <div className="table-wrap"><table><thead><tr><th>域名</th><th>用途</th><th>来源</th><th></th></tr></thead><tbody>
        {d.hosts.map((h: any) => <tr key={h.role + h.host}>
          <td><a href={h.url} target="_blank" rel="noreferrer">{h.host}</a>{h.host === d.current_host && <span className="muted small">（当前）</span>}
            {res[h.host] && <div className={'small ' + (res[h.host].ok ? 'ok-text' : 'err-text')}>{res[h.host].message}</div>}</td>
          <td>{h.role === 'user' ? '用户端' : '管理后台'}</td><td>{SOURCE[h.source]}</td>
          <td><button className="small" onClick={async () => {
            setRes(v => ({ ...v, [h.host]: { ok: true, message: '测试中…' } }))
            try { const r = await post('/admin/sites/test', { host: h.host }); setRes(v => ({ ...v, [h.host]: r })) } catch (e: any) { setRes(v => ({ ...v, [h.host]: { message: e.message } })) }
          }}>测试</button></td>
        </tr>)}
      </tbody></table></div>}
      {d.split && <div className="alert info small">
        <div>客户收到的邮件链接、第三方登录和支付回调都使用 <code>{d.public_url}</code>。</div>
        {d.callbacks.length > 0 && <>
          <div>请到各平台的后台核对登记的回调地址是不是下面这些，否则第三方登录会失败：</div>
          <ul>{d.callbacks.map((c: any) => <li key={c.name}>{c.name}：<code>{c.url}</code> <Copy text={c.url} /></li>)}</ul>
          <div>支付平台发到旧地址的到账通知仍然有效，但旧域名停用前要改过来。</div>
        </>}
      </div>}
      {d.admins_without_password.length > 0 && <div className="alert warn small">管理员 {d.admins_without_password.join('、')} 没有设置密码。后台域名不支持第三方登录，分离前请先设置密码，或在服务器上运行 <code>sudo ollamadeck reset-password 用户名 新密码</code>。</div>}
      <details open={admin !== '' || user !== ''}>
        <summary>用自己的反向代理（nginx、Caddy 等）时填写域名</summary>
        <div className="grid2">
          <Field label="后台域名（每行一个）"><textarea rows={3} value={admin} onChange={e => setAdmin(e.target.value)} placeholder="admin.example.com" /></Field>
          <Field label="用户端域名（每行一个）"><textarea rows={3} value={user} onChange={e => setUser(e.target.value)} placeholder="app.example.com" /></Field>
        </div>
        <p className="muted small">两个域名都转发到面板端口，并保留原始域名（nginx 加 <code>proxy_set_header Host $host;</code>）。保存后点“测试”确认。</p>
        <button onClick={() => save(d.off)}>保存</button>
      </details>
      <ErrorBox error={err} />
      <p className="muted small">万一打不开后台：在服务器上运行 <code>sudo ollamadeck reset-sites</code>，几秒后所有域名恢复为都能打开。</p>
    </div>
  )
}

const TEXT = {
  admin: { title: '后台域名（把管理后台映射到外网）', def: 'panel', common: ['panel', 'admin', 'console', 'ollama', 'deck'], bind: '绑定后台域名' },
  user: { title: '用户端域名（给客户用）', def: 'app', common: ['app', 'my', 'chat', 'www', 'portal'], bind: '绑定用户端域名' },
}

/** the admin or customer host name on the bound Cloudflare tunnel */
export function TunnelHost({ s, reload, role }: { s: any; reload: () => void; role: 'admin' | 'user' }) {
  const toast = useToast()
  const x = TEXT[role]
  const api = s.config.mode === 'api'
  const zones = useLoad(() => (api ? get('/tunnel/saved-zones') : Promise.resolve({ zones: [] })), [api])
  const curHost: string = (role === 'user' ? s.config.user_hostname : s.config.panel_hostname) || ''
  const curZone: string = (role === 'user' ? s.config.user_zone_id : s.config.panel_zone_id) || ''
  const [zone, setZone] = useState<string>(curZone || s.config.zone_id || '')
  const zoneName = (zones.data?.zones || []).find((z: any) => z.id === zone)?.name || (s.config.hostname || '').split('.').slice(1).join('.')
  const [sub, setSub] = useState(api ? (curHost.split('.')[0] || x.def) : curHost)
  const [force, setForce] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [test, setTest] = useState<any>(null)
  const save = async (value: string) => {
    setErr(''); setBusy(true)
    try {
      const r = await post('/tunnel/panel-host', { site: role, subdomain: value, zone_id: api ? zone : '', force })
      toast(r.hostname ? '域名已设置：' + r.hostname : '已解除域名'); reload()
      return r.hostname as string
    } catch (e: any) { setErr(e.message); return '' } finally { setBusy(false) }
  }
  const runTest = async (host: string) => {
    setTest({ ok: true, message: '测试中…' })
    try { setTest(role === 'admin' ? await post('/tunnel/test-panel') : await post('/admin/sites/test', { host })) } catch (e: any) { setTest({ message: e.message }) }
  }
  const panelAddr = s.panel_local || s.panel_addr || '127.0.0.1:9090'
  const unbind = role === 'user' ? '解除用户端域名后，客户将打不开这个地址；如果没有其他用户端域名，后台和用户端也不再分离。继续？' : '删除后台域名的 DNS 记录和入口规则？'
  return (
    <div style={{ marginTop: 12 }}>
      <h4>{x.title}</h4>
      {role === 'admin'
        ? <p className="muted small">API 走网关端口（{s.gateway_addr}），后台是另一个端口（{panelAddr}）。在这里给后台单独绑一个域名，和 API 共用同一条隧道，不用在服务器上开任何端口。后台暴露到公网后，建议在 Cloudflare Zero Trust → Access 给这个域名加一层登录保护，并给管理员账号设置强密码。</p>
        : <p className="muted small">客户在这个域名注册、登录、对话和购买，不能和后台域名相同。绑定后立即分离：这里打不开后台，后台域名也只允许管理员登录。不要给用户端域名加 Cloudflare Access。</p>}
      {api ? (
        <>
          <div className="row gap-s wrap">
            <input value={sub} onChange={e => setSub(e.target.value)} style={{ width: 140 }} />
            <span className="muted">.</span>
            {(zones.data?.zones || []).length > 1
              ? <select style={{ width: 'auto' }} value={zone} onChange={e => setZone(e.target.value)}>{zones.data.zones.map((z: any) => <option key={z.id} value={z.id}>{z.name}</option>)}</select>
              : <span className="muted">{zoneName || '你的域名'}</span>}
            <button className="primary" disabled={busy || !sub} onClick={() => save(sub)}>{busy ? '处理中…' : curHost ? '更换' : x.bind}</button>
            {curHost && <button className="ghost danger" disabled={busy} onClick={() => confirm(unbind) && save('')}>解除</button>}
          </div>
          <div className="row gap-s small" style={{ marginTop: 4 }}>常用：{x.common.map(c => <button key={c} className="ghost small" onClick={() => setSub(c)}>{c}</button>)}</div>
          <label className="small"><input type="checkbox" checked={force} onChange={e => setForce(e.target.checked)} /> 如果同名 DNS 记录已存在，删除后覆盖</label>
        </>
      ) : (
        <>
          <ol className="small">
            <li>打开 Cloudflare 后台 → Zero Trust → 网络 → 隧道（Tunnels），点你这条隧道 → <b>公共主机名（Public Hostname）</b> → 添加。</li>
            <li>子域填 <code>{x.def}</code>（或 {x.common.slice(1, 3).join('、')} 等），域选你的域名；服务类型 <b>HTTP</b>，URL 填 <code>{panelAddr}</code> <Copy text={panelAddr} />。</li>
            <li>保存后把完整域名填到下面，点「保存并测试」。</li>
          </ol>
          <div className="row gap-s wrap">
            <input value={sub} onChange={e => setSub(e.target.value)} style={{ width: 260 }} placeholder={x.def + '.example.com'} />
            <button className="primary" disabled={busy || !sub.trim()} onClick={async () => { const h = await save(sub.trim()); if (h) runTest(h) }}>保存并测试</button>
            {curHost && <button className="ghost danger" disabled={busy} onClick={() => confirm(unbind) && save('')}>清除</button>}
          </div>
        </>
      )}
      {curHost && <div className="row gap-s" style={{ marginTop: 8 }}>
        <a href={'https://' + curHost} target="_blank" rel="noreferrer"><code>https://{curHost}</code></a> <Copy text={'https://' + curHost} />
        <button className="small" onClick={() => runTest(curHost)}>测试域名</button>
      </div>}
      {test && <div className={'alert small ' + (test.ok ? 'info' : 'err')} style={{ marginTop: 8 }}>{test.message}</div>}
      <ErrorBox error={err} />
    </div>
  )
}
