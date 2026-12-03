/**
 * 人を選ぶ欄（UserPicker）の決まり（試験できる小さな関数）。
 *
 * - 同じ人は 1 回だけ（重複は除く）。自分は選べない
 * - 選んだ人のうち、いまは選べない人（無効・削除・権限の無い人）は「選べない宛先」として分けて示し、外してもらう
 */

/** 選べる人（名前・部署・ログイン ID）。 */
export interface PickerPerson {
  id: number
  name: string
  department: string
  login_id: string
}

/** 選んだ人に、add を足す（重複と自分を除き、選んだ順を保つ）。 */
export function addPeople<T extends { id: number }>(selected: T[], add: T[], selfId?: number): T[] {
  const seen = new Set(selected.map((p) => p.id))
  const out = [...selected]
  for (const p of add) {
    if (p.id <= 0 || p.id === selfId || seen.has(p.id)) continue
    seen.add(p.id)
    out.push(p)
  }
  return out
}

/** 選んだ人から id の人を外す。 */
export function removePerson<T extends { id: number }>(selected: T[], id: number): T[] {
  return selected.filter((p) => p.id !== id)
}

/** 候補のうち、まだ選んでいない人（自分は出さない）。 */
export function unpicked<T extends { id: number }>(candidates: T[], selected: { id: number }[], selfId?: number): T[] {
  const chosen = new Set(selected.map((p) => p.id))
  return candidates.filter((p) => p.id !== selfId && !chosen.has(p.id))
}

/** 選んだ人を、送れる人と選べない宛先に分ける（invalidIds は親機が「送れない」と返した人）。 */
export function splitInvalid<T extends { id: number }>(selected: T[], invalidIds: number[]): { valid: T[]; invalid: T[] } {
  const bad = new Set(invalidIds)
  return { valid: selected.filter((p) => !bad.has(p.id)), invalid: selected.filter((p) => bad.has(p.id)) }
}

/** 候補の 1 行の補足（部署・ログイン ID）。 */
export function personHint(p: PickerPerson): string {
  return [p.department, p.login_id].filter((v) => v !== '').join('・')
}
