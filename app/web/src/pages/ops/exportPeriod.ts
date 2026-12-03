/**
 * 期間を選んで保存するとき・月ごとに集計するときの、日付と月の計算。
 * 画面の部品から切り離して、テストで確かめられるようにしている。日付は YYYY-MM-DD、月は YYYY-MM。
 */

/** 月の初日。 */
export function monthStartISO(date: string): string {
  return `${date.slice(0, 7)}-01`
}

/** 月の末日。 */
export function monthEndISO(date: string): string {
  const [y, m] = date.split('-').map(Number)
  const last = new Date(Date.UTC(y ?? 1970, m ?? 1, 0)).getUTCDate()
  return `${date.slice(0, 7)}-${String(last).padStart(2, '0')}`
}

/** 月に n か月を足す（引くときは負の数）。 */
export function addMonthsYM(ym: string, n: number): string {
  const [y, m] = ym.split('-').map(Number)
  const d = new Date(Date.UTC(y ?? 1970, (m ?? 1) - 1 + n, 1))
  return `${d.getUTCFullYear()}-${String(d.getUTCMonth() + 1).padStart(2, '0')}`
}

/** 「2026年4月」の形にする。 */
export function monthLabel(ym: string): string {
  const [y, m] = ym.split('-').map(Number)
  return `${y ?? ''}年${m ?? ''}月`
}

/** 月の数（from〜to。両端の月を含む。逆の順なら 0 以下）。 */
export function monthsBetween(from: string, to: string): number {
  const [fy, fm] = from.split('-').map(Number)
  const [ty, tm] = to.split('-').map(Number)
  return ((ty ?? 0) - (fy ?? 0)) * 12 + ((tm ?? 0) - (fm ?? 0)) + 1
}

/** 集計の月の選択肢（今月から、さかのぼって count か月）。 */
export function monthOptions(today: string, count: number): { value: string; label: string }[] {
  const thisMonth = today.slice(0, 7)
  return Array.from({ length: count }, (_, i) => {
    const ym = addMonthsYM(thisMonth, -i)
    return { value: ym, label: monthLabel(ym) }
  })
}

/** 期間の早見（今月・先月・今年）。今月と今年は、きょうまで。 */
export function periodPresets(today: string): { key: string; label: string; from: string; to: string }[] {
  const thisMonth = today.slice(0, 7)
  const lastMonth = addMonthsYM(thisMonth, -1)
  return [
    { key: 'this', label: '今月', from: `${thisMonth}-01`, to: today },
    { key: 'last', label: '先月', from: `${lastMonth}-01`, to: monthEndISO(`${lastMonth}-01`) },
    { key: 'year', label: '今年（1 月から）', from: `${today.slice(0, 4)}-01-01`, to: today },
  ]
}

/** 出力の URL に形式を付ける（「⬇ 保存する」と同じ付け方）。 */
export function withFormat(path: string, format: 'xlsx' | 'csv'): string {
  return `${path}${path.includes('?') ? '&' : '?'}format=${format}`
}
