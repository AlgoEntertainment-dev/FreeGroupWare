/**
 * 社内メールの「種類」（kind）の出し分け。一覧・詳細・下書きの見出し・監査の画面で、同じ言葉を使う。
 *
 * 種類を決めるのは親機（new: 新しいメール / reply: 返信 / reply_all: 全員に返信 / forward: 転送）。
 * 知らない種類が来ても画面を壊さないように、「新しいメール」として扱う。
 */

/** 種類の言葉（詳細の「種類」の欄・監査の一覧）。 */
export function mailKindLabel(kind: string): string {
  switch (kind) {
    case 'reply':
      return '返信'
    case 'reply_all':
      return '全員に返信'
    case 'forward':
      return '転送'
    default:
      return '新しいメール'
  }
}

/** 一覧の件名の前に小さく出す種類（新しいメールのときは出さない＝空）。 */
export function mailKindTag(kind: string): string {
  switch (kind) {
    case 'reply':
    case 'reply_all':
    case 'forward':
      return mailKindLabel(kind)
    default:
      return ''
  }
}

/** 下書きの画面の見出し（いま何を書いているか）。 */
export function mailComposeTitle(kind?: string): string {
  switch (kind) {
    case 'reply':
      return '返信を書く'
    case 'reply_all':
      return '全員に返信を書く'
    case 'forward':
      return '転送を書く'
    default:
      return '社内メールを書く'
  }
}
