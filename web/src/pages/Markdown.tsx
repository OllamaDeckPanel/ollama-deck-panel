import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { useState } from 'react'

// Model output rendered as Markdown. Raw HTML is not rendered (react-markdown default), links open in a new tab.
export default function Markdown({ text }: { text: string }) {
  return (
    <ReactMarkdown remarkPlugins={[remarkGfm]} components={{
      a: ({ href, children }) => <a href={href} target="_blank" rel="noreferrer noopener">{children}</a>,
      pre: ({ children }) => <>{children}</>,
      code: ({ className, children }) => {
        const lang = /language-(\w+)/.exec(className || '')?.[1]
        const txt = String(children ?? '')
        if (!lang && !txt.includes('\n')) return <code className="inline">{children}</code>
        return <CodeBlock lang={lang || ''} code={txt.replace(/\n$/, '')} />
      },
    }}>{text}</ReactMarkdown>
  )
}

function CodeBlock({ lang, code }: { lang: string; code: string }) {
  const [done, setDone] = useState(false)
  const copy = () => {
    const ok = () => { setDone(true); setTimeout(() => setDone(false), 1500) }
    if (navigator.clipboard && window.isSecureContext) navigator.clipboard.writeText(code).then(ok)
    else { const ta = document.createElement('textarea'); ta.value = code; document.body.appendChild(ta); ta.select(); document.execCommand('copy'); ta.remove(); ok() }
  }
  return (
    <div className="codeblock">
      <div className="codeblock-head"><span>{lang || 'code'}</span><button className="ghost small" onClick={copy}>{done ? '已复制' : '复制'}</button></div>
      <pre><code>{code}</code></pre>
    </div>
  )
}
