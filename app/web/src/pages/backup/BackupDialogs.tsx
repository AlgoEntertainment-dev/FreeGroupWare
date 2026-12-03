/**
 * 「保存・バックアップ設定」のダイアログ。
 *   - パスフレーズを聞く（親機が backup_passphrase を返したとき）
 *   - 中身を確かめた結果（restorable でなければ「試しの復元をする」）
 *   - 試しの復元の結果
 *   - 別の媒体へ写す
 * 戻すのは「復元の案内」（RestoreWizardPage。10 の手順）で行う。
 * どの文を出すかは api/backup.ts が決める（試していないバックアップに「復元できます」系の文を出さない）。
 */
import { useEffect } from 'react'
import type { ReactNode } from 'react'
import type { BackupCopyResult, BackupTestRestoreResult, VerifyResult } from '../../api/types'
import { authenticityText, verifyHeadline, volumeText } from '../../api/backup'
import { Badge, ErrorBox, Notice, TextField, fieldError, formatBytes, formatDateTime } from '../../components/ui'

/** ダイアログの枠（Esc・背景で閉じる。処理中は閉じない）。 */
function BackupDialog({ title, busy, wide, onClose, actions, children }: {
  title: string
  busy?: boolean
  wide?: boolean
  onClose: () => void
  actions: ReactNode
  children: ReactNode
}) {
  useEffect(() => {
    // 確認のポップアップ（ConfirmDialog）が重なっているときは、そちらが先に Esc を受け取って止める
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !busy) onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [busy, onClose])
  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label={title} onClick={() => { if (!busy) onClose() }}>
      <div className={`dialog${wide ? ' wide' : ''}`} onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        {children}
        <div className="dialog-actions">{actions}</div>
      </div>
    </div>
  )
}

function Lines({ lines }: { lines: string[] }) {
  if (lines.length === 0) return null
  return <ul>{lines.map((l, i) => <li key={i}>{l}</li>)}</ul>
}

/* ------------------------------------------------------------ パスフレーズを聞く */

export function PassphraseDialog({ op, name, value, onChange, busy, error, onCancel, onSubmit }: {
  op: 'verify' | 'test'
  name: string
  value: string
  onChange: (v: string) => void
  busy: boolean
  /** 入れたパスフレーズで断られたときの誤り（はじめて聞くときは渡さない） */
  error: unknown
  onCancel: () => void
  onSubmit: () => void
}) {
  const label = op === 'test'
    ? (busy ? '試しています…' : '試しの復元をする')
    : (busy ? '確かめています…' : '確かめる')
  return (
    <BackupDialog
      title="パスフレーズを入れてください" busy={busy} onClose={onCancel}
      actions={(
        <>
          <button type="button" className="btn" onClick={onCancel} disabled={busy}>やめる</button>
          <button type="button" className="btn btn-save" onClick={onSubmit} disabled={busy || value === ''}>{label}</button>
        </>
      )}
    >
      <p className="mono text-sm">{name}</p>
      <p>
        暗号化したバックアップです。開くためのパスフレーズが要ります。作ったときに決めたパスフレーズを入れてください。
        {op === 'test'
          ? '試しの復元は作業用の場所で行い、いまのデータには触りません。'
          : '中身を確かめるだけで、データは変わりません。'}
      </p>
      <form onSubmit={(e) => { e.preventDefault(); if (value !== '' && !busy) onSubmit() }}>
        <TextField
          label="パスフレーズ" required type="password" autoComplete="off"
          value={value} onChange={onChange}
          hint="送ったら、この欄は空にします。"
        />
      </form>
      <ErrorBox error={error} />
    </BackupDialog>
  )
}

/* ------------------------------------------------------------ 中身を確かめた結果 */

export function VerifyResultDialog({ result, canTest, busy, onTest, onClose }: {
  result: VerifyResult
  /** 試しの復元をしてよいか（権限 backup.archive:create） */
  canTest: boolean
  busy: boolean
  onTest: () => void
  onClose: () => void
}) {
  const head = verifyHeadline(result, { fmt: formatDateTime })
  const au = authenticityText(result.authenticity, { ok: result.ok })
  const m = result.manifest
  return (
    <BackupDialog
      title="バックアップの中身を確かめた結果" onClose={onClose}
      actions={(
        <>
          {canTest && result.ok && !result.restorable && (
            <button type="button" className="btn btn-save" onClick={onTest} disabled={busy}>試しの復元をする</button>
          )}
          <button type="button" className="btn" onClick={onClose}>閉じる</button>
        </>
      )}
    >
      <p className="mono text-sm">{result.name}</p>
      <Notice tone={head.tone} title={head.title}>
        <Lines lines={head.lines} />
      </Notice>
      <table className="kv">
        <tbody>
          <tr>
            <th>真正性</th>
            <td>
              <Badge tone={au.tone}>{au.label}</Badge>
              {result.authenticity_message && <div className="text-sm">{result.authenticity_message}</div>}
            </td>
          </tr>
          <tr><th>作成日時</th><td>{formatDateTime(m.created_at)}</td></tr>
          <tr><th>作成したバージョン</th><td>{m.app_version || '—'}</td></tr>
          <tr><th>種類</th><td>{m.note || '—'}{m.database_only ? '（データベースだけ）' : ''}</td></tr>
          <tr><th>データベース</th><td>{formatBytes(m.database_bytes)}（版 {m.schema_version}）</td></tr>
          <tr><th>添付ファイル</th><td>{m.attachment_count} 件（{formatBytes(m.attachment_bytes)}）</td></tr>
          <tr>
            <th>共有資料（すべての版）</th>
            <td>{m.shared_document_count ?? 0} 件（{formatBytes(m.shared_document_bytes ?? 0)}）</td>
          </tr>
          <tr><th>ファイル</th><td>{formatBytes(result.size_bytes)}{result.encrypted ? '・暗号化あり' : ''}</td></tr>
          {result.other_place && <tr><th>作った場所</th><td>別の PC・別の業務データの場所で作ったものです。</td></tr>}
          <tr><th>SHA-256</th><td className="mono text-sm">{result.sha256}</td></tr>
        </tbody>
      </table>
    </BackupDialog>
  )
}

/* ------------------------------------------------------------ 試しの復元の結果 */

export function TestRestoreResultDialog({ result, onClose }: { result: BackupTestRestoreResult; onClose: () => void }) {
  const problems = result.problems ?? []
  const steps = result.steps ?? []
  const counts = Object.entries(result.counts ?? {})
  return (
    <BackupDialog
      title="試しの復元の結果" onClose={onClose}
      actions={<button type="button" className="btn" onClick={onClose}>閉じる</button>}
    >
      <p className="mono text-sm">{result.name}</p>
      {result.ok ? (
        <Notice tone="ok" title="試しの復元で、戻せることを確かめました">
          <p className="mb-0">{result.message}</p>
        </Notice>
      ) : (
        <Notice tone="danger" title="試しの復元で問題が見つかりました">
          {problems.length > 0 ? <Lines lines={problems} /> : <p className="mb-0">{result.message}</p>}
        </Notice>
      )}
      <p className="text-sm text-weak">作業用の場所へ戻して確かめました。いまのデータには触っていません。</p>
      <table className="kv">
        <tbody>
          <tr><th>確かめた日時</th><td>{formatDateTime(result.at)}</td></tr>
          <tr>
            <th>データベースの版</th>
            <td>
              {result.schema_version}
              {result.ok && result.migrated_to > 0 && result.migrated_to !== result.schema_version
                ? `（このアプリの版 ${result.migrated_to} まで移して確かめました）` : ''}
            </td>
          </tr>
          <tr><th>添付ファイル</th><td>{result.database_only ? '戻しません（データベースだけ）' : `${result.attachments} 件`}</td></tr>
          <tr><th>共有資料</th><td>{result.database_only ? '戻しません（データベースだけ）' : `${result.shared_documents} 件`}</td></tr>
        </tbody>
      </table>
      {steps.length > 0 && (
        <>
          <h3>確かめたこと</h3>
          <ol className="text-sm">{steps.map((s, i) => <li key={i}>{s}</li>)}</ol>
        </>
      )}
      {counts.length > 0 && (
        <details>
          <summary>表ごとの件数</summary>
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>表</th><th className="num">件数</th></tr></thead>
              <tbody>
                {counts.map(([table, n]) => (
                  <tr key={table}><td className="mono text-sm">{table}</td><td className="num">{n}</td></tr>
                ))}
              </tbody>
            </table>
          </div>
        </details>
      )}
    </BackupDialog>
  )
}

/* ------------------------------------------------------------ 別の媒体へ写す */

export function CopyDialog({ name, dest, onDest, busy, error, result, onSubmit, onClose }: {
  name: string
  dest: string
  onDest: (v: string) => void
  busy: boolean
  error: unknown
  result: BackupCopyResult | null
  onSubmit: () => void
  onClose: () => void
}) {
  return (
    <BackupDialog
      title="別の媒体へ写す" busy={busy} onClose={onClose}
      actions={result ? (
        <button type="button" className="btn" onClick={onClose}>閉じる</button>
      ) : (
        <>
          <button type="button" className="btn" onClick={onClose} disabled={busy}>やめる</button>
          <button type="button" className="btn btn-save" onClick={onSubmit} disabled={busy || dest.trim() === ''}>
            {busy ? '写しています…' : '写す'}
          </button>
        </>
      )}
    >
      <p className="mono text-sm">{name}</p>
      {result ? (
        <>
          <Notice tone="ok" title="写しました">
            <p className="mb-0">{result.message}</p>
          </Notice>
          {result.warning && (
            <Notice tone="warn" title="注意があります">
              <p className="mb-0">{result.warning}</p>
            </Notice>
          )}
          <table className="kv">
            <tbody>
              <tr><th>写した先</th><td className="mono">{result.dir}</td></tr>
              <tr><th>媒体</th><td>{volumeText(result.volume)}</td></tr>
              <tr><th>SHA-256</th><td className="mono text-sm">{result.sha256}</td></tr>
            </tbody>
          </table>
          <p className="text-sm mb-0">写し終えたら、媒体を取り外して、親機から離れた場所に保管してください。</p>
        </>
      ) : (
        <>
          <p>
            外付けの SSD・HDD・USB メモリなどをつないでから、写す先のフォルダを入れてください。
            写したあと、読み戻して中身が同じか（SHA-256）を確かめます。
          </p>
          <form onSubmit={(e) => { e.preventDefault(); if (dest.trim() !== '' && !busy) onSubmit() }}>
            <TextField
              label="写す先のフォルダ" required
              value={dest} onChange={onDest}
              placeholder="例）E:\バックアップ"
              hint="ドライブ名から始まる場所を入れてください。いまの保存先とは別の媒体にしてください。"
              error={fieldError(error, 'dest_dir')}
            />
          </form>
          <ErrorBox error={error} />
        </>
      )}
    </BackupDialog>
  )
}
