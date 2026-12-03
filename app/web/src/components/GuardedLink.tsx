/**
 * ほかの機能の画面へのリンク（見積からお客様・受注へ、など）。
 * その画面を開けない人（権限が無い・会社で使っていない）には、リンクにせず文字だけを出す（開けない画面へ誘わない）。
 * ボタンの形のリンクなど、開けない人には何も出さないほうがよいときは fallback={null} を渡す。
 * データを見せるかどうかはサーバーが決める（見られない伝票の番号などは、そもそも送られない）。
 */
import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { useSession } from '../app/SessionContext'
import { decideAccess, needForPath } from './navMenu'

export function GuardedLink({ to, className, children, fallback }: {
  to: string
  className?: string
  children: ReactNode
  /** 開けない人に出すもの（省くと、リンクにしない文字だけを出す） */
  fallback?: ReactNode
}) {
  const session = useSession()
  const allowed = decideAccess(
    { can: session.can, hasModule: session.hasModule, scopeOf: (p) => session.permissions[p] },
    needForPath(to),
  ) === 'ok'
  if (allowed) return <Link to={to} className={className}>{children}</Link>
  if (fallback !== undefined) return <>{fallback}</>
  return <span className={className}>{children}</span>
}
