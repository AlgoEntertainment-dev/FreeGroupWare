/** 案件・工程・在庫・原価・経費・備品・車両・クレーム・期限通知（ものづくりと管理）の型と表示の補助。 */
import type { ApprovalRequest } from './types'
import { normalizeNumberInput } from './sales'

/* ------------------------------------------------------------------ 案件・工程 */

export type ProjectStatus = 'planning' | 'active' | 'on_hold' | 'done' | 'cancelled'

export const PROJECT_STATUSES: { value: ProjectStatus; label: string }[] = [
  { value: 'planning', label: '準備中' },
  { value: 'active', label: '進行中' },
  { value: 'on_hold', label: '保留' },
  { value: 'done', label: '完了' },
  { value: 'cancelled', label: '中止' },
]

export interface Project {
  id: number
  project_no: string
  name: string
  customer_id: number | null
  customer_name: string
  source_order_id: number | null
  order_no: string
  manager_employee_id: number | null
  manager_name: string
  department_id: number | null
  department_name: string
  status: ProjectStatus
  status_label: string
  start_on: string
  due_on: string
  completed_on: string
  revenue_amount: number
  budget_material: number
  budget_labor: number
  budget_expense: number
  budget_outsource: number
  note: string
  created_at: string
  updated_at: string
  version: number
  task_count: number
  task_done: number
  progress: number
  late: boolean
  /** 受注から作ったが、見る人がその受注を見る権限を持たないため、source_order_id・order_no を返していない */
  order_hidden?: boolean
  /** 受注の金額を写した売上を、見る人に返していない（受注も原価・粗利も見られない人） */
  revenue_hidden?: boolean
}

export interface Task {
  id: number
  project_id: number
  name: string
  assignee_employee_id: number | null
  assignee_name: string
  planned_start_on: string
  planned_end_on: string
  actual_start_on: string
  actual_end_on: string
  progress: number
  status: 'todo' | 'doing' | 'done'
  status_label: string
  sort_order: number
  note: string
  late: boolean
  version: number
}

export interface GanttTask extends Task {
  project_no: string
  project_name: string
  project_status: ProjectStatus
  project_due_on: string
}

export interface ProjectCan {
  update: boolean
  delete: boolean
  task_read: boolean
  task: boolean
  cost: boolean
  cost_entry: boolean
  work_log: boolean
  stock_read: boolean
  stock: boolean
  expense: boolean
}

export interface ProjectDetail {
  project: Project
  tasks: Task[]
  can: ProjectCan
}

export interface OrderOption {
  id: number
  order_no: string
  subject: string
  customer_name: string
  ordered_on: string
  due_on: string
  amount: number
}

export interface OrderLineOption {
  id: number
  line_no: number
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
}

export function projectTone(status: string): 'gray' | 'blue' | 'green' | 'orange' | 'red' {
  switch (status) {
    case 'active': return 'blue'
    case 'done': return 'green'
    case 'on_hold': return 'orange'
    case 'cancelled': return 'red'
    default: return 'gray'
  }
}

/* ------------------------------------------------------------------ 在庫 */

export interface Item {
  id: number
  code: string
  name: string
  unit: string
  unit_cost: number
  reorder_point_milli: number
  /** 在庫から発注の下書きを作るとき（連携。使わない会社では空） */
  default_supplier_id?: number | null
  default_supplier_name?: string
  order_lot_milli?: number
  location: string
  is_active: boolean
  note: string
  version: number
  on_hand_milli: number
  allocated_milli: number
  available_milli: number
  stock_value: number
  below_reorder: boolean
}

export type MoveKind = 'receive' | 'issue' | 'use' | 'adjust' | 'cancel'

export interface StockMove {
  id: number
  item_id: number
  item_code: string
  item_name: string
  unit: string
  moved_on: string
  kind: MoveKind
  kind_label: string
  quantity_milli: number
  unit_cost: number
  amount: number
  project_id: number | null
  project_no: string
  project_name: string
  /** 案件で使った記録だが、見る人がその案件を見る権限の範囲に入らないため、project_id・project_no・project_name を返していない */
  project_hidden?: boolean
  allocation_id: number | null
  reverses_id: number | null
  cancelled: boolean
  note: string
  created_by: string
  created_at: string
}

export interface StockAllocation {
  id: number
  item_id: number
  item_code: string
  item_name: string
  unit: string
  order_line_id: number | null
  order_id: number | null
  order_no: string
  order_line_name: string
  /** 見る人がその受注を見る権限を持たないため、order_id・order_no を返していない（明細の品名は返す） */
  order_hidden?: boolean
  project_id: number | null
  project_no: string
  project_name: string
  /** 見る人がその案件を見る権限の範囲に入らないため、project_id・project_no・project_name を返していない */
  project_hidden?: boolean
  quantity_milli: number
  used_milli: number
  remaining_milli: number
  status: 'active' | 'released' | 'done'
  status_label: string
  note: string
  created_at: string
}

export interface StockAdjustment {
  id: number
  item_id: number
  item_name: string
  unit: string
  counted_milli: number
  system_milli: number
  counted_on: string
  reason: string
  status: string
  status_label: string
  requested_by: string
  created_at: string
  decided_at: string
}

export interface StockCan {
  manage: boolean
  move: boolean
  adjust: boolean
}

export interface ItemDetail {
  item: Item
  moves: StockMove[]
  moves_total: number
  allocations: StockAllocation[]
  adjustments: StockAdjustment[]
  can: StockCan
}

export const MOVE_KINDS: { value: 'receive' | 'issue' | 'use'; label: string }[] = [
  { value: 'receive', label: '入庫（仕入れ・受け入れ）' },
  { value: 'issue', label: '出庫（出荷・持ち出し）' },
  { value: 'use', label: '案件で使う' },
]

/* ------------------------------------------------------------------ 原価 */

export interface CostBucket {
  key: string
  label: string
  budget: number
  actual: number
}

export interface LaborLine {
  employee_id: number
  employee_name: string
  minutes: number
  amount: number
  uses_standard: boolean
}

export interface MaterialLine {
  item_id: number
  item_code: string
  item_name: string
  unit: string
  quantity_milli: number
  amount: number
}

export interface ExpenseCostLine {
  claim_id: number
  claim_no: string
  employee_name: string
  spent_on: string
  category_label: string
  description: string
  amount: number
  cost_amount: number
}

export interface CostEntry {
  id: number
  project_id: number
  spent_on: string
  category: string
  category_label: string
  description: string
  amount: number
  note: string
  created_by: string
  created_at: string
}

export interface CostReport {
  project_id: number
  project_no: string
  project_name: string
  customer_name: string
  status: ProjectStatus
  status_label: string
  due_on: string
  revenue: number
  material_stock: number
  material_manual: number
  labor: number
  labor_minutes: number
  expense_claims: number
  expense_manual: number
  outsource: number
  /** 仕入から入った実績原価（在庫を通さないものだけ。在庫品は material_stock に入る） */
  purchase_material: number
  purchase_outsource: number
  purchase_expense: number
  /** 発注したが、まだ仕入になっていない金額（**予定**。原価には入っていない） */
  order_committed: number
  total_cost: number
  gross_profit: number
  margin_permille: number | null
  budget_total: number
  buckets: CostBucket[]
  labor_lines?: LaborLine[]
  material_lines?: MaterialLine[]
  expense_lines?: ExpenseCostLine[]
  entries?: CostEntry[]
  purchase_lines?: CostPurchaseLine[]
  order_commits?: CostOrderCommit[]
  expense_tax_mode: 'exclude' | 'include'
  zero_rate_minutes: number
}

export interface WorkLog {
  id: number
  employee_id: number
  employee_name: string
  work_date: string
  project_id: number
  project_no: string
  project_name: string
  task_id: number | null
  task_name: string
  minutes: number
  note: string
  created_at: string
}

export interface WorkDay {
  date: string
  attendance_state: 'none' | 'open' | 'closed'
  attendance_minutes: number | null
  logged_minutes: number
  remaining_minutes: number | null
  closed_period: string
  logs: WorkLog[]
}

export interface CostSettings {
  standard_labor_rate: number
  expense_tax_mode: 'exclude' | 'include'
  updated_at: string
  version: number
}

export interface LaborRate {
  id: number
  employee_id: number
  employee_name: string
  effective_from: string
  rate_per_hour: number
  created_at: string
}

export const COST_ENTRY_CATEGORIES = [
  { value: 'outsource', label: '外注費' },
  { value: 'material', label: '材料費（在庫を通さないもの）' },
  { value: 'expense', label: '経費（直接）' },
  { value: 'other', label: 'その他' },
]

/* ------------------------------------------------------------------ 経費 */

export type ExpenseStatus = 'draft' | 'pending' | 'approved' | 'returned' | 'rejected' | 'withdrawn' | 'paid'

export interface ExpenseLine {
  id: number
  line_no: number
  spent_on: string
  category: string
  category_label: string
  description: string
  amount: number
  tax_rate: number
  project_id: number | null
  project_no: string
  project_name: string
  /** 案件を指定した明細だが、見る人がその案件を見る権限の範囲に入らないため、案件を返していない（本人の経費では立たない） */
  project_hidden?: boolean
  note: string
}

export interface ExpenseClaim {
  id: number
  claim_no: string
  employee_id: number
  employee_name: string
  department_id: number | null
  department_name: string
  title: string
  status: ExpenseStatus
  status_label: string
  total: number
  line_count: number
  submitted_at: string
  decided_at: string
  paid_on: string
  note: string
  created_at: string
  updated_at: string
  version: number
  lines?: ExpenseLine[]
}

export interface ExpenseDetail {
  claim: ExpenseClaim
  own: boolean
  approval: ApprovalRequest | null
  approval_required: boolean
  can: { edit: boolean; submit: boolean; withdraw: boolean; delete: boolean; settle: boolean; unsettle: boolean }
}

export const EXPENSE_CATEGORIES = [
  { value: 'transport', label: '交通費' },
  { value: 'travel', label: '出張費' },
  { value: 'supplies', label: '消耗品費' },
  { value: 'meal', label: '会議・食事代' },
  { value: 'communication', label: '通信費' },
  { value: 'entertainment', label: '接待交際費' },
  { value: 'other', label: 'その他' },
]

export function expenseTone(status: string): 'gray' | 'blue' | 'green' | 'orange' | 'red' {
  switch (status) {
    case 'pending': return 'blue'
    case 'approved': return 'orange'
    case 'paid': return 'green'
    case 'returned': return 'orange'
    case 'rejected': return 'red'
    default: return 'gray'
  }
}

/* ------------------------------------------------------------------ 備品 */

export interface EquipmentLoan {
  id: number
  equipment_id: number
  equipment_code: string
  equipment_name: string
  employee_id: number
  employee_name: string
  lent_on: string
  due_on: string
  returned_on: string
  purpose: string
  note: string
  late: boolean
}

export interface Equipment {
  id: number
  code: string
  name: string
  category: string
  location: string
  status: 'available' | 'lent' | 'repair' | 'retired'
  status_label: string
  manager_employee_id: number | null
  manager_name: string
  purchased_on: string
  inspection_due_on: string
  inspection_level: '' | 'soon' | 'overdue'
  note: string
  version: number
  loan: EquipmentLoan | null
}

export interface EquipmentInspection {
  id: number
  equipment_id: number
  inspected_on: string
  result: 'ok' | 'ng' | 'repair'
  result_label: string
  next_due_on: string
  note: string
  created_by: string
  created_at: string
}

export const EQUIPMENT_STATUSES = [
  { value: 'available', label: '使える' },
  { value: 'repair', label: '修理・点検中' },
  { value: 'retired', label: '廃棄済み' },
]

export const INSPECTION_RESULTS = [
  { value: 'ok', label: '問題なし' },
  { value: 'ng', label: '不具合あり' },
  { value: 'repair', label: '修理が必要' },
]

export function equipmentTone(status: string): 'gray' | 'blue' | 'green' | 'orange' | 'red' {
  switch (status) {
    case 'available': return 'green'
    case 'lent': return 'blue'
    case 'repair': return 'orange'
    default: return 'gray'
  }
}

/* ------------------------------------------------------------------ 車両 */

export interface Vehicle {
  id: number
  name: string
  plate_no: string
  capacity: number
  inspection_due_on: string
  insurance_due_on: string
  odometer_km: number
  is_active: boolean
  note: string
  version: number
  inspection_level: '' | 'soon' | 'overdue'
  insurance_level: '' | 'soon' | 'overdue'
  upcoming_count: number
}

export interface VehicleLog {
  id: number
  vehicle_id: number
  vehicle_name: string
  employee_id: number | null
  employee_name: string
  driven_on: string
  start_km: number
  end_km: number
  distance_km: number
  purpose: string
  note: string
  created_at: string
}

/* ------------------------------------------------------------------ クレーム */

export interface ClaimAction {
  id: number
  acted_on: string
  kind: string
  kind_label: string
  note: string
  employee_id: number | null
  employee_name: string
  created_by: string
  created_at: string
}

export interface Claim {
  id: number
  claim_no: string
  customer_id: number | null
  customer_name: string
  received_on: string
  received_by_employee_id: number | null
  received_by_name: string
  channel: string
  channel_label: string
  severity: 'low' | 'medium' | 'high'
  severity_label: string
  title: string
  detail: string
  status: 'open' | 'in_progress' | 'resolved' | 'closed'
  status_label: string
  assignee_employee_id: number | null
  assignee_name: string
  response_due_on: string
  resolved_on: string
  cause: string
  countermeasure: string
  project_id: number | null
  project_no: string
  /** 案件にひも付いているが、見る人がその案件を見る権限の範囲に入らないため、project_id・project_no を返していない */
  project_hidden?: boolean
  order_id: number | null
  order_no: string
  /** 受注にひも付いているが、見る人がその受注を見る権限を持たないため、order_id・order_no を返していない */
  order_hidden?: boolean
  created_at: string
  updated_at: string
  version: number
  late: boolean
  action_count: number
  actions?: ClaimAction[]
}

export const CLAIM_STATUSES = [
  { value: 'open', label: '受付' },
  { value: 'in_progress', label: '対応中' },
  { value: 'resolved', label: '解決' },
  { value: 'closed', label: '完了' },
]

export const CLAIM_CHANNELS = [
  { value: 'phone', label: '電話' },
  { value: 'mail', label: 'メール' },
  { value: 'visit', label: '来訪・訪問' },
  { value: 'web', label: 'Web・問い合わせフォーム' },
  { value: 'other', label: 'その他' },
]

export const CLAIM_SEVERITIES = [
  { value: 'low', label: '軽微' },
  { value: 'medium', label: '通常' },
  { value: 'high', label: '重大' },
]

export const CLAIM_ACTION_KINDS = [
  { value: 'contact', label: '連絡' },
  { value: 'investigate', label: '調査' },
  { value: 'fix', label: '対処' },
  { value: 'report', label: '報告' },
  { value: 'other', label: 'その他' },
]

export function claimTone(status: string): 'gray' | 'blue' | 'green' | 'orange' | 'red' {
  switch (status) {
    case 'open': return 'orange'
    case 'in_progress': return 'blue'
    case 'resolved': return 'green'
    default: return 'gray'
  }
}

/* ------------------------------------------------------------------ 期限通知 */

export interface DeadlineItem {
  id: number
  source: string
  source_label: string
  source_id: number
  due_on: string
  due_text: string
  title: string
  link_path: string
  status: 'open' | 'snoozed' | 'done'
  status_label: string
  snoozed_until: string
  last_notified_on: string
  assignee_employee_id: number | null
  assignee_name: string
  days_left: number
  level: 'overdue' | 'today' | 'soon' | 'later'
  completed_at: string
  auto_closed: boolean
}

export interface DeadlineRule {
  source: string
  label: string
  module: string
  module_enabled: boolean
  lead_days: number
  repeat_days: number
  notify_admins: boolean
  notify_assignee: boolean
  enabled: boolean
  version: number
}

export function dueTone(level: string): 'gray' | 'blue' | 'orange' | 'red' {
  switch (level) {
    case 'overdue': return 'red'
    case 'today':
    case 'soon': return 'orange'
    case 'later': return 'blue'
    default: return 'gray'
  }
}

/** 期限までの日数の説明。 */
export function daysLeftText(days: number): string {
  if (days < 0) return `${-days} 日過ぎています`
  if (days === 0) return 'きょうまで'
  return `あと ${days} 日`
}

/* ------------------------------------------------------------------ 選択肢 */

export interface PickPerson {
  id: number
  name: string
  department: string
}

export interface PickCustomer {
  id: number
  code: string
  name: string
}

/* ------------------------------------------------------------------ 入力と表示 */

/** 数量の入力（"1.5" など）を 1000 倍の整数にする。小数は 3 桁まで。読めなければ null。 */
export function parseQtyMilli(text: string): number | null {
  const t = normalizeNumberInput(text.trim()).replace(/[,，]/g, '')
  if (!/^\d+(\.\d{1,3})?$/.test(t)) return null
  const [whole = '0', frac = ''] = t.split('.')
  return Number(whole) * 1000 + Number(`${frac}000`.slice(0, 3))
}

/** 金額の入力を円の整数にする（「12,000」「１２０００円」も読む）。読めなければ null。 */
export function parseYen(text: string): number | null {
  const t = normalizeNumberInput(text.trim()).replace(/[,，円¥￥\s]/g, '')
  if (!/^\d+$/.test(t)) return null
  return Number(t)
}

/** 粗利率（1000 分率）を「68.3%」の形にする。 */
export function marginText(permille: number | null | undefined): string {
  if (permille === null || permille === undefined) return '—'
  return `${(permille / 10).toFixed(1)}%`
}

/** 時間の入力（「1:30」「90」「1.5」）を分にする。読めなければ null。 */
export function parseDuration(text: string): number | null {
  const t = normalizeNumberInput(text.trim()).replace(/：/g, ':')
  if (/^\d{1,2}:\d{2}$/.test(t)) {
    const [h = '0', m = '0'] = t.split(':')
    const mm = Number(m)
    return mm < 60 ? Number(h) * 60 + mm : null
  }
  if (/^\d+(\.\d+)?$/.test(t)) {
    // 「1.5」「2」は時間、「90」のように大きい数は分として読む
    const v = Number(t)
    return t.includes('.') || v <= 24 ? Math.round(v * 60) : Math.round(v)
  }
  return null
}

/* ------------------------------------------------------------------ ホーム画面 */

/** ホーム画面の「ものづくり・管理」の要点（見られる権限・使っている機能の分だけ返る）。 */
export interface OperationsSummary {
  deadline_open?: number
  deadline_overdue?: number
  deadline_items?: DeadlineItem[]
  /** 自分が担当の期限（まだ済んでいないもの）の件数と、近いものから 5 件 */
  deadline_mine_open?: number
  deadline_mine_items?: DeadlineItem[]
  projects_open?: number
  expense_mine?: { returned?: number; pending?: number; approved?: number }
  expense_to_settle?: number
  stock_below_reorder?: number
  my_loans?: EquipmentLoan[]
  claims_open?: number
}

/** YYYY-MM-DD の差（日数）。 */
export function daysBetweenISO(from: string, to: string): number {
  const [y1, m1, d1] = from.split('-').map(Number)
  const [y2, m2, d2] = to.split('-').map(Number)
  const a = Date.UTC(y1 ?? 1970, (m1 ?? 1) - 1, d1 ?? 1)
  const b = Date.UTC(y2 ?? 1970, (m2 ?? 1) - 1, d2 ?? 1)
  return Math.round((b - a) / 86_400_000)
}

/** 仕入から入った案件の原価の 1 行（仕入返品はマイナス）。 */
export interface CostPurchaseLine {
  purchase_id: number
  purchase_no: string
  purchased_on: string
  supplier_name: string
  item_name: string
  category: string
  category_name: string
  amount: number
  kind: string
}

/** 発注したが、まだ仕入になっていないぶん（**予定**。原価には入らない）。 */
export interface CostOrderCommit {
  order_id: number
  order_no: string
  ordered_on: string
  supplier_name: string
  item_name: string
  category: string
  remaining: number
}
