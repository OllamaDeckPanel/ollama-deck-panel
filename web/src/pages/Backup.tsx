import { useEffect, useState } from 'react'
import { ApiError, get, post, put, fmtBytes, fmtTime } from '../api'
import { Badge, Field, Modal, useLoad, useToast } from '../ui'
import { TotpGate } from './Keys'

export default function Backup() {
  const toast = useToast()
  const d = useLoad(() => get('/backup'), [])
  const [s, setS] = useState<any>(null)
  const [secret, setSecret] = useState('')
  const [pass, setPass] = useState('')
  const [busy, setBusy] = useState(false)
  const [remote, setRemote] = useState<any[] | null>(null)
  const [restore, setRestore] = useState<string | null>(null)
  const [exportOpen, setExportOpen] = useState(false)
  useEffect(() => { if (d.data) setS(d.data.settings) }, [d.data])
  if (!s) return null
  const save = async () => {
    try { await put('/backup', { ...s, secret, passphrase: pass }); setSecret(''); setPass(''); toast('已保存'); d.reload() } catch (e: any) { toast(e.message, 'err') }
  }
  return (
    <div className="card">
      <h3>数据库备份（Cloudflare R2）</h3>
      <p className="small muted">把所有数据（用户、密钥、设备、设置、对话、审计日志、套餐、订单、支付渠道、自动购买、第三方登录绑定、企业账户，以及解密这些数据用的主密钥）打包、压缩，再用你设置的密码加密（AES-256-GCM）后上传。R2 上只有密文，丢了密码就无法恢复。SQLite 和 PostgreSQL 都可以用，也能跨数据库恢复。</p>
      <div className="grid2">
        <Field label="Endpoint" hint="R2 → 概述 → S3 API，形如 https://<账户ID>.r2.cloudflarestorage.com"><input value={s.endpoint} onChange={e => setS({ ...s, endpoint: e.target.value })} placeholder="https://xxxx.r2.cloudflarestorage.com" /></Field>
        <Field label="Bucket"><input value={s.bucket} onChange={e => setS({ ...s, bucket: e.target.value })} /></Field>
        <Field label="Access Key ID" hint="R2 → 管理 API 令牌，权限选“对象读和写”，只授权这个 bucket"><input value={s.access_key} onChange={e => setS({ ...s, access_key: e.target.value })} /></Field>
        <Field label={'Secret Access Key' + (d.data.has_secret ? '（已保存，留空不改）' : '')}><input type="password" value={secret} onChange={e => setSecret(e.target.value)} /></Field>
        <Field label={'备份加密密码' + (d.data.has_pass ? '（已保存，留空不改）' : '')} hint="至少 10 位。请另外记在安全的地方，恢复到新服务器时需要它"><input type="password" value={pass} onChange={e => setPass(e.target.value)} /></Field>
        <Field label="目录前缀"><input value={s.prefix} onChange={e => setS({ ...s, prefix: e.target.value })} /></Field>
        <Field label="自动备份间隔（小时）"><input type="number" value={s.interval_h} onChange={e => setS({ ...s, interval_h: +e.target.value })} /></Field>
        <Field label="保留份数" hint="超出的旧备份会从 R2 删除；0 = 全部保留"><input type="number" value={s.keep} onChange={e => setS({ ...s, keep: +e.target.value })} /></Field>
      </div>
      <label className="small"><input type="checkbox" checked={s.enabled} onChange={e => setS({ ...s, enabled: e.target.checked })} /> 开启自动备份</label>{' '}
      <label className="small"><input type="checkbox" checked={s.include_logs} onChange={e => setS({ ...s, include_logs: e.target.checked })} /> 包含 API 请求日志（可能很大）</label>
      <div className="row gap-s" style={{ marginTop: 10 }}>
        <button className="primary" onClick={save}>保存</button>
        <button disabled={busy} onClick={async () => { setBusy(true); try { const r = await post('/backup/run'); toast('已备份 ' + fmtBytes(r.size)); d.reload() } catch (e: any) { toast(e.message, 'err') } setBusy(false) }}>{busy ? '备份中…' : '立即备份'}</button>
        <button className="ghost" onClick={async () => { try { setRemote(await get('/backup/remote')) } catch (e: any) { toast(e.message, 'err') } }}>查看 R2 上的备份 / 恢复</button>
        <button className="ghost" onClick={() => setExportOpen(true)}>下载加密备份到本地</button>
      </div>
      {remote && <table style={{ marginTop: 10 }}><thead><tr><th>文件</th><th>大小</th><th></th></tr></thead><tbody>
        {remote.map(o => <tr key={o.key}><td className="small mono">{o.key}</td><td>{fmtBytes(o.size)}</td><td className="row gap-s">
          <a className="small" href={'/panel/api/backup/download?key=' + encodeURIComponent(o.key)}>下载</a>
          <button className="small ghost danger" onClick={() => setRestore(o.key)}>恢复</button></td></tr>)}
        {!remote.length && <tr><td colSpan={3} className="muted">没有备份</td></tr>}
      </tbody></table>}
      <h4>备份记录</h4>
      <table><tbody>{d.data.history.slice(0, 10).map((h: any) => <tr key={h.id}>
        <td>{fmtTime(h.created_at)}</td><td>{h.status === 'ok' ? <Badge kind="ok">成功</Badge> : <Badge kind="err">失败</Badge>}</td>
        <td className="small">{h.status === 'ok' ? `${h.key} · ${fmtBytes(h.size)}` : h.error}</td><td className="small muted">{({ manual: '手动', schedule: '自动', 'before-restore': '恢复前' } as any)[h.by] || h.by}</td></tr>)}
        {!d.data.history.length && <tr><td className="muted">还没有备份</td></tr>}</tbody></table>
      {restore && <Restore objKey={restore} onClose={() => { setRestore(null); d.reload() }} />}
      {exportOpen && <Export onClose={() => setExportOpen(false)} />}
    </div>
  )
}

function Restore({ objKey, onClose }: { objKey: string; onClose: () => void }) {
  const [pass, setPass] = useState('')
  const [confirmTxt, setConfirm] = useState('')
  const [err, setErr] = useState('')
  const [needTotp, setNeedTotp] = useState(false)
  const [busy, setBusy] = useState(false)
  const [done, setDone] = useState<any>(null)
  const go = async () => {
    setBusy(true); setErr('')
    try { setDone(await post('/backup/restore', { key: objKey, passphrase: pass, confirm: confirmTxt })) } catch (e: any) {
      if (e instanceof ApiError && e.status === 428) setNeedTotp(true); else setErr(e.message)
    }
    setBusy(false)
  }
  return (
    <Modal title="从备份恢复" onClose={onClose}>
      {needTotp ? <TotpGate reason="恢复或导出备份" onDone={() => { setNeedTotp(false); go() }} /> : done ? <>
        <div className="alert ok">{done.message}</div>
        {done.notes?.map((n: string) => <div key={n} className="alert warn small">{n}</div>)}
        <button onClick={() => location.reload()}>重新登录</button>
      </> : <>
        <div className="alert warn small">会用 <code>{objKey}</code> 覆盖当前所有数据（用户、密钥、设备、设置、套餐、订单……）。恢复前会自动把当前数据再备份一份到 R2，可以随时恢复回来。</div>
        <Field label="备份加密密码" hint="留空使用已保存的密码"><input type="password" value={pass} onChange={e => setPass(e.target.value)} /></Field>
        <Field label="输入 RESTORE 确认"><input value={confirmTxt} onChange={e => setConfirm(e.target.value)} /></Field>
        {err && <div className="alert err">{err}</div>}
        <button className="danger" disabled={confirmTxt !== 'RESTORE' || busy} onClick={go}>{busy ? '恢复中…' : '恢复'}</button>
      </>}
    </Modal>
  )
}

function Export({ onClose }: { onClose: () => void }) {
  const [pass, setPass] = useState('')
  const [err, setErr] = useState('')
  const [needTotp, setNeedTotp] = useState(false)
  const go = async () => {
    setErr('')
    const res = await fetch('/panel/api/backup/export', { method: 'POST', headers: { 'X-OllamaDeck': '1', 'Content-Type': 'application/json' }, body: JSON.stringify({ passphrase: pass }) })
    if (res.status === 428) { setNeedTotp(true); return }
    if (!res.ok) { try { setErr((await res.json()).error) } catch { setErr(res.statusText) } return }
    const b = await res.blob()
    const a = document.createElement('a'); a.href = URL.createObjectURL(b)
    a.download = (res.headers.get('Content-Disposition') || '').split('filename=')[1] || 'ollamadeck.odkb'; a.click()
    onClose()
  }
  return (
    <Modal title="下载加密备份" onClose={onClose}>
      {needTotp ? <TotpGate reason="恢复或导出备份" onDone={() => { setNeedTotp(false); go() }} /> : <>
        <Field label="加密密码（至少 10 位）"><input type="password" value={pass} onChange={e => setPass(e.target.value)} /></Field>
        {err && <div className="alert err">{err}</div>}
        <button className="primary" disabled={pass.length < 10} onClick={go}>下载</button>
      </>}
    </Modal>
  )
}
