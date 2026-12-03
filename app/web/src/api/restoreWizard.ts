/**
 * 同じ PC での復元の案内の型と、画面の小さな判断（純粋な関数。restoreWizard.test.ts で試す）。
 *
 *   GET  /api/restore-wizard          段階（idle・preparing・prepared・restored・rolled_back）と 10 の手順の状態（親機が決める）
 *   POST /api/restore-wizard/inspect  戻す時点の中身・大きさ・確かめの結果（何も変えない）
 *   POST /api/restore-wizard/prepare  確認と直前の再認証のうえで、戻す準備（登録・変更を止め、いまの状態を保存し、確かめる）
 *   POST /api/restore-wizard/cancel   準備を取り消す（いまのデータのまま、登録・変更を戻す）
 * 置く・比べる・起動を確かめる・通らなければ戻すは、親機のアプリを起動し直したとき。
 */
import { api } from './client'
import type { FormatAt, Headline } from './backup'
import type { BackupArchive, BackupAuthenticity, BackupPendingRestore, BackupRestoreResult, BackupTestRestoreSummary } from './types'

/** 戻す準備（試しの復元・いまの状態の保存・すべての塊の確かめ・展開・検査）の時間切れ（大きいデータでは長くかかる）。 */
export const PREPARE_TIMEOUT_MS = 60 * 60_000

export type WizardPhase = 'idle' | 'preparing' | 'prepared' | 'restored' | 'rolled_back'
export type WizardStepState = 'todo' | 'current' | 'done' | 'failed' | 'skipped'

/** 10 の手順の 1 つ（親機が決めた状態）。 */
export interface WizardStep {
  no: number
  key: string
  label: string
  state: WizardStepState
  detail?: string
}

/** 戻すものの、分かりやすいまとまり（表の件数の合計）。 */
export interface WizardContentGroup {
  key: string
  label: string
  rows: number
  tables: number
}

export interface RestoreWizardState {
  phase: WizardPhase
  steps: WizardStep[]
  pending: BackupPendingRestore | null
  write_stop: { archive: string; since: string; by?: string } | null
  last_restore: BackupRestoreResult | null
  restored_groups?: WizardContentGroup[]
}

/** 戻す時点の中身・大きさ・確かめの結果（手順の 2）。 */
export interface WizardContents {
  name: string
  created_at: string
  note: string
  format: string
  app_version: string
  schema_version: number
  size_bytes: number
  encrypted: boolean
  authenticity: BackupAuthenticity | ''
  authenticity_message: string
  ok: boolean
  problems: string[]
  schema_too_new: boolean
  restorable: boolean
  test_restore?: BackupTestRestoreSummary
  other_place: boolean
  database_only: boolean
  groups: WizardContentGroup[]
  attachments: number
  shared_documents: number
  mail_attachments: number
  blobs: number
  message: string
}

export interface WizardPrepareResponse {
  ok: boolean
  restart_required: boolean
  safety_backup: string
  /** 準備で済ませたこと（実際の順） */
  steps: { key: string; label: string; detail: string }[]
  phase: WizardPhase
  wizard_steps: WizardStep[]
  message: string
}

export const restoreWizardApi = {
  state: () => api.get<RestoreWizardState>('/api/restore-wizard'),
  inspect: (name: string, passphrase: string) =>
    api.post<WizardContents>('/api/restore-wizard/inspect', { name, passphrase }, { timeoutMs: PREPARE_TIMEOUT_MS }),
  prepare: (v: { name: string; passphrase: string; acceptUnverified: boolean }) =>
    api.post<WizardPrepareResponse>('/api/restore-wizard/prepare', {
      name: v.name, passphrase: v.passphrase, accept_unverified: v.acceptUnverified, confirm: true,
    }, { timeoutMs: PREPARE_TIMEOUT_MS }),
  cancel: () => api.post<{ ok: boolean; message: string }>('/api/restore-wizard/cancel', {}),
}

/** 手順の印（済み ✓・通らなかった ✕・要らなかった —・ほかは番号）。 */
export function wizardStepMark(s: Pick<WizardStep, 'no' | 'state'>): string {
  switch (s.state) {
    case 'done': return '✓'
    case 'failed': return '✕'
    case 'skipped': return '—'
    default: return String(s.no)
  }
}

/** 手順の状態の言葉（画面の読み上げ・説明に使う）。 */
export function wizardStepStateLabel(state: WizardStepState): string {
  switch (state) {
    case 'done': return '済み'
    case 'current': return 'いまの手順'
    case 'failed': return '通りませんでした'
    case 'skipped': return '要りませんでした'
    default: return 'まだ'
  }
}

/** 段階の見出し（準備している・準備ができた〈起動し直す〉・戻せた・通らず戻した・まだ）。 */
export function wizardHeadline(st: Pick<RestoreWizardState, 'phase' | 'pending' | 'last_restore'>, fmt: FormatAt): Headline {
  const lr = st.last_restore
  switch (st.phase) {
    case 'preparing':
      return { tone: 'info', title: '戻す準備をしています', lines: ['いまの状態を保存し、戻すものを確かめています。終わるまで、登録・変更は止めています。'] }
    case 'prepared':
      return {
        tone: 'warn', title: '戻す準備ができました。親機のアプリを起動し直すと戻します',
        lines: [
          `バックアップ「${st.pending?.archive ?? ''}」から戻します。`,
          '親機のアプリを起動し直してください（通知領域（タスクバーの右下）のアプリのアイコンを右クリックして「起動し直す」。親機のパソコンを再起動しても同じです）。',
          '戻し終えるまで、登録・変更は止めています（見ること・書き出すことはできます）。',
          '置いたあとで件数とファイルを比べ、ふつうに起動できることを確かめます。どこかで通らなければ、自動で戻す前の状態に戻します。',
        ],
      }
    case 'restored':
      return {
        tone: 'ok', title: 'バックアップから戻しました',
        lines: [
          `バックアップ「${lr?.archive ?? ''}」から戻し（${lr ? fmt(lr.at) : ''}）、件数とファイルを比べて、ふつうに起動できることを確かめました。`,
          'みなさん、もう一度ログインしてください（ログインのセッションは片付けました）。',
        ],
      }
    case 'rolled_back':
      return {
        tone: 'danger', title: '戻せなかったため、戻す前の状態に自動で戻しました',
        lines: [lr?.message ?? '', ...(lr?.problems ?? []), '業務はそのまま続けられます。ほかのバックアップ（外付けの媒体に保管したものなど）を選び直せます。'].filter(Boolean),
      }
    default:
      return { tone: 'info', title: '戻す時点を選んでください', lines: [] }
  }
}

/** 戻す時点に選べるか（壊れているものは選べない）。 */
export function wizardSelectable(a: Pick<BackupArchive, 'state' | 'state_message'>): { ok: boolean; reason: string } {
  if (a.state === 'broken') return { ok: false, reason: `壊れているため選べません。${a.state_message ?? ''}`.trim() }
  return { ok: true, reason: '' }
}

/** 「戻す準備を始める」の入力。 */
export interface PrepareInput {
  /** 中身と確かめの結果（まだ・選び直したなら null） */
  contents: Pick<WizardContents, 'ok' | 'authenticity' | 'schema_too_new'> | null
  /** 「いまのデータが、この時点の内容に置き換わることを確かめました」 */
  agreed: boolean
  /** 「自分たちが作って保管したバックアップに間違いないことを確かめました」 */
  acceptUnverified: boolean
  /** パスフレーズを聞いている（親機が保存したパスフレーズで開けなかった） */
  needPassphrase: boolean
  passphrase: string
}

/** 「戻す準備を始める」を押せない理由（押せるなら空）。 */
export function prepareBlocker(i: PrepareInput): string {
  if (!i.contents) return '先に「中身と確かめの結果を見る」を押してください。'
  if (i.contents.schema_too_new) return '新しい版のアプリで作ったため、このアプリでは戻せません。'
  if (!i.contents.ok) return 'このバックアップは、壊れているか足りないものがあるため、戻せません。'
  if (i.contents.authenticity === 'unverifiable' && !i.acceptUnverified) {
    return '「自分たちが作って保管したバックアップに間違いないことを確かめました」にチェックを入れてください。'
  }
  if (i.needPassphrase && i.passphrase === '') return 'パスフレーズを入れてください。'
  if (!i.agreed) return '「いまのデータが、この時点の内容に置き換わることを確かめました」にチェックを入れてください。'
  return ''
}

/** 新しく戻す時点を選ぶときの手順の並び（current の手順までを済み、そこを「いま」にする。前の結果の説明は消す）。 */
export function localSteps(steps: WizardStep[], current: number): WizardStep[] {
  return steps.map((s, i): WizardStep => ({
    no: s.no, key: s.key, label: s.label, state: i < current ? 'done' : i === current ? 'current' : 'todo',
  }))
}
