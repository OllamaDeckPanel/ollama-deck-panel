import { useEffect, useState } from 'react'
import { get, post, put, fmtTime } from '../api'
import { Badge, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import { Tasks } from './Models'

const REGION_PRESETS: [string, string][] = [
  ['亚洲', 'JP,KR,SG,HK,TW,IN,TH,VN,MY,ID'],
  ['北美', 'US,CA'],
  ['欧洲', 'DE,FR,NL,GB,SE,NO,FI,PL,ES,IT,CZ,RO,BG'],
]
const GPU_PRESETS = ['RTX 3090', 'RTX 4090', 'RTX 5090', 'RTX A6000', 'A100 SXM4', 'A100 PCIE', 'H100 SXM', 'H100 PCIE', 'L40S', 'RTX 4080', 'RTX 3060']
const split = (s: string) => s.split(/[,，\s]+/).map(x => x.trim()).filter(Boolean)

export default function Vast() {
  const toast = useToast()
  const v = useLoad(() => get('/vast?credit=1'), [])
  const groups = useLoad(() => get('/groups'), [])
  const rentals = useLoad(() => get('/vast/rentals'), [], 15000)
  const [f, setF] = useState<any>(null)
  const [key, setKey] = useState('')
  const [offers, setOffers] = useState<any[] | null>(null)
  const [searching, setSearching] = useState(false)
  const [err, setErr] = useState('')
  const [pick, setPick] = useState<any>(null)
  useEffect(() => { if (v.data && !f) setF({ ...v.data.settings, regions_s: v.data.settings.regions.join(','), gpus_s: v.data.settings.gpus.join(','), models_s: v.data.settings.models.join(',') }) }, [v.data])
  if (!v.data || !f) return <ErrorBox error={v.error} />
  const set = (k: string, val: any) => setF({ ...f, [k]: val })
  const body = () => ({
    ...f, regions: split(f.regions_s), gpus: f.gpus_s.split(/[,，]/).map((x: string) => x.trim()).filter(Boolean), models: split(f.models_s),
    max_dph: Number(f.max_dph) || 0, budget_dph: Number(f.budget_dph) || 0, num_gpus: Number(f.num_gpus) || 1, min_gpu_ram_gb: Number(f.min_gpu_ram_gb) || 0,
    disk_gb: Number(f.disk_gb) || 60, min_reliability: Number(f.min_reliability) || 0, min_inet_down: Number(f.min_inet_down) || 0,
    ...(key ? { api_key: key } : {}),
  })
  const save = async () => { setErr(''); try { await put('/vast', body()); setKey(''); toast('已保存'); v.reload() } catch (e: any) { setErr(e.message) } }
  const search = async () => {
    setErr(''); setSearching(true)
    try { await put('/vast', body()); setKey(''); const r = await post('/vast/search'); setOffers(r.offers); v.reload() } catch (e: any) { setErr(e.message) } finally { setSearching(false) }
  }
  const act = async (r: any, action: string) => {
    const msg: any = {
      destroy: `销毁 Vast 实例 ${r.instance_id}？机器上的数据（包括已下载的模型）会全部删除，停止计费。对应设备会从面板移除。`,
      stop: `停止实例 ${r.instance_id}？停止后不再收 GPU 费用，但仍收少量存储费；重新开机时机器可能被别人占用。`,
    }
    if (msg[action] && !confirm(msg[action])) return
    try { await post(`/vast/rentals/${r.id}/action`, { action }); toast('已执行'); rentals.reload() } catch (e: any) { toast(e.message, 'err') }
  }
  const spend = v.data.spend_dph || 0
  return (
    <div>
      <h1>Vast.ai 租机</h1>
      <div className="card">
        <h3>账号与预算</h3>
        <div className="grid-2">
          <Field label={'Vast.ai API Key' + (f.has_key ? '（已设置，留空不修改）' : '')} hint={<>在 <a href="https://cloud.vast.ai/manage-keys/" target="_blank" rel="noreferrer">cloud.vast.ai → Keys</a> 创建</>}>
            <input type="password" value={key} onChange={e => setKey(e.target.value)} placeholder={f.has_key ? '••••••••' : ''} autoComplete="off" />
          </Field>
          <div className="small">
            {f.has_key && (v.data.credit_error ? <div className="alert err small">{v.data.credit_error}</div> : <div>账户余额：<b>${Number(v.data.credit ?? 0).toFixed(2)}</b></div>)}
            <div>面板租用中的机器：{v.data.active} 台，合计 <b>${spend.toFixed(3)}/小时</b>（约 ${(spend * 24).toFixed(2)}/天）</div>
          </div>
          <Field label="单台价格上限（美元/小时）"><input type="number" step="0.01" value={f.max_dph} onChange={e => set('max_dph', e.target.value)} /></Field>
          <Field label="总预算（所有机器合计，美元/小时）" hint="超出预算时不允许再租"><input type="number" step="0.1" value={f.budget_dph} onChange={e => set('budget_dph', e.target.value)} /></Field>
          <Field label="地区（国家代码，逗号分隔，留空=不限）" hint={<span className="row gap-s wrap">{REGION_PRESETS.map(([n, c]) => <button key={n} className="ghost small" onClick={() => set('regions_s', c)}>{n}</button>)}</span>}>
            <input value={f.regions_s} onChange={e => set('regions_s', e.target.value)} placeholder="例如 JP,KR,SG,US" />
          </Field>
          <Field label="GPU 型号（逗号分隔，留空=不限）" hint={<span className="row gap-s wrap">{GPU_PRESETS.map(g => <button key={g} className="ghost small" onClick={() => set('gpus_s', split(f.gpus_s.replace(/,\s*/g, ',')).length ? f.gpus_s + ',' + g : g)}>{g}</button>)}</span>}>
            <input value={f.gpus_s} onChange={e => set('gpus_s', e.target.value)} placeholder="RTX 4090, RTX 3090" />
          </Field>
          <Field label="GPU 数量（至少）"><input type="number" value={f.num_gpus} onChange={e => set('num_gpus', e.target.value)} /></Field>
          <Field label="单卡显存（至少，GB）" hint="7B≈6GB，14B≈10GB，32B≈20GB，70B≈40GB（Q4 量化）"><input type="number" value={f.min_gpu_ram_gb} onChange={e => set('min_gpu_ram_gb', e.target.value)} /></Field>
          <Field label="磁盘（GB）" hint="放模型用，至少比要拉取的模型总大小多 20 GB"><input type="number" value={f.disk_gb} onChange={e => set('disk_gb', e.target.value)} /></Field>
          <Field label="最低可靠性（0-1）"><input type="number" step="0.01" value={f.min_reliability} onChange={e => set('min_reliability', e.target.value)} /></Field>
          <Field label="最低下载带宽（Mbps）" hint="影响拉取模型速度"><input type="number" value={f.min_inet_down} onChange={e => set('min_inet_down', e.target.value)} /></Field>
          <Field label="镜像"><input value={f.image} onChange={e => set('image', e.target.value)} /></Field>
          <Field label="开机后自动拉取的模型（逗号分隔）"><input value={f.models_s} onChange={e => set('models_s', e.target.value)} placeholder="qwen3:14b, llama3.1:8b" /></Field>
          <Field label="加入设备组">
            <select value={f.group_id ?? ''} onChange={e => set('group_id', e.target.value ? Number(e.target.value) : null)}>
              <option value="">不分组</option>
              {(groups.data || []).map((g: any) => <option key={g.id} value={g.id}>{g.name}</option>)}
            </select>
          </Field>
          <label className="small"><input type="checkbox" checked={!!f.edge} onChange={e => set('edge', e.target.checked)} /> 开机后自动开启直连入口（临时隧道）</label>
        </div>
        <ErrorBox error={err} />
        <div className="row gap-s">
          <button onClick={save}>保存设置</button>
          <button className="primary" disabled={searching || (!f.has_key && !key)} onClick={search}>{searching ? '搜索中…' : '按条件寻找机器'}</button>
        </div>
      </div>

      {offers && (
        <div className="card">
          <h3>符合条件的机器（按价格从低到高，共 {offers.length} 台）</h3>
          {offers.length === 0 ? <Empty>没有符合条件的机器，放宽价格、地区或显存试试</Empty> : (
            <div className="table-wrap"><table>
              <thead><tr><th>GPU</th><th>显存</th><th>CPU / 内存</th><th>磁盘</th><th>地区</th><th>带宽 ↓/↑</th><th>可靠性</th><th>价格</th><th></th></tr></thead>
              <tbody>{offers.map(o => (
                <tr key={o.id}>
                  <td><b>{o.gpu_name}</b> ×{o.num_gpus}</td>
                  <td>{(o.gpu_ram / 1024).toFixed(0)} GB</td>
                  <td className="small">{Math.round(o.cpu_cores_effective)} 核 / {(o.cpu_ram / 1024).toFixed(0)} GB</td>
                  <td>{Math.round(o.disk_space)} GB</td>
                  <td className="small">{o.geolocation || '-'}</td>
                  <td className="small">{Math.round(o.inet_down)}/{Math.round(o.inet_up)} Mbps</td>
                  <td>{(o.reliability2 * 100).toFixed(1)}%</td>
                  <td><b>${o.dph_total.toFixed(3)}</b>/时</td>
                  <td><button className="small primary" disabled={f.budget_dph > 0 && spend + o.dph_total > Number(f.budget_dph)} title={f.budget_dph > 0 && spend + o.dph_total > Number(f.budget_dph) ? '超出总预算' : ''} onClick={() => setPick(o)}>租用</button></td>
                </tr>
              ))}</tbody>
            </table></div>
          )}
        </div>
      )}

      <Tasks types={['device', 'pull']} onFinish={() => rentals.reload()} />

      <div className="card">
        <h3>租用记录</h3>
        {!(rentals.data?.rentals || []).length ? <Empty>还没有租用过</Empty> : (
          <div className="table-wrap"><table>
            <thead><tr><th>实例</th><th>机器</th><th>价格</th><th>状态</th><th>租用人 / 时间</th><th></th></tr></thead>
            <tbody>{rentals.data.rentals.map((r: any) => (
              <tr key={r.id}>
                <td>{r.instance_id || '-'}<div className="muted small">{r.label}</div></td>
                <td className="small">{r.gpu} ×{r.num_gpus}<div className="muted">{r.geolocation}</div></td>
                <td>${r.dph.toFixed(3)}/时</td>
                <td>{stateBadge(r.state)}{r.error && <div className="muted small">{r.error}</div>}</td>
                <td className="small">{r.created_by}<div className="muted">{fmtTime(r.created_at)}</div></td>
                <td className="nowrap">
                  {r.state === 'ready' && <button className="small ghost" onClick={() => act(r, 'stop')}>停机</button>}
                  {r.state === 'stopped' && <button className="small ghost" onClick={() => act(r, 'start')}>开机</button>}
                  {!['destroyed', 'failed'].includes(r.state) || r.instance_id ? (r.state !== 'destroyed' && <button className="small ghost danger" onClick={() => act(r, 'destroy')}>销毁</button>) : null}
                  {['destroyed', 'failed'].includes(r.state) && <button className="small ghost" onClick={() => act(r, 'forget')}>删除记录</button>}
                </td>
              </tr>
            ))}</tbody>
          </table></div>
        )}
        <p className="muted small">Vast.ai 按秒计费，<b>停机仍收存储费，销毁才完全停止计费</b>。在 Vast 网站上销毁的实例，面板会在两分钟内同步状态。</p>
      </div>

      {pick && <RentConfirm offer={pick} f={f} spend={spend} groups={groups.data || []} onClose={() => setPick(null)} onDone={() => { setPick(null); rentals.reload(); v.reload() }} />}
    </div>
  )
}

function stateBadge(s: string) {
  const m: any = { creating: ['info', '创建中'], starting: ['info', '开机中'], setup: ['info', '装机中'], ready: ['ok', '运行中'], stopped: ['warn', '已停机'], failed: ['err', '失败'], destroyed: ['muted', '已销毁'] }
  const [k, l] = m[s] || ['muted', s]
  return <Badge kind={k}>{l}</Badge>
}

function RentConfirm({ offer, f, spend, groups, onClose, onDone }: { offer: any; f: any; spend: number; groups: any[]; onClose: () => void; onDone: () => void }) {
  const toast = useToast()
  const [models, setModels] = useState(f.models_s)
  const [group, setGroup] = useState<any>(f.group_id ?? '')
  const [edge, setEdge] = useState(!!f.edge)
  const [ok, setOk] = useState(false)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const rent = async () => {
    setErr(''); setBusy(true)
    try {
      await post('/vast/rent', { offer_id: offer.id, dph: offer.dph_total, gpu: offer.gpu_name, num_gpus: offer.num_gpus, geolocation: offer.geolocation, models: split(models), group_id: group === '' ? null : Number(group), edge, confirm: true })
      toast('已提交租用，开机和装机进度见后台任务'); onDone()
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <Modal title="确认租用" onClose={onClose}>
      <div className="alert warn small">
        <b>{offer.gpu_name} ×{offer.num_gpus}</b> · {(offer.gpu_ram / 1024).toFixed(0)} GB 显存 · {offer.geolocation}<br />
        价格 <b>${offer.dph_total.toFixed(3)}/小时</b>（约 ${(offer.dph_total * 24).toFixed(2)}/天，${(offer.dph_total * 24 * 30).toFixed(0)}/月）。租用后立即开始从你的 Vast.ai 余额扣费，直到销毁。<br />
        租用后合计：${(spend + offer.dph_total).toFixed(3)}/小时{Number(f.budget_dph) > 0 && <>（预算 ${Number(f.budget_dph).toFixed(2)}/小时）</>}
      </div>
      <p className="small">确认后面板会自动：创建实例 → 添加面板 SSH 公钥 → 等待开机 → 加入设备列表 → 安装 Ollama → 拉取下面的模型{edge && ' → 开启直连入口'}。</p>
      <Field label="拉取模型（逗号分隔）"><input value={models} onChange={e => setModels(e.target.value)} /></Field>
      <Field label="加入设备组">
        <select value={group} onChange={e => setGroup(e.target.value)}>
          <option value="">不分组</option>
          {groups.map((g: any) => <option key={g.id} value={g.id}>{g.name}</option>)}
        </select>
      </Field>
      <label className="small"><input type="checkbox" checked={edge} onChange={e => setEdge(e.target.checked)} /> 开启直连入口（临时隧道）</label>
      <label className="small block"><input type="checkbox" checked={ok} onChange={e => setOk(e.target.checked)} /> 我确认按上面的价格租用这台机器</label>
      <ErrorBox error={err} />
      <button className="primary" disabled={!ok || busy} onClick={rent}>{busy ? '提交中…' : '确认租用并自动搭建'}</button>
    </Modal>
  )
}
