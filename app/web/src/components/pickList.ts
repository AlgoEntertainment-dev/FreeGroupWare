/**
 * 「一覧から選ぶ」ポップアップ（UserPickerDialog）の決まり（試験できる小さな関数）。
 *
 * - 一覧は「部署で絞る → 並べ替える → ページに切る」の順に作る（人が増えても、ポップアップが縦に伸び切らない）
 * - 文字の絞り込み（名前・ログイン ID・かな）は親機で行う。かなは画面が持っていないため。
 *   部署だけを選んだときは、その部署の名前で親機に問い合わせ、返ってきた人を部署でもう一度絞る
 *   （部署の名前が名前・ログイン ID に含まれる人が混ざらないように）
 * - 並べ替えは、一覧の共通の決まり（listSort）に合わせる（名前・部署・ログイン ID）
 */
import type { SortDefs, SortState } from './listSort'
import { addPeople } from './pickPeople'
import type { PickerPerson } from './pickPeople'

/** 宛先に入れられる部署（親機の口ができるまでは、親から差し込む）。 */
export interface PickerDepartment {
  id: number
  name: string
  /** その部署の人数（分かるときだけ出す） */
  count?: number
  /** 配下の部署も含めた人数（分かるときだけ出す） */
  countWithChildren?: number
  /** 配下の部署も含めるか（既定は「その部署だけ」＝ false） */
  includeChildren?: boolean
}

/**
 * 部署の札に出す人数（配下を含めるかで切り替える）。
 * 分からなければ undefined（人数を出さない）。
 */
export function departmentCount(d: PickerDepartment): number | undefined {
  return d.includeChildren ? d.countWithChildren ?? d.count : d.count
}

/** 部署の「配下の部署も含める」を入れ替えた新しい一覧を返す（元の配列は変えない）。 */
export function toggleDepartmentChildren(list: PickerDepartment[], id: number): PickerDepartment[] {
  return list.map((d) => (d.id === id ? { ...d, includeChildren: !d.includeChildren } : d))
}

/** ポップアップの一覧で並べ替えられる項目。 */
export const PICKER_SORTS = {
  name: { label: '名前', kind: 'text' },
  department: { label: '部署', kind: 'text' },
  login_id: { label: 'ログイン ID', kind: 'code', words: { asc: 'ログイン ID の順', desc: 'ログイン ID の逆の順' } },
} satisfies SortDefs

/** 一覧の欄に出すもの（ポップアップは、探していなくても一覧を出す。宛先の欄の「探していないときは出さない」とは別） */
export type PickerListState = 'loading' | 'empty' | 'people'

/** 1 人でも出せるなら一覧。まだ 1 人も出せないときは、読んでいる最中か、いないか。 */
export function pickerListState(loading: boolean, count: number): PickerListState {
  if (count > 0) return 'people'
  return loading ? 'loading' : 'empty'
}

/**
 * 親機へ送る言葉。文字を入れていればその文字、部署だけを選んでいれば部署の名前（親機は部署の名前でも探せる）。
 * どちらも指定していなければ空（はじめの一覧）。
 */
export function pickerSearchKey(text: string, department: string): string {
  const t = text.trim()
  if (t !== '') return t
  return department.trim()
}

/** 部署で絞る（「すべての部署」なら、そのまま）。 */
export function filterByDepartment(people: PickerPerson[], department: string): PickerPerson[] {
  if (department === '') return people
  return people.filter((p) => p.department === department)
}

const collator = new Intl.Collator('ja')

/** 並べ替える（指定なしなら、親機が返した順のまま。部署の無い人は、どちらの向きでも最後）。 */
export function sortPeople(people: PickerPerson[], sort: SortState | null): PickerPerson[] {
  if (!sort || !(sort.key in PICKER_SORTS)) return people
  const key = sort.key as keyof typeof PICKER_SORTS
  const sign = sort.dir === 'asc' ? 1 : -1
  return [...people].sort((a, b) => {
    if (key === 'department' && a.department !== b.department) {
      if (a.department === '') return 1
      if (b.department === '') return -1
    }
    const d = collator.compare(a[key], b[key])
    if (d !== 0) return d * sign
    // 同じ値のときは、いつも同じ順にする（名前 → ID）
    return collator.compare(a.name, b.name) || a.id - b.id
  })
}

/** ページに切った結果。 */
export interface PickerPage {
  rows: PickerPerson[]
  /** 実際に出しているページ（範囲の外を指していたら、いちばん近いページ） */
  page: number
  last: number
  total: number
}

/** ページに切る。 */
export function pagePeople(people: PickerPerson[], page: number, perPage: number): PickerPage {
  const size = perPage > 0 ? perPage : 10
  const total = people.length
  const last = Math.max(1, Math.ceil(total / size))
  const cur = Math.min(Math.max(1, Math.trunc(page) || 1), last)
  return { rows: people.slice((cur - 1) * size, cur * size), page: cur, last, total }
}

/** 一覧に出す人（部署で絞る → 並べ替える → ページに切る）。文字の絞り込みは、親機が済ませて people に入っている。 */
export function pickerRows(
  people: PickerPerson[],
  cond: { department: string; page: number; perPage: number },
  sort: SortState | null,
): PickerPage {
  return pagePeople(sortPeople(filterByDepartment(people, cond.department), sort), cond.page, cond.perPage)
}

/**
 * 部署の選択肢。親機の口から部署の一覧をもらえるときはそれを使い、
 * もらえないあいだは、はじめに読んだ人の部署から作る。
 */
export function departmentChoices(people: PickerPerson[], options?: PickerDepartment[]): string[] {
  if (options) return options.map((d) => d.name).filter((n) => n !== '')
  const names = [...new Set(people.map((p) => p.department).filter((n) => n !== ''))]
  return names.sort((a, b) => collator.compare(a, b))
}

/** チェックを付ける・外す（同じ人は 1 回だけ）。 */
export function toggleChecked(checked: PickerPerson[], p: PickerPerson): PickerPerson[] {
  return checked.some((x) => x.id === p.id) ? checked.filter((x) => x.id !== p.id) : [...checked, p]
}

/** いまのページの人を、まとめてチェックする・まとめて外す（すでに宛先に入っている人は入れない）。 */
export function checkPage(
  checked: PickerPerson[], rows: PickerPerson[], selectedIds: number[], on: boolean,
): PickerPerson[] {
  if (!on) {
    const here = new Set(rows.map((p) => p.id))
    return checked.filter((x) => !here.has(x.id))
  }
  const picked = new Set(selectedIds)
  return addPeople(checked, rows.filter((p) => !picked.has(p.id)))
}

/** いまのページが、すべてチェックされているか（チェックできる人が 1 人もいなければ false）。 */
export function pageAllChecked(checked: PickerPerson[], rows: PickerPerson[], selectedIds: number[]): boolean {
  const picked = new Set(selectedIds)
  const able = rows.filter((p) => !picked.has(p.id))
  if (able.length === 0) return false
  const on = new Set(checked.map((x) => x.id))
  return able.every((p) => on.has(p.id))
}

/** いま宛先に入っている人の要約（多いときは、はじめの何人かと「ほか ○ 人」）。 */
export function selectedSummary(selected: { name: string }[], max = 5): string {
  if (selected.length === 0) return 'まだ選んでいません。'
  const names = selected.slice(0, max).map((p) => p.name).join('、')
  const rest = selected.length - max
  return rest > 0 ? `${names} ほか ${rest} 人` : names
}
