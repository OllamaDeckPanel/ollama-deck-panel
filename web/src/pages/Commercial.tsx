import type React from 'react'
import { useEffect, useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'
import { useHashTab } from '../SettingsSearch'
import { countryName } from '../i18n'
import { fmtTok } from './Home'
import PayFiles from './PayFiles'
import Currency from './Currency'
import { amount, curName, fmtRate, step } from '../money'

const TABS = [
  ['settings', '基本设置'], ['currency', '货币与汇率'], ['login', '登录方式'], ['pay', 'Stripe 与邮件'], ['channels', '支付渠道'], ['b2b', '企业审核'], ['orders', '订单'],
  ['statements', '月结账单'], ['licenses', '商用模型'], ['customers', '客户'], ['legal', '法律文本'],
] as const

export default function Commercial() {
  const [tab, setTab] = useHashTab(TABS.map(x => x[0]))
  return (
    <div>
      <h1>商用设置</h1>
      <div className="tabs">{TABS.map(([k, l]) => <button key={k} className={tab === k ? 'active' : ''} onClick={() => setTab(k)}>{l}</button>)}</div>
      {(tab === 'settings' || tab === 'login' || tab === 'pay') && <PortalSettings part={tab} />}
      {tab === 'currency' && <Currency />}
      {tab === 'channels' && <PayFiles />}
      {tab === 'b2b' && <B2B />}
      {tab === 'orders' && <Orders />}
      {tab === 'statements' && <Statements />}
      {tab === 'licenses' && <Licenses />}
      {tab === 'customers' && <Customers />}
      {tab === 'legal' && <LegalEditor />}
    </div>
  )
}

function PortalSettings({ part }: { part: string }) {
  const toast = useToast()
  const { data, error, reload } = useLoad(() => get('/admin/portal'), [])
  const products = useLoad(() => get('/products'), [])
  const lic = useLoad(() => get('/admin/licenses'), [])
  const cur = useLoad(() => get('/admin/currency'), [])
  const [c, setC] = useState<any>(null)
  const [err, setErr] = useState('')
  const [testTo, setTestTo] = useState('')
  const [trialMode, setTrialMode] = useState('none')
  useEffect(() => { if (data) setC({ ...data, blocked_text: (data.blocked_countries || []).join(' ') }); if (data) setTrialMode(data.trial_tokens > 0 ? 'tokens' : data.trial_product_id > 0 ? 'product' : 'none') }, [data])
  if (!c) return <ErrorBox error={error} />
  const set = (path: string, v: any) => {
    const n = structuredClone(c); const ks = path.split('.'); let o = n
    for (const k of ks.slice(0, -1)) o = o[k] = o[k] || {}
    o[ks[ks.length - 1]] = v; setC(n)
  }
  const save = async () => {
    setErr('')
    try {
      await put('/admin/portal', { ...c, blocked_countries: c.blocked_text.split(/[\s,，]+/).filter(Boolean) })
      toast('已保存'); reload()
    } catch (e: any) { setErr(e.message) }
  }
  const secret = (has: boolean, key: string, label: string) => (
    <Field label={label} hint={has ? '已保存（留空保持不变，填 - 清除）' : '未设置'}>
      <input type="password" value={c[key] || ''} onChange={e => set(key, e.target.value)} placeholder={has ? '••••••••' : ''} autoComplete="off" />
    </Field>
  )
  // status of what is saved on the server (not the unsaved form): each integration only switches on once it is complete
  const live = (missing: (string | false)[], on: boolean) => {
    const m = missing.filter(Boolean)
    return on && !m.length ? <Badge kind="ok">已生效</Badge> : <Badge kind="muted">{!on ? '未启用' : '未生效：缺少' + m.join('、')}</Badge>
  }
  const provLive = (id: string) => live([!data[id]?.client_id && 'Client ID', !data[id + '_secret'] && 'Secret'], !!data[id]?.enabled)
  const prov = (id: string, name: string, help: React.ReactNode) => (
    <div className="sub-card" key={id}>
      <div className="row between"><span><b>{name}</b> {provLive(id)}</span><label className="small"><input type="checkbox" checked={!!c[id]?.enabled} onChange={e => set(id + '.enabled', e.target.checked)} /> 启用</label></div>
      <div className="small muted">{help}</div>
      <div className="oauth-callback small"><span>回调地址</span><Copy text={c.callback_base + id + '/callback'} /><code>{c.callback_base}{id}/callback</code></div>
      <Field label="Client ID / Channel ID"><input value={c[id]?.client_id || ''} onChange={e => set(id + '.client_id', e.target.value)} /></Field>
      {secret(c[id + '_secret'], id + '_secret_new', 'Client Secret / Channel Secret')}
    </div>
  )
  return (
    <div>
      {part === 'settings' && <div className="card">
        <h3>用户端</h3>
        <label className="check-line"><input type="checkbox" checked={c.signup_enabled} onChange={e => set('signup_enabled', e.target.checked)} /><span><b>开放注册</b>（关闭时只有管理员创建的用户能登录；已注册的客户不受影响）</span></label>
        <label className="check-line"><input type="checkbox" checked={c.email_signup} onChange={e => set('email_signup', e.target.checked)} /><span>允许邮箱注册（需要先配置邮件，否则只显示第三方登录）</span></label>
        <Field label="对外地址" hint="邮件链接和第三方登录回调用的地址，例如 https://ai.example.com 。留空时用当前访问的地址。后台和用户端分离后必须是用户端域名，会自动填好。"><input value={c.public_url} onChange={e => set('public_url', e.target.value)} placeholder="https://" /></Field>
        <Field label="禁止的国家 / 地区（ISO 代码，空格分隔）" hint={<>默认 CN（暂不面向中国大陆）以及受全面制裁的 CU IR KP SY。注册、第三方登录、购买、企业申请都会检查用户选择的国家和 Cloudflare 识别的访问国家。当前：{c.blocked_text.split(/\s+/).filter(Boolean).map((x: string) => countryName(x.toUpperCase(), 'zh-CN')).join('、')}</>}>
          <input value={c.blocked_text} onChange={e => set('blocked_text', e.target.value)} />
        </Field>
        <Field label="条款版本" hint="修改法律文本后把版本号加 1，已注册的客户下次登录时需要重新同意。"><input value={c.terms_version} onChange={e => set('terms_version', e.target.value)} style={{ width: 120 }} /></Field>
        <div className="sub-card">
          <b>新用户测试额度</b>
          <div className="small muted">自助注册的用户在邮箱验证通过后自动到账，每个用户只送一次。改动只影响之后的新用户。</div>
          <label className="small">赠送方式 <select value={trialMode} onChange={e => { const m = e.target.value; setTrialMode(m); setC({ ...c, trial_tokens: m === 'tokens' ? (c.trial_tokens || 100000) : 0, trial_days: c.trial_days || 30, trial_product_id: m === 'product' ? (products.data?.products?.[0]?.id || 0) : 0 }) }}>
            <option value="none">不赠送</option><option value="tokens">指定 Token 数量</option><option value="product">赠送一个商品</option></select></label>
          {trialMode === 'tokens' && <div className="grid2">
            <Field label="赠送数量（Token）" hint={`${fmtTok(c.trial_tokens)} tokens（输入和输出合计）`}><input type="number" min={1} step={10000} value={c.trial_tokens || ''} onChange={e => set('trial_tokens', Math.round(+e.target.value))} /></Field>
            <Field label="有效期（天）" hint="1–180 天，到期未用完作废"><input type="number" min={1} max={180} value={c.trial_days || ''} onChange={e => set('trial_days', Math.round(+e.target.value))} /></Field>
          </div>}
          {trialMode === 'product' && <select value={c.trial_product_id || 0} onChange={e => set('trial_product_id', +e.target.value)}>
            {!products.data?.products?.length && <option value={0}>还没有商品</option>}{(products.data?.products || []).map((p: any) => <option key={p.id} value={p.id}>{p.name}</option>)}
          </select>}
          {trialMode !== 'none' && <label className="check-line"><input type="checkbox" checked={!!c.trial_admin_users} onChange={e => set('trial_admin_users', e.target.checked)} /><span>管理员在「用户」里手动新建的普通用户也赠送（注意：送了额度的用户用完或到期后就不能再调用，直到开通套餐）</span></label>}
        </div>
        <label className="check-line"><input type="checkbox" checked={c.commercial_only} onChange={e => set('commercial_only', e.target.checked)} /><span><b>只向普通用户开放可商用模型</b>：只有在“商用模型”里标记为可商用的模型才会出现在用户的模型列表、对话和 API 里（管理员不受限）。</span></label>
        {c.commercial_only && lic.data?.unlicensed.length > 0 && <div className="alert warn small">有 {lic.data.unlicensed.length} 个已安装的模型没有登记为可商用，打开这个开关时普通用户看不到它们：{lic.data.unlicensed.map((x: any) => x.name).join('、')}。<a href="#/commercial?tab=licenses">去登记</a></div>}
        <Field label={`月结默认单价（${curName(c.postpaid_currency)} / 100 万 tokens）`} hint="审核通过的企业账户没有单独设置单价时用这个。"><input type="number" min={0} step="any" value={c.postpaid_price} onChange={e => set('postpaid_price', +e.target.value)} style={{ width: 160 }} /></Field>
      </div>}
      {part === 'login' && <div className="card">
        <h3>第三方登录</h3>
        <p className="muted small">每个登录方式单独开关：勾选“启用”并保存 Client ID 和 Secret 后，登录页才会出现对应按钮，没配好的不会显示，也不影响其他方式。只申请最基本的权限（用户 ID、邮箱、名字）。第一次登录会自动注册；同一邮箱已有账号时，只有双方邮箱都已验证才会自动合并，否则要求用户先用密码登录再绑定。</p>
        <div className="oauth-grid">
          {prov('google', 'Google', <>在 Google Cloud Console 创建 OAuth 客户端（Web 应用），作用域 openid email profile；上线前完成品牌验证。</>)}
          {prov('github', 'GitHub', <>在 GitHub Settings → Developer settings → OAuth Apps 新建应用。</>)}
          {prov('line', 'LINE', <>在 LINE Developers 新建 LINE Login 渠道，并单独申请“OpenID Connect · email”权限（需提交隐私政策截图），否则拿不到邮箱。</>)}
        </div>
      </div>}
      {part === 'pay' && <>
        <div className="card">
          <h3>Stripe 在线支付 {live([!data.stripe_secret && 'Secret key', !data.stripe_webhook && 'Webhook secret'], !!data.stripe?.enabled)}</h3>
          <p className="muted small">Secret key 和 Webhook secret 都保存后才会对客户显示“在线购买”，避免付了款却收不到到账通知。只有有效期 1–180 天、价格大于 0 的上架商品可以在线购买（预付额度不超过 6 个月）。卡号等支付信息只在 Stripe 处理，不经过本服务器。</p>
          <label className="check-line"><input type="checkbox" checked={!!c.stripe?.enabled} onChange={e => set('stripe.enabled', e.target.checked)} /><span>启用在线支付</span></label>
          <div className="grid2">
            {secret(c.stripe_secret, 'stripe_secret_new', 'Secret key（sk_live_… 或 sk_test_…，建议用受限密钥）')}
            {secret(c.stripe_webhook, 'stripe_webhook_new', 'Webhook signing secret（whsec_…）')}
            <Field label="收款货币" hint={<>和基础货币不同时，按市场汇率自动换算后收款。<a href="#/commercial?tab=currency">货币与汇率</a></>}><select value={c.stripe?.currency || ''} onChange={e => set('stripe.currency', e.target.value)}>
              <option value="">和基础货币相同（{cur.data?.base || '…'}）</option>{(cur.data?.currencies || []).map((x: any) => <option key={x.code} value={x.code}>{curName(x.code)}</option>)}</select></Field>
          </div>
          <div className="small wrap-code">Webhook 地址：<code>{c.webhook_url}</code> <Copy text={c.webhook_url} /> · 事件选 <code>checkout.session.completed</code>、<code>checkout.session.async_payment_succeeded</code>、<code>checkout.session.async_payment_failed</code>、<code>checkout.session.expired</code>；开放自动购买时再加 <code>payment_intent.succeeded</code>、<code>payment_intent.payment_failed</code></div>
        </div>
        <div className="card">
          <h3>自动购买 {data.auto_buy ? <Badge kind="ok">已开放</Badge> : <Badge kind="muted">未开放</Badge>}</h3>
          <label className="check-line"><input type="checkbox" checked={!!c.auto_buy} onChange={e => set('auto_buy', e.target.checked)} /><span>允许客户开启自动购买（到期自动续费、额度快用完自动充值）</span></label>
          <p className="muted small">默认关闭。只有客户自己选好商品、时机和每月上限，勾选同意并保存支付方式后才会扣款。商品的价格或额度改变后会自动暂停，等客户重新同意。支持 Stripe（信用卡），以及写了 charge 的支付文件。开放前请先在法律文本里写明自动扣款的条件和取消方法，并配置好邮件，否则客户收不到扣款通知。关闭这个开关会停止所有自动扣款。Stripe 用受限密钥时，需要 Checkout Sessions、PaymentIntents、PaymentMethods 的写权限和 SetupIntents 的读权限。</p>
        </div>
        <div className="card">
          <h3>邮件（SMTP） {live([!data.smtp?.host && '服务器', !data.smtp?.from && '发件人'], true)}</h3>
          <p className="muted small">用于注册验证和找回密码。没配置时，登录页不显示“忘记密码”，邮箱注册也会自动关闭（只保留第三方登录）。端口 465 走 TLS，其他端口自动 STARTTLS。</p>
          <div className="grid2">
            <Field label="服务器"><input value={c.smtp?.host || ''} onChange={e => set('smtp.host', e.target.value)} placeholder="smtp.example.com" /></Field>
            <Field label="端口"><input type="number" value={c.smtp?.port || 587} onChange={e => set('smtp.port', +e.target.value)} /></Field>
            <Field label="用户名"><input value={c.smtp?.user || ''} onChange={e => set('smtp.user', e.target.value)} autoComplete="off" /></Field>
            {secret(c.smtp_pass, 'smtp_pass_new', '密码')}
            <Field label="发件人" hint="例如 OllamaDeck <noreply@example.com>"><input value={c.smtp?.from || ''} onChange={e => set('smtp.from', e.target.value)} /></Field>
          </div>
          <div className="row gap-s wrap"><input value={testTo} onChange={e => setTestTo(e.target.value)} placeholder="测试收件邮箱" style={{ width: 240 }} />
            <button onClick={async () => { try { await post('/admin/portal/test-mail', { to: testTo }); toast('测试邮件已发送') } catch (e: any) { toast(e.message, 'err') } }}>发送测试邮件（先保存）</button></div>
        </div>
      </>}
      <ErrorBox error={err} />
      <button className="primary" onClick={save}>保存</button>
    </div>
  )
}

function B2B() {
  const toast = useToast()
  const { data, error, reload } = useLoad(() => get('/admin/billing-accounts'), [])
  const [edit, setEdit] = useState<any>(null)
  if (!data) return <ErrorBox error={error} />
  const kind: Record<string, any> = { pending: 'warn', approved: 'ok', rejected: 'muted', suspended: 'err' }
  const label: Record<string, string> = { pending: '待审核', approved: '已开通', rejected: '已拒绝', suspended: '已暂停' }
  return (
    <div className="card">
      <p className="muted small">企业客户申请月结（后付费）。审核时核对公司是否真实存在、总部所在国（受出口管制或制裁的国家不要开通）、用途是否合规。开通后按月统计用量，单价默认 {amount(data.default_price, data.default_currency, true)} / 100 万 tokens。</p>
      {data.accounts.length === 0 ? <Empty>还没有企业申请</Empty> :
        <div className="table-wrap"><table><thead><tr><th>公司</th><th>账号</th><th>国家</th><th>状态</th><th>本月</th><th>上限</th><th>提交时间</th><th></th></tr></thead><tbody>
          {data.accounts.map((a: any) => <tr key={a.id}>
            <td><b>{a.company}</b>{a.invoice_no && <div className="small muted">{a.invoice_no}</div>}</td><td className="small">{a.username}</td>
            <td>{countryName(a.country, 'zh-CN')}</td><td><Badge kind={kind[a.status]}>{label[a.status]}</Badge></td>
            <td className="small">{fmtTok(a.month_tokens)} · {amount(a.month_amount, a.currency)}</td><td className="small">{a.credit_limit > 0 ? amount(a.credit_limit, a.currency) : '不限'}</td>
            <td className="small">{fmtTime(a.updated_at)}</td>
            <td><button className="small" onClick={() => setEdit(a)}>审核 / 调整</button></td>
          </tr>)}
        </tbody></table></div>}
      {edit && <Modal title={'企业账户 · ' + edit.company} wide onClose={() => setEdit(null)}>
        <table className="kv"><tbody>
          {[['账号', edit.username], ['公司', edit.company], ['总部所在国', countryName(edit.country, 'zh-CN') + ' (' + edit.country + ')'], ['地址', edit.address], ['登记号', edit.invoice_no], ['联系人', edit.contact],
            ['电话', edit.phone], ['网站', edit.website], ['预计用量', edit.monthly_volume], ['用途', edit.use_case]].map(([k, v]) => <tr key={k}><td>{k}</td><td style={{ whiteSpace: 'pre-wrap' }}>{v || '-'}</td></tr>)}
          {edit.reviewed_by && <tr><td>上次审核</td><td>{edit.reviewed_by} · {fmtTime(edit.reviewed_at)}</td></tr>}
        </tbody></table>
        <div className="grid3">
          <Field label="状态"><select value={edit.status} onChange={e => setEdit({ ...edit, status: e.target.value })}>
            {Object.entries(label).map(([k, l]) => <option key={k} value={k}>{l}</option>)}</select></Field>
          <Field label={`每月上限（${curName(edit.currency)}，0 = 不限）`}><input type="number" min={0} step={step(edit.currency)} value={edit.credit_limit} onChange={e => setEdit({ ...edit, credit_limit: +e.target.value })} /></Field>
          <Field label={`单价（${curName(edit.currency)} / 100 万 tokens，0 = 默认）`}><input type="number" min={0} step="any" value={edit.price_per_mtok} onChange={e => setEdit({ ...edit, price_per_mtok: +e.target.value })} /></Field>
        </div>
        <Field label="给客户的说明（客户可见）"><textarea rows={2} value={edit.review_note} onChange={e => setEdit({ ...edit, review_note: e.target.value })} /></Field>
        <button className="primary" onClick={async () => {
          try { await put('/admin/billing-accounts/' + edit.id, { status: edit.status, credit_limit: edit.credit_limit, price_per_mtok: edit.price_per_mtok, currency: edit.currency, review_note: edit.review_note }); toast('已保存'); setEdit(null); reload() } catch (e: any) { toast(e.message, 'err') }
        }}>保存</button>
      </Modal>}
    </div>
  )
}

function Orders() {
  const toast = useToast()
  const { data, error, reload } = useLoad(() => get<any[]>('/admin/orders'), [])
  if (!data) return <ErrorBox error={error} />
  const kind: Record<string, any> = { pending: 'warn', paid: 'ok', failed: 'muted', refunded: 'muted' }
  const label: Record<string, string> = { pending: '待支付', paid: '已支付', failed: '失败 / 过期', refunded: '已退款' }
  const paid = data.filter(o => o.status === 'paid')
  const sums: Record<string, number> = {}
  for (const o of paid) sums[o.currency] = (sums[o.currency] || 0) + o.amount
  const totals = Object.entries(sums).map(([c, n]) => amount(n, c)).join(' + ')
  return (
    <div className="card">
      <p className="muted small">已支付 {paid.length} 单，共 {totals || '0'}。退款请在对应的支付平台后台操作，再到“商品套餐”里调整或结束对应的用户套餐。</p>
      {data.length === 0 ? <Empty>还没有订单</Empty> :
        <div className="table-wrap"><table><thead><tr><th>#</th><th>用户</th><th>商品</th><th>金额</th><th>支付方式</th><th>国家</th><th>状态</th><th>时间</th><th></th></tr></thead><tbody>
          {data.map(o => <tr key={o.id}><td>{o.id}</td><td className="small">{o.username}</td><td>{o.product_name}</td><td>{amount(o.amount, o.currency)}{o.pay_amount && <div className="small muted">收款 {o.pay_amount}{o.fx_rate > 0 && <> · 1 {o.currency} = {fmtRate(o.fx_rate)}</>}</div>}</td><td className="small">{o.provider.replace(/^file:/, '')}{o.auto && <> <Badge kind="info">{o.auto === 'expiry' ? '自动续费' : '自动充值'}</Badge></>}{o.pay_no && <div className="muted">{o.pay_no}</div>}</td><td>{o.country}</td>
            <td><Badge kind={kind[o.status]}>{label[o.status] || o.status}</Badge></td><td className="small">{fmtTime(o.paid_at || o.created_at)}</td>
            <td>{o.status === 'pending' && <button className="small ghost" onClick={async () => {
              if (!confirm(`确认已收到订单 #${o.id} 的款项（${o.pay_amount || amount(o.amount, o.currency)}）？会立即给用户开通。`)) return
              try { await post(`/admin/orders/${o.id}/paid`); toast('已开通'); reload() } catch (e: any) { toast(e.message, 'err') }
            }}>标记已付款</button>}</td></tr>)}
        </tbody></table></div>}
    </div>
  )
}

function Statements() {
  const toast = useToast()
  const last = new Date(); last.setDate(1); last.setMonth(last.getMonth() - 1)
  const [month, setMonth] = useState(`${last.getFullYear()}-${String(last.getMonth() + 1).padStart(2, '0')}`)
  const { data, error, reload } = useLoad(() => get('/admin/statements?month=' + month), [month])
  const mark = async (l: any, status: string) => {
    try { await post('/admin/statements', { account_id: l.account.id, month, status, tokens: l.tokens, amount: l.amount, currency: l.account.currency }); toast('已记录'); reload() } catch (e: any) { toast(e.message, 'err') }
  }
  return (
    <div className="card">
      <div className="row gap-s"><span>月份</span><input type="month" value={month} onChange={e => setMonth(e.target.value)} style={{ width: 180 }} /></div>
      <p className="muted small">按月统计已开通月结的企业用量和金额。开好发票（适格请求书）后点“已开票”，收到款项后点“已收款”。客户能在自己的账单页看到。</p>
      <ErrorBox error={error} />
      {data && (data.lines.length === 0 ? <Empty>没有月结客户</Empty> :
        <table><thead><tr><th>公司</th><th>登记号</th><th>Tokens</th><th>金额</th><th>状态</th><th></th></tr></thead><tbody>
          {data.lines.map((l: any) => <tr key={l.account.id}><td><b>{l.account.company}</b><div className="small muted">{l.account.username}</div></td><td className="small">{l.account.invoice_no || '-'}</td>
            <td>{fmtTok(l.tokens)}</td><td><b>{amount(l.amount, l.account.currency)}</b>{l.status && (l.issued !== l.amount || l.issued_currency !== l.account.currency) && <div className="small muted">开票金额 {amount(l.issued, l.issued_currency)}</div>}</td>
            <td>{l.status === 'paid' ? <Badge kind="ok">已收款</Badge> : l.status === 'issued' ? <Badge kind="warn">已开票</Badge> : <Badge kind="muted">未开票</Badge>}</td>
            <td><div className="row gap-s">{!l.status && <button className="small" onClick={() => mark(l, 'issued')}>已开票</button>}
              {l.status !== 'paid' && <button className="small ghost" onClick={() => mark(l, 'paid')}>已收款</button>}</div></td></tr>)}
        </tbody></table>)}
    </div>
  )
}

function Licenses() {
  const toast = useToast()
  const { data, error, reload } = useLoad(() => get('/admin/licenses'), [])
  const [edit, setEdit] = useState<any>(null)
  if (!data) return <ErrorBox error={error} />
  const allowAll = async () => {
    const names: string[] = data.unlicensed.map((x: any) => x.name)
    if (!confirm(`把这 ${names.length} 个模型都登记为可商用？\n\n${names.join('\n')}\n\n请先确认它们的许可证允许商用。登记后普通用户就能看到并调用。`)) return
    try {
      for (const n of names) await post('/admin/licenses', { pattern: n, commercial_ok: true })
      toast('已登记')
    } catch (e: any) { toast(e.message, 'err') }
    reload()
  }
  return (
    <div className="card">
      <div className="row between"><p className="muted small" style={{ margin: 0 }}>登记每个模型的许可证。打开“只向普通用户开放可商用模型”后，没登记或标记为不可商用的模型对普通用户隐藏。
        名称写法：<code>qwen3</code> 匹配所有 qwen3 的标签，<code>qwen2.5:7b</code> 只匹配这个标签，<code>hf.co/org/*</code> 匹配前缀。</p>
        <div className="row gap-s"><button onClick={async () => { const r = await post('/admin/licenses/seed'); toast(`已添加 ${r.added} 条`); reload() }}>导入常见模型</button>
          <button className="primary" onClick={() => setEdit({ commercial_ok: true })}>＋ 登记</button></div></div>
      {!data.commercial_only && <div className="alert warn small">“只向普通用户开放可商用模型”还没打开（在“基本设置”里），目前这个列表还不生效。</div>}
      {data.unlicensed.length > 0 && <div className="sub-card" style={{ margin: '12px 0' }}>
        <div className="row between wrap"><b>已安装但没有登记为可商用（{data.unlicensed.length}）</b><button className="small" onClick={allowAll}>全部登记为可商用</button></div>
        <div className="small muted">{data.commercial_only ? '普通用户现在看不到这些模型。' : '打开开关后，普通用户会看不到这些模型。'}确认许可证后点模型名登记。</div>
        <div className="row gap-s wrap">{data.unlicensed.map((x: any) => <button key={x.name} className="small ghost" onClick={() => setEdit({ pattern: x.name, commercial_ok: true })}>＋ {x.name}</button>)}</div>
      </div>}
      <p className="small muted">导入的条目只是起点：上架前请逐个打开许可链接确认条款，特别是 Llama、Gemma 这类带附加条件的许可。</p>
      {data.licenses.length === 0 ? <Empty>还没有登记</Empty> :
        <table><thead><tr><th>模型</th><th>许可证</th><th>可商用</th><th>备注</th><th></th></tr></thead><tbody>
          {data.licenses.map((l: any) => <tr key={l.id}><td><code>{l.pattern}</code></td><td>{l.url ? <a href={l.url} target="_blank" rel="noreferrer">{l.license || '链接'}</a> : l.license}</td>
            <td>{l.commercial_ok ? <Badge kind="ok">可商用</Badge> : <Badge kind="muted">不上架</Badge>}</td><td className="small muted">{l.note}</td>
            <td><div className="row gap-s"><button className="small ghost" onClick={() => setEdit(l)}>编辑</button>
              <button className="small ghost danger" onClick={async () => { if (confirm('删除 ' + l.pattern + '？')) { await del('/admin/licenses/' + l.id); reload() } }}>删除</button></div></td></tr>)}
        </tbody></table>}
      {edit && <Modal title="模型许可" onClose={() => setEdit(null)}>
        <Field label="模型名"><input value={edit.pattern || ''} onChange={e => setEdit({ ...edit, pattern: e.target.value })} placeholder="qwen3" disabled={!!edit.id} /></Field>
        <Field label="许可证"><input value={edit.license || ''} onChange={e => setEdit({ ...edit, license: e.target.value })} placeholder="Apache-2.0" /></Field>
        <Field label="许可链接"><input value={edit.url || ''} onChange={e => setEdit({ ...edit, url: e.target.value })} placeholder="https://" /></Field>
        <Field label="备注（只有管理员可见）"><input value={edit.note || ''} onChange={e => setEdit({ ...edit, note: e.target.value })} /></Field>
        <label className="check-line"><input type="checkbox" checked={!!edit.commercial_ok} onChange={e => setEdit({ ...edit, commercial_ok: e.target.checked })} /><span>允许商用托管（确认过许可条款）</span></label>
        <button className="primary" onClick={async () => { try { await post('/admin/licenses', edit); setEdit(null); reload() } catch (e: any) { toast(e.message, 'err') } }}>保存</button>
      </Modal>}
    </div>
  )
}

function Customers() {
  const { data, error } = useLoad(() => get<any[]>('/admin/customers'), [])
  if (!data) return <ErrorBox error={error} />
  const src: Record<string, string> = { email: '邮箱', google: 'Google', github: 'GitHub', line: 'LINE' }
  return (
    <div className="card">
      <p className="muted small">自助注册的客户（共 {data.length} 个）。停用、开通套餐、改权限仍在“用户”和“商品套餐”页面操作。</p>
      {data.length === 0 ? <Empty>还没有客户注册</Empty> :
        <div className="table-wrap"><table><thead><tr><th>账号</th><th>名字</th><th>来源</th><th>邮箱</th><th>国家</th><th>条款</th><th>企业</th><th>注册</th><th>最后登录</th></tr></thead><tbody>
          {data.map(c => <tr key={c.id}><td className="small">{c.username}{c.disabled && <> <Badge kind="err">停用</Badge></>}</td><td>{c.display_name}</td><td>{src[c.source] || c.source}</td>
            <td className="small">{c.email || '-'} {c.email && (c.email_verified ? <Badge kind="ok">已验证</Badge> : <Badge kind="warn">未验证</Badge>)}</td>
            <td>{c.country ? countryName(c.country, 'zh-CN') : '-'}</td><td className="small">{c.terms_at ? 'v' + c.terms_version : <Badge kind="warn">未同意</Badge>}</td>
            <td className="small">{c.b2b_status || '-'}</td><td className="small">{fmtTime(c.created_at)}</td><td className="small">{fmtTime(c.last_login_at)}</td></tr>)}
        </tbody></table></div>}
    </div>
  )
}

const LEGAL_KINDS = [['terms', '服务条款'], ['privacy', '隐私政策'], ['tokushoho', '特定商取引法表示'], ['aup', '可接受使用政策']] as const
const LEGAL_LANGS = [['ja', '日本語（正本）'], ['en', 'English'], ['zh-CN', '简体中文'], ['zh-TW', '繁體中文'], ['ko', '한국어']] as const

function LegalEditor() {
  const toast = useToast()
  const { data, reload } = useLoad(() => get('/admin/legal'), [])
  const [kind, setKind] = useState('terms')
  const [lang, setLang] = useState('ja')
  const [text, setText] = useState<string | null>(null)
  if (!data) return null
  const cur = text ?? (data[kind]?.[lang] || '')
  return (
    <div className="card">
      <p className="muted small">用 Markdown 编写，公开地址 <code>{location.origin}/#/legal/{kind}</code>。日文版为正本，其他语言显示“以日文为准”的提示；某个语言没写时自动显示日文或英文。内容请让律师审核。修改条款后记得在“基本设置”里把条款版本加 1。</p>
      <div className="row gap-s wrap">
        <select value={kind} onChange={e => { setKind(e.target.value); setText(null) }}>{LEGAL_KINDS.map(([k, l]) => <option key={k} value={k}>{l}{data[k] && Object.values(data[k]).some((v: any) => v?.trim()) ? ' ✓' : ''}</option>)}</select>
        <select value={lang} onChange={e => { setLang(e.target.value); setText(null) }}>{LEGAL_LANGS.map(([k, l]) => <option key={k} value={k}>{l}{data[kind]?.[k]?.trim() ? ' ✓' : ''}</option>)}</select>
        <a href={'#/legal/' + kind} target="_blank" rel="noopener" className="small">预览 →</a>
        {data._updated?.[kind] && <span className="small muted">更新于 {data._updated[kind]}</span>}
      </div>
      <textarea className="mono" rows={22} value={cur} onChange={e => setText(e.target.value)} style={{ marginTop: 10 }} />
      <button className="primary" disabled={text === null} onClick={async () => { await put('/admin/legal/' + kind, { lang, text: cur }); toast('已保存'); setText(null); reload() }}>保存</button>
    </div>
  )
}
