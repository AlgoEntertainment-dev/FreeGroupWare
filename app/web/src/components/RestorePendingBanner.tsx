/**
 * バックアップから戻す準備をしているあいだの知らせ。ログインしている全員に出す。
 * そのあいだ、親機は登録・変更を断る（見ること・書き出すことはできる）。親機のアプリを起動し直すと戻し、いつもどおりに戻る。
 */
import { useSession } from '../app/SessionContext'
import { Notice } from './ui'

export function RestorePendingBanner() {
  const session = useSession()
  const rp = session.restorePending
  if (!rp) return null
  return (
    <Notice tone="warn" title="バックアップから戻す準備をしています">
      <p className="mb-0">
        バックアップ「<span className="mono">{rp.archive}</span>」から戻す準備をしているため、登録・変更を止めています（見ること・書き出すことはできます）。
        親機のアプリを起動し直すと戻し、戻し終えるといつもどおり使えます。
      </p>
    </Notice>
  )
}
