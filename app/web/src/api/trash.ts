/**
 * ごみ箱・削除の確かめ・完全削除・戻せる期間。
 *
 * 削除できるか・できない理由・代わりの手続き・影響するもの（関連データ）は、サーバーが本当の削除と同じ道で確かめる
 * （画面では決まりを二重に持たない。ここは表示のための小さな道具だけ）。
 */
import { api, query } from './client'

export interface TrashAlternative {
  label: string
  description?: string
  /** 手続きをする画面 */
  path?: string
}

/** 関連データの影響（together 一緒にごみ箱へ・remain そのまま残る・blocks このため削除できない・purged 一緒に完全に消える） */
export type TrashEffect = 'together' | 'remain' | 'blocks' | 'purged'

export interface TrashRelated {
  label: string
  count: number
  examples?: string[]
  effect: TrashEffect | string
  note?: string
}

/** 削除の確かめの結果（GET /api/trash/check）。 */
export interface TrashCheck {
  kind: string
  kind_label: string
  /** trash ごみ箱・cancel 取消・無効化・keep 削除不可 */
  class: string
  class_label: string
  id: number
  /** この種類を削除する権限がある */
  allowed: boolean
  /** いま削除できる（権限・記録の状態・関連データを確かめた結果） */
  can_delete: boolean
  code?: string
  reason?: string
  remedy?: string
  alternatives: TrashAlternative[]
  related: TrashRelated[]
  retention_days: number
  restore_until?: string
  trash_item_id?: number
}

/** 削除の経路の応答（ごみ箱に入れたときは trash が付く）。 */
export interface DeleteResult {
  ok: boolean
  message: string
  trash?: { id: number; restore_until: string; retention_days: number; note: string }
}

export interface TrashItem {
  id: number
  kind: string
  kind_label: string
  record_id: number
  label: string
  origin: string
  origin_path?: string
  reason: string
  deleted_by: number | null
  deleted_by_name: string
  deleted_at: string
  restore_until: string
  /** 戻せる期限を過ぎた（次の毎日の片付けで完全に消える。消えるまでは戻せる） */
  expired: boolean
  state: 'trashed' | 'restored' | 'purging' | 'purged' | string
  restored_at?: string
  purged_at?: string
  /** 完全に消せずに残っている理由（関連データがある など） */
  blocked_reason?: string
  purge_job_id?: string
  /** 完全削除の申請に入っているときの、その申請（承認待ちなどを一覧に出す） */
  purge_request?: TrashPurgeRequest
  can_restore: boolean
}

export interface PurgeJobItem {
  trash_item_id: number
  kind: string
  kind_label: string
  label: string
  result: 'pending' | 'purged' | 'blocked' | string
  message?: string
}

export interface PurgeJob {
  id: string
  kind: string
  state: 'running' | 'done' | 'failed' | string
  running: boolean
  interrupted: boolean
  requested_by_name: string
  total: number
  purged: number
  blocked: number
  pending: number
  files_pending: number
  message: string
  created_at: string
  updated_at: string
  finished_at?: string
  items: PurgeJobItem[]
}

export interface TrashList {
  items: TrashItem[]
  total: number
  page: number
  per_page: number
  retention_days: number
  kinds: { key: string; label: string }[]
  can: { restore: boolean; purge: boolean; setting: boolean }
  jobs?: PurgeJob[]
  /** この会社で、完全削除に承認が要るか（承認の設定で切り替える） */
  purge_requires_approval?: boolean
}

/** 完全削除の申請（承認が要る会社。承認が下りるまで消しません） */
export interface TrashPurgeRequest {
  id: number
  status: 'draft' | 'pending' | 'approved' | 'purging' | 'purged' | 'returned' | 'rejected' | 'withdrawn' | 'failed' | string
  status_label: string
  job_id?: string
  requested_by: number
  reason: string
  item_count: number
  created_at: string
  approved_at?: string
  purged_at?: string
  error?: string
  items?: number[]
}

export interface PurgePreview {
  id: number
  kind: string
  kind_label: string
  label: string
  can_purge: boolean
  reason?: string
  files: number
  related: TrashRelated[]
}

export interface TrashSettings {
  retention_days: number
  min: number
  max: number
  default: number
  can_update: boolean
}

export interface TrashFilter {
  kind?: string
  /** 空: ごみ箱の中のもの・all: 戻した・完全に消したものも */
  state?: string
  q?: string
  from?: string
  to?: string
  blocked?: boolean
  expired?: boolean
  page?: number
}

export const RETENTION_MIN = 1
export const RETENTION_MAX = 365

export const trashApi = {
  check: (kind: string, id: number) => api.get<TrashCheck>(`/api/trash/check${query({ kind, id })}`),
  list: (f: TrashFilter) => api.get<TrashList>(`/api/trash${query({
    kind: f.kind, state: f.state, q: f.q?.trim(), from: f.from, to: f.to,
    blocked: f.blocked ? '1' : undefined, expired: f.expired ? '1' : undefined, page: f.page && f.page > 1 ? f.page : undefined,
  })}`),
  restore: (id: number) => api.post<{ ok: boolean; message: string; path: string }>(`/api/trash/${id}/restore`),
  purgePreview: (ids: number[]) => api.post<{ items: PurgePreview[]; company_name: string }>('/api/trash/purge-preview', { ids }),
  /**
   * 完全に削除する。
   *
   * **承認が要る会社では、その場では消えず、申請が返る**（purge_request）。
   * 承認が下りてから消えます。理由は、承認する方が読みます。
   */
  purge: (ids: number[], confirmText: string, jobId: string, reason?: string) =>
    api.post<PurgeJob & { purge_request?: TrashPurgeRequest; message?: string }>(
      '/api/trash/purge', { ids, confirm_text: confirmText, job_id: jobId, reason: reason ?? '' }),
  job: (id: string) => api.get<PurgeJob>(`/api/trash/purge/${encodeURIComponent(id)}`),
  settings: () => api.get<TrashSettings>('/api/trash/settings'),
  saveSettings: (days: number) =>
    api.put<{ ok: boolean; message: string; retention_days: number; updated_items: number }>('/api/trash/settings', { retention_days: days }),
}

/** 関連データの影響の言い方。 */
export function effectLabel(effect: string): string {
  switch (effect) {
    case 'together': return '一緒にごみ箱へ入ります'
    case 'remain': return 'そのまま残ります'
    case 'blocks': return 'このため削除できません'
    case 'purged': return '一緒に完全に消えます'
    default: return ''
  }
}

/** 削除のあとに出す文（サーバーの文と、ごみ箱に入れたこと・戻せる期間）。 */
export function deleteMessage(res: DeleteResult | undefined, fallback: string): string {
  if (!res) return fallback
  const base = res.message || fallback
  return res.trash?.note ? `${base}${res.trash.note}` : base
}

/** 完全削除の処理 ID（同じ ID では二重に走らない。途中で止まったら、同じ ID で続きから消す）。英数字とハイフンだけ。 */
export function newPurgeJobId(random: (n: number) => Uint8Array = randomBytes): string {
  return 'purge-' + Array.from(random(12), (b) => b.toString(16).padStart(2, '0')).join('')
}

function randomBytes(n: number): Uint8Array {
  const bytes = new Uint8Array(n)
  crypto.getRandomValues(bytes)
  return bytes
}

/** 戻せる期間の入力の誤り（正しければ null）。サーバーも同じ範囲で確かめる。 */
export function retentionDaysError(raw: string): string | null {
  const v = raw.trim()
  if (!/^\d+$/.test(v)) return `${RETENTION_MIN}〜${RETENTION_MAX} の数を、半角の数字で入れてください。`
  const n = Number(v)
  if (n < RETENTION_MIN || n > RETENTION_MAX) return `戻せる期間は ${RETENTION_MIN}〜${RETENTION_MAX} 日のあいだで決めてください。`
  return null
}

/** 完全削除の処理が終わったか（止まったときも「終わった」。同じ処理 ID で続きから消せる）。 */
export function jobFinished(job: Pick<PurgeJob, 'state' | 'running'>): boolean {
  return !job.running && job.state !== 'running'
}

/** 完全削除の進み具合（棒の長さと文）。 */
export function purgeProgress(job: Pick<PurgeJob, 'total' | 'purged' | 'blocked' | 'pending' | 'state' | 'running'>): { percent: number; text: string } {
  const done = job.purged + job.blocked
  const percent = job.total > 0 ? Math.min(100, Math.round((done / job.total) * 100)) : 0
  if (job.running || job.state === 'running') {
    return { percent, text: `${job.total} 件のうち ${done} 件を処理しました…` }
  }
  if (job.state === 'failed' || job.pending > 0) {
    return { percent, text: `途中で止まりました（${job.purged} 件を完全に削除・残り ${job.pending} 件）。同じ操作で、続きから消せます。` }
  }
  const kept = job.blocked > 0 ? `。${job.blocked} 件は、ほかのデータが使っているため残しました（理由は一覧に出ます）` : ''
  return { percent: 100, text: `${job.purged} 件を完全に削除しました${kept}。` }
}
