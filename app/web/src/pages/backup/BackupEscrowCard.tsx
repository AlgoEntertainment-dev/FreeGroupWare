/**
 * 「保存・バックアップ設定」の「復旧の合言葉（台の外の保管）」。
 *
 * バックアップを暗号化している会社の合言葉は、**この台の中でしか開けない形**で封じてあります。
 * 台を丸ごと失うと、封じた控えも一緒に失うため、**台の外にも保管していないと、控えがあっても戻せません**。
 *
 * この画面は 2 つのことをします。
 *   1. 台の外に保管してあるか（無い・古いままなら、赤い注意を出す）
 *   2. 取り出す（**復元できる人だけ**・**直前の再認証**・**操作の記録**。合言葉は記録にもログにも残しません）
 *
 * 取り出した合言葉は、この画面に 1 度だけ出します（閉じると消えます。控えは残しません）。
 */
import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { BackupEscrow, BackupSecretExport } from '../../api/types'
import { isReauthRequired } from '../../api/reauth'
import { ReauthDialog } from '../../components/ReauthDialog'
import { Badge, ErrorBox, Notice, TextField, formatDateTime } from '../../components/ui'

interface Props {
  escrow: BackupEscrow
  /** 復旧の合言葉を取り出せる人か（backup.archive:restore） */
  canExport: boolean
  onSaved: (message: string) => void
}

/** 台の外の保管のようすを、注意の色にする。 */
function escrowTone(e: BackupEscrow): 'ok' | 'warn' | 'danger' {
  if (e.at_risk) return 'danger'
  return e.state === 'ok' ? 'ok' : 'warn'
}

/** 同じようすを、印（Badge）の色にする。 */
function escrowBadge(e: BackupEscrow): 'green' | 'orange' | 'red' {
  if (e.at_risk) return 'red'
  return e.state === 'ok' ? 'green' : 'orange'
}

export function BackupEscrowCard({ escrow, canExport, onSaved }: Props) {
  const queryClient = useQueryClient()
  const [reason, setReason] = useState('')
  const [where, setWhere] = useState('')
  const [asking, setAsking] = useState(false)
  const [shown, setShown] = useState<BackupSecretExport | null>(null)

  const exportSecret = useMutation({
    mutationFn: () =>
      api.post<BackupSecretExport>('/api/backups/recovery-secret', { reason, where, confirm: true }),
    onSuccess: async (res) => {
      setShown(res)
      setReason('')
      setWhere('')
      onSaved('復旧の合言葉を取り出しました（誰が・いつ・どの会社の・何を取り出したかを、操作履歴に残しました）。')
      await queryClient.invalidateQueries({ queryKey: ['backups'] })
    },
    onError: (err) => { if (isReauthRequired(err)) setAsking(true) },
  })

  // 暗号化していない会社には、台の外に置く合言葉がありません（この画面は出しません）
  if (!escrow.required) return null

  return (
    <div className="card">
      <h2>復旧の合言葉（台の外の保管）</h2>
      <p className="text-sm text-weak">
        バックアップの暗号の合言葉は、<strong>この台の中でしか開けない形</strong>で保存しています。
        台が丸ごと使えなくなると、この控えも一緒に失うため、
        <strong>台の外にも保管していないと、バックアップがあっても戻せません</strong>。
      </p>
      <table className="kv">
        <tbody>
          <tr>
            <th>いまの状態</th>
            <td><Badge tone={escrowBadge(escrow)}>{escrow.label}</Badge></td>
          </tr>
          {escrow.at && (
            <tr>
              <th>最後に取り出した日時</th>
              <td>{formatDateTime(escrow.at)}{escrow.by && `（${escrow.by}）`}{escrow.where && ` → ${escrow.where}`}</td>
            </tr>
          )}
          {escrow.passphrase_set_at && (
            <tr><th>いまの合言葉を決めた日時</th><td>{formatDateTime(escrow.passphrase_set_at)}</td></tr>
          )}
        </tbody>
      </table>
      {escrow.message && (
        <Notice tone={escrowTone(escrow)} title={escrow.at_risk ? 'このままでは、台を失うと戻せません' : undefined}>
          <p className={escrow.remedy ? '' : 'mb-0'}>{escrow.message}</p>
          {escrow.remedy && <p className="mb-0">{escrow.remedy}</p>}
        </Notice>
      )}

      {shown && (
        <Notice tone="warn" title="取り出した合言葉（この画面を閉じると、もう出せません）">
          <p>
            <code style={{ fontSize: '1.1em', userSelect: 'all' }}>{shown.passphrase}</code>
          </p>
          <p className="mb-0">{shown.note}</p>
        </Notice>
      )}

      {canExport && (
        <>
          <h3>台の外へ取り出す</h3>
          <p className="text-sm text-weak">
            取り出すと、<strong>誰が・いつ・どの会社の・何を</strong>取り出したかを操作履歴に残します
            （<strong>合言葉そのものは、記録にもログにも残しません</strong>）。取り出すときは、パスワードをもう一度入れて本人を確かめます。
          </p>
          <div className="form-grid">
            <TextField
              label="取り出す理由" required value={reason} onChange={setReason}
              hint="例: 金庫へ保管する・復旧の練習・別の台へ移す（記録に残ります）"
            />
            <TextField
              label="どこへ保管しますか" value={where} onChange={setWhere}
              hint="例: 本社の金庫（記録に残ります。接続先・鍵は書かないでください）"
            />
          </div>
          <ErrorBox error={exportSecret.error} />
          <div className="btn-row">
            <button
              type="button" className="btn"
              disabled={reason.trim() === '' || exportSecret.isPending}
              onClick={() => exportSecret.mutate()}
            >
              {exportSecret.isPending ? '取り出しています…' : '復旧の合言葉を取り出す'}
            </button>
          </div>
        </>
      )}

      {asking && (
        <ReauthDialog
          description="合言葉を台の外へ取り出すときは、本人であることを確かめます（5 分のあいだ有効）。"
          onDone={() => { setAsking(false); exportSecret.mutate() }}
          onCancel={() => setAsking(false)}
        />
      )}
    </div>
  )
}
