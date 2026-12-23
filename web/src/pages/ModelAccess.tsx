import { get } from '../api'
import { Badge, Modal, useLoad } from '../ui'

type Hidden = { name: string; reason: string }
type Access = { user_id: number; visible: number; hidden: Hidden[] }

// What each non-admin user can really use, and which setting hides the rest.
export function useAccess() {
  const a = useLoad(() => get<{ installed: number; users: Access[] }>('/admin/model-access'), [])
  return { installed: a.data?.installed ?? 0, of: (id: number) => a.data?.users.find(u => u.user_id === id), reload: a.reload }
}

const WHY: Record<string, { title: string; fix: React.ReactNode }> = {
  license: { title: '没有登记为可商用', fix: <>已打开「只向普通用户开放可商用模型」，没登记的模型对所有普通用户隐藏，和用户的可用模型、商品套餐无关。到 <a href="#/commercial?tab=licenses">商用设置 → 商用模型</a> 登记这些模型，或到 <a href="#/commercial?tab=settings">基本设置</a> 关闭这个开关。</> },
  allow: { title: '不在这个用户的可用模型里', fix: <>在「用户」页点「模型与提示词」，勾选这些模型或「全部模型」。</> },
  route: { title: '被模型调配隐藏', fix: <>这些模型加入了模型调配，真实名称对用户隐藏，而这条调配目前没有可给这个用户用的设备。到 <a href="#/routes">模型调配</a> 检查成员和设备，或改成同时显示真实名称。</> },
  groups: { title: '不在用户选的设备组里', fix: <>用户在自己的「模型排行」页限定了设备组。请用户改选，或把设备加入那个组。</> },
}

export function AccessModal({ name, access, installed, onClose }: { name: string; access: Access; installed: number; onClose: () => void }) {
  const reasons = Object.keys(WHY).filter(k => access.hidden.some(h => h.reason === k))
  return (
    <Modal title={`${name}：实际可用的模型`} onClose={onClose} wide>
      <p>能看到 <b>{access.visible}</b> 个模型，在线设备上共安装了 {installed} 个。</p>
      {installed === 0 && <div className="alert warn small">现在没有在线设备，或设备上还没有模型。到 <a href="#/devices">设备</a> 页检查。</div>}
      {reasons.map(k => {
        const l = access.hidden.filter(h => h.reason === k)
        return <div key={k} className="sub-card">
          <div><b>{WHY[k].title}</b> <Badge kind="warn">{l.length} 个</Badge></div>
          <div className="small">{WHY[k].fix}</div>
          <div className="small muted">{l.map(h => h.name).join('、')}</div>
        </div>
      })}
    </Modal>
  )
}
