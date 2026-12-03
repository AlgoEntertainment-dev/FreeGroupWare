import { describe, expect, it } from 'vitest'
import type { ScheduleLeave } from './schedule'
import { leaveOn, leaveText } from './schedule'

// 予定の画面に重ねて出す休暇の印の文言と、日・人ごとの選び方。

const others: ScheduleLeave = {
  key: 'leave-3-2026-09-15-am', employee_id: 3, employee_name: '佐藤 花子', date: '2026-09-15', unit: 'am', label: '休暇（午前）', own: false,
}
const mine: ScheduleLeave = {
  key: 'leave-7-2026-09-15-full', employee_id: 7, employee_name: '鈴木 一郎', date: '2026-09-15', unit: 'full', label: '休暇', own: true,
  type_name: '年次有給休暇', request_id: 42,
}

describe('休暇の印の文言', () => {
  it('本人以外は、名前と「休暇」・午前午後だけ', () => {
    expect(leaveText(others, true)).toBe('佐藤 花子 休暇（午前）')
    expect(leaveText(others, false)).toBe('休暇（午前）')
  })

  it('本人の休暇だけ、休暇の種類を添える', () => {
    expect(leaveText(mine, false)).toBe('休暇・年次有給休暇')
    expect(leaveText(mine, true)).toBe('鈴木 一郎 休暇・年次有給休暇')
  })

  it('本人以外の休暇に種類が付いてきても表示しない', () => {
    expect(leaveText({ ...others, type_name: '特別休暇（慶弔など）' }, true)).toBe('佐藤 花子 休暇（午前）')
  })
})

describe('その日の休暇', () => {
  const list = [others, mine, { ...others, key: 'leave-3-2026-09-16-full', date: '2026-09-16', unit: 'full' as const, label: '休暇' }]

  it('その日の休暇だけを選ぶ', () => {
    expect(leaveOn(list, '2026-09-15').map((l) => l.key)).toEqual([others.key, mine.key])
    expect(leaveOn(list, '2026-09-17')).toEqual([])
  })

  it('人を指定すると、その人の休暇だけ', () => {
    expect(leaveOn(list, '2026-09-15', 7).map((l) => l.key)).toEqual([mine.key])
    expect(leaveOn(list, '2026-09-16', 7)).toEqual([])
  })
})
