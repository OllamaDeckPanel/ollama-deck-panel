import { useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import type { Me } from '../App'

const SCOPES: [string, string][] = [['inference', '对话/补全'], ['embed', '向量'], ['models:write', '模型管理（拉取/删除/创建）']]

export default function Keys({ me }: { me: Me }) {
  const isAdmin = me.role === 'admin'
  const toast = useToast()
  const keys = useLoad(() => get<any[]>('/keys'), [])
  const [edit, setEdit] = useState<any>(null)
  const [secret, setSecret] = useState<{ key: any; secret: string } | null>(null)
  const ov = useLoad(() => get('/overview'), [])
  const base = ov.data?.endpoints?.tunnel_url || ov.data?.endpoints?.lan_urls?.[0] || 'http://服务器IP:8081'
  const now = Date.now() / 1000
  return (
    <div>
      <div className="row between"><h1>API 密钥</h1><button className="primary" onClick={() => setEdit({})}>＋ 创建密钥</button></div>
      <ErrorBox error={keys.error} />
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
                    <td className="small">{k.ip_rules.length ? k.ip_rules.map((r: any) => r.cidr).join(', ') + (k.ip_rules[0].entry !== 'all' ? `（${k.ip_rules[0].entry === 'tunnel' ? '公网' : '局域网'}）` : '') : <span className="muted">不限</span>}</td>
                    <td className="small">{fmtTime(k.last_used_at)}{k.last_used_ip && <div className="muted">{k.last_used_ip}</div>}</td>
                    <td>{k.revoked_at ? <Badge kind="err">已吊销</Badge> : expired ? <Badge kind="warn">已过期</Badge> : <Badge kind="ok">有效</Badge>}
                      {k.expires_at && !k.revoked_at && <div className="muted small">到期 {fmtTime(k.expires_at).split(' ')[0]}</div>}</td>
                    <td className="actions">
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
      {secret && (
        <Modal title="密钥已创建" onClose={() => setSecret(null)} wide>
          <div className="alert warn">这是唯一一次显示完整密钥，请立即复制保存。关闭后只能看到前缀。</div>
          <div className="secret"><code>{secret.secret}</code> <Copy text={secret.secret} /></div>
          <h4>测试一下</h4>
          <pre>{`curl ${base}/v1/models -H "Authorization: Bearer ${secret.secret}"`}</pre>
          <p className="muted small">在 Open WebUI / LobeChat / Cherry Studio 等客户端中，选择 “OpenAI 兼容”，API 地址填 <code>{base}/v1</code>，密钥填上面这串。</p>
        </Modal>
      )}
    </div>
  )
}

function KeyEditor({ me, k, onClose, onSaved }: { me: Me; k: any; onClose: () => void; onSaved: (r?: any) => void }) {
  const isAdmin = me.role === 'admin'
  const isNew = !k.id
  const models = useLoad(() => get('/models').catch(() => ({ models: [] })), [])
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
    }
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
          <Field label="IP 白名单（每行一个 IP 或 CIDR）" hint="留空表示不限 IP。填写后，只有这些地址能用这个密钥。">
            <textarea rows={4} value={ips} onChange={e => setIps(e.target.value)} placeholder={'203.0.113.10\n192.168.1.0/24'} />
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
      <ErrorBox error={err} />
      <button className="primary" onClick={save} disabled={!name}>{isNew ? '创建' : '保存'}</button>
    </Modal>
  )
}
