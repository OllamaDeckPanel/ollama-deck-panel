import { t } from './i18n'
import React, { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react'

// ---------- toast ----------
type Toast = { id: number; msg: string; kind: 'ok' | 'err' }
const ToastCtx = createContext<(msg: string, kind?: 'ok' | 'err') => void>(() => {})
export const useToast = () => useContext(ToastCtx)

export function ToastProvider({ children }: { children: React.ReactNode }) {
  const [list, setList] = useState<Toast[]>([])
  const push = useCallback((msg: string, kind: 'ok' | 'err' = 'ok') => {
    const id = Date.now() + Math.random()
    setList(l => [...l, { id, msg, kind }])
    setTimeout(() => setList(l => l.filter(t => t.id !== id)), kind === 'err' ? 7000 : 3500)
  }, [])
  return (
    <ToastCtx.Provider value={push}>
      {children}
      <div className="toasts">
        {list.map(t => <div key={t.id} className={'toast ' + t.kind}>{t.msg}</div>)}
      </div>
    </ToastCtx.Provider>
  )
}

// ---------- data loading hook ----------
export function useLoad<T>(fn: () => Promise<T>, deps: any[] = [], intervalMs = 0) {
  const [data, setData] = useState<T | null>(null)
  const [error, setError] = useState<string>('')
  const [loading, setLoading] = useState(true)
  const fnRef = useRef(fn)
  fnRef.current = fn
  const reload = useCallback(async () => {
    try {
      const d = await fnRef.current()
      setData(d)
      setError('')
    } catch (e: any) {
      setError(e.message || String(e))
    } finally {
      setLoading(false)
    }
  }, [])
  useEffect(() => {
    reload()
    if (intervalMs > 0) {
      const t = setInterval(reload, intervalMs)
      return () => clearInterval(t)
    }
  }, deps) // eslint-disable-line
  return { data, error, loading, reload, setData }
}

export function Modal({ title, onClose, children, wide }: { title: string; onClose: () => void; children: React.ReactNode; wide?: boolean }) {
  return (
    <div className="modal-bg" onMouseDown={e => { if (e.target === e.currentTarget) onClose() }}>
      <div className={'modal' + (wide ? ' wide' : '')}>
        <div className="modal-head"><h3>{title}</h3><button className="ghost" onClick={onClose}>✕</button></div>
        <div className="modal-body">{children}</div>
      </div>
    </div>
  )
}

export function Badge({ kind, children }: { kind?: 'ok' | 'warn' | 'err' | 'info' | 'muted'; children: React.ReactNode }) {
  return <span className={'badge ' + (kind || 'muted')}>{children}</span>
}

export function Copy({ text, label }: { text: string; label?: string }) {
  const toast = useToast()
  return (
    <button className="ghost small" onClick={() => {
      const done = () => toast(t('chat.copied'))
      if (navigator.clipboard && window.isSecureContext) navigator.clipboard.writeText(text).then(done)
      else {
        const ta = document.createElement('textarea'); ta.value = text; document.body.appendChild(ta); ta.select()
        document.execCommand('copy'); ta.remove(); done()
      }
    }}>{label || t('chat.copy')}</button>
  )
}

export function Progress({ value }: { value: number }) {
  if (value < 0) return <div className="progress indeterminate"><div /></div>
  return <div className="progress"><div style={{ width: Math.round(value * 100) + '%' }} /></div>
}

export function Empty({ children }: { children: React.ReactNode }) {
  return <div className="empty">{children}</div>
}

export function ErrorBox({ error }: { error: string }) {
  if (!error) return null
  return <div className="alert err">{error}</div>
}

export function Field({ label, hint, children }: { label: string; hint?: React.ReactNode; children: React.ReactNode }) {
  return (
    <label className="field">
      <span className="field-label">{label}</span>
      {children}
      {hint && <span className="hint">{hint}</span>}
    </label>
  )
}
