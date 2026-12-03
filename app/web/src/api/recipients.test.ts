import { describe, expect, it } from 'vitest'
import { delegationBody, draftProblem, emptyDelegationDraft, statusTone, toDelegationDraft } from './delegations'
import type { Delegation } from './delegations'
import { newTarget, sameTarget, targetBody, targetLabel } from './notifyRules'
import type { NotifyOptions } from './notifyRules'

// サーバーの delegationReq / notifyrule.Target と同じ項目。
// サーバーは未知の項目を拒否する（綴り違いに気づくため）ので、ここがずれると保存できなくなる。
const DELEGATION_FIELDS = ['ends_on', 'from_user_id', 'reason', 'starts_on', 'to_user_id', 'version']
const TARGET_FIELDS = ['department_id', 'include_children', 'kind', 'role_id', 'user_id']

const today = '2026-09-11'

function delegation(over: Partial<Delegation> = {}): Delegation {
  return {
    id: 4, from_user_id: 2, from_name: '佐藤課長', from_department: '営業1課',
    to_user_id: 5, to_name: '高橋代理', to_department: '製造部',
    starts_on: '2026-09-10', ends_on: '2026-09-12', period_label: '', reason: '出張',
    is_active: true, status: 'active', status_label: '代理中',
    created_at: '', created_by_name: '', updated_at: '', updated_by_name: '', version: 3, can_manage: true,
    ...over,
  }
}

describe('代理承認の送信内容', () => {
  it('サーバーが受け付ける項目だけを、番号は数値にして送る', () => {
    const d = emptyDelegationDraft(today, '2')
    d.toUserId = '5'
    d.reason = '  出張のため  '
    const body = delegationBody(d)
    expect(Object.keys(body).sort()).toEqual(DELEGATION_FIELDS)
    expect(body).toMatchObject({ from_user_id: 2, to_user_id: 5, starts_on: today, ends_on: today, reason: '出張のため', version: 0 })
  })

  it('本来の承認者を選ばないときは 0 を送る（サーバーがログイン中の人にする）', () => {
    const d = emptyDelegationDraft(today)
    d.toUserId = '5'
    expect(delegationBody(d).from_user_id).toBe(0)
  })

  it('変更のときは版を送り、始まっている代理だと分かる', () => {
    const d = toDelegationDraft(delegation(), today)
    expect(d.version).toBe(3)
    expect(d.started).toBe(true)
    expect(toDelegationDraft(delegation({ starts_on: '2026-09-20', ends_on: '2026-09-21' }), today).started).toBe(false)
  })
})

describe('代理承認の入力の確認（画面で先に気づけるように）', () => {
  const base = () => ({ ...emptyDelegationDraft(today, '2'), toUserId: '5' })
  it('問題が無ければ null', () => {
    expect(draftProblem(base(), today)).toBeNull()
  })
  it('代理の人を選んでいない・本来の承認者と同じ人', () => {
    expect(draftProblem({ ...base(), toUserId: '' }, today)).toContain('代理の人を選んで')
    expect(draftProblem({ ...base(), toUserId: '2' }, today)).toContain('同じ人')
  })
  it('終了日が開始日より前・きのうに終わる・きのうから始まる', () => {
    expect(draftProblem({ ...base(), startsOn: '2026-09-13', endsOn: '2026-09-12' }, today)).toContain('開始日と同じ日か')
    expect(draftProblem({ ...base(), startsOn: '2026-09-10', endsOn: '2026-09-10', started: true }, today)).toContain('終了日は、きょう以降')
    expect(draftProblem({ ...base(), startsOn: '2026-09-10' }, today)).toContain('開始日は、きょう以降')
  })
  it('始まっている代理は、開始日がきのうでもよい（開始日は変えられない）', () => {
    expect(draftProblem({ ...base(), startsOn: '2026-09-10', endsOn: '2026-09-15', started: true }, today)).toBeNull()
  })
  it('状態の色', () => {
    expect(statusTone('active')).toBe('green')
    expect(statusTone('scheduled')).toBe('blue')
    expect(statusTone('ended')).toBe('gray')
    expect(statusTone('expired')).toBe('gray')
  })
})

describe('お知らせの宛先の送信内容', () => {
  const options: NotifyOptions = {
    roles: [{ id: 2, name: '承認者', hint: '', depth: 0 }],
    departments: [{ id: 7, name: '営業部', hint: '', depth: 0 }],
    users: [{ id: 9, name: '佐藤 花子', hint: '営業部', depth: 0 }],
  }

  it('サーバーが受け付ける項目だけを送り、種類に関係の無い番号は空にする', () => {
    const t = { ...newTarget('department', 7, true), role_id: 3, label: '部署「営業部」', missing: false }
    const body = targetBody(t)
    expect(Object.keys(body).sort()).toEqual(TARGET_FIELDS)
    expect(body).toEqual({ kind: 'department', role_id: null, department_id: 7, include_children: true, user_id: null })
    expect(targetBody(newTarget('user', 9)).include_children).toBe(false)
  })

  it('同じ宛先は重ねない（部署は配下を含めるかも区別する）', () => {
    expect(sameTarget(newTarget('role', 2), newTarget('role', 2))).toBe(true)
    expect(sameTarget(newTarget('role', 2), newTarget('user', 2))).toBe(false)
    expect(sameTarget(newTarget('department', 7, true), newTarget('department', 7, false))).toBe(false)
  })

  it('選択肢から保存前の表示名を作る', () => {
    expect(targetLabel(newTarget('role', 2), options)).toBe('役割「承認者」')
    expect(targetLabel(newTarget('department', 7, true), options)).toBe('部署「営業部」（配下の部署も含む）')
    expect(targetLabel(newTarget('user', 9), options)).toBe('佐藤 花子 さん')
  })
})
