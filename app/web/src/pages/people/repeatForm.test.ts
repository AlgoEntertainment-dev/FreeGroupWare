import { describe, expect, it } from 'vitest'
import type { RepeatRule } from '../../api/schedule'
import { defaultRepeat, eventKey, formFromRepeat, maxUntil, monthlySkipNote, repeatSummary, toRepeatPayload, weekdayOf } from './repeatForm'

function rule(extra: Partial<RepeatRule>): RepeatRule {
  return { freq: 'weekly', interval: 1, weekdays: [1], until: '', count: 0, text: '', first_date: '', last_date: '', total: 0, ...extra }
}

describe('予定のくり返しの入力', () => {
  it('くり返しを選んだときは、始まりの日の曜日と 3 か月後を初期値にする', () => {
    expect(defaultRepeat('2026-09-14', 'weekly')).toEqual({ freq: 'weekly', interval: '1', weekdays: [1], end: 'until', until: '2026-12-14', count: '10' })
    expect(weekdayOf('2026-09-13')).toBe(0)
    expect(defaultRepeat('2026-09-14').freq).toBe('')
  })

  it('終わりの日に選べるのは 2 年後の前日まで（うるう日から始めても）', () => {
    expect(maxUntil('2026-09-14')).toBe('2028-09-13')
    expect(maxUntil('2028-02-29')).toBe('2030-02-28')
  })

  it('保存に送る形にする（くり返さないなら null。終わりは日付か回数の一方だけ）', () => {
    const f = { ...defaultRepeat('2026-09-14', 'weekly'), weekdays: [3, 1], interval: '2' }
    expect(toRepeatPayload(f)).toEqual({ freq: 'weekly', interval: 2, weekdays: [1, 3], until: '2026-12-14', count: 0 })
    expect(toRepeatPayload({ ...f, freq: 'monthly', end: 'count', count: ' 12 ' })).toEqual({ freq: 'monthly', interval: 2, weekdays: [], until: '', count: 12 })
    expect(toRepeatPayload({ ...f, freq: 'daily', interval: '' })?.interval).toBe(0)
    expect(toRepeatPayload({ ...f, freq: '' })).toBeNull()
  })

  it('サーバーと同じ書き方で説明する', () => {
    const f = defaultRepeat('2026-09-14', 'weekly')
    expect(repeatSummary({ ...f, weekdays: [3, 1], until: '2026-12-21' }, '2026-09-14')).toBe('毎週 月・水曜日（2026/12/21 まで）')
    expect(repeatSummary({ ...f, interval: '2', weekdays: [4, 2], until: '2026-10-16' }, '2026-09-14')).toBe('2 週間ごとの 火・木曜日（2026/10/16 まで）')
    expect(repeatSummary({ ...f, weekdays: [0, 6] }, '2026-09-14')).toBe('毎週 土・日曜日（2026/12/14 まで）')
    expect(repeatSummary({ ...f, freq: 'daily', end: 'count', count: '10' }, '2026-09-14')).toBe('毎日（10 回）')
    expect(repeatSummary({ ...f, freq: 'daily', interval: '3', end: 'count', count: '4' }, '2026-09-14')).toBe('3 日ごと（4 回）')
    expect(repeatSummary({ ...f, freq: 'monthly', end: 'count', count: '6' }, '2026-01-31')).toBe('毎月 31 日（6 回）')
    expect(repeatSummary({ ...f, freq: 'monthly', interval: '2', end: 'count', count: '3' }, '2026-11-15')).toBe('2 か月ごとの 15 日（3 回）')
    expect(repeatSummary({ ...f, freq: '' }, '2026-09-14')).toBe('')
  })

  it('予定の決まりから入力の値に戻す。「これ以降」を変えるときは残りの回数にする', () => {
    expect(formFromRepeat(rule({ weekdays: [1, 3], until: '2026-12-21' }), '2026-09-14')).toEqual({
      freq: 'weekly', interval: '1', weekdays: [1, 3], end: 'until', until: '2026-12-21', count: '10',
    })
    expect(formFromRepeat(rule({ count: 6 }), '2026-09-14').count).toBe('6')
    expect(formFromRepeat(rule({ count: 6 }), '2026-10-05', 4)).toMatchObject({ end: 'count', count: '3' })
    expect(formFromRepeat(rule({ freq: 'monthly', weekdays: [], count: 3 }), '2026-09-30').weekdays).toEqual([3])
    expect(formFromRepeat(null, '2026-09-14').freq).toBe('')
  })

  it('毎月で、その日が無い月があるときだけ注意する', () => {
    expect(monthlySkipNote('2026-01-31')).toBe('31 日が無い月（2・4・6・9・11 月）はとばします。')
    expect(monthlySkipNote('2026-01-30')).toContain('2 月')
    expect(monthlySkipNote('2026-01-29')).toContain('うるう年')
    expect(monthlySkipNote('2026-01-28')).toBe('')
  })

  it('一覧では、くり返しの回を日付で見分ける', () => {
    expect(eventKey({ id: 7, occurrence_date: '2026-09-21' })).toBe('7@2026-09-21')
    expect(eventKey({ id: 8, occurrence_date: '' })).toBe('8')
  })
})
