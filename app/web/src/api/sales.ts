/**
 * 販売（顧客・見積・受注・納品・請求・入金・売上）の型と小さな補助。
 *
 * 金額・税・状態の判断はサーバーが行う。画面は受け取った値を表示するだけにし、
 * 同じ計算を二重に実装しない（端数のずれを防ぐため）。
 */
import type { Claim } from './ops'
import { serverToday } from './clock'

/* ------------------------------------------------------------ 共通 */

export interface FlowStage {
  key: string
  label: string
  /**
   * done（済）/ current（進行中）/ todo（これから）/ stopped（中止）/ skipped（なし）/
   * hidden（見る人がその伝票を見る権限を持たないため、番号・金額・進み具合をサーバーが返していない）
   */
  state: 'done' | 'current' | 'todo' | 'stopped' | 'skipped' | 'hidden'
  detail: string
  link?: string
}

/** 「次にできる操作」。権限の無い操作はサーバーが最初から除いて返す。 */
export interface DocAction {
  key: string
  label: string
  primary: boolean
  variant: '' | 'save' | 'submit' | 'approve' | 'danger'
  disabled: boolean
  hint: string
  link?: string
}

export interface DocLine {
  id: number
  line_no: number
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
  unit_price: number
  tax_rate: number
  amount: number
  note: string
  source_quote_line_id?: number
  order_line_id?: number
  delivery_line_id?: number
  delivered_milli?: number
  invoiced?: boolean
  quantity_text: string
  remain_text?: string
}

export interface TaxRow {
  tax_rate: number
  taxable_amount: number
  tax_amount: number
}

export interface Totals {
  subtotal: number
  discount: number
  tax_total: number
  total: number
  tax_rows: TaxRow[]
}

export interface CalcResult {
  lines: { amount: number; quantity_text: string; valid: boolean }[]
  totals: Totals
}

export interface ApprovalSummary {
  request_id: number
  status: string
  status_label: string
  step_name: string
  assignees: string[]
  requester_name: string
  requested_at: string
  last_comment: string
}

export interface StaffOption {
  id: number
  name: string
  department: string
}

/** 担当部署（自社）の選択肢の 1 つ。 */
export interface DepartmentOption {
  id: number
  name: string
}

/**
 * 担当部署（自社）の選択肢（GET /api/sales/department-options）。
 *
 * 伝票に担当部署を付けると、その部署の人と、全社を見られる人だけがその伝票を見られる。
 * 選べる部署は、指定した操作の権限の範囲でサーバーが決める。
 */
export interface DepartmentOptions {
  items: DepartmentOption[]
  /** 「全社共通」（どの部署の人も見られる）を選べるか */
  allow_shared: boolean
  /** はじめに選んでおく部署（その人の部署。選べなければ null） */
  default_id: number | null
  scope: string
  /** 選べる範囲の名前（全社／自部署／自部署と配下／自分のみ） */
  scope_label: string
}

/* ------------------------------------------------------------ 顧客 */

export interface Customer {
  id: number
  code: string
  name: string
  name_kana: string
  customer_type: string
  postal_code: string
  address1: string
  address2: string
  phone: string
  fax: string
  email: string
  contact_department: string
  staff_employee_id: number | null
  staff_name?: string
  /** 担当部署（自社）。null は全社共通（どの部署の人も見られる） */
  department_id: number | null
  /** 担当部署の名前（'' は全社共通） */
  department_name: string
  closing_day: number
  payment_month_offset: number
  payment_day: number
  note: string
  is_active: boolean
  version: number
  open_order_count?: number
  unpaid_amount?: number
}

export interface CustomerContact {
  id: number
  customer_id: number
  name: string
  name_kana: string
  title: string
  department: string
  phone: string
  mobile: string
  email: string
  is_primary: boolean
  note: string
  version: number
}

export interface CustomerActivity {
  id: number
  customer_id: number
  contact_id: number | null
  contact_name?: string
  occurred_on: string
  kind: string
  kind_label: string
  summary: string
  detail: string
  employee_id: number | null
  staff_name?: string
  version: number
}

export interface DuplicateCandidate {
  id: number
  code: string
  name: string
  phone: string
  reason: string
}

export interface DuplicatesResponse {
  items: DuplicateCandidate[]
  /** ほかの部署の、似ているお客様の件数（見る権限が無いため、中身は返らない） */
  hidden_count: number
}

export interface CustomerDetail {
  customer: Customer
  contacts: CustomerContact[]
  activities: CustomerActivity[]
  /** 最近の取引とクレーム（見る権限のあるものだけ） */
  recent: {
    quotes?: Quote[]
    orders?: Order[]
    deliveries?: Delivery[]
    invoices?: Invoice[]
    claims?: Claim[]
  }
}

/* ------------------------------------------------------------ 見積 */

export interface Quote {
  id: number
  quote_no: string
  customer_id: number
  customer_name: string
  contact_id: number | null
  contact_name: string
  subject: string
  quoted_on: string
  valid_until: string
  status: string
  status_label: string
  revision: number
  parent_quote_id: number | null
  parent_quote_no: string
  superseded: boolean
  newer_quote_id: number | null
  newer_quote_no: string
  staff_employee_id: number | null
  staff_name: string
  /** 担当部署（自社）。null は全社共通 */
  department_id: number | null
  /** 担当部署の名前（'' は全社共通） */
  department_name: string
  subtotal: number
  discount: number
  tax_total: number
  total: number
  note: string
  internal_note: string
  lost_reason: string
  confirmed_at: string
  created_at: string
  updated_at: string
  version: number
  order_id: number | null
  order_no: string
  /** 受注済みだが、見る人がその受注を見る権限を持たないため、order_id・order_no を返していない */
  order_hidden?: boolean
  lines: DocLine[] | null
  tax_rows: TaxRow[] | null
  approval_required: boolean
  approval: ApprovalSummary | null
  flow: FlowStage[] | null
  actions: DocAction[] | null
  /** 確定した見積書の内容（確定の時点で固定したもの）。確定していなければ null */
  frozen: FrozenDocument | null
}

/* ------------------------------------------------------------ 受注・納品 */

export interface DeliverySummary {
  id: number
  delivery_no: string
  delivered_on: string
  status: string
  status_label: string
  total: number
  invoiced: boolean
}

export interface Order {
  id: number
  order_no: string
  customer_id: number
  customer_name: string
  contact_id: number | null
  contact_name: string
  subject: string
  ordered_on: string
  due_on: string
  status: string
  status_label: string
  source_quote_id: number | null
  source_quote_no: string
  /** 見積から作ったが、見る人がその見積を見る権限を持たないため、元の見積の番号を返していない */
  source_quote_hidden?: boolean
  staff_employee_id: number | null
  staff_name: string
  /** 担当部署（自社）。null は全社共通 */
  department_id: number | null
  /** 担当部署の名前（'' は全社共通） */
  department_name: string
  subtotal: number
  discount: number
  tax_total: number
  total: number
  note: string
  /** 見る人が納品を見る権限を持たない（または範囲の外の納品がある）ため、納品の一覧・進み具合を返していない */
  delivery_hidden?: boolean
  /** 見る人が請求書を見る権限を持たない（または範囲の外の請求書がある）ため、請求済みの金額を返していない */
  invoice_hidden?: boolean
  cancelled_at: string
  cancel_reason: string
  created_at: string
  updated_at: string
  version: number
  delivered_amount: number
  delivered_percent: number
  invoiced_amount: number
  uninvoiced_delivered: boolean
  has_remaining: boolean
  lines: DocLine[] | null
  tax_rows: TaxRow[] | null
  deliveries: DeliverySummary[] | null
  /** この受注で発行した受注書・注文請書（旧版・取り消した版を含む） */
  acks: OrderAckSummary[] | null
  flow: FlowStage[] | null
  actions: DocAction[] | null
}

export interface Delivery {
  id: number
  delivery_no: string
  customer_id: number
  customer_name: string
  /** 担当部署（自社。受注の担当部署を引き継ぐ）。null は全社共通 */
  department_id: number | null
  /** 担当部署の名前（'' は全社共通） */
  department_name: string
  order_id: number | null
  order_no: string
  subject: string
  delivered_on: string
  status: string
  status_label: string
  subtotal: number
  tax_total: number
  total: number
  note: string
  cancelled_at: string
  cancel_reason: string
  created_at: string
  version: number
  invoiced: boolean
  invoice_nos: string[] | null
  invoice_ids: number[] | null
  lines: DocLine[] | null
  tax_rows: TaxRow[] | null
  actions: DocAction[] | null
  /** 納品書の内容（登録の時点で固定したもの） */
  frozen: FrozenDocument | null
}

/* ------------------------------------------------------------ 請求・入金 */

export interface InvoicePayment {
  payment_id: number
  paid_on: string
  amount: number
  method_label: string
  cancelled: boolean
}

export interface IssueLogEntry {
  action: string
  action_label: string
  acted_at: string
  actor_name: string
  note: string
}

export interface Invoice {
  id: number
  invoice_no: string
  customer_id: number
  customer_name: string
  /** 担当部署（自社）。null は全社共通 */
  department_id: number | null
  /** 担当部署の名前（'' は全社共通） */
  department_name: string
  invoiced_on: string
  period_from: string
  period_to: string
  payment_due_on: string
  status: string
  status_label: string
  subtotal: number
  discount: number
  tax_total: number
  total: number
  paid_amount: number
  /** 返還請求書（返品・値引き）の税込の合計 */
  credited_amount: number
  outstanding: number
  payment_state: string
  overdue: boolean
  /** 入金と返還の合計が請求額を超えた額（返金などで精算が要る） */
  overpaid: number
  issuer_name: string
  issuer_address: string
  issuer_tel: string
  issuer_reg_no: string
  issued_at: string
  issue_count: number
  note: string
  cancelled_at: string
  cancel_reason: string
  created_at: string
  version: number
  lines: DocLine[] | null
  tax_rows: TaxRow[] | null
  payments: InvoicePayment[] | null
  issue_log: IssueLogEntry[] | null
  delivery_nos: string[] | null
  order_nos: string[] | null
  issue_approval_required: boolean
  cancel_approval_required: boolean
  issue_approval: ApprovalSummary | null
  cancel_approval: ApprovalSummary | null
  flow: FlowStage[] | null
  actions: DocAction[] | null
  /** 発行した請求書の内容（発行の時点で固定したもの）。発行していなければ null */
  frozen: FrozenDocument | null
  /** この請求書に対して作った返還請求書（返品・値引き。取り消したものを含む） */
  credit_notes: CreditNoteSummary[] | null
  /** 返還請求書の発行に承認が要る設定か（要るときは、発行ではなく申請になる） */
  credit_approval_required: boolean
  /** 返還請求書の申請（承認が要る設定のとき。新しい順） */
  credit_requests: CreditRequest[] | null
  /** この請求書が訂正した前の請求書と、この請求書を訂正した請求書（修正インボイス） */
  corrects: InvoiceRef | null
  corrected_by: InvoiceRef[] | null
}

export interface CandidateLine {
  delivery_line_id: number
  item_name: string
  quantity_text: string
  unit: string
  unit_price: number
  tax_rate: number
  amount: number
}

export interface InvoiceCandidate {
  delivery_id: number
  delivery_no: string
  delivered_on: string
  order_no: string
  subject: string
  subtotal: number
  /** 納品の担当部署（自社）。null は全社共通 */
  department_id: number | null
  /** 担当部署の名前（'' は全社共通） */
  department_name: string
  lines: CandidateLine[]
}

export interface InvoiceCandidatesResponse {
  items: InvoiceCandidate[]
  customer: {
    id: number
    name: string
    closing_day: number
    payment_month_offset: number
    payment_day: number
    terms_label: string
    department_id: number | null
    department_name: string
  }
  suggested: { invoiced_on: string; payment_due_on: string }
}

export interface Allocation {
  invoice_id: number
  invoice_no: string
  amount: number
}

export interface Payment {
  id: number
  customer_id: number
  customer_name: string
  /** 担当部署（自社）。null は全社共通 */
  department_id: number | null
  /** 担当部署の名前（'' は全社共通） */
  department_name: string
  paid_on: string
  amount: number
  method: string
  method_label: string
  note: string
  cancelled: boolean
  cancelled_at: string
  cancel_reason: string
  created_at: string
  allocated: number
  unallocated: number
  allocations: Allocation[]
  /** 見る権限の無い請求書へ割り当てた額（その請求書の番号は返らない） */
  hidden_allocated: number
  /** この入金で発行した領収書（取り消したものを含む） */
  receipts: ReceiptSummary[] | null
}

export interface OutstandingInvoice {
  id: number
  invoice_no: string
  invoiced_on: string
  payment_due_on: string
  total: number
  paid_amount: number
  credited_amount: number
  outstanding: number
}

/* ------------------------------------------------------------ 売上集計 */

export interface ReportRow {
  key: string
  label: string
  /** 当初売上（返品・値引きを引く前） */
  amount: number
  net: number
  count: number
  /** 返品（返還請求書 kind=return） */
  returns: number
  /** 値引き・割戻しなど（返還請求書 kind≠return） */
  discounts: number
  /** 純売上 ＝ 当初売上 − 返品 − 値引き（入金日ベースは当初売上と同じ） */
  net_amount: number
  /** 取り消した伝票（当初売上には入れない） */
  cancelled: number
  cancelled_count: number
}

/** 税率ごとの金額（当初売上と返還等を分けて並べる）。 */
export interface ReportRateRow {
  tax_rate: number
  taxable: number
  tax: number
  credit_taxable: number
  credit_tax: number
  net_taxable: number
  net_tax: number
}

/** 当初売上・値引き・返品・取消・純売上を、混ぜずに並べたもの。 */
export interface ReportBreakdown {
  gross_excluding: number
  doc_discount: number
  taxable_excluding: number
  tax: number
  gross_including: number
  return_excluding: number
  return_tax: number
  return_including: number
  credit_discount_excluding: number
  credit_discount_tax: number
  credit_discount_including: number
  net_excluding: number
  net_tax: number
  net_including: number
  cancelled_including: number
  cancelled_count: number
  rates: ReportRateRow[] | null
  credit_note_count: number
  /** この基準で、返品・値引きをいつ反映するかの説明 */
  credit_timing: string
}

/** 期間の終わりの日の売掛残高。 */
export interface Receivable {
  as_of: string
  invoiced: number
  credited: number
  paid: number
  outstanding: number
  overdue: number
  overdue_count: number
  invoice_count: number
}

export interface SalesReport {
  basis: string
  basis_label: string
  from: string
  to: string
  group_by: string
  group_label: string
  rows: ReportRow[]
  total: number
  net_total: number
  count: number
  net_available: boolean
  amount_label: string
  notes: string[]
  breakdown: ReportBreakdown
  receivable: Receivable
}

export interface ComparisonResponse {
  from: string
  to: string
  rows: { month: string; order: number; delivery: number; payment: number }[]
  totals: { order: number; delivery: number; payment: number }
  /** true なら、見る権限の範囲（担当部署）の伝票だけを数えている */
  limited: boolean
}

/* ------------------------------------------ 発行した帳票の内容（固定した写し） */

/** 帳票の右上の項目（番号・日付など）。 */
export interface PrintField {
  label: string
  value: string
}

/** 宛先（発行した時点のお客様の情報）。 */
export interface PrintParty {
  name: string
  honorific: string
  postal_code: string
  address: string
  contact: string
}

/** 発行者（発行した時点の自社の情報）。 */
export interface PrintIssuer {
  name: string
  postal_code: string
  address: string
  phone: string
  fax: string
  email: string
  /** 適格請求書発行事業者の登録番号（未登録なら空） */
  reg_no: string
  staff: string
}

export interface PrintLine {
  date: string
  item: string
  spec: string
  quantity: string
  unit: string
  unit_price: number
  tax_rate: number
  amount: number
  note: string
}

export interface PrintTaxRow {
  rate: number
  taxable: number
  tax: number
  discount: number
}

/** 合計欄の 1 行（PDF・Excel・画面で同じ並び・同じ言葉）。 */
export interface PrintTotal {
  label: string
  value: number
  strong: boolean
}

/** 帳票の中身（PDF・Excel と同じもの）。画面はこれを表示する。 */
export interface PrintView {
  kind: string
  title: string
  number: string
  fields: PrintField[]
  recipient: PrintParty
  issuer: PrintIssuer
  subject: string
  lead: string
  total_label: string
  lines: PrintLine[]
  show_date: boolean
  subtotal: number
  discount: number
  tax_total: number
  total: number
  tax_rows: PrintTaxRow[]
  notes: string
  extra: PrintField[]
  stamp: string
  stamp_note: string
  footer: string
  totals: PrintTotal[]
}

/** 税率ごとの合計（適格請求書の記載事項）。 */
export interface SnapshotTaxRow {
  tax_rate: number
  /** その税率の明細の合計（税抜。値引きの行を含む） */
  gross: number
  /** 伝票全体の値引きのうち、この税率に割り振った額 */
  discount: number
  taxable_amount: number
  tax_amount: number
}

/** 関連する帳票（見る人が見られるものだけ返る）。 */
export interface SnapshotRef {
  type: string
  id: number
  no: string
  date: string
}

/**
 * 発行した時点で固定した帳票の内容。
 *
 * - issue … 発行（見積の確定・納品の登録・請求書の発行）の時点で固定したもの
 * - migration … この仕組みの前に発行した帳票を、管理者が移行時点の情報で固定したもの（発行時点ではない）
 * - legacy … まだ固定していない、この仕組みの前に発行した帳票（今の登録内容で組み立てて表示している）
 */
export interface FrozenDocument {
  state: 'issue' | 'migration' | 'legacy'
  label: string
  notice: string
  fixed_at: string
  fixed_by: string
  /** 「移行時点の情報で固定する」を出してよいか（管理者で、その帳票を扱える人のとき） */
  can_freeze: boolean
  rounding: string
  rounding_label: string
  price_basis: string
  price_basis_label: string
  tax_rows: SnapshotTaxRow[]
  related: SnapshotRef[]
  print: PrintView
}

/* ------------------------------------------ 返還請求書（適格返還請求書） */

export const CREDIT_KINDS = [
  { value: 'return', label: '返品' },
  { value: 'discount', label: '値引き' },
  { value: 'rebate', label: '割戻し（販売奨励金など）' },
  { value: 'other', label: 'その他の対価の返還' },
]

export interface CreditNoteLine {
  id: number
  line_no: number
  invoice_line_id: number | null
  /** 返還等の基になった取引の日（元の納品日） */
  transaction_on: string
  item_name: string
  spec: string
  quantity_milli: number
  quantity_text: string
  unit: string
  unit_price: number
  tax_rate: number
  amount: number
  note: string
}

export interface CreditNote {
  /** クレームから出したときの元のクレーム（連携。結んであるだけです） */
  claim_id?: number | null
  claim_no?: string
  claim_title?: string
  id: number
  credit_no: string
  invoice_id: number
  invoice_no: string
  customer_id: number
  customer_name: string
  department_id: number | null
  department_name: string
  kind: string
  kind_label: string
  credited_on: string
  status: string
  status_label: string
  reason: string
  note: string
  subtotal: number
  tax_total: number
  total: number
  issued_at: string
  cancelled_at: string
  cancel_reason: string
  created_at: string
  version: number
  lines: CreditNoteLine[] | null
  tax_rows: TaxRow[] | null
  /** 税込 1 万円未満で、適格返還請求書の交付の義務が免除される額か（交付してもよい） */
  exempt_below_10000: boolean
  frozen: FrozenDocument | null
  actions: DocAction[] | null
}

/* ------------------------------------------------------------ 受注書・注文請書 */

export interface OrderAckSummary {
  id: number
  ack_no: string
  /** confirmation（受注書）/ acceptance（注文請書） */
  kind: string
  kind_label: string
  /** 第何版か（出し直すたびに 1 ずつ増える） */
  revision: number
  issued_on: string
  /** issued（発行済み）/ superseded（差し替え済み）/ cancelled（取消） */
  status: string
  status_label: string
  total: number
}

export interface OrderAck extends OrderAckSummary {
  order_id: number
  order_no: string
  customer_id: number
  customer_name: string
  department_id: number | null
  department_name: string
  supersedes_id: number | null
  supersedes_no: string
  superseded_by_id: number | null
  superseded_by_no: string
  subject: string
  customer_po_no: string
  customer_po_on: string
  delivery_terms: string
  payment_terms: string
  subtotal: number
  discount: number
  tax_total: number
  note: string
  issued_at: string
  cancelled_at: string
  cancel_reason: string
  created_at: string
  version: number
  /** 注文請書のときの、収入印紙についての注意（空なら出さない） */
  stamp_duty_notice?: string
  frozen: FrozenDocument | null
  actions: DocAction[] | null
}

/* ------------------------------------------------------------ 領収書 */

export interface ReceiptSummary {
  id: number
  receipt_no: string
  payment_id: number
  issued_on: string
  amount: number
  /** issued（発行済み）/ cancelled（取消） */
  status: string
  status_label: string
}

export interface ReceiptAllocation {
  invoice_id: number
  invoice_no: string
  amount: number
}

export interface Receipt extends ReceiptSummary {
  customer_id: number
  customer_name: string
  department_id: number | null
  department_name: string
  addressed_to: string
  purpose: string
  paid_on: string
  method: string
  method_label: string
  reissue_of_id: number | null
  reissue_of_no: string
  note: string
  issued_at: string
  cancelled_at: string
  cancel_reason: string
  created_at: string
  version: number
  /** 紙で渡すときの収入印紙の注意（5 万円以上のときだけ） */
  stamp_notice?: string
  allocations: ReceiptAllocation[] | null
  frozen: FrozenDocument | null
  actions: DocAction[] | null
}

export interface CreditNoteSummary {
  id: number
  credit_no: string
  kind: string
  kind_label: string
  credited_on: string
  status: string
  status_label: string
  total: number
}

/** 返還請求書を作る前の確かめ（保存しない）。 */
export interface CreditPreview {
  lines: CreditNoteLine[]
  subtotal: number
  tax_total: number
  total: number
  tax_rows: TaxRow[]
  rounding: string
  rounding_label: string
  exempt_below_10000: boolean
}

/* ------------------------------------------- 返品のあとの品物の扱い・返還請求書の承認 */

/** 返品の品物の扱いの記録（在庫を動かしたかどうかを含む）。 */
export interface CreditStock {
  id: number
  credit_note_id: number
  credit_note_line_id: number | null
  /** to_stock / to_defective / scrap / none */
  disposition: string
  disposition_label: string
  reason_kind: string
  reason_label: string
  item_id: number | null
  item_name: string
  item_code: string
  quantity_milli: number
  quantity_text: string
  location: string
  lot_no: string
  process_key: string
  stock_move_id: number | null
  note: string
  created_at: string
  created_by: string
}

export interface CreditStockPlanLine {
  credit_note_line_id: number
  line_no: number
  item_name: string
  spec: string
  quantity_milli: number
  quantity_text: string
  unit: string
  handled: boolean
  record: CreditStock | null
  /** 処理の番号（そのまま送り返す。同じ処理は 1 回だけ） */
  process_key: string
}

export interface CreditStockPlan {
  credit_note_id: number
  credit_no: string
  kind: string
  kind_label: string
  status: string
  needs_handling: boolean
  lines: CreditStockPlanLine[] | null
  records: CreditStock[] | null
  notice: string
}

export interface CreditRequestLine {
  id: number
  line_no: number
  invoice_line_id: number
  item_name: string
  quantity_milli: number
  quantity_text: string
  amount: number
  note: string
}

/** 返還請求書の申請（承認が要る設定のとき。承認されるまで発行しない）。 */
export interface CreditRequest {
  id: number
  invoice_id: number
  invoice_no: string
  customer_id: number
  customer_name: string
  department_id: number | null
  department_name: string
  kind: string
  kind_label: string
  credited_on: string
  reason: string
  note: string
  subtotal: number
  tax_total: number
  total: number
  /** draft / pending / issued / returned / rejected / withdrawn */
  status: string
  status_label: string
  credit_note_id: number | null
  credit_no: string
  issued_at: string
  created_at: string
  version: number
  lines: CreditRequestLine[] | null
  approval: ApprovalSummary | null
}

/** 請求書の明細のうち、返品・値引きできる残り。 */
export interface CreditableLine {
  invoice_line_id: number
  line_no: number
  transaction_on: string
  item_name: string
  spec: string
  quantity_milli: number
  quantity_text: string
  returned_milli: number
  remaining_milli: number
  remaining_text: string
  unit: string
  unit_price: number
  tax_rate: number
  amount: number
  credited_amount: number
  remaining_amount: number
}

export interface CreditableInvoice {
  invoice_id: number
  invoice_no: string
  invoiced_on: string
  status: string
  lines: CreditableLine[]
  /** 税率ごとの、まだ返還できる対価の額（税抜） */
  limits: TaxRow[]
  rounding: string
  rounding_label: string
  /** true なら、発行ではなく承認の申請になる（承認されるまで発行しない） */
  approval_required: boolean
  /** 返品の品物の扱いについての説明（発行だけでは在庫が動かない） */
  stock_notice: string
}

/** 訂正の関係にある請求書（修正インボイス）。 */
export interface InvoiceRef {
  id: number
  invoice_no: string
  invoiced_on: string
  status: string
  status_label: string
}

/* ------------------------------------------------------------ 補助 */

export const TAX_RATES = [
  { value: 10, label: '10%' },
  { value: 8, label: '8%（軽減税率）' },
  { value: 0, label: '非課税' },
]

export function taxRateLabel(rate: number): string {
  return TAX_RATES.find((t) => t.value === rate)?.label ?? `${rate}%`
}

/**
 * 日本時間の今日（YYYY-MM-DD）。このパソコンの時計ではなく、親機の時計から決める
 * （時計のずれたパソコンでも、伝票の日付の初期値がずれないように。api/clock.ts）。
 */
export function todayISO(): string {
  return serverToday()
}

/** YYYY-MM-DD に日数を足す。 */
export function addDaysISO(iso: string, days: number): string {
  const [y, m, d] = iso.split('-').map(Number)
  if (!y || !m || !d) return ''
  return new Date(Date.UTC(y, m - 1, d + days)).toISOString().slice(0, 10)
}

export const CUSTOMER_TYPES = [
  { value: 'corporate', label: '法人' },
  { value: 'individual', label: '個人' },
  { value: 'other', label: 'その他' },
]

export const ACTIVITY_KINDS = [
  { value: 'visit', label: '訪問' },
  { value: 'call', label: '電話' },
  { value: 'email', label: 'メール' },
  { value: 'meeting', label: '打合せ' },
  { value: 'other', label: 'その他' },
]

export const PAYMENT_METHODS = [
  { value: 'transfer', label: '振込' },
  { value: 'cash', label: '現金' },
  { value: 'check', label: '小切手・手形' },
  { value: 'offset', label: '相殺' },
  { value: 'other', label: 'その他' },
]

export function dayLabel(day: number): string {
  return day >= 31 ? '月末' : `${day}日`
}

export function paymentTermLabel(closingDay: number, offset: number, payDay: number): string {
  const month = offset === 0 ? '当月' : offset === 1 ? '翌月' : offset === 2 ? '翌々月' : ''
  // 「翌月月末」ではなく「翌月末」と書く
  const pay = month ? (payDay >= 31 ? `${month}末` : `${month}${payDay}日`) : `${offset}か月後の${dayLabel(payDay)}`
  return `${dayLabel(closingDay)}締め・${pay}払い`
}

/** 状態に応じた色（色だけに頼らないよう、必ず文字の状態名と一緒に使う）。 */
export function statusTone(status: string): 'gray' | 'blue' | 'green' | 'orange' | 'red' {
  switch (status) {
    case 'confirmed':
    case 'issued':
    case 'delivered':
    case 'closed':
    case 'paid':
      return 'green'
    case 'pending':
    case 'delivering':
    case 'open':
      return 'blue'
    case 'expired':
    case 'partial':
      return 'orange'
    case 'lost':
    case 'cancelled':
      return 'red'
    default:
      return 'gray'
  }
}

/** 内部の数量（1000 倍の整数）を表示用にする（1500 → "1.5"）。 */
export function formatQty(milli: number): string {
  const neg = milli < 0
  const v = Math.abs(milli)
  const whole = Math.floor(v / 1000)
  const frac = v % 1000
  const s = frac ? `${whole}.${String(frac).padStart(3, '0').replace(/0+$/, '')}` : String(whole)
  return neg ? `-${s}` : s
}

/** 数量の入力を整える（全角数字を半角に）。 */
export function normalizeNumberInput(v: string): string {
  return v.replace(/[０-９．，－]/g, (c) => String.fromCharCode(c.charCodeAt(0) - 0xfee0))
}
