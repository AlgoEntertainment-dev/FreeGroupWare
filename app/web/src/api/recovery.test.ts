import { describe, expect, it } from 'vitest'
import type { RecoveryReport } from './recovery'
import { showRecoveryCard } from './recovery'

const report: RecoveryReport = {
  at: 't', archive: 'backup-a.gen', new_pc: true, how: 'none', reissued: [], kept: [], cleared: [], not_in_backup: [],
}

describe('新しい PC への復旧', () => {
  it('欄は、戻したあとの記録があるときだけ出す', () => {
    expect(showRecoveryCard(undefined)).toBe(false)
    expect(showRecoveryCard({ report: null })).toBe(false)
    expect(showRecoveryCard({ report })).toBe(true)
  })
})
