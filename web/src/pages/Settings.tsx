import { useEffect, useState } from 'react'
import { get, put } from '../api'
import { ErrorBox, Field, useLoad, useToast } from '../ui'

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
        <Field label="请求日志保留天数" hint="Token 用量统计按天汇总，不受此影响">
          <input type="number" min={1} value={s.log_retention_days} onChange={e => setS({ ...s, log_retention_days: Number(e.target.value) })} />
        </Field>
        <ErrorBox error={err} />
        <button className="primary" onClick={async () => { setErr(''); try { await put('/settings', s); toast('已保存') } catch (e: any) { setErr(e.message) } }}>保存</button>
      </div>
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
