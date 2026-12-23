import { useEffect, useState } from 'react'
import { get } from '../api'
import { t, useLang, LangPicker } from '../i18n'
import Markdown from './Markdown'

/** #/legal/terms | privacy | tokushoho | aup — public, no sign-in needed */
export default function Legal({ kind }: { kind: string }) {
  const lang = useLang()
  const [doc, setDoc] = useState<{ text: string; lang: string; updated_at?: string } | null>(null)
  useEffect(() => { get('/legal/' + kind + '?lang=' + encodeURIComponent(lang)).then(setDoc).catch(() => setDoc({ text: '', lang: '' })) }, [kind, lang])
  const title = t('auth.' + kind)
  useEffect(() => { document.title = title }, [title])
  return (
    <div className="legal-page">
      <div className="row between"><a href="#/">←</a><LangPicker /></div>
      <h1>{title}</h1>
      {!doc ? <p className="muted">{t('common.loading')}</p> : !doc.text.trim() ? <p className="muted">{t('legal.not_set')}</p> : <>
        {doc.updated_at && <p className="muted small">{t('legal.updated', { date: doc.updated_at })}</p>}
        {doc.lang !== 'ja' && <p className="alert info small">{t('legal.governing')}</p>}
        <div className="legal-body"><Markdown text={doc.text} /></div>
      </>}
    </div>
  )
}
