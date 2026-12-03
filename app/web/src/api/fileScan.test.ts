import { describe, expect, it } from 'vitest'
import { scannerHealth, unscannableCount, verdictTone } from './fileScan'
import type { FileScanScanner } from './fileScan'

const scanner: FileScanScanner = { name: 'Microsoft Defender', kind: 'defender', ready: true }

describe('scannerHealth', () => {
  it('検査器が見つからないときは「使えません」と、受け付けていないことを伝える', () => {
    const h = scannerHealth({ scanner: { ...scanner, ready: false }, probe: null })
    expect(h.tone).toBe('red')
    expect(h.description).toContain('受け付けていません')
  })
  it('試しの検査に失敗したら「検査できません」', () => {
    expect(scannerHealth({ scanner, probe: { ok: false, checked_at: '', duration_ms: 0 } }).label).toBe('検査できません')
  })
  it('まだ確かめていなければ、確かめるように案内する', () => {
    expect(scannerHealth({ scanner, probe: null }).tone).toBe('orange')
  })
  it('試しの検査が通れば「使えます」', () => {
    expect(scannerHealth({ scanner, probe: { ok: true, checked_at: '', duration_ms: 50 } }).label).toBe('使えます')
  })
})

describe('verdictTone・unscannableCount', () => {
  it('判定の色', () => {
    expect(verdictTone('clean')).toBe('green')
    expect(verdictTone('infected')).toBe('red')
    expect(verdictTone('timeout')).toBe('orange')
  })
  it('検査できなかった件数は、使えない・時間切れ・失敗の合計', () => {
    expect(unscannableCount({ clean: 3, unavailable: 1, timeout: 2, error: 1 })).toBe(4)
    expect(unscannableCount({})).toBe(0)
  })
})
