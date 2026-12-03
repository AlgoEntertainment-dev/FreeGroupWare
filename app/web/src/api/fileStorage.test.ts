import { describe, expect, it } from 'vitest'
import { categoryLabel, humanBytes, reconcileSummary, storeKindLabel } from './fileStorage'
import type { ReconcileReport } from './fileStorage'

describe('humanBytes', () => {
  it('10 進の単位で表す（1 GB = 10^9 バイト）', () => {
    expect(humanBytes(0)).toBe('0 バイト')
    expect(humanBytes(999)).toBe('999 バイト')
    expect(humanBytes(1_000)).toBe('1 KB')
    expect(humanBytes(1_250_000)).toBe('1.3 MB')
    expect(humanBytes(50_000_000_000)).toBe('50 GB')
    expect(humanBytes(150_000_000_000)).toBe('150 GB')
    expect(humanBytes(123_456_000_000)).toBe('123 GB')
    expect(humanBytes(1_000_000_000_000)).toBe('1 TB')
  })
})

describe('storeKindLabel・categoryLabel', () => {
  it('置き場と種類の名前', () => {
    expect(storeKindLabel('local')).toContain('この PC')
    expect(storeKindLabel('')).toBe('—')
    expect(categoryLabel('shared-documents')).toBe('共有資料')
    expect(categoryLabel('mail-attachments')).toBe('社内メールの添付')
  })
})

describe('reconcileSummary', () => {
  const base: ReconcileReport = {
    checked_at: '', store_kind: 'local', records: 3, objects: 3, missing: null, orphans: null, size_mismatch: null,
    missing_count: 0, orphan_count: 0, size_mismatch_count: 0,
  }
  it('合っていれば、そう伝える', () => {
    expect(reconcileSummary(base)).toEqual({ ok: true, text: '記録 3 件・置き場 3 件を照らし合わせました。合わないものはありません。' })
  })
  it('合わないものの数と、自動では直さないことを伝える', () => {
    const r = reconcileSummary({ ...base, missing_count: 1, orphan_count: 2, size_mismatch_count: 1 })
    expect(r.ok).toBe(false)
    expect(r.text).toContain('置き場に無いファイル 1 件')
    expect(r.text).toContain('自動では消しません')
  })
})
