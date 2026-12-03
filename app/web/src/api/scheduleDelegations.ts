/**
 * 予定の代理（自分の予定をほかの人に任せる）の型と補助。
 *
 * 決まりの最終の判断はサーバー（持ち主はいつもログイン中の人・任された人は付け直せない・期限・無効のユーザーなど）。
 * 画面では、入力の途中で気づけるように、任せる人と期限だけ先に確かめる。
 */
import { api } from './client'

export type DelegationLevel = 'view' | 'edit' | 'edit_delete'
export type DelegationStatus = 'active' | 'stopped' | 'expired'

/** 任せる段階（画面の選択肢と説明）。 */
export const DELEGATION_LEVELS: { value: DelegationLevel; label: string; hint: string }[] = [
  { value: 'view', label: '見るだけ', hint: 'あなたの予定を見られます。入れる・変える・取り消すことはできません。' },
  { value: 'edit', label: '作る・変える', hint: 'あなたの予定を入れる・変えることができます。取り消すことはできません。' },
  { value: 'edit_delete', label: '作る・変える・消す', hint: 'あなたの予定を入れる・変える・取り消すことができます。' },
]

export interface ScheduleDelegation {
  id: number
  owner_user_id: number
  owner_name: string
  owner_department: string
  delegate_user_id: number
  delegate_name: string
  delegate_login_id: string
  delegate_department: string
  level: DelegationLevel
  level_label: string
  include_private: boolean
  /** 期限（日本時間の日付。その日まで効く。無ければ空） */
  expires_on: string
  expires_at: string
  /** active（効いている）/ stopped（止まっている）/ expired（期限切れ） */
  status: DelegationStatus
  status_label: string
  /** 止まっている理由（無効のユーザー・予定を見る権限が無いなど） */
  stop_reasons: string[]
  /** いま実際にできる段階（止まっている・期限切れのときは空） */
  effective_level: DelegationLevel | ''
  effective_label: string
  created_at: string
  created_by_name: string
  updated_at: string
  updated_by_name: string
  version: number
}

export interface MyDelegations {
  /** 自分が任せている代理 */
  granted: ScheduleDelegation[]
  /** 自分が任されている代理 */
  received: ScheduleDelegation[]
  /** 自分の予定を任せられる（社員名簿とひも付いている人） */
  can_grant: boolean
  /** 全員の代理の一覧を見て取り消せる（管理者） */
  can_manage_all: boolean
  today: string
}

export interface DelegateCandidate {
  id: number
  name: string
  login_id: string
  department: string
}

/** 入力中の代理（id が 0 なら新しく任せる）。 */
export interface DelegationDraft {
  id: number
  delegateUserId: string
  level: DelegationLevel
  includePrivate: boolean
  expiresOn: string
  version: number
}

export function emptyDelegationDraft(): DelegationDraft {
  return { id: 0, delegateUserId: '', level: 'view', includePrivate: false, expiresOn: '', version: 0 }
}

export function toDelegationDraft(d: ScheduleDelegation): DelegationDraft {
  return {
    id: d.id, delegateUserId: String(d.delegate_user_id), level: d.level, includePrivate: d.include_private,
    expiresOn: d.expires_on, version: d.version,
  }
}

/** 送る形（サーバーの scheduleDelegationReq と同じ項目。持ち主は送らない＝いつもログイン中の人）。 */
export function delegationBody(d: DelegationDraft) {
  return {
    delegate_user_id: d.delegateUserId ? Number(d.delegateUserId) : 0,
    level: d.level,
    include_private: d.includePrivate,
    expires_on: d.expiresOn,
    version: d.version,
  }
}

/** 入力の途中で気づけるように、画面でも先に確かめる（最終の判断はサーバー）。問題が無ければ null。 */
export function delegationDraftProblem(d: DelegationDraft, today: string, selfUserId?: number): string | null {
  if (!d.delegateUserId) return '予定を任せる人を選んでください。'
  if (selfUserId !== undefined && Number(d.delegateUserId) === selfUserId) return '自分を代理の人にはできません。'
  if (d.expiresOn && today && d.expiresOn < today) return '期限は、きょう以降の日にしてください（期限を付けないときは空にします）。'
  return null
}

export function delegationStatusTone(s: DelegationStatus): 'green' | 'orange' | 'gray' {
  switch (s) {
    case 'active': return 'green'
    case 'stopped': return 'orange'
    default: return 'gray'
  }
}

/** 期限の説明（「2026/9/30 まで」・「期限なし」）。 */
export function expiresText(expiresOn: string): string {
  if (!expiresOn) return '期限なし'
  const [y, m, d] = expiresOn.split('-').map(Number)
  return `${y}/${m}/${d} まで`
}

/** 非公開の予定の中身を見せるかの説明。 */
export function privateText(include: boolean): string {
  return include ? '中身も見せる' : '「予定あり」だけ'
}

export const scheduleDelegationsApi = {
  mine: () => api.get<MyDelegations>('/api/schedule/delegations'),
  candidates: () => api.get<{ items: DelegateCandidate[] }>('/api/schedule/delegations/candidates'),
  /** 全員の代理（schedule.delegation:manage の人だけ） */
  all: () => api.get<{ items: ScheduleDelegation[] }>('/api/schedule/delegations/all'),
  /** 任せる（同じ人に任せていれば、内容を変える） */
  grant: (d: DelegationDraft) =>
    api.post<{ item: ScheduleDelegation; message: string }>('/api/schedule/delegations', delegationBody(d)),
  update: (d: DelegationDraft) =>
    api.put<{ item: ScheduleDelegation; message: string }>(`/api/schedule/delegations/${d.id}`, delegationBody(d)),
  revoke: (id: number) => api.del<{ message: string }>(`/api/schedule/delegations/${id}`),
}
