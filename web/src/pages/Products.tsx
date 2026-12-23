import { useState } from 'react'
import { get, post, put, del } from '../api'
import { Badge, Empty, ErrorBox, Field, Modal, Progress, useLoad, useToast } from '../ui'
import { fmtTok } from './Home'
import { amount, curName, money, step } from '../money'
import { AccessModal, useAccess } from './ModelAccess'

const fmtDate = (ts: number) => ts ? new Date(ts * 1000).toLocaleDateString('zh-CN') : '长期'

export default function Products() {
  const toast = useToast()
  const pr = useLoad(() => get('/products'), [])
  const plans = useLoad(() => get<any[]>('/plans'), [])
  const users = useLoad(() => get<any[]>('/users'), [])
  const access = useAccess()
  const [why, setWhy] = useState<any>(null)
  const [edit, setEdit] = useState<any>(null)
  const [grant, setGrant] = useState<any>(null)
  const [adj, setAdj] = useState<any>(null)
  const [showEnded, setShowEnded] = useState(false)
  if (!pr.data) return <div><h1>商品套餐</h1><ErrorBox error={pr.error} /></div>
  const products: any[] = pr.data.products
  const base: string = pr.data.base
  const list = (plans.data || []).filter(p => showEnded || p.status === 'active')
  return (
    <div>
      <div className="row between"><h1>商品套餐</h1><div className="row gap-s">
        <button onClick={() => setGrant({})} disabled={!products.length}>给用户开通</button>
        <button className="primary" onClick={() => setEdit({ enabled: true, valid_days: 30, token_quota: 0, monthly_quota: 0, price: 0, currency: base, sort: 0 })}>＋ 新建商品</button></div></div>
      <div className="card">
        {products.length === 0 ? <Empty>还没有商品。新建一个，例如“基础版：每月 100 万 tokens，30 天，{money(base === 'JPY' ? 1500 : 9.9, base, 'zh-CN')}”。</Empty> : (
          <table><thead><tr><th>名称</th><th>总额度</th><th>每月额度</th><th>有效期</th><th>价格</th><th>状态</th><th></th></tr></thead><tbody>
            {products.map(p => <tr key={p.id}>
              <td><b>{p.name}</b>{p.description && <div className="small muted">{p.description}</div>}</td>
              <td>{p.token_quota ? fmtTok(p.token_quota) : '不限'}</td><td>{p.monthly_quota ? fmtTok(p.monthly_quota) : '不限'}</td>
              <td>{p.valid_days ? p.valid_days + ' 天' : '长期'}</td><td><b>{amount(p.price, p.currency)}</b></td>
              <td>{p.enabled ? <Badge kind="ok">上架</Badge> : <Badge kind="muted">下架</Badge>}</td>
              <td className="row gap-s"><button className="small" onClick={() => setGrant({ product_id: p.id })}>开通</button>
                <button className="small ghost" onClick={() => setEdit(p)}>编辑</button>
                <button className="small ghost danger" onClick={async () => { if (confirm(`删除商品 ${p.name}？已开通的用户不受影响。`)) { await del('/products/' + p.id); pr.reload() } }}>删除</button></td>
            </tr>)}
          </tbody></table>)}
        <label className="small"><input type="checkbox" checked={pr.data.enforce} onChange={async e => { await post('/products/enforce', { enforce: e.target.checked }); pr.reload(); toast('已保存') }} /> 没有开通套餐的普通用户禁止调用模型（关闭时不限制；管理员始终不受限）</label>
        <p className="muted small">商品只决定 Token 额度和有效期，不决定能用哪些模型。可用模型在「用户」页设置，也受「商用设置」里的可商用模型名单限制。</p>
      </div>
      <div className="card">
        <div className="row between"><h3>用户套餐</h3><label className="small"><input type="checkbox" checked={showEnded} onChange={e => setShowEnded(e.target.checked)} /> 显示已结束</label></div>
        {list.length === 0 ? <Empty>还没有用户开通套餐</Empty> : (
          <div className="table-wrap"><table><thead><tr><th>用户</th><th>套餐</th><th>总额度</th><th>本月</th><th>到期</th><th>金额</th><th></th></tr></thead><tbody>
            {list.map(p => <tr key={p.id}>
              <td>{p.username}</td>
              <td>{p.product_name} {p.status !== 'active' ? <Badge kind="muted">已结束</Badge> : p.expired ? <Badge kind="err">已到期</Badge> : p.exhausted ? <Badge kind="err">额度用完</Badge> : p.month_limited ? <Badge kind="warn">本月用完</Badge> : <Badge kind="ok">有效</Badge>}
                {p.status === 'active' && access.of(p.user_id)?.visible === 0 && <div className="small err-text">看不到任何模型 <button className="ghost small" onClick={() => setWhy(p)}>查看原因</button></div>}
                {p.note && <div className="small muted">{p.note}</div>}</td>
              <td style={{ minWidth: 150 }}>{p.token_quota ? <><div className="small">{fmtTok(p.used)} / {fmtTok(p.token_quota)}</div><Progress value={Math.min(100, p.used / p.token_quota * 100)} /></> : <span className="small">{fmtTok(p.used)} / 不限</span>}</td>
              <td className="small">{fmtTok(p.used_month)}{p.monthly_quota ? ' / ' + fmtTok(p.monthly_quota) : ''}</td>
              <td className="small">{fmtDate(p.expires_at)}{p.status === 'active' && p.expires_at > 0 && !p.expired && <div className="muted">剩 {p.days_left} 天</div>}</td>
              <td>{amount(p.price, p.currency)}</td>
              <td>{p.status === 'active' && <div className="row gap-s">
                <button className="small" onClick={() => setGrant({ user_id: p.user_id, product_id: p.product_id, mode: 'renew' })}>续费</button>
                <button className="small ghost" onClick={() => setAdj(p)}>调整</button></div>}</td>
            </tr>)}
          </tbody></table></div>)}
      </div>
      {edit && <ProductEditor p={edit} onClose={ok => { setEdit(null); if (ok) pr.reload() }} />}
      {grant && <Grant init={grant} products={products} users={users.data || []} onClose={ok => { setGrant(null); if (ok) { plans.reload(); access.reload() } }} />}
      {why && access.of(why.user_id) && <AccessModal name={why.username} access={access.of(why.user_id)!} installed={access.installed} onClose={() => setWhy(null)} />}
      {adj && <Adjust p={adj} onClose={ok => { setAdj(null); if (ok) plans.reload() }} />}
    </div>
  )
}

// quotas are entered in millions of tokens (M) for readability
const toM = (n: number) => n ? String(n / 1e6) : ''
const fromM = (s: string) => Math.round((parseFloat(s) || 0) * 1e6)

function ProductEditor({ p, onClose }: { p: any; onClose: (ok: boolean) => void }) {
  const [f, setF] = useState({ ...p, tq: toM(p.token_quota), mq: toM(p.monthly_quota) })
  const [err, setErr] = useState('')
  const save = async () => {
    const body = { ...f, token_quota: fromM(f.tq), monthly_quota: fromM(f.mq), price: parseFloat(f.price) || 0, valid_days: parseInt(f.valid_days) || 0, sort: parseInt(f.sort) || 0 }
    try { p.id ? await put('/products/' + p.id, body) : await post('/products', body); onClose(true) } catch (e: any) { setErr(e.message) }
  }
  return (
    <Modal title={p.id ? '编辑商品' : '新建商品'} onClose={() => onClose(false)}>
      <Field label="名称"><input value={f.name || ''} onChange={e => setF({ ...f, name: e.target.value })} placeholder="基础版" /></Field>
      <Field label="说明（可选）"><input value={f.description || ''} onChange={e => setF({ ...f, description: e.target.value })} /></Field>
      <div className="grid2">
        <Field label="总 Token 额度（百万）" hint="留空或 0 = 不限；例如 10 = 1000 万 tokens"><input value={f.tq} onChange={e => setF({ ...f, tq: e.target.value })} placeholder="不限" /></Field>
        <Field label="每月 Token 额度（百万）" hint="每月 1 日重置；留空 = 不限"><input value={f.mq} onChange={e => setF({ ...f, mq: e.target.value })} placeholder="不限" /></Field>
        <Field label="有效期（天）" hint="0 = 长期有效"><input type="number" value={f.valid_days} onChange={e => setF({ ...f, valid_days: e.target.value })} /></Field>
        <Field label={`价格（${curName(p.currency)}）`} hint={<>用基础货币定价，客户付款时自动换算。<a href="#/commercial?tab=currency">货币与汇率</a></>}><input type="number" min={0} step={step(p.currency)} value={f.price} onChange={e => setF({ ...f, price: e.target.value })} /></Field>
        <Field label="排序"><input type="number" value={f.sort} onChange={e => setF({ ...f, sort: e.target.value })} /></Field>
      </div>
      <label className="small"><input type="checkbox" checked={f.enabled} onChange={e => setF({ ...f, enabled: e.target.checked })} /> 上架</label>
      {err && <div className="alert err">{err}</div>}
      <div><button className="primary" onClick={save}>保存</button></div>
    </Modal>
  )
}

function Grant({ init, products, users, onClose }: { init: any; products: any[]; users: any[]; onClose: (ok: boolean) => void }) {
  const [f, setF] = useState({ user_id: init.user_id || 0, product_id: init.product_id || products[0]?.id, mode: init.mode || 'replace', note: '' })
  const [err, setErr] = useState('')
  const prod = products.find(p => p.id === +f.product_id)
  return (
    <Modal title="给用户开通套餐" onClose={() => onClose(false)}>
      <Field label="用户"><select value={f.user_id} onChange={e => setF({ ...f, user_id: +e.target.value })}><option value={0}>选择用户</option>
        {users.filter(u => u.role !== 'admin').map(u => <option key={u.id} value={u.id}>{u.username}</option>)}</select></Field>
      <Field label="商品"><select value={f.product_id} onChange={e => setF({ ...f, product_id: +e.target.value })}>
        {products.map(p => <option key={p.id} value={p.id}>{p.name} · {amount(p.price, p.currency)}</option>)}</select></Field>
      {prod && <p className="small muted">总额度 {prod.token_quota ? fmtTok(prod.token_quota) : '不限'} · 每月 {prod.monthly_quota ? fmtTok(prod.monthly_quota) : '不限'} · {prod.valid_days ? prod.valid_days + ' 天' : '长期'}</p>}
      <Field label="方式">
        <div className="seg">
          <button className={f.mode === 'replace' ? 'active' : ''} onClick={() => setF({ ...f, mode: 'replace' })}>新开通（结束当前套餐，用量重新计算）</button>
          <button className={f.mode === 'renew' ? 'active' : ''} onClick={() => setF({ ...f, mode: 'renew' })}>续费（在当前套餐上加天数和额度）</button>
        </div>
      </Field>
      <Field label="备注（可选）" hint="例如收款方式、订单号"><input value={f.note} onChange={e => setF({ ...f, note: e.target.value })} /></Field>
      {err && <div className="alert err">{err}</div>}
      <button className="primary" disabled={!f.user_id} onClick={async () => { try { await post('/plans', f); onClose(true) } catch (e: any) { setErr(e.message) } }}>确认</button>
    </Modal>
  )
}

function Adjust({ p, onClose }: { p: any; onClose: (ok: boolean) => void }) {
  const d0 = p.expires_at ? new Date(p.expires_at * 1000).toISOString().slice(0, 10) : ''
  const [exp, setExp] = useState(d0)
  const [tq, setTq] = useState(toM(p.token_quota))
  const [mq, setMq] = useState(toM(p.monthly_quota))
  const [note, setNote] = useState(p.note)
  const [err, setErr] = useState('')
  const save = async (end = false) => {
    try {
      await put('/plans/' + p.id, { expires_at: exp ? Math.floor(new Date(exp + 'T23:59:59').getTime() / 1000) : 0, token_quota: fromM(tq), monthly_quota: fromM(mq), note, end })
      onClose(true)
    } catch (e: any) { setErr(e.message) }
  }
  return (
    <Modal title={'调整套餐 · ' + p.username} onClose={() => onClose(false)}>
      <div className="grid2">
        <Field label="到期日" hint="留空 = 长期"><input type="date" value={exp} onChange={e => setExp(e.target.value)} /></Field>
        <Field label="总额度（百万 tokens）"><input value={tq} onChange={e => setTq(e.target.value)} placeholder="不限" /></Field>
        <Field label="每月额度（百万 tokens）"><input value={mq} onChange={e => setMq(e.target.value)} placeholder="不限" /></Field>
        <Field label="备注"><input value={note} onChange={e => setNote(e.target.value)} /></Field>
      </div>
      {err && <div className="alert err">{err}</div>}
      <div className="row gap-s"><button className="primary" onClick={() => save()}>保存</button>
        <button className="ghost danger" onClick={() => { if (confirm('结束这个套餐？用户将按“未开通”处理。')) save(true) }}>结束套餐</button></div>
    </Modal>
  )
}
