/**
 * 「接続設定」の画面に出す、社内 LAN の HTTPS（親機の中だけの認証局）の型と、
 * 画面の言葉・判定の関数。
 *
 * - 業務の判定（使えるか・作り直せるか）はサーバーが行う。ここにあるのは、画面の表示を作るための
 *   純粋な関数（同じ入力なら同じ結果になる。API を呼ばない）だけ
 * - 利用者は IT に詳しくない小さな会社の人。証明書の警告が出たときに「無視して進む」ができてしまう文は、
 *   どこにも書かない（lanHttps.test.ts で確かめる）
 */

/** 親機の認証局（公開の情報だけ。秘密鍵は含まない）。 */
export interface LanHttpsCA {
  /** SHA-256 の指紋（例 "AB:CD:EF:…"）。子機に入れる前に、この値と見比べてもらう。 */
  fingerprint_sha256: string
  subject: string
  not_before: string
  not_after: string
}

/** いま動いている、社内 LAN 向けのサーバーの証明書の中身。 */
export interface LanHttpsServerCert {
  not_before: string
  not_after: string
  dns_names: string[]
  ips: string[]
  /** 認証局の名前の制約の外などで、証明書に入れられなかった名前・アドレス。 */
  excluded?: string[]
}

/** GET /api/network/https の応答。 */
export interface LanHttpsView {
  /** この起動で、社内 LAN の HTTPS の機能そのものが使えるか。 */
  available: boolean
  /** いま動いている決め（今回の起動のときの値）。 */
  enabled: boolean
  /** 画面で保存した値（空はまだ保存していない）。 */
  saved: 'true' | 'false' | ''
  /** 社内 LAN へ公開しているか（HTTPS は社内 LAN へ公開しているときだけ効く）。 */
  expose_lan: boolean
  /** いま社内 LAN の待ち受けが HTTPS か。 */
  active: boolean
  /** 保存した値を使うには、親機のアプリを起動し直す必要がある。 */
  restart_required: boolean
  port: number
  local_url: string
  hsts: false
  https_urls: string[]
  /** 使うと決めているのに用意できなかった理由（社内 LAN からの平文には案内だけを返している）。 */
  problem?: string
  /** 置いてある認証局を、この PC では開けない、などの理由。 */
  ca_problem?: string
  ca?: LanHttpsCA
  server_certificate?: LanHttpsServerCert
}

/**
 * カードの見出しの下に出す、状態の文。
 * 優先順位: いま暗号化している ＞ 使うと決めているだけ ＞ 保存したが未反映 ＞ 使っていない。
 */
export function statusText(view: LanHttpsView): string {
  if (view.active) return '社内 LAN からの通信を HTTPS で暗号化しています。'
  if (view.enabled && !view.expose_lan) return '使うと決めています（社内 LAN へ公開したときに効きます）。'
  if (view.restart_required) return '保存しました。アプリを起動し直すと効きます。'
  return '使っていません（社内 LAN からは暗号化していない HTTP です）。'
}

/**
 * 指紋を 4 組ずつ空白で区切り、読みやすくする（例 "AB:CD:EF:01 23:45:67:89 …"）。
 * サーバーはコロン区切り（1 バイトずつ）で返す。区切りの数が 4 の倍数でなくても、そのまま出せる形にする。
 */
export function formatFingerprint(fingerprint: string): string {
  const parts = fingerprint.split(':').filter((p) => p !== '')
  const groups: string[] = []
  for (let i = 0; i < parts.length; i += 4) {
    groups.push(parts.slice(i, i + 4).join(':'))
  }
  return groups.join(' ')
}

/**
 * 子機に、親機の認証局の証明書（.cer）を入れる手順（番号つきで画面に出す）。
 * Windows の「証明書のインストール ウィザード」の流れそのまま。「完了」を選んだあとに出る警告で、
 * 実際に入れる前に指紋を見比べる（ここで違えば、入れずに管理者へ連絡する）。
 */
export const installSteps: string[] = [
  '取り出した証明書のファイル（.cer）を開く。',
  '「証明書のインストール」を選ぶ。',
  '「ローカル コンピューター」を選ぶ（子機の管理者の権限が要ります）。',
  '「証明書をすべて次のストアに配置する」を選び、「参照」で「信頼されたルート証明機関」を選ぶ。',
  '「完了」を選ぶ。',
  '警告が出たら、先へ進まずに、証明書の「拇印」（SHA-256）が、この画面の指紋と同じかを見比べる。同じときだけ入れる。違うときは入れないで、会社の管理者に連絡する。',
  'ブラウザ（Chrome・Edge）を開き直して、https のアドレスを開く。',
]

/** 証明書の警告が出たときに、カードへ添える注意の文。 */
export const CERT_WARNING_NOTICE =
  '警告が出たら、先へ進まずに、この指紋と見比べてください。違うときは入れないで、会社の管理者に連絡してください。'

/** 認証局を作り直す前の、確認のポップアップに出す文。 */
export const REGENERATE_CONFIRM_MESSAGE =
  '前の認証局は使えなくなり、入れた子機すべてに入れ直しが要ります。'

/** 秘密鍵を配らないことを添える、公開の証明書のボタンの説明。 */
export const CA_DOWNLOAD_NOTE = '秘密鍵は入っていません。子機に配ってかまいません。'

/** まだ認証局が無いときの説明（取り出すと作る。社内 LAN の HTTPS を使う前に、先に子機へ配れる）。 */
export const CA_NOT_YET_NOTE =
  'まだ親機の認証局がありません。「公開の証明書を取り出す」を押すと、認証局を作ってから取り出します（社内 LAN の HTTPS を使う前に、先に子機へ配っておけます）。'

/** 証明書に入れられなかった名前・アドレスがあるときの説明。 */
export function excludedNamesNotice(excluded: string[]): string {
  return `次の名前は証明書に入れていません：${excluded.join('、')}` +
    '（認証局を作ったあとに足した名前は、認証局を作り直すと入れられます。作り直すと子機に入れ直しが要ります）。'
}
