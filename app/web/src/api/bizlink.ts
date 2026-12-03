/**
 * 業務のつながり（連携）の口。
 *
 * **連携は選べます。**使わない会社では、作成・編集の画面に選択肢自体を出しません。
 * 連携しなくても、それぞれの機能は単独で使えます。
 */
import { useQuery } from '@tanstack/react-query'
import { api } from './client'

/** 連携の種類 */
export const SCHEDULE_DEADLINE = 'schedule_deadline'
export const PURCHASE_COST = 'purchase_cost'
export const STOCK_PURCHASE = 'stock_purchase'
export const ORDER_PURCHASE = 'order_purchase'
export const REPORT_QUOTE = 'report_quote'
export const CLAIM_CREDIT = 'claim_credit'
export const ATTENDANCE_COST = 'attendance_cost'

export type BizLinkSetting = {
  code: string
  name: string
  description: string
  from_module: string
  to_module: string
  enabled: boolean
  /** 作成・編集の画面で、最初からチェックを入れておくか */
  default_on: boolean
  /** 両側の機能を会社が使っているか */
  available: boolean
  /** 使えないときの理由（画面にそのまま出す） */
  unavailable_reason: string
  sort_order: number
  version: number
}

export const bizLinkApi = {
  list: () => api.get<{ items: BizLinkSetting[] | null }>('/api/integrations'),
  /**
   * いま使える連携の名前だけ（だれでも読めます）。
   *
   * 設定の一覧は管理者だけが読めるため、画面の出し分けにはこちらを使います
   * （2026-09-26：ふつうの利用者に「使わない設定です」と誤って出ていたのを直しました）。
   */
  active: () => api.get<{ items: { code: string; name: string; default_on: boolean }[] | null }>(
    '/api/integrations/active'),
  update: (code: string, body: { enabled: boolean; default_on: boolean }) =>
    api.put<{ items: BizLinkSetting[] | null }>(`/api/integrations/${code}`, body),

  /** 期限を予定にも表示する（もう一度押しても増えません） */
  addToSchedule: (deadlineId: number) =>
    api.post<{ event_id: number; created: boolean; message: string }>(
      `/api/deadlines/${deadlineId}/schedule`, {}),
  /** 予定から外す（元の業務はそのままです） */
  removeFromSchedule: (deadlineId: number) =>
    api.del<{ ok: boolean; message: string }>(`/api/deadlines/${deadlineId}/schedule`),
}

/**
 * useBizLink は、その連携を「いまこの会社で使えるか」を返す。
 *
 * 使わない会社の画面には、連携の選択肢そのものを出さないために使う。
 */
export function useBizLink(code: string): boolean {
  const { data } = useQuery({
    queryKey: ['bizlinks-active'], queryFn: () => bizLinkApi.active(), staleTime: 60_000,
  })
  return Boolean((data?.items ?? []).some((t) => t.code === code))
}

/* --------------------------------------------- 営業の記録 ⇄ 見積・受注（§4-④） */

/** 営業の記録に結んだ見積・受注 */
export type ActivityDoc = {
  id: number
  activity_id: number
  doc_type: 'quote' | 'order'
  doc_label: string
  doc_id: number
  doc_no: string
  subject: string
  doc_date: string
  status: string
  status_label: string
  total: number
  /** 画面の行き先 */
  path: string
}

/** 結ぶ相手の候補 */
export type DocCandidate = {
  doc_type: 'quote' | 'order'
  doc_label: string
  doc_id: number
  doc_no: string
  subject: string
  doc_date: string
  status_label: string
  total: number
  /** もう結んであるか */
  linked: boolean
}

/** 書類の側から見た「元になった営業の記録」 */
export type DocActivity = {
  activity_id: number
  occurred_on: string
  summary: string
  customer_id: number
  customer_name: string
  employee_name: string
  /** 営業日報から作られた記録のとき、その日報 */
  report_id: number
}

/* --------------------------------------------- クレーム → 返品・返還請求（§4-⑥） */

export type ClaimCreditNote = {
  id: number
  credit_no: string
  invoice_id: number
  invoice_no: string
  kind: string
  kind_label: string
  credited_on: string
  status: string
  status_label: string
  total: number
  /** 返品の品物の行数 */
  stock_lines: number
  /** 品物の扱いを決めた行数（在庫へ戻した・捨てた など） */
  stock_done: number
  /** まだ品物の扱いを決めていない行数 */
  stock_pending: number
}

export type ClaimInvoice = {
  id: number
  invoice_no: string
  issued_on: string
  total: number
  /** この請求書にもう出した返還の合計（税込） */
  credited: number
}

export type ClaimCreditView = {
  available: boolean
  customer_id: number
  customer_name: string
  credit_notes: ClaimCreditNote[] | null
  invoices: ClaimInvoice[] | null
  /** このクレームで返した合計（税込。取り消したものは数えない） */
  returned: number
}

export const docLinkApi = {
  /** 営業の記録に結んだ見積・受注 */
  docsOfActivity: (activityID: number) =>
    api.get<{
      items: ActivityDoc[] | null
      /** 欄を出すか（連携を止めたあとでも、結びが残っていれば出します） */
      available: boolean
      /** 連携が「使う」設定か */
      integration_on?: boolean
      /** 新しく結べるか（止めたあとは false。すでにある結びは外せます） */
      can_link?: boolean
    }>(`/api/sales-activities/${activityID}/docs`),
  /** 結ぶ相手の候補（同じ顧客の見積・受注） */
  candidates: (activityID: number) =>
    api.get<{
      items: DocCandidate[] | null
      /** その記録のお客様（「この訪問から見積を作る」で使います） */
      customer_id: number
      customer_name: string
      summary: string
    }>(`/api/sales-activities/${activityID}/doc-candidates`),
  /** 結ぶ（押し直しても増えません） */
  link: (activityID: number, body: { doc_type: string; doc_id: number }) =>
    api.post<{ created: boolean; message: string }>(`/api/sales-activities/${activityID}/docs`, body),
  /** 結びを外す（書類も記録も残ります） */
  unlink: (linkID: number) =>
    api.del<{ ok: boolean; message: string }>(`/api/sales-activity-docs/${linkID}`),

  /** 見積・受注の側から見た「元になった営業の記録」 */
  quoteActivities: (quoteID: number) =>
    api.get<{ items: DocActivity[] | null; available: boolean }>(`/api/quotes/${quoteID}/activities`),
  orderActivities: (orderID: number) =>
    api.get<{ items: DocActivity[] | null; available: boolean }>(`/api/orders/${orderID}/activities`),

  /** クレームの返品・返還請求（請求書を見る権限が無ければ available: false） */
  claimCredits: (claimID: number) =>
    api.get<ClaimCreditView>(`/api/claims/${claimID}/credits`),
}
