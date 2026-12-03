import { afterEach, describe, expect, it, vi } from 'vitest'
import { clockOffsetMs, clockSkewMinutes, resetServerClock, serverToday, setServerClock, tokyoDate } from './clock'

afterEach(() => {
  resetServerClock()
  vi.useRealTimers()
})

describe('親機の時計', () => {
  it('通信にかかった時間の半分を差し引いて、ずれを求める', () => {
    // パソコンの 1000 に送り、1200 に受け取った。親機はその間（1100 のころ）に 61100 と答えた → 親機が 60 秒進んでいる
    expect(setServerClock(new Date(61_100).toISOString(), 1_000, 1_200)).toBe(60_000)
    expect(clockOffsetMs()).toBe(60_000)
  })

  it('時刻が読めなければ、前のずれのまま', () => {
    setServerClock(new Date(61_100).toISOString(), 1_000, 1_200)
    expect(setServerClock(undefined, 0, 0)).toBe(60_000)
    expect(setServerClock('だめ', 0, 0)).toBe(60_000)
  })

  it('「今日」はパソコンの時計ではなく親機の時計の日本時間で決める', () => {
    vi.useFakeTimers()
    // パソコンは 2026-09-13 23:50（日本時間）。親機は 20 分進んでいて、もう 9 月 14 日
    const pc = Date.parse('2026-09-13T14:50:00Z')
    vi.setSystemTime(pc)
    expect(serverToday()).toBe('2026-09-13')
    setServerClock(new Date(pc + 20 * 60_000).toISOString(), pc, pc)
    expect(serverToday()).toBe('2026-09-14')
    expect(tokyoDate(new Date('2026-09-13T15:00:00Z'))).toBe('2026-09-14')
  })

  it('3 分より大きくずれていたら、ずれの分数を知らせる', () => {
    expect(clockSkewMinutes(0)).toBe(0)
    expect(clockSkewMinutes(3 * 60_000)).toBe(0)
    expect(clockSkewMinutes(-(3 * 60_000 + 1))).toBe(3)
    expect(clockSkewMinutes(12 * 60_000 + 20_000)).toBe(12)
  })
})
