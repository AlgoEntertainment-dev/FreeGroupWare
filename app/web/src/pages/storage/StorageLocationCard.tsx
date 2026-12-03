/**
 * 「設定」の「保存・バックアップ設定」の、業務データの保存場所。
 *
 * いまの保存場所・中の場所・大きさ・空き容量・最後に移した結果を見せる。
 * 別の内蔵ドライブのフォルダへ移す予約ができる（移すのは次の起動。親機が止まった状態で写し、件数と SHA-256 で確かめてから切り替え、
 * 新しい場所で起動できなければ元の場所に戻す。元の場所のデータは消さない）。
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api } from '../../api/client'
import type { StorageCheckResult, StorageView } from '../../api/storage'
import { humanBytes } from '../../api/storage'
import { useSession } from '../../app/SessionContext'
import { ErrorBox, Loading, Notice, TextField, formatDateTime } from '../../components/ui'
import { MoreDetails } from '../../components/form'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { StorageCheckList } from './StorageCheckList'

export function StorageLocationCard() {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const canMove = session.can('backup.archive:restore')

  const view = useQuery({ queryKey: ['storage'], queryFn: () => api.get<StorageView>('/api/storage') })
  const [target, setTarget] = useState('')
  const [checked, setChecked] = useState<{ path: string; result: StorageCheckResult } | null>(null)
  const [message, setMessage] = useState('')

  const path = target.trim()
  // 確かめたあとで場所を変えたら、前の確かめの結果は使わない
  const result = checked && checked.path === path ? checked.result : null

  const check = useMutation({
    mutationFn: (p: string) => api.post<StorageCheckResult>('/api/storage/check', { path: p }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: (r, p) => setChecked({ path: p, result: r }),
  })
  const move = useMutation({
    mutationFn: (p: string) => api.post<{ message: string }>('/api/storage/move', { path: p, confirm: true }, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async (r) => {
      setMessage(r.message)
      setChecked(null)
      setTarget('')
      await queryClient.invalidateQueries({ queryKey: ['storage'] })
    },
  })
  const cancel = useMutation({
    mutationFn: () => api.del('/api/storage/move'),
    onSuccess: async () => {
      setMessage('移す予約を取り消しました。')
      await queryClient.invalidateQueries({ queryKey: ['storage'] })
    },
  })

  const d = view.data
  return (
    <div className="card">
      <h2>業務データの保存場所</h2>
      <p className="text-sm text-weak">
        データベース・添付ファイル・共有資料・バックアップを置いている場所です。プログラムとは別の場所に置いているため、
        アプリを入れ直したり新しい版にしたりしても、業務データはそのまま残ります。
      </p>
      {message && <Notice tone="ok"><p className="mb-0" style={{ whiteSpace: 'pre-line' }}>{message}</p></Notice>}
      <ErrorBox error={view.error} />
      {view.isLoading && <Loading />}
      {d && (
        <>
          <div className="table-wrap">
            <table className="data storage-paths">
              <tbody>
                <tr><th>保存場所</th><td className="mono">{d.root}</td></tr>
                <tr><th>データベース</th><td className="mono">{d.paths.database}</td></tr>
                <tr><th>添付ファイル</th><td className="mono">{d.paths.attachments}</td></tr>
                <tr><th>共有資料</th><td className="mono">{d.paths.shared_documents}</td></tr>
                <tr><th>バックアップ</th><td className="mono">{d.backup_dir || d.paths.backups}</td></tr>
                <tr>
                  <th>大きさ</th>
                  <td>
                    {humanBytes(d.used_bytes)}
                    {d.free_bytes !== undefined ? `（このドライブの空き ${humanBytes(d.free_bytes)}）` : ''}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          {d.layout === 'legacy' && (
            <p className="text-sm text-weak">
              前の版で使いはじめた保存場所を、そのまま使っています。移すと、新しい並び（database・attachments・shared-documents・backups）になります。
            </p>
          )}
          {!d.managed && d.reason && <Notice tone="info"><p className="mb-0">{d.reason}</p></Notice>}
          {d.pending_move && (
            <Notice tone="warn" title="保存場所を移す予約があります">
              <p>
                次にアプリを起動したときに、<span className="mono">{d.pending_move.to}</span> へ移します
                {d.pending_move.requested_by ? `（予約した人: ${d.pending_move.requested_by}）` : ''}。
              </p>
              <p>アプリを起動し直してください（通知領域（タスクバーの右下）のアプリのアイコンを右クリックして「起動し直す」）。移している間は使えません。移したあとも、元の場所のデータは残します。</p>
              <ErrorBox error={cancel.error} />
              {canMove && (
                <p className="mb-0">
                  <button type="button" className="btn btn-sm" disabled={cancel.isPending} onClick={() => cancel.mutate()}>
                    予約を取り消す
                  </button>
                </p>
              )}
            </Notice>
          )}
          {d.last_move && (
            <Notice
              tone={d.last_move.ok ? 'ok' : 'danger'}
              title={d.last_move.ok ? '最後に保存場所を移した結果: 移しました' : '最後に保存場所を移した結果: 移せませんでした'}
            >
              <p>{d.last_move.message}</p>
              {d.last_move.finished_at && <p className="text-sm">{formatDateTime(d.last_move.finished_at)}</p>}
              {d.last_move.steps.length > 0 && (
                <details>
                  <summary>手順の記録</summary>
                  <ul className="mb-0">{d.last_move.steps.map((s, i) => <li key={i}>{s}</li>)}</ul>
                </details>
              )}
            </Notice>
          )}
          {d.managed && canMove && !d.pending_move && (
            <MoreDetails label="別の場所へ移す">
              <p className="text-sm">
                移す先は、この PC の内蔵ドライブの、新しいフォルダか空のフォルダにしてください。OneDrive・ネットワークドライブ・共有フォルダ・
                USB メモリなどの取り外せるドライブ・一時フォルダ・Windows のフォルダには置けません。空き容量は、いまの業務データの 2 倍が要ります。
              </p>
              <ol className="text-sm">
                <li>移す先を確かめて、予約します（ここではまだ移しません）。</li>
                <li>アプリを起動し直すと（通知領域（タスクバーの右下）のアプリのアイコンを右クリックして「起動し直す」）、データベースを開く前に、止まった状態で写します。</li>
                <li>表ごとの件数と、ファイルごとの SHA-256 で、同じか確かめてから切り替えます。</li>
                <li>新しい場所で起動できなければ、元の場所に戻して起動します。元の場所のデータは消しません。</li>
              </ol>
              <TextField label="移す先（フォルダ）" value={target} onChange={setTarget} placeholder="例）D:\業務データ" />
              <div className="btn-row">
                <button type="button" className="btn" disabled={!path || check.isPending} onClick={() => check.mutate(path)}>
                  {check.isPending ? '確かめています…' : '移す先を確かめる'}
                </button>
              </div>
              <ErrorBox error={check.error} />
              {result && <StorageCheckList result={result} />}
              <ErrorBox error={move.error} />
              {result?.ok && (
                <div className="btn-row">
                  <button
                    type="button" className="btn btn-save" disabled={move.isPending}
                    onClick={async () => {
                      const to = result.path
                      const ok = await confirm({
                        title: '業務データの保存場所を移す予約をしますか？',
                        message: (
                          <>
                            <p><span className="mono">{d.root}</span> から <span className="mono">{to}</span> へ移します。</p>
                            <p>
                              予約したあと、アプリを起動し直してください（通知領域（タスクバーの右下）のアプリのアイコンを右クリックして「起動し直す」）。移している間は使えません。
                              新しい場所で起動できなければ、元の場所に戻します。
                            </p>
                          </>
                        ),
                        confirmLabel: '移す予約をする', variant: 'save',
                      })
                      if (ok) move.mutate(to)
                    }}
                  >
                    {move.isPending ? '予約しています…' : '次の起動でこの場所へ移す'}
                  </button>
                </div>
              )}
            </MoreDetails>
          )}
        </>
      )}
    </div>
  )
}
