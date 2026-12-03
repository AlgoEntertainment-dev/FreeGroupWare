import { describe, expect, it } from 'vitest'
import type { PrepareInput, WizardStep } from './restoreWizard'
import { localSteps, prepareBlocker, wizardHeadline, wizardSelectable, wizardStepMark, wizardStepStateLabel } from './restoreWizard'

describe('手順の状態の言葉', () => {
  it('済み・いまの手順・まだ・通りませんでした・要りませんでした', () => {
    expect(['done', 'current', 'todo', 'failed', 'skipped'].map((s) => wizardStepStateLabel(s as WizardStep['state'])))
      .toEqual(['済み', 'いまの手順', 'まだ', '通りませんでした', '要りませんでした'])
  })
})

const fmt = (iso: string) => `日時(${iso})`

const steps = (states: WizardStep['state'][]): WizardStep[] =>
  states.map((state, i) => ({ no: i + 1, key: `k${i + 1}`, label: `手順${i + 1}`, state, detail: `説明${i + 1}` }))

const input = (over: Partial<PrepareInput> = {}): PrepareInput => ({
  contents: { ok: true, authenticity: 'verified', schema_too_new: false }, agreed: true, acceptUnverified: false, needPassphrase: false,
  passphrase: '', ...over,
})

describe('復元の案内の手順', () => {
  it('手順の印: 済み ✓・通らなかった ✕・要らなかった —・ほかは番号', () => {
    expect(wizardStepMark({ no: 3, state: 'done' })).toBe('✓')
    expect(wizardStepMark({ no: 7, state: 'failed' })).toBe('✕')
    expect(wizardStepMark({ no: 10, state: 'skipped' })).toBe('—')
    expect(wizardStepMark({ no: 6, state: 'current' })).toBe('6')
    expect(wizardStepMark({ no: 8, state: 'todo' })).toBe('8')
  })

  it('準備ができたら、親機のアプリを起動し直すことを案内する', () => {
    const h = wizardHeadline({ phase: 'prepared', pending: { archive: 'backup-a.gen', replace_attachments: true, replace_shared: true, attachment_count: 1, shared_document_count: 0 }, last_restore: null }, fmt)
    expect(h.tone).toBe('warn')
    expect(h.title).toContain('起動し直すと戻します')
    expect(h.lines.join('')).toContain('backup-a.gen')
    expect(h.lines.join('')).toContain('自動で戻す前の状態に戻します')
  })

  it('戻せた・通らず戻した・まだ', () => {
    const ok = wizardHeadline({ phase: 'restored', pending: null, last_restore: { at: 'T', archive: 'backup-b.gen', ok: true, rolled_back: false, message: '', other_place: false } }, fmt)
    expect(ok.tone).toBe('ok')
    expect(ok.lines.join('')).toContain('もう一度ログイン')
    const rb = wizardHeadline({
      phase: 'rolled_back', pending: null,
      last_restore: { at: 'T', archive: 'backup-c.gen', ok: false, rolled_back: true, message: '戻しました。', problems: ['件数が違います'], other_place: false, failed_step: 'compare' },
    }, fmt)
    expect(rb.tone).toBe('danger')
    expect(rb.lines).toContain('件数が違います')
    expect(rb.lines.join('')).toContain('業務はそのまま')
    expect(wizardHeadline({ phase: 'idle', pending: null, last_restore: null }, fmt).title).toContain('選んでください')
    expect(wizardHeadline({ phase: 'preparing', pending: null, last_restore: null }, fmt).tone).toBe('info')
  })

  it('壊れているものは選べない', () => {
    expect(wizardSelectable({ state: 'broken', state_message: '塊が足りません' })).toEqual({ ok: false, reason: '壊れているため選べません。塊が足りません' })
    expect(wizardSelectable({ state: 'ok' }).ok).toBe(true)
    expect(wizardSelectable({ state: 'unchecked' }).ok).toBe(true)
  })

  it('戻す準備は、中身を見て、問題が無く、確認のチェックがあるときだけ', () => {
    expect(prepareBlocker(input({ contents: null }))).toContain('中身と確かめの結果を見る')
    expect(prepareBlocker(input({ contents: { ok: false, authenticity: 'tampered', schema_too_new: false } }))).toContain('戻せません')
    expect(prepareBlocker(input({ contents: { ok: false, authenticity: 'verified', schema_too_new: true } }))).toContain('新しい版')
    expect(prepareBlocker(input({ contents: { ok: true, authenticity: 'unverifiable', schema_too_new: false } }))).toContain('間違いない')
    expect(prepareBlocker(input({ contents: { ok: true, authenticity: 'unverifiable', schema_too_new: false }, acceptUnverified: true }))).toBe('')
    expect(prepareBlocker(input({ needPassphrase: true }))).toContain('パスフレーズ')
    expect(prepareBlocker(input({ needPassphrase: true, passphrase: 'x' }))).toBe('')
    expect(prepareBlocker(input({ agreed: false }))).toContain('置き換わる')
  })

  it('新しく選び直すときは、前の結果の状態と説明を使わない', () => {
    const s = localSteps(steps(['done', 'done', 'done', 'done', 'done', 'done', 'failed', 'skipped', 'done', 'done']), 1)
    expect(s.map((x) => x.state)).toEqual(['done', 'current', 'todo', 'todo', 'todo', 'todo', 'todo', 'todo', 'todo', 'todo'])
    expect(s.every((x) => x.detail === undefined)).toBe(true)
    expect(s[9]?.label).toBe('手順10')
  })
})
