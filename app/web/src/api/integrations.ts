/**
 * 給与・会計ソフト連携の型と、画面の言葉を作る関数。
 *
 * - 業務の判定（締めた月か・対応表があるか・送ってよいか）はサーバーが行う。
 *   ここにあるのは、画面の表示を作るための純粋な関数（同じ入力なら同じ結果。API を呼ばない）だけ
 * - 「本物の接続は未確認」という案内は、サーバーが返す文をそのまま出す（画面で言い換えない）
 */

export type Encoding = 'utf8' | 'utf8bom' | 'sjis'
export type Delimiter = 'comma' | 'tab' | 'semicolon'
export type TimeFormat = 'hhmm' | 'decimal' | 'minutes'

export interface Option {
  value: string
  label: string
}

export interface PresetSource {
  product: string
  screen: string
  url: string
  confirmed_on: string
  caution: string
}

export interface PresetColumn {
  header: string
  item: string
  unit?: string
  fixed_value?: string
  required: boolean
  note?: string
}

export interface PresetDef {
  code: string
  name: string
  kind: string
  source: PresetSource
  format: Record<string, unknown>
  columns: PresetColumn[]
}

export interface PayrollItem {
  code: string
  label: string
  kind: string
  note: string
}

export interface PayrollColumn {
  id?: number
  position?: number
  header: string
  item: string
  item_label?: string
  unit?: string
  fixed_value?: string
  required?: boolean
  note?: string
}

export interface PayrollTemplate {
  id: number
  name: string
  preset: string
  preset_name: string
  official: boolean
  source?: PresetSource
  origin: string
  encoding: Encoding
  delimiter: Delimiter
  newline: string
  header_row: boolean
  time_format: TimeFormat
  decimal_places: number
  date_format: string
  month_format: string
  zero_for_blank: boolean
  day_decimals: number
  note: string
  is_default: boolean
  version: number
  updated_at: string
  columns: PayrollColumn[]
}

export interface UnsupportedProduct {
  product: string
  reason: string
  how: string
}

export interface PayrollMeta {
  items: PayrollItem[]
  presets: PresetDef[]
  templates: PayrollTemplate[]
  encodings: Option[]
  delimiters: Option[]
  unsupported: UnsupportedProduct[]
  notice: string
}

export interface UnencodableChar {
  char: string
  code: string
  row: number
  column: number
  header: string
  text: string
}

export interface PayrollPreviewRow {
  employee_id: number
  employee_no: string
  name: string
  department: string
  exportable: boolean
  reason: string
  resend_needed: boolean
  exported_at: string
  changed: boolean
  cells: string[]
}

export interface PayrollTotals {
  rows: number
  blocked: number
  work_minutes: number
  over_minutes: number
  night_minutes: number
  legal_holiday_minutes: number
  work_days: number
  paid_leave_days_milli: number
  absent_days: number
}

export interface PayrollExportRecord {
  id: number
  template_name: string
  preset: string
  period: string
  kind: string
  encoding: Encoding
  delimiter: Delimiter
  row_count: number
  content_sha256: string
  file_name: string
  byte_size: number
  reexport_of: number | null
  changed: boolean
  note: string
  created_at: string
  created_by: string
}

export interface PayrollPreview {
  period: { label: string; from: string; to: string }
  title: string
  template: PayrollTemplate
  headers: string[]
  rows: PayrollPreviewRow[]
  totals: PayrollTotals
  warnings: string[]
  disclaimer: string
  previous?: PayrollExportRecord
  sample_csv: string
  encode_problems: UnencodableChar[]
}

// --- 会計 ---

export interface MappingRow {
  id: number
  source: string
  source_label: string
  detail: string
  detail_label: string
  label: string
  debit_account: string
  debit_sub: string
  debit_tax: string
  credit_account: string
  credit_sub: string
  credit_tax: string
  department: string
  partner: string
  memo_rule: string
  enabled: boolean
  note: string
  version: number
  configured: boolean
}

export interface MappingSuggestion {
  debit_account: string
  credit_account: string
  debit_tax: string
  credit_tax: string
  memo_rule: string
  caution: string
}

export interface MappingNeed {
  source: string
  source_label: string
  detail: string
  detail_label: string
  count: number
  suggestion: MappingSuggestion
}

export interface MappingOverview {
  rows: MappingRow[]
  needs: MappingNeed[]
  ready: boolean
  notice: string
}

export interface JournalLine {
  id: number
  line_no: number
  side: 'debit' | 'credit'
  account: string
  sub_account: string
  tax_category: string
  tax_rate: number
  reduced: boolean
  amount: number
  tax_amount: number
  department: string
  partner: string
  memo: string
  unmapped: boolean
  mapping_source: string
}

export interface JournalEntry {
  id: number
  source_type: string
  source_id: number
  source_no: string
  source_label: string
  link_key: string
  kind: 'main' | 'reversal'
  entry_date: string
  customer_name: string
  status: string
  status_label: string
  total: number
  memo: string
  unmapped: boolean
  remote_system: string
  remote_id: string
  remote_changed: boolean
  remote_note: string
  approved_at: string
  approved_by: string
  exported_at: string
  cancelled_at: string
  cancel_reason: string
  version: number
  lines: JournalLine[]
  balanced: boolean
}

export interface JournalBuildResult {
  created: number
  updated: number
  skipped: number
  unmapped: number
  reversal: number
  messages: string[]
}

export interface AccountingTemplate {
  id: number
  name: string
  preset: string
  preset_name: string
  official: boolean
  source?: PresetSource
  origin: string
  encoding: Encoding
  delimiter: Delimiter
  newline: string
  header_row: boolean
  date_format: string
  layout: 'pair' | 'side'
  header_marker: string
  row_marker: string
  negative_style: string
  note: string
  is_default: boolean
  version: number
  columns: { header: string; item: string; item_label?: string; fixed_value?: string; note?: string }[]
}

export interface AccountingMeta {
  items: { code: string; label: string; layout: string; note: string }[]
  presets: PresetDef[]
  templates: AccountingTemplate[]
  sources: { source: string; label: string; detail: string; note: string }[]
  encodings: Option[]
  unsupported: UnsupportedProduct[]
  notice: string
}

export interface AccountingPreview {
  template: AccountingTemplate
  headers: string[]
  rows: string[][]
  entry_count: number
  row_count: number
  debit_total: number
  credit_total: number
  balanced: boolean
  blocked: string[]
  warnings: string[]
  encode_problems: UnencodableChar[]
  sample_csv: string
}

// --- API 連携 ---

export interface ProviderDef {
  code: string
  name: string
  kind: string
  available: boolean
  status: string
  docs_url: string
  scopes: string
  api_version: string
  token_life: string
  notes: string[]
}

export interface Connection {
  id: number
  provider: string
  provider_name: string
  kind: string
  name: string
  status: string
  status_label: string
  notice: string
  remote_office_id: string
  remote_office_name: string
  client_id: string
  has_client_secret: boolean
  redirect_uri: string
  auth_base: string
  api_base: string
  scopes: string
  api_version: string
  has_access_token: boolean
  has_refresh_token: boolean
  access_expires_at: string
  access_token_expired: boolean
  last_checked_at: string
  last_error: string
  verified: boolean
  connected_at: string
  connected_by: string
  revoked_at: string
  revoke_reason: string
  note: string
  version: number
}

export interface EmployeeMap {
  employee_id: number
  employee_no: string
  name: string
  department: string
  remote_id: string
  remote_no: string
  remote_name: string
}

export interface SendPreviewRow {
  target_kind: string
  target_id: number
  label: string
  detail: string
  sendable: boolean
  reason: string
  already_sent: boolean
  remote_id: string
}

export interface SendPreview {
  connection: Connection
  kind: string
  period: string
  rows: SendPreviewRow[]
  sendable: number
  blocked: number
  warnings: string[]
  idempotency_key: string
  notice: string
}

export interface SendItem {
  id: number
  target_kind: string
  target_id: number
  label: string
  status: string
  remote_id: string
  http_status: number
  error_code: string
  error_text: string
  attempt: number
  sent_at: string
  retryable: boolean
  retry_after_seconds: number
}

export interface SendBatch {
  id: number
  connection_id: number
  provider: string
  provider_name: string
  kind: string
  period: string
  status: string
  status_label: string
  total_count: number
  ok_count: number
  ng_count: number
  attempt: number
  finished_at: string
  message: string
  mock: boolean
  note: string
  created_at: string
  created_by: string
  items: SendItem[]
}

// ---------------------------------------------------------------------------
// 画面の言葉（純粋な関数）
// ---------------------------------------------------------------------------

/** 分を「8時間30分」の形にする（確認の合計に出す）。 */
export function minutesText(minutes: number): string {
  const sign = minutes < 0 ? '-' : ''
  const n = Math.abs(minutes)
  const h = Math.floor(n / 60)
  const m = n % 60
  if (h === 0) return `${sign}${m}分`
  if (m === 0) return `${sign}${h}時間`
  return `${sign}${h}時間${m}分`
}

/** 1000 = 1 日の日数を「1.5 日」の形にする。 */
export function daysText(milli: number): string {
  return `${(milli / 1000).toFixed(1)} 日`
}

/** 対象年月（YYYY-MM）を「2026年8月」にする。 */
export function periodText(label: string): string {
  if (label.length < 7) return label
  return `${label.slice(0, 4)}年${Number(label.slice(5, 7))}月`
}

/**
 * ひな型が「正式に対応している形」かどうかの説明。
 * 公開仕様を確かめたひな型だけ、製品の名前を出す。
 */
export function templateOriginText(t: { official: boolean; preset_name: string; origin: string }): string {
  if (t.official) return `${t.preset_name}（公開されている仕様を確かめたひな型）`
  if (t.origin === 'header_import') return 'サンプル CSV の見出しから作ったひな型（会社独自）'
  return '会社独自のひな型'
}

/** 送信の 1 件の状態を、画面の言葉にする。 */
export function sendItemText(item: SendItem): string {
  switch (item.status) {
    case 'ok':
      return item.remote_id ? `受け付けられました（相手側の番号 ${item.remote_id}）` : '受け付けられました'
    case 'failed':
      return item.retryable
        ? `失敗しました（${item.error_text}）。${item.retry_after_seconds} 秒ほど置いてから送り直せます`
        : `失敗しました（${item.error_text}）`
    case 'skipped':
      return item.error_text || '送りませんでした'
    case 'cancelled':
      return '取り消しました'
    default:
      return '未送信'
  }
}

/** 仕訳の候補が「いま何を待っているか」。 */
export function journalTodoText(e: JournalEntry): string {
  if (e.status === 'cancelled') return '取り消し済み'
  if (e.unmapped) return '対応表で勘定科目と税区分を決めてください'
  if (!e.balanced) return '借方と貸方の合計が合いません'
  if (e.remote_changed) return '相手側で変わっています。内容を確かめてください'
  if (e.status === 'draft') return '内容を確かめて承認してください'
  if (e.status === 'approved') return '書き出し、または送信できます'
  if (e.status === 'failed') return '送信に失敗しました。理由を確かめてください'
  return ''
}
