import { useMemo, useState } from 'react'
import { get, post, put, del } from '../api'
import { t as tr } from '../i18n'
import { KINDS, KindIcons } from './ModelKind'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'

type Member = { device_id: number; model: string; weight: number; max_inflight: number; enabled: boolean }
type Route = { id: string; name: string; title: string; description: string; kinds: string[]; icon: string; strategy: string; real_names: string; enabled: boolean; members: Member[] }

const STRATEGY: [string, string, string][] = [
  ['fastest', '最快优先', '按测速结果和当前负载选最快的设备（没测过速的排在后面，可到「模型排行 → 自动测试」测速）'],
  ['weighted', '按权重分配', '按权重比例随机分配，例如 3:1 时约四分之三的请求给第一台；权重相同就是平均分配'],
  ['least_busy', '最空闲优先', '选正在处理的请求最少的设备；权重越大，能分到的请求越多'],
  ['priority', '按顺序主备', '总是用排在最前面的，它不可用或满载时才用下一个'],
]
const REAL: [string, string, string][] = [
  ['hide', '只显示自定义名', '用户的模型列表只显示自定义名；已经在用真实名调用的老程序不受影响'],
  ['block', '完全隐藏真实名', '真实名不显示、不能调用，返回结果里也换成自定义名。已经在用真实名的程序会报 404，需要改成自定义名'],
  ['show', '两种名字都显示', '自定义名和真实名都能看到、都能调用'],
]
const label = (l: [string, string, string][], v: string) => l.find(x => x[0] === v)?.[1] || v
const blank = (): Route => ({ id: '', name: '', title: '', description: '', kinds: [], icon: '', strategy: 'fastest', real_names: 'hide', enabled: true, members: [] })

export default function ModelRoutes() {
  const toast = useToast()
  const d = useLoad(() => get('/admin/model-routes'), [], 10000)
  const [edit, setEdit] = useState<Route | null>(null)
  if (!d.data) return <div><h1>模型调配</h1><ErrorBox error={d.error} /></div>
  const routes: { route: Route; targets: any[]; kinds: string[] }[] = d.data.routes
  const devices: any[] = d.data.devices
  const devName = (id: number) => id === 0 ? '所有设备' : devices.find(x => x.id === id)?.name || `已删除的设备 #${id}`
  const save = async (r: Route, msg: string) => { try { await put('/admin/model-routes/' + r.id, r); toast(msg); d.reload() } catch (e: any) { toast(e.message, 'err') } }
  return (
    <div>
      <div className="row between wrap"><h1>模型调配</h1><button className="primary" onClick={() => setEdit(blank())}>＋ 新建</button></div>
      <div className="card">
        <p className="small">给用户一个模型名，背后可以是本机和其他设备上的多个同类模型。用户只用一个 API 地址和这个名字，网关按你选的方式分配；某台设备连不上或出错时自动换下一台。只想给模型换个名字，选一个模型就可以。</p>
        <p className="muted small">没有加入调配的模型仍按原名显示。同名模型装在多台设备上时，本来就会自动分配，不需要在这里设置。API、网页对话、Telegram 和直连入口都会使用这里的设置（直连入口只用那台设备自己的模型）。</p>
      </div>
      {routes.length === 0 && <div className="card"><Empty>还没有调配。点「新建」，或从下面的建议开始。</Empty></div>}
      {routes.map(({ route: r, targets, kinds }) => (
        <div className="card" key={r.id}>
          <div className="row between wrap">
            <div>
              {r.icon ? r.icon + ' ' : ''}<KindIcons kinds={kinds} /><b>{r.title || r.name}</b> <code>{r.name}</code> <Copy text={r.name} />{' '}
              {!r.enabled ? <Badge>已停用</Badge> : targets.length ? <Badge kind="ok">{targets.length} 个可用</Badge> : <Badge kind="err">没有可用设备</Badge>}{' '}
              <Badge kind="info">{label(STRATEGY, r.strategy)}</Badge> <Badge>{label(REAL, r.real_names)}</Badge>
              {r.description && <div className="muted small">{r.description}</div>}
            </div>
            <div className="row gap-s">
              <button className="small" onClick={() => setEdit(r)}>编辑</button>
              <button className="ghost small" onClick={() => save({ ...r, enabled: !r.enabled }, r.enabled ? '已停用' : '已启用')}>{r.enabled ? '停用' : '启用'}</button>
              <button className="ghost small danger" onClick={async () => { if (!confirm(`删除调配 ${r.name}？用这个名字调用的程序会报 404。模型本身不会删除。`)) return; try { await del('/admin/model-routes/' + r.id); d.reload() } catch (e: any) { toast(e.message, 'err') } }}>删除</button>
            </div>
          </div>
          <div className="table-wrap"><table>
            <thead><tr><th>真实模型</th><th>设备</th><th>权重</th><th>并发上限</th><th>现在的状态</th></tr></thead>
            <tbody>{r.members.map((m, i) => {
              const ts = targets.filter(t => t.member === i)
              return <tr key={i}>
                <td><b>{m.model}</b></td><td>{devName(m.device_id)}</td><td>{m.weight}</td><td>{m.max_inflight || '不限'}</td>
                <td className="small">{!m.enabled ? <Badge>已停用</Badge> : ts.length === 0 ? <Badge kind="err">没有在线设备有这个模型</Badge> : ts.map(t => <div key={t.device_id}>
                  {t.device}：{t.cooling ? <Badge kind="warn">刚出错，暂时排在最后</Badge> : t.full ? <Badge kind="warn">已满</Badge> : <Badge kind="ok">正常</Badge>} 处理中 {t.inflight}{t.tps > 0 ? ` · ${t.tps.toFixed(1)} tok/s` : ' · 未测速'}
                </div>)}</td>
              </tr>
            })}</tbody>
          </table></div>
        </div>
      ))}
      {d.data.suggestions.length > 0 && <div className="card">
        <h3>可以合并的同类模型</h3>
        <p className="muted small">按模型系列和参数量自动找出、装在两台以上设备的模型。量化版本不同时，回答质量会有差别，请确认后再合并。</p>
        <div className="table-wrap"><table><tbody>{d.data.suggestions.map((s: any) => <tr key={s.name}>
          <td><b>{s.members.map((m: Member) => m.model).join('、')}</b></td>
          <td className="small">{s.devices} 台设备 · {s.same ? '文件完全相同' : s.members.length > 1 ? '版本不同' : '同名'}</td>
          <td><button className="small" onClick={() => setEdit({ ...blank(), name: s.name, members: s.members.map((m: Member) => ({ ...m })) })}>用它新建</button></td>
        </tr>)}</tbody></table></div>
      </div>}
      {edit && <Editor init={edit} devices={devices} detected={d.data.detected} onClose={ok => { setEdit(null); if (ok) { toast('已保存，立即生效'); d.reload() } }} />}
    </div>
  )
}

function Editor({ init, devices, detected, onClose }: { init: Route; devices: any[]; detected: Record<string, string[]>; onClose: (ok: boolean) => void }) {
  const [f, setF] = useState<Route>({ ...init, members: init.members.map(m => ({ ...m })) })
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const [add, setAdd] = useState('')
  const options = useMemo(() => {
    const by: Record<string, any[]> = {}
    for (const d of devices) for (const m of d.models || []) (by[m] ||= []).push(d)
    return Object.entries(by).sort((a, b) => a[0].localeCompare(b[0]))
  }, [devices])
  // same rule as the server: what every selected model can do
  const autoKinds = useMemo(() => {
    const l = f.members.filter(m => m.enabled).map(m => detected[m.model]).filter(Boolean)
    if (!l.length) return []
    const both = l.reduce((a, b) => a.filter(k => b.includes(k)))
    return both.length ? both : ['chat']
  }, [f.members, detected])
  const kinds = f.kinds?.length ? f.kinds : autoKinds
  const toggleKind = (k: string) => setF({ ...f, kinds: kinds.includes(k) ? kinds.filter(x => x !== k) : [...kinds, k] })
  const setM = (i: number, p: Partial<Member>) => setF({ ...f, members: f.members.map((m, j) => j === i ? { ...m, ...p } : m) })
  const move = (i: number, d: number) => { const l = [...f.members], j = i + d; if (j < 0 || j >= l.length) return; [l[i], l[j]] = [l[j], l[i]]; setF({ ...f, members: l }) }
  const addMember = (v: string) => {
    setAdd('')
    if (!v) return
    const i = v.indexOf('|'), device_id = Number(v.slice(0, i)), model = v.slice(i + 1)
    if (f.members.some(m => m.model === model && m.device_id === device_id)) return
    setF({ ...f, members: [...f.members, { device_id, model, weight: 1, max_inflight: 0, enabled: true }] })
  }
  const save = async () => {
    setErr(''); setBusy(true)
    const body = { ...f, members: f.members.map(m => ({ ...m, weight: Number(m.weight) || 1, max_inflight: Math.floor(Number(m.max_inflight)) || 0 })) }
    try { f.id ? await put('/admin/model-routes/' + f.id, body) : await post('/admin/model-routes', body); onClose(true) } catch (e: any) { setErr(e.message) }
    setBusy(false)
  }
  return (
    <Modal title={f.id ? '编辑调配' : '新建调配'} onClose={() => onClose(false)} wide>
      <div className="grid2">
        <Field label="调用名" hint="用户在 API 的 model 里填的名字，例如 chat-pro。改名后，用旧名字的程序会报 404"><input value={f.name} onChange={e => setF({ ...f, name: e.target.value })} placeholder="chat-pro" autoFocus /></Field>
        <Field label="显示名（可选）" hint="面板里显示给用户的名字，可以用中文和空格"><input value={f.title} onChange={e => setF({ ...f, title: e.target.value })} placeholder="专业对话模型" /></Field>
      </div>
      <Field label="说明（可选）" hint="显示给用户，例如擅长什么"><input value={f.description} onChange={e => setF({ ...f, description: e.target.value })} /></Field>
      <div className="field">
        <span className="field-label">用途 {f.kinds?.length ? <button className="ghost small" onClick={() => setF({ ...f, kinds: [] })}>恢复自动识别</button> : <Badge kind="info">自动识别</Badge>}</span>
        <div className="row gap-s wrap">{KINDS.map(([k, ic]) => <button key={k} aria-pressed={kinds.includes(k)} className={'small' + (kinds.includes(k) ? ' primary' : '')} onClick={() => toggleKind(k)}>{ic} {tr('kind.' + k)}</button>)}</div>
        <span className="hint">先选模型会自动识别，点一下可以改。用途只决定显示的符号和对话页的筛选，不会让模型多出它没有的能力。</span>
      </div>
      <Field label="自定义符号（可选）" hint="显示在模型名前面，可以填一个表情或一两个字；留空就用用途的符号"><input style={{ width: 120 }} maxLength={16} value={f.icon || ''} onChange={e => setF({ ...f, icon: e.target.value })} placeholder="🚀" /></Field>
      <Field label="由哪些模型来回答">
        <select value={add} onChange={e => addMember(e.target.value)}>
          <option value="">＋ 添加模型…</option>
          {options.map(([m, ds]) => <optgroup key={m} label={m}>
            <option value={'0|' + m}>{m} · 所有有它的设备（现在 {ds.length} 台）</option>
            {ds.map(d => <option key={d.id} value={d.id + '|' + m}>{m} · 只用 {d.name}</option>)}
          </optgroup>)}
        </select>
      </Field>
      {f.members.length > 0 && <div className="table-wrap"><table>
        <thead><tr><th>顺序</th><th>模型</th><th>设备</th><th>权重</th><th>并发上限</th><th>启用</th><th></th></tr></thead>
        <tbody>{f.members.map((m, i) => <tr key={m.device_id + '|' + m.model}>
          <td className="nowrap">{i + 1} <button className="ghost small" aria-label="上移" onClick={() => move(i, -1)}>↑</button><button className="ghost small" aria-label="下移" onClick={() => move(i, 1)}>↓</button></td>
          <td><b>{m.model}</b></td>
          <td className="small">{m.device_id === 0 ? '所有设备' : devices.find(d => d.id === m.device_id)?.name || `已删除的设备 #${m.device_id}`}</td>
          <td><input type="number" min={0.01} step="any" style={{ width: 80 }} value={m.weight} onChange={e => setM(i, { weight: e.target.value as any })} /></td>
          <td><input type="number" min={0} style={{ width: 80 }} value={m.max_inflight || ''} placeholder="不限" onChange={e => setM(i, { max_inflight: e.target.value as any })} /></td>
          <td><input type="checkbox" checked={m.enabled} onChange={e => setM(i, { enabled: e.target.checked })} /></td>
          <td><button className="ghost small danger" onClick={() => setF({ ...f, members: f.members.filter((_, j) => j !== i) })}>移除</button></td>
        </tr>)}</tbody>
      </table></div>}
      <p className="muted small">并发上限按设备正在处理的全部请求计算。到了上限的设备排到最后，全部满载时请求仍会发出去，不会被拒绝。</p>
      <div className="grid2">
        <Field label="调配方式" hint={STRATEGY.find(s => s[0] === f.strategy)?.[2]}>
          <select value={f.strategy} onChange={e => setF({ ...f, strategy: e.target.value })}>{STRATEGY.map(s => <option key={s[0]} value={s[0]}>{s[1]}</option>)}</select>
        </Field>
        <Field label="真实模型名" hint={REAL.find(s => s[0] === f.real_names)?.[2]}>
          <select value={f.real_names} onChange={e => setF({ ...f, real_names: e.target.value })}>{REAL.map(s => <option key={s[0]} value={s[0]}>{s[1]}</option>)}</select>
        </Field>
      </div>
      <p className="muted small">管理员始终能看到真实名。有些许可证要求向用户标明原模型（例如 Llama 要求显示 “Built with Llama”），改名后请写在说明里。用户自己选过设备组时，先按用户的设备组顺序，再按这里的方式。</p>
      <ErrorBox error={err} />
      <button className="primary" disabled={busy || !f.name.trim() || !f.members.length} onClick={save}>保存</button>
    </Modal>
  )
}
