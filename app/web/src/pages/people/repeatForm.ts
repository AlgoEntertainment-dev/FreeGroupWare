/**
 * 予定のくり返し（毎日・毎週・毎月）の入力と表示の補助。
 *
 * 決まり（サーバーと同じ。確かめと上限の判定はサーバーが行う）
 *   - 終わりは「日付まで」か「回数」のどちらか
 *   - くり返しは最初の回から最長 2 年・500 回まで
 *   - 毎月は最初の日と同じ日。その日が無い月（31 日に対する 2 月など）はとばす
 */
import type { RepeatRule, ScheduleEvent } from '../../api/schedule'

export type RepeatFreq = '' | 'daily' | 'weekly' | 'monthly'
export type RepeatEnd = 'until' | 'count'

/** 画面の入力の値（数字も文字のまま持つ）。 */
export interface RepeatForm {
  freq: RepeatFreq
  interval: string
  /** 毎週の曜日（0 = 日曜 … 6 = 土曜） */
  weekdays: number[]
  end: RepeatEnd
  until: string
  count: string
}

/** 保存に送るくり返しの決まり。 */
export interface RepeatPayload {
  freq: Exclude<RepeatFreq, ''>
  interval: number
  weekdays: number[]
  until: string
  count: number
}

export const MAX_REPEAT_YEARS = 2
export const WEEKDAY_NAMES = ['日', '月', '火', '水', '木', '金', '土']
/** 画面に並べる曜日の順（予定の週の表と同じ月曜はじまり）。 */
export const WEEKDAY_ORDER = [1, 2, 3, 4, 5, 6, 0]

export const FREQ_OPTIONS: { value: RepeatFreq; label: string }[] = [
  { value: '', label: 'しない' },
  { value: 'daily', label: '毎日' },
  { value: 'weekly', label: '毎週（曜日を選ぶ）' },
  { value: 'monthly', label: '毎月（同じ日）' },
]

function parts(date: string): [number, number, number] {
  const [y, m, d] = date.split('-').map(Number)
  return [y ?? 1970, m ?? 1, d ?? 1]
}

function iso(t: Date): string {
  return `${t.getFullYear()}-${String(t.getMonth() + 1).padStart(2, '0')}-${String(t.getDate()).padStart(2, '0')}`
}

/** 日付の曜日（0 = 日曜）。 */
export function weekdayOf(date: string): number {
  const [y, m, d] = parts(date)
  return new Date(y, m - 1, d).getDay()
}

/** くり返しの終わりに選べる最後の日（最初の日から 2 年後の前日）。 */
export function maxUntil(startDate: string): string {
  const [y, m, d] = parts(startDate)
  const t = new Date(y + MAX_REPEAT_YEARS, m - 1, d)
  t.setDate(t.getDate() - 1)
  return iso(t)
}

function addMonths(date: string, n: number): string {
  const [y, m, d] = parts(date)
  return iso(new Date(y, m - 1 + n, d))
}

/** 2026/9/14 の形。 */
export function slashDate(date: string): string {
  const [y, m, d] = parts(date)
  return `${y}/${m}/${d}`
}

/** くり返さないときの入力の値（くり返しを選んだときの初期値も入れておく）。 */
export function defaultRepeat(startDate: string, freq: RepeatFreq = ''): RepeatForm {
  const until = addMonths(startDate, 3)
  const max = maxUntil(startDate)
  return {
    freq, interval: '1', weekdays: startDate ? [weekdayOf(startDate)] : [], end: 'until',
    until: startDate ? (until > max ? max : until) : '', count: '10',
  }
}

/**
 * 予定のくり返しの決まりから入力の値を作る。
 * fromNo は「これ以降」を変えるときの、変え始める回の番号（回数で終わる予定は、残りの回数にする）。
 */
export function formFromRepeat(repeat: RepeatRule | null | undefined, startDate: string, fromNo = 0): RepeatForm {
  if (!repeat) return defaultRepeat(startDate)
  const count = repeat.count > 0 ? Math.max(1, fromNo > 1 ? repeat.count - fromNo + 1 : repeat.count) : 10
  return {
    freq: repeat.freq,
    interval: String(repeat.interval || 1),
    weekdays: repeat.weekdays.length > 0 ? [...repeat.weekdays] : [weekdayOf(startDate)],
    end: repeat.until ? 'until' : 'count',
    until: repeat.until || defaultRepeat(startDate).until,
    count: String(count),
  }
}

/** 保存に送る形。くり返さないなら null。 */
export function toRepeatPayload(f: RepeatForm): RepeatPayload | null {
  if (f.freq === '') return null
  const n = (s: string) => Number.parseInt(s.trim(), 10)
  return {
    freq: f.freq,
    interval: Number.isFinite(n(f.interval)) ? n(f.interval) : 0,
    weekdays: f.freq === 'weekly' ? [...f.weekdays].sort((a, b) => a - b) : [],
    until: f.end === 'until' ? f.until : '',
    count: f.end === 'count' && Number.isFinite(n(f.count)) ? n(f.count) : 0,
  }
}

/** 入力の説明（例: 毎週 月・水曜日（2026/12/21 まで））。サーバーが返す説明と同じ書き方にする。 */
export function repeatSummary(f: RepeatForm, startDate: string): string {
  const p = toRepeatPayload(f)
  if (!p) return ''
  const every = p.interval > 1 ? p.interval : 1
  let text = ''
  if (p.freq === 'daily') {
    text = every === 1 ? '毎日' : `${every} 日ごと`
  } else if (p.freq === 'weekly') {
    const days = WEEKDAY_ORDER.filter((w) => p.weekdays.includes(w)).map((w) => WEEKDAY_NAMES[w]).join('・')
    const names = days ? `${days}曜日` : '（曜日を選んでください）'
    text = every === 1 ? `毎週 ${names}` : `${every} 週間ごとの ${names}`
  } else {
    const day = parts(startDate)[2]
    text = every === 1 ? `毎月 ${day} 日` : `${every} か月ごとの ${day} 日`
  }
  if (p.until) text += `（${slashDate(p.until)} まで）`
  else if (p.count > 0) text += `（${p.count} 回）`
  return text
}

/** 毎月のくり返しで、その日が無い月があるときの注意（29〜31 日）。 */
export function monthlySkipNote(startDate: string): string {
  const day = parts(startDate)[2]
  if (day === 31) return '31 日が無い月（2・4・6・9・11 月）はとばします。'
  if (day === 30) return '30 日が無い月（2 月）はとばします。'
  if (day === 29) return '29 日が無い月（うるう年でない年の 2 月）はとばします。'
  return ''
}

/** 一覧の予定を見分けるキー（くり返しの回は ID が同じなので、回の日付を足す）。 */
export function eventKey(e: Pick<ScheduleEvent, 'id' | 'occurrence_date'>): string {
  return e.occurrence_date ? `${e.id}@${e.occurrence_date}` : String(e.id)
}

/** くり返しの予定を変える・取り消す範囲。 */
export type ApplyScope = 'this' | 'following' | 'all'

export const APPLY_LABELS: Record<ApplyScope, string> = {
  this: 'この予定だけ',
  following: 'これ以降',
  all: 'くり返しのすべて',
}
