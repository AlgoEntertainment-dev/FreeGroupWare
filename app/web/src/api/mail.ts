/**
 * 社内メールの型と、親機とのやりとり、画面の決まり（試験できる小さな関数）。
 *
 * - 見られるのは、自分の受信・送信済み・ごみ箱・下書きだけ（ほかの人のメールは、監査の画面で理由を入れたときだけ）
 * - 送ったメールは変えられない（訂正は新しいメールとして送る）
 * - 画面の出し分けは利便性のため。アクセス制御は親機で行う
 */
import { api, ApiError, query } from './client'

export interface MailPerson {
  id: number
  name: string
  login_id: string
  department: string
}

export interface MailAttachment {
  id: number
  message_id: number
  name: string
  ext: string
  format: string
  content_type: string
  size_bytes: number
  sha256: string
  created_at: string
}

/** 一覧のフォルダ（画面の行き先と同じ）。 */
export type MailFolder = 'inbox' | 'unread' | 'sent' | 'drafts' | 'trash' | 'attachments'

export interface MailListItem {
  id: number
  kind: string
  subject: string
  sender_id: number
  sender_name: string
  recipient_count: number
  recipient_names: string[]
  to_all: boolean
  sent_at: string
  is_unread: boolean
  role: 'sender' | 'recipient'
  attachment_count: number
  trashed_at?: string
}

export interface MailDraftItem {
  id: number
  kind: string
  subject: string
  to_all: boolean
  recipient_count: number
  recipient_names: string[]
  attachment_count: number
  updated_at: string
}

export interface MailAttachmentItem extends MailAttachment {
  subject: string
  sender_name: string
  sent_at: string
  role: string
}

export interface MailMessage {
  id: number
  kind: string
  subject: string
  body: string
  sender: MailPerson
  recipients: MailPerson[]
  to_all: boolean
  recipient_count: number
  attachments: MailAttachment[]
  sent_at: string
  thread_id: number | null
  parent_id: number | null
  role: 'sender' | 'recipient'
  is_unread: boolean
  trashed_at?: string
}

export interface MailDraft {
  id: number
  kind: string
  subject: string
  body: string
  to_all: boolean
  recipients: MailPerson[]
  invalid_recipients: MailPerson[]
  attachments: MailAttachment[]
  parent_id: number | null
  thread_id: number | null
  created_at: string
  updated_at: string
  version: number
  /** 返信・全員に返信で、宛先から除いた人（無効・削除・権限の無い人。転送は宛先を作らないので空） */
  excluded?: MailPerson[]
  /** 宛先に入れた部署 */
  departments?: MailDraftDepartment[]
  /** 個人と部署を合わせ、重複を除いた**実人数**（「○／100 人」に使う） */
  resolved_count?: number
}

export interface MailReceipt {
  user_id: number
  name: string
  login_id: string
  department: string
  read: boolean
  first_read_at: string
}

export interface MailReceipts {
  message_id: number
  total: number
  read: number
  unread: number
  items: MailReceipt[]
}

export interface MailCounts {
  inbox_unread: number
  drafts: number
  trash: number
}

export interface MailMeta {
  limits: {
    max_recipients: number
    max_files: number
    max_total_mb: number
    max_total_bytes: number
    max_file_bytes: number
    allowed_ext: string[]
  }
  counts: MailCounts
  can: { create: boolean; send_all: boolean; manage: boolean; retention: boolean; stats: boolean; audit: boolean; purge: boolean }
  self_id: number
}

export interface MailSettings {
  max_recipients: number
  max_files: number
  max_total_mb: number
  trash_days: number
  min_retention_days: number
}

export interface MailRange {
  key: string
  default: number
  min: number
  max: number
}

export interface MailSettingsResponse {
  settings: MailSettings
  ranges: Record<keyof MailSettings, MailRange>
}

export interface MailStats {
  sent_total: number
  sent_last_30_days: number
  senders_last_30_days: number
  drafts: number
  attachment_count: number
  attachment_bytes: number
  trash_rows: number
  waiting_purge: number
}

export interface MailAuditItem {
  id: number
  kind: string
  sender_name: string
  sender_login_id: string
  recipient_count: number
  attachment_count: number
  to_all: boolean
  sent_at: string
}

export interface MailAuditMessage extends MailMessage {
  receipts: MailReceipts
}

export interface Paged<T> {
  items: T[]
  total: number
  page: number
  per_page: number
}

/** 宛先に入れられる部署（GET /api/mail/recipients?departments=1）。 */
export interface MailDepartment {
  id: number
  name: string
  parent_id: number | null
  /** その部署だけの、いま送れる人の数（自分は除く） */
  count: number
  /** 配下の部署も含めた数 */
  count_with_children: number
}

/** 下書き・送信結果・詳細に出る「宛先に入れた部署」。 */
export interface MailDraftDepartment {
  id: number
  name: string
  include_children: boolean
  /** その部署から**新しく**入る人数 */
  count: number
  /** その部署の、いま送れる人の総数 */
  sendable_count?: number
  /** 送れないので除いた人の数 */
  excluded_count?: number
  /** 部署がいまもあるか（false は、そのあと消えた部署） */
  found?: boolean
}

/** 宛先に入れる部署の指定（下書きへ送る形）。 */
export interface MailDepartmentPick {
  id: number
  include_children: boolean
}

/** POST /api/mail/recipients/count の答え（「○／100 人」に使う）。 */
export interface MailRecipientCount {
  /** 重複・自分・送れない人を除いた**実人数**（送信のときの数え方と同じ） */
  count: number
  limit: number
  /** 全員宛て送信の権限を持つ人では false（上限が効かない） */
  limit_applies: boolean
  over_limit: boolean
  individual_count: number
  departments: MailDraftDepartment[]
  invalid_recipients: MailPerson[]
  excluded: MailPerson[]
}

export interface DraftBody {
  subject: string
  body: string
  recipient_ids: number[]
  to_all: boolean
  /** 宛先に入れた部署（**宛先と同じく全置き換え**。送らないと部署は消える） */
  departments?: MailDepartmentPick[]
}

/** 親機の社内メールの API。 */
export const mailApi = {
  meta: () => api.get<MailMeta>('/api/mail/meta'),
  counts: () => api.get<MailCounts>('/api/mail/counts'),
  list: (folder: 'inbox' | 'sent' | 'trash', unread: boolean, page: number) =>
    api.get<Paged<MailListItem>>(`/api/mail/messages${query({ folder, unread: unread ? 1 : undefined, page })}`),
  drafts: (page: number) => api.get<Paged<MailDraftItem>>(`/api/mail/drafts${query({ page })}`),
  attachments: (page: number) => api.get<Paged<MailAttachmentItem>>(`/api/mail/attachments${query({ page })}`),
  message: (id: number) => api.get<MailMessage>(`/api/mail/messages/${id}`),
  receipts: (id: number) => api.get<MailReceipts>(`/api/mail/messages/${id}/receipts`),
  reply: (id: number, all: boolean) => api.post<MailDraft>(`/api/mail/messages/${id}/${all ? 'reply-all' : 'reply'}`, {}),
  /** 転送の下書きを作る（件名は「Fw: 」・本文は元のメールの引用・宛先は空。元の添付は写しが入る） */
  forward: (id: number) => api.post<MailDraft>(`/api/mail/messages/${id}/forward`, {}),
  bulk: (action: BulkAction, ids: number[]) => api.post<{ changed: number; skipped: number }>('/api/mail/messages/bulk', { action, ids }),
  searchRecipients: (q: string) => api.get<{ items: MailPerson[] }>(`/api/mail/recipients${query({ q })}`).then((r) => r.items),
  countAll: () => api.get<{ count: number }>('/api/mail/recipients?all=1').then((r) => r.count),
  /** 宛先に入れられる部署の一覧（人数つき） */
  listDepartments: () =>
    api.get<{ items: MailDepartment[] }>('/api/mail/recipients?departments=1').then((r) => r.items),
  /** その部署の人（children なら配下の部署も含める） */
  departmentPeople: (id: number, children: boolean) =>
    api.get<{ items: MailPerson[] }>(`/api/mail/recipients${query({ department: id, children: children ? 1 : undefined })}`)
      .then((r) => r.items),
  /** いまの実人数（個人＋部署を展開し、重複・自分・送れない人を除いた数）。「○／100 人」に使う */
  countRecipients: (recipientIDs: number[], departments: MailDepartmentPick[]) =>
    api.post<MailRecipientCount>('/api/mail/recipients/count', { recipient_ids: recipientIDs, departments }),
  draft: (id: number) => api.get<MailDraft>(`/api/mail/drafts/${id}`),
  createDraft: (body: DraftBody) => api.post<MailDraft>('/api/mail/drafts', body),
  updateDraft: (id: number, body: DraftBody, version: number) => api.put<MailDraft>(`/api/mail/drafts/${id}`, { ...body, version }),
  deleteDraft: (id: number) => api.del<{ ok: boolean }>(`/api/mail/drafts/${id}`),
  send: (id: number, version: number, confirmCount?: number) =>
    api.post<{ id: number; recipient_count: number; sent_at: string }>(`/api/mail/drafts/${id}/send`,
      confirmCount === undefined ? { version } : { version, confirm_count: confirmCount }),
  upload: (draftId: number, file: File) => {
    const form = new FormData()
    form.append('file', file)
    return api.upload<MailAttachment>(`/api/mail/drafts/${draftId}/attachments`, form)
  },
  removeAttachment: (draftId: number, attachmentId: number) =>
    api.del<{ ok: boolean }>(`/api/mail/drafts/${draftId}/attachments/${attachmentId}`),
  settings: () => api.get<MailSettingsResponse>('/api/mail/settings'),
  saveLimits: (v: Pick<MailSettings, 'max_recipients' | 'max_files' | 'max_total_mb'>) =>
    api.put<MailSettingsResponse>('/api/mail/settings', v),
  saveRetention: (v: Pick<MailSettings, 'trash_days' | 'min_retention_days'>) =>
    api.put<MailSettingsResponse>('/api/mail/retention', v),
  stats: () => api.get<MailStats>('/api/mail/stats'),
  auditSearch: (body: { reason: string; q: string; from: string; to: string; page: number }) =>
    api.post<{ items: MailAuditItem[]; total: number; page: number }>('/api/mail/audit/search', body),
  auditMessage: (id: number, reason: string) => api.post<MailAuditMessage>(`/api/mail/audit/messages/${id}`, { reason }),
  purge: (messageId: number, reason: string) =>
    api.post<{ message_id: number; boxes: number; attachments: number }>('/api/mail/admin/purge', { message_id: messageId, reason }),
}

/** 添付を受け取る場所（ブラウザのダウンロードに任せる。親機が「添付」として返す）。 */
export function attachmentHref(id: number): string {
  return `/api/mail/attachments/${id}`
}

/* ------------------------------------------------------------ 画面の決まり */

export type BulkAction = 'read' | 'unread' | 'trash' | 'restore' | 'purge'

export const FOLDER_LABELS: Record<MailFolder, string> = {
  inbox: '受信', unread: '未読', sent: '送信済み', drafts: '下書き', trash: 'ごみ箱', attachments: '添付の一覧',
}

export const FOLDER_PATHS: Record<MailFolder, string> = {
  inbox: '/mail', unread: '/mail/unread', sent: '/mail/sent', drafts: '/mail/drafts', trash: '/mail/trash', attachments: '/mail/attachments',
}

/** フォルダで、まとめて選んでできる操作（ボタンの文字と色）。 */
export function bulkActionsFor(folder: MailFolder): { action: BulkAction; label: string; danger?: boolean }[] {
  switch (folder) {
    case 'inbox':
    case 'unread':
      return [
        { action: 'read', label: '既読にする' },
        { action: 'unread', label: '未読に戻す' },
        { action: 'trash', label: 'ごみ箱へ移す' },
      ]
    case 'sent':
      return [{ action: 'trash', label: 'ごみ箱へ移す' }]
    case 'trash':
      return [
        { action: 'restore', label: '元に戻す' },
        { action: 'purge', label: '完全に消す', danger: true },
      ]
    default:
      return []
  }
}

/** 一覧の「宛先」の欄（全員宛ては人数だけ。3 人目からは「ほか N 人」）。 */
export function recipientSummary(item: { to_all: boolean; recipient_count: number; recipient_names: string[] }): string {
  if (item.to_all) return `全員（${item.recipient_count} 人）`
  const names = item.recipient_names.filter((n) => n !== '')
  if (names.length === 0) return item.recipient_count > 0 ? `${item.recipient_count} 人` : '（宛先なし）'
  const rest = item.recipient_count - names.length
  return rest > 0 ? `${names.join('・')} ほか ${rest} 人` : names.join('・')
}

/** 添付の送信の状態（検査中・受け付けた・受け付けませんでした）。 */
export type UploadStatus = 'scanning' | 'accepted' | 'rejected'

export function uploadStatusLabel(status: UploadStatus): string {
  switch (status) {
    case 'scanning':
      return '検査中'
    case 'accepted':
      return '受け付けた'
    case 'rejected':
      return '受け付けませんでした'
  }
}

export interface UploadItem {
  key: string
  name: string
  size: number
  status: UploadStatus
  /** 受け付けなかった理由（ファイルの名前つき） */
  message?: string
  attachmentId?: number
}

/** いま送れないときの理由（送れるなら空）。添付の検査が終わるまでは送れない。 */
export function sendBlockReason(s: {
  uploads: UploadItem[]
  invalidCount: number
  recipientCount: number
  toAll: boolean
  subject: string
}): string {
  if (s.uploads.some((u) => u.status === 'scanning')) return '添付の検査が終わるまで送れません。'
  if (s.invalidCount > 0) return '送れない宛先を外してください。'
  if (!s.toAll && s.recipientCount === 0) return '宛先を選んでください。'
  if (s.subject.trim() === '') return '件名を入れてください。'
  return ''
}

/** 全員宛ての人数が変わったときの、新しい人数（409 recipient_count_changed の項目 count）。当てはまらなければ null。 */
export function changedCount(err: unknown): number | null {
  if (!(err instanceof ApiError) || err.code !== 'recipient_count_changed') return null
  const n = Number(err.fields.count)
  return Number.isFinite(n) ? n : null
}

/** 送れない宛先の ID（422 invalid_recipients の項目 recipient_ids）。当てはまらなければ空。 */
export function invalidRecipientIds(err: unknown): number[] {
  if (!(err instanceof ApiError) || err.code !== 'invalid_recipients') return []
  return (err.fields.recipient_ids ?? '').split(',').map((v) => Number(v)).filter((n) => Number.isInteger(n) && n > 0)
}

/** 画面の行き先からフォルダを決める（知らない行き先は受信）。 */
export function folderFromPath(pathname: string): MailFolder {
  const hit = (Object.entries(FOLDER_PATHS) as [MailFolder, string][]).find(([, p]) => p === pathname.replace(/\/+$/, ''))
  return hit ? hit[0] : 'inbox'
}

/** 1 ページの件数（一覧）。 */
export const MAIL_PER_PAGE = 30

/* ------------------------------------------------------------ 監査の添付 */

function readCookie(name: string): string {
  for (const part of document.cookie.split(';')) {
    const t = part.trim()
    if (t.startsWith(`${name}=`)) return decodeURIComponent(t.slice(name.length + 1))
  }
  return ''
}

/**
 * 監査で添付を開く（理由を送るため POST。親機が開いたことを理由つきで記録する）。受け取ったものをファイルとして保存させる。
 * 断られたときは、親機の原因と対処を ApiError で返す。
 */
export async function auditDownload(attachment: MailAttachment, reason: string): Promise<void> {
  const res = await fetch(`/api/mail/audit/attachments/${attachment.id}/download`, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': readCookie('gyomu_csrf') },
    body: JSON.stringify({ reason }),
  })
  if (!res.ok) {
    let env: { error?: { code?: string; message?: string; remedy?: string; fields?: Record<string, string> } } = {}
    try {
      env = await res.json()
    } catch {
      // 本文を読めなくても、状態の番号で知らせる
    }
    throw new ApiError(res.status, env.error?.code ?? 'unknown', env.error?.message ?? '添付を開けませんでした。',
      env.error?.remedy ?? 'しばらく待ってからもう一度お試しください。', env.error?.fields ?? {})
  }
  const blob = await res.blob()
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = attachment.name
  document.body.appendChild(a)
  a.click()
  a.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 10_000)
}
