import { useRef, useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import Markdown from './Markdown'
import { amount, curName, fmtRate, step } from '../money'

// 商用设置 → 支付渠道: payment files, their parameters, and customers with automatic purchase

function download(name: string, text: string, type = 'application/json') {
  const a = document.createElement('a')
  a.href = URL.createObjectURL(new Blob([text], { type })); a.download = name; a.click()
  setTimeout(() => URL.revokeObjectURL(a.href), 1000)
}

export default function PayFiles() {
  const toast = useToast()
  const { data, error, reload } = useLoad(() => get('/admin/pay'), [])
  const file = useRef<HTMLInputElement>(null)
  const [err, setErr] = useState('')
  const [text, setText] = useState<string | null>(null)
  const [edit, setEdit] = useState<any>(null)
  const [doc, setDoc] = useState('')
  const [preview, setPreview] = useState<any>(null)
  const [events, setEvents] = useState<any>(null)
  if (!data) return <ErrorBox error={error} />
  const install = async (content: string) => {
    setErr('')
    const send = (replace: boolean) => post('/admin/pay', { file: content, replace })
    try {
      let c
      try { c = await send(false) } catch (e: any) {
        if (e.data?.code !== 'exists') throw e
        if (!confirm(e.message + '，要替换吗？已填写的参数会保留，替换后需要重新启用。')) return
        c = await send(true)
      }
      setText(null); reload(); setEdit(c)
    } catch (e: any) { setErr(e.message) }
  }
  const remove = async (c: any) => {
    if (!confirm(`删除支付渠道“${c.name}”？填写的密钥会一起删除，历史订单保留。`)) return
    try { await del('/admin/pay/' + c.slug) } catch (e: any) {
      if (e.data?.code !== 'in_use') { toast(e.message, 'err'); return }
      if (!confirm(e.message + '\n\n仍然删除？')) return
      try { await del('/admin/pay/' + c.slug + '?force=1') } catch (e: any) { toast(e.message, 'err') }
    }
    reload()
  }
  const run = (fn: () => Promise<void>) => async () => { try { await fn() } catch (e: any) { toast(e.message, 'err') } }
  return (
    <div>
      <div className="card">
        <div className="row between"><h3>支付渠道</h3><div className="row gap-s">
          <button onClick={run(async () => setDoc((await get('/admin/pay-doc')).text))}>写法文档</button>
          <button onClick={() => { setErr(''); setText('') }}>粘贴内容</button>
          <button className="primary" onClick={() => file.current?.click()}>＋ 上传支付文件</button>
          <input ref={file} type="file" accept=".json,application/json" hidden onChange={async e => { const f = e.target.files?.[0]; e.target.value = ''; if (!f) return; if (f.size > 131072) { setErr('文件太大（最多 128 KB）'); return } install(await f.text()) }} />
        </div></div>
        <p className="muted small">支付文件是一个 JSON 文件，描述某个支付平台怎样下单、回调和验签，不包含可执行的代码。上传后先填参数，再启用。面板只会用 HTTPS 连接文件里声明的域名；回调必须验签通过、金额一致才会开通。Stripe 是内置的，在「Stripe 与邮件」里设置。</p>
        {text === null && <ErrorBox error={err} />}
        {data.channels.length === 0 ? <Empty>还没有支付渠道。上传支付文件，或从下面的示例开始。</Empty> :
          <div className="table-wrap"><table><thead><tr><th>渠道</th><th>货币</th><th>功能</th><th>会连接的域名</th><th>状态</th><th></th></tr></thead><tbody>
            {data.channels.map((c: any) => <tr key={c.slug}>
              <td><b>{c.display_name || c.name}</b><div className="small muted">{c.slug} · v{c.version}</div></td>
              <td>{c.currency}{c.currency !== c.base && <div className="small muted">{c.rate > 0 ? `固定：1 ${c.base} = ${c.rate}` : '自动汇率'}</div>}</td>
              <td className="small">{c.caps.manual ? '人工确认到账' : ['回调开通', c.caps.query && '主动查询', c.caps.auto && '自动购买'].filter(Boolean).join('、')}</td>
              <td className="small">{c.hosts.length ? c.hosts.join(', ') : '-'}</td>
              <td>{c.live ? <Badge kind="ok">已生效</Badge> : <Badge kind="muted">{c.missing.length ? '缺少' + c.missing.join('、') : '未启用'}</Badge>}</td>
              <td className="actions">
                <button className="small" onClick={() => setEdit(c)}>设置</button>
                {!c.caps.manual && <button className="ghost small" onClick={() => setEvents(c)}>记录</button>}
                <button className="ghost small" onClick={run(async () => setPreview(await get(`/admin/pay/${c.slug}/preview`)))}>预览请求</button>
                <button className="ghost small" onClick={run(async () => download(c.slug + '.json', (await get(`/admin/pay/${c.slug}/file`)).file))}>下载</button>
                <button className="ghost small danger" onClick={() => remove(c)}>删除</button></td>
            </tr>)}
          </tbody></table></div>}
      </div>
      <div className="card">
        <h3>示例支付文件</h3>
        <p className="muted small">可以直接安装，也可以下载后改成别的平台。都是按各平台公开的接口文档写的，还没有用真实账户付过款，正式收款前请先小额试付一次。</p>
        <table><tbody>{data.templates.map((x: any) => <tr key={x.id}><td><b>{x.name}</b><div className="small muted">{x.description}</div></td>
          <td className="actions"><button className="small" onClick={() => install(x.file)}>安装</button><button className="ghost small" onClick={() => download(x.id + '.json', x.file)}>下载</button></td></tr>)}</tbody></table>
      </div>
      <AutoCustomers />
      {edit && <ChannelEditor c={edit} onClose={ok => { setEdit(null); if (ok) toast('已保存'); reload() }} />}
      {text !== null && <Modal title="粘贴支付文件" onClose={() => { setText(null); setErr('') }} wide>
        <textarea rows={18} className="mono" value={text} onChange={e => setText(e.target.value)} placeholder={'{\n  "format": "ollamadeck-payment/1",\n  …\n}'} />
        <ErrorBox error={err} />
        <div className="row gap-s"><button onClick={async () => { setErr(''); try { const r = await post('/admin/pay', { file: text, check: true }); toast(`格式正确：${r.name} v${r.version}`) } catch (e: any) { setErr(e.message) } }}>只检查格式</button>
          <button className="primary" onClick={() => install(text)}>安装</button></div>
      </Modal>}
      {doc && <Modal title="支付文件写法文档" onClose={() => setDoc('')} wide>
        <div><button className="small" onClick={() => download('payment-file.md', doc, 'text/markdown')}>下载 .md</button></div><div className="md"><Markdown text={doc} /></div></Modal>}
      {preview && <Modal title="预览下单请求" onClose={() => setPreview(null)} wide>
        {preview.instructions ? <div className="pay-text">{preview.instructions}</div> : <><p className="small muted">{preview.note}</p><pre>{JSON.stringify(preview.request, null, 2)}</pre></>}</Modal>}
      {events && <Modal title={`${events.name}：最近的回调和请求`} onClose={() => setEvents(null)} wide>
        <p className="small muted">最近 30 条，重启后清空。付了款没到账时先看这里。</p>
        {!events.events.length ? <Empty>还没有记录</Empty> : <table><thead><tr><th>时间</th><th>类型</th><th>结果</th><th>订单号</th><th>IP</th></tr></thead><tbody>
          {events.events.map((e: any, i: number) => <tr key={i}><td className="small">{fmtTime(e.at)}</td><td>{({ create: '下单', notify: '回调', query: '查询', charge: '自动扣款' } as any)[e.kind]}</td>
            <td><Badge kind={e.ok ? 'ok' : 'err'}>{e.ok ? '正常' : '失败'}</Badge> <span className="small">{e.msg}</span></td><td className="small">{e.no}</td><td className="small">{e.ip}</td></tr>)}</tbody></table>}
      </Modal>}
    </div>
  )
}

function ChannelEditor({ c, onClose }: { c: any; onClose: (ok: boolean) => void }) {
  const cur = useLoad(() => get('/admin/currency'), [])
  const [fixed, setFixed] = useState(c.rate > 0)
  const [f, setF] = useState<any>({ display_name: c.display_name, rate: c.rate || '', min_amount: c.min_amount || '', max_amount: c.max_amount || '', sort: c.sort, enabled: c.enabled })
  const [params, setParams] = useState<Record<string, string>>(Object.fromEntries(c.params.filter((p: any) => p.type !== 'secret').map((p: any) => [p.key, p.value])))
  const [err, setErr] = useState('')
  const setP = (k: string) => (e: any) => setParams({ ...params, [k]: e.target.value })
  const curKey = c.params.find((p: any) => p.key === 'currency' && p.type === 'select') ? params.currency : c.currency
  const market = cur.data?.base === c.base ? cur.data?.rates[curKey]?.rate : 0
  const save = async () => {
    setErr('')
    if (fixed && curKey !== c.base && !(+f.rate > 0)) { setErr('请填写固定汇率，或改为自动获取'); return }
    try {
      await put('/admin/pay/' + c.slug, { ...f, base: c.base, rate: fixed && curKey !== c.base ? +f.rate || 0 : 0, min_amount: +f.min_amount || 0, max_amount: +f.max_amount || 0, sort: +f.sort || 0, params })
      onClose(true)
    } catch (e: any) { setErr(e.message) }
  }
  return (
    <Modal title={`设置：${c.name}`} onClose={() => onClose(false)} wide>
      {c.description && <p className="small muted">{c.description}{c.homepage && <> <a href={c.homepage} target="_blank" rel="noreferrer noopener">官方文档</a></>}</p>}
      {!c.caps.manual && <div className="small">回调地址：<code>{c.notify_url}</code> <Copy text={c.notify_url} /></div>}
      {c.hosts.length > 0 && <div className="alert info">启用后，面板会把订单信息和下面的密钥发送给：<b>{c.hosts.join('、')}</b>。请确认这是支付平台的官方域名。</div>}
      <div className="grid2">
        {c.params.map((p: any) => <Field key={p.key} label={p.label + (p.required ? ' *' : '')} hint={<>{p.hint}{p.type === 'secret' && (p.set ? ' 已保存（留空保持不变，填 - 清除）' : ' 未设置')}</>}>
          {p.type === 'select' ? <select value={params[p.key]} onChange={setP(p.key)}>{p.options.map((o: any) => <option key={o.value} value={o.value}>{o.label}</option>)}</select>
            : p.type === 'textarea' || p.multiline ? <textarea rows={4} value={params[p.key] || ''} onChange={setP(p.key)} autoComplete="off" placeholder={p.set ? '••••••••' : ''} />
              : <input type={p.type === 'secret' ? 'password' : 'text'} value={params[p.key] || ''} onChange={setP(p.key)} autoComplete="off" placeholder={p.type === 'secret' ? (p.set ? '••••••••' : '') : p.default} />}
        </Field>)}
        {curKey !== c.base && <Field label="汇率" hint={fixed ? '一直用你填的汇率，不会自动更新。' : '按市场汇率自动更新，下单时锁定。'}><select value={fixed ? 'fixed' : 'auto'} onChange={e => setFixed(e.target.value === 'fixed')}>
          <option value="auto">自动获取{market ? `（现在 1 ${c.base} = ${fmtRate(market)} ${curKey}）` : ''}</option><option value="fixed">手动固定</option></select></Field>}
        {curKey !== c.base && fixed && <Field label={`固定汇率：1 ${c.base} = ? ${curKey} *`}><input type="number" min={0} step="any" value={f.rate} onChange={e => setF({ ...f, rate: e.target.value })} /></Field>}
        <Field label="给客户看的名称（可选）" hint="留空时用支付文件里各语言的名称"><input value={f.display_name} onChange={e => setF({ ...f, display_name: e.target.value })} /></Field>
        <Field label={`单笔最低（${curName(c.base)}）`} hint="留空不限"><input type="number" min={0} step={step(c.base)} value={f.min_amount} onChange={e => setF({ ...f, min_amount: e.target.value })} /></Field>
        <Field label={`单笔最高（${curName(c.base)}）`} hint="留空不限"><input type="number" min={0} step={step(c.base)} value={f.max_amount} onChange={e => setF({ ...f, max_amount: e.target.value })} /></Field>
        <Field label="排序" hint="小的在前"><input type="number" value={f.sort} onChange={e => setF({ ...f, sort: e.target.value })} /></Field>
      </div>
      <label className="check-line"><input type="checkbox" checked={f.enabled} onChange={e => setF({ ...f, enabled: e.target.checked })} /><span><b>启用</b>，在「购买与账单」里显示给客户</span></label>
      <ErrorBox error={err} />
      <div><button className="primary" onClick={save}>保存</button></div>
    </Modal>
  )
}

function AutoCustomers() {
  const toast = useToast()
  const { data, reload } = useLoad(() => get<any[]>('/admin/autobuy'), [])
  const label: Record<string, string> = { on: '已开启', waiting: '等待保存支付方式', paused: '已暂停' }
  const why: Record<string, string> = { declined: '扣款被拒绝', auth: '银行要求本人确认', price_changed: '商品有变化，等客户重新同意', channel_off: '支付渠道已删除', timeout: '扣款结果不明，请到支付平台核对', cap: '达到每月上限' }
  return (
    <div className="card">
      <h3>开启了自动购买的客户</h3>
      {!data?.length ? <Empty>还没有</Empty> : <div className="table-wrap"><table><thead><tr><th>用户</th><th>商品</th><th>时机</th><th>每月上限</th><th>支付方式</th><th>同意时间</th><th>状态</th><th></th></tr></thead><tbody>
        {data.map(x => <tr key={x.user_id}><td className="small">{x.username}</td><td>{x.product || '（已删除）'}<div className="small muted">{x.terms}</div></td>
          <td className="small">{[x.on_expiry && '到期前', x.on_low && `剩余低于 ${x.threshold_pct}%`].filter(Boolean).join('、')}</td><td>{amount(x.cap, x.currency)}</td>
          <td className="small">{x.channel} {x.token_label}</td><td className="small">{fmtTime(x.consent_at)}</td>
          <td><Badge kind={x.status === 'on' ? 'ok' : 'warn'}>{label[x.status]}</Badge>{x.last_error && <div className="small muted">{why[x.last_error] || x.last_error}</div>}</td>
          <td><button className="small ghost danger" onClick={async () => { if (confirm(`停止 ${x.username} 的自动购买，并删除保存的支付方式？`)) { try { await post(`/admin/autobuy/${x.user_id}/stop`); reload() } catch (e: any) { toast(e.message, 'err') } } }}>停止</button></td></tr>)}
      </tbody></table></div>}
    </div>
  )
}
