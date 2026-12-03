/**
 * バックアップの画面の判断（どの文を出すか・押せるか）。
 *
 * 決まり
 *   - 試しの復元で戻せることを確かめていない（restorable が false の）バックアップに、「復元できます」系の文を出さない。
 *     確かめて記録と一致しただけなら「記録と一致（壊れていません）」とし、「戻せるかは、試しの復元で確かめてください」と添える
 *   - パスフレーズは画面の状態に長く残さない。入力欄は送ったら空にし、送る値は takeSecret で取り出して、
 *     要求の状態（mutation の変数）にも入れない
 *
 * ここの関数は、画面の部品を持たない純粋な関数にして、backup.test.ts で試す。
 */
import { ApiError } from './client'
import type { StorageCheckResponse } from './storage'
import type {
  BackupArchive, BackupAuthenticity, BackupCapacityPrediction, BackupPendingRestore, BackupProtection, BackupRestoreResult,
  BackupRetention, BackupRetentionPolicy, BackupTestRestoreSummary, BackupVolumeInfo, BackupWarning, VerifyResult,
} from './types'

/** Badge の色。 */
export type BadgeTone = 'gray' | 'blue' | 'green' | 'orange' | 'red'
/** Notice の色。 */
export type NoticeTone = 'info' | 'warn' | 'danger' | 'ok'
/** 日時の書き方（画面では components/ui の formatDateTime を渡す）。 */
export type FormatAt = (iso: string) => string

/** 一覧・結果に出す短い文。 */
export interface Label {
  label: string
  tone: BadgeTone
  /** 補う説明（壊れている理由・試しの復元の問題など） */
  detail?: string
}

/** 結果の見出し（Notice の色・見出し・箇条書き）。 */
export interface Headline {
  tone: NoticeTone
  title: string
  lines: string[]
}

/* ------------------------------------------------------------ 誤りのコード・パスフレーズの受け渡し */

/** 親機が返した誤りのコード（無ければ空）。 */
export function backupErrorCode(err: unknown): string {
  return err instanceof ApiError ? err.code : ''
}

/** パスフレーズを聞いて送り直す誤りか（backup_passphrase: 暗号化したバックアップのパスフレーズが要る・違う）。 */
export function needsPassphrase(err: unknown): boolean {
  return backupErrorCode(err) === 'backup_passphrase'
}

/** 真正性を確かめられないため止めた誤りか（backup_unverified。利用者が確かめたうえでなら送り直せる）。 */
export function needsUnverifiedConsent(err: unknown): boolean {
  return backupErrorCode(err) === 'backup_unverified'
}

/**
 * 送るパスフレーズを取り出して、入れ物を空にする（送ったら空にする）。
 * 画面は、送る直前に入力欄の値をここへ移して入力欄を空にし、要求を組み立てるときに取り出す。
 */
export function takeSecret(box: { current: string }): string {
  const v = box.current
  box.current = ''
  return v
}

/* ------------------------------------------------------------ 一覧 */

/** 一覧の「状態」（ok→記録と一致・unchecked→まだ確かめていません・broken→壊れています＋理由）。 */
export function archiveStateText(a: Pick<BackupArchive, 'state' | 'state_message'>): Label {
  switch (a.state) {
    case 'ok':
      return { label: '記録と一致', tone: 'green' }
    case 'broken':
      return { label: '壊れています', tone: 'red', detail: a.state_message || '中身を開けないか、記録と合いません。' }
    default:
      return { label: 'まだ確かめていません', tone: 'gray' }
  }
}

/** 一覧の「試しの復元」（済み（日時）／問題あり／まだ）。 */
export function testRestoreText(tr: BackupTestRestoreSummary | null | undefined, fmt: FormatAt): Label {
  if (!tr) return { label: 'まだ', tone: 'gray' }
  if (tr.ok) return { label: `済み（${fmt(tr.at)}）`, tone: 'green' }
  const detail = [tr.message, tr.at ? `（${fmt(tr.at)}）` : ''].join('')
  return { label: '問題あり', tone: 'red', detail: detail || undefined }
}

/** 真正性の文。ok が false（確かめると問題があった）なら、「中身の SHA-256 は一致」とは言わない。 */
export function authenticityText(auth: BackupAuthenticity | '' | undefined, opts: { ok?: boolean } = {}): Label {
  switch (auth) {
    case 'verified':
      return { label: '書き換えられていません（この PC の署名・記録と一致）', tone: 'green' }
    case 'passphrase':
      return { label: 'パスフレーズの暗号で守られています', tone: 'blue' }
    case 'unverifiable':
      return opts.ok === false
        ? { label: '真正性は確かめられません', tone: 'orange' }
        : { label: '真正性は確かめられません（中身の SHA-256 は一致）', tone: 'orange' }
    case 'tampered':
      return { label: '書き換えられています', tone: 'red' }
    default:
      return { label: 'まだ確かめていません', tone: 'gray' }
  }
}

/** 一覧の「種類」に添える印（復元前の退避・データベースだけ）。 */
export function archiveKindBadges(a: Pick<BackupArchive, 'pre_restore' | 'database_only'>): string[] {
  const out: string[] = []
  if (a.pre_restore) out.push('復元前の退避')
  if (a.database_only) out.push('データベースだけ')
  return out
}

/** 一覧の 1 行の操作（出すボタンと、押せない理由）。 */
export interface ArchiveActions {
  verify: boolean
  testRestore: boolean
  copy: boolean
  restore: boolean
  /** 試しの復元・写す・復元を押せない理由（押せるなら空） */
  blocked: string
}

/**
 * 一覧の 1 行で出す操作。権限: 確かめ backup.archive:read、試しの復元と写す backup.archive:create、復元 backup.archive:restore。
 * 壊れている（書き換えられている）ものは、確かめ直すことだけできる。
 */
export function archiveActions(a: Pick<BackupArchive, 'state'>, can: (permission: string) => boolean): ArchiveActions {
  return {
    verify: can('backup.archive:read'),
    testRestore: can('backup.archive:create'),
    copy: can('backup.archive:create'),
    restore: can('backup.archive:restore'),
    blocked: a.state === 'broken' ? '壊れているため使えません。「中身を確かめる」で、もう一度確かめられます。' : '',
  }
}

/* ------------------------------------------------------------ 確かめ・復元 */

/**
 * 中身を確かめた結果の見出し。
 *   - 問題があれば、使わないことをはっきり言う（書き換え・新しい版・壊れている）
 *   - restorable（記録と一致し、試しの復元で戻せることを確かめてある）のときだけ「戻せることを確かめてあります」
 *   - 一致しただけなら「記録と一致（壊れていません）」と「戻せるかは、まだ確かめていません」
 * setup は、はじめての起動の「バックアップから始める」（試しの復元はできない。始めるときに、戻したデータを確かめる）。
 */
export function verifyHeadline(
  r: Pick<VerifyResult, 'ok' | 'problems' | 'authenticity' | 'schema_too_new' | 'restorable' | 'test_restore'>,
  opts: { fmt: FormatAt; setup?: boolean },
): Headline {
  const problems = r.problems ?? []
  if (!r.ok) {
    const title = r.authenticity === 'tampered'
      ? '書き換えられています。このバックアップは使いません。'
      : r.schema_too_new
        ? '新しい版のアプリで作ったため、このアプリでは戻せません。'
        : '壊れているか、足りないものがあります。このバックアップは使いません。'
    return { tone: 'danger', title, lines: problems }
  }
  if (r.restorable) {
    return {
      tone: 'ok',
      title: '記録と一致。試しの復元で戻せることを確かめてあります',
      lines: r.test_restore ? [`試しの復元をした日時: ${opts.fmt(r.test_restore.at)}`] : [],
    }
  }
  const title = '記録と一致（壊れていません）'
  if (opts.setup) {
    return {
      tone: 'info', title,
      lines: ['戻せるかは、まだ確かめていません。始めるときに、戻したデータベースの整合性と件数を確かめてから使います。'],
    }
  }
  if (r.test_restore && !r.test_restore.ok) {
    return {
      tone: 'warn', title,
      lines: [
        `前の試しの復元で問題が見つかっています（${opts.fmt(r.test_restore.at)}）。${r.test_restore.message}`,
        '戻せるかは、もう一度、試しの復元で確かめてください。',
      ],
    }
  }
  return { tone: 'info', title, lines: ['戻せるかは、まだ確かめていません。試しの復元で確かめてください。'] }
}

/**
 * 復元のダイアログの注意（試しの復元の有無・データベースだけ）。
 * restorable のときだけ「戻せることを確かめてあります」。まだなら、先に試しの復元をすすめる。
 */
export function restoreNotes(
  a: Pick<BackupArchive, 'state' | 'restorable' | 'test_restore' | 'database_only'>,
  fmt: FormatAt,
): Headline {
  let head: Headline
  if (a.state === 'broken') {
    head = { tone: 'danger', title: '壊れているため、このバックアップは使えません。', lines: [] }
  } else if (a.restorable) {
    head = {
      tone: 'ok', title: '試しの復元で、戻せることを確かめてあります。',
      lines: a.test_restore ? [`試しの復元をした日時: ${fmt(a.test_restore.at)}`] : [],
    }
  } else if (a.test_restore && !a.test_restore.ok) {
    head = {
      tone: 'danger', title: '試しの復元で問題が見つかっています。',
      lines: [a.test_restore.message, 'ほかのバックアップを使うか、先に原因を確かめることをおすすめします。'].filter(Boolean),
    }
  } else if (!a.test_restore) {
    head = { tone: 'warn', title: 'まだ試しの復元をしていません。先に試しの復元で確かめることをおすすめします。', lines: [] }
  } else {
    head = { tone: 'warn', title: 'まだ中身を確かめていません。', lines: ['先に「中身を確かめる」で、記録と一致するかを確かめることをおすすめします。'] }
  }
  if (a.database_only) head.lines.push('データベースだけを戻します（添付ファイル・共有資料はいまのまま）。')
  return head
}

/** 準備した復元の中身（何を戻すか・退避・真正性）。 */
export function pendingRestoreLines(p: BackupPendingRestore): string[] {
  const lines: string[] = []
  if (p.database_only) {
    lines.push('データベースだけを戻します（添付ファイル・共有資料はいまのまま）。')
  } else {
    const parts = ['データベース']
    if (p.replace_attachments) parts.push(`添付ファイル（${p.attachment_count} 件）`)
    if (p.replace_shared) parts.push(`共有資料（${p.shared_document_count} 件）`)
    lines.push(`${parts.join('・')}を戻します。`)
    if (!p.replace_shared) lines.push('共有資料は、いまのものをそのまま使います（このバックアップには入っていません）。')
  }
  if (p.safety_backup) lines.push(`念のため、いまのデータを「${p.safety_backup}」として保存しました。`)
  if (p.authenticity) lines.push(`真正性: ${authenticityText(p.authenticity).label}`)
  lines.push('置いたあとで整合性と件数を確かめ、通らなければ元のデータに戻します。')
  return lines
}

/* ------------------------------------------------------------ はじめての起動の「バックアップから始める」 */

/** 一覧から選べるバックアップか（壊れているもの・データベースだけの写しは選べない）。 */
export function startSelectable(a: Pick<BackupArchive, 'state' | 'state_message' | 'database_only'>): { ok: boolean; reason: string } {
  if (a.state === 'broken') return { ok: false, reason: `壊れているため選べません。${a.state_message ?? ''}`.trim() }
  if (a.database_only) return { ok: false, reason: 'データベースだけの写しからは始められません。' }
  return { ok: true, reason: '' }
}

/** 「バックアップから始める」の入力。 */
export interface StartFromBackupInput {
  /** いまの場所を確かめた結果（確かめていない・場所を変えたなら null） */
  place: StorageCheckResponse | null
  /** 選んだバックアップ（まだなら null） */
  archive: Pick<BackupArchive, 'state' | 'state_message' | 'database_only' | 'encrypted'> | null
  /** いまの場所とバックアップで確かめた結果（まだ・どちらかを変えたなら null） */
  inspected: Pick<VerifyResult, 'ok' | 'authenticity' | 'encrypted' | 'manifest'> | null
  /** 「自分たちが作って保管したバックアップに間違いないことを確かめました」 */
  acceptUnverified: boolean
  /** 送るパスフレーズ（暗号化したものだけ要る） */
  passphrase: string
}

/** 業務データの場所の問題（無ければ空）。前のデータがあるフォルダは選べない。 */
function placeBlocker(place: StorageCheckResponse | null): string {
  if (!place) return '先に、業務データの場所を選んで「この場所を確かめる」を押してください。'
  if (!place.check.ok) return 'この場所には置けません。別の場所を選んでください。'
  if (place.existing.found) return '前の業務データがあるフォルダは選べません。新しいフォルダか、空のフォルダを選んでください。'
  return ''
}

/** 「このバックアップを確かめる」を押せないときの理由（押せるなら空）。 */
export function inspectBackupBlocker(i: Pick<StartFromBackupInput, 'place' | 'archive' | 'passphrase'>): string {
  const p = placeBlocker(i.place)
  if (p) return p
  if (!i.archive) return 'バックアップを選んでください。'
  const sel = startSelectable(i.archive)
  if (!sel.ok) return sel.reason
  if (i.archive.encrypted && i.passphrase === '') return 'パスフレーズを入れてください。'
  return ''
}

/**
 * 「このバックアップから始める」を押せないときの理由（押せるなら空）。
 * 場所の確かめが通り・前のデータが無く・バックアップを選び・確かめて問題が無く・真正性を確かめられないなら確認のチェックがあり・
 * 暗号化したものならパスフレーズがあること。
 */
export function startFromBackupBlocker(i: StartFromBackupInput): string {
  const p = placeBlocker(i.place)
  if (p) return p
  if (!i.archive) return 'バックアップを選んでください。'
  const sel = startSelectable(i.archive)
  if (!sel.ok) return sel.reason
  if (!i.inspected) return '先に「このバックアップを確かめる」を押してください。'
  if (!i.inspected.ok) return '確かめると問題があったため、このバックアップからは始められません。'
  if (i.inspected.manifest.database_only) return 'データベースだけの写しからは始められません。'
  if (i.inspected.authenticity === 'unverifiable' && !i.acceptUnverified) {
    return '「自分たちが作って保管したバックアップに間違いないことを確かめました」にチェックを入れてください。'
  }
  if ((i.archive.encrypted || i.inspected.encrypted) && i.passphrase === '') return 'パスフレーズを入れてください。'
  return ''
}

/** 「このバックアップから始める」を押せるか。 */
export function canStartFromBackup(i: StartFromBackupInput): boolean {
  return startFromBackupBlocker(i) === ''
}

/** フォルダとファイルの名前をつなぐ（Windows の区切り。フォルダの末尾に区切りがあれば足さない）。 */
export function joinBackupPath(dir: string, name: string): string {
  const d = dir.trim()
  if (d === '') return name
  return /[\\/]$/.test(d) ? `${d}${name}` : `${d}\\${name}`
}

/**
 * 親機のいまの状態で、はじめの設定が終わっているか（「バックアップから始める」で戻せたかの目安。戻せたなら元の PC の設定が入っている）。
 * 読めないときは終わっているとみなす（案内で止めない）。ふつうの要求の仕組みを通さないのは、waitForRestart（api/storage.ts）と同じ理由。
 */
export async function fetchSetupCompleted(
  fetchFn: (input: string, init?: RequestInit) => Promise<Response> = (input, init) => fetch(input, init),
): Promise<boolean> {
  try {
    const res = await fetchFn('/api/bootstrap', { credentials: 'same-origin', cache: 'no-store' })
    if (!res.ok) return true
    const data = (await res.json()) as { setup_completed?: boolean }
    return data.setup_completed !== false
  } catch {
    return true
  }
}

/* ------------------------------------------------------------ パスフレーズ・暗号化 */

/** パスフレーズの長さの上限（サーバーと同じ）。 */
export const MAX_PASSPHRASE_LENGTH = 256

/** 文字の数（サーバーと同じく 1 文字ずつ数える。絵文字などの 2 つ組も 1 文字）。 */
export function passphraseLength(p: string): number {
  return Array.from(p).length
}

/** 欄ごとの誤り（キーはサーバーの fields と同じ）。 */
export type PassphraseProblems = Partial<Record<'passphrase' | 'passphrase_confirm', string>>

/** 新しく決めるパスフレーズの入力の確かめ（最短の文字数・上限・2 回が同じ）。空は「決めない・いまのまま」として通す。 */
export function newPassphraseProblems(passphrase: string, confirm: string, min: number): PassphraseProblems {
  const out: PassphraseProblems = {}
  const n = passphraseLength(passphrase)
  if (passphrase !== '' && n < min) out.passphrase = `${min} 文字以上にしてください。`
  else if (n > MAX_PASSPHRASE_LENGTH) out.passphrase = `${MAX_PASSPHRASE_LENGTH} 文字までにしてください。`
  if (passphrase !== confirm) out.passphrase_confirm = '同じパスフレーズを 2 回入れてください。'
  return out
}

/** 「バックアップの暗号化」のフォームの確かめ（problems は欄ごとの誤り、blocker は保存を押せない理由。押せるなら空）。 */
export function protectionFormCheck(
  form: { encrypt: boolean; passphrase: string; confirm: string },
  p: Pick<BackupProtection, 'encrypt' | 'source' | 'has_passphrase' | 'passphrase_readable'>,
  min: number,
): { problems: PassphraseProblems; blocker: string } {
  const problems = newPassphraseProblems(form.passphrase, form.confirm, min)
  let blocker = problems.passphrase ?? problems.passphrase_confirm ?? ''
  if (!blocker && form.encrypt && form.passphrase === '' && !(p.has_passphrase && p.passphrase_readable)) {
    blocker = p.has_passphrase
      ? '保存したパスフレーズを、この PC では開けません。新しいパスフレーズを決めてください。'
      : '暗号化するときは、パスフレーズを決めてください。'
  }
  if (!blocker && form.encrypt === p.encrypt && p.source === 'screen' && form.passphrase === '') {
    blocker = '変えるところがありません。'
  }
  return { problems, blocker }
}

/** 「バックアップの暗号化」の状態の表（tone があるものは印で出す）。 */
export function protectionRows(p: BackupProtection, fmt: FormatAt): { label: string; value: string; tone?: BadgeTone }[] {
  let pass: { value: string; tone: BadgeTone }
  if (!p.has_passphrase) pass = { value: 'まだ決めていません', tone: p.encrypt ? 'red' : 'gray' }
  else if (!p.passphrase_readable) pass = { value: 'この PC では開けません（決め直してください）', tone: 'red' }
  else pass = { value: p.passphrase_set_at ? `決めてあります（${fmt(p.passphrase_set_at)}）` : '決めてあります', tone: 'green' }
  return [
    { label: '暗号化', value: p.encrypt ? 'する' : 'しない', tone: p.encrypt ? 'green' : 'gray' },
    { label: '決めた場所', value: p.source === 'screen' ? 'この画面' : '設定ファイル（config.yaml の backup.encrypt）' },
    { label: 'パスフレーズ', ...pass },
  ]
}

/** 「今すぐバックアップを取る」の暗号化の案内（「バックアップの暗号化」の決めに従う）。 */
export function createEncryptionText(p: Pick<BackupProtection, 'encrypt' | 'ready'> | undefined): { tone: NoticeTone; text: string } {
  if (!p) return { tone: 'info', text: '暗号化は「バックアップの暗号化」の決めに従います。' }
  if (!p.encrypt) {
    return { tone: 'info', text: '暗号化しません（「バックアップの暗号化」の決めに従います）。外付けの媒体に保管するときは、暗号化をおすすめします。' }
  }
  if (p.ready) return { tone: 'info', text: '決めたパスフレーズで暗号化します（「バックアップの暗号化」の決めに従います）。' }
  return {
    tone: 'danger',
    text: '暗号化すると決めていますが、パスフレーズが使えないため、このままでは作れません。「バックアップの暗号化」でパスフレーズを決めてください。',
  }
}

/** 「バックアップを作成する」を押せない理由（押せるなら空）。once は「このときだけ、別のパスフレーズで暗号化する」の入力。 */
export function createBackupBlocker(
  p: Pick<BackupProtection, 'encrypt' | 'ready'> | undefined,
  once: { passphrase: string; confirm: string },
  min: number,
): string {
  if (once.passphrase !== '' || once.confirm !== '') {
    if (once.passphrase === '') return 'パスフレーズを入れてください。'
    const pr = newPassphraseProblems(once.passphrase, once.confirm, min)
    return pr.passphrase ?? pr.passphrase_confirm ?? ''
  }
  if (p && p.encrypt && !p.ready) {
    return '暗号化に使うパスフレーズがありません。「バックアップの暗号化」でパスフレーズを決めるか、「このときだけ、別のパスフレーズで暗号化する」で入れてください。'
  }
  return ''
}

/* ------------------------------------------------------------ 媒体・ドライブ */

/** ドライブの種類の名前。 */
export function driveKindLabel(kind: string): string {
  switch (kind) {
    case 'fixed': return '内蔵'
    case 'removable': return '取り外せる媒体'
    case 'remote': return 'ネットワーク'
    case 'cdrom': return 'CD・DVD'
    case 'ramdisk': return 'RAM ディスク'
    default: return '種類は分かりません'
  }
}

/** 媒体の種類（外付けなら「外付け」）。 */
export function mediumKindText(kind: string, external: boolean): string {
  return external ? '外付け' : driveKindLabel(kind)
}

/** 媒体の名前（名前・シリアル）。 */
export function mediumName(u: { label: string; serial: string }): string {
  return `${u.label || '名前なし'}・シリアル ${u.serial || '不明'}`
}

/** ドライブの表し方（例: E:\（名前 BACKUP-A・シリアル 1A2B-3C4D）外付け）。 */
export function volumeText(v: Pick<BackupVolumeInfo, 'path' | 'root' | 'label' | 'serial' | 'kind' | 'external' | 'problem'>): string {
  if (v.problem && !v.root && !v.serial) return `${v.path}（ドライブの情報を読めませんでした）`
  const parts = [v.label ? `名前 ${v.label}` : '名前なし']
  if (v.serial) parts.push(`シリアル ${v.serial}`)
  return `${v.root || v.path}（${parts.join('・')}）${mediumKindText(v.kind, v.external)}`
}

/* ------------------------------------------------------------ 注意 */

/** 注意の色。 */
export function noticeToneOf(w: Pick<BackupWarning, 'tone'>): NoticeTone {
  return w.tone === 'danger' ? 'danger' : 'warn'
}

/** 「保存・バックアップ設定」の上に並べる注意（最後の復元が元に戻ったときは、くわしい知らせを別に出すので重ねない）。 */
export function pageWarnings(
  ws: BackupWarning[] | null | undefined,
  lastRestore: Pick<BackupRestoreResult, 'rolled_back'> | null | undefined,
): BackupWarning[] {
  const list = ws ?? []
  return lastRestore?.rolled_back ? list.filter((w) => w.kind !== 'restore_rolled_back') : list
}

/* ------------------------------------------------------------ 世代を残す決まり・容量の見積もり */

/** 決めてよい範囲（サーバーと同じ）。 */
export const RETENTION_LIMITS = { daily: [1, 90], weekly: [0, 104], monthly: [0, 120] } as const

/** 決まりの書き方（例: 毎日 7・毎週 4・毎月 3）。 */
export function retentionText(p: BackupRetentionPolicy): string {
  return `毎日 ${p.daily}・毎週 ${p.weekly}・毎月 ${p.monthly}`
}

/** 決まりを決めた場所。 */
export function retentionSourceText(source: BackupRetention['source'] | undefined): string {
  switch (source) {
    case 'screen': return 'この画面で決めた決まり'
    case 'config': return '設定ファイル（config.yaml の backup.retention）の決まり'
    default: return '既定の決まり'
  }
}

/** 決まりの入力（入力欄の文字のまま）。 */
export interface RetentionForm {
  daily: string
  weekly: string
  monthly: string
}

/** 入力を確かめて、決まりにする（誤りがあれば、欄ごとの理由を返し、policy は null）。 */
export function retentionFormCheck(form: RetentionForm): {
  policy: BackupRetentionPolicy | null
  problems: Partial<Record<keyof RetentionForm, string>>
} {
  const problems: Partial<Record<keyof RetentionForm, string>> = {}
  const out: Partial<BackupRetentionPolicy> = {}
  for (const key of ['daily', 'weekly', 'monthly'] as const) {
    const [min, max] = RETENTION_LIMITS[key]
    const raw = form[key].trim()
    if (!/^\d{1,4}$/.test(raw)) {
      problems[key] = '数字で入れてください。'
      continue
    }
    const n = Number(raw)
    if (n < min || n > max) {
      problems[key] = `${min}〜${max} にしてください。`
      continue
    }
    out[key] = n
  }
  if (Object.keys(problems).length > 0) return { policy: null, problems }
  return { policy: out as BackupRetentionPolicy, problems }
}

/** 2 つの決まりが同じか。 */
export function sameRetention(a: BackupRetentionPolicy | null | undefined, b: BackupRetentionPolicy | null | undefined): boolean {
  return !!a && !!b && a.daily === b.daily && a.weekly === b.weekly && a.monthly === b.monthly
}

/**
 * 「この決まりにする」を押せない理由（押せるなら空）。見積もりは、いま入れている決まりのものでなければならない
 * （見積もりを出してから数を変えたら、見積もり直すまで決められない）。
 */
export function applyRetentionBlocker(
  form: RetentionForm, current: BackupRetentionPolicy | undefined, preview: BackupCapacityPrediction | null,
): string {
  const { policy } = retentionFormCheck(form)
  if (!policy) return '入力を直してください。'
  if (current && sameRetention(policy, current)) return 'いまの決まりと同じです。'
  if (!preview || !sameRetention(preview.policy, policy)) return '先に「要る容量を見積もる」を押して、見積もりを確かめてください。'
  return ''
}

/** 残す理由の短い名前。 */
export function keptForLabels(kept: string[] | null | undefined): string[] {
  const names: Record<string, string> = {
    daily: '毎日', weekly: '毎週', monthly: '毎月', pre_restore: '復元前の退避', restorable: '戻せる最新の世代', manual: 'その日の手動',
  }
  return (kept ?? []).map((k) => names[k] ?? k)
}

/** 一覧の「大きさ」（世代は、戻すと出てくる大きさと、作ったときに保存先に増えた大きさ）。 */
export function archiveSizeText(
  a: Pick<BackupArchive, 'format' | 'size_bytes' | 'stored_bytes'>, fmtBytes: (n: number) => string,
): string {
  if (a.format === 'store' && typeof a.stored_bytes === 'number') {
    return `${fmtBytes(a.size_bytes)}（増えた分 ${fmtBytes(a.stored_bytes)}）`
  }
  return fmtBytes(a.size_bytes)
}

/** 形式の名前。 */
export function archiveFormatLabel(a: Pick<BackupArchive, 'format'>): string {
  return a.format === 'store' ? '世代' : '1 つのファイル（前の形式）'
}

/** 見積もりの見出し（保存先の空きが足りない見込みなら danger）。 */
export function capacityHeadline(p: BackupCapacityPrediction, fmtBytes: (n: number) => string): Headline {
  const lines = [
    `毎日 1 回作り続けたとき、保存先で使う大きさは、多いときでおよそ ${fmtBytes(p.steady_bytes)}（世代 ${p.steady_generations} 個。` +
      `いちばん古い世代は、およそ ${p.oldest_days} 日前のもの）です。`,
    `いまの決まり（${retentionText(p.current)}）のままなら、およそ ${fmtBytes(p.current_policy_bytes)} です。`,
    `いま保存先で使っている大きさは ${fmtBytes(p.stored_bytes)} です。`,
  ]
  if (p.would_delete.length > 0) {
    lines.push(`この決まりにすると、次の片付けで ${p.would_delete.length} 個の世代が消え、およそ ${fmtBytes(p.reclaim_bytes)} 空きます。`)
  }
  if (p.free_bytes >= 0) {
    lines.push(`保存先の空きは ${fmtBytes(p.free_bytes)} です。` + (p.fits ? '' : `見積もりまで、あと ${fmtBytes(p.need_more_bytes)} ほど足りない見込みです。`))
  }
  lines.push(`（比べるため）前の形式（毎回すべてを 1 つのファイルにする）なら、およそ ${fmtBytes(p.legacy_bytes)} 要りました。`)
  lines.push(...p.notes)
  return p.fits
    ? { tone: 'info', title: `見積もり: 多いときでおよそ ${fmtBytes(p.steady_bytes)}`, lines }
    : { tone: 'danger', title: `保存先の空きが足りない見込みです（見積もり ${fmtBytes(p.steady_bytes)}）`, lines }
}
