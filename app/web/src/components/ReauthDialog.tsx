/**
 * 再認証（パスワードをもう一度入れて、本人であることを確かめる）。
 *
 *   {reauth && <ReauthDialog onDone={() => { setReauth(false); retry() }} onCancel={() => setReauth(false)} />}
 *
 * - 完全削除・会社のデータの全消去の直前に出す。確かめると、そのログインだけ 5 分のあいだ続けて操作できる
 * - パスワードは、この部品の中だけに持ち、送ったらすぐ消す（画面の状態・問い合わせの控え・記録・ログに残さない）
 * - 何度も間違えると、ログインと同じく、しばらくロックされる
 */
import { useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { reauthApi } from '../api/reauth'
import { ErrorBox, TextField } from './ui'

/** パスワードを確かめる入力（ダイアログにも、全消去の手順の中にも置ける）。 */
export function ReauthForm({ onDone, onCancel, submitLabel = '確かめる', cancelLabel = 'キャンセル' }: {
  onDone: () => void
  onCancel?: () => void
  submitLabel?: string
  cancelLabel?: string
}) {
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const submit = async () => {
    if (!password || busy) return
    const pw = password
    // 送る前に入力を消す（パスワードを画面の状態に残さない）
    setPassword('')
    setBusy(true)
    setError(null)
    try {
      await reauthApi.confirm(pw)
      setBusy(false)
      onDone()
    } catch (err) {
      setBusy(false)
      setError(err)
    }
  }

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault()
        void submit()
      }}
    >
      <TextField
        label="いまログインしている方のパスワード" type="password" required value={password} onChange={setPassword}
        autoComplete="current-password" hint="何度も間違えると、ログインもしばらくできなくなります。"
      />
      <ErrorBox error={error} />
      <div className="dialog-actions">
        {onCancel && (
          <button type="button" className="btn" onClick={onCancel} disabled={busy}>
            {cancelLabel}
          </button>
        )}
        <button type="submit" className="btn btn-save" disabled={!password || busy}>
          {busy ? '確かめています…' : submitLabel}
        </button>
      </div>
    </form>
  )
}

/** 再認証のダイアログ。 */
export function ReauthDialog({ title = 'パスワードをもう一度入れてください', description, onDone, onCancel }: {
  title?: string
  description?: ReactNode
  onDone: () => void
  onCancel: () => void
}) {
  useEffect(() => {
    // ほかのダイアログ（完全削除の確かめ）の上に重なる。Esc はこのダイアログだけを閉じる
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.stopImmediatePropagation()
      onCancel()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [onCancel])

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label={title} onClick={(e) => { e.stopPropagation(); onCancel() }}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        {description ?? (
          <p>
            取り消せない操作のため、いまログインしている方のパスワードで、本人であることを確かめます。
            確かめると、5 分のあいだ続けて操作できます。
          </p>
        )}
        <ReauthForm onDone={onDone} onCancel={onCancel} />
      </div>
    </div>
  )
}
