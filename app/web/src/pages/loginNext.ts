/** ログインのあとに戻る画面（?next=）。この画面の中の場所だけを受け付ける（ほかのサイトへは飛ばない）。 */
export function safeNext(v: string | null): string {
  if (!v || !v.startsWith('/') || v.startsWith('//') || v.startsWith('/\\') || v.startsWith('/login')) return '/'
  return v
}
