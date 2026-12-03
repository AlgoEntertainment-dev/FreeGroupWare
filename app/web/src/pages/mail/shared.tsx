/**
 * 社内メールの画面の共通の部品（フォルダの見出し・ページの送り）。
 */
import { Link } from 'react-router-dom'
import type { MailCounts, MailFolder } from '../../api/mail'
import { FOLDER_LABELS, FOLDER_PATHS } from '../../api/mail'

/** フォルダの見出し（受信・未読・送信済み・下書き・ごみ箱・添付の一覧）。下書きは、書ける人にだけ出す。 */
export function MailTabs({ current, counts, canCreate }: { current?: MailFolder; counts?: MailCounts; canCreate: boolean }) {
  const folders: MailFolder[] = canCreate
    ? ['inbox', 'unread', 'sent', 'drafts', 'trash', 'attachments']
    : ['inbox', 'unread', 'sent', 'trash', 'attachments']
  const countOf = (f: MailFolder): number => {
    if (!counts) return 0
    switch (f) {
      case 'inbox':
      case 'unread':
        return counts.inbox_unread
      case 'drafts':
        return counts.drafts
      case 'trash':
        return counts.trash
      default:
        return 0
    }
  }
  return (
    <nav className="tabs mail-tabs" aria-label="社内メールのフォルダ">
      {folders.map((f) => {
        const n = countOf(f)
        const here = current === f
        return (
          <Link key={f} to={FOLDER_PATHS[f]} className={`tab${here ? ' active' : ''}`} aria-current={here ? 'page' : undefined}>
            {FOLDER_LABELS[f]}
            {n > 0 && (
              <span className={f === 'inbox' || f === 'unread' ? 'badge badge-count' : 'badge badge-gray'}>
                {n}
                <span className="sr-only">{f === 'inbox' || f === 'unread' ? '通が未読' : '通'}</span>
              </span>
            )}
          </Link>
        )
      })}
    </nav>
  )
}

/** ページの送り（前へ・次へ）。 */
export function Pager({ page, total, perPage, onPage }: { page: number; total: number; perPage: number; onPage: (p: number) => void }) {
  const last = Math.max(1, Math.ceil(total / perPage))
  if (last <= 1) return null
  return (
    <div className="pagination">
      <button type="button" className="btn btn-sm" onClick={() => onPage(page - 1)} disabled={page <= 1}>← 前へ</button>
      <span className="info">{page} / {last} ページ（{total} 件）</span>
      <button type="button" className="btn btn-sm" onClick={() => onPage(page + 1)} disabled={page >= last}>次へ →</button>
    </div>
  )
}
