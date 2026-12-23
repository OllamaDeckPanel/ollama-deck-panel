import { t } from '../i18n'

// what a model is for; the server detects these (modelkind.go) unless the admin chose them
export const KINDS: [string, string][] = [
  ['chat', '💬'], ['code', '💻'], ['vision', '👁️'], ['image', '🎨'], ['video', '🎬'], ['audio', '🎧'], ['reasoning', '🧠'], ['embed', '🔎'],
]
export const kindIcon = (k: string) => KINDS.find(x => x[0] === k)?.[1] || ''
export const modelIcon = (m: any): string => m?.icon || kindIcon(m?.kinds?.[0] || '')

export function KindIcons({ kinds }: { kinds?: string[] }) {
  return <>{(kinds || []).map(k => <span key={k} role="img" aria-label={t('kind.' + k)} title={t('kind.' + k)} style={{ marginRight: 3 }}>{kindIcon(k)}</span>)}</>
}
