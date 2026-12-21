import { useState } from 'react'
import { ApiError, post } from '../api'
import { Copy, Field, Modal } from '../ui'
import { TotpGate } from './Keys'

export default function SSHHarden({ dev, onClose }: { dev: any; onClose: (changed: boolean) => void }) {
  const [prep, setPrep] = useState<any>(null)
  const [needTotp, setNeedTotp] = useState(false)
  const [err, setErr] = useState('')
  const [user, setUser] = useState(dev.kind === 'local' ? 'root' : dev.username)
  const [port, setPort] = useState('')
  const [noPw, setNoPw] = useState(true)
  const [rootKey, setRootKey] = useState(true)
  const [saved, setSaved] = useState(false)
  const [busy, setBusy] = useState(false)
  const [res, setRes] = useState<any>(null)
  const start = async () => {
    setErr(''); setBusy(true)
    try { const p = await post(`/devices/${dev.id}/ssh-harden/prepare`); setPrep(p); setPort(String(p.sshd?.port || p.port || 22)) } catch (e: any) {
      if (e instanceof ApiError && e.status === 428) setNeedTotp(true); else setErr(e.message)
    }
    setBusy(false)
  }
  const download = () => {
    const b = new Blob([prep.private_key], { type: 'application/x-pem-file' })
    const a = document.createElement('a'); a.href = URL.createObjectURL(b); a.download = prep.file_name; a.click()
    setTimeout(() => URL.revokeObjectURL(a.href), 1000)
  }
  const host = prep?.host || location.hostname
  const cmd = prep ? `ssh -i ~/.ssh/${prep.file_name} -p ${port || 22} ${user}@${host}` : ''
  return (
    <Modal title={'SSH 加固 · ' + dev.name} onClose={() => onClose(!!res?.ok)} wide>
      {needTotp ? <TotpGate reason="修改 SSH 登录方式" onDone={() => { setNeedTotp(false); start() }} /> : !prep ? <>
        <p>把这台{dev.kind === 'local' ? '面板所在的服务器' : '设备'}的 SSH 改成<b>只允许密钥登录</b>，可以同时换一个端口。流程有自动保护：</p>
        <ol className="small">
          <li>生成一把新的 ed25519 登录密钥，你先下载保存私钥</li>
          <li>把公钥加入服务器，新旧端口同时监听，3 分钟内没有确认就自动还原</li>
          <li>面板用新密钥登录新端口成功后，才关闭密码登录和旧端口</li>
        </ol>
        <p className="small muted">需要谷歌验证器验证。改端口前请确认云厂商安全组已放行新端口。</p>
        {err && <div className="alert err">{err}</div>}
        <button className="primary" disabled={busy} onClick={start}>{busy ? '读取 SSH 配置…' : '开始'}</button>
      </> : res ? <>
        <div className={'alert ' + (res.ok ? 'ok' : 'err')}>{res.ok ? 'SSH 加固完成' : res.error}</div>
        <ul className="small">{res.steps?.map((s: string, i: number) => <li key={i}>{s}</li>)}</ul>
        {res.ok && <><p>以后这样登录：</p><pre className="log">{cmd}</pre><Copy text={cmd} />
          <p className="small muted">Windows 可以用 PowerShell 的 ssh 命令；用 PuTTY 时先用 PuTTYgen 把私钥转换成 .ppk。私钥只在刚才下载过一次，服务器上不保存{dev.kind === 'ssh' ? '（面板自己连接这台设备用的是加密保存的同一把密钥）' : ''}。</p></>}
        <button onClick={() => onClose(!!res.ok)}>关闭</button>
      </> : <>
        {prep.sshd && <p className="small">当前：端口 <code>{prep.sshd.port}</code>，密码登录 <code>{prep.sshd.passwordauthentication}</code>，root 登录 <code>{prep.sshd.permitrootlogin}</code></p>}
        <div className="card" style={{ background: 'var(--bg)' }}>
          <b>第 1 步：下载私钥</b>
          <div className="row gap-s" style={{ marginTop: 6 }}>
            <button className="primary" onClick={() => { download(); setSaved(true) }}>下载私钥 {prep.file_name}</button>
            <Copy text={prep.private_key} label="复制私钥" />
          </div>
          <p className="small muted">保存到电脑的 <code>~/.ssh/</code> 并执行 <code>chmod 600 ~/.ssh/{prep.file_name}</code>。关闭这个窗口后私钥不会再显示。</p>
          <label className="small"><input type="checkbox" checked={saved} onChange={e => setSaved(e.target.checked)} /> 我已经保存好私钥</label>
        </div>
        <div className="grid2">
          <Field label="登录用户" hint="公钥会加到这个用户的 authorized_keys"><input value={user} onChange={e => setUser(e.target.value)} /></Field>
          <Field label="SSH 端口" hint={prep.vast ? 'Vast.ai 实例不能改端口' : '不改就保持原样；建议 20000–60000 之间'}><input value={port} disabled={prep.vast} onChange={e => setPort(e.target.value.replace(/\D/g, ''))} /></Field>
        </div>
        <label className="small"><input type="checkbox" checked={noPw} onChange={e => setNoPw(e.target.checked)} /> 关闭密码登录（PasswordAuthentication no）</label><br />
        <label className="small"><input type="checkbox" checked={rootKey} onChange={e => setRootKey(e.target.checked)} /> root 只允许密钥登录（PermitRootLogin prohibit-password）</label>
        {err && <div className="alert err">{err}</div>}
        <div className="row gap-s" style={{ marginTop: 10 }}>
          <button className="primary" disabled={!saved || busy} onClick={async () => {
            setBusy(true); setErr('')
            try { setRes(await post(`/devices/${dev.id}/ssh-harden/apply`, { token: prep.token, user, new_port: +port, no_password: noPw, root_key_only: rootKey, downloaded: saved })) } catch (e: any) { setErr(e.message) }
            setBusy(false)
          }}>{busy ? '正在应用并验证…（最多约 1 分钟）' : '应用'}</button>
        </div>
      </>}
    </Modal>
  )
}
