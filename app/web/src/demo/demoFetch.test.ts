import { describe, expect, it } from 'vitest'
import { buildDemoIndex, demoAnswer, demoKey } from './demoFetch'
import type { DemoData } from './demoFetch'

const r = (body: string) => ({ status: 200, type: 'application/json', body })
const data: DemoData = {
  captured_at: '2026-11-24T00:00:00Z',
  responses: {
    '/api/auth/me': r('"me"'),
    '/api/quotes?status=draft&page=1': r('"draft"'),
    '/api/quotes': r('"all"'),
    '/api/schedule?from=2026-11-23&to=2026-11-29': r('"week"'),
  },
}
const index = buildDemoIndex(data)

describe('お試し版の返事の選び方', () => {
  it('問い合わせの並び順が違っても、同じ記録を返す', () => {
    expect(demoKey('/api/quotes', '?status=draft&page=1')).toBe(demoKey('/api/quotes', '?page=1&status=draft'))
    expect(demoAnswer(index, 'GET', '/api/quotes', '?page=1&status=draft').body).toBe('"draft"')
  })

  it('条件が違うだけなら、条件の無い記録を代わりに返す', () => {
    expect(demoAnswer(index, 'GET', '/api/quotes', '?status=issued').body).toBe('"all"')
  })

  it('条件の無い記録が無ければ、最初に記録したものを返す', () => {
    expect(demoAnswer(index, 'GET', '/api/schedule', '?from=2027-01-04&to=2027-01-10').body).toBe('"week"')
  })

  it('記録の無い画面は、見本が無いと返す', () => {
    const a = demoAnswer(index, 'GET', '/api/quotes/999', '')
    expect(a.status).toBe(404)
    expect(a.body).toContain('demo_missing')
  })

  it('保存・削除は親機へ届けず、お試し版ではできないと返す', () => {
    for (const m of ['POST', 'PATCH', 'PUT', 'DELETE']) {
      const a = demoAnswer(index, m, '/api/quotes', '')
      expect(a.status).toBe(403)
      expect(a.body).toContain('demo_readonly')
    }
  })

  it('ログアウトは成功として返す', () => {
    expect(demoAnswer(index, 'POST', '/api/auth/logout', '').status).toBe(200)
  })
})
