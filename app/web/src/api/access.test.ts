import { describe, expect, it } from 'vitest'
import { needsText, normalizeChoice, strongNeedsLevel } from './access'
import type { AccessFeature } from './access'

const f = (over: Partial<AccessFeature> & { key: string }): AccessFeature => ({
  group: '販売', label: over.key, module_enabled: true, levels: ['none', 'read', 'write'], ...over,
})

const customer = f({ key: 'customer', label: 'お客様', read: ['sales.customer:read'], write: ['sales.customer:create'], strong: [{ perm: 'sales.customer:delete', label: '削除', kind: 'delete' }] })
const quote = f({ key: 'quote', label: '見積', read: ['sales.quote:read'], write: ['sales.quote:create'], needs_for_write: ['customer'] })
const report = f({ key: 'report', label: '売上集計', read: ['sales.report:read'], levels: ['none', 'read'] })
const approve = f({ key: 'approve', label: '申請の承認', group: '申請・承認', levels: ['none'], strong: [{ perm: 'approval.request:approve', label: '承認', kind: 'approve' }] })
const dept = f({ key: 'department', label: '部署', always_read: true, levels: ['read', 'write'], write: ['core.department:create'], strong: [{ perm: 'core.department:delete', label: '削除', kind: 'delete' }] })
const off = f({ key: 'claim', label: 'クレーム', module_enabled: false, read: ['claim.claim:read'] })
const all = [customer, quote, report, approve, dept, off]

describe('normalizeChoice', () => {
  it('利用不可・選べない段階・会社で使っていない機能は送らない', () => {
    const c = normalizeChoice(all, { customer: 'none', report: 'write', claim: 'read', quote: 'write' }, [])
    expect(c.features).toEqual({ quote: 'write' })
  })
  it('閲覧の無い機能の強い操作は送らない（段階を下げたら外す）', () => {
    expect(normalizeChoice(all, { customer: 'none' }, ['sales.customer:delete']).strong).toEqual([])
    expect(normalizeChoice(all, { customer: 'read' }, ['sales.customer:delete']).strong).toEqual(['sales.customer:delete'])
  })
  it('段階の無い機能（承認）と、閲覧がだれにでも付く機能（部署）の強い操作は、そのまま送る', () => {
    const c = normalizeChoice(all, {}, ['approval.request:approve', 'core.department:delete', 'approval.request:approve'])
    expect(c.strong).toEqual(['approval.request:approve', 'core.department:delete'])
  })
  it('知らない強い操作は送らない', () => {
    expect(normalizeChoice(all, {}, ['core.role:update']).strong).toEqual([])
  })
})

describe('strongNeedsLevel', () => {
  it('閲覧・作成の段階がある機能は、閲覧以上が要る', () => {
    expect(strongNeedsLevel(customer)).toBe(true)
    expect(strongNeedsLevel(approve)).toBe(false)
    expect(strongNeedsLevel(dept)).toBe(false)
  })
})

describe('needsText', () => {
  it('作成・変更に要るほかの機能を、変更は付かないと添えて示す', () => {
    expect(needsText(quote, all)).toBe('作成・変更にすると、「お客様」の閲覧も付きます（「お客様」の変更は付きません）。')
    expect(needsText(customer, all)).toBe('')
  })
})
