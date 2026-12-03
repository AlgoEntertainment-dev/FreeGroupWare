/**
 * 「保存・バックアップ設定」の「バックアップの暗号化」（権限 core.setting:update）。
 *
 * 自動のバックアップ（と、復元の前の退避）を暗号化するかと、パスフレーズを決める。
 * パスフレーズは親機が封をして保存する（この画面には返らない）。入力欄は送ったら空にし、要求の状態にも入れない。
 */
import { useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { BackupProtection, BackupProtectionUpdated } from '../../api/types'
import { protectionFormCheck, protectionRows, takeSecret } from '../../api/backup'
import { Badge, ErrorBox, Notice, TextField, fieldError, formatDateTime } from '../../components/ui'
import { useConfirmPopup } from '../../components/ConfirmPopup'

interface Props {
  protection: BackupProtection
  /** パスフレーズの最短の文字数（親機が返す） */
  minLength: number
  onSaved: (message: string) => void
}

export function BackupProtectionCard({ protection, minLength, onSaved }: Props) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  // チェックを触るまでは、いまの決めを出す
  const [encryptChoice, setEncryptChoice] = useState<boolean | null>(null)
  const [pass, setPass] = useState('')
  const [pass2, setPass2] = useState('')
  // 送るパスフレーズ（送ったら空にする。要求の状態には入れない）
  const secret = useRef('')
  const secretConfirm = useRef('')

  const encrypt = encryptChoice ?? protection.encrypt
  const usable = protection.has_passphrase && protection.passphrase_readable
  const { problems, blocker } = protectionFormCheck({ encrypt, passphrase: pass, confirm: pass2 }, protection, minLength)

  const save = useMutation({
    mutationFn: (v: { encrypt: boolean }) =>
      api.put<BackupProtectionUpdated>('/api/backups/protection', {
        encrypt: v.encrypt,
        passphrase: takeSecret(secret),
        passphrase_confirm: takeSecret(secretConfirm),
      }),
    onSuccess: async (r) => {
      setEncryptChoice(null)
      onSaved(r.message)
      await queryClient.invalidateQueries({ queryKey: ['backups'] })
      await queryClient.invalidateQueries({ queryKey: ['dashboard'] })
    },
  })

  const submit = async () => {
    const changing = pass !== ''
    const ok = await confirm({
      title: 'バックアップの暗号化の決めを保存しますか？',
      message: (
        <>
          <p>
            {encrypt
              ? '自動のバックアップ（復元の前の退避も）を、パスフレーズで暗号化します。'
              : 'これからの自動のバックアップは暗号化しません。外付けの媒体に保管するときは、暗号化をおすすめします。'}
          </p>
          {changing && (
            <p>
              パスフレーズを新しくします。前のパスフレーズで作ったバックアップは、前のパスフレーズでしか開けません。
              前のパスフレーズの控えも、捨てずに残してください。
            </p>
          )}
          {encrypt && <p className="mb-0">パスフレーズを忘れると、暗号化したバックアップから戻せません。</p>}
        </>
      ),
      confirmLabel: '保存する',
      variant: 'save',
    })
    if (!ok) return
    secret.current = pass
    secretConfirm.current = pass2
    setPass('')
    setPass2('')
    save.mutate({ encrypt })
  }

  return (
    <div className="card">
      <h2>バックアップの暗号化</h2>
      <p className="text-sm text-weak">
        外付けの媒体に保管したバックアップを、なくしたり盗まれたりしても読まれないように、パスフレーズで暗号化します。
      </p>
      <table className="kv">
        <tbody>
          {protectionRows(protection, formatDateTime).map((r) => (
            <tr key={r.label}>
              <th>{r.label}</th>
              <td>{r.tone ? <Badge tone={r.tone}>{r.value}</Badge> : r.value}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {protection.problem && (
        <Notice tone={protection.encrypt && !protection.ready ? 'danger' : 'warn'} title="暗号化の決めに問題があります">
          <p>{protection.problem}</p>
          {protection.remedy && <p className="mb-0">{protection.remedy}</p>}
        </Notice>
      )}

      <h3>決めを変える</h3>
      <div className="checkbox-row">
        <input
          type="checkbox" id="backup-encrypt"
          checked={encrypt}
          onChange={(e) => setEncryptChoice(e.target.checked)}
        />
        <label htmlFor="backup-encrypt" style={{ fontWeight: 400, marginBottom: 0 }}>
          自動のバックアップを暗号化する（復元の前の退避も）
        </label>
      </div>
      <div className="form-grid">
        <TextField
          label={usable ? '新しいパスフレーズ（変えるときだけ）' : 'パスフレーズ'}
          type="password" autoComplete="new-password"
          required={encrypt && !usable}
          value={pass} onChange={setPass}
          hint={`${minLength} 文字以上。長いほど安全です。日本語も使えます。`}
          error={fieldError(save.error, 'passphrase') ?? (pass ? problems.passphrase : undefined)}
        />
        <TextField
          label="パスフレーズ（もう一度）"
          type="password" autoComplete="new-password"
          required={pass !== ''}
          value={pass2} onChange={setPass2}
          hint="打ち間違いを防ぐため、同じものをもう一度入れてください。"
          error={fieldError(save.error, 'passphrase_confirm') ?? (pass2 ? problems.passphrase_confirm : undefined)}
        />
      </div>
      <Notice tone="warn" title="パスフレーズを忘れると、暗号化したバックアップから戻せません">
        <p className="mb-0">
          紙に書いて金庫に入れるなど、パソコンとは別の場所に控えてください。親機が壊れて新しい PC へ移すときも、このパスフレーズが要ります。
        </p>
      </Notice>
      <ErrorBox error={save.error} />
      <div className="btn-row">
        <button
          type="button" className="btn btn-save"
          disabled={Boolean(blocker) || save.isPending}
          onClick={() => { void submit() }}
        >
          {save.isPending ? '保存しています…' : 'この決めを保存する'}
        </button>
        {blocker && <span className="text-sm text-weak">{blocker}</span>}
      </div>
    </div>
  )
}
