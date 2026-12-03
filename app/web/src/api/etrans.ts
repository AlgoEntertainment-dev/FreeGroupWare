/**
 * 電子取引データの保存（電子帳簿保存法 7 条）の型と、画面の言葉・組み立ての関数。
 *
 * - 業務の判定（見られるか・訂正できるか・消せるか）はサーバーが行う。ここにあるのは、画面の表示を作るための
 *   純粋な関数（同じ入力なら同じ結果。API を呼ばない）だけ
 * - 検索の条件は、法令が求める「取引年月日・取引金額・取引先」を範囲と組合せで送れるようにする
 */
import { query } from './client'
import type { DepartmentRef } from './library'

export type EtransDocType =
  | 'quote' | 'order' | 'contract' | 'delivery' | 'invoice' | 'receipt' | 'statement' | 'data' | 'other'
export type EtransDirection = 'received' | 'issued'
export type EtransLinkType =
  | 'customer' | 'quote' | 'sales_order' | 'delivery' | 'invoice' | 'credit_note' | 'payment'

export interface EtransOption<T extends string> {
  value: T
  label: string
}

export interface EtransFormat {
  key: string
  label: string
  exts: string[]
  preview: boolean
}

export interface EtransCan {
  create: boolean
  correct: boolean
  delete: boolean
  export: boolean
  setting: boolean
  target_all: boolean
}

/** GET /api/etrans/meta の応答。 */
export interface EtransMeta {
  doc_types: EtransOption<EtransDocType>[]
  directions: EtransOption<EtransDirection>[]
  link_types: EtransOption<EtransLinkType>[]
  formats: EtransFormat[]
  allowed_text: string
  max_bytes: number
  departments: DepartmentRef[]
  selectable_department_ids: number[]
  retention_years: number
  retention_options: number[]
  can: EtransCan
  /** この機能で扱わないこと（スキャナ保存・帳簿の電子化・優良電子帳簿）。画面にそのまま出す */
  scope_notice: string
}

export interface EtransFileVersion {
  id: number
  version_no: number
  original_name: string
  content_type: string
  size_bytes: number
  sha256: string
  scan_result?: string
  scan_engine?: string
  reason?: string
  created_at: string
  created_by?: string
  current: boolean
}

export interface EtransLink {
  id: number
  doc_type: EtransLinkType
  doc_type_label: string
  doc_id: number
  doc_no: string
  path?: string
  visible: boolean
  created_at: string
}

export interface EtransHistoryRow {
  id: number
  action: string
  action_label: string
  reason?: string
  changes?: string
  created_at: string
  created_by?: string
}

/** 電子取引データ 1 件。 */
export interface EtransRecord {
  id: number
  doc_type: EtransDocType
  doc_type_label: string
  direction: EtransDirection
  direction_label: string
  transacted_on: string
  amount: number
  counterparty: string
  customer_id?: number
  customer_name?: string
  title: string
  note?: string
  doc_no?: string
  department_id?: number
  department_name?: string
  current_version: number
  retention_until: string
  retention_expired: boolean
  deleted: boolean
  deleted_at?: string
  registered_at: string
  registered_by?: string
  file_name?: string
  file_size?: number
  file_sha256?: string
  version: number
  files?: EtransFileVersion[]
  links?: EtransLink[]
  history?: EtransHistoryRow[]
}

/** 登録・訂正で送る項目。 */
export interface EtransMetaInput {
  doc_type: EtransDocType | ''
  direction: EtransDirection | ''
  transacted_on: string
  amount: string
  counterparty: string
  customer_id: string
  title: string
  note: string
  doc_no: string
  department_id: string
}

/** 空の入力（登録の画面の初期値）。 */
export function emptyEtransInput(): EtransMetaInput {
  return {
    doc_type: '', direction: 'received', transacted_on: '', amount: '', counterparty: '',
    customer_id: '', title: '', note: '', doc_no: '', department_id: '',
  }
}

/** 記録から、訂正の画面の初期値を作る。 */
export function inputFromRecord(r: EtransRecord): EtransMetaInput {
  return {
    doc_type: r.doc_type,
    direction: r.direction,
    transacted_on: r.transacted_on,
    amount: String(r.amount),
    counterparty: r.counterparty,
    customer_id: r.customer_id ? String(r.customer_id) : '',
    title: r.title ?? '',
    note: r.note ?? '',
    doc_no: r.doc_no ?? '',
    department_id: r.department_id ? String(r.department_id) : '',
  }
}

/** 画面の入力を、API に送る形にする（数と ID は数値、空は null）。 */
export function toRequest(v: EtransMetaInput): Record<string, unknown> {
  const amount = Number(String(v.amount).replace(/[,\s]/g, ''))
  return {
    doc_type: v.doc_type,
    direction: v.direction,
    transacted_on: v.transacted_on.trim(),
    amount: Number.isFinite(amount) ? Math.trunc(amount) : 0,
    counterparty: v.counterparty.trim(),
    customer_id: v.customer_id ? Number(v.customer_id) : null,
    title: v.title.trim(),
    note: v.note.trim(),
    doc_no: v.doc_no.trim(),
    department_id: v.department_id ? Number(v.department_id) : null,
  }
}

/** 検索の条件（画面が URL に持つ形）。 */
export interface EtransSearch {
  date_from: string
  date_to: string
  amount_from: string
  amount_to: string
  counterparty: string
  doc_type: string
  direction: string
  doc_no: string
  title: string
  include_deleted: boolean
}

/** 条件を 1 つでも入れているか（空のときの案内を出し分ける）。 */
export function hasSearch(s: EtransSearch): boolean {
  return Boolean(
    s.date_from || s.date_to || s.amount_from || s.amount_to ||
    s.counterparty || s.doc_type || s.direction || s.doc_no || s.title || s.include_deleted,
  )
}

/** 検索の条件を、API のクエリ文字列にする（空の条件は送らない）。 */
export function searchQuery(s: EtransSearch, extra: Record<string, string | number | boolean | undefined> = {}): string {
  return query({
    date_from: s.date_from, date_to: s.date_to,
    amount_from: s.amount_from, amount_to: s.amount_to,
    counterparty: s.counterparty, doc_type: s.doc_type, direction: s.direction,
    doc_no: s.doc_no, title: s.title,
    include_deleted: s.include_deleted ? '1' : undefined,
    ...extra,
  })
}

/** 条件の入れ違い（日付・金額の前後が逆）を、送る前に画面でも知らせる。 */
export function searchProblem(s: EtransSearch): string {
  if (s.date_from && s.date_to && s.date_from > s.date_to) {
    return '取引年月日の「から」は、「まで」より前の日付にしてください。'
  }
  const from = s.amount_from === '' ? null : Number(s.amount_from)
  const to = s.amount_to === '' ? null : Number(s.amount_to)
  if (from !== null && to !== null && Number.isFinite(from) && Number.isFinite(to) && from > to) {
    return '取引金額の「から」は、「まで」より小さい金額にしてください。'
  }
  return ''
}

/** 元ファイルを取り出す場所。 */
export function etransFileUrl(id: number, version?: number, inline = false): string {
  return `/api/etrans/${id}/file${query({ version, inline: inline ? '1' : undefined })}`
}

/** 税務調査用の一括出力の場所。 */
export function etransExportUrl(s: EtransSearch, opts: { allVersions: boolean; withFiles: boolean }): string {
  return `/api/etrans/export${searchQuery(s, {
    all_versions: opts.allVersions ? '1' : undefined,
    files: opts.withFiles ? undefined : '0',
  })}`
}

/** 版の表示（第 N 版）。 */
export function versionText(no: number): string {
  return no > 0 ? `第 ${no} 版` : '－'
}

/** 画面の中で見られる形式か（PDF と画像だけ）。 */
export function canPreview(contentType: string): boolean {
  return contentType === 'application/pdf' || contentType.startsWith('image/')
}

/** 保存期間の残りの案内（画面に出す短い文）。 */
export function retentionText(until: string, expired: boolean): string {
  if (!until) return '－'
  return expired ? `${until}（保存期間が過ぎています）` : `${until} まで`
}
