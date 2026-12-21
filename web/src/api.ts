import { getLang } from './i18n'
export class ApiError extends Error {
  status: number
  data: any
  constructor(status: number, msg: string, data?: any) {
    super(msg)
    this.status = status
    this.data = data
  }
}

// device the 模型 page is managing; sent with model-management calls only
let currentDevice = 0
export function setCurrentDevice(id: number) { currentDevice = id }
export function getCurrentDevice() { return currentDevice }

export async function api<T = any>(method: string, path: string, body?: any, raw?: BodyInit, extraHeaders?: Record<string, string>): Promise<T> {
  const headers: Record<string, string> = { 'X-OllamaDeck': '1', ...(extraHeaders || {}) }
  if (currentDevice && /^\/(models(?!\/all)|catalog)/.test(path)) headers['X-Device'] = String(currentDevice)
  let payload: BodyInit | undefined = raw
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    payload = JSON.stringify(body)
  }
  const res = await fetch('/panel/api' + path, { method, headers, body: payload, credentials: 'same-origin' })
  const text = await res.text()
  let data: any = null
  try { data = text ? JSON.parse(text) : null } catch { data = text }
  if (!res.ok) {
    if (res.status === 401 && path !== '/auth/login' && path !== '/auth/me') {
      window.dispatchEvent(new Event('odk-unauthorized'))
    }
    throw new ApiError(res.status, (data && data.error) || res.statusText, data)
  }
  return data as T
}

export const get = <T = any>(p: string) => api<T>('GET', p)
export const post = <T = any>(p: string, b?: any) => api<T>('POST', p, b ?? {})
export const put = <T = any>(p: string, b?: any) => api<T>('PUT', p, b ?? {})
export const del = <T = any>(p: string) => api<T>('DELETE', p)

export function fmtBytes(n: number) {
  if (!n && n !== 0) return '-'
  const u = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++ }
  return n.toFixed(i >= 3 ? 1 : 0) + ' ' + u[i]
}

export function fmtTime(ts?: number | null) {
  if (!ts) return '-'
  const d = new Date(ts * 1000)
  return d.toLocaleString(getLang(), { hour12: false })
}

export function fmtNum(n: number) {
  return (n || 0).toLocaleString(getLang())
}
