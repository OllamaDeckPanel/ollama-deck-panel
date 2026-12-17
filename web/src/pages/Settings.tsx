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
          <tr><td>数据目录</td><td><code>{c.data_dir}</code>（备份时复制整个目录即可，包含主密钥）</td></tr>
        </tbody></table>
      </div>
      <div className="card">
        <h3>应急命令</h3>
        <pre>{`sudo ollamadeck reset-password admin 新密码   # 忘记密码
sudo ollamadeck reset-acl                     # 清空全局 IP 规则
sudo systemctl status ollamadeck              # 查看面板状态
sudo journalctl -u ollamadeck -f              # 查看面板日志`}</pre>
      </div>
    </div>
  )
}
