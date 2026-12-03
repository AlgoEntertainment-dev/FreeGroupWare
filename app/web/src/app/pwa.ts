/**
 * スマートフォンの「ホーム画面に追加」（PWA）の受け持ち。
 *
 * - 画面の入れ物だけを控える仕掛け（public/sw.js）を登録する。控えるのは画面のファイルだけで、業務データは控えない
 * - 平文（http://）では登録しない。ブラウザも安全な場所（https:// と localhost）でしか許さないため、
 *   社内 LAN を平文で使うときは、ふつうの（控えない）画面のまま動く
 * - ログアウトのときは、控えてあるものを消す（共有の端末で、次に使う人へ何も残さない）
 */

/** いま登録できる場所か（安全な場所で、仕掛けを使えるブラウザか）。 */
function available(): boolean {
  return (
    typeof window !== 'undefined' &&
    typeof navigator !== 'undefined' &&
    'serviceWorker' in navigator &&
    window.isSecureContext === true
  )
}

/** 画面の入れ物を控える仕掛けを登録する（失敗しても画面は動く）。 */
export function registerServiceWorker(): void {
  if (!available()) return
  window.addEventListener('load', () => {
    navigator.serviceWorker.register('/sw.js').catch(() => {
      // 登録できなくても、画面はそのまま使える（控えないだけ）
    })
  })
}

/** 控えてある画面の入れ物を消す（ログアウトのとき）。 */
export function clearOfflineCache(): void {
  if (!available()) return
  navigator.serviceWorker.controller?.postMessage('clear-cache')
}
