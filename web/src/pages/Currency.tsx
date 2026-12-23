import { useState } from 'react'
import { get, post, put, fmtTime } from '../api'
import { Badge, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import { amount, curName, decimals, fmtRate } from '../money'

// 商用设置 → 货币与汇率: the base currency all prices are in, and the rates used at checkout

const SRC: Record<string, string> = { ecb: '欧洲央行', er: 'ExchangeRate-API' }

export default function Currency() {
  const toast = useToast()
  const { data, error, setData } = useLoad(() => get('/admin/currency'), [])
  const [edit, setEdit] = useState('')
  const [busy, setBusy] = useState(false)
  if (!data) return <ErrorBox error={error} />
  const refresh = async () => {
    setBusy(true)
    try { setData(await post('/admin/currency/refresh')); toast('汇率已更新') } catch (e: any) { toast(e.message, 'err') } finally { setBusy(false) }
  }
  const market = (u: any) => data.rates[u.currency]
  const missing = data.uses.some((u: any) => u.currency !== data.base && !u.fixed && !market(u))
  return (
    <div>
      <div className="card">
        <div className="row between"><h3>基础货币</h3><button onClick={() => setEdit(data.base)}>更换基础货币</button></div>
        <div className="shop-price">{curName(data.base)}</div>
        <p className="muted small">商品价格、支付渠道的单笔限额、企业月结的单价和上限都用这个货币填写。客户自己选择支付方式，支付方式的收款货币不同时自动换算，付款前会显示实际要付的金额。订单按下单时的金额和汇率锁定，之后汇率变化不影响它。</p>
        {data.misaligned > 0 && <div className="alert warn">有 {data.misaligned} 项金额还是别的货币（例如恢复过旧备份）。它们仍按原来的货币计算，但不能编辑。<button className="small" onClick={() => setEdit(data.base)}>换算成 {data.base}</button></div>}
      </div>
      <div className="card">
        <div className="row between"><h3>汇率</h3><button disabled={busy} onClick={refresh}>{busy ? '正在更新…' : '立即更新'}</button></div>
        <p className="muted small">市场汇率来自<a href="https://www.ecb.europa.eu/stats/policy_and_exchange_rates/euro_reference_exchange_rates/html/index.en.html" target="_blank" rel="noreferrer noopener">欧洲央行参考汇率</a>（工作日更新），它没有的货币（例如新台币）用 <a href="https://www.exchangerate-api.com" target="_blank" rel="noreferrer noopener">Rates By Exchange Rate API</a>。需要换算时面板每 6 小时检查一次；只用一种货币时不会连接这些网站。汇率只是参考价，和支付平台、银行实际结算的汇率会有差别；想自己控制，可以在「支付渠道」里给渠道设固定汇率。</p>
        {data.error && <div className="alert err small">上次获取没有完全成功：{data.error}</div>}
        {missing && <div className="alert warn small">有支付方式还没有汇率，暂时不会显示给客户。请点“立即更新”，或在「支付渠道」里填写固定汇率。</div>}
        {data.held?.length > 0 && <div className="alert warn small">这些货币的新汇率和上次相差超过 20%，还在用旧汇率：{data.held.join('、')}。确认没有问题后点“立即更新”。</div>}
        <div className="table-wrap"><table><thead><tr><th>支付方式</th><th>收款货币</th><th>现在的汇率</th><th>来源</th><th></th></tr></thead><tbody>
          {data.uses.map((u: any, i: number) => { const m = market(u); return <tr key={i}>
            <td><b>{u.name}</b></td><td>{curName(u.currency)}</td>
            <td>{u.currency === data.base ? '不需要换算' : u.fixed ? `1 ${data.base} = ${u.fixed} ${u.currency}` : m ? `1 ${data.base} = ${fmtRate(m.rate)} ${u.currency}` : <Badge kind="warn">还没有汇率</Badge>}</td>
            <td className="small">{u.currency === data.base ? '-' : u.fixed ? '手动固定' : m ? `${SRC[m.src]} · ${new Date(m.at * 1000).toLocaleDateString('zh-CN')}` : '自动'}</td>
            <td>{u.on ? <Badge kind="ok">已生效</Badge> : <Badge kind="muted">未启用</Badge>}</td></tr> })}
        </tbody></table></div>
        <div className="small muted">上次检查：{data.fetched ? fmtTime(data.fetched) : '还没有'}</div>
      </div>
      {edit && <Switch data={data} to0={data.misaligned > 0 ? data.base : ''} onClose={d => { setEdit(''); if (d) { setData(d); toast('基础货币已设为 ' + d.base) } }} />}
    </div>
  )
}

function Switch({ data, to0, onClose }: { data: any; to0: string; onClose: (d?: any) => void }) {
  const [to, setTo] = useState<string>(to0)
  const [rate, setRate] = useState('')
  const [p, setP] = useState<any>(null)
  const [vals, setVals] = useState<Record<string, string>>({})
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const run = async (fn: () => Promise<void>) => { setErr(''); setBusy(true); try { await fn() } catch (e: any) { setErr(e.message); if (e.data?.code === 'stale') setP(null) } finally { setBusy(false) } }
  const preview = () => run(async () => {
    const r = await post('/admin/currency/preview', { to, rate: +rate || 0 })
    setP(r); setVals(Object.fromEntries(r.items.map((i: any) => [i.key, String(i.new)])))
  })
  const apply = () => run(async () => {
    onClose(await put('/admin/currency', { from: p.from, to: p.to, items: p.items.map((i: any) => ({ key: i.key, old: i.old, new: +vals[i.key] })) }))
  })
  const align = to === data.base
  const cell = (i: any, v: number, cur: string) => i.kind === 'rate' ? `1 ${cur} = ${fmtRate(v)} ${i.unit}` : amount(v, cur, i.kind === 'company' || i.kind === 'default')
  return (
    <Modal title="更换基础货币" onClose={() => onClose()} wide>
      <div className="grid2">
        <Field label="新的基础货币"><select value={to} onChange={e => { setTo(e.target.value); setRate(''); setP(null) }}>
          <option value="">请选择</option>{data.currencies.filter((c: any) => c.code !== data.base || data.misaligned > 0).map((c: any) => <option key={c.code} value={c.code}>{curName(c.code)}</option>)}</select></Field>
        {to && !align && <Field label={`换算用的汇率：1 ${data.base} = ? ${to}`} hint="留空时用市场汇率，只用于这次换算价格"><input type="number" min={0} step="any" value={rate} onChange={e => { setRate(e.target.value); setP(null) }} placeholder={data.rates[to] ? fmtRate(data.rates[to].rate) : ''} /></Field>}
      </div>
      {!p && <><ErrorBox error={err} /><div><button className="primary" disabled={!to || busy} onClick={preview}>{busy ? '正在计算…' : '预览换算结果'}</button></div></>}
      {p && <>
        {!align && <div className="small">按 1 {p.from} = {fmtRate(p.rate)} {p.to} 换算。新价格可以直接改，例如凑成整数；保存前不会有任何变化。</div>}
        {p.items.length === 0 ? <div className="alert info">没有需要换算的价格，可以直接更换。</div> :
          <div className="table-wrap"><table><thead><tr><th>项目</th><th>内容</th><th>现在</th><th>换成（{p.to}）</th></tr></thead><tbody>
            {p.items.map((i: any) => <tr key={i.key}><td><b>{i.name}</b></td><td className="small">{i.field}</td><td>{cell(i, i.old, i.from)}</td>
              <td>{i.kind === 'rate' && <span className="small muted">1 {p.to} = </span>}<input type="number" min={0} step={i.kind === 'product' || i.kind === 'channel' ? 1 / 10 ** decimals(p.to) : 'any'} style={{ width: 130 }} value={vals[i.key]} onChange={e => setVals({ ...vals, [i.key]: e.target.value })} />{i.kind === 'rate' && <span className="small muted"> {i.unit}</span>}</td></tr>)}
          </tbody></table></div>}
        <ul className="small">
          <li>已有的订单、套餐和开过的账单不变，仍显示原来的货币和金额。</li>
          {p.stripe && <li>Stripe 之后按 {curName(p.stripe)} 收款。</li>}
          {p.auto_buy > 0 && <li><b>{p.auto_buy} 位客户的自动购买会暂停</b>，并收到邮件（配置了邮件时）。他们同意的是原来的金额，需要自己重新确认。</li>}
          {p.items.some((i: any) => i.kind === 'company' || i.kind === 'default') && <li>企业月结的单价和上限会改变，还没有开票的月份也按新单价计算。请先和客户确认，并把该开的账单先开好。</li>}
        </ul>
        <ErrorBox error={err} />
        <div className="row gap-s"><button className="primary" disabled={busy} onClick={apply}>确认更换为 {p.to}</button><button className="ghost" onClick={() => onClose()}>取消</button></div>
      </>}
    </Modal>
  )
}
