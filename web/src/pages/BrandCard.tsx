import { useEffect, useState } from 'react'
import { get, put } from '../api'
import { Field, useToast } from '../ui'
import { Brand, Logo, applyBrand } from '../App'

export default function BrandCard() {
  const toast = useToast()
  const [b, setB] = useState<Brand | null>(null)
  useEffect(() => { get('/setup/status').then(s => setB(s.brand)) }, [])
  if (!b) return null
  const pick = (f?: File) => {
    if (!f) return
    if (f.size > 300 * 1024) { toast('Logo 请小于 300 KB', 'err'); return }
    const r = new FileReader()
    r.onload = () => setB({ ...b, logo: String(r.result) })
    r.readAsDataURL(f)
  }
  return (
    <div className="card">
      <h3>品牌外观</h3>
      <p className="small muted">显示在登录页、左上角和浏览器标签上。登录页不再显示版本号和重置密码的命令。</p>
      <div className="grid2">
        <Field label="名称"><input value={b.name} maxLength={40} onChange={e => setB({ ...b, name: e.target.value })} /></Field>
        <Field label="Logo" hint="PNG / JPG / WebP / SVG，小于 300 KB，建议正方形">
          <div className="row gap-s"><Logo brand={b} big /><input type="file" accept="image/png,image/jpeg,image/webp,image/svg+xml,image/gif" onChange={e => pick(e.target.files?.[0])} />
            {b.logo && <button className="ghost small" onClick={() => setB({ ...b, logo: '' })}>恢复默认</button>}</div>
        </Field>
      </div>
      <Field label="广告语" hint="显示在登录页名称下方，最多 200 字"><textarea rows={2} maxLength={200} value={b.slogan} onChange={e => setB({ ...b, slogan: e.target.value })} /></Field>
      <Field label="登录页底部文字" hint="显示在登录框下方，例如“暂未开放，敬请期待”，留空则不显示，最多 200 字"><textarea rows={2} maxLength={200} value={b.notice || ''} onChange={e => setB({ ...b, notice: e.target.value })} /></Field>
      <button className="primary" onClick={async () => { try { await put('/brand', b); toast('已保存'); applyBrand(b) } catch (e: any) { toast(e.message, 'err') } }}>保存</button>
    </div>
  )
}
