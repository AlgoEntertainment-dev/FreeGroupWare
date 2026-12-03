/**
 * お試し版（Web で触れる見本。ログインなし・保存なし）の切り替え。
 *
 * `vite build --mode demo`（.env.demo の VITE_DEMO=1）で作ったときだけ true になる。
 * 親機に埋め込むふつうの版では false で、お試し版の仕掛けは何も動かない。
 */
export const DEMO_MODE: boolean = import.meta.env.VITE_DEMO === '1'

/** お試し版の画面に出す、インストール版の入手先。 */
export const DEMO_DOWNLOAD_URL = 'https://github.com/AlgoEntertainment-dev/FreeGroupWare/releases/latest'

/** お試し版では、帳票（PDF）・ファイルの取り出し・保存ができないことを知らせる。 */
export function demoNotAvailable(what = 'この操作'): void {
  window.alert(`お試し版のため、${what}はできません。\n画面の動きを見るための見本です。実際に使うときは、インストール版をお使いください。`)
}
