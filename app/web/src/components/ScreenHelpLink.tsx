/**
 * 業務の画面の「この画面のヘルプ」（控えめなリンク）。画面の行き先から、その画面のヘルプの項目を決める。
 * 見る人が使えない機能の項目へは出さない（会社で使っていない・権限が無い）。ヘルプは親機に入っているので、
 * インターネットにつながっていなくても開ける。
 */
import { Link, useLocation } from 'react-router-dom'
import { useSession } from '../app/SessionContext'
import { helpTopicForPath } from '../help/helpScreens'
import { topicById, topicVisible } from '../help/helpContent'

export function ScreenHelpLink() {
  const { pathname } = useLocation()
  const session = useSession()
  const id = helpTopicForPath(pathname)
  const topic = id ? topicById(id) : undefined
  if (!topic) return null
  const ctx = {
    access: { can: session.can, hasModule: session.hasModule, scopeOf: (p: string) => session.permissions[p] },
  }
  if (!topicVisible(ctx, topic)) return null
  return (
    <p className="screen-help-link">
      <Link to={`/help/${topic.id}`}>この画面のヘルプ：{topic.title}</Link>
    </p>
  )
}
