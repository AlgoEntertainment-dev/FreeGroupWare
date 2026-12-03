/**
 * 勤怠・休暇の型と表示の補助。
 *
 * 時間はサーバーから「分」で届く。日数は 1000 = 1 日（半日は 500）。
 * 計算（時間外・深夜・残りの日数など）はサーバーだけで行い、画面は表示だけをする。
 */

/* ------------------------------------------------------------------ 勤怠 */

export interface PunchView {
  kind: string
  label: string
  time: string
}

export interface StaleOpen {
  work_date: string
  clock_in: string
  text: string
}

/** 打刻の入り口（いまは画面からの打刻だけ。将来の機器のために口だけ用意している）。 */
export interface PunchInputKind {
  code: string
  name: string
  available: boolean
  note: string
}

/** GPS 打刻の説明（打刻の画面で従業員に示す）。 */
export interface GPSNotice {
  enabled: boolean
  required: boolean
  purpose: string
  collect: string
  retention: string
  who_can_see: string
  if_denied: string
  spoof_note: string
}

/** 打刻に添える位置（画面が端末から取る。取れなかったときは理由だけ送る）。 */
export interface GPSPunchInput {
  status: 'ok' | 'denied' | 'unavailable' | 'timeout' | 'unsupported' | 'skipped'
  lat?: number
  lng?: number
  accuracy?: number
  at?: string
}

export interface TodayStatus {
  employee_id: number
  employee_name: string
  work_date: string
  work_date_text: string
  state: 'before' | 'working' | 'on_break' | 'done'
  state_label: string
  clock_in: string
  clock_out: string
  break_minutes: number
  work_minutes: number
  buttons: string[]
  stale?: StaleOpen
  now: string
  punches: PunchView[]
  gps: GPSNotice
  inputs: PunchInputKind[]
  input_note: string
}

export interface TodayResponse {
  linked: boolean
  message?: string
  status?: TodayStatus
  can_punch?: boolean
  can_request?: boolean
}

export interface PunchResponse {
  status: TodayStatus
  message: string
}

export interface LeaveMark {
  request_id: number
  name: string
  unit: string
  unit_label: string
  status: string
  status_label: string
  days_milli: number
}

export interface CorrectionView {
  id: number
  kind: string
  kind_label: string
  work_date: string
  work_date_text: string
  clock_in: string
  clock_out: string
  break_minutes: number | null
  reason: string
  status: string
  status_label: string
  requested_by: string
  created_at: string
  decided_at: string
  before: string
}

export type DayType = 'workday' | 'holiday' | 'legal_holiday'

export interface DayView {
  date: string
  date_text: string
  weekday: number
  day_type: DayType
  day_type_label: string
  holiday_name: string
  has_record: boolean
  clock_in: string
  clock_out: string
  break_minutes: number
  break_source: string
  work_minutes: number
  overtime_minutes: number
  within_extra_minutes: number
  holiday_minutes: number
  night_minutes: number
  late_minutes: number
  early_minutes: number
  source: string
  leave: LeaveMark[]
  notes: string[]
  working: boolean
  incomplete: boolean
  /** 欠勤として登録した日（打刻が無いことから推測はしない） */
  absent: boolean
  /** 未確認の日（所定の出勤日で、記録も休暇も欠勤の登録も無い）。締めを止める */
  unconfirmed: boolean
  /** 未確認の日を片づけた印（欠勤・確認済み・代替記録） */
  mark?: DayMark
  /** 表示だけの丸めを当てた時刻（打刻そのものは clock_in / clock_out のまま） */
  display_in?: string
  display_out?: string
  /** 打刻の要らない勤務の型の日か */
  no_punch?: boolean
  future: boolean
  pending_correction?: CorrectionView
  /** その日の所定（勤務の型・シフト）。締めた月は締めたときの写し */
  schedule: string
  schedule_source: string
  scheduled_minutes: number
  shift: boolean
  level: string
  location?: string
  /** 入社の前・退職の後の日（所定の日数・欠勤に数えない） */
  out_of_employment: boolean
}

export interface MonthSummary {
  scheduled_days: number
  work_days: number
  holiday_work_days: number
  work_minutes: number
  overtime_minutes: number
  over60_minutes: number
  holiday_minutes: number
  night_minutes: number
  within_extra_minutes: number
  late_count: number
  early_count: number
  leave_days_milli: number
  /** 欠勤として登録した日数 */
  absent_days: number
  /** 未確認の日数（締めを止める） */
  unconfirmed_days: number
  incomplete_days: number
  /** 在籍中の所定の出勤日の所定労働時間の合計（勤務の型・シフトによる） */
  scheduled_minutes: number
  /** 清算期間・対象期間の精算で数えた時間外（overtime_minutes に含む） */
  settlement_over_minutes: number
  /** 清算期間の総労働時間に足りない分（フレックス。繰り越さない） */
  short_minutes: number
}

/** 清算期間（フレックス）・対象期間（変形労働時間制）の精算。 */
export interface Settlement {
  employee_id: number
  period: string
  /** month は清算期間を1か月ごとに区分した期間（週平均50時間）、settle は期間そのものの精算 */
  kind: 'month' | 'settle'
  kind_label: string
  system: string
  system_label: string
  period_id: number
  label: string
  from: string
  to: string
  days: number
  work_minutes: number
  frame_minutes: number
  planned_minutes: number
  leave_minutes: number
  counted_minutes: number
  over_minutes: number
  short_minutes: number
  excess_minutes: number
  partial: boolean
  notes: string[]
  basis: string
}

export type WarningLevel = 'exceeded' | 'caution' | 'unset' | 'info' | 'unsupported'

export interface AttendanceWarning {
  level: WarningLevel
  title: string
  message: string
  basis: string
}

export interface Period {
  label: string
  from: string
  to: string
}

export interface EmployeeRef {
  id: number
  employee_no: string
  name: string
  department_id: number | null
  department: string
  status: string
  hired_on: string
  retired_on: string
  employment_type?: string
  employment_type_label?: string
}

/**
 * 時間の区分（時間外・休日労働・深夜・法定内残業・遅刻・早退）を計算しているか。
 * 未対応の労働時間制では計算せず、値は 0 で届く（画面では 0 を「無し」と見せず「計算していません」と示す）。
 */
export interface CalculationStatus {
  supported: boolean
  system: string
  system_label: string
  message: string
}

/** 労働時間制の選択肢（選べるのは supported のものだけ）。 */
export interface WorkSystemOption {
  code: string
  label: string
  supported: boolean
  note: string
}

export interface MonthView {
  employee: EmployeeRef
  period: Period
  title: string
  prev: string
  next: string
  today: string
  status: 'open' | 'closed' | 'reopened'
  closed_at: string
  closed_by: string
  reopen_reason: string
  days: DayView[]
  summary: MonthSummary
  warnings: AttendanceWarning[]
  corrections: CorrectionView[]
  legal: { name: string; effective_from: string; confirmed_on: string; source_url: string }
  approval_required: boolean
  disclaimer: string
  calculation: CalculationStatus
  /** この月に使った勤務の型と出どころ（会社の標準・部署の標準・雇用区分の標準・社員個別） */
  patterns: PlanSegment[]
  /** 清算期間・対象期間の精算（フレックス・変形労働時間制） */
  settlements: Settlement[]
  /** この月の労働時間制について知らせること（未対応の扱い・行政解釈・届出） */
  system_notices: string[]
  /** 設定の変更が反映されていない日の数（締めていない月だけ） */
  pending_days: number
  close_count: number
  payroll_exported_at: string
  payroll_resend_needed: boolean
  accounting_exported_at: string
  accounting_resend_needed: boolean
  /** この月に使った勤務の型の丸めについて知らせること */
  rounding_notes: string[]
  /** 「未確認の日」の説明 */
  unconfirmed_note: string
}

export interface MonthResponse {
  month: MonthView
  is_self: boolean
  can_request: boolean
  can_edit: boolean
  can_close: boolean
}

export interface TeamRow {
  employee: EmployeeRef
  today_state: string
  today_label: string
  clock_in: string
  clock_out: string
  summary: MonthSummary
  warning_level: string
  warning_titles: string[]
  status: string
}

export interface TeamView {
  period: Period
  title: string
  prev: string
  next: string
  is_current: boolean
  rows: TeamRow[]
  disclaimer: string
  calculation: CalculationStatus
}

export interface CloseRow {
  employee: EmployeeRef
  status: string
  status_label: string
  closed_at: string
  closed_by: string
  reopen_reason: string
  problems: string[]
  closable: boolean
  reopenable: boolean
  summary: MonthSummary
  warning_level: string
  warning_titles: string[]
  /** 締めを止めない（または理由を入れれば締められる）未処理の警告 */
  warnings: CloseWarning[]
  pending_days: number
  needs_override: boolean
  /** 前に締めたことがあり、締めると締め直しになる（締め直しの権限が要る） */
  reclose: boolean
  close_count: number
  override_reason: string
  payroll_exported_at: string
  payroll_exported_by: string
  payroll_resend_needed: boolean
  accounting_exported_at: string
  accounting_exported_by: string
  accounting_resend_needed: boolean
  /** 未確認の日の数（締めを止める） */
  unconfirmed_days: number
}

/** 締めの画面の未処理の警告。overridable は「理由を入れれば締められる」もの。 */
export interface CloseWarning {
  kind: 'absent' | 'pending' | 'agreement' | 'break' | 'payroll' | string
  text: string
  overridable: boolean
}

export interface CloseOverview {
  period: Period
  title: string
  prev: string
  next: string
  period_ended: boolean
  rows: CloseRow[]
  disclaimer: string
  calculation: CalculationStatus
  /** 締めの解除・締め直しができる人か（attendance.month:reclose） */
  can_reclose: boolean
  /** 締め直しについて必ず出す説明（権限・再認証・理由・記録） */
  reclose_note: string
  /** 「未確認の日」の説明 */
  unconfirmed_note: string
}

export interface CloseResult {
  closed: string[]
  reclosed: string[]
  resend_needed: string[]
  accounting_resend_needed: string[]
  skipped: { name: string; reasons: string[] }[]
  message: string
}

/** 未確認の日を片づけた印。 */
export interface DayMark {
  kind: 'absent' | 'confirmed' | 'alternative' | string
  kind_label: string
  reason: string
  by: string
  at: string
}

export interface MarkKindOption {
  kind: string
  label: string
  hint: string
}

export interface UnconfirmedDay {
  employee: EmployeeRef
  date: string
  date_text: string
  period: string
  weekday: number
  schedule: string
  schedule_source: string
  scheduled_minutes: number
  holiday_name: string
}

export interface MarkedDay {
  employee: EmployeeRef
  date: string
  date_text: string
  period: string
  mark: DayMark
  closed: boolean
}

/** 「未確認の日」の画面（何人ものぶんをまとめて片づける）。 */
export interface UnconfirmedView {
  period: Period
  title: string
  prev: string
  next: string
  today: string
  days: UnconfirmedDay[]
  count: number
  employees: number
  kinds: MarkKindOption[]
  marked: MarkedDay[]
  note: string
  disclaimer: string
}

export interface MarkResult {
  marked: number
  cleared: number
  employees: string[]
  skipped: { name: string; reasons: string[] }[]
  message: string
}

export interface AttendanceSettings {
  work_start: string
  work_end: string
  break_minutes: number
  scheduled_minutes: number
  week_start: number
  weekly_holidays: number[]
  legal_holiday_weekday: number
  closing_day: number
  special_44h: boolean
  irregular_system: string
  auto_break: boolean
  agreement_enabled: boolean | null
  agreement_start_month: number
  agreement_month_minutes: number | null
  agreement_year_minutes: number | null
  special_clause: boolean
  special_month_minutes: number | null
  special_year_minutes: number | null
  special_months: number | null
  warn_percent: number
  /** GPS 打刻（既定は無効） */
  gps: GPSSettings
  version: number
  updated_at: string
}

/** GPS 打刻の会社の設定。 */
export interface GPSSettings {
  enabled: boolean
  /** 位置情報を許可しない人の打刻を断るか（既定は false ＝ 許可しなくても打刻できる） */
  required: boolean
  retention_days: number
  purpose: string
}

export interface LegalValue {
  key: string
  label: string
  unit: string
  basis: string
  display: string
}

export interface LegalRuleSet {
  id: number
  code: string
  name: string
  effective_from: string
  source_title: string
  source_url: string
  confirmed_on: string
  note: string
  values: LegalValue[]
}

export interface SettingsView {
  settings: AttendanceSettings
  legal: LegalRuleSet
  legal_caps: {
    agreement_month: number
    agreement_year: number
    special_month: number
    special_year: number
    special_months: number
    special_average: number
  }
  cautions: string[] | null
  has_closed_months: boolean
  disclaimer: string
  irregular_label: string
  /** 保存されている労働時間制で時間外などを計算しているか（未対応の制度なら選び直しを促す） */
  calculation: CalculationStatus
  work_systems: WorkSystemOption[]
  /** 今日の「会社の標準」の勤務の型（始業・終業・休憩・休日はここで決める） */
  company_standard: PlanSegment | null
  /** 前の版の勤怠の設定から自動で作った「会社の標準」の型の、移行の前と後 */
  migration: SettingsMigration | null
  /** 会社で使っている打刻の丸めの一覧と履歴 */
  rounding: RoundingOverview | null
}

/** 移行の前（勤怠の設定）と後（勤務の型）の 1 項目。 */
export interface MigrationRow {
  label: string
  before: string
  after: string
  same: boolean
}

/** 勤怠の設定から自動で作った「会社の標準」の勤務の型の、移行の前と後。 */
export interface SettingsMigration {
  done: boolean
  pattern_id: number
  pattern_name: string
  version_id: number
  effective_from: string
  created_at: string
  rows: MigrationRow[]
  summary: string
  current: PlanSegment | null
  changed: boolean
  versions: PatternVersion[]
  closed_months: number
  where: string
  where_label: string
  note: string
  closed_note: string
}

/** 丸めを使っている勤務の型の版 1 件（適用期間・理由・だれが）。 */
export interface RoundingRule {
  pattern_id: number
  pattern_name: string
  version_id: number
  effective_from: string
  effective_to: string
  current: boolean
  payroll_text: string
  display_text: string
  one_sided: boolean
  reason: string
  created_at: string
  created_by: string
}

/** 会社で使っている打刻の丸めの一覧と履歴。 */
export interface RoundingOverview {
  any: boolean
  rules: RoundingRule[]
  caution: string
  one_sided_caution: string
  display_note: string
  not_added: string
  where: string
  where_label: string
}

export interface CalendarEntry {
  day: string
  kind: DayType
  name: string
}

export interface HolidayList {
  year: number
  items: { day: string; name: string }[]
  years: number[] | null
  source: string
}

/* ------------------------------------------------------------------ 休暇 */

export interface LeaveType {
  id: number
  code: string
  name: string
  paid: boolean
  uses_balance: boolean
  allow_half: boolean
  sort_order: number
  is_active: boolean
}

export interface LeaveGrant {
  id: number
  employee_id: number
  employee_name: string
  type_id: number
  type_name: string
  granted_on: string
  expires_on: string
  days_milli: number
  used_milli: number
  remaining_milli: number
  basis: string
  source: string
  cancelled: boolean
  cancel_reason: string
  expired: boolean
  not_yet: boolean
  created_by: string
  created_at: string
}

export interface LeaveBalance {
  type_id: number
  type_name: string
  type_code: string
  remaining_milli: number
  pending_milli: number
  available_milli: number
  next_expiry_on: string
  next_expiry_milli: number
  grants: LeaveGrant[]
}

export interface LeaveRequest {
  id: number
  employee_id: number
  employee_name: string
  department_id: number | null
  department: string
  type_id: number
  type_name: string
  start_date: string
  end_date: string
  period_text: string
  unit: string
  unit_label: string
  days_milli: number
  reason: string
  status: string
  status_label: string
  requested_by: string
  created_at: string
  decided_at: string
  cancelled_at: string
  cancel_reason: string
  days: string[] | null
}

export interface LeaveEmployee {
  id: number
  employee_no: string
  name: string
  department_id: number | null
  department: string
  status: string
  hired_on: string
  weekly_days: number
  weekly_minutes: number
}

export interface MandatoryItem {
  employee: LeaveEmployee
  grant_id: number
  granted_on: string
  deadline: string
  grant_days_milli: number
  taken_milli: number
  required_milli: number
  short_milli: number
  days_left: number
  level: 'ok' | 'info' | 'caution' | 'exceeded'
  message: string
  basis: string
}

export interface LeaveSummary {
  employee: LeaveEmployee
  balances: LeaveBalance[]
  requests: LeaveRequest[]
  types: LeaveType[]
  mandatory: MandatoryItem[]
  is_self: boolean
  can_request: boolean
  can_manage: boolean
  approval_required: boolean
}

export interface LeavePreview {
  days: string[]
  skipped: string[]
  days_milli: number
  uses_balance: boolean
  available_milli: number
  after_milli: number
  problem: string
}

export interface LeaveProposal {
  employee: LeaveEmployee
  due_on: string
  grant_index: number
  service_text: string
  days: number
  proportional: boolean
  overdue: boolean
  basis: string
}

export interface ProposalView {
  items: LeaveProposal[]
  missing_hired_on: LeaveEmployee[]
  note: string
  type_id: number
}

export interface LeaveOverviewRow {
  employee: LeaveEmployee
  remaining_milli: number
  pending_milli: number
  next_expiry_on: string
  next_expiry_milli: number
  grant_count: number
}

/* ------------------------------------------------------------------ 表示の補助 */

export const WEEKDAYS = ['日', '月', '火', '水', '木', '金', '土'] as const

export const PUNCH_LABELS: Record<string, string> = {
  in: '出勤', out: '退勤', break_start: '休憩', break_end: '休憩終わり',
}

/** YYYY-MM-DD を「9/3(水)」の形にする。 */
export function jpDate(date: string): string {
  const [y, m, d] = date.split('-').map(Number)
  if (!y || !m || !d) return date
  const wd = WEEKDAYS[new Date(y, m - 1, d).getDay()] ?? ''
  return `${m}/${d}(${wd})`
}

/** 分を「7:30」の形にする（表の中で使う）。 */
export function hm(minutes: number): string {
  const sign = minutes < 0 ? '-' : ''
  const m = Math.abs(minutes)
  return `${sign}${Math.floor(m / 60)}:${String(m % 60).padStart(2, '0')}`
}

/** 分を「7時間30分」の形にする（文章の中で使う）。 */
export function hoursText(minutes: number): string {
  const m = Math.abs(minutes)
  const h = Math.floor(m / 60)
  const r = m % 60
  const sign = minutes < 0 ? '-' : ''
  if (h > 0 && r > 0) return `${sign}${h}時間${r}分`
  if (h > 0) return `${sign}${h}時間`
  return `${sign}${r}分`
}

/** 1000 = 1 日の値を「1.5日」の形にする。 */
export function daysText(milli: number): string {
  const sign = milli < 0 ? '-' : ''
  const v = Math.abs(milli)
  const whole = Math.floor(v / 1000)
  const frac = Math.floor((v % 1000) / 100)
  return frac === 0 ? `${sign}${whole}日` : `${sign}${whole}.${frac}日`
}

export function levelTone(level: string): 'red' | 'orange' | 'gray' | 'blue' | 'green' {
  switch (level) {
    case 'exceeded': return 'red'
    case 'caution': return 'orange'
    case 'unset': return 'gray'
    case 'unsupported': return 'gray'
    case 'ok': return 'green'
    default: return 'blue'
  }
}

export function levelLabel(level: string): string {
  switch (level) {
    case 'exceeded': return '上限を超えています'
    case 'caution': return 'ご確認ください'
    case 'unset': return '未設定'
    case 'unsupported': return '計算していません'
    case 'ok': return '問題なし'
    default: return 'お知らせ'
  }
}

/** 「翌06:00」などの表示を、時刻の入力欄（HH:MM）の値にする。 */
export function toTimeInput(text: string): string {
  const m = /(\d{1,2}):(\d{2})\s*$/.exec(text)
  if (!m || m[1] === undefined || m[2] === undefined) return ''
  return `${m[1].padStart(2, '0')}:${m[2]}`
}

/** 全角の数字を半角にして整数にする（空や数字でないときは null）。 */
export function parseMinutesInput(text: string): number | null {
  const t = text.trim().replace(/[０-９]/g, (c) => String.fromCharCode(c.charCodeAt(0) - 0xfee0))
  if (t === '' || !/^\d+$/.test(t)) return null
  return Number(t)
}

export const LEAVE_UNITS = [
  { value: 'full', label: '1日' },
  { value: 'am', label: '午前半休' },
  { value: 'pm', label: '午後半休' },
]

export function leaveStatusTone(status: string): 'green' | 'blue' | 'orange' | 'red' | 'gray' {
  switch (status) {
    case 'approved': return 'green'
    case 'pending': return 'blue'
    case 'returned': return 'orange'
    case 'rejected': return 'red'
    default: return 'gray'
  }
}

/** 休暇の管理の画面で、見る人が使える欄（サーバーの権限と同じ。app/internal/server/routes.go）。 */
export interface LeaveAdminAccess {
  /**
   * 年5日の取得（/api/leave/mandatory）・承認待ちの申請（/api/leave/requests）・残りの一覧（/api/leave/overview）・
   * 休暇の種類の一覧（GET /api/leave/types）。leave.request:read（見られる範囲の社員の分だけが返る）
   */
  view: boolean
  /**
   * 付与の予定（/api/leave/proposals）・付与する（POST /api/leave/grants）・週の所定の変更（PUT /api/leave/work-pattern）・
   * 休暇の種類の追加と変更（POST・PATCH /api/leave/types）・管理簿の書き出し（/api/leave/ledger/export）。leave.grant:manage
   */
  manage: boolean
}

/**
 * 持っていない権限の欄は読み込まず、ボタンも出さない（読み込んで「権限がありません」と出さない）。
 * 付与の権限の無い承認者（部門長）は、見る欄だけになる。
 */
export function leaveAdminAccess(can: (permission: string) => boolean): LeaveAdminAccess {
  return { view: can('leave.request:read'), manage: can('leave.grant:manage') }
}

/* ------------------------------------------------- 勤務の型 */

/** 所定の休憩の時間帯（「12:00」の形）。 */
export interface BreakSlot {
  start: string
  end: string
}

/** 打刻の丸め（単位は分。向きは up: 切り上げ / down: 切り捨て。既定は丸めない）。 */
export interface RoundRule {
  unit?: number
  dir?: string
}

/** 出勤・退勤の丸めの組。 */
export interface RoundPair {
  in: RoundRule
  out: RoundRule
}

/**
 * 打刻の丸め（既定は丸めない）。打刻そのものは決して書き換えない。
 *   - in・out …… 給与計算に使う丸め（労働時間の計算が変わる）
 *   - display …… 画面・帳票の見た目だけの丸め（計算には使わない）
 */
export interface Rounding {
  in: RoundRule
  out: RoundRule
  display: RoundPair
}

/** フレックスタイム制の設定（労基法32条の3・施行規則12条の3）。 */
export interface FlexParams {
  settlement_months: number
  start_period: string
  standard_day_minutes: number
  core_start: string
  core_end: string
  flex_start: string
  flex_end: string
  full_flex: boolean
  agreement_expires_on: string
}

/** 変形労働時間制の設定（労基法32条の2・32条の4）。 */
export interface VariableParams {
  months: number
  start_period: string
  special_from: string
  special_to: string
  agreement_expires_on: string
}

/** 勤務の型の版（中身）。版は追記だけで、過去の版は変わらない。 */
export interface PatternVersion {
  id: number
  pattern_id: number
  effective_from: string
  work_system: string
  system_params: Record<string, unknown>
  /** 労働時間制の設定の要約（通常の労働時間制は空） */
  system_summary: string
  /** 労働時間制について知らせること */
  notices: string[]
  work_start: string
  work_end: string
  /** 終業が翌日（日をまたぐ勤務） */
  overnight: boolean
  breaks: BreakSlot[]
  break_minutes: number
  auto_break: boolean
  scheduled_minutes: number
  work_weekdays: number[]
  legal_holiday_weekday: number
  use_company_calendar: boolean
  late_early_rule: string
  rounding: Rounding
  /** 打刻が要る型か（要らない型の日は「未確認」にしない） */
  punch_required: boolean
  /** 丸めを使う理由（丸めない版では空） */
  rounding_reason: string
  location: string
  note: string
  created_at: string
  created_by: string
  summary: string
  /** 労働時間を短く数える丸めなど、確かめてほしいこと */
  warnings: string[]
}

export interface WorkPattern {
  id: number
  /** company は勤怠の設定から作った「会社の標準」（止められない） */
  code: string
  name: string
  note: string
  is_active: boolean
  version: number
  updated_at: string
  versions: PatternVersion[]
  in_use: boolean
}

export type AssignLevel = 'company' | 'department' | 'employment_type' | 'employee' | 'setting'

export interface PatternAssignment {
  id: number
  level: AssignLevel
  level_label: string
  department_id: number | null
  employment_type: string
  employee_id: number | null
  target_label: string
  pattern_id: number
  pattern_name: string
  effective_from: string
  effective_to: string
  note: string
  version: number
}

export interface DepartmentOption {
  id: number
  name: string
  parent_id: number | null
  in_scope: boolean
}

export interface EmploymentTypeOption {
  code: string
  label: string
}

/** 月の中で同じ型を使った日のまとまり（勤務表の「適用している勤務の型」）。 */
export interface PlanSegment {
  from: string
  to: string
  pattern_name: string
  level: AssignLevel
  source: string
  summary: string
  version_from: string
  assign_from: string
  assign_to: string
  shift_days: number
}

export interface PatternsView {
  patterns: WorkPattern[]
  assignments: PatternAssignment[]
  departments: DepartmentOption[]
  employment_types: EmploymentTypeOption[]
  employees: EmployeeRef[]
  work_systems: WorkSystemOption[]
  today: string
  rounding_caution: string
  /** 丸めについて画面に必ず出す説明（打刻は書き換えない・一方的に不利な丸め・入れなかった決まり） */
  rounding_keep_punch: string
  rounding_one_sided: string
  rounding_not_added: string
  rounding_display_note: string
  /** 全社の範囲か（型の中身・会社と雇用区分の割り当てを変えられる） */
  company_wide: boolean
  company_standard: PlanSegment | null
  /** 確定した変形労働時間制の対象期間を変えられる人か */
  can_change_work_system: boolean
  /** フレックスタイム制で対応していない扱い（画面に必ず出す） */
  flex_unsupported: string[]
  /** 変形労働時間制の時間外の判定の出どころ（行政解釈） */
  variable_note: string
}

/* ------------------------------ 清算期間・対象期間 */

export interface SystemPeriod {
  id: number
  pattern_id: number
  pattern_name: string
  kind: string
  kind_label: string
  start_date: string
  end_date: string
  label: string
  planned_minutes: number | null
  status: 'draft' | 'fixed'
  status_label: string
  fixed_at: string
  fixed_by: string
  /** 期間が始まったあとに確定したこと */
  fixed_late: boolean
  note: string
  version: number
  started: boolean
  ended: boolean
}

export interface PeriodRange {
  from_label: string
  to_label: string
  from: string
  to: string
  label: string
  index: number
}

export interface SystemPeriodView {
  pattern_id: number
  pattern_name: string
  work_system: string
  system_label: string
  system_summary: string
  /** 対象期間の確定が要る労働時間制か（変形労働時間制） */
  needs_fix: boolean
  periods: SystemPeriod[]
  upcoming: PeriodRange[]
  notices: string[]
  today: string
  can_change: boolean
}

export interface PlanCheck {
  from: string
  to: string
  days: number
  work_days: number
  planned_minutes: number
  frame_minutes: number
  violations: string[]
  notices: string[]
}

export interface PeriodPlanRow {
  employee: EmployeeRef
  check: PlanCheck
}

export interface PeriodEvent {
  id: number
  kind: string
  kind_label: string
  seq: number
  reason: string
  late: boolean
  actor: string
  created_at: string
}

/* ------------------------------ 打刻の位置（GPS 打刻。見る権限が要る） */

export interface PunchLocation {
  punch_id: number
  work_date: string
  kind: string
  kind_label: string
  punched_at: string
  status: string
  status_label: string
  lat: number | null
  lng: number | null
  accuracy: number | null
  at: string
  purged: boolean
  map_url: string
}

export interface PunchLocationView {
  employee: EmployeeRef
  period: Period
  title: string
  prev: string
  next: string
  enabled: boolean
  retention_days: number
  rows: PunchLocation[]
  spoof_note: string
  notice: string
}

/** 型を探した道のり 1 段（社員個別 → 雇用区分 → 部署 → 会社）。 */
export interface ChainStep {
  level: AssignLevel
  label: string
  found: boolean
  applied: boolean
  pattern_name: string
  from: string
  to: string
}

/** その日の所定（計算に使った元）。時刻はその日の 0:00 からの分（日をまたぐと 1440 超）。 */
export interface DayPlan {
  date: string
  day_type: DayType
  holiday_name?: string
  work_system: string
  pattern_name: string
  level: AssignLevel
  source: string
  start: number
  end: number
  scheduled: number
  shift_id?: number
  location?: string
}

export interface Shift {
  id: number
  employee_id: number
  work_date: string
  kind: 'work' | 'off' | 'legal_off'
  kind_label: string
  pattern_id: number | null
  work_start: string
  work_end: string
  breaks: BreakSlot[]
  break_minutes: number
  planned_minutes: number | null
  location: string
  note: string
  version: number
}

export interface PatternResolveView {
  employee: EmployeeRef
  date: string
  date_text: string
  plan: DayPlan
  schedule: string
  source: string
  chain: ChainStep[]
  shift: Shift | null
  version: PatternVersion | null
}

export interface ShiftDay {
  date: string
  date_text: string
  weekday: number
  /** シフトが無ければ（勤務の型のとおりなら）の所定 */
  base: string
  base_type: DayType
  shift: Shift | null
  plan: string
  plan_type: DayType
  has_record: boolean
}

export interface ShiftPatternOption {
  id: number
  name: string
  summary: string
  work_start: string
  work_end: string
  breaks: BreakSlot[]
  break_minutes: number
}

export interface ShiftMonthView {
  employee: EmployeeRef
  period: Period
  title: string
  prev: string
  next: string
  closed: boolean
  days: ShiftDay[]
  patterns: ShiftPatternOption[]
}

/** 設定の変更が反映されていない日の、変わる前と後の値。 */
export interface PendingValues {
  day_type: DayType
  day_type_label: string
  schedule: string
  source: string
  break_minutes: number
  work_minutes: number
  overtime_minutes: number
  within_extra_minutes: number
  holiday_minutes: number
  night_minutes: number
  late_minutes: number
  early_minutes: number
}

export interface PendingDay {
  employee: EmployeeRef
  date: string
  date_text: string
  period: string
  clock_in: string
  clock_out: string
  before: PendingValues
  after: PendingValues
  changes: string[]
}

export interface PendingView {
  days: PendingDay[]
  count: number
  employees: number
  today: string
}

export interface PendingApplyResult {
  applied: number
  employees: string[]
  message: string
}

/** 締め直しの差 1 項目（unit が text なら文字の差）。 */
export interface FieldChange {
  key: string
  label: string
  unit: 'minutes' | 'days' | 'count' | 'milli' | 'text' | string
  before: number
  after: number
  before_text?: string
  after_text?: string
}

export interface DayChange {
  date: string
  date_text: string
  changes: FieldChange[]
}

export interface MonthDiff {
  summary: FieldChange[]
  days: DayChange[]
  /** 前の締めの日ごとの写しがあったか（この機能の前に締めた月は集計の差だけ） */
  days_known: boolean
}

export interface CloseEvent {
  id: number
  kind: 'close' | 'reclose' | 'reopen' | 'payroll_export' | 'accounting_export' | string
  kind_label: string
  seq: number
  reason: string
  override_reason: string
  payroll_exported_before: boolean
  resend_needed: boolean
  diff?: MonthDiff
  actor_name: string
  created_at: string
}

export interface RecloseDiffView {
  employee: EmployeeRef
  period: Period
  title: string
  status: string
  status_label: string
  close_count: number
  reopen_reason: string
  before: MonthSummary | null
  after: MonthSummary
  diff: MonthDiff | null
  payroll_exported_at: string
  payroll_exported_by: string
  payroll_resend_needed: boolean
  accounting_exported_at: string
  accounting_exported_by: string
  accounting_resend_needed: boolean
  /** いま締め直すと「給与計算へ渡し直しが必要」になるか */
  resend_needed_if_closed: boolean
  /** いま締め直すと「会計へ渡し直しが必要」になるか */
  accounting_resend_if_closed: boolean
  /** 給与計算・会計へ渡したあとの締め直しの強い注意（渡していなければ空） */
  handoff_caution: string
  /** 締め直しについての説明（権限・再認証・理由・記録） */
  reclose_note: string
  events: CloseEvent[]
}

/** 差の値を表示の形にする（分は「7:30」、日数は「1.5日」）。 */
export function changeText(c: FieldChange, value: number, text?: string): string {
  if (c.unit === 'text') return text || 'なし'
  switch (c.unit) {
    case 'minutes': return hm(value)
    case 'milli': return daysText(value)
    case 'days': return `${value}日`
    default: return `${value}回`
  }
}
