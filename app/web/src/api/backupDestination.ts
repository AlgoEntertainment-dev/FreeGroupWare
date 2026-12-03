/**
 * バックアップの保存先の型と、画面の小さな判断（純粋な関数。backupDestination.test.ts で試す）。
 *
 *   GET  /api/backups/destination        いまの保存先の状態（正常・保存中・接続されていない・容量不足・書き込み不可、最後に作れた日時・次の予定…）
 *   POST /api/backups/destination/pick   親機の画面に Windows の「フォルダーの選択」を出し、選んだ場所を確かめる（まだ変えない）
 *   POST /api/backups/destination/check  入れた場所を確かめる（「詳しい設定」。まだ変えない）
 *   PUT  /api/backups/destination        確かめをもう一度すべてしてから、保存先を変える（前の保存先のバックアップは消さない）
 * 選ぶ・確かめる・変えるは、親機の画面（localhost）・管理者・直前の再認証だけ。
 */
import { LONG_TIMEOUT_MS, api } from './client'
import type { BadgeTone, FormatAt, Headline, NoticeTone } from './backup'
import type { BackupRetentionPolicy, BackupRunRecord, BackupTestRestoreSummary, BackupVolumeInfo } from './types'

/** 保存先の状態（正常・保存中・接続されていない・容量不足・書き込み不可・そのほかの問題）。 */
export type DestinationState = 'ok' | 'running' | 'disconnected' | 'no_space' | 'not_writable' | 'problem'

export interface DestinationActivity {
  kind: string
  label: string
  since: string
}

export interface DestinationStatus {
  dir: string
  state: DestinationState
  state_label: string
  message?: string
  remedy?: string
  volume: BackupVolumeInfo
  media: string
  media_label: string
  /** 保存先のフォルダが見つかる（外付けの媒体がつながっている） */
  connected: boolean
  same_disk: boolean
  same_disk_warning?: string
  /** 空き（分からなければ -1） */
  free_bytes: number
  used_bytes: number
  generations: number
  archives: number
  next_need_bytes: number
  last_success?: BackupRunRecord | null
  last_run?: BackupRunRecord | null
  auto_enabled: boolean
  next_run_at?: string
  /** 失敗した自動のバックアップを、つながり直したら自動で作り直す待ち */
  retry_when_connected: boolean
  activity?: DestinationActivity | null
  last_test_restore?: BackupTestRestoreSummary | null
  last_test_restore_name?: string
  restorable: boolean
  latest_restorable?: string
  latest_restorable_at?: string
  checked_at: string
}

export interface DestinationView {
  status: DestinationStatus
  /** 親機の画面（localhost）から開いているか */
  this_pc: boolean
  /** この人が、この画面から保存先を選べる・変えられるか（再認証は、押したときに求める） */
  can_change: boolean
  /** 選べない・変えられない理由 */
  change_blocked: string
  picker_available: boolean
  picker_reason: string
  allowed_network_paths: string[]
  previous_dirs: { dir: string; until: string }[]
  retention?: { policy: BackupRetentionPolicy; source: string }
}

/** 確かめの段階（ok: 問題なし・warn: 使えるが気をつけること・ng: 使えない）。 */
export type CheckLevel = 'ok' | 'warn' | 'ng'

export interface DestinationCheckItem {
  key: string
  label: string
  level: CheckLevel
  message: string
}

/** 保存先に使えるかを確かめた結果（決める前に画面に出す）。 */
export interface DestinationCheck {
  requested: string
  path: string
  ok: boolean
  items: DestinationCheckItem[]
  /** ドライブの直下を選んだので、その下のフォルダにした */
  adjusted: boolean
  /** いまの保存先と同じ場所 */
  current: boolean
  volume: BackupVolumeInfo
  media: string
  media_label: string
  network_target?: string
  same_disk: boolean
  same_disk_warning?: string
  free_bytes: number
  need_first_bytes: number
  need_steady_bytes: number
  existing_generations: number
  existing_archives: number
  /** 書き込み・読み戻し・一時ファイル・名前の付け替えを試した */
  tested: boolean
  checked_at: string
}

export interface DestinationPickResponse {
  canceled: boolean
  timed_out?: boolean
  message?: string
  picked?: string
  check?: DestinationCheck
}

export interface DestinationChangeResponse {
  ok: boolean
  check: DestinationCheck
  status: DestinationStatus
  message: string
  previous_dir: string
  /** まだこの保存先にバックアップが無い（「最初のバックアップを今すぐ作る」をすすめる） */
  offer_first_backup: boolean
}

export const destinationApi = {
  view: () => api.get<DestinationView>('/api/backups/destination'),
  pick: () => api.post<DestinationPickResponse>('/api/backups/destination/pick', {}, { timeoutMs: LONG_TIMEOUT_MS }),
  check: (path: string) => api.post<{ check: DestinationCheck }>('/api/backups/destination/check', { path }, { timeoutMs: LONG_TIMEOUT_MS }),
  change: (path: string) =>
    api.put<DestinationChangeResponse>('/api/backups/destination', { path, confirm: true }, { timeoutMs: LONG_TIMEOUT_MS }),
}

/** 状態の印の色（正常は緑・保存中は青・接続されていないは橙・容量不足と書き込み不可と問題は赤）。 */
export function destinationStateTone(state: DestinationState): BadgeTone {
  switch (state) {
    case 'ok': return 'green'
    case 'running': return 'blue'
    case 'disconnected': return 'orange'
    default: return 'red'
  }
}

/** 状態の知らせの色（正常で知らせることが無ければ null）。 */
export function destinationNoticeTone(s: Pick<DestinationStatus, 'state' | 'message'>): NoticeTone | null {
  switch (s.state) {
    case 'ok': return s.message ? 'info' : null
    case 'running': return 'info'
    case 'disconnected': return 'warn'
    default: return 'danger'
  }
}

/** 確かめの段階の言葉と色。 */
export function checkLevelText(level: CheckLevel): { label: string; tone: BadgeTone } {
  switch (level) {
    case 'ok': return { label: '問題なし', tone: 'green' }
    case 'warn': return { label: '気をつけること', tone: 'orange' }
    default: return { label: '使えません', tone: 'red' }
  }
}

/** 確かめの結果の見出し（使えない理由・気をつけること・前のバックアップをそのまま使うこと）。 */
export function destinationCheckHeadline(c: Pick<DestinationCheck, 'ok' | 'items' | 'adjusted' | 'path' | 'tested' | 'existing_generations' | 'existing_archives'>): Headline {
  const line = (i: DestinationCheckItem) => `${i.label}: ${i.message}`
  if (!c.ok) {
    return { tone: 'danger', title: 'この場所は、バックアップの保存先にできません', lines: c.items.filter((i) => i.level === 'ng').map(line) }
  }
  const warn = c.items.filter((i) => i.level === 'warn')
  const lines = warn.map(line)
  if (c.adjusted) lines.unshift(`ドライブの直下には置かず、「${c.path}」を作って使います。`)
  if (c.existing_generations + c.existing_archives > 0) lines.push('この場所にある前のバックアップは、消さずにそのまま使います。')
  const title = c.tested
    ? '書き込み・読み戻し・一時ファイル・名前の付け替えを確かめました。この場所を保存先にできます'
    : 'この場所を保存先にできます'
  return { tone: warn.length > 0 ? 'warn' : 'ok', title, lines }
}

/** 「この場所に決める」を押せない理由（押せるなら空）。 */
export function decideBlocker(c: Pick<DestinationCheck, 'ok' | 'current'> | null): string {
  if (!c) return '先に「保存先を選ぶ」か、「詳しい設定」で場所を確かめてください。'
  if (!c.ok) return 'この場所は使えません。別の場所を選んでください。'
  if (c.current) return 'いまの保存先と同じ場所です。'
  return ''
}

/** 「保存先を選ぶ」の結果の案内（閉じた・時間が過ぎた）。選べたときは空。 */
export function pickOutcomeText(r: Pick<DestinationPickResponse, 'canceled' | 'timed_out' | 'message'>): string {
  if (!r.canceled) return ''
  if (r.message) return r.message
  return r.timed_out ? '時間が過ぎたため、フォルダを選ぶ窓を閉じました。もう一度押してください。' : 'フォルダを選ばずに閉じました。'
}

/** 状態の表（いまの保存先・媒体・最後に作れた日時・次の予定・使っている大きさ・空き・最後の試しの復元・戻せることを確かめた世代）。 */
export function destinationFacts(s: DestinationStatus, fmt: FormatAt, bytes: (n: number) => string): { label: string; value: string }[] {
  const last = s.last_success
  const tr = s.last_test_restore
  return [
    { label: 'いまの保存先', value: s.dir || '—' },
    { label: '媒体', value: s.media_label || '—' },
    { label: '最後に作れた日時', value: last ? `${fmt(last.at)}${last.name ? `（${last.name}）` : ''}` : 'まだありません' },
    { label: '次の予定', value: s.auto_enabled ? (s.next_run_at ? fmt(s.next_run_at) : '—') : '自動のバックアップは止めています' },
    {
      label: '使っている大きさ',
      value: s.connected
        ? `${bytes(s.used_bytes)}（世代 ${s.generations} 個${s.archives > 0 ? `・1 つのファイルの書庫 ${s.archives} 個` : ''}）`
        : 'つながっていないため分かりません',
    },
    { label: '空き', value: s.free_bytes >= 0 ? bytes(s.free_bytes) : '分かりません' },
    { label: '最後の試しの復元', value: tr ? `${fmt(tr.at)}・${tr.ok ? '戻せることを確かめました' : '問題がありました'}` : 'まだしていません' },
    {
      label: '戻せることを確かめた世代',
      value: s.latest_restorable
        ? `${s.latest_restorable}${s.latest_restorable_at ? `（${fmt(s.latest_restorable_at)}）` : ''}`
        : 'まだありません（試しの復元で確かめます）',
    },
  ]
}
