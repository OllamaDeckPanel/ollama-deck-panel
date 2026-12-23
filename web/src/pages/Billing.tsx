import { useEffect, useState } from 'react'
import qrcode from 'qrcode-generator'
import { get, post } from '../api'
import { Badge, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import { t, useLang, CountrySelect, countryName, errText, getLang } from '../i18n'
import { decimals, fmtRate, money, Quote, quoteText, step } from '../money'
import { fmtTok } from './Home'
import { hashParams, LegalLinks, usePortal } from './Auth'

const fmtDate = (ts: number) => ts ? new Date(ts * 1000).toLocaleDateString(getLang()) : '-'

const channelName = (c: any) => c.id === 'stripe' ? t('pay.stripe') : c.name
const quoteOf = (c: any, p: any): Quote | undefined => c.prices?.[p.id]
// the amount on screen goes back to the server, which refuses to charge a different one
const shown = (q: Quote) => ({ pay_minor: q.minor, pay_currency: q.currency })

// the exchange rate behind a converted amount, with its source
function RateNote({ quotes, from }: { quotes: Quote[]; from: string }) {
  const qs = quotes.filter((q, i) => q.source && quotes.findIndex(x => x.currency === q.currency && x.rate === q.rate) === i)
  if (!qs.length) return null
  return <div className="small muted">{t('pay.rate')} {qs.map(q => `1 ${from} = ${fmtRate(q.rate)} ${q.currency}`).join(' · ')}
    {qs.some(q => q.source === 'ecb') && <> · {t('pay.rate_ecb')}</>}
    {qs.some(q => q.source === 'er') && <> · <a href="https://www.exchangerate-api.com" target="_blank" rel="noreferrer noopener">Rates By Exchange Rate API</a></>}</div>
}

export default function Billing() {
  const lang = useLang()
  const shop = useLoad(() => get('/billing/shop?lang=' + lang), [lang])
  const orders = useLoad(() => get<any[]>('/billing/orders'), [], 0)
  const acct = useLoad(() => get('/account'), [])
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(0)
  const [choose, setChoose] = useState<any>(null)
  const [pay, setPay] = useState<any>(null)
  const q = hashParams()
  const watch = Number(q.get('order') || 0) || pay?.order_id || 0
  const verified = acct.data && (!acct.data.source || acct.data.email_verified)
  const channels: any[] = shop.data?.channels || []
  // open a payment page, or show a QR code / instructions here
  const start = (p: any) => {
    if (p.form && p.url) {
      const f = document.createElement('form')
      f.method = 'POST'; f.action = p.url
      for (const k in p.form) { const i = document.createElement('input'); i.type = 'hidden'; i.name = k; i.value = p.form[k]; f.appendChild(i) }
      document.body.appendChild(f); f.submit()
    } else if (p.url) location.href = p.url
    else { setPay(p); setBusy(0); orders.reload() }
  }
  const buy = async (product: any, c: any) => {
    setErr(''); setBusy(product.id); setChoose(null)
    try { start(await post('/billing/checkout', { product_id: product.id, channel: c.id, lang, ...shown(quoteOf(c, product)!) })) } catch (e: any) { setErr(errText(e)); setBusy(0); if (e.data?.code === 'price_changed') shop.reload() }
  }
  const pick = (p: any) => {
    const ok = channels.filter(c => quoteOf(c, p))
    if (ok.length === 1 && quoteOf(ok[0], p)!.currency === p.currency) buy(p, ok[0])
    else setChoose({ product: p, list: ok })
  }
  return (
    <div>
      <h1>{t('billing.title')}</h1>
      {watch > 0 && !pay?.instructions && <OrderWatch id={watch} onDone={() => { orders.reload(); setPay(null) }} />}
      {q.get('auto') && <div className="alert ok">{t('auto.saved_notice')}</div>}
      {q.get('cancelled') && <div className="alert info">{t('billing.cancelled_notice')}</div>}
      {acct.data && !verified && <div className="alert warn">{t('billing.verify_first')}</div>}
      <ErrorBox error={err || shop.error} />
      <div className="card">
        <h3>{t('billing.buy_title')}</h3>
        <p className="muted small">{t('billing.buy_desc')}</p>
        {shop.data && !channels.length && <div className="alert info">{t('billing.pay_off')}</div>}
        {shop.data && (shop.data.products.length === 0 ? <Empty>{t('billing.no_products')}</Empty> :
          <div className="shop-grid">
            {shop.data.products.map((p: any) => <div key={p.id} className="shop-item">
              <div className="shop-name">{p.name}</div>
              {p.description && <div className="small muted">{p.description}</div>}
              <div className="shop-price">{money(p.price, p.currency)}</div>
              <ul className="small">
                <li>{p.token_quota ? t('billing.tokens', { n: fmtTok(p.token_quota) }) : t('common.unlimited')}</li>
                {p.monthly_quota > 0 && <li>{t('billing.monthly', { n: fmtTok(p.monthly_quota) })}</li>}
                <li>{t('billing.valid_for', { n: p.valid_days })}</li>
              </ul>
              <button className="primary block" disabled={!channels.length || !verified || busy > 0} onClick={() => pick(p)}>{busy === p.id ? t('billing.redirecting') : t('billing.buy')}</button>
            </div>)}
          </div>)}
        <div className="small muted billing-legal">{t('billing.legal_links')} <LegalLinks /></div>
      </div>
      {shop.data && <AutoBuy shop={shop.data} verified={!!verified} start={start} refresh={shop.reload} />}
      <div className="card">
        <h3>{t('billing.orders')}</h3>
        {!orders.data?.length ? <Empty>{t('billing.no_orders')}</Empty> :
          <div className="table-wrap"><table><thead><tr><th>{t('billing.order')}</th><th>{t('billing.product')}</th><th>{t('common.amount')}</th><th>{t('common.status')}</th><th>{t('common.date')}</th><th></th></tr></thead><tbody>
            {orders.data.map(o => <tr key={o.id}><td>#{o.id}</td><td>{o.product_name}{o.auto && <> <Badge kind="info">{t('pay.auto_' + o.auto)}</Badge></>}</td>
              <td>{money(o.amount, o.currency)}{o.pay_amount && <div className="small muted">{o.pay_amount}</div>}</td>
              <td><Badge kind={o.status === 'paid' ? 'ok' : o.status === 'pending' ? 'warn' : 'muted'}>{t('billing.st_' + o.status)}</Badge></td>
              <td>{fmtDate(o.paid_at || o.created_at)}</td>
              <td>{o.pay && <button className="small" onClick={() => start({ ...o.pay, order_id: o.id })}>{t('pay.resume')}</button>}</td></tr>)}
          </tbody></table></div>}
      </div>
      <Postpaid verified={!!verified} />
      {choose && <Modal title={t('pay.choose')} onClose={() => setChoose(null)}>
        <div><b>{choose.product.name}</b> · {money(choose.product.price, choose.product.currency)}</div>
        {choose.list.length === 0 && <div className="alert info">{t('pay.no_method')}</div>}
        {choose.list.map((c: any) => <button key={c.id} className="pay-option" onClick={() => buy(choose.product, c)}>
          <span>{channelName(c)}</span><b>{quoteText(quoteOf(c, choose.product)!)}</b></button>)}
        <RateNote quotes={choose.list.map((c: any) => quoteOf(c, choose.product)!)} from={choose.product.currency} />
      </Modal>}
      {pay?.qr && <Modal title={t('pay.scan')} onClose={() => setPay(null)}><QR text={pay.qr} /><p className="small muted">{t('pay.checking')}</p></Modal>}
      {pay?.instructions && <Modal title={t('pay.manual_title')} onClose={() => setPay(null)}><div className="pay-text">{pay.instructions}</div></Modal>}
    </div>
  )
}

function QR({ text }: { text: string }) {
  const q = qrcode(0, 'M'); q.addData(text); q.make()
  return <div className="qr" dangerouslySetInnerHTML={{ __html: q.createSvgTag({ cellSize: 5, margin: 2, scalable: true }) }} />
}

// polls one order after the customer comes back from the payment page
function OrderWatch({ id, onDone }: { id: number; onDone: () => void }) {
  const [o, setO] = useState<any>(null)
  const [n, setN] = useState(0)
  const done = o && o.status !== 'pending'
  useEffect(() => { setO(null); setN(0) }, [id])
  useEffect(() => {
    if (done || n > 60) return
    const h = setTimeout(async () => {
      try { const r = await get('/billing/orders/' + id); setO(r); if (r.status !== 'pending') onDone() } catch { /* try again */ }
      setN(n + 1)
    }, n === 0 ? 300 : n < 20 ? 3000 : 10000)
    return () => clearTimeout(h)
  }, [id, n, done]) // eslint-disable-line
  if (done) return <div className={'alert ' + (o.status === 'paid' ? 'ok' : 'err')}>{t(o.status === 'paid' ? 'pay.done' : 'pay.failed')} (#{id})</div>
  return <div className="alert info">{t(n > 20 ? 'pay.still_pending' : 'pay.checking')} (#{id})</div>
}

function AutoBuy({ shop, verified, start, refresh }: { shop: any; verified: boolean; start: (p: any) => void; refresh: () => void }) {
  const toast = useToast()
  const { data, reload } = useLoad(() => get('/billing/autobuy'), [], 20000)
  const [f, setF] = useState<any>(null)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const s = data?.settings
  const auto: any[] = shop.channels.filter((c: any) => c.auto)
  if (!data || (!s && (!data.available || !auto.length || !shop.products.length))) return null
  const canEdit = data.available && auto.length > 0 && shop.products.length > 0
  const product = f && shop.products.find((p: any) => p.id === +f.product_id)
  const usable = product ? auto.filter(c => quoteOf(c, product)) : []
  const chan = usable.find(c => c.id === f?.channel) || usable[0]
  const q = chan && quoteOf(chan, product)
  const keeps = s && chan?.id === s.channel && (s.status === 'on' || (s.status === 'paused' && s.last_error === 'price_changed'))
  const open = () => {
    const p = shop.products.find((x: any) => x.id === s?.product_id) || shop.products[0]
    setErr(''); setF({ product_id: p.id, channel: s?.channel || auto[0].id, on_expiry: s ? s.on_expiry : true, on_low: s ? s.on_low : false, threshold_pct: s?.threshold_pct || 10, cap: s?.cap && s.currency === p.currency ? s.cap : Math.ceil(p.price * 2), accept: false })
  }
  const save = async () => {
    setErr(''); setBusy(true)
    try {
      const r = await post('/billing/autobuy', { ...f, product_id: +f.product_id, channel: chan?.id || '', cap: +f.cap, price: product.price, currency: product.currency, ...(q ? shown(q) : {}) })
      setF(null); reload()
      if (r.ok) toast(t('common.saved')); else start(r)
    } catch (e: any) { setErr(errText(e)); if (e.data?.code === 'price_changed') refresh() } finally { setBusy(false) }
  }
  const why = s?.last_error ? t('auto.err_' + (s.last_error === 'declined' && s.status === 'paused' ? 'declined_paused' : s.last_error)) : ''
  const pname = shop.products.find((x: any) => x.id === s?.product_id)?.name || '-'
  return (
    <div className="card">
      <div className="row between"><h3>{t('auto.title')}</h3>{s && <Badge kind={s.status === 'on' ? 'ok' : 'warn'}>{t('auto.' + s.status)}</Badge>}</div>
      <p className="muted small">{t('auto.desc')}</p>
      {why && <div className="alert warn">{why}</div>}
      {s && <table className="kv"><tbody>
        <tr><td>{t('auto.product')}</td><td>{pname}</td></tr>
        <tr><td>{t('auto.when')}</td><td>{s.on_expiry && <div>{t('auto.when_expiry')}</div>}{s.on_low && <div>{t('auto.when_low')} {s.threshold_pct}% {t('auto.of_product')}</div>}</td></tr>
        <tr><td>{t('auto.cap')}</td><td>{money(s.cap, s.currency)}{data.spent !== undefined && <> · {t('auto.spent', { usd: money(data.spent, s.currency) })}</>}</td></tr>
        {s.token_label && <tr><td>{t('pay.method')}</td><td>{s.token_label}</td></tr>}
      </tbody></table>}
      <div className="row gap-s">
        {canEdit && <button className={s ? '' : 'primary'} disabled={!verified} onClick={open}>{t(s ? 'auto.edit' : 'auto.setup')}</button>}
        {s && <button className="ghost danger" onClick={async () => { if (confirm(t('auto.off_confirm'))) { try { await post('/billing/autobuy/off'); reload() } catch (e) { toast(errText(e), 'err') } } }}>{t('auto.off')}</button>}
      </div>
      {f && product && <Modal title={t('auto.title')} onClose={() => setF(null)}>
        <Field label={t('auto.product')}><select value={f.product_id} onChange={e => { const p = shop.products.find((x: any) => x.id === +e.target.value); setF({ ...f, product_id: p.id, cap: Math.max(+f.cap || 0, Math.ceil(p.price)), accept: false }) }}>
          {shop.products.map((p: any) => <option key={p.id} value={p.id}>{p.name} · {money(p.price, p.currency)} · {t('billing.valid_for', { n: p.valid_days })}</option>)}</select></Field>
        <div className="field"><span className="field-label">{t('auto.when')}</span>
          <label className="check-line"><input type="checkbox" checked={f.on_expiry} onChange={e => setF({ ...f, on_expiry: e.target.checked, accept: false })} /><span>{t('auto.when_expiry')}</span></label>
          {product.token_quota > 0 && <label className="check-line"><input type="checkbox" checked={f.on_low} onChange={e => setF({ ...f, on_low: e.target.checked, accept: false })} /><span>{t('auto.when_low')}{' '}
            <select style={{ width: 'auto' }} value={f.threshold_pct} onChange={e => setF({ ...f, threshold_pct: +e.target.value, accept: false })}>{[5, 10, 20, 30].map(n => <option key={n} value={n}>{n}% ({fmtTok(product.token_quota * n / 100)})</option>)}</select> {t('auto.of_product')}</span></label>}
        </div>
        <Field label={t('auto.cap') + ` (${product.currency})`} hint={t('auto.cap_hint')}><input type="number" min={product.price} step={decimals(product.currency) ? 'any' : step(product.currency)} value={f.cap} onChange={e => setF({ ...f, cap: e.target.value, accept: false })} /></Field>
        {usable.length === 0 ? <div className="alert info">{t('pay.no_method')}</div> : <Field label={t('pay.method')}><select value={chan.id} onChange={e => setF({ ...f, channel: e.target.value, accept: false })}>
          {usable.map(c => <option key={c.id} value={c.id}>{channelName(c)} · {quoteText(quoteOf(c, product)!)}</option>)}</select></Field>}
        {chan && !keeps && <p className="small muted">{chan.id === 'stripe' ? t('auto.flow_setup') : t('auto.flow_purchase', { usd: quoteText(q!) })}</p>}
        <label className="check-line"><input type="checkbox" checked={f.accept} onChange={e => setF({ ...f, accept: e.target.checked })} /><span>{t('auto.consent', { usd: money(product.price, product.currency) + (q?.source ? ` (${quoteText(q)})` : ''), product: product.name, cap: money(+f.cap || 0, product.currency) })}{q?.source && ' ' + t('auto.consent_rate', { cur: q.currency })}</span></label>
        {q && <RateNote quotes={[q]} from={product.currency} />}
        <div className="small muted">{t('billing.legal_links')} <LegalLinks /></div>
        <ErrorBox error={err} />
        <button className="primary" disabled={!f.accept || !chan || busy} onClick={save}>{t('auto.save')}</button>
      </Modal>}
    </div>
  )
}

function Postpaid({ verified }: { verified: boolean }) {
  const toast = useToast()
  const portal = usePortal()
  const { data, reload } = useLoad(() => get('/billing/postpaid'), [])
  const stm = useLoad(() => get<any[]>('/billing/statements'), [])
  const [form, setForm] = useState<any>(null)
  const [err, setErr] = useState('')
  if (!data) return null
  const a = data.account
  const showForm = !a || a.status === 'rejected' || (a.status === 'pending' && !!form)
  const f = form || a || {}
  const set = (k: string) => (e: any) => setForm({ ...f, [k]: e.target ? e.target.value : e })
  const statusKind: Record<string, any> = { pending: 'warn', approved: 'ok', rejected: 'err', suspended: 'err' }
  return (
    <div className="card">
      <div className="row between"><h3>{t('billing.b2b_title')}</h3>{a && <Badge kind={statusKind[a.status]}>{t('billing.b2b_' + a.status)}</Badge>}</div>
      {!a && <p className="muted small">{t('billing.b2b_desc')}</p>}
      {a && <table className="kv"><tbody>
        <tr><td>{t('billing.company')}</td><td>{a.company} · {countryName(a.country)}</td></tr>
        {a.status === 'approved' && <>
          <tr><td>{t('billing.price')}</td><td>{t('billing.per_mtok', { usd: a.price_per_mtok ? money(a.price_per_mtok, a.currency, undefined, true) : money(data.default_price, data.default_currency, undefined, true) })}</td></tr>
          <tr><td>{t('billing.limit')}</td><td>{a.credit_limit > 0 ? money(a.credit_limit, a.currency) : t('common.unlimited')}</td></tr>
          <tr><td>{t('billing.this_month')}</td><td>{fmtTok(a.month_tokens)} tokens ≈ <b>{money(a.month_amount, a.currency)}</b></td></tr>
        </>}
        {a.review_note && <tr><td></td><td className="muted">{a.review_note}</td></tr>}
      </tbody></table>}
      {a?.status === 'pending' && !form && <p className="small muted">{t('billing.applied')} <a href="#" onClick={e => { e.preventDefault(); setForm({ ...a }) }}>{t('billing.resubmit')}</a></p>}
      {showForm && <form className="b2b-form" onSubmit={async e => {
        e.preventDefault(); setErr('')
        try { await post('/billing/postpaid', f); setForm(null); toast(t('billing.applied')); reload() } catch (e) { setErr(errText(e)) }
      }}>
        <div className="grid2">
          <Field label={t('billing.company')}><input value={f.company || ''} onChange={set('company')} required /></Field>
          <Field label={t('billing.hq_country')}><CountrySelect value={f.country || ''} onChange={set('country')} blocked={portal.blocked} /></Field>
          <Field label={t('billing.address')}><input value={f.address || ''} onChange={set('address')} required /></Field>
          <Field label={t('billing.invoice_no') + ' (' + t('common.optional') + ')'} hint={t('billing.invoice_hint')}><input value={f.invoice_no || ''} onChange={set('invoice_no')} /></Field>
          <Field label={t('billing.contact')}><input value={f.contact || ''} onChange={set('contact')} required /></Field>
          <Field label={t('billing.phone') + ' (' + t('common.optional') + ')'}><input value={f.phone || ''} onChange={set('phone')} /></Field>
          <Field label={t('billing.website') + ' (' + t('common.optional') + ')'}><input value={f.website || ''} onChange={set('website')} /></Field>
          <Field label={t('billing.volume') + ' (' + t('common.optional') + ')'}><input value={f.monthly_volume || ''} onChange={set('monthly_volume')} placeholder="e.g. 50M tokens" /></Field>
        </div>
        <Field label={t('billing.use_case')} hint={t('billing.use_case_hint')}><textarea rows={3} value={f.use_case || ''} onChange={set('use_case')} required /></Field>
        <ErrorBox error={err} />
        <button className="primary" disabled={!verified}>{a ? t('billing.resubmit') : t('billing.apply')}</button>
      </form>}
      {a && (a.status === 'approved' || a.status === 'suspended') && <>
        <h4>{t('billing.statements')}</h4>
        {!stm.data?.length ? <p className="muted small">{t('billing.no_statements')}</p> :
          <table><thead><tr><th>{t('billing.month')}</th><th>Tokens</th><th>{t('common.amount')}</th><th>{t('common.status')}</th></tr></thead><tbody>
            {stm.data.map(s => <tr key={s.month}><td>{s.month}</td><td>{fmtTok(s.tokens)}</td><td>{money(s.amount, s.currency)}</td>
              <td><Badge kind={s.status === 'paid' ? 'ok' : 'warn'}>{t('billing.st_' + s.status)}</Badge></td></tr>)}
          </tbody></table>}
      </>}
    </div>
  )
}
