/**
 * 「保存・バックアップ設定」の「ファイルの使用量」。
 *
 * - 添付ファイル・共有資料・社内メールの添付を置いている容量と、ファイルの数・置き場を出す
 * - 「置き場と記録を照らし合わせる」: 置き場の一覧と記録を照らし合わせた結果を出す（報告だけ。何も消さない・直さない）。
 *   親機が照らし合わせてよいと答えた人（can_reconcile）だけ
 */
import { useMutation, useQuery } from '@tanstack/react-query'
import { api } from '../api/client'
import type { FileStorageUsage, ReconcileItem, ReconcileReport } from '../api/fileStorage'
import { categoryLabel, humanBytes, reconcileSummary, storeKindLabel } from '../api/fileStorage'
import { ErrorBox, Loading, Notice } from '../components/ui'

export function FileStorageCard() {
  const usage = useQuery({ queryKey: ['file-storage'], queryFn: () => api.get<FileStorageUsage>('/api/file-storage') })
  const reconcile = useMutation({
    mutationFn: () => api.post<ReconcileReport>('/api/file-storage/reconcile', {}),
  })

  if (usage.isLoading) return <div className="card"><h2>ファイルの使用量</h2><Loading /></div>
  if (usage.error || !usage.data) return <div className="card"><h2>ファイルの使用量</h2><ErrorBox error={usage.error} /></div>
  const u = usage.data
  const report = reconcile.data
  const summary = report ? reconcileSummary(report) : null

  return (
    <div className="card">
      <h2>ファイルの使用量</h2>
      <p>添付ファイル・共有資料・社内メールの添付の保存に使っている容量です。業務データの場所のディスクの空きに気をつけてください。</p>
      <ErrorBox error={reconcile.error} />
      <table className="kv">
        <tbody>
          <tr>
            <th>使っている容量</th>
            <td>
              {humanBytes(u.used_bytes)}（{u.file_count.toLocaleString('ja-JP')} ファイル）
              <div className="text-sm text-weak">容量は 10 進で表しています（1 GB = 10 億バイト）。完全に消したファイルは数えません。</div>
            </td>
          </tr>
          <tr><th>置き場</th><td>{storeKindLabel(u.store_kind)}</td></tr>
        </tbody>
      </table>
      {u.can_reconcile && (
        <div className="btn-row">
          <button type="button" className="btn" onClick={() => reconcile.mutate()} disabled={reconcile.isPending}>
            {reconcile.isPending ? '照らし合わせています…' : '置き場と記録を照らし合わせる'}
          </button>
        </div>
      )}
      {report && summary && (
        <Notice tone={summary.ok ? 'ok' : 'warn'} title="照らし合わせの結果">
          <p>{summary.text}</p>
          <ReconcileList title="置き場に無いファイル（記録だけある）" items={report.missing} count={report.missing_count} />
          <ReconcileList title="記録の無いファイル（置き場だけにある）" items={report.orphans} count={report.orphan_count} />
          <ReconcileList title="大きさが記録と違うファイル" items={report.size_mismatch} count={report.size_mismatch_count} />
          <p className="text-sm text-weak mb-0">自動では消しません・直しません。</p>
        </Notice>
      )}
    </div>
  )
}

function ReconcileList({ title, items, count }: { title: string; items: ReconcileItem[] | null; count: number }) {
  if (count === 0) return null
  const list = items ?? []
  return (
    <>
      <h3>{title}（{count} 件）</h3>
      <div className="table-wrap">
        <table className="data">
          <thead>
            <tr><th>種類</th><th>年月</th><th>ファイル ID</th><th>記録の大きさ</th><th>置き場の大きさ</th></tr>
          </thead>
          <tbody>
            {list.map((it) => (
              <tr key={`${it.category}/${it.file_id}`}>
                <td>{categoryLabel(it.category)}</td>
                <td>{it.month}</td>
                <td><code>{it.file_id}</code></td>
                <td>{it.recorded_size > 0 ? humanBytes(it.recorded_size) : '—'}</td>
                <td>{it.actual_size > 0 ? humanBytes(it.actual_size) : '—'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {count > list.length && <p className="text-sm text-weak">ほか {count - list.length} 件（親機のコマンド gyomu storage-reconcile ですべて見られます）。</p>}
    </>
  )
}
