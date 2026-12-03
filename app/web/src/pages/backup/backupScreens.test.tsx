import { describe, expect, it } from 'vitest'
import type { ReactElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import type { DestinationCheck, DestinationCheckItem, DestinationStatus } from '../../api/backupDestination'
import type { RecoveryReport } from '../../api/recovery'
import type { WizardContents, WizardStep } from '../../api/restoreWizard'
import type { BackupVolumeInfo } from '../../api/types'
import { startChoices } from '../../api/storage'
import { StartChoiceList } from '../storage/StorageSetupStep'
import { DestinationCheckView, DestinationStatusView } from './BackupDestinationSection'
import { RecoveryReportView } from './RecoveryCard'
import { WizardContentsView, WizardStepList } from './RestoreWizardPage'

// 新しい画面の、大事な状態の見え方（部品を HTML にして確かめる。親機への要求はしない）。

const html = (el: ReactElement) => renderToStaticMarkup(el)
const noop = () => {}

const labels = [
  '戻す時点を選ぶ', '中身・大きさ・確かめの結果を見る', 'いまの状態を自動で保存する', '署名・暗号・ハッシュ・ウイルスの検査・データベースの整合性を確かめる',
  '新しい登録・変更を止める', '戻す（親機のアプリを起動し直したとき）', '件数・ファイル・関連するデータを比べる', 'ふつうに起動できることを確かめる',
  'いつもどおり使えるようにする', 'どこかで通らなければ、戻す前の状態に自動で戻す',
]
const steps = (states: WizardStep['state'][], details: Record<number, string> = {}): WizardStep[] =>
  labels.map((label, i) => ({ no: i + 1, key: `k${i + 1}`, label, state: states[i] ?? 'todo', detail: details[i] }))

describe('復元の案内の 10 の手順', () => {
  it('準備ができた: 1〜5 は済み、6（起動し直したとき）がいまの手順', () => {
    const out = html(<WizardStepList steps={steps(['done', 'done', 'done', 'done', 'done', 'current', 'todo', 'todo', 'todo', 'todo'],
      { 5: '親機のアプリを起動し直すと、データベースを開く前に戻します' })} />)
    expect(out.match(/restore-step done/g)).toHaveLength(5)
    expect(out).toContain('restore-step current')
    expect(out).toContain('aria-current="step"')
    expect(out).toContain('データベースを開く前に戻します')
    expect(out).toContain('10. どこかで通らなければ')
  })
  it('比べるところで通らず戻した: 7 は ✕、8 は —（進めなかった）、10（戻す前の状態に戻した）は済み', () => {
    const out = html(<WizardStepList steps={steps(['done', 'done', 'done', 'done', 'done', 'done', 'failed', 'skipped', 'done', 'done'],
      { 6: '表「customer」の件数が記録と違います' })} />)
    expect(out).toContain('restore-step failed')
    expect(out).toContain('✕')
    expect(out).toContain('—')
    expect(out).toContain('（通りませんでした）')
    expect(out).toContain('表「customer」の件数が記録と違います')
  })
  it('中身: 壊れているときは戻せないと示し、理由を並べる。戻せると確かめてあれば、そう示す', () => {
    const contents: WizardContents = {
      name: 'backup-a.gen', created_at: '2026-09-15T13:00:00Z', note: '自動', format: 'store', app_version: '1.0.0', schema_version: 42,
      size_bytes: 2048, encrypted: false, authenticity: 'verified', authenticity_message: '', ok: true, problems: [], schema_too_new: false,
      restorable: true, other_place: false, database_only: false, groups: [{ key: 'sales', label: '販売', rows: 12, tables: 3 }],
      attachments: 2, shared_documents: 3, mail_attachments: 1, blobs: 9, message: '',
    }
    const ok = html(<WizardContentsView contents={contents} />)
    expect(ok).toContain('戻せることを確かめてあります')
    expect(ok).toContain('販売')
    expect(ok).toContain('添付ファイル 2')
    const broken = html(<WizardContentsView contents={{ ...contents, ok: false, restorable: false, problems: ['塊が足りません（backup-a.gen）'] }} />)
    expect(broken).toContain('戻せません')
    expect(broken).toContain('塊が足りません')
  })
})

const volume: BackupVolumeInfo = { path: 'E:\\', root: 'E:\\', label: 'USB', serial: '1A2B', file_system: 'exFAT', kind: 'removable', external: true }
const status = (over: Partial<DestinationStatus>): DestinationStatus => ({
  dir: 'E:\\バックアップ', state: 'ok', state_label: '正常', volume, media: 'external', media_label: '取り外せる媒体', connected: true,
  same_disk: false, free_bytes: 4096, used_bytes: 1024, generations: 2, archives: 0, next_need_bytes: 10, auto_enabled: true,
  retry_when_connected: false, restorable: true, checked_at: 't', ...over,
})
const item = (key: string, level: DestinationCheckItem['level'], message: string): DestinationCheckItem => ({ key, label: key, level, message })
const check = (over: Partial<DestinationCheck>): DestinationCheck => ({
  requested: 'E:\\', path: 'E:\\バックアップ', ok: true, items: [], adjusted: false, current: false, volume, media: 'external',
  media_label: '取り外せる媒体', same_disk: false, free_bytes: 4096, need_first_bytes: 10, need_steady_bytes: 20, existing_generations: 0,
  existing_archives: 0, tested: true, checked_at: 't', ...over,
})

describe('バックアップの保存先', () => {
  it('接続されていない: 状態の印・業務は続けられること・つなぐと作り直すこと', () => {
    const out = html(<DestinationStatusView status={status({
      state: 'disconnected', state_label: '接続されていない', connected: false, free_bytes: -1, retry_when_connected: true,
      message: '保存先が見つかりません。業務はそのまま続けられます。', remedy: '保存先の媒体をつないでください。つなぐと、失敗した自動のバックアップを自動で作り直します。',
    })} />)
    expect(out).toContain('接続されていない')
    expect(out).toContain('業務はそのまま続けられます')
    expect(out).toContain('自動で作り直します')
    expect(out).toContain('つながっていないため分かりません')
  })
  it('容量不足・書き込み不可・保存中は、それぞれの印と知らせ', () => {
    expect(html(<DestinationStatusView status={status({ state: 'no_space', state_label: '容量不足', message: '空きが足りません。' })} />)).toContain('容量不足')
    expect(html(<DestinationStatusView status={status({ state: 'not_writable', state_label: '書き込み不可', message: '書き込み禁止です。' })} />)).toContain('書き込み禁止')
    const running = html(<DestinationStatusView status={status({ state: 'running', state_label: '保存中', activity: { kind: 'create', label: 'バックアップを作っています', since: 't' } })} />)
    expect(running).toContain('保存中')
    expect(running).toContain('バックアップを作っています')
  })
  it('確かめ: 使えない場所は理由と「使えません」、通った場所は試したことと、前のバックアップを消さないこと', () => {
    const ng = html(<DestinationCheckView check={check({ ok: false, tested: false, items: [item('forbidden', 'ng', 'OneDrive の中は保存先にできません。')] })} />)
    expect(ng).toContain('この場所は、バックアップの保存先にできません')
    expect(ng).toContain('使えません')
    expect(ng).toContain('OneDrive の中は保存先にできません。')
    const ok = html(<DestinationCheckView check={check({ existing_generations: 3, items: [item('write', 'ok', '試しのファイルを書きました。'), item('rename', 'ok', '名前を付け替えられます。')] })} />)
    expect(ok).toContain('名前の付け替えを確かめました')
    expect(ok).toContain('消さずにそのまま使います')
    expect(ok).toContain('問題なし')
  })
})

describe('新しい PC への復旧', () => {
  it('復旧の結果: 作り直したもの・片付けたもの・バックアップに入らないもの', () => {
    const report: RecoveryReport = {
      at: '2026-09-15T13:00:00Z', archive: 'backup-a.gen', new_pc: true, how: 'none',
      reissued: [{ key: 'parent_pc_id', label: '親機の識別子', detail: 'この PC 用に新しく作りました。' }], kept: [],
      cleared: [{ key: 'sessions', label: 'ログインのセッション', detail: '2 件を消しました。' }],
      not_in_backup: [{ key: 'lan_ca', label: '社内 LAN の HTTPS の認証局の秘密鍵', detail: 'この PC で作り直します。' }],
    }
    const out = html(<RecoveryReportView report={report} />)
    expect(out).toContain('新しい PC へ復旧しました')
    expect(out).toContain('この PC 用に作り直した')
    expect(out).toContain('親機の識別子')
    expect(out).toContain('ログインのセッション')
    expect(out).toContain('社内 LAN の HTTPS の認証局の秘密鍵')
    expect(out).not.toContain('この PC のままにしたもの')
  })
})

describe('はじめての起動のはじめ方', () => {
  it('2 つを並べる（新しく使い始める・バックアップから復旧する）。Cloud 版からの移行は出さない', () => {
    const out = html(<StartChoiceList choices={startChoices()} mode="new" onChange={noop} />)
    for (const l of ['新しく使い始める', 'バックアップから復旧する']) expect(out).toContain(l)
    expect(out).not.toContain('Cloud')
    expect(out).not.toContain('準備中')
    expect(out.match(/type="radio"/g)).toHaveLength(2)
  })
})
