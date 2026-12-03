/** 人ごとの使える機能（管理者が、役割とは別に、人ごとに使える機能を選ぶ）。 */

export type AccessLevel = 'none' | 'read' | 'write'
export type AccessMode = 'role' | 'individual'
export type StrongKind = 'approve' | 'delete' | 'confirm' | 'export' | 'manage'

export interface StrongOp {
  perm: string
  label: string
  kind: StrongKind
}

export interface AccessFeature {
  key: string
  group: string
  label: string
  module?: string
  module_name?: string
  module_enabled: boolean
  read?: string[]
  write?: string[]
  strong?: StrongOp[]
  read_label?: string
  write_label?: string
  needs_for_write?: string[]
  always_read?: boolean
  note?: string
  levels: AccessLevel[]
}

export interface AccessCatalog {
  groups: string[]
  features: AccessFeature[]
  levels: { value: AccessLevel; label: string }[]
  basic: { key: string; description: string }[]
}

export interface FeatureState {
  key: string
  level: AccessLevel
  strong: string[]
  scope?: string
  scope_label?: string
}

export interface AccessChoice {
  features: Record<string, AccessLevel>
  strong: string[]
}

/** 「ユーザーの管理」を任せるときの範囲。 */
export type ManageKind = 'all' | 'departments' | 'own_department' | 'own_department_tree' | 'users' | 'none'

export interface NamedRef {
  id: number
  name: string
}

export interface ManageScope {
  kind: ManageKind
  kind_label: string
  text: string
  department_ids: number[]
  user_ids: number[]
  departments: NamedRef[]
  users: NamedRef[]
  needs_confirm: boolean
  source: string
  granted_by_name?: string
  granted_at?: string
  note?: string
  options?: {
    kinds: { value: ManageKind; label: string }[]
    departments: NamedRef[]
    note: string
  }
}

/** 保存のときに送る範囲の指定。 */
export interface ManageScopeInput {
  kind: ManageKind
  department_ids: number[]
  user_ids: number[]
}

/** 「ユーザー」の管理を任せるかどうか（この権限を選んだら、範囲も選ぶ）。 */
export const USER_MANAGE_PERMS = [
  'core.user:read', 'core.user:create', 'core.user:update', 'core.user:delete', 'core.user:reset_password',
]

export interface UserAccess {
  user: {
    id: number
    login_id: string
    display_name: string
    roles: string[]
    is_admin: boolean
    version: number
    access_mode: AccessMode
    is_self: boolean
  }
  mode: AccessMode
  choice: AccessChoice
  role_states: FeatureState[]
  states: FeatureState[]
  effective: Record<string, string>
  edit_block: string
  manage_scope: ManageScope
}

export interface AccessPlan {
  mode: AccessMode
  effective: Record<string, string>
  states: FeatureState[]
  added: { feature: string; because: string }[]
  notices: string[]
  more: string[]
  less: string[]
  manage_scope?: ManageScope
}

export const LEVEL_LABEL: Record<AccessLevel, string> = {
  none: '利用不可',
  read: '閲覧のみ',
  write: '作成・変更可能',
}

export const STRONG_KIND_LABEL: Record<StrongKind, string> = {
  approve: '承認',
  delete: '削除・取消',
  confirm: '確定',
  export: '持ち出し',
  manage: '管理',
}

/** 強い操作を選ぶのに、その機能の閲覧以上が要るか（サーバーの StrongNeedsLevel と同じ決まり）。 */
export function strongNeedsLevel(f: AccessFeature): boolean {
  return ((f.read?.length ?? 0) > 0 || (f.write?.length ?? 0) > 0) && !f.always_read
}

/**
 * 画面の選択を、送る形に整える。
 *   - 会社で使っていない機能・その機能で選べない段階は送らない
 *   - 閲覧が要る強い操作は、その機能を閲覧以上にしているときだけ送る（段階を下げたら外す）
 */
export function normalizeChoice(
  features: AccessFeature[], levels: Record<string, AccessLevel>, strong: string[],
): AccessChoice {
  const out: AccessChoice = { features: {}, strong: [] }
  const usable = new Map(features.filter((f) => f.module_enabled).map((f) => [f.key, f]))
  for (const [key, level] of Object.entries(levels)) {
    const f = usable.get(key)
    if (!f || level === 'none' || !f.levels.includes(level)) continue
    out.features[key] = level
  }
  for (const perm of strong) {
    const f = [...usable.values()].find((x) => x.strong?.some((s) => s.perm === perm))
    if (!f) continue
    if (strongNeedsLevel(f) && !out.features[f.key]) continue
    if (!out.strong.includes(perm)) out.strong.push(perm)
  }
  return out
}

/** 作成・変更に要る、ほかの機能の閲覧（例: 見積 → お客様）の説明。 */
export function needsText(f: AccessFeature, all: AccessFeature[]): string {
  const names = (f.needs_for_write ?? []).map((k) => all.find((x) => x.key === k)?.label ?? k)
  if (names.length === 0) return ''
  const list = names.map((n) => `「${n}」`).join('・')
  return `作成・変更にすると、${list}の閲覧も付きます（${list}の変更は付きません）。`
}
