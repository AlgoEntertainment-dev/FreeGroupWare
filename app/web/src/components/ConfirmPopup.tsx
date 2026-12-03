/**
 * 確認のポップアップ（削除・取消などの消す操作と、変更の保存の前に必ず出す）。
 *
 *   const confirm = useConfirmPopup()
 *   if (await confirm({ title: 'この〇〇を削除しますか？', message: …, confirmLabel: '削除する' })) remove.mutate(id)
 *
 * - ボタンには操作名を書く（「はい／いいえ」にしない）。キャンセル・Esc・背景を押したときは何もしない
 * - 表示は ConfirmDialog と同じ（画面の上に重ねる。ほかのダイアログの上にも出る）
 */
import { createContext, useCallback, useContext, useState } from 'react'
import type { ReactNode } from 'react'
import { ConfirmDialog } from './ui'

export interface ConfirmOptions {
  title: string
  /** 何が起きるかの説明。取り消せない操作はその旨を書く */
  message?: ReactNode
  confirmLabel: string
  /** danger: 消す操作（赤いボタン・既定）。save: 変更の保存。approve・submit: 確定・申請 */
  variant?: 'danger' | 'save' | 'approve' | 'submit'
}

type Ask = (options: ConfirmOptions) => Promise<boolean>

const ConfirmContext = createContext<Ask | null>(null)

export function ConfirmPopupProvider({ children }: { children: ReactNode }) {
  const [pending, setPending] = useState<(ConfirmOptions & { resolve: (ok: boolean) => void }) | null>(null)
  const ask = useCallback<Ask>((options) => new Promise<boolean>((resolve) => {
    // 前の確認が残っていたら、キャンセルとして終える（二重に開かない）
    setPending((cur) => {
      cur?.resolve(false)
      return { ...options, resolve }
    })
  }), [])
  const close = (ok: boolean) => {
    pending?.resolve(ok)
    setPending(null)
  }
  return (
    <ConfirmContext.Provider value={ask}>
      {children}
      {pending && (
        <ConfirmDialog
          title={pending.title} message={pending.message ?? null} confirmLabel={pending.confirmLabel}
          variant={pending.variant ?? 'danger'} onConfirm={() => close(true)} onCancel={() => close(false)}
        />
      )}
    </ConfirmContext.Provider>
  )
}

/** 確認のポップアップを出す関数（OK なら true）。 */
export function useConfirmPopup(): Ask {
  const ask = useContext(ConfirmContext)
  if (!ask) throw new Error('ConfirmPopupProvider の中で使ってください')
  return ask
}
