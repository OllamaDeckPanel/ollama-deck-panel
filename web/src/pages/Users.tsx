import { useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import type { Me } from '../App'

export default function Users({ me }: { me: Me }) {
  const toast = useToast()
  const users = useLoad(() => get<any[]>('/users'), [])
  const [add, setAdd] = useState(false)
  const [u, setU] = useState(''); const [p, setP] = useState(''); const [role, setRole] = useState('user'); const [err, setErr] = useState('')
  const act = async (fn: () => Promise<any>, ok: string) => { try { await fn(); toast(ok); users.reload() } catch (e: any) { toast(e.message, 'err') } }
  return (
    <div>
      <div className="row between"><h1>用户</h1><button className="primary" onClick={() => setAdd(true)}>＋ 添加用户</button></div>
      <div className="card">
        <p className="muted small">管理员可以管理一切；普通用户只能登录面板查看模型、管理自己的 API 密钥、查看自己的用量。</p>
        <table>
          <thead><tr><th>用户名</th><th>角色</th><th>状态</th><th>创建</th><th>最近登录</th><th></th></tr></thead>
          <tbody>{(users.data || []).map(x => (
            <tr key={x.id}>
              <td><b>{x.username}</b>{x.id === me.id && <span className="muted small">（你）</span>}</td>
              <td>{x.role === 'admin' ? <Badge kind="info">管理员</Badge> : <Badge>用户</Badge>}</td>
              <td>{x.disabled ? <Badge kind="err">已禁用</Badge> : <Badge kind="ok">正常</Badge>}</td>
              <td className="small">{fmtTime(x.created_at)}</td><td className="small">{fmtTime(x.last_login_at)}</td>
              <td className="actions">
                {x.id !== me.id && <>
                  <button className="ghost small" onClick={() => act(() => put('/users/' + x.id, { role: x.role === 'admin' ? 'user' : 'admin' }), '已修改')}>{x.role === 'admin' ? '设为用户' : '设为管理员'}</button>
                  <button className="ghost small" onClick={() => act(() => put('/users/' + x.id, { disabled: !x.disabled }), '已修改')}>{x.disabled ? '启用' : '禁用'}</button>
                  <button className="ghost small" onClick={() => { const np = prompt(`为 ${x.username} 设置新密码（至少 8 位）`); if (np) act(() => put('/users/' + x.id, { password: np }), '密码已重置') }}>重置密码</button>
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
          <ErrorBox error={err} />
          <button className="primary" onClick={async () => { setErr(''); try { await post('/users', { username: u, password: p, role }); setAdd(false); setU(''); setP(''); users.reload() } catch (e: any) { setErr(e.message) } }}>创建</button>
        </Modal>
      )}
    </div>
  )
}
