import { useEffect, useState } from 'react'
import { get, put } from '../api'
import { ErrorBox, Field, useLoad, useToast } from '../ui'
import Backup from './Backup'
import BrandCard from './BrandCard'

export default function Settings() {
  const toast = useToast()
  const d = useLoad(() => get('/settings'), [])
  const [s, setS] = useState<any>(null)
  const [err, setErr] = useState('')
  useEffect(() => { if (d.data) setS(d.data.settings) }, [d.data])
  if (!s) return <div><h1>设置</h1><ErrorBox error={d.error} /></div>
  const c = d.data.config
  return (
    <div>
      <h1>设置</h1>
      <div className="card">
        <h3>面板设置</h3>
        <Field label="安装 Ollama 时使用的 HTTP 代理" hint="服务器访问 ollama.com / GitHub 不稳定时填写，例如 http://127.0.0.1:7890。拉取模型用的代理在「Ollama 服务 → 运行参数」里设置。">
          <input value={s.http_proxy} onChange={e => setS({ ...s, http_proxy: e.target.value })} />
        </Field>
        <Field label="Hugging Face 镜像地址（可选）" hint="通过链接下载 GGUF 文件时，把 https://huggingface.co 换成这个地址，例如 https://hf-mirror.com。hf.co/… 名称的拉取由 Ollama 自己完成，不受此影响。">
          <input value={s.hf_endpoint || ''} onChange={e => setS({ ...s, hf_endpoint: e.target.value })} placeholder="留空直接访问 huggingface.co" />
        </Field>
        <label className="small"><input type="checkbox" checked={!!s.allow_key_without_ip} onChange={e => setS({ ...s, allow_key_without_ip: e.target.checked })} /> 允许没有 IP 白名单的 API 密钥（不推荐。关闭时网关只接受密钥白名单内 IP 的请求）</label>
        <Field label="外网入口最大并发请求数" hint="0 = 自动（使用 trycloudflare 临时隧道时为 180，因为临时隧道超过 200 个并发会被 Cloudflare 拒绝；自有隧道不限）">
          <input type="number" min={0} value={s.tunnel_max_inflight ?? 0} onChange={e => setS({ ...s, tunnel_max_inflight: Number(e.target.value) })} />
        </Field>
        <label className="small"><input type="checkbox" checked={s.cf_heartbeat !== false} onChange={e => setS({ ...s, cf_heartbeat: e.target.checked })} /> Cloudflare 超时保护：非流式请求 25 秒还没结果时先返回 200 并定时发送空白心跳，避免 100 秒无响应被 Cloudflare 断开（524）。代价是之后出错时 HTTP 状态码仍为 200，错误信息在返回的 JSON 里</label>
        <br /><label className="small"><input type="checkbox" checked={s.terminal_enabled !== false} onChange={e => setS({ ...s, terminal_enabled: e.target.checked })} /> 允许在「设备」里打开网页终端（root 权限；每次打开都要谷歌验证器验证，会话全程录像）</label>
        <Field label="异步任务最长运行时间（分钟）" hint="POST /async/… 提交的任务超过这个时间会被取消。异步接口不受 Cloudflare 100 秒限制，见「API 密钥 → 接入说明」">
          <input type="number" min={1} max={1440} value={s.async_timeout_min ?? 30} onChange={e => setS({ ...s, async_timeout_min: Number(e.target.value) })} />
        </Field>
        <Field label="请求日志保留天数" hint="Token 用量统计按天汇总，不受此影响">
          <input type="number" min={1} value={s.log_retention_days} onChange={e => setS({ ...s, log_retention_days: Number(e.target.value) })} />
        </Field>
        <ErrorBox error={err} />
        <button className="primary" onClick={async () => { setErr(''); try { await put('/settings', s); toast('已保存') } catch (e: any) { setErr(e.message) } }}>保存</button>
      </div>
      <BrandCard />
      <TelegramBot />
      <Backup />
      <div className="card">
        <h3>监听地址</h3>
        <p className="muted small">在服务器的 <code>/etc/ollamadeck/ollamadeck.env</code> 中修改，然后 <code>sudo systemctl restart ollamadeck</code>。</p>
        <table className="kv"><tbody>
          <tr><td>面板</td><td><code>{c.panel_addr}</code>（OLLAMADECK_PANEL_ADDR）</td></tr>
          <tr><td>公网网关入口</td><td><code>{c.tunnel_addr}</code>（OLLAMADECK_TUNNEL_ADDR，供 cloudflared 使用，应保持 127.0.0.1）</td></tr>
          <tr><td>局域网网关入口</td><td><code>{c.lan_addr || '已关闭'}</code>（OLLAMADECK_LAN_ADDR，留空关闭）</td></tr>
          <tr><td>Ollama</td><td><code>{c.ollama_url}</code></td></tr>
          <tr><td>数据库</td><td><code>{c.database}</code>（OLLAMADECK_DATABASE_URL 为空时使用 SQLite）</td></tr>
          <tr><td>数据目录</td><td><code>{c.data_dir}</code>（备份时复制整个目录即可，包含主密钥）</td></tr>
        </tbody></table>
      </div>
      <div className="card">
        <h3>应急命令</h3>
        <pre>{`sudo ollamadeck reset-password admin 新密码   # 忘记密码
sudo ollamadeck reset-acl                     # 清空全局 IP 规则
sudo ollamadeck reset-totp 用户名               # 手机丢失时解除谷歌验证器
sudo systemctl status ollamadeck              # 查看面板状态
sudo journalctl -u ollamadeck -f              # 查看面板日志`}</pre>
      </div>
    </div>
  )
}

function TelegramBot() {
  const toast = useToast()
  const d = useLoad(() => get('/telegram/settings'), [], 15000)
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  if (!d.data) return <div className="card"><h3>Telegram 机器人</h3><ErrorBox error={d.error} /></div>
  const s = d.data.settings
  const save = async (enabled: boolean, tk?: string, more?: { no_own_bots?: boolean; no_shared_bot?: boolean }) => {
    setBusy(true)
    try {
      const r = await put('/telegram/settings', { enabled, token: tk, ...more })
      toast(r.bot_name ? '已保存，机器人 @' + r.bot_name : '已保存'); setToken(''); d.reload()
    } catch (e: any) { toast(e.message, 'err') } finally { setBusy(false) }
  }
  return (
    <div className="card">
      <h3>Telegram 机器人</h3>
      <p className="muted small">一个机器人同时用于：① 管理员接收安全/离线预警，② 用户在 Telegram 里直接和模型对话。在 Telegram 里找 <b>@BotFather</b> 发送 <code>/newbot</code> 创建机器人，把它给的 Token 填到这里。用户在「Telegram」页面绑定账号和群，也可以在那里绑定自己的机器人。服务器访问不了 api.telegram.org 时，会使用上面的 HTTP 代理。</p>
      <div className="small">状态：{s.has_token ? <>机器人 <b>@{s.bot_name}</b>，{s.enabled ? (d.data.running ? '运行中' : '启动中…') : '已停用'}</> : '未配置'}{d.data.error && <span className="err-text"> · {d.data.error}</span>}</div>
      <div className="row gap-s" style={{ marginTop: 8 }}>
        <input type="password" style={{ flex: 1 }} placeholder={s.has_token ? '已保存（填写新 Token 可替换）' : '123456789:AA…'} value={token} onChange={e => setToken(e.target.value)} />
        <button className="primary" disabled={busy || !token.trim()} onClick={() => save(true, token.trim())}>保存 Token 并启用</button>
      </div>
      {s.has_token && <div className="row gap-s" style={{ marginTop: 8 }}>
        <label className="small"><input type="checkbox" checked={s.enabled} disabled={busy} onChange={e => save(e.target.checked)} /> 启用机器人</label>
        <button className="ghost small danger" disabled={busy} onClick={() => confirm('删除机器人 Token？已绑定的账号会保留，但收不到消息。') && save(false, '')}>删除 Token</button>
      </div>}
      <label className="block small"><input type="checkbox" checked={!s.no_shared_bot} disabled={busy} onChange={e => save(s.enabled, undefined, { no_shared_bot: !e.target.checked })} /> 允许用户使用公用机器人（关闭后只有管理员能用，用户已绑定的账号和群停止回答，设置保留）</label>
      <label className="block small"><input type="checkbox" checked={!s.no_own_bots} disabled={busy} onChange={e => save(s.enabled, undefined, { no_own_bots: !e.target.checked })} /> 允许用户绑定自己的 Telegram 机器人（关闭后，用户已绑定的机器人停止工作，设置保留）</label>
    </div>
  )
}
