/**
 * 会社のデータの全消去（使うのをやめるとき）。
 *
 * 9 の手順: 再認証 → 会社名の入力 → 保存先の確かめ → バックアップ → 消すものの一覧 → 確認 →
 * サービスの停止（予約）→ 削除（親機のアプリを起動し直したとき）→ 結果の確かめ（はじめての起動の画面）。
 */
import { api } from './client'

export interface EraseTarget {
  /** 業務データの場所からの名前（/ 区切り） */
  rel: string
  label: string
  dir: boolean
  bytes: number
  files: number
  /** 消せなかった理由（結果だけ） */
  reason?: string
}

export interface ErasePlan {
  root: string
  layout: string
  marker_id: string
  targets: EraseTarget[]
  total_bytes: number
  total_files: number
  kept: EraseTarget[]
  backup_dirs: string[]
  hash: string
}

export interface ErasePlanResponse {
  company_name: string
  plan: ErasePlan
  reauth_window_seconds: number
  control_dir: string
  notes: string[]
  backup_dir?: string
  backup_count?: number
  latest_backup?: { name: string; created_at: string; size_bytes: number }
}

export interface EraseJournalView {
  state: string
  root: string
  requested_by: string
  requested_at: string
  targets: EraseTarget[]
  total_bytes: number
  kept: EraseTarget[]
  backup_dirs: string[]
  last_error?: string
}

export interface EraseStatus {
  available: boolean
  scheduled: boolean
  reason?: string
  journal?: EraseJournalView
  message?: string
}

/** 全消去の結果（はじめての起動の画面に出す）。 */
export interface EraseResult {
  at: string
  root: string
  erased: EraseTarget[]
  not_erased: EraseTarget[]
  kept: EraseTarget[]
  backup_dirs: string[]
  message: string
  /** 消し終えていないもの（消せなかったもの）がある */
  incomplete?: boolean
}

/**
 * 全消去を消し終えたか（消せなかったものがあれば false。
 * そのときは「全消去は完了していない」と出し、すべて消したとは言わない）。
 */
export function eraseCompleted(result: Pick<EraseResult, 'incomplete' | 'not_erased'>): boolean {
  if (result.incomplete) return false
  return (result.not_erased ?? []).length === 0
}

export const eraseApi = {
  plan: () => api.get<ErasePlanResponse>('/api/erase/plan'),
  status: () => api.get<EraseStatus>('/api/erase'),
  start: (confirmText: string, planHash: string) =>
    api.post<{ ok: boolean; restart_required: boolean; message: string; scheduled: EraseJournalView }>(
      '/api/erase/start', { confirm_text: confirmText, plan_hash: planHash }),
  cancel: () => api.del<{ ok: boolean; message: string }>('/api/erase'),
  /** はじめての起動の画面で、結果を確かめ終えた */
  dismissResult: () => api.post<{ ok: boolean }>('/api/storage/erase-result/dismiss'),
}

/** 全消去の 9 の手順の名前。 */
export const ERASE_STEPS = [
  '再認証', '会社名の入力', '保存先の確かめ', 'バックアップ', '消すものの一覧',
  '確認', 'サービスの停止', '削除', '結果の確かめ',
] as const

/** 画面の手順の状態（「次へ」を押せるかを決める）。 */
export interface EraseWizardState {
  reauthed: boolean
  companyInput: string
  companyName: string
  backupAcknowledged: boolean
  listReviewed: boolean
  confirmIrreversible: boolean
  confirmBackups: boolean
  scheduled: boolean
}

/** 入れた会社名が、会社情報の会社名とそのまま同じか（前後の空白だけは除く。サーバーも同じ決まりで確かめる）。 */
export function companyNameMatches(input: string, company: string): boolean {
  const a = input.trim()
  return a !== '' && a === company.trim()
}

/** その手順で「次へ」を押せるか（0 から数える）。 */
export function eraseStepReady(step: number, s: EraseWizardState): boolean {
  switch (step) {
    case 0: return s.reauthed
    case 1: return companyNameMatches(s.companyInput, s.companyName)
    case 3: return s.backupAcknowledged
    case 4: return s.listReviewed
    case 5: return s.confirmIrreversible && s.confirmBackups
    case 6: return s.scheduled
    default: return true
  }
}

/** 消すものの合計の言い方。 */
export function eraseTotalText(plan: Pick<ErasePlan, 'targets' | 'total_files' | 'total_bytes'>, formatBytes: (n: number) => string): string {
  return `${plan.targets.length} 個（ファイル ${plan.total_files.toLocaleString('ja-JP')} 個・${formatBytes(plan.total_bytes)}）`
}
