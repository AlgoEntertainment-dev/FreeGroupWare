/**
 * 業務データの保存場所の型と、画面の小さな判定。
 *
 * はじめての起動（親機がまだデータベースを開いていない間）は、親機の小さな口が
 *   GET /api/storage/initial・POST /api/storage/check・POST /api/storage/initial
 * だけを受け付ける（この端末の localhost からだけ）。いつもの起動のあとは、「設定」の「保存・バックアップ設定」が
 *   GET /api/storage・POST /api/storage/check・POST・DELETE /api/storage/move
 * を使う（移すのは次の起動。確かめ・写し・件数と SHA-256 の照合・切り替え・起動の確かめ・失敗したら元に戻すは親機が行う）。
 */

/** 確かめた結果 1 つ（場所の形・置けない場所・ドライブの種類・共有フォルダ・ファイルシステム・空き容量・空のフォルダ・書き込み など）。 */
export interface StorageItem {
  key: string
  label: string
  ok: boolean
  message: string
}

/** 保存場所に使えるかを確かめた結果。 */
export interface StorageCheckResult {
  path: string
  ok: boolean
  items: StorageItem[]
  free_bytes: number
  need_bytes: number
  file_system: string
}

/** 選んだフォルダにある、前に使っていた業務データ。 */
export interface StorageExisting {
  found: boolean
  usable: boolean
  root: string
  layout?: string
  message?: string
}

/** 保存場所の候補（勧める場所と、ほかの内蔵ドライブ）。 */
export interface StorageCandidate {
  path: string
  drive: string
  file_system?: string
  free_bytes: number
  default: boolean
}

export interface StorageInitial {
  default_path: string
  candidates: StorageCandidate[]
  program_dir: string
  folders: string[]
  /** この端末の画面に、Windows の「フォルダーの選択」の窓を出せるか（出せないときの理由） */
  folder_picker?: { available: boolean; reason: string }
}

/** はじめての起動の、はじめ方。 */
export type StartMode = 'new' | 'restore'

export interface StartChoice {
  mode: StartMode
  label: string
  note: string
}

/** はじめ方の 2 つ（新しく使い始める・バックアップから復旧する）。 */
export function startChoices(): StartChoice[] {
  return [
    { mode: 'new', label: '新しく使い始める', note: '前に使っていた業務データのフォルダを選べば、引き継げます。' },
    {
      mode: 'restore', label: 'バックアップから復旧する',
      note: '元の PC が壊れたとき・新しい PC へ移すときに、保管したバックアップ（外付けの媒体など）から戻します。',
    },
  ]
}

export interface StorageCheckResponse {
  check: StorageCheckResult
  existing: StorageExisting
}

export interface StorageChooseResponse {
  ok: boolean
  root: string
  reconnected: boolean
  restarting: boolean
  message: string
}

export interface StoragePaths {
  root: string
  database: string
  attachments: string
  shared_documents: string
  backups: string
}

export interface StorageMoveRequestInfo {
  to: string
  from: string
  requested_by: string
  requested_at: string
}

export interface StorageMoveResult {
  ok: boolean
  from: string
  to: string
  message: string
  files: number
  bytes: number
  tables: number
  rows: number
  steps: string[]
  requested_by: string
  finished_at: string
}

/** 「設定」の「保存・バックアップ設定」で見る、いまの保存場所。 */
export interface StorageView {
  /** 記録で持っている（画面から移せる）。false なら、設定ファイル・環境変数で置き場を決めている */
  managed: boolean
  reason?: string
  layout?: string
  root: string
  paths: StoragePaths
  used_bytes: number
  free_bytes?: number
  backup_dir?: string
  restore_pending: boolean
  pending_move?: StorageMoveRequestInfo
  last_move?: StorageMoveResult
}

/** バイト数を GB・MB・KB で表す。 */
export function humanBytes(n: number | undefined): string {
  const v = Math.max(0, n ?? 0)
  if (v >= 1024 ** 3) return `${(v / 1024 ** 3).toFixed(1)} GB`
  if (v >= 1024 ** 2) return `${(v / 1024 ** 2).toFixed(1)} MB`
  return `${Math.floor(v / 1024)} KB`
}

/**
 * はじめての起動で「決める」を押せるか。確かめが通り、前の業務データがあるときは「引き継ぐ」を選んだときだけ
 * （前のデータのあるフォルダを新しく使い始めて混ぜない）。引き継げない前のデータがあるフォルダは選べない。
 */
export function canChooseStorage(res: StorageCheckResponse | null, useExisting: boolean): boolean {
  if (!res || !res.check.ok) return false
  if (res.existing.usable) return useExisting
  return !res.existing.found && !useExisting
}

interface WaitOptions {
  timeoutMs?: number
  intervalMs?: number
  fetchFn?: (input: string, init?: RequestInit) => Promise<Response>
  sleep?: (ms: number) => Promise<void>
  now?: () => number
}

/**
 * 保存場所を決めたあと、親機がいつもの起動を終えるまで待つ（保存場所の口が止まり、いつもの口が
 * bootstrap に storage_required を付けずに答えるまで）。起動し直している間はつながらないため、失敗は数えない。
 * ふつうの要求の仕組み（api/client.ts）を通さないのは、つながらない間に「親機とつながりません」の案内を出さないため。
 */
export async function waitForRestart(opts: WaitOptions = {}): Promise<boolean> {
  const timeoutMs = opts.timeoutMs ?? 120_000
  const intervalMs = opts.intervalMs ?? 1_000
  const fetchFn = opts.fetchFn ?? ((input: string, init?: RequestInit) => fetch(input, init))
  const sleep = opts.sleep ?? ((ms: number) => new Promise<void>((r) => { window.setTimeout(r, ms) }))
  const now = opts.now ?? (() => Date.now())
  const until = now() + timeoutMs
  while (now() < until) {
    await sleep(intervalMs)
    try {
      const res = await fetchFn('/api/bootstrap', { credentials: 'same-origin', cache: 'no-store' })
      if (res.ok) {
        const data = (await res.json()) as { storage_required?: boolean }
        if (!data.storage_required) return true
      }
    } catch {
      // 起動し直している間はつながらない
    }
  }
  return false
}
