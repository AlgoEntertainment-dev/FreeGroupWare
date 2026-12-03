import { describe, expect, it } from 'vitest'
import { ApiError } from './client'
import { deleteMessage, effectLabel, jobFinished, newPurgeJobId, purgeProgress, retentionDaysError } from './trash'
import { isReauthRequired } from './reauth'
import { ERASE_STEPS, companyNameMatches, eraseCompleted, eraseStepReady, eraseTotalText } from './erase'
import type { EraseWizardState } from './erase'

describe('ごみ箱', () => {
  it('関連データの影響を、平易な言い方にする', () => {
    expect(effectLabel('together')).toBe('一緒にごみ箱へ入ります')
    expect(effectLabel('remain')).toBe('そのまま残ります')
    expect(effectLabel('blocks')).toBe('このため削除できません')
    expect(effectLabel('purged')).toBe('一緒に完全に消えます')
    expect(effectLabel('unknown')).toBe('')
  })

  it('削除のあとの文に、戻せる期間を添える', () => {
    expect(deleteMessage({ ok: true, message: 'お客様を削除しました。', trash: { id: 1, restore_until: '', retention_days: 30, note: 'ごみ箱に入れました。30 日のあいだ戻せます。' } }, '削除しました。'))
      .toBe('お客様を削除しました。ごみ箱に入れました。30 日のあいだ戻せます。')
    expect(deleteMessage({ ok: true, message: '' }, '削除しました。')).toBe('削除しました。')
    expect(deleteMessage(undefined, '削除しました。')).toBe('削除しました。')
  })

  it('完全削除の処理 ID は、サーバーが受け付ける形（英数字とハイフン・8〜64 文字）', () => {
    const id = newPurgeJobId()
    expect(id).toMatch(/^[A-Za-z0-9-]{8,64}$/)
    expect(id.startsWith('auto-')).toBe(false)
    expect(newPurgeJobId()).not.toBe(id)
    expect(newPurgeJobId((n) => new Uint8Array(n).fill(0xab))).toBe('purge-' + 'ab'.repeat(12))
  })

  it('戻せる期間は 1〜365 日（0・366・数でないものは断る）', () => {
    for (const bad of ['0', '366', '-1', '', 'abc', '1.5', '３０']) expect(retentionDaysError(bad), bad).not.toBeNull()
    for (const ok of ['1', '30', '365', ' 7 ']) expect(retentionDaysError(ok), ok).toBeNull()
  })

  it('完全削除の進み具合と、止まったときの案内', () => {
    expect(purgeProgress({ total: 4, purged: 1, blocked: 1, pending: 2, state: 'running', running: true }))
      .toEqual({ percent: 50, text: '4 件のうち 2 件を処理しました…' })
    expect(purgeProgress({ total: 3, purged: 1, blocked: 0, pending: 2, state: 'failed', running: false }).text).toContain('続きから')
    expect(purgeProgress({ total: 3, purged: 2, blocked: 1, pending: 0, state: 'done', running: false }))
      .toEqual({ percent: 100, text: '2 件を完全に削除しました。1 件は、ほかのデータが使っているため残しました（理由は一覧に出ます）。' })
    expect(jobFinished({ state: 'running', running: true })).toBe(false)
    expect(jobFinished({ state: 'failed', running: false })).toBe(true)
    expect(jobFinished({ state: 'done', running: false })).toBe(true)
  })

  it('直前の再認証が要ると断られたかを見分ける', () => {
    expect(isReauthRequired(new ApiError(403, 'reauth_required', 'x', 'y', {}))).toBe(true)
    expect(isReauthRequired(new ApiError(403, 'forbidden', 'x', 'y', {}))).toBe(false)
    expect(isReauthRequired(new Error('x'))).toBe(false)
  })
})

describe('会社のデータの全消去', () => {
  const base: EraseWizardState = {
    reauthed: false, companyInput: '', companyName: '山田工業株式会社', backupAcknowledged: false, listReviewed: false,
    confirmIrreversible: false, confirmBackups: false, scheduled: false,
  }

  it('手順は 9（ローカル版にはライセンスの解除が無い）', () => {
    expect(ERASE_STEPS).toEqual([
      '再認証', '会社名の入力', '保存先の確かめ', 'バックアップ', '消すものの一覧', '確認', 'サービスの停止', '削除', '結果の確かめ',
    ])
  })

  it('会社名は、前後の空白のほかは、そのまま同じときだけ通す', () => {
    expect(companyNameMatches(' 山田工業株式会社 ', '山田工業株式会社')).toBe(true)
    expect(companyNameMatches('山田工業', '山田工業株式会社')).toBe(false)
    expect(companyNameMatches('山田工業（株）', '山田工業株式会社')).toBe(false)
    expect(companyNameMatches('', '')).toBe(false)
  })

  it('それぞれの手順は、確かめ終えるまで次へ進めない', () => {
    expect(eraseStepReady(0, base)).toBe(false)
    expect(eraseStepReady(0, { ...base, reauthed: true })).toBe(true)
    expect(eraseStepReady(1, { ...base, companyInput: '山田工業株式会社' })).toBe(true)
    expect(eraseStepReady(1, { ...base, companyInput: 'やまだ' })).toBe(false)
    expect(eraseStepReady(2, base)).toBe(true)
    expect(eraseStepReady(3, base)).toBe(false)
    expect(eraseStepReady(4, { ...base, listReviewed: true })).toBe(true)
    expect(eraseStepReady(5, { ...base, confirmIrreversible: true })).toBe(false)
    expect(eraseStepReady(5, { ...base, confirmBackups: true })).toBe(false)
    expect(eraseStepReady(5, { ...base, confirmIrreversible: true, confirmBackups: true })).toBe(true)
    expect(eraseStepReady(6, base)).toBe(false)
    expect(eraseStepReady(6, { ...base, scheduled: true })).toBe(true)
  })

  it('消すものの合計を言う', () => {
    expect(eraseTotalText({ targets: [{ rel: 'database', label: '', dir: true, bytes: 1, files: 1 }], total_files: 1234, total_bytes: 2048 }, (n) => `${n}B`))
      .toBe('1 個（ファイル 1,234 個・2048B）')
  })

  it('消せなかったものがあれば、「完了していない」とする（すべて消したとは言わない）', () => {
    const base = { not_erased: [], incomplete: false }
    expect(eraseCompleted(base)).toBe(true)
    expect(eraseCompleted({ ...base, incomplete: true })).toBe(false)
    expect(eraseCompleted({ ...base, not_erased: [{ rel: 'quarantine', label: '', dir: true, bytes: 0, files: 0, reason: 'リンク' }] })).toBe(false)
  })
})
