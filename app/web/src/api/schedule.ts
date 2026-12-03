/** 予定・会議室・掲示板の型と表示の補助。 */

export interface Person {
  id: number
  name: string
  department: string
  department_id?: number | null
  /** ログイン ID（参加者に選べる人の一覧だけ。名前・部署・ログイン ID で探すため。アカウントが無ければ無い） */
  login_id?: string
  /** 参加者に新しく加えられない人（退職・社員名簿から削除・ログインが無効）。前から入っている参加者は残る（「無効」と出す） */
  inactive?: boolean
  inactive_reason?: string
}

export interface ScheduleEvent {
  id: number
  title: string
  start_at: string
  end_at: string
  start_date: string
  start_time: string
  end_date: string
  end_time: string
  time_text: string
  all_day: boolean
  scope: 'personal' | 'department' | 'company'
  scope_label: string
  owner_employee_id: number | null
  owner_name: string
  department_id: number | null
  department_name: string
  room_id: number | null
  room_name: string
  vehicle_id: number | null
  vehicle_name: string
  location: string
  note: string
  is_private: boolean
  /** 期限通知にも登録しているか（連携。古い応答では省かれる） */
  deadline_enabled?: boolean
  masked: boolean
  attendees: Person[]
  created_by: string
  created_by_id: number
  /** 最後に変えた人（登録したままなら作った人） */
  updated_by: string
  updated_by_id: number
  /** 作った人・最後に変えた人が持ち主と違う（持ち主のほかの人が入れた・変えた。画面では「代理」） */
  created_by_proxy: boolean
  updated_by_proxy: boolean
  can_edit: boolean
  /** 取り消せるか（「作る・変える」で任された代理は、変えられても取り消せない） */
  can_delete: boolean
  /** 見ている人が、持ち主から任されて（代理として）変えられる予定 */
  via_delegation: boolean
  version: number
  /** くり返しの予定の回（1 回分だけ変えた回を含む）なら true。一覧では回ごとに 1 件（id はくり返しの予定の番号のまま） */
  recurring: boolean
  /** くり返しの予定の番号（くり返しでなければ null） */
  series_id: number | null
  /** くり返しの何日の回か（くり返しの予定そのものを返すときは空） */
  occurrence_date: string
  /** 何回目か（1 から。分からなければ 0） */
  occurrence_no: number
  repeat: RepeatRule | null
}

/** くり返しの決まり。 */
export interface RepeatRule {
  freq: 'daily' | 'weekly' | 'monthly'
  interval: number
  /** 毎週の曜日（0 = 日曜 … 6 = 土曜） */
  weekdays: number[]
  /** この日まで（その日を含む）。回数で終わるときは空 */
  until: string
  /** 回数。日付で終わるときは 0 */
  count: number
  /** 説明（例: 毎週 月・水曜日（2026/12/21 まで）） */
  text: string
  first_date: string
  last_date: string
  total: number
}

export interface Room {
  id: number
  name: string
  capacity: number
  note: string
  is_active: boolean
  sort_order: number
  version: number
}

export interface PeopleOptions {
  people: Person[]
  departments: { id: number; name: string }[]
  self_employee_id: number | null
  self_department_id: number | null
  can_manage: boolean
  can_reserve: boolean
  /** 予定を任されている人（いま効いている代理。「作る・変える」以上なら、その人の予定を入れられる） */
  delegations: ScheduleGrant[]
  /** 自分の予定をほかの人に任せられる（社員名簿とひも付いている人） */
  can_delegate: boolean
}

/** 任されている予定の代理（いま効いているもの。サーバーが毎回の要求で確かめる）。 */
export interface ScheduleGrant {
  delegation_id: number
  owner_user_id: number
  owner_employee_id: number
  owner_name: string
  /** 実際にできる段階（任された段階と、自分の予定の権限の小さい方） */
  level: 'view' | 'edit' | 'edit_delete'
  level_label: string
  include_private: boolean
  can_create: boolean
  can_delete: boolean
}

export interface BoardPost {
  id: number
  title: string
  body: string
  category: string
  category_label: string
  department_id: number | null
  department_name: string
  pinned: boolean
  status: string
  status_label: string
  published_at: string
  expires_on: string
  expired: boolean
  author_user_id: number
  author: string
  created_at: string
  updated_at: string
  read: boolean
  read_count: number
  can_edit: boolean
  version: number
}

export interface BoardReader {
  name: string
  department: string
  read_at: string
}

export const BOARD_CATEGORIES = [
  { value: 'info', label: 'お知らせ' },
  { value: 'hr', label: '人事・総務' },
  { value: 'event', label: '行事' },
  { value: 'safety', label: '安全・衛生' },
  { value: 'other', label: 'その他' },
]

/** YYYY-MM-DD に日数を足す。 */
export function addDaysISO(date: string, n: number): string {
  const [y, m, d] = date.split('-').map(Number)
  const t = new Date(y ?? 1970, (m ?? 1) - 1, (d ?? 1) + n)
  return `${t.getFullYear()}-${String(t.getMonth() + 1).padStart(2, '0')}-${String(t.getDate()).padStart(2, '0')}`
}

/** その日を含む週の月曜日。 */
export function mondayOf(date: string): string {
  const [y, m, d] = date.split('-').map(Number)
  const t = new Date(y ?? 1970, (m ?? 1) - 1, d ?? 1)
  const diff = (t.getDay() + 6) % 7
  return addDaysISO(date, -diff)
}

/** 月曜日から 7 日分の日付。 */
export function weekDates(monday: string): string[] {
  return Array.from({ length: 7 }, (_, i) => addDaysISO(monday, i))
}

/** 予定がその日にかかるか。 */
export function onDay(e: ScheduleEvent, date: string): boolean {
  return e.start_date <= date && date <= e.end_date
}

/**
 * 予定の画面に重ねて出す、承認された休暇の 1 日分（GET /api/schedule/events の leave の欄）。
 * 休暇の申請から毎回組み立てるもので、予定の画面からは変えられない。
 * 本人以外には「休暇」と午前・午後だけが届く（休暇の種類・理由・申請の番号は送られてこない）。
 */
export interface ScheduleLeave {
  /** 並びの識別子（社員・日・取り方） */
  key: string
  employee_id: number
  employee_name: string
  date: string
  unit: 'full' | 'am' | 'pm'
  /** 休暇 / 休暇（午前） / 休暇（午後） */
  label: string
  /** 見ている人本人の休暇なら true */
  own: boolean
  /** 休暇の種類（本人の休暇だけ） */
  type_name?: string
  /** 休暇の申請の番号（本人の休暇だけ。/leave/requests/{id} を開ける） */
  request_id?: number
}

/** 予定の一覧の応答（予定と、重ねて出す休暇）。 */
export interface ScheduleEventsResponse {
  items: ScheduleEvent[]
  /** 承認された休暇（休暇管理を使っていないとき・部屋や車の予約の一覧では空） */
  leave?: ScheduleLeave[]
}

/** その日の休暇（employeeId を渡せば、その人の分だけ）。 */
export function leaveOn(list: ScheduleLeave[], date: string, employeeId?: number): ScheduleLeave[] {
  return list.filter((l) => l.date === date && (employeeId === undefined || l.employee_id === employeeId))
}

/** 休暇の印の文言（例: 「佐藤 花子 休暇（午前）」。本人の休暇だけ種類を添える: 「休暇・年次有給休暇」）。 */
export function leaveText(l: ScheduleLeave, withName: boolean): string {
  const name = withName ? `${l.employee_name} ` : ''
  const type = l.own && l.type_name ? `・${l.type_name}` : ''
  return `${name}${l.label}${type}`
}
