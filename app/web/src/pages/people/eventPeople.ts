/**
 * 予定のダイアログの「誰の予定」と「参加者」の選び方（画面の出し分けだけ。決まりの判断はサーバー）。
 *
 * - 参加者は、名前・部署・ログイン ID で探し、表示中の人をまとめて選べる（同じ人は 1 回）
 * - 新しく選べるのは、在籍中で、ログインのアカウントが有効な人（inactive でない人）だけ。
 *   前から入っている人は、無効になっても外すまで残る（「無効」と出す。外すことはできる）
 * - 「誰の予定」は、自分と、予定を「作る・変える」以上で任せてくれた人
 */
import { ApiError } from '../../api/client'
import type { PeopleOptions, Person, ScheduleEvent } from '../../api/schedule'

/** 探す言葉に合う人（名前・部署・ログイン ID。大文字・小文字は区別しない。空白で区切ると、どの言葉にも合う人）。 */
export function matchPeople(people: Person[], keyword: string): Person[] {
  const words = keyword.trim().toLowerCase().split(/\s+/).filter(Boolean)
  if (words.length === 0) return people
  return people.filter((p) => {
    const text = `${p.name} ${p.department} ${p.login_id ?? ''}`.toLowerCase()
    return words.every((w) => text.includes(w))
  })
}

/** 新しく選べる人か（在籍中で、ログインのアカウントが有効な人）。 */
export function selectable(p: Person): boolean {
  return !p.inactive
}

/**
 * 一覧に出す人。選べる人の一覧（在籍中の人）に、選んでいる人のうち一覧にいない人
 * （退職・削除された、前からの参加者）を「無効」として先頭に足す（外せるように）。current は予定のいまの参加者。
 */
export function pickerPeople(people: Person[], selected: Set<number>, current: Person[]): Person[] {
  const known = new Set(people.map((p) => p.id))
  const gone = current
    .filter((p) => selected.has(p.id) && !known.has(p.id))
    .map((p) => ({ ...p, inactive: true, inactive_reason: p.inactive_reason || '無効' }))
  return [...gone, ...people]
}

/** 表示中の人をすべて選ぶ（選べない人は除く。同じ人は 1 回）。増えた人数も返す。 */
export function selectShown(selected: Set<number>, shown: Person[]): { next: Set<number>; added: number } {
  const next = new Set(selected)
  let added = 0
  for (const p of shown) {
    if (!selectable(p) || next.has(p.id)) continue
    next.add(p.id)
    added++
  }
  return { next, added }
}

/** 1 人を選ぶ・外す（無効の人は外すことだけできる）。 */
export function togglePerson(selected: Set<number>, p: Person, on: boolean): Set<number> {
  const next = new Set(selected)
  if (!on) next.delete(p.id)
  else if (selectable(p)) next.add(p.id)
  return next
}

export interface OwnerChoice {
  value: string
  label: string
}

/** 「誰の予定」の選択肢（自分と、「作る・変える」以上で予定を任せてくれた人）。 */
export function ownerChoices(opts: Pick<PeopleOptions, 'self_employee_id' | 'delegations' | 'people'>): OwnerChoice[] {
  const out: OwnerChoice[] = []
  if (opts.self_employee_id !== null) {
    const me = opts.people.find((p) => p.id === opts.self_employee_id)
    out.push({ value: String(opts.self_employee_id), label: me ? `自分（${me.name}）` : '自分' })
  }
  for (const g of opts.delegations ?? []) {
    if (g.can_create && g.owner_employee_id !== opts.self_employee_id) {
      out.push({ value: String(g.owner_employee_id), label: `${g.owner_name}（代理で入れる）` })
    }
  }
  return out
}

/** 予定の記録（作った人・最後に変えた人）。持ち主と違う人なら「代理」の印を付ける。 */
export function recordLines(
  e: Pick<ScheduleEvent, 'created_by' | 'updated_by' | 'created_by_proxy' | 'updated_by_proxy'>,
): { label: string; name: string; proxy: boolean }[] {
  const out = [{ label: '作った人', name: e.created_by, proxy: e.created_by_proxy }]
  if (e.updated_by) out.push({ label: '最後に変えた人', name: e.updated_by, proxy: e.updated_by_proxy })
  return out
}

/** 保存が、ほかの人の先の変更と重なった（版が古い）か。部屋・車の予約の重なり（room_conflict など）は含めない。 */
export function isVersionConflict(err: unknown): boolean {
  return err instanceof ApiError && err.status === 409 && err.code === 'conflict'
}

/** ほかの人が先に変えたときに出す文（読み直して、最新の内容を入れ直す）。 */
export const CONFLICT_RELOAD_TEXT = 'ほかの人が先に変えました。読み直します'
