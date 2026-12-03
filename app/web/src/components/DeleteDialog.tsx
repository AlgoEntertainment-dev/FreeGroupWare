/**
 * 削除の確かめのダイアログ（どの画面の「削除」にも使う）。
 *
 *   {deleting && (
 *     <DeleteDialog kind="customer" id={c.id} label={c.name} path={`/api/customers/${c.id}`}
 *       onCancel={() => setDeleting(false)} onDeleted={(_res, msg) => after.go('/customers', { saved: msg })} />
 *   )}
 *
 * - 開くと、親機が「削除できるか」を本当の削除と同じ道で確かめ、影響するもの（関連データの件数・例）を返す
 * - 削除できないとき（確定済み・関連データがある など）は、理由と代わりの手続きを出す（削除のボタンは出さない）
 * - 削除の理由（任意）を入れられる。削除すると、ごみ箱に入り、決めた日数のあいだ戻せる
 * - 削除のあと、その場で「元に戻す」を押せる（自分で削除したものは、ごみ箱を見る権限が無くても戻せる）。
 *   「閉じる」で onDeleted を呼ぶ（画面は一覧へ戻る・一覧を読み直す）
 * - 確かめられなかったとき（通信の失敗など）も、削除は試せる（決まりは親機が必ず確かめる）
 */
import { useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { api } from '../api/client'
import type { DeleteResult, TrashAlternative, TrashRelated } from '../api/trash'
import { deleteMessage, effectLabel, trashApi } from '../api/trash'
import { Badge, ErrorBox, Loading, Notice, TextAreaField, fieldError, formatDateTime } from './ui'

interface Props {
  /** 種類（サーバーの種類の決まりの鍵。例: customer・employee・document） */
  kind: string
  id: number
  /** 画面に出す名前 */
  label: string
  /** 削除の経路（DELETE）。版つきの記録は ?version= を付ける */
  path: string
  title?: string
  /** 画面ごとの補足 */
  note?: ReactNode
  confirmLabel?: string
  onCancel: () => void
  /** 削除して「閉じる」を押したら呼ぶ（message は、ごみ箱に入れたこと・戻せる期間を添えた文） */
  onDeleted: (result: DeleteResult, message: string) => void | Promise<void>
}

export function DeleteDialog({ kind, id, label, path, title, note, confirmLabel = 'ごみ箱に入れる', onCancel, onDeleted }: Props) {
  const check = useQuery({
    queryKey: ['trash-check', kind, id],
    queryFn: () => trashApi.check(kind, id),
    staleTime: 0,
    gcTime: 0,
    retry: false,
  })
  const [reason, setReason] = useState('')
  const [done, setDone] = useState<DeleteResult | null>(null)
  const remove = useMutation({
    mutationFn: () => api.del<DeleteResult>(path, undefined, reason.trim() ? { reason: reason.trim() } : undefined),
    onSuccess: (res) => setDone(res),
  })
  const undo = useMutation({
    mutationFn: (trashId: number) => trashApi.restore(trashId),
    onSuccess: () => onCancel(),
  })
  const message = done ? deleteMessage(done, `${label}を削除しました。`) : ''
  const busy = remove.isPending || undo.isPending
  const close = () => {
    if (busy) return
    if (done) void onDeleted(done, message)
    else onCancel()
  }

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.stopImmediatePropagation()
      close()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  })

  const c = check.data
  // 確かめられなかったときも、削除は試せる（親機が決まりを確かめて、断るときは理由を返す）
  const canTry = c ? c.can_delete : Boolean(check.error)
  const heading = title ?? `${c?.kind_label ? `${c.kind_label}「${label}」` : `「${label}」`}を削除しますか？`

  if (done) {
    return (
      <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label="削除しました" onClick={(e) => { e.stopPropagation(); close() }}>
        <div className="dialog delete-dialog" onClick={(e) => e.stopPropagation()}>
          <h2>削除しました</h2>
          <Notice tone="ok"><p className="mb-0">{message}</p></Notice>
          {done.trash && (
            <p className="text-sm text-weak">
              間違えたときは、下の「元に戻す」を押してください。あとからは、管理者が「管理」→「ごみ箱」から戻せます。
            </p>
          )}
          <ErrorBox error={undo.error} />
          <div className="dialog-actions">
            {done.trash && (
              <button type="button" className="btn" disabled={busy} onClick={() => done.trash && undo.mutate(done.trash.id)}>
                {undo.isPending ? '戻しています…' : '元に戻す'}
              </button>
            )}
            <button type="button" className="btn btn-save" disabled={busy} onClick={close}>閉じる</button>
          </div>
        </div>
      </div>
    )
  }

  return (
    // ほかのダイアログ（工程・予定・資料）の中から開くことがある。背景を押しても、下のダイアログは閉じない
    <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label={heading} onClick={(e) => { e.stopPropagation(); close() }}>
      <div className="dialog delete-dialog" onClick={(e) => e.stopPropagation()}>
        <h2>{heading}</h2>
        {check.isLoading && <Loading label="削除できるかを確かめています…" />}
        {check.error ? (
          <Notice tone="warn" title="削除できるかを確かめられませんでした">
            <p className="mb-0">このまま削除を試せます。削除できないときは、親機が理由を出します。</p>
          </Notice>
        ) : null}

        {c && !c.can_delete && (
          <Notice tone="warn" title={c.class === 'trash' ? '削除できません' : `${c.class_label}で扱う記録です`}>
            <p className={c.remedy ? undefined : 'mb-0'}>{c.reason || 'この記録は削除できません。'}</p>
            {c.remedy && <p className="mb-0">{c.remedy}</p>}
          </Notice>
        )}
        {c && !c.can_delete && c.alternatives.length > 0 && <Alternatives alternatives={c.alternatives} onGo={onCancel} />}
        {c && <RelatedList related={c.related} />}

        {canTry && (
          <>
            {note}
            {c?.can_delete && (
              <p>
                ごみ箱に入れます。{c.retention_days} 日のあいだ
                {c.restore_until ? `（${formatDateTime(c.restore_until)} まで）` : ''}、ごみ箱から戻せます。
                期間を過ぎると、毎日の片付けで完全に消えます。
              </p>
            )}
            <TextAreaField
              label="削除の理由（任意）" value={reason} onChange={setReason} rows={2}
              hint="200 文字まで。ごみ箱と操作履歴に残ります。" error={fieldError(remove.error, 'reason')}
            />
          </>
        )}
        <ErrorBox error={remove.error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onCancel} disabled={busy}>
            {c && !c.can_delete ? '閉じる' : 'キャンセル'}
          </button>
          {canTry && (
            <button type="button" className="btn btn-danger" onClick={() => remove.mutate()} disabled={busy || check.isLoading}>
              {remove.isPending ? '削除しています…' : confirmLabel}
            </button>
          )}
        </div>
      </div>
    </div>
  )
}

/** 影響するもの（関連データの種類・件数・例と、どうなるか）。 */
export function RelatedList({ related, title = '影響するもの' }: { related: TrashRelated[]; title?: string }) {
  const shown = related.filter((r) => r.count > 0)
  if (shown.length === 0) return null
  return (
    <div className="delete-related">
      <h3>{title}</h3>
      <ul>
        {shown.map((r) => {
          const examples = r.examples ?? []
          return (
            <li key={r.label}>
              <strong>{r.label}</strong>: {r.count.toLocaleString('ja-JP')} 件
              {examples.length > 0 && `（${examples.join('、')}${r.count > examples.length ? ' など' : ''}）`}{' '}
              {effectLabel(r.effect) && (
                <Badge tone={r.effect === 'blocks' ? 'red' : r.effect === 'together' || r.effect === 'purged' ? 'orange' : 'gray'}>
                  {effectLabel(r.effect)}
                </Badge>
              )}
              {r.note && <div className="text-sm text-weak">{r.note}</div>}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

/** 削除の代わりの手続き（取消・無効化・訂正 など）。 */
function Alternatives({ alternatives, onGo }: { alternatives: TrashAlternative[]; onGo: () => void }) {
  return (
    <div className="delete-alternatives">
      <h3>代わりの手続き</h3>
      <ul>
        {alternatives.map((a) => (
          <li key={a.label}>
            {a.path ? <Link to={a.path} onClick={onGo}>{a.label}</Link> : <strong>{a.label}</strong>}
            {a.description && <div className="text-sm text-weak">{a.description}</div>}
          </li>
        ))}
      </ul>
    </div>
  )
}
