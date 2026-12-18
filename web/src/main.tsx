import React from 'react'
import ReactDOM from 'react-dom/client'
import App, { applyTheme } from './App'
import { ToastProvider } from './ui'
import './style.css'

applyTheme()
ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode><ToastProvider><App /></ToastProvider></React.StrictMode>,
)
