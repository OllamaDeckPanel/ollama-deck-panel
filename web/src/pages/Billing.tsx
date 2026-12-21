import { useState } from 'react'
import { get, post } from '../api'
import { Badge, Empty, ErrorBox, Field, useLoad, useToast } from '../ui'
import { t, useLang, CountrySelect, countryName, errText, getLang } from '../i18n'
import { fmtTok } from './Home'
import { hashParams, LegalLinks, usePortal } from './Auth'

export const usd = (n: number) => new Intl.NumberFormat(getLang(), { style: 'currency', currency: 'USD' }).format(n || 0)
const fmtDate = (ts: number) => ts ? new Date(ts * 1000).toLocaleDateString(getLang()) : '-'

export default function Billing() {
  useLang()
  const shop = useLoad(() => get('/billing/shop'), [])
  const orders = useLoad(() => get<any[]>('/billing/orders'), [], 0)
  const acct = useLoad(() => get('/account'), [])
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(0)
  const q = hashParams()
  const verified = acct.data && (!acct.data.source || acct.data.email_verified)
  const buy = async (id: number) => {
    setErr(''); setBusy(id)
    try { const r = await post('/billing/checkout', { product_id: id }); location.href = r.url } catch (e) { setErr(errText(e)); setBusy(0) }
  }
  return (
    <div>
      <h1>{t('billing.title')}</h1>
      {q.get('paid') && <div className="alert ok">{t('billing.paid_notice')}</div>}
      {q.get('cancelled') && <div className="alert info">{t('billing.cancelled_notice')}</div>}
      {acct.data && !verified && <div className="alert warn">{t('billing.verify_first')}</div>}
      <ErrorBox error={err || shop.error} />
      <div className="card">
        <h3>{t('billing.buy_title')}</h3>
        <p className="muted small">{t('billing.buy_desc')}</p>
        {shop.data && !shop.data.stripe && <div className="alert info">{t('billing.pay_off')}</div>}
        {shop.data && (shop.data.products.length === 0 ? <Empty>{t('billing.no_products')}</Empty> :
          <div className="shop-grid">
            {shop.data.products.map((p: any) => <div key={p.id} className="shop-item">
              <div className="shop-name">{p.name}</div>
              {p.description && <div className="small muted">{p.description}</div>}
              <div className="shop-price">{usd(p.price_usd)}</div>
              <ul className="small">
                <li>{p.token_quota ? t('billing.tokens', { n: fmtTok(p.token_quota) }) : t('common.unlimited')}</li>
                {p.monthly_quota > 0 && <li>{t('billing.monthly', { n: fmtTok(p.monthly_quota) })}</li>}
                <li>{t('billing.valid_for', { n: p.valid_days })}</li>
              </ul>
              <button className="primary block" disabled={!shop.data.stripe || !verified || busy > 0} onClick={() => buy(p.id)}>{busy === p.id ? t('billing.redirecting') : t('billing.buy')}</button>
            </div>)}
          </div>)}
        <div className="small muted billing-legal">{t('billing.legal_links')} <LegalLinks /></div>
      </div>
      <div className="card">
        <h3>{t('billing.orders')}</h3>
        {!orders.data?.length ? <Empty>{t('billing.no_orders')}</Empty> :
          <div className="table-wrap"><table><thead><tr><th>{t('billing.order')}</th><th>{t('billing.product')}</th><th>{t('common.amount')}</th><th>{t('common.status')}</th><th>{t('common.date')}</th></tr></thead><tbody>
            {orders.data.map(o => <tr key={o.id}><td>#{o.id}</td><td>{o.product_name}</td><td>{usd(o.amount_usd)}</td>
              <td><Badge kind={o.status === 'paid' ? 'ok' : o.status === 'pending' ? 'warn' : 'muted'}>{t('billing.st_' + o.status)}</Badge></td>
              <td>{fmtDate(o.paid_at || o.created_at)}</td></tr>)}
          </tbody></table></div>}
      </div>
      <Postpaid verified={!!verified} />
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
          <tr><td>{t('billing.price')}</td><td>{t('billing.per_mtok', { usd: usd(a.price_per_mtok || data.default_price) })}</td></tr>
          <tr><td>{t('billing.limit')}</td><td>{a.credit_limit_usd > 0 ? usd(a.credit_limit_usd) : t('common.unlimited')}</td></tr>
          <tr><td>{t('billing.this_month')}</td><td>{fmtTok(a.month_tokens)} tokens ≈ <b>{usd(a.month_usd)}</b></td></tr>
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
            {stm.data.map(s => <tr key={s.month}><td>{s.month}</td><td>{fmtTok(s.tokens)}</td><td>{usd(s.amount_usd)}</td>
              <td><Badge kind={s.status === 'paid' ? 'ok' : 'warn'}>{t('billing.st_' + s.status)}</Badge></td></tr>)}
          </tbody></table>}
      </>}
    </div>
  )
}
