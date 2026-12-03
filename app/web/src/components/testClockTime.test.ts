import { describe, expect, it } from 'vitest'
import { formatBusinessTime } from './testClockTime'

describe('formatBusinessTime（テスト用の時計の案内の業務の時刻）', () => {
  it('サーバーの時刻（UTC）を日本時間で出す。日付の境目も日本時間で変わる', () => {
    expect(formatBusinessTime('2027-03-31T14:55:00Z')).toBe('2027/03/31 23:55')
    expect(formatBusinessTime('2027-03-31T15:05:00Z')).toBe('2027/04/01 00:05')
    expect(formatBusinessTime('2028-02-28T15:00:00Z')).toBe('2028/02/29 00:00')
  })
  it('時刻が無い・読めないときも画面を壊さない', () => {
    expect(formatBusinessTime(undefined)).toBe('不明')
    expect(formatBusinessTime('')).toBe('不明')
    expect(formatBusinessTime('not-a-time')).toBe('not-a-time')
  })
})
