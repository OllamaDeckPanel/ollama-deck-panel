import { useEffect, useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, Empty, ErrorBox, Field, useLoad, useToast } from '../ui'

const ENTRY: Record<string, string> = { all: '全部入口', tunnel: '公网（Cloudflare / 绑定域名）', lan: '局域网直连' }

export default function Access() {
  const toast = useToast()
  const d = useLoad(() => get('/ip-rules'), [])
  const keys = useLoad(() => get<any[]>('/keys'), [])
  const [cidr, setCidr] = useState('')
  const [action, setAction] = useState('allow')
  const [entry, setEntry] = useState('all')
  const [note, setNote] = useState('')
  const [err, setErr] = useState('')
  const [keyless, setKeyless] = useState('')
  const [tIP, setTIP] = useState('')
  const [tEntry, setTEntry] = useState('tunnel')
  const [tKey, setTKey] = useState(0)
  const [tRes, setTRes] = useState<any>(null)
  useEffect(() => { if (d.data) setKeyless(d.data.lan_keyless_cidrs.join('\n')) }, [d.data])

  const add = async (c = cidr, a = action, e = entry, n = note) => {
    setErr('')
    try { await post('/ip-rules', { cidr: c, action: a, entry: e, note: n }); setCidr(''); setNote(''); d.reload(); toast('已添加') } catch (x: any) { setErr(x.message) }
  }
  const saveKeyless = async () => {
    try {
      const s = await get('/settings')
      await put('/settings', { ...s.settings, lan_keyless_cidrs: keyless.split(/[\n,\s]+/).filter(Boolean) })
      toast('已保存'); d.reload()
    } catch (x: any) { toast(x.message, 'err') }
  }
  const rules = d.data?.rules || []
  const allowFor = (e: string) => rules.filter((r: any) => r.action === 'allow' && (r.entry === 'all' || r.entry === e)).length
  return (
    <div>
      <h1>IP 访问控制</h1>
      <div className="card">
        <p>每个 API 请求要依次通过：<b>全局 IP 规则</b> → <b>API 密钥校验</b> → <b>密钥自己的 IP 白名单</b>（在「API 密钥」里设置）。</p>
        <ul className="muted small">
          <li>拒绝规则优先。某个入口只要有一条“允许”规则，该入口就只放行白名单里的地址。</li>
          <li>公网入口的客户端 IP 取自 Cloudflare 的 CF-Connecting-IP；局域网入口取 TCP 来源地址。</li>
          <li>当前状态：公网入口 {allowFor('tunnel') ? <Badge kind="info">白名单模式（{allowFor('tunnel')} 条）</Badge> : <Badge>不限 IP，只验密钥</Badge>}，
            局域网入口 {allowFor('lan') ? <Badge kind="info">白名单模式（{allowFor('lan')} 条）</Badge> : <Badge>不限 IP，只验密钥</Badge>}</li>
          <li>这里的规则只管 API 网关，不影响面板登录。你当前访问面板的 IP：<code>{d.data?.your_ip}</code></li>
        </ul>
      </div>
      <div className="card">
        <h3>全局规则</h3>
        <div className="row gap-s wrap">
          <input placeholder="IP 或 CIDR，如 203.0.113.0/24" value={cidr} onChange={e => setCidr(e.target.value)} style={{ minWidth: 220 }} />
          <select value={action} onChange={e => setAction(e.target.value)}><option value="allow">允许</option><option value="deny">拒绝</option></select>
          <select value={entry} onChange={e => setEntry(e.target.value)}>{Object.entries(ENTRY).map(([k, v]) => <option key={k} value={k}>{v}</option>)}</select>
          <input placeholder="备注" value={note} onChange={e => setNote(e.target.value)} />
          <button className="primary" disabled={!cidr} onClick={() => add()}>添加</button>
          <button className="ghost small" onClick={async () => { for (const p of d.data.lan_presets) await post('/ip-rules', { cidr: p, action: 'allow', entry: 'lan', note: '局域网' }).catch(() => {}); d.reload() }}>一键：局域网入口只允许内网地址</button>
        </div>
        <ErrorBox error={err} />
        {rules.length === 0 ? <Empty>没有全局规则：任何 IP 只要带有效密钥都能访问。</Empty> : (
          <table>
            <thead><tr><th>CIDR</th><th>动作</th><th>入口</th><th>备注</th><th>添加时间</th><th></th></tr></thead>
            <tbody>{rules.map((r: any) => (
              <tr key={r.id}>
                <td><code>{r.cidr}</code></td>
                <td>{r.action === 'allow' ? <Badge kind="ok">允许</Badge> : <Badge kind="err">拒绝</Badge>}</td>
                <td>{ENTRY[r.entry]}</td><td>{r.note}</td><td className="small">{fmtTime(r.created_at)}</td>
                <td><button className="ghost small danger" onClick={async () => { await del('/ip-rules/' + r.id); d.reload() }}>删除</button></td>
              </tr>
            ))}</tbody>
          </table>
        )}
      </div>
      <div className="grid2">
        <div className="card">
          <h3>局域网免密钥</h3>
          <p className="muted small">列表里的地址从<b>局域网入口</b>访问时可以不带密钥（只能对话和向量，不能管理模型），方便内网的 Open WebUI 等服务直接调用。公网入口始终必须带密钥。</p>
          <Field label="每行一个 IP 或 CIDR"><textarea rows={4} value={keyless} onChange={e => setKeyless(e.target.value)} placeholder="192.168.1.20" /></Field>
          <button onClick={saveKeyless}>保存</button>
        </div>
        <div className="card">
          <h3>规则测试</h3>
          <div className="grid2">
            <Field label="客户端 IP"><input value={tIP} onChange={e => setTIP(e.target.value)} placeholder="1.2.3.4" /></Field>
            <Field label="入口"><select value={tEntry} onChange={e => setTEntry(e.target.value)}><option value="tunnel">公网</option><option value="lan">局域网</option></select></Field>
          </div>
          <Field label="使用的密钥">
            <select value={tKey} onChange={e => setTKey(Number(e.target.value))}>
              <option value={0}>（不指定）</option>
              {(keys.data || []).filter(k => !k.revoked_at).map(k => <option key={k.id} value={k.id}>{k.name}</option>)}
            </select>
          </Field>
          <button onClick={async () => setTRes(await post('/ip-rules/test', { ip: tIP, entry: tEntry, key_id: tKey }).catch(e => ({ allowed: false, reason: e.message })))}>测试</button>
          {tRes && <div className={'alert ' + (tRes.allowed ? 'ok' : 'err')}>{tRes.allowed ? '放行：' : '拒绝：'}{tRes.reason}</div>}
        </div>
      </div>
    </div>
  )
}
