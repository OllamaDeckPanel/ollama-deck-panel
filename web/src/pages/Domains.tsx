import { useEffect, useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Empty, Field, Modal, useLoad, useToast } from '../ui'

const CERT: Record<string, string> = { acme: "Let's Encrypt 免费自动", cf_origin: 'Cloudflare 源站证书', custom: '上传的证书' }

export default function Domains() {
  const toast = useToast()
  const d = useLoad(() => get('/domains'), [], 10000)
  const [adding, setAdding] = useState(false)
  const [ports, setPorts] = useState({ https_addr: '', http_addr: '', acme_email: '' })
  const [results, setResults] = useState<Record<number, any>>({})
  const [certFor, setCertFor] = useState<any>(null)
  useEffect(() => { if (d.data) setPorts({ https_addr: d.data.https_addr, http_addr: d.data.http_addr, acme_email: d.data.acme_email }) }, [d.data?.https_addr, d.data?.http_addr, d.data?.acme_email])
  if (!d.data) return null
  const s = d.data
  return (
    <div className="card">
      <p>把自己的域名直接解析（A/AAAA 记录）到本机公网 IP，由 OllamaDeck 在 <code>{s.https_addr}</code> 提供 HTTPS，按域名分到 API 网关、管理后台或用户端。适合有公网 IP、需要绕开 Cloudflare 100 秒限制的情况。和隧道可以同时使用。</p>
      <p className="muted small">经过隧道的域名不需要在这里加证书：Cloudflare 会自动签发边缘证书（Universal SSL 只覆盖一级子域名，例如 <code>api.example.com</code>；<code>a.b.example.com</code> 这样的二级子域名需要另买证书，否则浏览器报证书错误）。</p>
      {s.https_error && <div className="alert err">{s.https_error}</div>}
      {s.http_error && <div className="alert warn">{s.http_error}（:80 只用于 Let's Encrypt 验证和跳转 HTTPS；不能用时 Let's Encrypt 会改走 :443 验证）</div>}
      {s.domains.length === 0 ? <Empty>还没有绑定域名</Empty> : (
        <table><thead><tr><th>域名</th><th>指向</th><th>证书</th><th>到期</th><th></th></tr></thead><tbody>
          {s.domains.map((x: any) => <tr key={x.id}>
            <td><a href={'https://' + x.host + (x.target !== 'api' ? '' : '/health')} target="_blank" rel="noreferrer">{x.host}</a>
              {x.last_error && <div className="small err-text">{x.last_error}</div>}
              {results[x.id] && <div className={'small ' + (results[x.id].ok ? 'ok-text' : 'err-text')}>{results[x.id].message}</div>}</td>
            <td><select value={x.target} onChange={async e => { try { await put('/domains/' + x.id, { target: e.target.value }) } catch (e: any) { toast(e.message, 'err') } d.reload() }}>
              <option value="api">API 网关</option><option value="panel">管理后台</option><option value="user">用户端</option></select></td>
            <td>{CERT[x.cert_mode]}</td>
            <td>{x.expires_at ? fmtTime(x.expires_at) : <span className="muted">{x.cert_mode === 'acme' ? '首次访问时申请' : '-'}</span>}</td>
            <td className="row gap-s">
              <button className="small" onClick={async () => { setResults({ ...results, [x.id]: { message: '测试中…（首次申请证书可能要 1 分钟）' } }); const r = await post('/domains/' + x.id + '/test'); setResults(v => ({ ...v, [x.id]: r })); d.reload() }}>测试</button>
              <button className="small ghost" onClick={() => setCertFor(x)}>换证书</button>
              <button className="small ghost danger" onClick={async () => { if (!confirm('删除域名 ' + x.host + '？')) return; await del('/domains/' + x.id); d.reload() }}>删除</button>
            </td>
          </tr>)}
        </tbody></table>
      )}
      <div className="row gap-s" style={{ marginTop: 10 }}>
        <button className="primary" onClick={() => setAdding(true)}>添加域名</button>
      </div>
      <details style={{ marginTop: 12 }}>
        <summary>端口与证书设置</summary>
        <div className="grid2">
          <Field label="HTTPS 端口" hint="默认 443。改成 8443 时访问地址要带端口"><input value={ports.https_addr} onChange={e => setPorts({ ...ports, https_addr: e.target.value })} /></Field>
          <Field label="HTTP 端口" hint="默认 80，用于证书验证和跳转；填 off 关闭"><input value={ports.http_addr} onChange={e => setPorts({ ...ports, http_addr: e.target.value })} /></Field>
          <Field label="证书通知邮箱（可选）" hint="Let's Encrypt 到期提醒"><input value={ports.acme_email} onChange={e => setPorts({ ...ports, acme_email: e.target.value })} /></Field>
        </div>
        <button onClick={async () => { try { await post('/domains/settings', ports); toast('已保存'); d.reload() } catch (e: any) { toast(e.message, 'err') } }}>保存</button>
        <p className="muted small">记得在云服务器安全组 / 防火墙放行这两个端口。</p>
      </details>
      {adding && <AddDomain hasToken={s.has_cf_token} onClose={() => { setAdding(false); d.reload() }} />}
      {certFor && <CertModal dom={certFor} onClose={() => { setCertFor(null); d.reload() }} />}
    </div>
  )
}

function AddDomain({ hasToken, onClose }: { hasToken: boolean; onClose: () => void }) {
  const [f, setF] = useState({ host: '', target: 'api', cert_mode: 'acme', cert_pem: '', key_pem: '', cf_token: '' })
  const [dns, setDns] = useState<any>(null)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const check = async () => {
    setDns({ message: '检查中…' })
    try {
      const r = await get('/domains/check?host=' + encodeURIComponent(f.host.trim()))
      setDns(r)
      if (r.proxied && f.cert_mode === 'acme') setF(v => ({ ...v, cert_mode: 'cf_origin' }))
    } catch (e: any) { setDns({ message: e.message }) }
  }
  return (
    <Modal title="添加域名" onClose={onClose} wide>
      <Field label="域名" hint="先在 DNS 服务商处添加 A 记录指向本机公网 IP">
        <div className="row gap-s"><input value={f.host} placeholder="api.example.com" onChange={e => setF({ ...f, host: e.target.value })} /><button className="ghost" onClick={check} disabled={!f.host}>检查解析</button></div>
      </Field>
      {dns && <div className={'alert ' + (dns.ok ? 'ok' : dns.resolved ? 'warn' : 'info') + ' small'}>{dns.message}{dns.resolved?.length > 0 && <div>解析结果：{dns.resolved.join(', ')}；本机：{dns.server_ips?.join(', ') || '未知'}</div>}</div>}
      <Field label="指向">
        <select value={f.target} onChange={e => setF({ ...f, target: e.target.value })}><option value="api">API 网关（/v1、/api）</option><option value="panel">管理后台</option><option value="user">用户端（客户登录、对话、购买）</option></select>
      </Field>
      <Field label="SSL 证书">
        <div className="seg">
          {Object.entries(CERT).map(([k, v]) => <button key={k} className={f.cert_mode === k ? 'active' : ''} onClick={() => setF({ ...f, cert_mode: k })}>{v}</button>)}
        </div>
      </Field>
      {f.cert_mode === 'acme' && <p className="muted small">免费，90 天自动续期。要求域名直接解析到本机（灰色云），并且公网能访问 :80 或 :443。保存后点“测试”触发首次申请。</p>}
      {f.cert_mode === 'cf_origin' && <>
        <p className="muted small">免费，有效期 15 年，只被 Cloudflare 信任，所以域名必须开启橙色云代理，并把 Cloudflare 的 SSL/TLS 模式设为 Full (strict)。{hasToken ? '默认使用隧道里保存的 API Token（需要 SSL and Certificates: Edit 权限），也可以另填一个。' : ''}</p>
        <Field label={hasToken ? 'Cloudflare API Token（可留空）' : 'Cloudflare API Token'}><input type="password" value={f.cf_token} onChange={e => setF({ ...f, cf_token: e.target.value })} /></Field>
      </>}
      {f.cert_mode === 'custom' && <>
        <Field label="证书（PEM，含中间证书）"><textarea rows={5} value={f.cert_pem} onChange={e => setF({ ...f, cert_pem: e.target.value })} placeholder="-----BEGIN CERTIFICATE-----" /></Field>
        <Field label="私钥（PEM）" hint="加密保存，不会再显示"><textarea rows={4} value={f.key_pem} onChange={e => setF({ ...f, key_pem: e.target.value })} placeholder="-----BEGIN PRIVATE KEY-----" /></Field>
      </>}
      {err && <div className="alert err">{err}</div>}
      <div className="row gap-s">
        <button className="primary" disabled={busy || !f.host} onClick={async () => {
          setBusy(true); setErr('')
          try { await post('/domains', f); onClose() } catch (e: any) { setErr(e.message) }
          setBusy(false)
        }}>{busy ? '处理中…' : '添加'}</button>
        <button className="ghost" onClick={onClose}>取消</button>
      </div>
    </Modal>
  )
}

function CertModal({ dom, onClose }: { dom: any; onClose: () => void }) {
  const [c, setC] = useState({ cert_pem: '', key_pem: '' })
  const [err, setErr] = useState('')
  return (
    <Modal title={'上传证书：' + dom.host} onClose={onClose}>
      <Field label="证书（PEM）"><textarea rows={5} value={c.cert_pem} onChange={e => setC({ ...c, cert_pem: e.target.value })} /></Field>
      <Field label="私钥（PEM）"><textarea rows={4} value={c.key_pem} onChange={e => setC({ ...c, key_pem: e.target.value })} /></Field>
      {err && <div className="alert err">{err}</div>}
      <button className="primary" onClick={async () => { try { await put('/domains/' + dom.id, c); onClose() } catch (e: any) { setErr(e.message) } }}>保存</button>
      {dom.cert_mode !== 'custom' && <p className="muted small">上传后改为使用这张证书。</p>}
    </Modal>
  )
}

