import { describe, expect, it } from 'vitest'
import type { StorageCheckResponse } from './storage'
import { canChooseStorage, humanBytes, startChoices, waitForRestart } from './storage'

describe('はじめ方（startChoices）', () => {
  it('2 つ: 新しく使い始める・バックアップから復旧する（ローカル版には Cloud 版からの移行は無い）', () => {
    const cs = startChoices()
    expect(cs.map((c) => c.label)).toEqual(['新しく使い始める', 'バックアップから復旧する'])
    expect(cs.map((c) => c.mode)).toEqual(['new', 'restore'])
  })
})

const ok = (existing: Partial<StorageCheckResponse['existing']> = {}): StorageCheckResponse => ({
  check: { path: 'D:\\data', ok: true, items: [], free_bytes: 0, need_bytes: 0, file_system: 'NTFS' },
  existing: { found: false, usable: false, root: 'D:\\data', ...existing },
})

describe('humanBytes', () => {
  it('GB・MB・KB で表す', () => {
    expect(humanBytes(5 * 1024 ** 3)).toBe('5.0 GB')
    expect(humanBytes(1536 * 1024)).toBe('1.5 MB')
    expect(humanBytes(2048)).toBe('2 KB')
    expect(humanBytes(undefined)).toBe('0 KB')
  })
})

describe('canChooseStorage', () => {
  it('確かめが通らなければ決められない', () => {
    const r = ok()
    r.check.ok = false
    expect(canChooseStorage(r, false)).toBe(false)
    expect(canChooseStorage(null, false)).toBe(false)
  })
  it('新しいフォルダは、引き継ぐを選ばずに決める', () => {
    expect(canChooseStorage(ok(), false)).toBe(true)
    expect(canChooseStorage(ok(), true)).toBe(false)
  })
  it('前の業務データがあれば、引き継ぐを選んだときだけ決められる（混ぜない）', () => {
    expect(canChooseStorage(ok({ found: true, usable: true }), true)).toBe(true)
    expect(canChooseStorage(ok({ found: true, usable: true }), false)).toBe(false)
  })
  it('引き継げない前のデータがあるフォルダは選べない', () => {
    expect(canChooseStorage(ok({ found: true, usable: false }), false)).toBe(false)
    expect(canChooseStorage(ok({ found: true, usable: false }), true)).toBe(false)
  })
})

describe('waitForRestart', () => {
  it('つながらない間は待ち、いつもの口が storage_required なしで答えたら終わる', async () => {
    const answers: Array<() => Promise<Response>> = [
      () => Promise.reject(new Error('refused')),
      () => Promise.resolve(new Response(JSON.stringify({ storage_required: true }), { status: 200 })),
      () => Promise.resolve(new Response('', { status: 503 })),
      () => Promise.resolve(new Response(JSON.stringify({ setup_completed: false }), { status: 200 })),
    ]
    let calls = 0
    let t = 0
    const done = await waitForRestart({
      fetchFn: () => answers[calls++]!(),
      sleep: async (ms) => { t += ms },
      now: () => t,
      intervalMs: 1000,
      timeoutMs: 60_000,
    })
    expect(done).toBe(true)
    expect(calls).toBe(4)
  })
  it('時間内に終わらなければ false', async () => {
    let t = 0
    const done = await waitForRestart({
      fetchFn: () => Promise.reject(new Error('refused')),
      sleep: async (ms) => { t += ms },
      now: () => t,
      intervalMs: 1000,
      timeoutMs: 5000,
    })
    expect(done).toBe(false)
  })
})
