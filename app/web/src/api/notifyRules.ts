/**
 * お知らせの宛先（お知らせの種類ごとに、いつも届く人のほかに、だれへ届けるか）の型と補助。
 *
 * 見る権限の無い人・ログインできない人・使っていない機能のお知らせは、サーバーが送るときに除く。
 * 画面は「だれに届くか」を確かめて保存するだけ（判断はサーバー）。
 */
import { api } from './client'

export type TargetKind = 'role' | 'department' | 'user'

export interface NotifyTarget {
  kind: TargetKind
  role_id: number | null
  department_id: number | null
  include_children: boolean
  user_id: number | null
  /** 画面に出す名前（サーバーが付ける。保存前は画面で付ける） */
  label: string
  /** 削除された・ログインできなくなった宛先（だれにも届かない） */
  missing: boolean
}

export interface NotifyDefaults {
  /** いつも届く人（例: 担当の人・管理者） */
  labels: string[]
  note: string
  /** いつも届く人を変える画面（無ければ空） */
  link: string
  /** この種類のお知らせそのものを止めている */
  paused: boolean
}

export interface NotifyCategory {
  code: string
  label: string
  group: string
  description: string
  defaults: NotifyDefaults
  module_enabled: boolean
  module_names: string[]
  permission: string
  permission_label: string
  item_note: string
  targets: NotifyTarget[]
  version: number
  updated_at: string
  updated_by_name: string
}

export interface NotifyOption {
  id: number
  name: string
  hint: string
  /** 部署の階層の深さ（字下げに使う） */
  depth: number
}

export interface NotifyOptions {
  roles: NotifyOption[]
  departments: NotifyOption[]
  users: NotifyOption[]
}

export interface NotifyRulesResponse {
  items: NotifyCategory[]
  options: NotifyOptions
  max_targets: number
}

export interface NotifyPerson {
  user_id: number
  name: string
  department: string
  via: string[]
  reason?: string
}

export interface NotifyPreview {
  recipients: NotifyPerson[]
  skipped: NotifyPerson[]
  module_off: boolean
  item_note: string
}

export const TARGET_KIND_LABELS: Record<TargetKind, string> = {
  role: '役割を持つ人（例: 承認者）',
  department: '部署の人',
  user: '特定の人',
}

/** 送る形。サーバーの notifyrule.Target と同じ項目だけにし、種類に関係の無い番号は空にする。 */
export function targetBody(t: NotifyTarget) {
  return {
    kind: t.kind,
    role_id: t.kind === 'role' ? t.role_id : null,
    department_id: t.kind === 'department' ? t.department_id : null,
    include_children: t.kind === 'department' ? t.include_children : false,
    user_id: t.kind === 'user' ? t.user_id : null,
  }
}

/** 同じ宛先か（同じものを重ねて追加しないため）。 */
export function sameTarget(a: NotifyTarget, b: NotifyTarget): boolean {
  if (a.kind !== b.kind) return false
  switch (a.kind) {
    case 'role': return a.role_id === b.role_id
    case 'department': return a.department_id === b.department_id && a.include_children === b.include_children
    case 'user': return a.user_id === b.user_id
  }
}

/** 選択肢から宛先の名前を作る（保存前の表示用。保存するとサーバーが付けた名前に置き換わる）。 */
export function targetLabel(t: NotifyTarget, options: NotifyOptions): string {
  switch (t.kind) {
    case 'role': {
      const r = options.roles.find((o) => o.id === t.role_id)
      return `役割「${r?.name ?? '？'}」`
    }
    case 'department': {
      const d = options.departments.find((o) => o.id === t.department_id)
      return `部署「${d?.name ?? '？'}」${t.include_children ? '（配下の部署も含む）' : ''}`
    }
    case 'user': {
      const u = options.users.find((o) => o.id === t.user_id)
      return `${u?.name ?? '？'} さん`
    }
  }
}

/** 新しい宛先を作る。 */
export function newTarget(kind: TargetKind, id: number, includeChildren = false): NotifyTarget {
  return {
    kind,
    role_id: kind === 'role' ? id : null,
    department_id: kind === 'department' ? id : null,
    include_children: kind === 'department' ? includeChildren : false,
    user_id: kind === 'user' ? id : null,
    label: '',
    missing: false,
  }
}

export const notifyRulesApi = {
  list: () => api.get<NotifyRulesResponse>('/api/notification-rules'),
  save: (code: string, targets: NotifyTarget[], version: number) =>
    api.put<{ item: NotifyCategory; message: string }>(
      `/api/notification-rules/${encodeURIComponent(code)}`,
      { targets: targets.map(targetBody), version },
    ),
  preview: (code: string, targets: NotifyTarget[]) =>
    api.post<NotifyPreview>(
      `/api/notification-rules/${encodeURIComponent(code)}/preview`,
      { targets: targets.map(targetBody) },
    ),
}
