import React from 'react'
import ReactDOM from 'react-dom/client'
import App, { applyTheme } from './App'
import { ToastProvider } from './ui'
import './style.css'

applyTheme()
// after an update of the panel, the page files this tab knows no longer exist: load the new ones
window.addEventListener('vite:preloadError', () => {
  const last = Number(sessionStorage.getItem('odk_reload') || 0)
  if (Date.now() - last < 30000) return
  sessionStorage.setItem('odk_reload', String(Date.now()))
  location.reload()
})

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode><ToastProvider><App /></ToastProvider></React.StrictMode>,
)
