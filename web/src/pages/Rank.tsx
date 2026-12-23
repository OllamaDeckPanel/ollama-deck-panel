import { useEffect, useState } from 'react'
import { get, put, post, del, fmtBytes, fmtTime } from '../api'
import { Badge, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import { useHashTab } from '../SettingsSearch'
import type { Me } from '../App'
import { KindIcons } from './ModelKind'
import { Tasks } from './Models'
import { canChat } from './Playground'
import { t, has, useLang } from '../i18n'


export default function Rank({ me }: { me: Me }) {
  useLang()
  const isAdmin = me.role === 'admin'
  const [tab, setTab] = useHashTab(['rank', 'bench'])
  return (
    <div>
      <h1>{t('rank.title')}</h1>
      {isAdmin && <div className="tabs">
        {([['rank', t('rank.tab_rank')], ['bench', t('rank.tab_bench')]] as const).map(([id, l]) => <button key={id} className={tab === id ? 'active' : ''} onClick={() => setTab(id)}>{l}</button>)}
      </div>}
      {tab === 'rank' ? <Ranking isAdmin={isAdmin} /> : <Bench />}
    </div>
  )
}

function Ranking({ isAdmin }: { isAdmin: boolean }) {
  const toast = useToast()
  const models = useLoad(() => get('/models/all'), [])
  const prefs = useLoad(() => get('/prefs'), [])
  const [order, setOrder] = useState<string[]>([])
  const [groups, setGroups] = useState<number[]>([])
  const [meta, setMeta] = useState<any>(null)
  const [dirty, setDirty] = useState(false)
  useEffect(() => { if (prefs.data) { setOrder(prefs.data.model_order); setGroups(prefs.data.group_order) } }, [prefs.data])
  if (!models.data || !prefs.data) return <ErrorBox error={models.error || prefs.error} />
  const list: any[] = models.data.models
  const inOrder = (n: string) => order.indexOf(n)
  const move = (n: string, d: number) => {
    const o = order.includes(n) ? [...order] : [...order, n]
    const i = o.indexOf(n), j = i + d
    if (j < 0 || j >= o.length) return
    ;[o[i], o[j]] = [o[j], o[i]]
    setOrder(o); setDirty(true)
  }
  const toggleOrder = (n: string) => { setOrder(order.includes(n) ? order.filter(x => x !== n) : [...order, n]); setDirty(true) }
  const toggleGroup = (id: number) => { setGroups(groups.includes(id) ? groups.filter(x => x !== id) : [...groups, id]); setDirty(true) }
  const moveGroup = (id: number, d: number) => { const o = [...groups]; const i = o.indexOf(id), j = i + d; if (j < 0 || j >= o.length) return; [o[i], o[j]] = [o[j], o[i]]; setGroups(o); setDirty(true) }
  const save = async () => { try { await put('/prefs', { model_order: order, group_order: groups }); toast(t('rank.saved')); setDirty(false); models.reload() } catch (e: any) { toast(e.message, 'err') } }
  const allGroups: any[] = prefs.data.groups
  const best = Math.max(1, ...list.map(m => m.tps || 0))
  const sorted = [...order.filter(n => list.some(m => m.name === n)).map(n => list.find(m => m.name === n)), ...list.filter(m => !order.includes(m.name))]
  return (
    <>
      <div className="card">
        <p className="small">{t('rank.intro')}</p>
        <div className="table-wrap"><table>
          <thead><tr><th>{t('rank.my_order')}</th><th>{t('rank.model')}</th><th>{t('rank.speed')}</th><th>{t('rank.strengths')}</th><th>{t('rank.caps')}</th><th>{t('rank.devices')}</th><th>{t('rank.weight')}</th><th>{t('rank.score')}</th>{isAdmin && <th></th>}</tr></thead>
          <tbody>
            {sorted.map((m: any) => {
              const i = inOrder(m.name)
              return (
                <tr key={m.name}>
                  <td className="nowrap">
                    <label><input type="checkbox" checked={i >= 0} onChange={() => toggleOrder(m.name)} /> {i >= 0 ? i + 1 : ''}</label>
                    {i >= 0 && <><button className="ghost small" onClick={() => move(m.name, -1)}>↑</button><button className="ghost small" onClick={() => move(m.name, 1)}>↓</button></>}
                  </td>
                  <td>{m.icon ? m.icon + ' ' : <KindIcons kinds={m.kinds} />}<b>{m.title || m.name}</b>{m.title && <> <code>{m.name}</code></>}{m.description && <div className="muted small">{m.description}</div>}{m.details?.parameter_size && <div className="muted small">{m.details.parameter_size} · {m.details.quantization_level} · {fmtBytes(m.size)}</div>}</td>
                  <td style={{ minWidth: 140 }}>
                    {m.tps > 0 ? <>
                      <div className="small"><b>{m.tps.toFixed(1)}</b> {t('rank.tps')}{m.ttft_ms ? <span className="muted">{t('rank.ttft', { s: (m.ttft_ms / 1000).toFixed(1) })}</span> : null}</div>
                      <div className="bar"><div style={{ width: (m.tps / best) * 100 + '%', background: 'var(--primary)' }} /></div>
                    </> : <span className="muted small">{t('rank.untested')}</span>}
                  </td>
                  <td className="small">{m.strengths}</td>
                  <td className="small">{(m.capabilities || []).map((c: string) => <span key={c} className="badge muted" style={{ marginRight: 3 }}>{has('cap.' + c) ? t('cap.' + c) : c}</span>)}</td>
                  <td className="small">{(m.devices || []).map((d: any) => <div key={d.id}>{d.name}{d.group ? <span className="muted"> · {d.group}</span> : ''}{d.tps ? <span className="muted"> · {d.tps.toFixed(1)}/s</span> : ''}</div>)}</td>
                  <td>{m.weight}</td>
                  <td><b>{m.score ? m.score.toFixed(1) : '-'}</b></td>
                  {isAdmin && <td><button className="ghost small" onClick={() => setMeta({ model: m.name, weight: m.weight, strengths: m.strengths })}>{t('rank.settings')}</button></td>}
                </tr>
              )
            })}
          </tbody>
        </table></div>
        {list.length === 0 && <Empty>{t(models.data.empty_reason ? 'models.none_' + models.data.empty_reason : 'rank.no_models')}</Empty>}
      </div>
      <div className="card">
        <h3>{t('rank.my_groups')}</h3>
        <p className="muted small">{t('rank.groups_hint')}</p>
        {allGroups.length === 0 ? <p className="muted small">{t('rank.no_groups')}</p> : (
          <div className="checks">
            {[...groups.map(id => allGroups.find(g => g.id === id)).filter(Boolean), ...allGroups.filter(g => !groups.includes(g.id))].map((g: any) => {
              const i = groups.indexOf(g.id)
              return (
                <div key={g.id} className="row gap-s">
                  <label><input type="checkbox" checked={i >= 0} onChange={() => toggleGroup(g.id)} /> {i >= 0 ? `${i + 1}. ` : ''}{g.name}</label>
                  <span className="muted small">{t('rank.n_devices', { n: g.devices })}{g.description ? ' · ' + g.description : ''}</span>
                  {i >= 0 && <><button className="ghost small" onClick={() => moveGroup(g.id, -1)}>↑</button><button className="ghost small" onClick={() => moveGroup(g.id, 1)}>↓</button></>}
                </div>
              )
            })}
          </div>
        )}
      </div>
      <div className="sticky-save"><button className="primary" disabled={!dirty} onClick={save}>{t('rank.save')}</button></div>
      {meta && <Modal title={'设置 ' + meta.model} onClose={() => setMeta(null)}>
        <Field label="权重" hint="默认 1。综合分 = 速度 × 权重；想让质量更好但更慢的大模型排前面，就把它的权重调高（例如 3）"><input type="number" step="0.1" min="0.1" value={meta.weight} onChange={e => setMeta({ ...meta, weight: e.target.value })} /></Field>
        <Field label="擅长的工作内容" hint="显示给所有用户，例如：中文写作、编程、看图 OCR、长文总结"><input value={meta.strengths} onChange={e => setMeta({ ...meta, strengths: e.target.value })} /></Field>
        <button className="primary" onClick={async () => { try { await put('/model-meta', { model: meta.model, weight: Number(meta.weight), strengths: meta.strengths }); setMeta(null); models.reload() } catch (e: any) { toast(e.message, 'err') } }}>保存</button>
      </Modal>}
    </>
  )
}

function failShort(e: string) {
  const s = (e || '').replace(/^失败（原始错误：/, '').split(/[（(：:]/)[0]
  return s.length > 28 ? s.slice(0, 28) + '…' : s
}

function ModelPicker({ models, value, onChange }: { models: any[]; value: string[]; onChange: (v: string[]) => void }) {
  const names: string[] = Array.from(new Set(models.map((m: any) => m.name as string))).sort()
  const isChat = (n: string) => canChat(models.find((m: any) => m.name === n) || { name: n })
  const set = new Set(value)
  if (!names.length) return <div className="muted small">没有在线的模型</div>
  return (
    <div>
      <div className="row gap-s small" style={{ marginBottom: 6 }}>
        <button className="ghost small" onClick={() => onChange(names.filter(isChat))}>全选对话模型</button>
        <button className="ghost small" onClick={() => onChange([])}>清空</button>
      </div>
      <div className="checks scroll">
        {names.map(n => (
          <label key={n} className="small" title={isChat(n) ? '' : '向量模型不能做对话测试，选中会记录原因'}>
            <input type="checkbox" checked={set.has(n)} onChange={e => { const s = new Set(value); e.target.checked ? s.add(n) : s.delete(n); onChange([...s]) }} /> {n}{!isChat(n) && <span className="muted">（向量）</span>}
          </label>
        ))}
      </div>
    </div>
  )
}

function Bench() {
  const toast = useToast()
  const cfg = useLoad(() => get('/bench'), [])
  const res = useLoad(() => get<any[]>('/bench/results'), [])
  const [s, setS] = useState<any>(null)
  const [open, setOpen] = useState<number>(0)
  const all = useLoad(() => get('/models/all'), [])
  const [pick, setPick] = useState<string[]>([])
  const [onlyFail, setOnlyFail] = useState(false)
  useEffect(() => { if (cfg.data) setS(cfg.data.settings) }, [cfg.data])
  if (!s) return <ErrorBox error={cfg.error} />
  const setQ = (i: number, k: string, v: string) => setS({ ...s, questions: s.questions.map((q: any, j: number) => (j === i ? { ...q, [k]: v } : q)) })
  return (
    <>
      <Tasks types={['bench']} onFinish={res.reload} />
      <div className="card">
        <h3>选择要测试的模型</h3>
        <ModelPicker models={(all.data?.models || []).filter((m: any) => !m.route)} value={pick} onChange={setPick} />
        <div className="row gap-s wrap" style={{ marginTop: 8 }}>
          <button className="primary" disabled={!pick.length} onClick={async () => { try { await post('/bench/run', { models: pick }); toast(`已开始测试 ${pick.length} 个模型`) } catch (e: any) { toast(e.message, 'err') } }}>测试选中的 {pick.length} 个模型</button>
          <button onClick={async () => { if (!confirm('测试所有在线设备上的全部对话模型？CPU 机器上可能要很久。')) return; try { await post('/bench/run', {}); toast('已开始测试，所有在线设备上的对话模型都会跑一遍') } catch (e: any) { toast(e.message, 'err') } }}>测试全部模型</button>
          <button className="ghost small" disabled={!pick.length} onClick={() => setS({ ...s, models: pick })}>设为自动测试的模型</button>
        </div>
        <p className="muted small">自动测试的模型：{(s.models || []).length ? <>{s.models.join('、')} <button className="ghost small" onClick={() => setS({ ...s, models: [] })}>改为全部</button></> : '全部对话模型'}（改完记得点下面的「保存设置」）</p>
      </div>
      <div className="card">
        <h3>测试题</h3>
        <p className="muted small">每个模型在每台设备上回答下面的问题，记录答案、首字时间和吞吐（tokens/秒）。结果用于模型排行和请求调度。上次运行：{fmtTime(cfg.data.last_run)}</p>
        {s.questions.map((q: any, i: number) => (
          <div key={i} className="row gap-s" style={{ marginBottom: 6 }}>
            <input style={{ width: 120 }} value={q.category} onChange={e => setQ(i, 'category', e.target.value)} placeholder="类别" />
            <input style={{ flex: 1 }} value={q.question} onChange={e => setQ(i, 'question', e.target.value)} placeholder="问题" />
            <button className="ghost small danger" onClick={() => setS({ ...s, questions: s.questions.filter((_: any, j: number) => j !== i) })}>×</button>
          </div>
        ))}
        <button className="ghost small" onClick={() => setS({ ...s, questions: [...s.questions, { category: '', question: '' }] })}>＋ 添加问题</button>
        <div className="grid2" style={{ marginTop: 10 }}>
          <Field label="自动测试间隔（小时）" hint="0 = 只手动测试。建议 24"><input type="number" min={0} value={s.interval_hours} onChange={e => setS({ ...s, interval_hours: Number(e.target.value) })} /></Field>
          <Field label="每题最多输出 tokens" hint="越大越准但越慢，默认 256"><input type="number" min={32} max={4096} value={s.max_tokens} onChange={e => setS({ ...s, max_tokens: Number(e.target.value) })} /></Field>
          <Field label="每题超时（秒）" hint="CPU 机器上大模型首次加载很慢，默认 600"><input type="number" min={30} max={3600} value={s.timeout_sec || 600} onChange={e => setS({ ...s, timeout_sec: Number(e.target.value) })} /></Field>
        </div>
        <button onClick={async () => { try { await put('/bench', s); toast('已保存') } catch (e: any) { toast(e.message, 'err') } }}>保存设置</button>
      </div>
      <div className="card">
        <div className="row between"><h3>测试结果（最近 300 条）</h3>
          <div className="row gap-s"><label className="small"><input type="checkbox" checked={onlyFail} onChange={e => setOnlyFail(e.target.checked)} /> 只看失败</label><button className="ghost small" onClick={res.reload}>刷新</button>{(res.data || []).length > 0 && <button className="ghost small danger" onClick={async () => { if (confirm('清空所有测试记录？（不影响已计算的速度）')) { await del('/bench/results'); res.reload() } }}>清空</button>}</div>
        </div>
        {(res.data || []).length === 0 ? <Empty>还没有测试记录</Empty> : (
          <div className="table-wrap"><table>
            <thead><tr><th>时间</th><th>设备</th><th>模型</th><th>类别</th><th>速度</th><th>首字</th><th>总耗时</th><th>结果</th></tr></thead>
            <tbody>{res.data!.filter(r => !onlyFail || !r.ok).map(r => (<>
              <tr key={r.id} onClick={() => setOpen(open === r.id ? 0 : r.id)} style={{ cursor: 'pointer' }}>
                <td className="small">{fmtTime(r.ts)}</td><td>{r.device}</td><td>{r.model}</td><td>{r.category}</td>
                <td>{r.ok ? r.tps.toFixed(1) + '/s' : '-'}</td><td>{(r.ttft_ms / 1000).toFixed(1)}s</td><td>{(r.total_ms / 1000).toFixed(1)}s</td>
                <td>{r.ok ? <Badge kind="ok">查看答案</Badge> : <><Badge kind="err">失败</Badge> <span className="small err-text">{failShort(r.error)}</span></>}</td>
              </tr>
              {open === r.id && <tr key={r.id + '-a'}><td colSpan={8}><div className="small muted">问：{r.question}</div><pre className="log">{r.ok ? r.answer : r.error}</pre></td></tr>}
            </>))}</tbody>
          </table></div>
        )}
      </div>
    </>
  )
}
