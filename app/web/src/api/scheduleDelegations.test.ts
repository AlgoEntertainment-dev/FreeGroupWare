import { describe, expect, it } from 'vitest'
import {
  delegationBody, delegationDraftProblem, delegationStatusTone, emptyDelegationDraft, expiresText, privateText, toDelegationDraft,
} from './scheduleDelegations'
import type { ScheduleDelegation } from './scheduleDelegations'

describe('予定の代理の入力', () => {
  it('任せる人を選ぶまで・自分を選んだとき・きのうまでの期限は、送る前に知らせる', () => {
    const d = emptyDelegationDraft()
    expect(delegationDraftProblem(d, '2026-09-15')).toBe('予定を任せる人を選んでください。')
    expect(delegationDraftProblem({ ...d, delegateUserId: '7' }, '2026-09-15', 7)).toBe('自分を代理の人にはできません。')
    expect(delegationDraftProblem({ ...d, delegateUserId: '8', expiresOn: '2026-09-14' }, '2026-09-15')).toContain('きょう以降')
    expect(delegationDraftProblem({ ...d, delegateUserId: '8', expiresOn: '2026-09-15' }, '2026-09-15')).toBeNull()
    expect(delegationDraftProblem({ ...d, delegateUserId: '8' }, '2026-09-15')).toBeNull()
  })

  it('送る形には持ち主を入れない（持ち主はいつもログイン中の人）', () => {
    const body = delegationBody({ id: 3, delegateUserId: '8', level: 'edit', includePrivate: true, expiresOn: '', version: 2 })
    expect(body).toEqual({ delegate_user_id: 8, level: 'edit', include_private: true, expires_on: '', version: 2 })
    expect('owner_user_id' in body).toBe(false)
  })

  it('一覧の行から入力に戻せる', () => {
    const row = {
      id: 5, delegate_user_id: 9, level: 'edit_delete', include_private: false, expires_on: '2026-10-31', version: 4,
    } as ScheduleDelegation
    expect(toDelegationDraft(row)).toEqual({ id: 5, delegateUserId: '9', level: 'edit_delete', includePrivate: false, expiresOn: '2026-10-31', version: 4 })
  })

  it('状態の色・期限と非公開の中身の説明', () => {
    expect(delegationStatusTone('active')).toBe('green')
    expect(delegationStatusTone('stopped')).toBe('orange')
    expect(delegationStatusTone('expired')).toBe('gray')
    expect(expiresText('')).toBe('期限なし')
    expect(expiresText('2026-09-30')).toBe('2026/9/30 まで')
    expect(privateText(true)).toBe('中身も見せる')
    expect(privateText(false)).toBe('「予定あり」だけ')
  })
})
