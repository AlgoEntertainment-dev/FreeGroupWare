/**
 * 一覧の並べ替え（見出しを押して並べ替える）と、一覧の条件（URL）の決まり。
 *
 *   - 並べ替えの指定は URL（sort・order）に、検索語・絞り込み・ページと一緒に持つ。
 *     詳細を開いて「戻る」を押しても、同じ並び順・同じ条件で表示するため
 *   - 並べ替え・条件を変えたら 1 ページ目に戻す
 *   - 送るのは、その一覧で並べ替えられる項目（defs）だけ。URL に知らない項目があっても送らない
 *     （サーバーは許可リストに無い項目を 422 で断る）
 */

export type SortDir = 'asc' | 'desc'

/** 項目の種類。並び順の説明の言葉に使う。 */
export type SortKind = 'text' | 'code' | 'date' | 'number'

export interface SortState {
  key: string
  dir: SortDir
}

export interface SortDef {
  /** 見出しの文字 */
  label: string
  kind: SortKind
  /** 並び順の説明の言葉を変えるとき（状態・重さなど、決まった順に並べる項目） */
  words?: Record<SortDir, string>
}

export type SortDefs = Record<string, SortDef>

/** 担当部署・部署の列の並び順の言葉（部署の並び順で並べる。部署の無いもの・全社共通は最後）。 */
export const DEPARTMENT_SORT_WORDS: Record<SortDir, string> = { asc: '部署の並び順', desc: '部署の並び順の逆' }

/** 状態の列の並び順の言葉（仕事の流れの順で並べる）。 */
export const FLOW_SORT_WORDS: Record<SortDir, string> = { asc: '仕事の流れの順', desc: '仕事の流れの逆の順' }

const WORDS: Record<SortKind, Record<SortDir, string>> = {
  text: { asc: 'あいうえお順', desc: 'あいうえお順の逆' },
  code: { asc: '番号の小さい順', desc: '番号の大きい順' },
  date: { asc: '早い順', desc: '遅い順' },
  number: { asc: '小さい順', desc: '大きい順' },
}

function hasDef(defs: SortDefs, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(defs, key)
}

/** URL の sort・order を読む。その一覧で並べ替えられない項目なら「指定なし」（null）。 */
export function readSort(sort: string, order: string, defs: SortDefs): SortState | null {
  if (!sort || !hasDef(defs, sort)) return null
  return { key: sort, dir: order === 'desc' ? 'desc' : 'asc' }
}

/** 見出しを押したときの次の並び順。同じ項目なら向きを逆に、別の項目なら小さい順（昇順）から。 */
export function nextSort(current: SortState | null, key: string): SortState {
  if (current && current.key === key) return { key, dir: current.dir === 'asc' ? 'desc' : 'asc' }
  return { key, dir: 'asc' }
}

/** URL・API に付ける値（指定なしなら両方 undefined＝URL から消す）。 */
export function sortParams(s: SortState | null): { sort: string | undefined; order: SortDir | undefined } {
  return s ? { sort: s.key, order: s.dir } : { sort: undefined, order: undefined }
}

/**
 * URL に書く並べ替えの値。1 つの画面に並べ替えられる表が複数あるときは、表ごとに前置き（例: m_）を付けて
 * URL の名前を分ける（m_sort・m_order）。API へ送る名前は、前置きに関わらず sort・order（sortParams）。
 */
export function sortUrlParams(prefix: string, s: SortState | null): Record<string, string | undefined> {
  const p = sortParams(s)
  return { [`${prefix}sort`]: p.sort, [`${prefix}order`]: p.order }
}

/** 見出しの aria-sort の値。 */
export function ariaSort(s: SortState | null, key: string): 'ascending' | 'descending' | 'none' {
  if (!s || s.key !== key) return 'none'
  return s.dir === 'asc' ? 'ascending' : 'descending'
}

/** 見出しの印（並べ替えている項目だけ。▲ は小さい順・早い順、▼ は逆）。 */
export function sortMark(s: SortState | null, key: string): string {
  if (!s || s.key !== key) return ''
  return s.dir === 'asc' ? '▲' : '▼'
}

/** 並び順の言葉（例: 早い順）。 */
export function sortWords(def: SortDef, dir: SortDir): string {
  return (def.words ?? WORDS[def.kind])[dir]
}

/** いまの並び順の説明（例:「見積日」の遅い順に並べています。）。指定なしなら空。 */
export function describeSort(s: SortState | null, defs: SortDefs): string {
  if (!s || !hasDef(defs, s.key)) return ''
  const def = defs[s.key] as SortDef
  return `「${def.label}」の${sortWords(def, s.dir)}に並べています。`
}

/** 見出しを押すと何が起きるか（ボタンの説明・読み上げ用）。 */
export function sortActionText(s: SortState | null, key: string, defs: SortDefs): string {
  if (!hasDef(defs, key)) return ''
  const def = defs[key] as SortDef
  return `押すと「${def.label}」の${sortWords(def, nextSort(s, key).dir)}に並べ替えます`
}

/**
 * 一覧の条件（URL の検索パラメータ）を変えた結果を返す。
 *
 * 空の値（undefined・空の文字・false・1 ページ目）は URL から消す。
 * page 以外を変えたとき（検索・絞り込み・並べ替え）は 1 ページ目に戻す。
 */
export function applyListPatch(
  current: URLSearchParams,
  patch: Record<string, string | number | boolean | undefined>,
): URLSearchParams {
  const next = new URLSearchParams(current)
  for (const [k, v] of Object.entries(patch)) {
    const empty = v === undefined || v === '' || v === false || (k === 'page' && v === 1)
    if (empty) next.delete(k)
    else next.set(k, String(v))
  }
  if (!('page' in patch)) next.delete('page')
  return next
}
