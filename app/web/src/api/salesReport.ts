/**
 * 営業日報の口。
 *
 * 顧客に紐づく明細は、**顧客の活動記録そのもの**として保存される（二重入力にしない）。
 * 画面から顧客を選んだ明細は、顧客の詳細の「対応履歴」にも同じものが出る。
 */
import { api, query } from './client'

export type SalesReportEntry = {
  id: number
  customer_id: number | null
  customer_name: string
  contact_id: number | null
  contact_name: string
  kind: string
  kind_label: string
  content: string
  result: string
  next_action: string
  next_action_on: string | null
  customer_activity_id: number | null
  sort_order: number
}

export type SalesReport = {
  id: number
  report_date: string
  employee_id: number
  employee_name: string
  department_id: number | null
  department_name: string
  status: string
  status_label: string
  summary: string
  submitted_at: string | null
  reviewed_by: number | null
  reviewer_name: string
  reviewed_at: string | null
  review_comment: string
  entries: SalesReportEntry[] | null
  version: number
  can_edit: boolean
  can_review: boolean
}

export type SalesReportHistory = {
  id: number
  action: string
  reason: string
  acted_at: string
  acted_by: number | null
  actor_name: string
  has_before: boolean
}

export type SalesReportList = {
  items: SalesReport[]
  total: number
  can_review: boolean
  can_read_all: boolean
  my_employee_id: number
}

/** 日報に取り込める活動記録（顧客の画面から入れたもの） */
export type OpenActivity = {
  id: number
  customer_id: number
  customer_name: string
  contact_id: number | null
  kind: string
  summary: string
  detail: string
}

export type EntryInput = {
  customer_id: number | null
  contact_id: number | null
  contact_name: string
  kind: string
  content: string
  result: string
  next_action: string
  next_action_on: string | null
  customer_activity_id: number | null
}

export type SalesReportInput = {
  report_date: string
  summary: string
  entries: EntryInput[]
  reason?: string
}

export const ACTIVITY_KINDS: { value: string; label: string }[] = [
  { value: 'visit', label: '訪問' },
  { value: 'call', label: '電話' },
  { value: 'email', label: 'メール' },
  { value: 'meeting', label: '打合せ' },
  { value: 'other', label: 'その他' },
]

export const REPORT_STATUSES: { value: string; label: string }[] = [
  { value: 'draft', label: '下書き' },
  { value: 'submitted', label: '提出済み' },
  { value: 'reviewed', label: '確認済み' },
  { value: 'returned', label: '差戻し' },
]

export const ACTION_LABELS: Record<string, string> = {
  submit: '提出しました',
  revise: '提出のあとに直しました',
  review: '確認しました',
  return: '差し戻しました',
  reopen: '下書きに戻しました',
}

export const salesReportApi = {
  list: (params: {
    from?: string; to?: string; employee_id?: number; customer_id?: number
    status?: string; keyword?: string; limit?: number; offset?: number
  }) => api.get<SalesReportList>(`/api/sales-reports${query(params)}`),

  get: (id: number) =>
    api.get<{ report: SalesReport; history: SalesReportHistory[] | null }>(`/api/sales-reports/${id}`),

  create: (input: SalesReportInput) =>
    api.post<{ report: SalesReport }>('/api/sales-reports', input),

  update: (id: number, input: SalesReportInput) =>
    api.put<{ report: SalesReport }>(`/api/sales-reports/${id}`, input),

  remove: (id: number) => api.del<{ ok: boolean }>(`/api/sales-reports/${id}`),

  submit: (id: number) => api.post<{ report: SalesReport }>(`/api/sales-reports/${id}/submit`),
  review: (id: number, comment: string) =>
    api.post<{ report: SalesReport }>(`/api/sales-reports/${id}/review`, { comment }),
  sendBack: (id: number, comment: string) =>
    api.post<{ report: SalesReport }>(`/api/sales-reports/${id}/return`, { comment }),

  /** その日の、まだ日報に取り込んでいない活動記録 */
  openActivities: (on: string) =>
    api.get<{ items: OpenActivity[] }>(`/api/sales-reports/activities${query({ on })}`),
}

export function emptyEntry(): EntryInput {
  return {
    customer_id: null, contact_id: null, contact_name: '', kind: 'visit',
    content: '', result: '', next_action: '', next_action_on: null,
    customer_activity_id: null,
  }
}
