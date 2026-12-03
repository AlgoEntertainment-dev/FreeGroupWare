import { describe, expect, it } from 'vitest'
import { safeNext } from './loginNext'

describe('ログインのあとに戻る画面（?next=）', () => {
  it('この画面の中の場所は、そのまま戻る', () => {
    expect(safeNext('/customers/3')).toBe('/customers/3')
    expect(safeNext('/quotes?view=mine')).toBe('/quotes?view=mine')
  })

  it('ほかのサイト・ログインの画面・空は、ホームへ戻す（ログインを使ってよそへ飛ばされない）', () => {
    for (const v of [null, '', 'https://evil.example/', '//evil.example/', '/\\evil.example', 'javascript:alert(1)', 'customers', '/login', '/login?next=/x']) {
      expect(safeNext(v), String(v)).toBe('/')
    }
  })
})
