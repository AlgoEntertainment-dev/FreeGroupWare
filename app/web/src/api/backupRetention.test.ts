import { describe, expect, it } from 'vitest'
import type { BackupCapacityPrediction } from './types'
import {
  applyRetentionBlocker, archiveFormatLabel, archiveSizeText, capacityHeadline, keptForLabels, retentionFormCheck,
  retentionSourceText, retentionText, sameRetention,
} from './backup'

const fmtB = (n: number) => `${n}B`
const current = { daily: 7, weekly: 4, monthly: 3 }

const pred = (over: Partial<BackupCapacityPrediction> = {}): BackupCapacityPrediction => ({
  policy: { daily: 14, weekly: 8, monthly: 6 }, current, change_source: 'observed',
  params: { change_per_day: 0.01, file_bytes: 1, database_bytes: 1 },
  steady_bytes: 3000, steady_generations: 24, oldest_days: 170, current_policy_bytes: 2000,
  at: [], stored_bytes: 1000, would_delete: [], reclaim_bytes: 0, free_bytes: 100000, need_more_bytes: 2000,
  fits: true, legacy_bytes: 9000, notes: ['見積もりの前提'], ...over,
})

describe('世代を残す決まり', () => {
  it('決まりの書き方と、決めた場所', () => {
    expect(retentionText(current)).toBe('毎日 7・毎週 4・毎月 3')
    expect(retentionSourceText('screen')).toMatch(/この画面/)
    expect(retentionSourceText('config')).toMatch(/config\.yaml/)
    expect(retentionSourceText('default')).toMatch(/既定/)
  })

  it('入力の確かめ: 数字だけ・範囲の中だけ', () => {
    expect(retentionFormCheck({ daily: '14', weekly: '0', monthly: '120' })).toEqual({ policy: { daily: 14, weekly: 0, monthly: 120 }, problems: {} })
    const bad = retentionFormCheck({ daily: '0', weekly: '-1', monthly: '3.5' })
    expect(bad.policy).toBeNull()
    expect(bad.problems.daily).toMatch(/1〜90/)
    expect(bad.problems.weekly).toMatch(/数字/)
    expect(bad.problems.monthly).toMatch(/数字/)
    expect(retentionFormCheck({ daily: '91', weekly: '105', monthly: '' }).problems).toEqual({
      daily: '1〜90 にしてください。', weekly: '0〜104 にしてください。', monthly: '数字で入れてください。',
    })
    expect(sameRetention(current, { daily: 7, weekly: 4, monthly: 3 })).toBe(true)
    expect(sameRetention(current, null)).toBe(false)
  })

  it('見積もりを確かめるまで決められない（見積もりのあとに数を変えたら、見積もり直す）', () => {
    const form = { daily: '14', weekly: '8', monthly: '6' }
    expect(applyRetentionBlocker(form, current, null)).toMatch(/見積もる/)
    expect(applyRetentionBlocker(form, current, pred())).toBe('')
    expect(applyRetentionBlocker({ ...form, daily: '15' }, current, pred())).toMatch(/見積もる/)
    expect(applyRetentionBlocker({ daily: '7', weekly: '4', monthly: '3' }, current, pred({ policy: current }))).toMatch(/同じ/)
    expect(applyRetentionBlocker({ ...form, daily: '0' }, current, pred())).toMatch(/直して/)
  })

  it('見積もりの見出し: 足りる見込みなら info、足りなければ danger。消える世代と空く見込みを出す', () => {
    const ok = capacityHeadline(pred(), fmtB)
    expect(ok.tone).toBe('info')
    expect(ok.title).toContain('3000B')
    expect(ok.lines.join('\n')).toContain('世代 24 個')
    expect(ok.lines.join('\n')).toContain('170 日前')
    expect(ok.lines.join('\n')).toContain('前の形式')
    expect(ok.lines.join('\n')).not.toContain('消え')
    const tight = capacityHeadline(pred({ fits: false, would_delete: ['a.gen', 'b.gen'], reclaim_bytes: 500, free_bytes: 10 }), fmtB)
    expect(tight.tone).toBe('danger')
    expect(tight.lines.join('\n')).toContain('2 個の世代が消え、およそ 500B 空きます')
    expect(tight.lines.join('\n')).toContain('あと 2000B ほど足りない')
    // 空きが分からないときは、空きの文を出さない
    expect(capacityHeadline(pred({ free_bytes: -1 }), fmtB).lines.join('\n')).not.toContain('保存先の空き')
  })

  it('一覧: 世代は、戻すと出てくる大きさと増えた分・形式・残す理由', () => {
    expect(archiveSizeText({ format: 'store', size_bytes: 5000, stored_bytes: 120 }, fmtB)).toBe('5000B（増えた分 120B）')
    expect(archiveSizeText({ format: 'archive', size_bytes: 5000 }, fmtB)).toBe('5000B')
    expect(archiveSizeText({ size_bytes: 5000 }, fmtB)).toBe('5000B')
    expect(archiveFormatLabel({ format: 'store' })).toBe('世代')
    expect(archiveFormatLabel({ format: 'archive' })).toMatch(/前の形式/)
    expect(keptForLabels(['daily', 'weekly', 'monthly', 'restorable', 'manual', 'pre_restore'])).toEqual(
      ['毎日', '毎週', '毎月', '戻せる最新の世代', 'その日の手動', '復元前の退避'])
    expect(keptForLabels(undefined)).toEqual([])
  })
})
