/**
 * 勤怠の画面で共通に使う表示の補助（労働時間制と、時間の区分を計算しているかどうか）。
 *
 * 未対応の労働時間制（変形労働時間制・フレックスタイム制など）では、サーバーは時間外・休日労働・深夜・
 * 法定内残業・遅刻・早退を計算せず 0 で返す。画面では 0 を「無し」と見せず、欄を出さないか
 * 「未対応の制度のため計算していません」と示す。
 */
import type { CalculationStatus, MonthSummary, WorkSystemOption } from '../../api/people'
import { daysText, hoursText } from '../../api/people'

export const NOT_COMPUTED = '未対応の制度のため計算していません'

/** 時間外などを計算しているか（calculation の無い古い応答は、計算しているものとみなす）。 */
export function isComputed(calc: CalculationStatus | null | undefined): boolean {
  return calc?.supported !== false
}

export interface SummaryItem {
  label: string
  value: string
  strong?: boolean
  alert?: boolean
}

/** 勤務表の「この月の集計」の欄。未対応の労働時間制では、時間の区分をまとめて「計算していません」の 1 欄にする。 */
export function summaryItems(s: MonthSummary, calc?: CalculationStatus | null): SummaryItem[] {
  const head: SummaryItem[] = [
    { label: '出勤日数', value: `${s.work_days}日（所定 ${s.scheduled_days}日）` },
    { label: '労働時間', value: hoursText(s.work_minutes), strong: true },
  ]
  const tail: SummaryItem[] = [
    { label: '休暇', value: daysText(s.leave_days_milli) },
    { label: '欠勤（登録した日）', value: `${s.absent_days}日` },
    { label: '未確認の日', value: `${s.unconfirmed_days ?? 0}日`, alert: (s.unconfirmed_days ?? 0) > 0 },
  ]
  if (!isComputed(calc)) {
    return [...head, { label: '時間外・休日労働・深夜・法定内残業・遅刻・早退', value: NOT_COMPUTED, alert: true }, ...tail]
  }
  return [
    ...head,
    { label: '時間外', value: hoursText(s.overtime_minutes), strong: true },
    { label: 'うち月60時間を超えた分', value: hoursText(s.over60_minutes) },
    { label: '休日労働（法定休日）', value: hoursText(s.holiday_minutes) },
    { label: '深夜（22時〜5時）', value: hoursText(s.night_minutes) },
    { label: '法定内残業', value: hoursText(s.within_extra_minutes) },
    { label: '遅刻・早退', value: `遅刻 ${s.late_count}回・早退 ${s.early_count}回` },
    ...tail,
  ]
}

export interface WorkSystemChoice extends WorkSystemOption {
  /** 選べるか（対応している制度と、いま保存されている値だけ） */
  selectable: boolean
  /** いま保存されている値か */
  saved: boolean
}

/**
 * 労働時間制の選択肢。選べるのは対応している制度（通常の労働時間制）だけ。
 * 以前に保存された未対応の制度は、黙って変えないよう「いまの設定」として選んだままにできる（ほかの未対応の制度は選べない）。
 */
export function workSystemChoices(systems: WorkSystemOption[], saved: string): WorkSystemChoice[] {
  return systems.map((w) => ({ ...w, saved: w.code === saved, selectable: w.supported || w.code === saved }))
}
