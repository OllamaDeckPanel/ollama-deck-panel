import { useEffect, useRef, useState } from 'react'
import { api, get, post, fmtBytes, fmtTime } from '../api'
import { ErrorBox, Modal, Progress, useToast } from '../ui'
import { DeviceSelect, q, useDevicePick } from './SysCommon'

const QUICK = ['/', '/root', '/home', '/tmp', '/var/log', '/usr/share/ollama/.ollama/models', '/var/lib/ollamadeck', '/workspace']

export default function Files() {
  const toast = useToast()
  const [dev, setDev, devs] = useDevicePick()
  const [path, setPath] = useState(localStorage.getItem('odk_fs_path') || '/')
  const [data, setData] = useState<any>(null)
  const [err, setErr] = useState('')
  const [loading, setLoading] = useState(false)
  const [sizes, setSizes] = useState<Record<string, number> | null>(null)
  const [duBusy, setDuBusy] = useState(false)
  const [sel, setSel] = useState<Set<string>>(new Set())
  const [view, setView] = useState<{ name: string; text: string } | null>(null)
  const [up, setUp] = useState<{ name: string; pct: number } | null>(null)
  const [sort, setSort] = useState<'name' | 'size' | 'mtime'>('name')
  const [filter, setFilter] = useState('')
  const fileRef = useRef<HTMLInputElement>(null)

  const load = async (p = path) => {
    if (!dev) return
    setLoading(true); setErr(''); setSizes(null); setSel(new Set())
    try {
      const d = await get(`/sys/fs?${q({ device: dev, path: p })}`)
      setData(d); setPath(d.path); localStorage.setItem('odk_fs_path', d.path)
    } catch (e: any) { setErr(e.message) } finally { setLoading(false) }
  }
  useEffect(() => { load() }, [dev])

  const join = (n: string) => (path === '/' ? '' : path) + '/' + n
  const up1 = () => { const p = path.replace(/\/[^/]+\/?$/, '') || '/'; load(p) }
  const du = async () => {
    setDuBusy(true)
    try { const r = await get(`/sys/fs/du?${q({ device: dev, path })}`); setSizes(r.sizes || {}); if (r.partial) toast('目录太大，部分大小只统计了 20 秒', 'err') } catch (e: any) { toast(e.message, 'err') } finally { setDuBusy(false) }
  }
  const del = async (names: string[]) => {
    if (!names.length) return
    if (!confirm(`永久删除 ${names.length} 项？\n${names.slice(0, 10).map(join).join('\n')}${names.length > 10 ? '\n…' : ''}\n\n删除后无法恢复。`)) return
    try { await post(`/sys/fs/delete?${q({ device: dev })}`, { paths: names.map(join) }); toast('已删除'); load() } catch (e: any) { toast(e.message, 'err') }
  }
  const rename = async (n: string) => {
    const to = prompt('新名称或完整目标路径', n)
    if (!to || to === n) return
    try { await post(`/sys/fs/rename?${q({ device: dev })}`, { path: join(n), to: to.startsWith('/') ? to : join(to) }); load() } catch (e: any) { toast(e.message, 'err') }
  }
  const mkdir = async () => {
    const n = prompt('新文件夹名称')
    if (!n) return
    try { await post(`/sys/fs/mkdir?${q({ device: dev })}`, { path: join(n) }); load() } catch (e: any) { toast(e.message, 'err') }
  }
  const open = async (e: any) => {
    if (e.type === 'dir' || e.type === 'dirlink') { load(join(e.name)); return }
    if (e.size > 256 << 10) { if (!confirm('文件较大，只预览前 256 KB。继续？')) return }
    try {
      const res = await fetch(`/panel/api/sys/fs/download?${q({ device: dev, path: join(e.name), view: 1 })}`, { headers: { 'X-OllamaDeck': '1' } })
      const t = await res.text()
      if (!res.ok) { toast(JSON.parse(t).error || t, 'err'); return }
      setView({ name: join(e.name), text: /[\x00-\x08\x0e-\x1f]/.test(t.slice(0, 4000)) ? '（二进制文件，不能预览，请下载）' : t })
    } catch (er: any) { toast(er.message, 'err') }
  }
  const upload = async (files: FileList | null) => {
    if (!files) return
    const CH = 32 << 20
    for (const f of Array.from(files)) {
      setUp({ name: f.name, pct: 0 })
      try {
        if (f.size === 0) await api('POST', `/sys/fs/upload?${q({ device: dev, path: join(f.name), offset: 0 })}`, undefined, new Blob([]), { 'Content-Type': 'application/octet-stream' })
        for (let off = 0; off < f.size; off += CH) {
          let tries = 0
          for (;;) {
            try { await api('POST', `/sys/fs/upload?${q({ device: dev, path: join(f.name), offset: off })}`, undefined, f.slice(off, off + CH), { 'Content-Type': 'application/octet-stream' }); break }
            catch (e) { if (++tries >= 3) throw e; await new Promise(r => setTimeout(r, 1500)) }
          }
          setUp({ name: f.name, pct: Math.min(off + CH, f.size) / f.size })
        }
        toast('已上传 ' + f.name)
      } catch (e: any) { toast(f.name + '：' + e.message, 'err') }
    }
    setUp(null); if (fileRef.current) fileRef.current.value = ''
    load()
  }

  let entries: any[] = data?.entries || []
  if (filter) entries = entries.filter(e => e.name.toLowerCase().includes(filter.toLowerCase()))
  const size = (e: any) => (sizes && sizes[e.name] !== undefined ? sizes[e.name] : e.type === 'dir' ? -1 : e.size)
  entries = [...entries].sort((a, b) => {
    if (sort === 'size') return size(b) - size(a)
    if (sort === 'mtime') return b.mtime - a.mtime
    if ((a.type === 'dir') !== (b.type === 'dir')) return a.type === 'dir' ? -1 : 1
    return a.name.localeCompare(b.name)
  })
  const crumbs = path.split('/').filter(Boolean)
  const disk = data?.disk
  return (
    <div>
      <div className="row between wrap"><h1>文件管理</h1><DeviceSelect dev={dev} setDev={setDev} devs={devs} /></div>
      <div className="card">
        <div className="row gap-s wrap">
          <button className="small" onClick={up1} disabled={path === '/'}>↑ 上级</button>
          <span className="mono small">
            <a href="#" onClick={e => { e.preventDefault(); load('/') }}>/</a>
            {crumbs.map((c, i) => <span key={i}><a href="#" onClick={e => { e.preventDefault(); load('/' + crumbs.slice(0, i + 1).join('/')) }}>{c}</a>/</span>)}
          </span>
          <input style={{ width: 260 }} placeholder="输入路径回车跳转" onKeyDown={e => { if (e.key === 'Enter') load((e.target as HTMLInputElement).value) }} />
          <select style={{ width: 'auto' }} value="" onChange={e => e.target.value && load(e.target.value)}>
            <option value="">常用位置…</option>{QUICK.map(p => <option key={p} value={p}>{p}</option>)}
          </select>
        </div>
        {disk && disk.total > 0 && <div className="small muted" style={{ marginTop: 8 }}>所在磁盘：已用 {fmtBytes(disk.total - disk.free)} / {fmtBytes(disk.total)}（{Math.round((1 - disk.free / disk.total) * 100)}%），剩余 {fmtBytes(disk.free)}</div>}
        <div className="row gap-s wrap" style={{ marginTop: 8 }}>
          <button className="small" onClick={() => load()} disabled={loading}>{loading ? '加载中…' : '刷新'}</button>
          <button className="small" onClick={du} disabled={duBusy}>{duBusy ? '统计中…' : '统计文件夹大小'}</button>
          <button className="small" onClick={mkdir}>新建文件夹</button>
          <button className="small primary" onClick={() => fileRef.current?.click()}>上传文件</button>
          <input ref={fileRef} type="file" multiple hidden onChange={e => upload(e.target.files)} />
          <button className="small danger" disabled={!sel.size} onClick={() => del([...sel])}>删除选中（{sel.size}）</button>
          <input style={{ width: 160 }} placeholder="筛选" value={filter} onChange={e => setFilter(e.target.value)} />
          <span className="muted small">排序</span><span className="seg small">
            <button className={sort === 'name' ? 'active' : ''} onClick={() => setSort('name')}>名称</button>
            <button className={sort === 'size' ? 'active' : ''} onClick={() => setSort('size')}>大小</button>
            <button className={sort === 'mtime' ? 'active' : ''} onClick={() => setSort('mtime')}>时间</button>
          </span>
        </div>
        {up && <div style={{ marginTop: 8 }} className="small">上传 {up.name}… <Progress value={up.pct} /></div>}
        <p className="muted small">以 root 权限操作所选设备。系统关键目录（/、/etc、/usr 等）本身不能删除或改名；删除不可恢复，请先确认。大文件建议先「统计文件夹大小」按大小排序找出占用。</p>
      </div>
      <ErrorBox error={err} />
      <div className="card">
        <div className="table-wrap"><table>
          <thead><tr>
            <th style={{ width: 24 }}><input type="checkbox" checked={!!entries.length && sel.size === entries.length} onChange={e => setSel(e.target.checked ? new Set(entries.map(x => x.name)) : new Set())} /></th>
            <th>名称</th><th className="num">大小</th><th>权限</th><th>所有者</th><th>修改时间</th><th></th>
          </tr></thead>
          <tbody>
            {entries.map(e => (
              <tr key={e.name}>
                <td><input type="checkbox" checked={sel.has(e.name)} onChange={x => { const s = new Set(sel); x.target.checked ? s.add(e.name) : s.delete(e.name); setSel(s) }} /></td>
                <td><a href="#" onClick={x => { x.preventDefault(); open(e) }}>{e.type === 'dir' ? '📁 ' : e.type === 'dirlink' ? '📂 ' : e.type === 'link' ? '🔗 ' : '📄 '}{e.name}</a>{e.target && <span className="muted small"> → {e.target}</span>}</td>
                <td className="num small">{size(e) >= 0 ? fmtBytes(size(e)) : '—'}</td>
                <td className="mono small">{e.mode}</td>
                <td className="small">{e.owner}</td>
                <td className="small">{fmtTime(e.mtime)}</td>
                <td className="nowrap">
                  {e.type !== 'dir' && e.type !== 'dirlink' && <a className="btn small ghost" href={`/panel/api/sys/fs/download?${q({ device: dev, path: join(e.name) })}`}>下载</a>}
                  <button className="ghost small" onClick={() => rename(e.name)}>改名</button>
                  <button className="ghost small danger" onClick={() => del([e.name])}>删除</button>
                </td>
              </tr>
            ))}
            {!entries.length && !loading && <tr><td colSpan={7} className="muted small">空目录</td></tr>}
          </tbody>
        </table></div>
      </div>
      {view && <Modal title={view.name} wide onClose={() => setView(null)}><pre className="log tall">{view.text}</pre></Modal>}
    </div>
  )
}
