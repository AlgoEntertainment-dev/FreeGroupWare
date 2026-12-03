import { describe, expect, it } from 'vitest'
import type { DestinationCheck, DestinationCheckItem, DestinationStatus } from './backupDestination'
import {
  checkLevelText, decideBlocker, destinationCheckHeadline, destinationFacts, destinationNoticeTone, destinationStateTone, pickOutcomeText,
} from './backupDestination'

const fmt = (iso: string) => `日時(${iso})`
const bytes = (n: number) => `${n}B`

const item = (key: string, level: DestinationCheckItem['level'], message = key): DestinationCheckItem => ({ key, label: key, level, message })

const check = (over: Partial<DestinationCheck> = {}): DestinationCheck => ({
  requested: 'E:\\', path: 'E:\\バックアップ', ok: true,
  items: [item('place', 'ok'), item('write', 'ok'), item('read', 'ok'), item('rename', 'ok')],
  adjusted: false, current: false, volume: { path: 'E:\\', root: 'E:\\', label: 'USB', serial: '1A2B', file_system: 'exFAT', kind: 'removable', external: true },
  media: 'external', media_label: '取り外せる媒体', same_disk: false, free_bytes: 100, need_first_bytes: 10, need_steady_bytes: 50,
  existing_generations: 0, existing_archives: 0, tested: true, checked_at: 't', ...over,
})

const status = (over: Partial<DestinationStatus> = {}): DestinationStatus => ({
  dir: 'E:\\バックアップ', state: 'ok', state_label: '正常',
  volume: { path: 'E:\\', root: 'E:\\', label: 'USB', serial: '1A2B', file_system: 'exFAT', kind: 'removable', external: true },
  media: 'external', media_label: '取り外せる媒体', connected: true, same_disk: false, free_bytes: 2048, used_bytes: 1024,
  generations: 3, archives: 0, next_need_bytes: 100, auto_enabled: true, next_run_at: '2026-09-16T13:00:00Z', retry_when_connected: false,
  restorable: true, checked_at: 't', ...over,
})

describe('保存先の状態', () => {
  it('状態ごとに印の色が決まる', () => {
    expect(destinationStateTone('ok')).toBe('green')
    expect(destinationStateTone('running')).toBe('blue')
    expect(destinationStateTone('disconnected')).toBe('orange')
    expect(destinationStateTone('no_space')).toBe('red')
    expect(destinationStateTone('not_writable')).toBe('red')
    expect(destinationStateTone('problem')).toBe('red')
  })
  it('正常で知らせることが無ければ、知らせは出さない。接続されていないは注意', () => {
    expect(destinationNoticeTone({ state: 'ok' })).toBeNull()
    expect(destinationNoticeTone({ state: 'ok', message: 'つながりました' })).toBe('info')
    expect(destinationNoticeTone({ state: 'disconnected' })).toBe('warn')
    expect(destinationNoticeTone({ state: 'no_space' })).toBe('danger')
  })
  it('表: 最後に作れた日時・次の予定・使っている大きさ・空き・試しの復元・戻せる世代', () => {
    const rows = destinationFacts(status({
      last_success: { at: 'A', kind: 'auto', ok: true, name: 'backup-1.gen' },
      last_test_restore: { at: 'B', ok: true, message: '' }, latest_restorable: 'backup-1.gen', latest_restorable_at: 'C',
    }), fmt, bytes)
    const v = Object.fromEntries(rows.map((r) => [r.label, r.value]))
    expect(v['最後に作れた日時']).toBe('日時(A)（backup-1.gen）')
    expect(v['次の予定']).toBe('日時(2026-09-16T13:00:00Z)')
    expect(v['使っている大きさ']).toBe('1024B（世代 3 個）')
    expect(v['空き']).toBe('2048B')
    expect(v['最後の試しの復元']).toContain('戻せることを確かめました')
    expect(v['戻せることを確かめた世代']).toBe('backup-1.gen（日時(C)）')
  })
  it('接続されていない・自動を止めている・まだ作っていないときの表', () => {
    const v = Object.fromEntries(destinationFacts(status({ connected: false, free_bytes: -1, auto_enabled: false, state: 'disconnected' }), fmt, bytes)
      .map((r) => [r.label, r.value]))
    expect(v['使っている大きさ']).toContain('つながっていない')
    expect(v['空き']).toBe('分かりません')
    expect(v['次の予定']).toContain('止めています')
    expect(v['最後に作れた日時']).toBe('まだありません')
    expect(v['最後の試しの復元']).toBe('まだしていません')
  })
})

describe('保存先の確かめ', () => {
  it('段階の言葉', () => {
    expect(checkLevelText('ok').label).toBe('問題なし')
    expect(checkLevelText('warn').tone).toBe('orange')
    expect(checkLevelText('ng').label).toBe('使えません')
  })
  it('使えない場所は、理由だけを並べて断る', () => {
    const h = destinationCheckHeadline(check({ ok: false, tested: false, items: [item('place', 'ok'), item('forbidden', 'ng', 'OneDrive の中です')] }))
    expect(h.tone).toBe('danger')
    expect(h.lines).toEqual(['forbidden: OneDrive の中です'])
  })
  it('試して通れば、気をつけること・ドライブの直下の扱い・前のバックアップを消さないことを添える', () => {
    const h = destinationCheckHeadline(check({
      adjusted: true, existing_generations: 2, items: [item('place', 'ok'), item('same_disk', 'warn', '同じディスクです')],
    }))
    expect(h.tone).toBe('warn')
    expect(h.title).toContain('名前の付け替え')
    expect(h.lines[0]).toContain('E:\\バックアップ')
    expect(h.lines).toContain('same_disk: 同じディスクです')
    expect(h.lines[h.lines.length - 1]).toContain('消さずに')
    expect(destinationCheckHeadline(check()).tone).toBe('ok')
  })
  it('「この場所に決める」は、確かめて使える、いまと違う場所だけ', () => {
    expect(decideBlocker(null)).toContain('先に')
    expect(decideBlocker(check({ ok: false }))).toContain('使えません')
    expect(decideBlocker(check({ current: true }))).toContain('同じ場所')
    expect(decideBlocker(check())).toBe('')
  })
  it('窓を閉じた・時間が過ぎた', () => {
    expect(pickOutcomeText({ canceled: false })).toBe('')
    expect(pickOutcomeText({ canceled: true })).toContain('選ばずに閉じました')
    expect(pickOutcomeText({ canceled: true, timed_out: true })).toContain('時間が過ぎた')
    expect(pickOutcomeText({ canceled: true, message: '親機の文' })).toBe('親機の文')
  })
})
