/**
 * 代理承認の設定（出張やお休みのあいだ、ほかの承認者に代わりに承認してもらう）の型と補助。
 *
 * 決まりの最終の判断はサーバー（自分を代理にしない・期間の重なり・代理の代理など）。
 * 画面では、入力の途中で気づけるように日付の前後だけ先に確かめる。
 */
import { api, query } from './client'

export type DelegationStatus = 'scheduled' | 'active' | 'expired' | 'ended'

export interface Delegation {
  id: number
  from_user_id: number
  from_name: string
  from_department: string
  to_user_id: number
  to_name: string
  to_department: string
  starts_on: string
  ends_on: string
  /** 「2026/9/1(火)〜2026/9/3(木)」 */
  period_label: string
  reason: string
  is_active: boolean
  status: DelegationStatus
  status_label: string
  created_at: string
  created_by_name: string
  updated_at: string
  updated_by_name: string
  version: number
  /** 見ている人が変更・終了できるか */
  can_manage: boolean
}

export interface DelegationList {
  items: Delegation[]
  /** 自分の代理を頼める（承認の権限がある） */
  can_create_own: boolean
  /** ほかの人の代理も設定できる（管理者など） */
  can_manage_others: boolean
  /** 全員分を見られる */
  can_view_all: boolean
  /** きょう（日本時間。期間の判定に使う日付） */
  today: string
}

export interface DelegationCandidate {
  id: number
  name: string
  department: string
}

/** 入力中の代理（id が 0 なら新しく頼む）。 */
export interface DelegationDraft {
  id: number
  fromUserId: string
  toUserId: string
  startsOn: string
  endsOn: string
  reason: string
  version: number
  /** 始まっている代理（開始日は変えられない） */
  started: boolean
}

export function emptyDelegationDraft(today: string, fromUserId = ''): DelegationDraft {
  return { id: 0, fromUserId, toUserId: '', startsOn: today, endsOn: today, reason: '', version: 0, started: false }
}

export function toDelegationDraft(d: Delegation, today: string): DelegationDraft {
  return {
    id: d.id,
    fromUserId: String(d.from_user_id),
    toUserId: String(d.to_user_id),
    startsOn: d.starts_on,
    endsOn: d.ends_on,
    reason: d.reason,
    version: d.version,
    started: d.starts_on <= today,
  }
}

/** 送る形。サーバーの delegationReq と同じ項目（未知の項目はサーバーが拒否する）。 */
export function delegationBody(d: DelegationDraft) {
  return {
    from_user_id: d.fromUserId ? Number(d.fromUserId) : 0,
    to_user_id: d.toUserId ? Number(d.toUserId) : 0,
    starts_on: d.startsOn,
    ends_on: d.endsOn,
    reason: d.reason.trim(),
    version: d.version,
  }
}

/** 入力の途中で気づけるように、画面でも先に確かめる（最終の判断はサーバー）。問題が無ければ null。 */
export function draftProblem(d: DelegationDraft, today: string): string | null {
  if (!d.toUserId) return '代理の人を選んでください。'
  if (d.fromUserId && d.fromUserId === d.toUserId) return '本来の承認者と同じ人は、代理の人にできません。'
  if (!d.startsOn || !d.endsOn) return '期間（開始日と終了日）を入れてください。'
  if (d.endsOn < d.startsOn) return '終了日は、開始日と同じ日か、それより後の日にしてください。'
  if (d.endsOn < today) return '終了日は、きょう以降の日にしてください。'
  if (!d.started && d.startsOn < today) return '開始日は、きょう以降の日にしてください。'
  return null
}

export function statusTone(s: DelegationStatus): 'green' | 'blue' | 'gray' {
  switch (s) {
    case 'active': return 'green'
    case 'scheduled': return 'blue'
    default: return 'gray'
  }
}

export const delegationsApi = {
  list: (view: 'mine' | 'all', includeClosed: boolean) =>
    api.get<DelegationList>(
      `/api/approval-delegations${query({ view: view === 'all' ? 'all' : '', include_closed: includeClosed ? '1' : '' })}`,
    ),
  candidates: () => api.get<{ items: DelegationCandidate[] }>('/api/approval-delegations/candidates'),
  /** requestKey は送信の識別子（api/submit.ts。押し直しても代理は 1 件だけ設定される） */
  create: (d: DelegationDraft, requestKey: string) =>
    api.post<{ item: Delegation; message: string }>('/api/approval-delegations', { ...delegationBody(d), request_key: requestKey }),
  update: (d: DelegationDraft) =>
    api.put<{ item: Delegation; message: string }>(`/api/approval-delegations/${d.id}`, delegationBody(d)),
  /** requestKey は送信の識別子（押し直しても 1 回だけ終わらせ、成功として返る） */
  end: (d: Delegation, requestKey: string) =>
    api.post<{ item: Delegation; message: string }>(`/api/approval-delegations/${d.id}/end`, { version: d.version, request_key: requestKey }),
}
