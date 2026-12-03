/**
 * 画面を開くのに要る権限・会社で使う機能が無ければ、画面の中身を出さずに案内する（その画面のデータも取りに行かない）。
 *
 * URL を直接開いたとき・開いている間に管理者が権限を外したときに使う。
 * アクセスの可否はサーバーでも必ず確かめる（API を直接呼んでも断る）。これは画面の出し分けのため。
 */
import type { ReactNode } from 'react'
import { useSession } from '../app/SessionContext'
import { EmptyState } from './ui'
import { decideAccess } from './navMenu'
import type { AccessNeed } from './navMenu'

export function RequireAccess({ need, children }: { need: AccessNeed; children: ReactNode }) {
  const session = useSession()
  const decision = decideAccess(
    { can: session.can, hasModule: session.hasModule, scopeOf: (p) => session.permissions[p] },
    need,
  )
  if (decision === 'ok') return <>{children}</>
  return (
    <div className="card" role="alert">
      {decision === 'module' ? (
        <EmptyState
          title="この機能は、会社で使っていません"
          hint="使うときは、管理者に「使う機能の選択」で使うようにしてもらってください。"
        />
      ) : (
        <EmptyState
          title="この画面を使う権限がありません"
          hint="必要なときは、管理者に「使える機能」の設定を依頼してください。上のメニューから、使える画面を選べます。"
        />
      )}
    </div>
  )
}
