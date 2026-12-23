import { useEffect, useState } from 'react'
import { get, post, put, fmtBytes, fmtTime } from '../api'
import { Badge, ErrorBox, Field, useLoad, useToast } from '../ui'
import { useHashTab } from '../SettingsSearch'
import { Tasks } from './Models'
import { DeviceSelect, q, useDevicePick } from './SysCommon'

const lvl = (l: string) => l === 'high' ? <Badge kind="err">高危</Badge> : l === 'medium' ? <Badge kind="warn">注意</Badge> : <Badge kind="info">信息</Badge>

export default function Security() {
  const [tab, setTab] = useHashTab(['events', 'inspect', 'scan', 'attacks', 'models', 'guard'])
  const [dev, setDev, devs] = useDevicePick()
  return (
    <div>
      <div className="row between wrap"><h1>安全中心</h1>{tab !== 'events' && tab !== 'guard' && <DeviceSelect dev={dev} setDev={setDev} devs={devs} />}</div>
      <div className="tabs">
        <button className={tab === 'events' ? 'active' : ''} onClick={() => setTab('events')}>安全事件</button>
        <button className={tab === 'inspect' ? 'active' : ''} onClick={() => setTab('inspect')}>安全巡检</button>
        <button className={tab === 'scan' ? 'active' : ''} onClick={() => setTab('scan')}>木马 / 挖矿扫描</button>
        <button className={tab === 'attacks' ? 'active' : ''} onClick={() => setTab('attacks')}>攻击监控</button>
        <button className={tab === 'models' ? 'active' : ''} onClick={() => setTab('models')}>模型安全检查</button>
        <button className={tab === 'guard' ? 'active' : ''} onClick={() => setTab('guard')}>守护与预警</button>
      </div>
      {tab === 'events' && <Events />}
      {tab === 'inspect' && dev > 0 && <Inspect dev={dev} />}
      {tab === 'scan' && dev > 0 && <Scan dev={dev} />}
      {tab === 'attacks' && dev > 0 && <Attacks dev={dev} />}
      {tab === 'models' && dev > 0 && <ModelCheck dev={dev} />}
      {tab === 'guard' && <Guard />}
    </div>
  )
}

function Events() {
  const toast = useToast()
  const ev = useLoad(() => get('/sys/security/events'), [], 30000)
  const [showAcked, setShowAcked] = useState(false)
  const list: any[] = (ev.data || []).filter((e: any) => showAcked || !e.acked)
  const ack = async (body: any) => { try { await post('/sys/security/events/ack', body); ev.reload() } catch (e: any) { toast(e.message, 'err') } }
  return (
    <div className="card">
      <div className="row between wrap">
        <div className="small muted">守护服务定期扫描所有在线设备，发现的问题记录在这里，并按「守护与预警」里的设置推送到 Telegram。同一问题 24 小时内只记录一次。</div>
        <div className="row gap-s">
          <label className="small"><input type="checkbox" checked={showAcked} onChange={e => setShowAcked(e.target.checked)} /> 显示已处理</label>
          <button className="small" onClick={() => ack({ all: true })}>全部标为已处理</button>
          <button className="small ghost danger" onClick={() => confirm('删除所有已处理的事件？') && ack({ clear: true })}>清除已处理</button>
        </div>
      </div>
      <ErrorBox error={ev.error} />
      <div className="table-wrap"><table>
        <thead><tr><th>时间</th><th>设备</th><th>级别</th><th>事件</th><th>详情</th><th></th></tr></thead>
        <tbody>{list.map(e => (
          <tr key={e.id} style={{ opacity: e.acked ? 0.55 : 1 }}>
            <td className="small nowrap">{fmtTime(e.ts)}</td><td className="small">{e.device || '-'}</td><td>{lvl(e.level)}</td>
            <td><b>{e.title}</b><div className="muted small">{e.kind}</div></td>
            <td className="small" style={{ maxWidth: 480, wordBreak: 'break-all' }}>{e.detail}</td>
            <td>{!e.acked && <button className="ghost small" onClick={() => ack({ ids: [e.id] })}>已处理</button>}</td>
          </tr>
        ))}
          {!list.length && <tr><td colSpan={6} className="muted small">没有未处理的安全事件 ✓</td></tr>}
        </tbody>
      </table></div>
    </div>
  )
}

function Scan({ dev }: { dev: number }) {
  const toast = useToast()
  const [res, setRes] = useState<any>(null)
  const [busy, setBusy] = useState(false)
  const run = async () => {
    setBusy(true)
    try { setRes(await post(`/sys/security/scan?${q({ device: dev })}`)) } catch (e: any) { toast(e.message, 'err') } finally { setBusy(false) }
  }
  useEffect(() => { setRes(null) }, [dev])
  const f: any[] = res?.findings || []
  return (
    <div>
      <div className="card">
        <div className="row gap-s"><button className="primary" onClick={run} disabled={busy}>{busy ? '扫描中…（约 10–60 秒）' : '立即扫描这台设备'}</button>
          {res && <span className="small muted">发现 {f.filter(x => x.level === 'high').length} 个高危、{f.filter(x => x.level === 'medium').length} 个注意项；新记录 {res.new} 条事件</span>}</div>
        <p className="small muted">检查内容：已知挖矿程序名和矿池参数、连接矿池常用端口的进程、反弹 shell、从 /tmp /dev/shm 等临时目录运行的程序、程序文件已被删除的进程、长期高 CPU 的未知进程、crontab / rc.local / onstart.sh 里的可疑下载执行、/etc/ld.so.preload 劫持、可疑 systemd 服务、最近被改过的 SSH 公钥、对外开放的端口。</p>
        {res && !res.clamav && <div className="alert info small">这台设备没有安装 ClamAV。上面的检查针对挖矿和常见入侵手法；要扫描文件里的病毒特征，可以在设备上执行 <code>apt install -y clamav && freshclam && clamscan -ri /tmp /root /home</code>。</div>}
      </div>
      {res && <div className="card">
        <div className="table-wrap"><table>
          <thead><tr><th>级别</th><th>问题</th><th>详情</th></tr></thead>
          <tbody>{f.map((x, i) => <tr key={i}><td>{lvl(x.level)}</td><td><b>{x.title}</b></td><td className="small mono" style={{ wordBreak: 'break-all', maxWidth: 600 }}>{x.detail}</td></tr>)}
            {!f.length && <tr><td colSpan={3} className="muted">没有发现问题 ✓</td></tr>}</tbody>
        </table></div>
        <p className="muted small">「高危」不一定是入侵（例如你自己放在 /tmp 运行的程序），请结合进程页确认；确认是恶意程序后，到「进程」页强制结束，再到「文件」页删除程序文件，并检查 crontab 和 SSH 公钥，防止它被重新拉起。</p>
      </div>}
    </div>
  )
}

function Attacks({ dev }: { dev: number }) {
  const at = useLoad(() => get(`/sys/security/attacks?${q({ device: dev })}`), [dev])
  const api = useLoad(() => get('/sys/security/events'), [])
  const d = at.data
  const apiEv = (api.data || []).filter((e: any) => e.kind === 'api_abuse' || e.kind === 'panel_bruteforce')
  return (
    <div>
      <div className="card">
        <h3>SSH 登录（最近 24 小时）</h3>
        <ErrorBox error={at.error} />
        {d && <>
          <div className="small">失败登录 <b>{d.ssh_failures}</b> 次{d.source_lines === 0 && <span className="muted">（没有读到 auth.log / secure / journald 的 SSH 日志）</span>}</div>
          {(d.top_ips || []).length > 0 && <div className="table-wrap"><table>
            <thead><tr><th>来源 IP</th><th className="num">失败次数</th></tr></thead>
            <tbody>{d.top_ips.map((t: any) => <tr key={t.ip}><td className="mono">{t.ip}</td><td className="num">{t.count}</td></tr>)}</tbody>
          </table></div>}
          <details><summary className="small">最近成功登录（{(d.accepted || []).length}）</summary><pre className="log">{(d.accepted || []).join('\n') || '无'}</pre></details>
          <p className="muted small">建议：只用公钥登录（PasswordAuthentication no）、改掉默认 22 端口或在防火墙里只放行自己的 IP，并安装 fail2ban 自动封禁。</p>
        </>}
      </div>
      <div className="card">
        <h3>API / 面板 异常访问</h3>
        <p className="small muted">守护服务每分钟统计：同一 IP 10 分钟内被拒绝的 API 请求（密钥错误、不在白名单）超过阈值、面板登录连续失败，都会记为安全事件并推送。详细请求见「用量与日志」。</p>
        {apiEv.slice(0, 30).map((e: any) => <div key={e.id} className="small">{fmtTime(e.ts)} · {e.title} · <span className="muted">{e.detail}</span></div>)}
        {!apiEv.length && <div className="muted small">暂无</div>}
      </div>
    </div>
  )
}

function ModelCheck({ dev }: { dev: number }) {
  const toast = useToast()
  const last = useLoad(() => get(`/sys/security/models?${q({ device: dev })}`), [dev])
  const eg = useLoad(() => get(`/sys/security/egress?${q({ device: dev })}`), [dev], 15000)
  const start = async (full: boolean) => {
    try { await post(`/sys/security/models?${q({ device: dev, full: full ? 1 : 0 })}`); toast('已开始，进度见下方') } catch (e: any) { toast(e.message, 'err') }
  }
  const models: any[] = last.data?.models || []
  const conns: any[] = eg.data?.conns || []
  return (
    <div>
      <div className="card">
        <h3>模型文件检查</h3>
        <div className="row gap-s"><button onClick={() => start(false)}>快速检查（来源、文件是否齐全、模板）</button><button className="primary" onClick={() => start(true)}>完整校验（计算 SHA-256，较慢）</button></div>
        <Tasks types={['security']} onFinish={last.reload} />
        {last.data?.models && <div className="table-wrap"><table>
          <thead><tr><th>模型</th><th>来源</th><th className="num">大小</th><th>结果</th><th>说明</th></tr></thead>
          <tbody>{models.map(m => (
            <tr key={m.root + m.name}>
              <td><b>{m.name}</b>{(last.data.roots || []).length > 1 && <div className="muted small">{m.root}</div>}</td>
              <td className="small">{m.source}{m.official ? <> <Badge kind="ok">官方库</Badge></> : <> <Badge kind="muted">第三方</Badge></>}</td>
              <td className="num small">{fmtBytes(m.bytes)}</td>
              <td>{(m.bad || []).length ? <Badge kind="err">哈希不符 {m.bad.length}</Badge> : (m.missing || []).length ? <Badge kind="err">缺文件 {m.missing.length}</Badge> : last.data.hashed ? <Badge kind="ok">校验通过</Badge> : <Badge kind="ok">完整</Badge>}</td>
              <td className="small">{(m.notes || []).join('；') || <span className="muted">—</span>}</td>
            </tr>
          ))}</tbody>
        </table></div>}
        {!last.data?.models && <p className="muted small">还没有检查过这台设备。快速检查几秒完成；完整校验要读完所有模型文件（每 10 GB 约 1 分钟），在后台运行。</p>}
        {last.data?.models && !models.length && <div className="muted small">没有找到模型文件（查找位置：{(last.data.roots || []).join('、')}）</div>}
      </div>
      <div className="card">
        <h3>Ollama 对外连接（实时）</h3>
        <ErrorBox error={eg.error} />
        {conns.length ? <div className="table-wrap"><table>
          <thead><tr><th>进程</th><th>本地</th><th>远端</th><th>状态</th></tr></thead>
          <tbody>{conns.map((c, i) => <tr key={i}><td className="small">{c.proc} ({c.pid})</td><td className="mono small">{c.local}</td><td className="mono small">{c.remote}</td><td className="small">{c.state}</td></tr>)}</tbody>
        </table></div> : <div className="small">当前 Ollama 进程没有连接任何公网地址 ✓ <span className="muted">（拉取模型时连接 ollama.com / huggingface / CDN 是正常的）</span></div>}
      </div>
      <div className="card">
        <h3>能查什么、不能查什么</h3>
        <ul className="small">
          <li><b>能查：</b>模型文件是不是被篡改或损坏（每个文件的 SHA-256 必须和清单里的摘要一致，这就是 Ollama 下载时用的校验方式）；模型来自哪个仓库（官方库 / 第三方用户 / Hugging Face）；模板和系统提示词里有没有藏网址、可疑指令；推理时 Ollama 进程有没有连外网（上面的实时连接，以及守护服务每次扫描都会检查）。</li>
          <li><b>模型本身不能“发数据”：</b>GGUF 模型是权重和模板，没有可执行代码，Ollama 加载它不会运行模型里的程序。真正能外发数据的只有程序（Ollama 本身、你的 API 调用方、工具调用里你自己执行的代码），所以重点是看进程的网络连接。</li>
          <li><b>不能查：</b>权重里训练进去的“后门行为”（例如遇到特定触发词就输出错误代码或误导性回答）——目前没有任何工具能从权重文件里可靠地检测出来。降低风险的办法是只用官方库或知名发布者的模型，并且不要让模型的输出不经审核就自动执行命令。</li>
        </ul>
      </div>
    </div>
  )
}

function Guard() {
  const toast = useToast()
  const g = useLoad(() => get('/guard'), [])
  const tg = useLoad(() => get('/telegram/links?all=1'), [])
  const [s, setS] = useState<any>(null)
  useEffect(() => { if (g.data) setS(g.data) }, [g.data])
  if (!s) return <ErrorBox error={g.error} />
  const set = (k: string, v: any) => setS({ ...s, [k]: v })
  const num = (k: string, label: string, hint?: string) => <Field label={label} hint={hint}><input type="number" value={s[k]} onChange={e => set(k, Number(e.target.value))} /></Field>
  const alertLinks = (tg.data?.links || []).filter((l: any) => l.alerts && l.enabled)
  return (
    <div className="card">
      <label><input type="checkbox" checked={s.enabled} onChange={e => set('enabled', e.target.checked)} /> 启用守护服务（定期扫描所有在线设备，异常时推送 Telegram 预警）</label>
      <div className="grid2" style={{ marginTop: 12 }}>
        {num('interval_min', '完整扫描间隔（分钟）', '挖矿/木马/SSH 爆破扫描；设备在线状态、磁盘、内存每分钟检查')}
        {num('ssh_fail_alert', 'SSH 失败登录预警阈值（同一 IP / 24 小时）')}
        {num('api_fail_alert', 'API 拒绝请求预警阈值（同一 IP / 10 分钟）')}
        {num('disk_pct', '磁盘使用率预警（%）')}
        {num('mem_pct', '内存使用率预警（%）')}
      </div>
      <div className="row gap-s wrap">
        <label className="small"><input type="checkbox" checked={s.alert_medium} onChange={e => set('alert_medium', e.target.checked)} /> 「注意」级别也推送（默认只推送高危）</label>
        <label className="small"><input type="checkbox" checked={s.alert_offline} onChange={e => set('alert_offline', e.target.checked)} /> 设备离线 / 恢复时推送</label>
      </div>
      <div className="row gap-s" style={{ marginTop: 12 }}>
        <button className="primary" onClick={async () => { try { await put('/guard', s); toast('已保存') } catch (e: any) { toast(e.message, 'err') } }}>保存</button>
      </div>
      <div className={'alert small ' + (alertLinks.length ? 'info' : 'warn')} style={{ marginTop: 12 }}>
        {alertLinks.length
          ? <>预警会推送到 {alertLinks.length} 个 Telegram 账号：{alertLinks.map((l: any) => l.label || l.tg_username || l.tg_name).join('、')}</>
          : <>还没有接收预警的 Telegram 账号。先在「设置 → Telegram 机器人」填写机器人 Token，再到「Telegram」页面绑定管理员自己的账号并打开「接收预警」。</>}
      </div>
    </div>
  )
}

const lvlAll = (l: string) => l === 'ok' ? <Badge kind="ok">正常</Badge> : lvl(l)

function Inspect({ dev }: { dev: number }) {
  const toast = useToast()
  const d = useLoad(() => get(`/sys/security/inspect?${q({ device: dev })}`), [dev])
  const [busy, setBusy] = useState('')
  const [open, setOpen] = useState<number | null>(null)
  const [cfg, setCfg] = useState({ ai_model: '', interval_h: 24 })
  useEffect(() => { if (d.data) setCfg({ ai_model: d.data.ai_model, interval_h: d.data.interval_h }) }, [d.data?.ai_model, d.data?.interval_h])
  const run = async () => {
    setBusy('run')
    try { const r = await post(`/sys/security/inspect?${q({ device: dev })}`); setOpen(r.id); d.reload() } catch (e: any) { toast(e.message, 'err') }
    setBusy('')
  }
  if (!d.data) return <ErrorBox error={d.error} />
  const reps: any[] = d.data.reports
  const chain = d.data.chain
  return (
    <div>
      <div className="card">
        <div className="row gap-s wrap">
          <button className="primary" onClick={run} disabled={!!busy}>{busy === 'run' ? '巡检中…（约 20 秒–2 分钟）' : '立即巡检'}</button>
          <button className="ghost" disabled={!!busy} onClick={async () => {
            if (!confirm('把这台设备当前的状态记为新基线？之后的巡检只报告与它不同的地方。请先确认最近的变化都是你自己做的。')) return
            setBusy('base'); try { await post(`/sys/security/inspect/baseline?${q({ device: dev })}`); toast('已更新基线'); d.reload() } catch (e: any) { toast(e.message, 'err') } setBusy('')
          }}>接受当前状态为新基线</button>
          <span className="small muted">基线：{d.data.baseline_at ? fmtTime(d.data.baseline_at) : '还没有（第一次巡检会自动建立）'}</span>
        </div>
        <p className="small muted">巡检内容：UID 为 0 的账号、新增账号和 SSH 公钥、SUID 程序、监听端口、定时任务、系统服务、ld.so.preload、系统程序是否被替换（dpkg/rpm 校验）、关键文件指纹（passwd、shadow、sudoers、sshd_config、OllamaDeck 程序和配置等）、SSH 密码登录设置、新的 SSH 登录来源 IP。</p>
        <div className={'alert small ' + (chain.ok ? 'ok' : 'err')}>防篡改 · {chain.message}{!chain.ok && '。可能有人直接改了数据库，请检查服务器访问记录'}</div>
        <details>
          <summary className="small">自动巡检与 AI 分析设置</summary>
          <div className="grid2">
            <Field label="自动巡检间隔（小时，0 = 关闭）" hint="对所有在线设备执行；发现问题时推送到 Telegram"><input type="number" value={cfg.interval_h} onChange={e => setCfg({ ...cfg, interval_h: +e.target.value })} /></Field>
            <Field label="AI 分析模型（可选）" hint="用本机 Ollama 里的模型写一段入侵分析，例如 qwen2.5:7b；留空不分析"><input value={cfg.ai_model} onChange={e => setCfg({ ...cfg, ai_model: e.target.value })} placeholder="qwen2.5:7b" /></Field>
          </div>
          <button onClick={async () => { await post('/sys/security/inspect/settings', cfg); toast('已保存'); d.reload() }}>保存</button>
        </details>
      </div>
      <div className="card">
        <h3>巡检报告</h3>
        {reps.length === 0 && <p className="muted">还没有报告</p>}
        {reps.map(r => <div key={r.id} className="insp">
          <div className="row between" style={{ cursor: 'pointer' }} onClick={() => setOpen(open === r.id ? null : r.id)}>
            <span>{lvlAll(r.level)} {r.summary}</span><span className="small muted">{fmtTime(r.created_at)} {open === r.id ? '▲' : '▼'}</span>
          </div>
          {open === r.id && <>
            {r.ai && <div className="alert info small"><b>AI 分析：</b>{'\n'}{r.ai}</div>}
            <table><tbody>{r.findings.map((x: any, i: number) => <tr key={i}><td style={{ width: 60 }}>{lvl(x.level)}</td><td><b>{x.title}</b><div className="small mono" style={{ wordBreak: 'break-all' }}>{x.detail}</div></td></tr>)}
              {!r.findings.length && <tr><td className="muted">没有发现异常 ✓</td></tr>}</tbody></table>
          </>}
        </div>)}
      </div>
    </div>
  )
}
