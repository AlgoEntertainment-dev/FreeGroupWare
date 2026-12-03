import { describe, expect, it } from 'vitest'
import type { CalculationStatus, MonthSummary, WorkSystemOption } from '../../api/people'
import { levelLabel, levelTone } from '../../api/people'
import { NOT_COMPUTED, isComputed, summaryItems, workSystemChoices } from './attendanceCalc'

const summary: MonthSummary = {
  scheduled_days: 21, work_days: 20, holiday_work_days: 1, work_minutes: 9600, overtime_minutes: 750, over60_minutes: 0,
  holiday_minutes: 240, night_minutes: 30, within_extra_minutes: 0, late_count: 1, early_count: 0,
  leave_days_milli: 1000, absent_days: 0, unconfirmed_days: 0, incomplete_days: 0, scheduled_minutes: 10080,
  settlement_over_minutes: 0, short_minutes: 0,
}
const normal: CalculationStatus = { supported: true, system: 'none', system_label: '通常の労働時間制（1日8時間・週40時間）', message: '' }
const legacy: CalculationStatus = {
  supported: false, system: '1month', system_label: '1か月単位の変形労働時間制',
  message: '労働時間制が「1か月単位の変形労働時間制」になっています。…計算していません…',
}

describe('時間の区分（時間外・休日・深夜など）を計算しているか', () => {
  it('通常の労働時間制では、これまでどおりの欄と値を出す', () => {
    const items = summaryItems(summary, normal)
    expect(items.map((i) => i.label)).toEqual([
      '出勤日数', '労働時間', '時間外', 'うち月60時間を超えた分', '休日労働（法定休日）', '深夜（22時〜5時）',
      '法定内残業', '遅刻・早退', '休暇', '欠勤（登録した日）', '未確認の日',
    ])
    expect(items.find((i) => i.label === '時間外')?.value).toBe('12時間30分')
    expect(items.some((i) => i.value === NOT_COMPUTED)).toBe(false)
  })

  it('未対応の労働時間制では、0 を「無し」と見せず「計算していません」の 1 欄にする（労働時間の記録は出す）', () => {
    const zero = { ...summary, overtime_minutes: 0, holiday_minutes: 0, night_minutes: 0, late_count: 0 }
    const items = summaryItems(zero, legacy)
    expect(items.map((i) => i.label)).not.toContain('時間外')
    expect(items.some((i) => i.value.includes('0分'))).toBe(false)
    expect(items.filter((i) => i.value === NOT_COMPUTED)).toHaveLength(1)
    expect(items.map((i) => i.label)).toContain('未確認の日')
    expect(items.find((i) => i.value === NOT_COMPUTED)?.alert).toBe(true)
    expect(items.find((i) => i.label === '労働時間')?.value).toBe('160時間')
  })

  it('calculation の無い応答は計算しているものとみなす', () => {
    expect(isComputed(undefined)).toBe(true)
    expect(isComputed(normal)).toBe(true)
    expect(isComputed(legacy)).toBe(false)
  })

  it('一覧の「確認してほしいこと」では「計算していません」と灰色で示す', () => {
    expect(levelLabel('unsupported')).toBe('計算していません')
    expect(levelTone('unsupported')).toBe('gray')
  })
})

describe('労働時間制の選択肢', () => {
  const systems: WorkSystemOption[] = [
    { code: 'none', label: '通常の労働時間制（1日8時間・週40時間）', supported: true, note: '' },
    { code: '1month', label: '1か月単位の変形労働時間制', supported: false, note: '' },
    { code: 'flex', label: 'フレックスタイム制', supported: false, note: '' },
    { code: 'discretionary', label: '裁量労働制（専門業務型・企画業務型）', supported: false, note: '' },
  ]

  it('選べるのは対応している制度（通常の労働時間制）だけ', () => {
    const choices = workSystemChoices(systems, 'none')
    expect(choices.filter((c) => c.selectable).map((c) => c.code)).toEqual(['none'])
    expect(choices.map((c) => c.code)).toEqual(['none', '1month', 'flex', 'discretionary'])
  })

  it('以前に保存された未対応の制度は「いまの設定」として選んだままにできる（ほかの未対応の制度は選べない）', () => {
    const choices = workSystemChoices(systems, '1month')
    expect(choices.filter((c) => c.selectable).map((c) => c.code)).toEqual(['none', '1month'])
    expect(choices.find((c) => c.code === '1month')?.saved).toBe(true)
    expect(choices.find((c) => c.code === 'flex')?.selectable).toBe(false)
  })
})
