/**
 * テスト用の時計の案内に出す「業務の時刻」（サーバーの時計）。
 * 端末の時間帯・時計に左右されないよう、サーバーが返した時刻を日本時間で表示する。
 */
export function formatBusinessTime(iso?: string): string {
  if (!iso) return '不明'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return new Intl.DateTimeFormat('ja-JP', {
    timeZone: 'Asia/Tokyo', year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
  }).format(d)
}
