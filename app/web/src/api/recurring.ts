/**
 * 定期請求の口。
 *
 * **作られるのは、いつもの請求書**（下書き）。発行・承認・取消は請求書の画面で行う。
 * 勝手にメールは送らないし、口座引落しもしない。
 */
import { api, query } from './client'
import type { DocLine } from './sales'

export type RecurringLine = {
  id: number
  line_no: number
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
  unit_price: number
  tax_rate: number
  tax_category: string
  tax_category_label: string
  note: string
}

export type RecurringPreview = {
  period_key: string
  issue_on: string
  due_on: string
  lines: DocLine[] | null
  subtotal: number
  tax_total: number
  total: number
  skip_reason?: string
}

export type RecurringRun = {
  id: number
  period_key: string
  issue_on: string
  status: string
  invoice_id: number | null
  invoice_no: string
  reason: string
  created_at: string
  invoice_total: number | null
  invoice_status: string | null
}

export type Recurring = {
  id: number
  title: string
  customer_id: number
  customer_name: string
  status: string
  status_label: string
  interval_months: number
  start_on: string
  end_on: string | null
  issue_day: number
  day_policy: string
  due_month_offset: number
  due_day: number
  note: string
  next_issue_on: string | null
  version: number
  lines: RecurringLine[] | null
  preview?: RecurringPreview
  runs?: RecurringRun[]
}

/** まだ作っていない発行の予定（親機が止まっていたぶんを含む） */
export type RecurringDue = {
  recurring_id: number
  title: string
  period_key: string
  issue_on: string
}

export type RecurringLineInput = {
  item_name: string
  spec: string
  quantity_milli: number
  unit: string
  unit_price: number
  tax_category: string
  note: string
}

export type RecurringInput = {
  title: string
  customer_id: number
  interval_months: number
  start_on: string
  end_on: string
  issue_day: number
  day_policy: string
  due_month_offset: number
  due_day: number
  note: string
  lines: RecurringLineInput[]
  /** この明細を使い始める月（YYYY-MM）。空なら最初から。**発行済みの請求書は変わらない** */
  effective_from?: string
}

export const TAX_CATEGORIES: { value: string; label: string }[] = [
  { value: 'standard', label: '課税（10%）' },
  { value: 'reduced', label: '軽減（8%）' },
  { value: 'exempt', label: '非課税' },
  { value: 'free', label: '不課税' },
]

export const DAY_POLICIES: { value: string; label: string }[] = [
  { value: 'last_day', label: 'その月の末日にする' },
  { value: 'skip', label: 'その月は作らない' },
]

export const RECURRING_STATUSES: { value: string; label: string }[] = [
  { value: 'active', label: '動いています' },
  { value: 'paused', label: '一時停止' },
  { value: 'ended', label: '終了' },
]

export const recurringApi = {
  list: (params: { status?: string; customer_id?: number }) =>
    api.get<{ items: Recurring[] | null; due: RecurringDue[] | null }>(`/api/recurring-invoices${query(params)}`),
  get: (id: number) => api.get<{ recurring: Recurring }>(`/api/recurring-invoices/${id}`),
  create: (input: RecurringInput) => api.post<{ recurring: Recurring }>('/api/recurring-invoices', input),
  update: (id: number, input: RecurringInput) =>
    api.put<{ recurring: Recurring }>(`/api/recurring-invoices/${id}`, input),
  setStatus: (id: number, status: string) =>
    api.post<{ recurring: Recurring }>(`/api/recurring-invoices/${id}/status`, { status }),
  generate: (id: number, body: { period_key?: string; all?: boolean }) =>
    api.post<{
      results: { period_key: string; invoice_id: number; created: boolean }[]
      recurring: Recurring
    }>(`/api/recurring-invoices/${id}/generate`, body),
}

export function emptyRecurringLine(): RecurringLineInput {
  return { item_name: '', spec: '', quantity_milli: 1000, unit: '式', unit_price: 0, tax_category: 'standard', note: '' }
}
