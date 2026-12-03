/**
 * 全データから検索（横断検索）の型と、画面で使う小さな処理。
 *
 * - 探す言葉は URL に載せない（POST の本文で送る。画面の間は router の state で渡す）
 * - 一致した言葉の強調は、サーバーが返す区切り（text と hit）を文字として並べる（HTML として読まない）
 * - 見られるものが上限（2 万件）に届いた種類は「2万件以上」と出す（それより先は数えない）
 * - 言葉の長さ・数の決まりはサーバーでも必ず確かめる。ここでは、送る前に分かりやすく知らせるだけ
 */
import { api } from './client'

/* ------------------------------------------------------------ 型（サーバーの応答） */

/** 抜粋・件名の区切り。hit は、探した言葉に一致した部分。 */
export interface SearchSegment {
  text: string
  hit?: boolean
}

export type SearchIndexStateName = 'ready' | 'rebuilding' | 'unavailable'

/** 索引の状況（作り直しているあいだは percent が進む）。 */
export interface SearchIndexState {
  state: SearchIndexStateName
  percent: number
  message?: string
}

export interface SearchItem {
  kind: string
  id: number
  number: string
  title: string
  title_segments: SearchSegment[] | null
  counterparty: string
  staff: string
  department: string
  date: string
  status: string
  status_label: string
  amount: number | null
  deleted: boolean
  has_attachment: boolean
  updated_at: string
  link: string
  matched_fields: string[] | null
  snippet_field: string
  snippet: SearchSegment[] | null
}

export interface SearchGroup {
  kind: string
  label: string
  /** 見られるものの数（上限に届いたら上限の数） */
  total: number
  /** 上限（2 万件）に届いた（それより先は数えていない） */
  capped: boolean
  page: number
  per_page: number
  items: SearchItem[]
}

export interface SearchResult {
  /** 探した言葉（全角・半角などをそろえたもの） */
  terms: string[]
  /** 1 文字のため使わなかった言葉 */
  ignored_terms: string[] | null
  index: SearchIndexState
  groups: SearchGroup[]
  total: number
}

export interface SearchChoice {
  code: string
  label: string
}

/** 見る人が探せる種類と、その種類で使える絞り込み。 */
export interface SearchKindInfo {
  kind: string
  label: string
  statuses: SearchChoice[] | null
  facets: string[] | null
  soft_delete: boolean
  /** ごみ箱を人ごとに持つ種類（社内メール）。「削除済みを含む」で本人のごみ箱の分を探せる（ごみ箱の中身を見る権限は要らない） */
  own_trash?: boolean
  unread: boolean
}

export interface SearchMeta {
  kinds: SearchKindInfo[]
  index: SearchIndexState
  can_include_deleted: boolean
  max_query_length: number
  max_terms: number
  min_term_length: number
}

export interface SearchFilters {
  department_id?: number
  staff_employee_id?: number
  creator_user_id?: number
  date_from?: string
  date_to?: string
  status?: string
  include_deleted?: boolean
  has_attachment?: boolean
  amount_min?: number
  amount_max?: number
  number?: string
  unread?: boolean
}

export interface SearchRequest {
  q: string
  kinds?: string[]
  page?: number
  per_page?: number
  filters?: SearchFilters
}

/** 索引の作り直しの進み具合（管理の画面）。 */
export interface SearchJob {
  full: boolean
  reason: string
  kinds: number
  total: number
  done: number
  percent: number
  started_at: string
  finished_at?: string
  seconds: number
  error?: string
}

export interface SearchKindCount {
  kind: string
  label: string
  documents: number
}

export interface SearchStatus {
  state: SearchIndexStateName
  message?: string
  job?: SearchJob
  last_job?: SearchJob
  documents: number
  pending: number
  generation: number
  last_built_at: string
  index_bytes: number
  kinds: SearchKindCount[]
}

export const searchApi = {
  meta: () => api.get<SearchMeta>('/api/search/meta'),
  search: (req: SearchRequest) => api.post<SearchResult>('/api/search', req),
  status: () => api.get<SearchStatus>('/api/admin/search/status'),
  reindex: () => api.post<{ started: boolean; message: string }>('/api/admin/search/reindex'),
}

/* ------------------------------------------------------------ 決まり */

export const SEARCH_LIMITS = { maxQueryLength: 200, maxTerms: 8, minTermLength: 2 }
/** 数える上限（これに届いたら「2万件以上」）。サーバーの search.AuthorizedCap と同じ。 */
export const AUTHORIZED_CAP = 20000
/** 送れるページの上限（サーバーと同じ）。 */
export const MAX_PAGES = 1000

/** 絞り込みの名前（サーバーの facets と同じ）。 */
export const FACET = {
  department: 'department', staff: 'staff', date: 'date', status: 'status', amount: 'amount',
  creator: 'creator', attachment: 'attachment', number: 'number', unread: 'unread',
} as const

/** 画面の入力（文字のまま持つ）。 */
export interface SearchForm {
  q: string
  kinds: string[]
  departmentId: string
  staffId: number | null
  mine: boolean
  dateFrom: string
  dateTo: string
  status: string
  includeDeleted: boolean
  hasAttachment: boolean
  amountMin: string
  amountMax: string
  number: string
  unread: boolean
}

export const EMPTY_FORM: SearchForm = {
  q: '', kinds: [], departmentId: '', staffId: null, mine: false, dateFrom: '', dateTo: '', status: '',
  includeDeleted: false, hasAttachment: false, amountMin: '', amountMax: '', number: '', unread: false,
}

/** 探す言葉を空白（全角の空白も）で区切る。 */
export function splitTerms(q: string): string[] {
  return q.trim().split(/[\s　]+/).filter(Boolean)
}

const runes = (s: string) => [...s].length

/**
 * 送る前に、探す言葉の決まりを確かめる。問題が無ければ null。
 * （句読点での区切りなどはサーバーが決める。ここで通っても、サーバーが断ることはある）
 */
export function checkQuery(q: string, limits = SEARCH_LIMITS): string | null {
  const text = q.trim()
  if (!text) return '探す言葉を入れてください。'
  if (runes(text) > limits.maxQueryLength) return `探す言葉は ${limits.maxQueryLength} 文字までにしてください。`
  const terms = splitTerms(text)
  if (terms.length > limits.maxTerms) return `探す言葉は、空白で区切って ${limits.maxTerms} 個までにしてください。`
  if (!terms.some((t) => runes(t) >= limits.minTermLength)) {
    return `${limits.minTermLength} 文字以上の言葉を 1 つは入れてください（1 文字の言葉だけでは探せません）。`
  }
  return null
}

/** 金額の入力（「12,000」「１２０００円」など）を整数にする。空なら undefined、読めなければ null。 */
export function parseAmount(s: string): number | undefined | null {
  const t = s.normalize('NFKC').replace(/[,\s円¥]/g, '')
  if (t === '') return undefined
  if (!/^\d+$/.test(t)) return null
  const n = Number(t)
  return Number.isSafeInteger(n) ? n : null
}

export type SearchFormProblems = Partial<Record<'q' | 'amountMin' | 'amountMax' | 'dateTo', string>>

/** 絞り込みの入力の誤り（読めない金額・逆の範囲）。 */
export function formProblems(form: SearchForm): SearchFormProblems {
  const out: SearchFormProblems = {}
  const min = parseAmount(form.amountMin)
  const max = parseAmount(form.amountMax)
  if (min === null) out.amountMin = '金額は数字で入れてください（例: 10,000）。'
  if (max === null) out.amountMax = '金額は数字で入れてください（例: 50,000）。'
  if (typeof min === 'number' && typeof max === 'number' && min > max) {
    out.amountMax = '「金額（まで）」は「金額（から）」以上にしてください。'
  }
  if (form.dateFrom && form.dateTo && form.dateFrom > form.dateTo) {
    out.dateTo = '「日付（まで）」は「日付（から）」と同じか、後の日にしてください。'
  }
  return out
}

/** 絞り込みの入力から、送る内容を作る（空の条件は送らない）。opts.kinds を渡すと、その種類だけを探す（種類ごとのページ送り）。 */
export function buildRequest(
  form: SearchForm, userId: number | null, opts: { kinds?: string[]; page?: number; perPage?: number } = {},
): SearchRequest {
  const f: SearchFilters = {}
  const dept = Number(form.departmentId)
  if (form.departmentId !== '' && Number.isInteger(dept) && dept > 0) f.department_id = dept
  if (form.staffId) f.staff_employee_id = form.staffId
  if (form.mine && userId) f.creator_user_id = userId
  if (form.dateFrom) f.date_from = form.dateFrom
  if (form.dateTo) f.date_to = form.dateTo
  if (form.status) f.status = form.status
  if (form.includeDeleted) f.include_deleted = true
  if (form.hasAttachment) f.has_attachment = true
  const min = parseAmount(form.amountMin)
  const max = parseAmount(form.amountMax)
  if (typeof min === 'number') f.amount_min = min
  if (typeof max === 'number') f.amount_max = max
  if (form.number.trim()) f.number = form.number.trim()
  if (form.unread) f.unread = true

  const req: SearchRequest = { q: form.q.trim() }
  const kinds = opts.kinds ?? form.kinds
  if (kinds.length > 0) req.kinds = kinds
  if (opts.page && opts.page > 1) req.page = opts.page
  if (opts.perPage) req.per_page = opts.perPage
  if (Object.keys(f).length > 0) req.filters = f
  return req
}

/** 入れている絞り込みの数（「絞り込み（3 件の条件）」の表示に使う）。 */
export function activeFilterCount(f: SearchForm): number {
  return [
    f.kinds.length > 0, f.departmentId !== '', f.staffId !== null, f.mine, f.dateFrom !== '', f.dateTo !== '', f.status !== '',
    f.includeDeleted, f.hasAttachment, f.amountMin.trim() !== '', f.amountMax.trim() !== '', f.number.trim() !== '', f.unread,
  ].filter(Boolean).length
}

/** 種類の選択を入れ替える。 */
export function toggleKind(kinds: string[], kind: string): string[] {
  return kinds.includes(kind) ? kinds.filter((k) => k !== kind) : [...kinds, kind]
}

/**
 * 画面の state（ヘッダーの検索欄からの { q }・戻ったときの { form }）から入力を作る。
 * 古い版の画面が残した state でも壊れないよう、知っている項目だけを型を確かめて拾う。
 */
export function formFromState(state: unknown): SearchForm {
  if (!state || typeof state !== 'object') return { ...EMPTY_FORM }
  const s = state as Record<string, unknown>
  const src = (s.form && typeof s.form === 'object' ? s.form : { q: s.q }) as Record<string, unknown>
  const str = (v: unknown) => (typeof v === 'string' ? v : '')
  const bool = (v: unknown) => v === true
  return {
    q: str(src.q).slice(0, 400),
    kinds: Array.isArray(src.kinds) ? src.kinds.filter((k): k is string => typeof k === 'string') : [],
    departmentId: str(src.departmentId),
    staffId: typeof src.staffId === 'number' && Number.isInteger(src.staffId) ? src.staffId : null,
    mine: bool(src.mine),
    dateFrom: str(src.dateFrom),
    dateTo: str(src.dateTo),
    status: str(src.status),
    includeDeleted: bool(src.includeDeleted),
    hasAttachment: bool(src.hasAttachment),
    amountMin: str(src.amountMin),
    amountMax: str(src.amountMax),
    number: str(src.number),
    unread: bool(src.unread),
  }
}

/** そのまま探せる入力か（言葉が決まりに合い、絞り込みに誤りが無い）。 */
export function readyToSearch(form: SearchForm): boolean {
  return checkQuery(form.q) === null && Object.keys(formProblems(form)).length === 0
}

/* ------------------------------------------------------------ 出し分けと見せ方 */

/** 選んだ種類で使える絞り込み（どれか 1 つの種類で使えれば出す）。種類を選んでいなければ、探せるすべての種類から。 */
export function availableFacets(meta: SearchMeta | undefined, kinds: string[]): Set<string> {
  const list = (meta?.kinds ?? []).filter((k) => kinds.length === 0 || kinds.includes(k.kind))
  const out = new Set<string>()
  for (const k of list) {
    for (const f of k.facets ?? []) out.add(f)
    if (k.unread) out.add(FACET.unread)
  }
  return out
}

/** 状態で絞り込めるのは、種類を 1 つだけ選んだとき（状態の名前は種類ごとに違うため）。 */
export function statusChoices(meta: SearchMeta | undefined, kinds: string[]): SearchChoice[] {
  if (kinds.length !== 1) return []
  return meta?.kinds.find((k) => k.kind === kinds[0])?.statuses ?? []
}

/**
 * 「削除済みを含む」を出すか。ごみ箱の中身を見られる人で、選んだ種類に削除のあるものがあるとき。
 * ごみ箱を人ごとに持つ種類（社内メール）を探すときは、本人のごみ箱なので、だれにでも出す。
 */
export function canIncludeDeleted(meta: SearchMeta | undefined, kinds: string[]): boolean {
  if (!meta) return false
  return meta.kinds.some(
    (k) => (kinds.length === 0 || kinds.includes(k.kind)) && (k.own_trash === true || (meta.can_include_deleted && k.soft_delete)),
  )
}

/** 「削除済みを含む」の言い方（ごみ箱を人ごとに持つ種類は、自分のごみ箱の分だけが加わることを添える）。 */
export function includeDeletedLabel(meta: SearchMeta | undefined, kinds: string[]): string {
  const own = (meta?.kinds ?? []).filter((k) => k.own_trash && (kinds.length === 0 || kinds.includes(k.kind))).map((k) => k.label)
  return own.length > 0 ? `削除済みを含む（${own.join('・')}は自分のごみ箱の分だけ）` : '削除済みを含む'
}

/** 「未読だけ」の言い方（未読で絞れる種類の名前を添える）。 */
export function unreadLabel(meta: SearchMeta | undefined, kinds: string[]): string {
  const names = (meta?.kinds ?? []).filter((k) => k.unread && (kinds.length === 0 || kinds.includes(k.kind))).map((k) => k.label)
  return names.length > 0 ? `未読だけ（${names.join('・')}）` : '未読だけ'
}

/** 件数の見せ方（上限に届いたら「2万件以上」）。 */
export function countLabel(g: Pick<SearchGroup, 'total' | 'capped'>): string {
  if (g.capped) {
    const cap = AUTHORIZED_CAP % 10000 === 0 ? `${AUTHORIZED_CAP / 10000}万件` : `${AUTHORIZED_CAP.toLocaleString('ja-JP')}件`
    return `${cap}以上`
  }
  return `${g.total.toLocaleString('ja-JP')}件`
}

/** ページの数（1 ページも無ければ 1。送れるのは MAX_PAGES まで）。 */
export function pageCount(total: number, perPage: number): number {
  return Math.min(MAX_PAGES, Math.max(1, Math.ceil(total / Math.max(1, perPage))))
}

/** 結果の行き先（アプリの中の画面だけ。「//」で始まるもの・外の行き先は使わない）。 */
export function safeResultLink(link: string | null | undefined): string | null {
  if (!link || !link.startsWith('/') || link.startsWith('//') || link.includes('\\')) return null
  for (const ch of link) {
    if (ch.charCodeAt(0) < 0x20) return null
  }
  return link
}

/** ごみ箱の画面（削除済みの結果のリンク先）。 */
export const TRASH_PAGE = '/settings/trash'

/**
 * 結果のリンク先。削除済み（ごみ箱の中）のものは、ふつうの画面では開けないため、ごみ箱の画面へのリンクだけを使う
 * （ごみ箱を見られる人にだけ、サーバーがごみ箱の画面を入れる。ほかのリンクが来ても使わない）。
 */
export function resultLink(item: Pick<SearchItem, 'deleted' | 'link'>): string | null {
  if (item.deleted) return item.link === TRASH_PAGE ? TRASH_PAGE : null
  return safeResultLink(item.link)
}

/** 抜粋・件名の区切り（空の区切りは除く。区切りが無ければ fallback の文字をそのまま）。 */
export function segmentsOf(segs: SearchSegment[] | null | undefined, fallback: string): SearchSegment[] {
  const list = (segs ?? []).filter((s) => s.text !== '')
  if (list.length > 0) return list
  return fallback ? [{ text: fallback }] : []
}

/**
 * 索引の状況の知らせ（使えるときは null）。
 * 使える索引を新しいファイルに作り直しているあいだは ready（いまの索引で探せ、結果は欠けない）。
 * rebuilding は、使える索引がまだ無いとき（はじめて作る・復元のあと）で、できあがるまで結果は出ない。
 */
export function indexNotice(ix: SearchIndexState | undefined): string | null {
  if (!ix || ix.state === 'ready') return null
  if (ix.state === 'rebuilding') {
    return `検索の索引を作っています（${ix.percent}%）。できあがるまで、検索の結果は出ません。`
  }
  return ix.message || 'いまは横断検索を使えません。'
}

/** 使わなかった 1 文字の言葉の知らせ（無ければ null）。 */
export function ignoredNotice(ignored: string[] | null | undefined): string | null {
  const list = ignored ?? []
  if (list.length === 0) return null
  return `「${list.join('」「')}」は 1 文字のため、探す言葉に使っていません。`
}

/** かかった時間（秒）を読みやすくする。 */
export function secondsText(s: number): string {
  if (s < 60) return `${s} 秒`
  const m = Math.floor(s / 60)
  return s % 60 === 0 ? `${m} 分` : `${m} 分 ${s % 60} 秒`
}
