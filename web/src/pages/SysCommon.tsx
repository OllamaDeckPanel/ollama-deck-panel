import { useEffect, useState } from 'react'
import { get } from '../api'

// device picker shared by 文件 / 进程 / 安全; remembers the last choice
export function useDevicePick(): [number, (n: number) => void, any[]] {
  const [devs, setDevs] = useState<any[]>([])
  const [dev, setDevRaw] = useState<number>(Number(localStorage.getItem('odk_sys_dev') || 0))
  useEffect(() => {
    get('/devices').then(d => {
      setDevs(d.devices || [])
      if (!dev || !(d.devices || []).some((x: any) => x.id === dev)) {
        const local = (d.devices || []).find((x: any) => x.kind === 'local') || (d.devices || [])[0]
        if (local) setDevRaw(local.id)
      }
    }).catch(() => {})
  }, [])
  const setDev = (n: number) => { localStorage.setItem('odk_sys_dev', String(n)); setDevRaw(n) }
  return [dev, setDev, devs]
}

export function DeviceSelect({ dev, setDev, devs }: { dev: number; setDev: (n: number) => void; devs: any[] }) {
  return (
    <select value={dev} onChange={e => setDev(Number(e.target.value))} style={{ width: 'auto' }}>
      {devs.map(d => <option key={d.id} value={d.id}>{d.name}{d.kind === 'local' ? '（本机）' : ''}{d.status?.online ? '' : '（离线）'}</option>)}
    </select>
  )
}

export const q = (o: Record<string, any>) => new URLSearchParams(Object.fromEntries(Object.entries(o).map(([k, v]) => [k, String(v)]))).toString()
