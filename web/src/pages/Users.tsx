import { useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import type { Me } from '../App'
import { AccessModal, useAccess } from './ModelAccess'

export default function Users({ me }: { me: Me }) {
  const toast = useToast()
  const users = useLoad(() => get<any[]>('/users'), [])
  const [add, setAdd] = useState(false)
  const [u, setU] = useState(''); const [p, setP] = useState(''); const [role, setRole] = useState('user'); const [err, setErr] = useState('')
  const [sysPrompt, setSysPrompt] = useState(''); const [sel, setSel] = useState<string[]>([])
  const access = useAccess()
  const [why, setWhy] = useState<any>(null)
  const [editing, setEditing] = useState<any>(null)
  const act = async (fn: () => Promise<any>, ok: string) => { try { await fn(); toast(ok); users.reload(); access.reload() } catch (e: any) { toast(e.message, 'err') } }
  return (
    <div>
      <div className="row between"><h1>用户</h1><button className="primary" onClick={() => setAdd(true)}>＋ 添加用户</button></div>
      <div className="card">
        <p className="muted small">管理员可以管理一切；普通用户登录后可以在「试一试」里直接和模型对话、管理自己的 API 密钥、查看自己的用量。可以为每个用户限定可用模型，并设置预设提示词（自动附加到这个用户的面板对话和他所有 API 密钥的调用里）。</p>
        <table>
          <thead><tr><th>用户名</th><th>角色</th><th>状态</th><th>可用模型</th><th>预设提示词</th><th>最近登录</th><th></th></tr></thead>
          <tbody>{(users.data || []).map(x => (
            <tr key={x.id}>
              <td><b>{x.username}</b>{x.id === me.id && <span className="muted small">（你）</span>}</td>
              <td>{x.role === 'admin' ? <Badge kind="info">管理员</Badge> : <Badge>用户</Badge>}</td>
              <td>{x.disabled ? <Badge kind="err">已禁用</Badge> : <Badge kind="ok">正常</Badge>} {x.totp_enabled ? <Badge kind="info">已绑验证器</Badge> : <Badge kind="muted">未绑验证器</Badge>}</td>
              <td className="small">{x.allowed_models?.length ? x.allowed_models.join(', ') : <span className="muted">全部</span>}{(() => {
                const a = access.of(x.id)
                return a && (a.visible === 0 || (a.hidden.length > 0 && !x.allowed_models?.length)) && <div>
                  <Badge kind={a.visible ? 'warn' : 'err'}>实际可用 {a.visible} 个</Badge> <button className="ghost small" onClick={() => setWhy(x)}>查看原因</button></div>
              })()}</td>
              <td className="small" style={{ maxWidth: 240 }}>{x.system_prompt ? <span title={x.system_prompt}>{x.system_prompt.length > 40 ? x.system_prompt.slice(0, 40) + '…' : x.system_prompt}</span> : <span className="muted">无</span>}</td>
              <td className="small">{fmtTime(x.last_login_at)}</td>
              <td className="actions">
                <button className="ghost small" onClick={() => setEditing(x)}>模型与提示词</button>
                {x.id !== me.id && <>
                  <button className="ghost small" onClick={() => act(() => put('/users/' + x.id, { role: x.role === 'admin' ? 'user' : 'admin' }), '已修改')}>{x.role === 'admin' ? '设为用户' : '设为管理员'}</button>
                  <button className="ghost small" onClick={() => act(() => put('/users/' + x.id, { disabled: !x.disabled }), '已修改')}>{x.disabled ? '启用' : '禁用'}</button>
                  <button className="ghost small" onClick={() => { const np = prompt(`为 ${x.username} 设置新密码（至少 8 位）`); if (np) act(() => put('/users/' + x.id, { password: np }), '密码已重置') }}>重置密码</button>
                  {x.totp_enabled && <button className="ghost small" onClick={() => confirm(`解除 ${x.username} 的谷歌验证器绑定？（手机丢失时用）对方下次管理密钥时需要重新绑定。`) && act(() => put('/users/' + x.id, { reset_totp: true }), '已解除绑定')}>重置验证器</button>}
                  <button className="ghost small danger" onClick={() => confirm(`删除用户 ${x.username}？其所有 API 密钥也会被删除。`) && act(() => del('/users/' + x.id), '已删除')}>删除</button>
                </>}
              </td>
            </tr>
          ))}</tbody>
        </table>
      </div>
      {add && (
        <Modal title="添加用户" onClose={() => setAdd(false)}>
          <Field label="用户名"><input value={u} onChange={e => setU(e.target.value)} /></Field>
          <Field label="初始密码（至少 8 位）"><input type="password" value={p} onChange={e => setP(e.target.value)} /></Field>
          <Field label="角色"><select value={role} onChange={e => setRole(e.target.value)}><option value="user">普通用户</option><option value="admin">管理员</option></select></Field>
          <ModelPrompt sel={sel} setSel={setSel} prompt={sysPrompt} setPrompt={setSysPrompt} />
          <ErrorBox error={err} />
          <button className="primary" onClick={async () => { setErr(''); try { await post('/users', { username: u, password: p, role, system_prompt: sysPrompt, allowed_models: sel }); setAdd(false); setU(''); setP(''); setSysPrompt(''); setSel([]); users.reload(); access.reload() } catch (e: any) { setErr(e.message) } }}>创建</button>
        </Modal>
      )}
      {editing && <EditUser u={editing} onClose={() => setEditing(null)} onSaved={() => { setEditing(null); users.reload(); access.reload(); toast('已保存') }} />}
      {why && access.of(why.id) && <AccessModal name={why.username} access={access.of(why.id)!} installed={access.installed} onClose={() => setWhy(null)} />}
    </div>
  )
}

function ModelPrompt({ sel, setSel, prompt, setPrompt }: { sel: string[]; setSel: (v: string[]) => void; prompt: string; setPrompt: (v: string) => void }) {
  const models = useLoad(() => get('/models/all').catch(() => ({ models: [] })), [])
  const [all, setAll] = useState(sel.length === 0)
  const names: string[] = (models.data?.models || []).map((m: any) => m.name)
  for (const s of sel) if (!names.includes(s)) names.push(s)
  return (
    <>
      <Field label="可用模型" hint="限制这个用户在「试一试」和他所有 API 密钥里能用的模型">
        <label><input type="checkbox" checked={all} onChange={e => { setAll(e.target.checked); if (e.target.checked) setSel([]) }} /> 全部模型</label>
        {!all && <div className="checks scroll">
          {names.map(n => <label key={n}><input type="checkbox" checked={sel.includes(n)} onChange={() => setSel(sel.includes(n) ? sel.filter(x => x !== n) : [...sel, n])} /> {n}</label>)}
          {names.length === 0 && <span className="muted small">还没有模型</span>}
        </div>}
      </Field>
      <Field label="预设提示词（可选）" hint="这个用户的每次模型调用（面板对话 + 他的所有 API 密钥）都会自动把这段内容附加到系统提示词后面。单个密钥还可以再加自己的附加提示词。">
        <textarea rows={4} value={prompt} onChange={e => setPrompt(e.target.value)} placeholder="例如：请始终用简体中文回答；回答要简洁，必要时用列表。" />
      </Field>
    </>
  )
}

function EditUser({ u, onClose, onSaved }: { u: any; onClose: () => void; onSaved: () => void }) {
  const [sel, setSel] = useState<string[]>(u.allowed_models || [])
  const [prompt, setPrompt] = useState(u.system_prompt || '')
  const [err, setErr] = useState('')
  return (
    <Modal title={`${u.username}：模型与预设提示词`} onClose={onClose} wide>
      <ModelPrompt sel={sel} setSel={setSel} prompt={prompt} setPrompt={setPrompt} />
      <ErrorBox error={err} />
      <button className="primary" onClick={async () => { setErr(''); try { await put('/users/' + u.id, { system_prompt: prompt, allowed_models: sel }); onSaved() } catch (e: any) { setErr(e.message) } }}>保存</button>
    </Modal>
  )
}
