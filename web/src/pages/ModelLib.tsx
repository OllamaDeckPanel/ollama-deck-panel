import { useState } from 'react'
import { ApiError, api, get, post, put, del, fmtTime, getCurrentDevice } from '../api'
import { Badge, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'

export const MARK_REASONS = ['内存不足', '太慢', '经常崩溃', '输出质量差', '不兼容 / 报错', '不需要', '其它']

// POST that asks before installing a model marked unsuitable for the device, then retries with force
export async function postForce<T = any>(path: string, body: any): Promise<T | null> {
  try { return await post<T>(path, body) } catch (e: any) {
    if (e instanceof ApiError && e.status === 409 && e.data?.need_force) {
      if (!confirm(e.message)) return null
      return await api<T>('POST', path + (path.includes('?') ? '&' : '?') + 'force=1', body)
    }
    throw e
  }
}

export function useMarks(dev?: number) {
  const d = dev ?? getCurrentDevice()
  return useLoad(() => get<any[]>('/models/marks' + (d ? '?device=' + d : '')), [d])
}

export function markOf(marks: any[] | null, model: string) {
  const n = model.includes(':') ? model.toLowerCase() : model.toLowerCase() + ':latest'
  return (marks || []).find(m => m.model === n)
}

export function MarkBadge({ mark }: { mark: any }) {
  if (!mark) return null
  return <span title={(mark.note || '') + (mark.auto ? '（自动测试标记）' : '')}><Badge kind="err">不适合：{mark.reason}</Badge></span>
}

export function MarkModal({ model, device, mark, onClose }: { model: string; device: number; mark?: any; onClose: (changed: boolean) => void }) {
  const toast = useToast()
  const [reason, setReason] = useState(mark?.reason || MARK_REASONS[0])
  const [note, setNote] = useState(mark?.note || '')
  return (
    <Modal title={'标记不适合这台设备：' + model} onClose={() => onClose(false)}>
      <p className="muted small">标记会一直保留（删除模型后也在）。以后在这台设备上拉取它会先提醒你，自动测试也会跳过它。</p>
      <Field label="原因"><select value={reason} onChange={e => setReason(e.target.value)}>{MARK_REASONS.map(r => <option key={r}>{r}</option>)}</select></Field>
      <Field label="备注"><textarea rows={3} value={note} onChange={e => setNote(e.target.value)} placeholder="例如：16G 内存加载后 OOM；回答中文很差；速度只有 0.8 tok/s" /></Field>
      <div className="row gap-s">
        <button className="primary" onClick={async () => { try { await post('/models/marks', { device, model, reason, note }); toast('已标记'); onClose(true) } catch (e: any) { toast(e.message, 'err') } }}>保存</button>
        {mark && <button className="ghost danger" onClick={async () => { await del('/models/marks/' + mark.id); toast('已取消标记'); onClose(true) }}>取消标记</button>}
      </div>
    </Modal>
  )
}

export function LibraryTab() {
  const toast = useToast()
  const lib = useLoad(() => get('/library'), [])
  const devs = useLoad(() => get('/devices'), [])
  const [sel, setSel] = useState<Set<string>>(new Set())
  const [devSel, setDevSel] = useState<Set<number>>(new Set([getCurrentDevice()]))
  const [edit, setEdit] = useState<any>(null)
  const [results, setResults] = useState<any[] | null>(null)
  const [markDev, setMarkDev] = useState(0)
  if (!lib.data || !devs.data) return <ErrorBox error={lib.error || devs.error} />
  const models: any[] = lib.data.models
  const marks: any[] = lib.data.marks
  const devices: any[] = devs.data.devices
  const has = (d: any, m: string) => (d.status?.models || []).some((x: string) => x === m || x === m + ':latest')
  const install = async (force = false) => {
    try {
      const r = await post('/library/install', { models: [...sel], devices: [...devSel], force })
      setResults(r.results)
      const marked = r.results.filter((x: any) => x.status === 'marked')
      if (marked.length && !force && confirm(`${marked.length} 项在对应设备上被标记为不适合，已跳过：\n${marked.map((x: any) => `${x.device} / ${x.model}：${x.detail}`).join('\n')}\n\n仍然安装这些吗？`)) {
        const r2 = await post('/library/install', { models: [...new Set(marked.map((x: any) => x.model))], devices: [...devSel], force: true })
        setResults([...r.results.filter((x: any) => x.status !== 'marked'), ...r2.results.filter((x: any) => x.status === 'started')])
      }
      toast('已提交，进度见上方后台任务')
    } catch (e: any) { toast(e.message, 'err') }
  }
  const shownMarks = markDev ? marks.filter(m => m.device_id === markDev) : marks
  return (
    <>
      <div className="card">
        <div className="row between wrap"><h3>常用模型库（{models.length}）</h3><button className="primary small" onClick={() => setEdit({ name: '', note: '', tags: '' })}>＋ 添加</button></div>
        <p className="muted small">把常用的模型名保存在这里，以后可以一次装到一台或多台设备上（已安装的会跳过，被标记“不适合”的会先提醒）。在「已安装」列表里点 ☆ 也能加入。</p>
        {models.length === 0 ? <Empty>还没有常用模型</Empty> : (
          <div className="table-wrap"><table>
            <thead><tr><th style={{ width: 24 }}><input type="checkbox" checked={sel.size === models.length} onChange={e => setSel(e.target.checked ? new Set(models.map(m => m.name)) : new Set())} /></th><th>模型</th><th>备注 / 标签</th>{devices.map(d => <th key={d.id} className="small">{d.name}</th>)}<th></th></tr></thead>
            <tbody>{models.map(m => (
              <tr key={m.id}>
                <td><input type="checkbox" checked={sel.has(m.name)} onChange={e => { const s = new Set(sel); e.target.checked ? s.add(m.name) : s.delete(m.name); setSel(s) }} /></td>
                <td><b>{m.name}</b></td>
                <td className="small">{m.note}{m.tags && <div className="muted">{m.tags}</div>}</td>
                {devices.map(d => {
                  const mk = marks.find(x => x.device_id === d.id && (x.model === m.name || x.model === m.name + ':latest'))
                  return <td key={d.id} className="small">{has(d, m.name) ? <Badge kind="ok">已装</Badge> : mk ? <MarkBadge mark={mk} /> : <span className="muted">—</span>}</td>
                })}
                <td className="nowrap"><button className="ghost small" onClick={() => setEdit(m)}>编辑</button><button className="ghost small danger" onClick={async () => { if (confirm('从常用库移除 ' + m.name + '？（不会删除设备上的模型）')) { await del('/library/' + m.id); lib.reload() } }}>移除</button></td>
              </tr>
            ))}</tbody>
          </table></div>
        )}
        <div className="row gap-s wrap" style={{ marginTop: 10 }}>
          <span className="small">安装到：</span>
          {devices.map(d => <label key={d.id} className="small"><input type="checkbox" checked={devSel.has(d.id)} onChange={e => { const s = new Set(devSel); e.target.checked ? s.add(d.id) : s.delete(d.id); setDevSel(s) }} /> {d.name}{d.status?.online ? '' : '（离线）'}</label>)}
          <button className="primary" disabled={!sel.size || !devSel.size} onClick={() => install()}>安装选中的 {sel.size} 个模型</button>
        </div>
        {results && <ul className="small">{results.map((r, i) => <li key={i}>{r.device} / {r.model}：{({ started: '开始拉取', installed: '已安装，跳过', marked: '已跳过', offline: '设备离线', error: '失败' } as any)[r.status]}{r.detail && r.status !== 'started' && r.status !== 'installed' ? ' · ' + r.detail : ''}</li>)}</ul>}
      </div>
      <div className="card">
        <div className="row between wrap"><h3>不适合的模型记录（{marks.length}）</h3>
          <select style={{ width: 'auto' }} value={markDev} onChange={e => setMarkDev(Number(e.target.value))}><option value={0}>全部设备</option>{devices.map(d => <option key={d.id} value={d.id}>{d.name}</option>)}</select>
        </div>
        <p className="muted small">手动标记的，以及自动测试中所有题目都因内存不足 / 崩溃 / 不兼容 / 超时失败而自动标记的。删除模型后记录仍保留，避免以后重复安装测试。</p>
        {shownMarks.length === 0 ? <Empty>没有记录</Empty> : (
          <div className="table-wrap"><table>
            <thead><tr><th>设备</th><th>模型</th><th>原因</th><th>备注</th><th>标记人</th><th>时间</th><th></th></tr></thead>
            <tbody>{shownMarks.map(m => (
              <tr key={m.id}><td className="small">{m.device}</td><td><b>{m.model}</b></td><td><Badge kind="err">{m.reason}</Badge></td><td className="small">{m.note}</td>
                <td className="small">{m.created_by}{m.auto ? '（自动）' : ''}</td><td className="small nowrap">{fmtTime(m.created_at)}</td>
                <td><button className="ghost small" onClick={() => setEdit({ mark: m })}>编辑</button><button className="ghost small danger" onClick={async () => { await del('/models/marks/' + m.id); lib.reload() }}>取消标记</button></td></tr>
            ))}</tbody>
          </table></div>
        )}
      </div>
      {edit && !edit.mark && <LibEdit item={edit} onClose={ch => { setEdit(null); if (ch) lib.reload() }} />}
      {edit?.mark && <MarkModal model={edit.mark.model} device={edit.mark.device_id} mark={edit.mark} onClose={ch => { setEdit(null); if (ch) lib.reload() }} />}
    </>
  )
}

export function LibEdit({ item, onClose }: { item: any; onClose: (changed: boolean) => void }) {
  const toast = useToast()
  const [v, setV] = useState(item)
  return (
    <Modal title={item.id ? '编辑常用模型' : '添加常用模型'} onClose={() => onClose(false)}>
      <Field label="模型名" hint="例如 qwen3:4b、hf.co/用户/仓库:Q4_K_M，也可以粘贴 ollama pull 命令或 ollama.com 网址"><input value={v.name} onChange={e => setV({ ...v, name: e.target.value })} /></Field>
      <Field label="备注"><input value={v.note} onChange={e => setV({ ...v, note: e.target.value })} placeholder="例如：CPU 机器通用对话首选" /></Field>
      <Field label="标签（可选）"><input value={v.tags} onChange={e => setV({ ...v, tags: e.target.value })} placeholder="对话, 编程, 向量…" /></Field>
      <button className="primary" disabled={!v.name.trim()} onClick={async () => {
        try { item.id ? await put('/library/' + item.id, v) : await post('/library', v); toast('已保存'); onClose(true) } catch (e: any) { toast(e.message, 'err') }
      }}>保存</button>
    </Modal>
  )
}
