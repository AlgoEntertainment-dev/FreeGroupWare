/**
 * 期限通知の画面に出す「期限の日付を入れる画面」の案内。
 *
 * - 期限通知の画面では期限を作らない。期限は、それぞれの画面で入れた日付から見回りで自動で集まる
 * - 見る人が見られる種類（サーバーが返す sources）だけを、入れる画面へのリンクと一緒に出す
 * - 画面の出し分けにだけ使う。見てよい期限はサーバーが決める
 */

export interface DeadlineInput {
  code: string
  /** 日付を入れる画面（空ならリンクにしない） */
  to: string
  /** 画面と項目の名前（画面の文字のとおり） */
  text: string
}

/** 種類ごとの、日付を入れる画面と項目（期限通知の「知らせ方の設定」と同じ順）。 */
const INPUTS: DeadlineInput[] = [
  { code: 'vehicle_inspection', to: '/vehicles', text: '車両の「車検の期限」' },
  { code: 'vehicle_insurance', to: '/vehicles', text: '車両の「保険の期限」' },
  { code: 'equipment_inspection', to: '/equipment', text: '備品の「次の点検の期限」' },
  { code: 'order_due', to: '/orders', text: '受注の「納期」' },
  { code: 'invoice_payment', to: '/invoices', text: '請求書の「入金予定日」' },
  { code: 'claim_response', to: '/claims', text: 'クレームの「対応期限」' },
  { code: 'process_end', to: '/process', text: '工程の「予定の終了日」' },
]

/** 見る人が見られる種類（code → 表示名）から、案内の並びを作る。ここに無い種類は、表示名だけを出す。 */
export function deadlineInputs(sources: Record<string, string> | undefined): DeadlineInput[] {
  if (!sources) return []
  const known = INPUTS.filter((i) => i.code in sources)
  const others = Object.keys(sources)
    .filter((code) => !INPUTS.some((i) => i.code === code))
    .sort()
    .map((code) => ({ code, to: '', text: sources[code] ?? code }))
  return [...known, ...others]
}
