import { describe, expect, it } from 'vitest'
import { ApiError } from './client'
import type { StorageCheckResponse } from './storage'
import type { BackupArchive, BackupPendingRestore, BackupProtection, BackupWarning, VerifyResult } from './types'
import {
  archiveActions, archiveKindBadges, archiveStateText, authenticityText, canStartFromBackup, createBackupBlocker,
  createEncryptionText, fetchSetupCompleted, inspectBackupBlocker, joinBackupPath, mediumKindText, mediumName,
  needsPassphrase, needsUnverifiedConsent, newPassphraseProblems, noticeToneOf, pageWarnings, passphraseLength,
  pendingRestoreLines, protectionFormCheck, protectionRows, restoreNotes, startFromBackupBlocker, startSelectable,
  takeSecret, testRestoreText, verifyHeadline, volumeText,
} from './backup'

const fmt = (s: string) => `[${s}]`

const archive = (over: Partial<BackupArchive> = {}): BackupArchive => ({
  name: 'backup-20260915-220000.zip', created_at: '2026-09-15T13:00:00Z', size_bytes: 1024, encrypted: false,
  note: '自動', readable: true, schema_version: 40, pre_restore: false, recorded: true, state: 'unchecked',
  restorable: false, database_only: false, ...over,
})

const verifyResult = (over: Partial<VerifyResult> = {}): VerifyResult => ({
  ok: true,
  manifest: {
    created_at: '2026-09-15T13:00:00Z', app_version: '1.2.0', schema_version: 40, database_bytes: 1,
    attachment_count: 0, attachment_bytes: 0, note: '自動',
  },
  problems: [], schema_too_new: false, name: 'backup-20260915-220000.zip', sha256: 'ab', size_bytes: 1, encrypted: false,
  authenticity: 'verified', authenticity_message: '', other_place: false, restorable: false,
  message: '記録と一致（壊れていません）。', entry_bytes: 1, ...over,
})

const place = (over: { ok?: boolean; found?: boolean } = {}): StorageCheckResponse => ({
  check: { path: 'D:\\業務データ', ok: over.ok ?? true, items: [], free_bytes: 0, need_bytes: 0, file_system: 'NTFS' },
  existing: { found: over.found ?? false, usable: false, root: 'D:\\業務データ' },
})

const protection = (over: Partial<BackupProtection> = {}): BackupProtection => ({
  encrypt: false, source: 'config', has_passphrase: false, passphrase_readable: false, ready: true, ...over,
})

/** 「戻せる」と言い切る文（試しの復元で確かめたとき＝restorable のときだけ出してよい）。 */
const CLAIM = /復元できます|戻せます|戻せることを確かめて/

describe('試していないバックアップに「復元できます」系の文を出さない', () => {
  it('確かめの見出し: restorable が false なら、どの組み合わせでも言い切らない', () => {
    const cases: Partial<VerifyResult>[] = [
      { ok: true },
      { ok: true, test_restore: { at: 'x', ok: false, message: '件数が合いません' } },
      { ok: true, authenticity: 'unverifiable' },
      { ok: true, authenticity: 'passphrase', encrypted: true },
      { ok: false, problems: ['SHA-256 が記録と違います'] },
      { ok: false, authenticity: 'tampered' },
      { ok: false, schema_too_new: true },
      // 前に試しの復元が通っていても、いま記録と一致しなければ restorable ではない
      { ok: false, test_restore: { at: 'x', ok: true, message: '' } },
    ]
    for (const c of cases) {
      for (const setup of [false, true]) {
        const h = verifyHeadline(verifyResult({ ...c, restorable: false }), { fmt, setup })
        expect([h.title, ...h.lines].join('\n')).not.toMatch(CLAIM)
      }
    }
  })

  it('確かめの見出し: 一致しただけなら「記録と一致（壊れていません）」と「戻せるかは、まだ確かめていません」', () => {
    const h = verifyHeadline(verifyResult({ ok: true, restorable: false }), { fmt })
    expect(h.title).toBe('記録と一致（壊れていません）')
    expect(h.lines.join('')).toContain('戻せるかは、まだ確かめていません')
    expect(h.lines.join('')).toContain('試しの復元で確かめてください')
    expect(h.tone).not.toBe('ok')
  })

  it('確かめの見出し: restorable のときだけ「記録と一致。試しの復元で戻せることを確かめてあります」', () => {
    const h = verifyHeadline(
      verifyResult({ ok: true, restorable: true, test_restore: { at: '2026-09-15T13:10:00Z', ok: true, message: '' } }),
      { fmt },
    )
    expect(h.title).toBe('記録と一致。試しの復元で戻せることを確かめてあります')
    expect(h.tone).toBe('ok')
    expect(h.lines).toEqual(['試しの復元をした日時: [2026-09-15T13:10:00Z]'])
  })

  it('確かめの見出し: 前の試しの復元で問題があれば、そのことと、もう一度試すことを出す', () => {
    const h = verifyHeadline(verifyResult({ test_restore: { at: 't', ok: false, message: '件数が合いません。' } }), { fmt })
    expect(h.tone).toBe('warn')
    expect(h.lines[0]).toContain('件数が合いません。')
    expect(h.lines[1]).toContain('もう一度、試しの復元で確かめてください')
  })

  it('確かめの見出し: 問題があれば使わないことを言い、問題の一覧を出す', () => {
    expect(verifyHeadline(verifyResult({ ok: false, authenticity: 'tampered' }), { fmt }).title).toContain('書き換えられています')
    expect(verifyHeadline(verifyResult({ ok: false, schema_too_new: true }), { fmt }).title).toContain('新しい版のアプリ')
    const h = verifyHeadline(verifyResult({ ok: false, problems: ['a', 'b'] }), { fmt })
    expect(h.tone).toBe('danger')
    expect(h.title).toContain('このバックアップは使いません')
    expect(h.lines).toEqual(['a', 'b'])
    // problems が null で返っても落ちない
    expect(verifyHeadline(verifyResult({ ok: false, problems: null }), { fmt }).lines).toEqual([])
  })

  it('復元のダイアログ: restorable でなければ、先に試しの復元をすすめ、言い切らない', () => {
    const never = restoreNotes(archive({ state: 'ok' }), fmt)
    expect(never.title).toBe('まだ試しの復元をしていません。先に試しの復元で確かめることをおすすめします。')
    expect(never.tone).toBe('warn')
    const failed = restoreNotes(archive({ state: 'ok', test_restore: { at: 't', ok: false, message: '整合性の確かめに通りません。' } }), fmt)
    expect(failed.tone).toBe('danger')
    expect(failed.lines[0]).toBe('整合性の確かめに通りません。')
    const unchecked = restoreNotes(archive({ state: 'unchecked', test_restore: { at: 't', ok: true, message: '' } }), fmt)
    for (const h of [never, failed, unchecked, restoreNotes(archive({ state: 'broken' }), fmt)]) {
      expect([h.title, ...h.lines].join('\n')).not.toMatch(CLAIM)
    }
  })

  it('復元のダイアログ: restorable なら確かめた日時を添え、データベースだけならそのことを添える', () => {
    const h = restoreNotes(archive({ state: 'ok', restorable: true, database_only: true, test_restore: { at: 't1', ok: true, message: '' } }), fmt)
    expect(h.tone).toBe('ok')
    expect(h.title).toBe('試しの復元で、戻せることを確かめてあります。')
    expect(h.lines).toEqual(['試しの復元をした日時: [t1]', 'データベースだけを戻します（添付ファイル・共有資料はいまのまま）。'])
  })

  it('一覧の文: 状態・試しの復元・真正性のどれにも「復元できます」系の文を出さない', () => {
    const texts: string[] = []
    for (const state of ['ok', 'unchecked', 'broken'] as const) {
      const l = archiveStateText({ state, state_message: '理由' })
      texts.push(l.label, l.detail ?? '')
    }
    for (const tr of [undefined, { at: 't', ok: true, message: 'm' }, { at: 't', ok: false, message: 'm' }]) {
      const l = testRestoreText(tr, fmt)
      texts.push(l.label, l.detail ?? '')
    }
    for (const a of ['verified', 'passphrase', 'unverifiable', 'tampered', '', undefined] as const) {
      texts.push(authenticityText(a).label, authenticityText(a, { ok: false }).label)
    }
    expect(texts.join('\n')).not.toMatch(CLAIM)
  })
})

describe('一覧の文', () => {
  it('状態: ok→記録と一致、unchecked→まだ確かめていません、broken→壊れています＋理由', () => {
    expect(archiveStateText({ state: 'ok' })).toEqual({ label: '記録と一致', tone: 'green' })
    expect(archiveStateText({ state: 'unchecked' })).toEqual({ label: 'まだ確かめていません', tone: 'gray' })
    expect(archiveStateText({ state: 'broken', state_message: '記録した大きさと違います。' }))
      .toEqual({ label: '壊れています', tone: 'red', detail: '記録した大きさと違います。' })
    expect(archiveStateText({ state: 'broken' }).detail).toBeTruthy()
  })

  it('試しの復元: 済み（日時）／問題あり／まだ', () => {
    expect(testRestoreText(undefined, fmt).label).toBe('まだ')
    expect(testRestoreText(null, fmt).label).toBe('まだ')
    expect(testRestoreText({ at: '2026-09-15T13:10:00Z', ok: true, message: '' }, fmt))
      .toEqual({ label: '済み（[2026-09-15T13:10:00Z]）', tone: 'green' })
    const bad = testRestoreText({ at: 't', ok: false, message: '件数が合いません。' }, fmt)
    expect(bad.label).toBe('問題あり')
    expect(bad.tone).toBe('red')
    expect(bad.detail).toBe('件数が合いません。（[t]）')
  })

  it('真正性の文', () => {
    expect(authenticityText('verified').label).toBe('書き換えられていません（この PC の署名・記録と一致）')
    expect(authenticityText('passphrase').label).toBe('パスフレーズの暗号で守られています')
    expect(authenticityText('unverifiable').label).toBe('真正性は確かめられません（中身の SHA-256 は一致）')
    expect(authenticityText('tampered').label).toBe('書き換えられています')
    expect(authenticityText(undefined).label).toBe('まだ確かめていません')
  })

  it('真正性の文: 確かめると問題があったときは「中身の SHA-256 は一致」と言わない', () => {
    expect(authenticityText('unverifiable', { ok: false }).label).toBe('真正性は確かめられません')
  })

  it('種類の印（復元前の退避・データベースだけ）', () => {
    expect(archiveKindBadges(archive())).toEqual([])
    expect(archiveKindBadges(archive({ pre_restore: true, database_only: true }))).toEqual(['復元前の退避', 'データベースだけ'])
  })

  it('操作: 権限ごとに出し、壊れているものは確かめ直すことだけできる', () => {
    const all = (_: string) => true
    const readOnly = (p: string) => p === 'backup.archive:read'
    expect(archiveActions(archive({ state: 'ok' }), all)).toEqual({ verify: true, testRestore: true, copy: true, restore: true, blocked: '' })
    expect(archiveActions(archive(), readOnly)).toEqual({ verify: true, testRestore: false, copy: false, restore: false, blocked: '' })
    const creator = (p: string) => p !== 'backup.archive:restore'
    expect(archiveActions(archive(), creator).restore).toBe(false)
    expect(archiveActions(archive(), creator).testRestore).toBe(true)
    expect(archiveActions(archive({ state: 'broken' }), all).blocked).toContain('壊れているため使えません')
  })
})

describe('準備した復元の中身', () => {
  const pending = (over: Partial<BackupPendingRestore> = {}): BackupPendingRestore => ({
    archive: 'backup-1.zip', replace_attachments: true, replace_shared: true, attachment_count: 3, shared_document_count: 2, ...over,
  })
  it('戻すもの・退避・真正性・置いたあとの確かめ', () => {
    expect(pendingRestoreLines(pending({ safety_backup: 'pre-restore-1.zip', authenticity: 'verified' }))).toEqual([
      'データベース・添付ファイル（3 件）・共有資料（2 件）を戻します。',
      '念のため、いまのデータを「pre-restore-1.zip」として保存しました。',
      '真正性: 書き換えられていません（この PC の署名・記録と一致）',
      '置いたあとで整合性と件数を確かめ、通らなければ元のデータに戻します。',
    ])
  })
  it('データベースだけ・共有資料の入っていない前の版のバックアップ', () => {
    expect(pendingRestoreLines(pending({ database_only: true, replace_attachments: false, replace_shared: false }))[0])
      .toBe('データベースだけを戻します（添付ファイル・共有資料はいまのまま）。')
    const old = pendingRestoreLines(pending({ replace_shared: false }))
    expect(old[0]).toBe('データベース・添付ファイル（3 件）を戻します。')
    expect(old[1]).toContain('共有資料は、いまのものをそのまま使います')
  })
})

describe('バックアップから始める', () => {
  const ready = {
    place: place(), archive: archive(), inspected: verifyResult({ authenticity: 'unverifiable' }),
    acceptUnverified: true, passphrase: '',
  }

  it('すべてそろえば押せる', () => {
    expect(startFromBackupBlocker(ready)).toBe('')
    expect(canStartFromBackup(ready)).toBe(true)
  })

  it('場所: 確かめていない・置けない・前のデータがあるフォルダは押せない', () => {
    expect(startFromBackupBlocker({ ...ready, place: null })).toContain('この場所を確かめる')
    expect(startFromBackupBlocker({ ...ready, place: place({ ok: false }) })).toContain('置けません')
    expect(startFromBackupBlocker({ ...ready, place: place({ found: true }) })).toContain('前の業務データがあるフォルダは選べません')
    expect(canStartFromBackup({ ...ready, place: place({ found: true }) })).toBe(false)
  })

  it('バックアップ: 選んでいない・壊れている・データベースだけの写しは押せない', () => {
    expect(startFromBackupBlocker({ ...ready, archive: null })).toContain('選んでください')
    expect(startFromBackupBlocker({ ...ready, archive: archive({ state: 'broken', state_message: '書庫を開けません。' }) }))
      .toBe('壊れているため選べません。書庫を開けません。')
    expect(canStartFromBackup({ ...ready, archive: archive({ database_only: true }) })).toBe(false)
  })

  it('確かめ: まだ・問題あり・データベースだけ（中身の記録）なら押せない', () => {
    expect(startFromBackupBlocker({ ...ready, inspected: null })).toContain('このバックアップを確かめる')
    expect(canStartFromBackup({ ...ready, inspected: verifyResult({ ok: false }) })).toBe(false)
    const dbOnly = verifyResult({ authenticity: 'unverifiable' })
    dbOnly.manifest.database_only = true
    expect(canStartFromBackup({ ...ready, inspected: dbOnly })).toBe(false)
  })

  it('真正性を確かめられないものは、確認のチェックが要る', () => {
    expect(startFromBackupBlocker({ ...ready, acceptUnverified: false })).toContain('間違いないことを確かめました')
    // 真正性を確かめられたもの（暗号化したもの）はチェックが要らない
    const enc = { ...ready, archive: archive({ encrypted: true }), inspected: verifyResult({ authenticity: 'passphrase', encrypted: true }) }
    expect(canStartFromBackup({ ...enc, acceptUnverified: false, passphrase: 'ひみつのことば' })).toBe(true)
  })

  it('暗号化したものはパスフレーズが要る', () => {
    const enc = { ...ready, archive: archive({ encrypted: true }), inspected: verifyResult({ authenticity: 'passphrase', encrypted: true }) }
    expect(startFromBackupBlocker({ ...enc, passphrase: '' })).toBe('パスフレーズを入れてください。')
    expect(canStartFromBackup({ ...enc, passphrase: 'x' })).toBe(true)
  })

  it('確かめるボタン: 場所・選んだバックアップ・暗号化ならパスフレーズ', () => {
    expect(inspectBackupBlocker({ place: place(), archive: archive(), passphrase: '' })).toBe('')
    expect(inspectBackupBlocker({ place: place({ found: true }), archive: archive(), passphrase: '' })).not.toBe('')
    expect(inspectBackupBlocker({ place: place(), archive: null, passphrase: '' })).toContain('選んでください')
    expect(inspectBackupBlocker({ place: place(), archive: archive({ encrypted: true }), passphrase: '' })).toBe('パスフレーズを入れてください。')
    expect(inspectBackupBlocker({ place: place(), archive: archive({ encrypted: true }), passphrase: 'x' })).toBe('')
  })

  it('一覧から選べるもの', () => {
    expect(startSelectable(archive())).toEqual({ ok: true, reason: '' })
    expect(startSelectable(archive({ pre_restore: true })).ok).toBe(true)
    expect(startSelectable(archive({ state: 'broken' }))).toEqual({ ok: false, reason: '壊れているため選べません。' })
    expect(startSelectable(archive({ database_only: true })).ok).toBe(false)
  })

  it('フォルダとファイルの名前をつなぐ', () => {
    expect(joinBackupPath('E:\\バックアップ', 'backup-1.zip')).toBe('E:\\バックアップ\\backup-1.zip')
    expect(joinBackupPath(' E:\\バックアップ\\ ', 'backup-1.zip')).toBe('E:\\バックアップ\\backup-1.zip')
    expect(joinBackupPath('E:\\', 'backup-1.zip.enc')).toBe('E:\\backup-1.zip.enc')
    expect(joinBackupPath('', 'backup-1.zip')).toBe('backup-1.zip')
  })

  it('戻せたかの目安: はじめの設定が終わっていれば true、終わっていなければ false、読めなければ true', async () => {
    const answer = (body: unknown, status = 200) => () => Promise.resolve(new Response(JSON.stringify(body), { status }))
    expect(await fetchSetupCompleted(answer({ setup_completed: true }))).toBe(true)
    expect(await fetchSetupCompleted(answer({ setup_completed: false }))).toBe(false)
    expect(await fetchSetupCompleted(answer({}, 503))).toBe(true)
    expect(await fetchSetupCompleted(() => Promise.reject(new Error('refused')))).toBe(true)
  })
})

describe('パスフレーズ', () => {
  it('送ったら空にする（取り出したら入れ物は空）', () => {
    const box = { current: 'ひみつのことば' }
    expect(takeSecret(box)).toBe('ひみつのことば')
    expect(box.current).toBe('')
    expect(takeSecret(box)).toBe('')
  })

  it('聞き直す誤り・確認が要る誤りを見分ける', () => {
    const pass = new ApiError(422, 'backup_passphrase', 'パスフレーズが違います。', '', {})
    const unverified = new ApiError(409, 'backup_unverified', '真正性は確かめられません。', '', {})
    expect(needsPassphrase(pass)).toBe(true)
    expect(needsPassphrase(unverified)).toBe(false)
    expect(needsUnverifiedConsent(unverified)).toBe(true)
    expect(needsPassphrase(new Error('x'))).toBe(false)
    expect(needsPassphrase(null)).toBe(false)
  })

  it('文字の数は 1 文字ずつ数える（絵文字も 1 文字）', () => {
    expect(passphraseLength('あいう')).toBe(3)
    expect(passphraseLength('🔑🔑')).toBe(2)
  })

  it('新しいパスフレーズ: 最短の文字数・上限・2 回が同じ', () => {
    expect(newPassphraseProblems('', '', 8)).toEqual({})
    expect(newPassphraseProblems('みじかい', 'みじかい', 8)).toEqual({ passphrase: '8 文字以上にしてください。' })
    // 絵文字 7 つは 14 単位だが 7 文字（足りない）
    expect(newPassphraseProblems('🔑'.repeat(7), '🔑'.repeat(7), 8).passphrase).toBe('8 文字以上にしてください。')
    expect(newPassphraseProblems('ながいぱすふれーず', 'ながいぱすふれーず', 8)).toEqual({})
    expect(newPassphraseProblems('ながいぱすふれーず', 'ながいぱすふれーそ', 8))
      .toEqual({ passphrase_confirm: '同じパスフレーズを 2 回入れてください。' })
    expect(newPassphraseProblems('あ'.repeat(257), 'あ'.repeat(257), 8).passphrase).toBe('256 文字までにしてください。')
  })

  it('暗号化の決め: 暗号化するなら、使えるパスフレーズが要る', () => {
    const none = protection()
    expect(protectionFormCheck({ encrypt: true, passphrase: '', confirm: '' }, none, 8).blocker).toBe('暗号化するときは、パスフレーズを決めてください。')
    const unreadable = protection({ has_passphrase: true, passphrase_readable: false })
    expect(protectionFormCheck({ encrypt: true, passphrase: '', confirm: '' }, unreadable, 8).blocker).toContain('この PC では開けません')
    expect(protectionFormCheck({ encrypt: true, passphrase: 'ながいぱすふれーず', confirm: 'ながいぱすふれーず' }, none, 8).blocker).toBe('')
    const usable = protection({ has_passphrase: true, passphrase_readable: true })
    expect(protectionFormCheck({ encrypt: true, passphrase: '', confirm: '' }, usable, 8).blocker).toBe('')
  })

  it('暗号化の決め: 入力の誤りと、変えるところが無いとき', () => {
    const r = protectionFormCheck({ encrypt: false, passphrase: 'みじかい', confirm: '' }, protection(), 8)
    expect(r.problems).toEqual({ passphrase: '8 文字以上にしてください。', passphrase_confirm: '同じパスフレーズを 2 回入れてください。' })
    expect(r.blocker).toBe('8 文字以上にしてください。')
    const onScreen = protection({ source: 'screen' })
    expect(protectionFormCheck({ encrypt: false, passphrase: '', confirm: '' }, onScreen, 8).blocker).toBe('変えるところがありません。')
    // 設定ファイルの決めを、画面の決めにするのは変えるところがある
    expect(protectionFormCheck({ encrypt: false, passphrase: '', confirm: '' }, protection(), 8).blocker).toBe('')
  })

  it('暗号化の状態の表', () => {
    const rows = protectionRows(protection({ encrypt: true, source: 'screen', has_passphrase: true, passphrase_readable: true, passphrase_set_at: 't' }), fmt)
    expect(rows.map((r) => r.value)).toEqual(['する', 'この画面', '決めてあります（[t]）'])
    expect(protectionRows(protection({ encrypt: true }), fmt)[2]).toEqual({ label: 'パスフレーズ', value: 'まだ決めていません', tone: 'red' })
    expect(protectionRows(protection({ has_passphrase: true }), fmt)[2]?.value).toBe('この PC では開けません（決め直してください）')
    expect(protectionRows(protection(), fmt)[1]?.value).toContain('設定ファイル')
  })

  it('今すぐ取る: 暗号化の決めに従うことを示し、パスフレーズが使えなければ作れない', () => {
    expect(createEncryptionText(protection({ encrypt: false })).text).toContain('暗号化しません')
    expect(createEncryptionText(protection({ encrypt: true, ready: true })).text).toContain('決めたパスフレーズで暗号化します')
    expect(createEncryptionText(protection({ encrypt: true, ready: false })).tone).toBe('danger')
    const once = { passphrase: '', confirm: '' }
    expect(createBackupBlocker(protection({ encrypt: true, ready: false }), once, 8)).not.toBe('')
    expect(createBackupBlocker(protection({ encrypt: true, ready: true }), once, 8)).toBe('')
    // このときだけ別のパスフレーズで暗号化するなら、決めが使えなくても作れる
    expect(createBackupBlocker(protection({ encrypt: true, ready: false }), { passphrase: 'ながいぱすふれーず', confirm: 'ながいぱすふれーず' }, 8)).toBe('')
    expect(createBackupBlocker(protection(), { passphrase: 'みじかい', confirm: 'みじかい' }, 8)).toBe('8 文字以上にしてください。')
    expect(createBackupBlocker(protection(), { passphrase: '', confirm: 'x' }, 8)).toBe('パスフレーズを入れてください。')
  })
})

describe('媒体・注意', () => {
  it('ドライブの表し方', () => {
    expect(volumeText({ path: 'E:\\バックアップ', root: 'E:\\', label: 'BACKUP-A', serial: '1A2B-3C4D', kind: 'fixed', external: true }))
      .toBe('E:\\（名前 BACKUP-A・シリアル 1A2B-3C4D）外付け')
    expect(volumeText({ path: 'C:\\data', root: 'C:\\', label: '', serial: '', kind: 'fixed', external: false }))
      .toBe('C:\\（名前なし）内蔵')
    expect(volumeText({ path: 'Z:\\x', root: '', label: '', serial: '', kind: 'unknown', external: false, problem: 'e' }))
      .toBe('Z:\\x（ドライブの情報を読めませんでした）')
  })

  it('媒体の種類と名前', () => {
    expect(mediumKindText('removable', true)).toBe('外付け')
    expect(mediumKindText('removable', false)).toBe('取り外せる媒体')
    expect(mediumKindText('remote', false)).toBe('ネットワーク')
    expect(mediumKindText('?', false)).toBe('種類は分かりません')
    expect(mediumName({ label: '', serial: '1A2B-3C4D' })).toBe('名前なし・シリアル 1A2B-3C4D')
  })

  it('注意の色と、復元の結果の知らせを重ねないこと', () => {
    const ws: BackupWarning[] = [
      { kind: 'same_disk', tone: 'warn', title: 't', message: 'm' },
      { kind: 'restore_rolled_back', tone: 'danger', title: 't', message: 'm' },
    ]
    expect(noticeToneOf(ws[0]!)).toBe('warn')
    expect(noticeToneOf(ws[1]!)).toBe('danger')
    expect(pageWarnings(ws, null)).toHaveLength(2)
    expect(pageWarnings(ws, { rolled_back: true }).map((w) => w.kind)).toEqual(['same_disk'])
    expect(pageWarnings(undefined, null)).toEqual([])
  })
})
