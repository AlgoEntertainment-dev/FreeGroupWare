/**
 * 親機とのつながり・ログインの期限・押し直し・時計のずれの知らせ（どの画面でも同じ）。
 *
 * どれも入力中の画面を消さず、画面の上に小さく重ねて出す。
 *   - つながりが切れた: 「親機とのつながりが切れています。つながり直すのを待っています…」。自動でつなぎ直す
 *   - 押し直しに前の結果が返った: 「前の操作で保存されていました（二重には登録していません）」
 *   - ログインが切れた: ログインし直しの案内。「ログイン画面へ」を押すまで画面は消さない（入力を写しておける）
 *   - 別のタブで利用者が変わった: この画面のまま保存しないよう、開き直しを案内する
 *   - パソコンの時計が親機と数分以上ずれている: 小さく知らせる（日付の初期値は親機の時計に合わせている）
 */
import { useEffect, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { onReplay } from '../api/client'
import { REPLAY_MESSAGE } from '../api/failure'
import { useSession } from '../app/SessionContext'

/** 押し直しの知らせを出しておく長さ */
const REPLAY_NOTICE_MS = 8_000

export function ConnectionNotices() {
  const session = useSession()
  const navigate = useNavigate()
  const location = useLocation()
  const [replayAt, setReplayAt] = useState(0)
  const [skewClosed, setSkewClosed] = useState(false)
  const [, setTick] = useState(0)
  const { lost, nextRetryAt, recovered } = session.connection

  useEffect(() => onReplay(() => setReplayAt(Date.now())), [])
  useEffect(() => {
    if (!replayAt) return
    const t = window.setTimeout(() => setReplayAt(0), REPLAY_NOTICE_MS)
    return () => window.clearTimeout(t)
  }, [replayAt])
  // つなぎ直すまでの秒数を数える
  useEffect(() => {
    if (!lost) return
    const t = window.setInterval(() => setTick((n) => n + 1), 1_000)
    return () => window.clearInterval(t)
  }, [lost])

  const goLogin = () => {
    const next = location.pathname + location.search
    session.endSession()
    navigate(next && next !== '/' ? `/login?next=${encodeURIComponent(next)}` : '/login', { replace: true })
  }
  const seconds = nextRetryAt ? Math.max(0, Math.ceil((nextRetryAt - Date.now()) / 1_000)) : 0

  return (
    <div className="conn-notices">
      {session.sessionExpired && (
        <div className="conn-banner is-danger" role="alert">
          <strong>ログインの期限が切れました。続けるには、もう一度ログインしてください。</strong>
          <span>
            まだ保存していない入力は、ログイン画面へ進むと消えます。消したくない入力は、メモ帳などに写してから進んでください。
          </span>
          <button type="button" className="btn btn-save btn-sm" onClick={goLogin}>ログイン画面へ</button>
        </div>
      )}
      {session.userChanged && !session.sessionExpired && (
        <div className="conn-banner is-danger" role="alert">
          <strong>別の画面（タブ）で、ログインしている人が変わりました。</strong>
          <span>
            この画面のまま保存すると断られます。まだ保存していない入力はメモ帳などに写してから、画面を開き直してください。
          </span>
          <button type="button" className="btn btn-sm" onClick={() => window.location.reload()}>画面を開き直す</button>
        </div>
      )}
      {lost && (
        <div className="conn-banner is-lost" role="status">
          <strong>親機とのつながりが切れています。つながり直すのを待っています…</strong>
          <span>
            入力中の内容は、この画面にそのまま残っています。
            {seconds > 0 ? `（${seconds} 秒後に、もう一度つなぎます）` : '（つないでいます）'}
          </span>
          <button type="button" className="btn btn-sm" onClick={session.reconnect}>いますぐつなぐ</button>
        </div>
      )}
      {recovered && !lost && (
        <div className="conn-banner is-ok" role="status">親機とつながりました。</div>
      )}
      {replayAt > 0 && (
        <div className="conn-banner is-ok" role="status">{REPLAY_MESSAGE}</div>
      )}
      {session.clockSkewMinutes > 0 && !skewClosed && (
        <div className="conn-banner is-info" role="status">
          <span>
            このパソコンの時計が、親機の時計と約 {session.clockSkewMinutes} 分ずれています。
            日付の初期値は親機の時計に合わせています（記録は日本時間です）。
          </span>
          <button type="button" className="btn btn-sm" onClick={() => setSkewClosed(true)}>閉じる</button>
        </div>
      )}
    </div>
  )
}
