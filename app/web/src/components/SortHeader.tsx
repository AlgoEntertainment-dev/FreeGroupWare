/**
 * 一覧の見出しを押して並べ替える部品。
 *
 *   - 見出しの中のボタン（キーボードでも押せる）。並べ替えている見出しには ▲▼ と aria-sort を付ける
 *   - いまの並び順を言葉でも示し、「元の並び順に戻す」を置く（印だけに頼らない）
 *   - 並び順は URL（sort・order）に持ち、変えたら 1 ページ目に戻す（useListParams）
 *
 * 見出しの幅を増やさないよう、並べ替えていない見出しには印を出さない（点線の下線で押せることを示す）。
 */
import type { SortDefs, SortDir, SortState } from './listSort'
import {
  ariaSort, describeSort, nextSort, readSort, sortActionText, sortMark, sortParams, sortUrlParams,
} from './listSort'

/** useListParams() の戻り値のうち、並べ替えに使うところ。 */
interface ListConditions {
  get: (key: string, def?: string) => string
  set: (patch: Record<string, string | number | boolean | undefined>) => void
}

export interface ListSorter<K extends string = string> {
  /** いまの並び順（指定なしなら null） */
  sort: SortState | null
  defs: SortDefs
  /** 一覧の API・出力の URL に付ける値（指定なしなら undefined で、付けない） */
  params: { sort: string | undefined; order: SortDir | undefined }
  toggle: (key: K) => void
  clear: () => void
}

/**
 * 一覧の並べ替えの状態を URL の条件から作る。defs はその一覧で並べ替えられる項目（サーバーの許可リストと同じ鍵）。
 * prefix は、1 つの画面に並べ替えられる表が複数あるときに URL の名前を分ける前置き（例: 'm_' → m_sort・m_order）。
 * API・出力の URL へは、前置きに関わらず sort・order で付ける（params）。
 */
export function listSorter<D extends SortDefs>(list: ListConditions, defs: D, prefix = ''): ListSorter<Extract<keyof D, string>> {
  const sort = readSort(list.get(`${prefix}sort`), list.get(`${prefix}order`), defs)
  return {
    sort,
    defs,
    params: sortParams(sort),
    toggle: (key) => list.set(sortUrlParams(prefix, nextSort(sort, key))),
    clear: () => list.set(sortUrlParams(prefix, null)),
  }
}

/** 並べ替えられる見出し。 */
export function SortTh<K extends string>({ sorter, k, className }: {
  sorter: ListSorter<K>
  k: K
  /** 金額など右寄せの列は num */
  className?: string
}) {
  const def = sorter.defs[k]
  if (!def) return <th className={className} />
  const mark = sortMark(sorter.sort, k)
  const action = sortActionText(sorter.sort, k, sorter.defs)
  return (
    <th aria-sort={ariaSort(sorter.sort, k)} className={className}>
      <button type="button" className={`th-sort${mark ? ' active' : ''}`} onClick={() => sorter.toggle(k)} title={action}>
        {def.label}
        {mark && <span className="sort-mark" aria-hidden="true">{mark}</span>}
        <span className="sr-only">（{action}）</span>
      </button>
    </th>
  )
}

/** いまの並び順の説明と「元の並び順に戻す」。並べ替えていないときは、見出しで並べ替えられることを示す。 */
export function SortNote<K extends string>({ sorter }: { sorter: ListSorter<K> }) {
  const text = describeSort(sorter.sort, sorter.defs)
  if (!text) {
    return <p className="sort-note idle text-sm text-weak">見出しの項目名を押すと、その順に並べ替えられます。</p>
  }
  return (
    <p className="sort-note text-sm" role="status">
      {text}{' '}
      <button type="button" className="linklike no-print" onClick={sorter.clear}>元の並び順に戻す</button>
    </p>
  )
}
