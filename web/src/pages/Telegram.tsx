import { useEffect, useState } from 'react'
import { get, post, put, del, fmtTime } from '../api'
import type { Me } from '../App'
import { canChat } from './Playground'
import { Badge, Copy, Empty, ErrorBox, Field, Modal, useLoad, useToast } from '../ui'

export default function Telegram({ me }: { me: Me }) {
  const toast = useToast()
  const isAdmin = me.role === 'admin'
  const [all, setAll] = useState(false)
  const d = useLoad(() => get('/telegram/links' + (all ? '?all=1' : '')), [all], 10000)
  const models = useLoad(() => get('/models/all'), [])
  const [bind, setBind] = useState<any>(null)
  const [edit, setEdit] = useState<any>(null)
  const chatModels: string[] = (models.data?.models || []).filter(canChat).map((m: any) => m.name)

  const newCode = async () => {
    try { setBind(await post('/telegram/bind-code')) } catch (e: any) { toast(e.message, 'err') }
  }
  // close the bind dialog once the new account shows up
  const n = d.data?.links?.length || 0
  const [n0, setN0] = useState(-1)
  useEffect(() => { if (bind && n0 >= 0 && n > n0) { setBind(null); toast('绑定成功') } }, [n])
  useEffect(() => { if (bind) setN0(n) }, [bind])

  if (!d.data) return <div><h1>Telegram</h1><ErrorBox error={d.error} /></div>
  const links: any[] = d.data.links
  return (
    <div>
      <div className="row between wrap"><h1>Telegram</h1>
        <div className="row gap-s">
          {isAdmin && <label className="small"><input type="checkbox" checked={all} onChange={e => setAll(e.target.checked)} /> 显示所有用户的账号</label>}
          <button className="primary" disabled={!d.data.bot_ready} onClick={newCode}>＋ 绑定 Telegram 账号</button>
        </div>
      </div>
      {!d.data.bot_ready && <div className="alert warn small">{isAdmin ? <>还没有配置机器人：到「设置 → Telegram 机器人」填写 BotFather 给的 Token。</> : '管理员还没有配置 Telegram 机器人。'}</div>}
      <div className="card">
        <p className="small">可以绑定一个或多个 Telegram 账号（自己的小号、测试号、群里使用的账号都可以），每个账号单独设置<b>附加提示词</b>和<b>默认模型</b>，用来测试不同的人设和模型。在 Telegram 里直接给机器人 {d.data.bot_name ? <b>@{d.data.bot_name}</b> : '机器人'} 发消息就会用你的账号权限调用模型，用量计入你的账号。</p>
        <p className="muted small">机器人命令：/new 开始新对话 · /model 名称 切换模型 · /models 可用模型 · /prompt 文字 修改附加提示词 · /whoami 当前设置{isAdmin ? ' · /status 设备状态（管理员）' : ''}</p>
      </div>
      {links.length === 0 ? <Empty>还没有绑定 Telegram 账号</Empty> : (
        <div className="card"><div className="table-wrap"><table>
          <thead><tr>{all && <th>用户</th>}<th>名称</th><th>Telegram 账号</th><th>默认模型</th><th>附加提示词</th><th>状态</th><th>绑定时间</th><th></th></tr></thead>
          <tbody>{links.map(l => (
            <tr key={l.id}>
              {all && <td className="small">#{l.user_id}</td>}
              <td><b>{l.label || '—'}</b></td>
              <td className="small">{l.tg_name}{l.tg_username && <span className="muted"> @{l.tg_username}</span>}</td>
              <td className="small">{l.model || <span className="muted">自动</span>}</td>
              <td className="small trunc" style={{ maxWidth: 280 }} title={l.prompt}>{l.prompt || <span className="muted">—</span>}</td>
              <td>{l.enabled ? <Badge kind="ok">启用</Badge> : <Badge kind="muted">停用</Badge>}{l.alerts && <> <Badge kind="warn">接收预警</Badge></>}</td>
              <td className="small nowrap">{fmtTime(l.created_at)}</td>
              <td className="nowrap">
                {(!all || l.user_id === me.id) && <>
                  <button className="ghost small" onClick={() => setEdit({ ...l })}>设置</button>
                  <button className="ghost small" onClick={async () => { try { await post(`/telegram/links/${l.id}/test`); toast('已发送测试消息') } catch (e: any) { toast(e.message, 'err') } }}>发测试消息</button>
                  <button className="ghost small danger" onClick={async () => { if (confirm('解除绑定这个 Telegram 账号？')) { await del(`/telegram/links/${l.id}`); d.reload() } }}>解绑</button>
                </>}
              </td>
            </tr>
          ))}</tbody>
        </table></div></div>
      )}
      {bind && (
        <Modal title="绑定 Telegram 账号" onClose={() => setBind(null)}>
          <p className="small">方式一：在要绑定的 Telegram 账号上打开这个链接，点「开始 / Start」：</p>
          <p><a href={bind.link} target="_blank" rel="noreferrer">{bind.link}</a> <Copy text={bind.link} /></p>
          <p className="small">方式二：给机器人 @{bind.bot_name} 发送：</p>
          <pre className="log">/bind {bind.code}</pre><Copy text={'/bind ' + bind.code} />
          <p className="muted small">绑定码 10 分钟内有效，只能用一次。要绑定多个账号，每个账号分别生成一次绑定码。绑定成功后这个窗口会自动关闭。</p>
        </Modal>
      )}
      {edit && (
        <Modal title={'设置 ' + (edit.label || edit.tg_name || 'Telegram 账号')} onClose={() => setEdit(null)} wide>
          <Field label="名称（方便区分多个账号）"><input value={edit.label} onChange={e => setEdit({ ...edit, label: e.target.value })} placeholder="例如：测试号 / 客服人设 / 编程助手" /></Field>
          <Field label="默认模型" hint="留空 = 自动（按你在「模型排行」里的设备组和速度排序选择）">
            <select value={edit.model} onChange={e => setEdit({ ...edit, model: e.target.value })}>
              <option value="">自动</option>
              {chatModels.map(m => <option key={m} value={m}>{m}</option>)}
              {edit.model && !chatModels.includes(edit.model) && <option value={edit.model}>{edit.model}（当前不可用）</option>}
            </select>
          </Field>
          <Field label="默认附加提示词" hint="加在你的账号提示词之后，只对这个 Telegram 账号生效。也可以在 Telegram 里用 /prompt 修改">
            <textarea rows={6} value={edit.prompt} onChange={e => setEdit({ ...edit, prompt: e.target.value })} placeholder="例如：你是一名简洁的中文助手，回答控制在 100 字以内。" />
          </Field>
          <label className="small"><input type="checkbox" checked={edit.enabled} onChange={e => setEdit({ ...edit, enabled: e.target.checked })} /> 启用（停用后这个账号发消息不会调用模型）</label>
          {isAdmin && <div><label className="small"><input type="checkbox" checked={edit.alerts} onChange={e => setEdit({ ...edit, alerts: e.target.checked })} /> 接收服务器安全 / 离线预警（仅管理员账号）</label></div>}
          <div className="row gap-s" style={{ marginTop: 12 }}>
            <button className="primary" onClick={async () => {
              try { await put(`/telegram/links/${edit.id}`, edit); toast('已保存'); setEdit(null); d.reload() } catch (e: any) { toast(e.message, 'err') }
            }}>保存</button>
          </div>
        </Modal>
      )}
    </div>
  )
}
