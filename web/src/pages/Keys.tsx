import { useEffect, useState } from 'react'
import qrcode from 'qrcode-generator'
import { get, post, put, del, fmtTime, ApiError } from '../api'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import type { Me } from '../App'

const SCOPES: [string, string][] = [['inference', '对话/补全'], ['embed', '向量'], ['models:write', '模型管理（拉取/删除/创建）']]

export default function Keys({ me }: { me: Me }) {
  const isAdmin = me.role === 'admin'
  const toast = useToast()
  const keys = useLoad(() => get<any[]>('/keys'), [])
  const [edit, setEdit] = useState<any>(null)
  const [secret, setSecret] = useState<{ key: any; secret: string } | null>(null)
  const [reveal, setReveal] = useState<any>(null)
  const ov = useLoad(() => get('/overview'), [])
  const eps = useLoad(() => get('/endpoints'), [])
  const base = eps.data?.endpoints?.[0]?.url || ov.data?.endpoints?.tunnel_url || ov.data?.endpoints?.lan_urls?.[0] || 'http://服务器IP:8081'
  const now = Date.now() / 1000
  const gate = keys.error && (keys as any).errorObj
  const need = keys.error && /谷歌验证器/.test(keys.error)
  if (need || gate) return (
    <div>
      <h1>API 密钥</h1>
      <TotpGate onDone={() => { keys.reload(); eps.reload() }} />
    </div>
  )
  return (
    <div>
      <div className="row between"><h1>API 密钥</h1><button className="primary" onClick={() => setEdit({})}>＋ 创建密钥</button></div>
      <ErrorBox error={keys.error} />
      <Endpoints data={eps.data} />
      <div className="card">
        {keys.data && keys.data.length === 0 ? <Empty>还没有密钥。客户端调用 API 时需要在请求头带上 <code>Authorization: Bearer 密钥</code>。</Empty> : (
          <div className="table-wrap"><table>
            <thead><tr><th>名称</th><th>前缀</th>{isAdmin && <th>所属</th>}<th>权限</th><th>模型</th><th>限制</th><th>IP 白名单</th><th>最近使用</th><th>状态</th><th></th></tr></thead>
            <tbody>
              {(keys.data || []).map(k => {
                const expired = k.expires_at && k.expires_at < now
                return (
                  <tr key={k.id} className={k.revoked_at ? 'dim' : ''}>
                    <td><b>{k.name}</b></td>
                    <td><code>odk_{k.prefix}_…</code></td>
                    {isAdmin && <td>{k.username}</td>}
                    <td className="small">{k.scopes.map((s: string) => SCOPES.find(x => x[0] === s)?.[1].split('（')[0] || s).join('、')}</td>
                    <td className="small">{k.allowed_models.length ? k.allowed_models.join(', ') : <span className="muted">全部</span>}{(k.system_prompt || k.user_system_prompt) && <div><Badge kind="info">附加提示词</Badge></div>}</td>
                    <td className="small">{k.rpm_limit ? k.rpm_limit + ' 次/分' : '不限'}{k.max_concurrency ? ` · 并发 ${k.max_concurrency}` : ''}</td>
                    <td className="small">{k.ip_rules.length ? k.ip_rules.map((r: any) => r.cidr).join(', ') + (k.ip_rules[0].entry !== 'all' ? `（${k.ip_rules[0].entry === 'tunnel' ? '公网' : '局域网'}）` : '') : <span className="err-text">未设置（已拒绝所有请求）</span>}</td>
                    <td className="small">{fmtTime(k.last_used_at)}{k.last_used_ip && <div className="muted">{k.last_used_ip}</div>}</td>
                    <td>{k.revoked_at ? <Badge kind="err">已吊销</Badge> : expired ? <Badge kind="warn">已过期</Badge> : <Badge kind="ok">有效</Badge>}
                      {k.expires_at && !k.revoked_at && <div className="muted small">到期 {fmtTime(k.expires_at).split(' ')[0]}</div>}</td>
                    <td className="actions">
                      {!k.revoked_at && k.can_reveal && <button className="ghost small" onClick={() => setReveal(k)}>查看密钥</button>}
                      {!k.revoked_at && <button className="ghost small" onClick={() => setEdit(k)}>编辑</button>}
                      {!k.revoked_at && <button className="ghost small danger" onClick={async () => { if (confirm(`吊销 ${k.name}？吊销后立即失效，不可恢复。`)) { await post(`/keys/${k.id}/revoke`); toast('已吊销'); keys.reload() } }}>吊销</button>}
                      {k.revoked_at && <button className="ghost small" onClick={async () => { if (confirm('删除记录？')) { await del(`/keys/${k.id}`); keys.reload() } }}>删除</button>}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table></div>
        )}
      </div>
      {edit && <KeyEditor me={me} k={edit} onClose={() => setEdit(null)} onSaved={(r) => { setEdit(null); keys.reload(); if (r) setSecret(r) }} />}
      {reveal && <RevealKey k={reveal} onClose={() => setReveal(null)} />}
      {secret && (
        <Modal title="密钥已创建" onClose={() => setSecret(null)} wide>
          <div className="alert warn">请复制保存。之后需要再看时，点“查看密钥”并输入谷歌验证器验证码。</div>
          <div className="secret"><code>{secret.secret}</code> <Copy text={secret.secret} /></div>
          <h4>测试一下</h4>
          <pre>{`curl ${base}/v1/models -H "Authorization: Bearer ${secret.secret}"`}</pre>
          <p className="muted small">在 Open WebUI / LobeChat / Cherry Studio 等客户端中，选择 “OpenAI 兼容”，API 地址填 <code>{base}/v1</code>，密钥填上面这串。模型名可以填 <code>auto</code>，按你在「模型排行」里的顺序自动选。</p>
        </Modal>
      )}
    </div>
  )
}

function KeyEditor({ me, k, onClose, onSaved }: { me: Me; k: any; onClose: () => void; onSaved: (r?: any) => void }) {
  const isAdmin = me.role === 'admin'
  const isNew = !k.id
  const models = useLoad(() => get('/models/all').catch(() => ({ models: [] })), [])
  const users = useLoad(() => (isAdmin ? get<any[]>('/users') : Promise.resolve([])), [])
  const [name, setName] = useState(k.name || '')
  const [scopes, setScopes] = useState<string[]>(k.scopes || ['inference', 'embed'])
  const [allModels, setAllModels] = useState(!(k.allowed_models?.length))
  const [selModels, setSelModels] = useState<string[]>(k.allowed_models || [])
  const [rpm, setRpm] = useState(String(k.rpm_limit || ''))
  const [conc, setConc] = useState(String(k.max_concurrency || ''))
  const [exp, setExp] = useState(k.expires_at ? new Date(k.expires_at * 1000).toISOString().slice(0, 10) : '')
  const [ips, setIps] = useState((k.ip_rules || []).map((r: any) => r.cidr).join('\n'))
  const [ipEntry, setIpEntry] = useState(k.ip_rules?.[0]?.entry || 'all')
  const [owner, setOwner] = useState<number>(0)
  const [prompt, setPrompt] = useState(k.system_prompt || '')
  const [code, setCode] = useState('')
  const [err, setErr] = useState('')
  const toggle = (arr: string[], v: string) => (arr.includes(v) ? arr.filter(x => x !== v) : [...arr, v])
  const save = async () => {
    setErr('')
    const body = {
      name, scopes, allowed_models: allModels ? [] : selModels,
      rpm_limit: Number(rpm) || 0, max_concurrency: Number(conc) || 0,
      expires_at: exp ? Math.floor(new Date(exp + 'T23:59:59').getTime() / 1000) : null,
      ip_whitelist: ips.split(/[\n,，\s]+/).map((s: string) => s.trim()).filter(Boolean), ip_entry: ipEntry,
      user_id: owner || undefined,
      system_prompt: prompt,
      totp_code: code,
    }
    if (!body.ip_whitelist.length) { setErr('请至少填写一个允许的 IP（只接受白名单内的请求）'); return }
    if (isNew && !/^\d{6}$/.test(code)) { setErr('请输入谷歌验证器里的 6 位验证码'); return }
    try {
      if (isNew) onSaved(await post('/keys', body))
      else { await put(`/keys/${k.id}`, body); onSaved() }
    } catch (e: any) { setErr(e.message) }
  }
  return (
    <Modal title={isNew ? '创建 API 密钥' : '编辑 ' + k.name} onClose={onClose} wide>
      <div className="grid2">
        <div>
          <Field label="名称" hint="用来区分用途，例如 open-webui、张三的笔记本"><input value={name} onChange={e => setName(e.target.value)} autoFocus /></Field>
          {isAdmin && isNew && (
            <Field label="归属用户">
              <select value={owner} onChange={e => setOwner(Number(e.target.value))}>
                <option value={0}>我自己</option>
                {(users.data || []).filter(u => u.id !== me.id).map(u => <option key={u.id} value={u.id}>{u.username}</option>)}
              </select>
            </Field>
          )}
          <Field label="权限">
            <div className="checks">
              {SCOPES.filter(s => isAdmin || s[0] !== 'models:write').map(([v, l]) => (
                <label key={v}><input type="checkbox" checked={scopes.includes(v)} onChange={() => setScopes(toggle(scopes, v))} /> {l}</label>
              ))}
            </div>
          </Field>
          <Field label="可用模型">
            <label><input type="checkbox" checked={allModels} onChange={e => setAllModels(e.target.checked)} /> 全部模型</label>
            {!allModels && (
              <div className="checks scroll">
                {(models.data?.models || []).map((m: any) => (
                  <label key={m.name}><input type="checkbox" checked={selModels.includes(m.name)} onChange={() => setSelModels(toggle(selModels, m.name))} /> {m.name}</label>
                ))}
              </div>
            )}
          </Field>
        </div>
        <div>
          <div className="grid2">
            <Field label="每分钟请求数" hint="留空不限"><input type="number" min={0} value={rpm} onChange={e => setRpm(e.target.value)} /></Field>
            <Field label="最大并发" hint="CPU 机器建议 1–2"><input type="number" min={0} value={conc} onChange={e => setConc(e.target.value)} /></Field>
          </div>
          <Field label="过期日期" hint="留空永不过期"><input type="date" value={exp} onChange={e => setExp(e.target.value)} /></Field>
          <Field label="IP 白名单（必填，每行一个 IP 或 CIDR，可填多个）" hint={<>只接受这些地址发来的请求，其他 IP 一律拒绝。<MyIP onPick={ip => setIps(ips ? ips + '\n' + ip : ip)} /></>}>
            <textarea rows={4} value={ips} onChange={e => setIps(e.target.value)} placeholder={'203.0.113.10\n198.51.100.0/24\n2001:db8::/32'} />
          </Field>
          <Field label="白名单适用入口">
            <select value={ipEntry} onChange={e => setIpEntry(e.target.value)}>
              <option value="all">公网和局域网都限制</option>
              <option value="tunnel">只限制公网（Cloudflare）入口</option>
              <option value="lan">只限制局域网入口</option>
            </select>
          </Field>
        </div>
      </div>
      <Field label="附加提示词（可选）" hint={<>用这个密钥的每次对话都会自动把这段内容附加到系统提示词后面（OpenAI /v1/chat/completions、Ollama /api/chat、/api/generate 都生效）。例如固定回答语言、身份、格式要求。{k.user_system_prompt ? <> 该用户本身还有一段预设提示词，会排在这段前面。</> : null}</>}>
        <textarea rows={3} value={prompt} onChange={e => setPrompt(e.target.value)} placeholder="例如：你是公司的客服助手，请始终用简体中文、简洁地回答。" />
      </Field>
      {isNew && <Field label="谷歌验证器验证码" hint="打开 Google Authenticator，输入 OllamaDeck 这一项当前显示的 6 位数字">
        <input className="otp-input" inputMode="numeric" maxLength={6} value={code} onChange={e => setCode(e.target.value.replace(/\D/g, ''))} placeholder="000000" />
      </Field>}
      <ErrorBox error={err} />
      <button className="primary" onClick={save} disabled={!name}>{isNew ? '验证并创建' : '保存'}</button>
    </Modal>
  )
}

function MyIP({ onPick }: { onPick: (ip: string) => void }) {
  const [ip, setIp] = useState('')
  useEffect(() => { get('/auth/myip').then(r => setIp(r.ip)).catch(() => {}) }, [])
  if (!ip) return null
  return <> 你当前访问面板的 IP 是 <code>{ip}</code> <button className="ghost small" type="button" onClick={() => onPick(ip)}>添加</button></>
}

export function TotpGate({ onDone, reason }: { onDone: () => void; reason?: string }) {
  const st = useLoad(() => get('/auth/totp'), [])
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null)
  const [code, setCode] = useState('')
  const [err, setErr] = useState('')
  if (!st.data) return <ErrorBox error={st.error} />
  const enabled = st.data.enabled
  const submit = async () => {
    setErr('')
    try {
      if (enabled) await post('/auth/totp/verify', { code })
      else { await post('/auth/totp/enable', { code }) }
      onDone()
    } catch (e: any) { setErr(e.message) }
  }
  let qr = ''
  if (setup) { const q = qrcode(0, 'M'); q.addData(setup.uri); q.make(); qr = q.createSvgTag({ cellSize: 4, margin: 2, scalable: true }) }
  return (
    <div className="card" style={{ maxWidth: 560 }}>
      {enabled ? <>
        <h3>验证谷歌验证器</h3>
        <p className="small">{reason || '查看和管理 API 密钥'}需要先验证身份。打开手机上的 Google Authenticator（或其他 TOTP 应用），输入 OllamaDeck 当前的 6 位数字。验证后 10 分钟内有效。</p>
      </> : <>
        <h3>绑定谷歌验证器</h3>
        <p className="small">创建和查看 API 密钥需要绑定 Google Authenticator（也可用 Microsoft Authenticator、1Password 等任意 TOTP 应用）。</p>
        {!setup ? <button className="primary" onClick={async () => { try { setSetup(await post('/auth/totp/setup')) } catch (e: any) { setErr(e.message) } }}>生成绑定二维码</button> : <>
          <ol className="small">
            <li>在验证器里点“＋”→“扫描二维码”：<div className="qr" dangerouslySetInnerHTML={{ __html: qr }} /></li>
            <li>无法扫码时选择“输入设置密钥”，填：<code>{setup.secret}</code> <Copy text={setup.secret} /></li>
            <li>输入验证器显示的 6 位数字完成绑定</li>
          </ol>
        </>}
      </>}
      {(enabled || setup) && <div className="row gap-s">
        <input className="otp-input" inputMode="numeric" maxLength={6} value={code} autoFocus onChange={e => setCode(e.target.value.replace(/\D/g, ''))} onKeyDown={e => { if (e.key === 'Enter' && code.length === 6) submit() }} placeholder="000000" />
        <button className="primary" disabled={code.length !== 6} onClick={submit}>{enabled ? '验证' : '完成绑定'}</button>
      </div>}
      <ErrorBox error={err} />
      <p className="muted small">手机丢失时，请管理员在「用户」页重置你的绑定（或在服务器上运行 <code>sudo ollamadeck reset-totp 用户名</code>）。</p>
    </div>
  )
}

function RevealKey({ k, onClose }: { k: any; onClose: () => void }) {
  const [code, setCode] = useState('')
  const [secret, setSecret] = useState('')
  const [err, setErr] = useState('')
  const go = async () => {
    setErr('')
    try { const r = await post(`/keys/${k.id}/reveal`, { code }); setSecret(r.secret) } catch (e: any) { setErr(e instanceof ApiError ? e.message : String(e)) }
  }
  return (
    <Modal title={'查看密钥 · ' + k.name} onClose={onClose}>
      {secret ? <div className="secret"><code>{secret}</code> <Copy text={secret} /></div> : <>
        <p className="small">输入谷歌验证器当前的 6 位验证码。</p>
        <div className="row gap-s">
          <input className="otp-input" inputMode="numeric" maxLength={6} value={code} autoFocus onChange={e => setCode(e.target.value.replace(/\D/g, ''))} onKeyDown={e => { if (e.key === 'Enter' && code.length === 6) go() }} placeholder="000000" />
          <button className="primary" disabled={code.length !== 6} onClick={go}>查看</button>
        </div>
      </>}
      <ErrorBox error={err} />
    </Modal>
  )
}

function Endpoints({ data }: { data: any }) {
  const list = data?.endpoints || []
  return (
    <div className="card">
      <h3>接入地址</h3>
      {list.length === 0 ? <p className="muted small">管理员还没有开启外网入口。局域网内可以用 <code>http://服务器IP:{data?.lan_port || 8081}</code>。</p> : list.map((e: any) => (
        <div key={e.url} className="endpoint">
          <div className="row between wrap"><b>{e.label}</b>{e.online ? <Badge kind="ok">在线</Badge> : <Badge kind="err">离线</Badge>}</div>
          <div><code>{e.url}/v1</code> <Copy text={e.url + '/v1'} /> <span className="muted small">（OpenAI 兼容） · Ollama 原生：<code>{e.url}</code></span></div>
          <div className="muted small">{e.notes}{e.models?.length ? ' · 模型：' + e.models.join('、') : ''}</div>
        </div>
      ))}
      <details open={list.length > 0}>
        <summary className="small">调用示例</summary>
        <pre className="log">{`curl ${list[0]?.url || 'https://你的域名'}/v1/chat/completions \\
  -H "Authorization: Bearer odk_你的密钥" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"qwen3:1.7b","stream":true,"messages":[{"role":"user","content":"你好"}]}'`}</pre>
        <pre className="log">{`# Python (pip install openai)
from openai import OpenAI
client = OpenAI(base_url="${list[0]?.url || 'https://你的域名'}/v1", api_key="odk_你的密钥")
r = client.chat.completions.create(model="qwen3:1.7b", messages=[{"role":"user","content":"你好"}])
print(r.choices[0].message.content)`}</pre>
        <p className="muted small">兼容 OpenAI 接口（/v1/chat/completions、/v1/embeddings、/v1/models）和 Ollama 原生接口（/api/chat、/api/generate、/api/embed）。Open WebUI、LobeChat、Cherry Studio 等填地址和密钥即可。</p>
      </details>
      <p className="muted small">同一个密钥在所有入口都能用（受你的设备组限制）。经 Cloudflare 的请求：100 秒内无返回会被断开（网关已自动发送心跳）、单个请求体最大 100 MB。</p>
      <details>
        <summary className="small">长任务（CPU 上的大模型、长文本）：用异步接口，不受 Cloudflare 100 秒限制</summary>
        <p className="small">在任意推理/向量接口前面加 <code>/async</code>，立即返回任务 ID，再用同一个密钥取结果（<code>wait</code> 最多等 90 秒，没完成就再请求一次）。结果保留 1 小时。</p>
        <pre className="log">{`BASE=${list[0]?.url || 'https://你的域名'}
# 1. 提交（立即返回 202）
curl -s $BASE/async/v1/chat/completions -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"qwen2.5:7b","messages":[{"role":"user","content":"写一篇 2000 字的文章"}]}'
# => {"id":"job_xxx","status":"queued","poll_url":"/async/jobs/job_xxx"}

# 2. 取结果（status: queued / running / done / error / canceled）
curl -s "$BASE/async/jobs/job_xxx?wait=60" -H "Authorization: Bearer $KEY"

# 取消：curl -X DELETE $BASE/async/jobs/job_xxx -H "Authorization: Bearer $KEY"
# 我的任务列表：curl $BASE/async/jobs -H "Authorization: Bearer $KEY"`}</pre>
        <p className="muted small">其它办法：用流式输出（stream: true，边生成边返回，不会超时）；或走「直连入口」/ 局域网地址，不经过 Cloudflare。</p>
      </details>
    </div>
  )
}
