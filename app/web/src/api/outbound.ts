/**
 * 帳票の社外送信（利用者の依頼 §16）と社外通知（§17）の型と、親機とのやりとり。
 *
 * - 社内メール（api/mail.ts）とは別の仕組み。社内メールは社内専用のまま、外部メールと混ざらない
 * - 送るのは、発行した時点で固定した帳票（写し）から作った PDF だけ。1 通の宛先は 1 件
 * - 送信の前にプレビューを取り、その合言葉（confirm_token）と同じ帳票・宛先でしか送れない
 * - 画面の出し分けは利便性のため。送れるか・見られるかの判断は親機が行う
 */
import { api, query } from './client'

export type OutboundMode = 'none' | 'smtp'
export type OutboundSecurity = 'starttls' | 'tls'
export type OutboundStatus = 'queued' | 'sent' | 'failed'
export type OutboundDocType = 'quote' | 'delivery' | 'invoice' | 'credit_note'

/** 送り方の設定（合言葉そのものは返らない）。 */
export interface OutboundSettings {
  mode: OutboundMode
  host: string
  port: number
  security: OutboundSecurity
  username: string
  has_password: boolean
  from_address: string
  from_name: string
  reply_to: string
  stopped: boolean
  stopped_reason: string
  per_user_hourly: number
  per_company_hourly: number
  per_customer_daily: number
  /** 本物の送信サーバーにつないで確かめたか（設定しただけなら false） */
  verified: boolean
  last_checked_at: string
  last_error: string
  /** 差出人のドメイン（SPF・DKIM・DMARC を整える対象） */
  sender_domain: string
  can_send: boolean
  updated_at: string
}

/** 設定の保存で送る中身。password は入れたときだけ変わる。 */
export interface OutboundSettingsInput {
  mode: OutboundMode
  host: string
  port: number
  security: OutboundSecurity
  username: string
  password?: string
  clear_password?: boolean
  from_address: string
  from_name: string
  reply_to: string
  stopped: boolean
  stopped_reason: string
  per_user_hourly: number
  per_company_hourly: number
  per_customer_daily: number
}

export interface OutboundNoticeCategory {
  code: string
  label: string
  description: string
  subject: string
  /** アプリの中のお知らせがあるか（無い種類は、有効にしても届かない） */
  available: boolean
  note: string
}

export interface OutboundNoticeSettings {
  enabled: boolean
  per_user_daily: number
  login_url: string
  enabled_at: string
  enabled_by: string
  stopped_at: string
  stopped_by: string
  updated_at: string
  categories: Record<string, boolean>
}

export interface OutboundNoticeRecipient {
  id: number
  user_id: number
  name: string
  address: string
  registered_address: string
  status: 'pending' | 'confirmed' | 'stopped'
  status_label: string
  confirmed_at: string
  confirmed_by: string
  changed: boolean
  suppressed: boolean
  last_sent_at: string
}

export interface OutboundNoticeLog {
  id: number
  category: string
  label: string
  user_name: string
  address: string
  status: string
  note: string
  created_at: string
}

export interface OutboundSuppression {
  id: number
  address: string
  reason: string
  label: string
  note: string
  created_at: string
  created_by: string
  released_at: string
  released_by: string
}

export interface OutboundHistoryItem {
  id: number
  purpose: 'document' | 'notice' | 'test'
  doc_type: string
  doc_id: number
  doc_no: string
  snapshot_sha256: string
  attachment_name: string
  attachment_bytes: number
  attachment_sha256: string
  customer_id: number
  customer_name: string
  to: string
  customer_address: string
  subject: string
  body: string
  transport: string
  from_address: string
  status: OutboundStatus
  status_label: string
  error_text: string
  sent_at: string
  created_at: string
  created_by: string
  resend_of: number
}

export interface OutboundAddressChange {
  id: number
  customer_id: number
  message_id: number
  doc_type: string
  doc_id: number
  from_address: string
  to_address: string
  reason: string
  created_at: string
  created_by: string
}

export interface OutboundRecipientOption {
  kind: 'customer' | 'contact'
  name: string
  address: string
  suppressed: boolean
}

export interface OutboundDocument {
  doc_type: OutboundDocType
  doc_id: number
  doc_no: string
  date: string
  label: string
  customer_id: number
  customer_name: string
  customer_email: string
  total: number
  sent_count: number
  last_sent_at: string
}

export interface OutboundPreview {
  document: {
    file_name: string
    sha256: string
    snapshot_sha256: string
    doc_type: string
    doc_id: number
    doc_no: string
    title: string
    customer_id: number
    customer_name: string
    issuer_name: string
    issued_on: string
    total: number
    due_on: string
  }
  candidates: OutboundRecipientOption[]
  to: string
  customer_address: string
  subject: string
  body: string
  attachment_name: string
  attachment_bytes: number
  confirm_token: string
  address_changed: boolean
  suppressed: boolean
  warnings: string[]
  sent: OutboundHistoryItem[]
  can_send: boolean
  blocked: string
  remaining_user: number
  remaining_company: number
}

export interface OutboundMeta {
  settings: OutboundSettings
  notice: OutboundNoticeSettings
  doc_types: { code: OutboundDocType; label: string }[]
  notice_categories: OutboundNoticeCategory[]
  suppress_reasons: { code: string; label: string }[]
  can: { send: boolean; history: boolean; manage: boolean; notice: boolean }
  max_attachment_bytes: number
  operations_note: string
}

export interface OutboundNoticeView {
  settings: OutboundNoticeSettings
  recipients: OutboundNoticeRecipient[]
  candidates: OutboundNoticeRecipient[]
  logs: OutboundNoticeLog[]
  categories: OutboundNoticeCategory[]
  can_send: boolean
  transport: OutboundSettings
}

export interface OutboundSendInput {
  doc_type: string
  doc_id: number
  to: string
  confirm_token: string
  confirm_address: string
  subject: string
  body: string
  address_reason?: string
  request_key?: string
}

export const outboundApi = {
  meta: () => api.get<OutboundMeta>('/api/outbound/meta'),
  documents: (docType: string, page = 1) =>
    api.get<{ items: OutboundDocument[]; doc_type: string; page: number; per_page: number }>(
      `/api/outbound/documents${query({ doc_type: docType, page })}`,
    ),
  preview: (input: { doc_type: string; doc_id: number; to?: string; subject?: string; body?: string }) =>
    api.post<OutboundPreview>('/api/outbound/preview', input),
  send: (input: OutboundSendInput) => api.post<OutboundHistoryItem>('/api/outbound/send', input),
  resend: (id: number, body: { to: string; confirm_address: string; reason: string; request_key?: string }) =>
    api.post<OutboundHistoryItem>(`/api/outbound/messages/${id}/resend`, body),
  history: (params: { doc_type?: string; doc_id?: number; status?: string; address?: string; page?: number }) =>
    api.get<{ items: OutboundHistoryItem[]; page: number; per_page: number; has_more: boolean }>(
      `/api/outbound/messages${query({ ...params })}`,
    ),
  addressChanges: (customerId?: number) =>
    api.get<{ items: OutboundAddressChange[] }>(`/api/outbound/address-changes${query({ customer_id: customerId })}`),

  settings: () => api.get<OutboundSettings>('/api/outbound/settings'),
  saveSettings: (input: OutboundSettingsInput) => api.put<OutboundSettings>('/api/outbound/settings', input),
  check: () => api.post<OutboundHistoryItem>('/api/outbound/settings/check', {}),

  suppressions: (includeReleased = false) =>
    api.get<{ items: OutboundSuppression[]; reasons: { code: string; label: string }[] }>(
      `/api/outbound/suppressions${query({ include_released: includeReleased ? 1 : undefined })}`,
    ),
  suppress: (address: string, reason: string, note: string) =>
    api.post<{ items: OutboundSuppression[] }>('/api/outbound/suppressions', { address, reason, note }),
  release: (id: number) => api.del<{ items: OutboundSuppression[] }>(`/api/outbound/suppressions/${id}`),

  notices: () => api.get<OutboundNoticeView>('/api/outbound/notices'),
  saveNotices: (input: { enabled: boolean; per_user_daily: number; login_url: string; categories: Record<string, boolean> }) =>
    api.put<OutboundNoticeView>('/api/outbound/notices', input),
  stopNotices: () => api.post<OutboundNoticeView>('/api/outbound/notices/stop', {}),
  addNoticeRecipient: (userId: number) =>
    api.post<OutboundNoticeView>('/api/outbound/notices/recipients', { user_id: userId }),
  confirmNoticeRecipient: (userId: number, confirmAddress: string) =>
    api.post<OutboundNoticeView>(`/api/outbound/notices/recipients/${userId}/confirm`, {
      confirm_address: confirmAddress,
    }),
  stopNoticeRecipient: (userId: number) =>
    api.post<OutboundNoticeView>(`/api/outbound/notices/recipients/${userId}/stop`, {}),
  testNotice: (userId: number) =>
    api.post<OutboundHistoryItem>(`/api/outbound/notices/recipients/${userId}/test`, {}),
}

/** 送り方の表示名。 */
export function outboundModeLabel(mode: OutboundMode): string {
  switch (mode) {
    case 'smtp':
      return '会社のメールサーバー（SMTP）'
    default:
      return '設定なし（社外へは送りません）'
  }
}

/** 添付の大きさを読みやすくする。 */
export function outboundSizeText(bytes: number): string {
  if (bytes <= 0) return '—'
  if (bytes < 1024) return `${bytes} バイト`
  if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`
}

/** 送った版（写しの SHA-256）の短い表示（先頭 12 文字）。 */
export function outboundVersionText(sha: string): string {
  return sha ? sha.slice(0, 12) : '—'
}
