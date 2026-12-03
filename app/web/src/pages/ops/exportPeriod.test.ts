import { describe, expect, it } from 'vitest'
import {
  addMonthsYM, monthEndISO, monthLabel, monthOptions, monthStartISO, monthsBetween, periodPresets, withFormat,
} from './exportPeriod'

describe('期間を選んで保存するときの日付の計算', () => {
  it('月の初日と末日（うるう年も）', () => {
    expect(monthStartISO('2026-09-11')).toBe('2026-09-01')
    expect(monthEndISO('2026-02-10')).toBe('2026-02-28')
    expect(monthEndISO('2028-02-10')).toBe('2028-02-29')
    expect(monthEndISO('2026-12-31')).toBe('2026-12-31')
    expect(monthEndISO('2026-04-01')).toBe('2026-04-30')
  })

  it('月を足す・引く（年をまたぐ）', () => {
    expect(addMonthsYM('2026-01', -1)).toBe('2025-12')
    expect(addMonthsYM('2026-11', 3)).toBe('2027-02')
    expect(addMonthsYM('2026-09', -5)).toBe('2026-04')
  })

  it('早見の期間: 先月は月末まで、今月と今年はきょうまで', () => {
    const p = periodPresets('2026-03-15')
    expect(p.find((x) => x.key === 'this')).toMatchObject({ from: '2026-03-01', to: '2026-03-15' })
    expect(p.find((x) => x.key === 'last')).toMatchObject({ from: '2026-02-01', to: '2026-02-28' })
    expect(p.find((x) => x.key === 'year')).toMatchObject({ from: '2026-01-01', to: '2026-03-15' })
    expect(periodPresets('2026-01-05').find((x) => x.key === 'last')).toMatchObject({ from: '2025-12-01', to: '2025-12-31' })
  })
})

describe('月ごとの集計の月', () => {
  it('選択肢は今月から新しい順', () => {
    expect(monthOptions('2026-01-20', 3)).toEqual([
      { value: '2026-01', label: '2026年1月' },
      { value: '2025-12', label: '2025年12月' },
      { value: '2025-11', label: '2025年11月' },
    ])
  })

  it('月の数は両端を含む（逆の順は 0 以下）', () => {
    expect(monthsBetween('2025-11', '2026-04')).toBe(6)
    expect(monthsBetween('2026-04', '2026-04')).toBe(1)
    expect(monthsBetween('2026-05', '2026-04')).toBeLessThanOrEqual(0)
    expect(monthLabel('2026-04')).toBe('2026年4月')
  })

  it('形式の付け方は「⬇ 保存する」と同じ', () => {
    expect(withFormat('/api/items/export', 'xlsx')).toBe('/api/items/export?format=xlsx')
    expect(withFormat('/api/items/export?q=a', 'csv')).toBe('/api/items/export?q=a&format=csv')
  })
})
