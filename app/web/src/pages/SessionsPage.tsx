/**
 * ログイン中の端末（セッション・端末管理）。
 *
 * - 本人は、自分がログインしたままの端末（パソコン・スマートフォン）を見て、解除できる
 * - 「いま使っている端末以外を解除する」を押すと、なくした端末・人に貸した端末を、自分は出ないまま追い出せる
 * - 管理者は、ユーザーの画面から ?user=ID で開き、その人のログインをすべて解除できる（辞めた人・端末の紛失）
 * - 狭い画面（スマートフォン）では、表が 1 台ずつのカードに変わる
 */
import { useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { useSession } from '../app/SessionContext'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { Badge, DataCards, EmptyState, ErrorBox, Loading, Notice, formatDateTime } from '../components/ui'

interface DeviceSession {
  id: number
  /** 端末の名前（例「iPhone の Safari」）。サーバーが決まった言葉に当てはめて返す */
  device: string
  /** つないできた場所（社内 LAN なら社内の番号、社外からなら VPN・回線の番号） */
  ip: string
  created_at: string
  last_seen_at: string
  expires_at: string
  /** いま見ている画面のログインか */
  current: boolean
}

export function SessionsPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [params] = useSearchParams()

  // 管理者が、ほかの人の端末を見るとき（ユーザーの画面から開く）
  const targetId = Number(params.get('user') || 0)
  const forOther = targetId > 0 && targetId !== session.user?.id
  const canManageUsers = session.can('core.user:update')

  const listPath = forOther ? `/api/users/${targetId}/sessions` : '/api/me/sessions'
  const queryKey = ['sessions', forOther ? targetId : 'me']

  const list = useQuery({
    queryKey,
    queryFn: () => api.get<{ items: DeviceSession[] }>(listPath),
  })

  // 相手の名前（管理者の画面から開いたとき）。ログイン ID などは URL に載せない
  const users = useQuery({
    queryKey: ['users', 'for-sessions'],
    queryFn: () => api.get<{ items: { id: number; display_name: string }[] }>('/api/users'),
    enabled: forOther,
    staleTime: 60_000,
  })
  const targetName = users.data?.items.find((u) => u.id === targetId)?.display_name ?? ''

  const revokeOne = useMutation({
    mutationFn: (id: number) => api.del(`/api/me/sessions/${id}`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey }),
  })
  const revokeOthers = useMutation({
    mutationFn: () => api.post<{ message: string }>('/api/me/sessions/revoke-others'),
    onSuccess: () => queryClient.invalidateQueries({ queryKey }),
  })
  const revokeAllOf = useMutation({
    mutationFn: () => api.del<{ message: string }>(`/api/users/${targetId}/sessions`),
    onSuccess: () => queryClient.invalidateQueries({ queryKey }),
  })

  const items = list.data?.items ?? []
  const others = items.filter((s) => !s.current).length

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{forOther ? `${targetName || 'この利用者'} さんのログイン中の端末` : 'ログイン中の端末'}</h1>
          <p className="page-description">
            {forOther
              ? 'この人がログインしたままになっている端末です。端末をなくしたとき・辞めた人のときは、すべて解除してください。'
              : 'あなたがログインしたままになっているパソコン・スマートフォンです。見覚えのない端末があれば、解除してからパスワードを変更してください。'}
          </p>
        </div>
      </div>

      <ErrorBox error={list.error} />
      <ErrorBox error={revokeOne.error} />
      <ErrorBox error={revokeOthers.error} />
      <ErrorBox error={revokeAllOf.error} />

      {revokeOthers.isSuccess && (
        <Notice tone="ok" title="解除しました">
          <p className="mb-0">{revokeOthers.data?.message}</p>
        </Notice>
      )}
      {revokeAllOf.isSuccess && (
        <Notice tone="ok" title="解除しました">
          <p className="mb-0">{revokeAllOf.data?.message}</p>
        </Notice>
      )}

      <div className="card">
        {list.isLoading ? (
          <Loading />
        ) : items.length === 0 ? (
          <EmptyState icon="📱" title="ログイン中の端末はありません" />
        ) : (
          <DataCards more>
            <table className="data cards">
              <thead>
                <tr>
                  <th>端末</th>
                  <th>つないだ場所</th>
                  <th>最後に使った日時</th>
                  <th>ログインした日時</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {items.map((s) => (
                  <tr key={s.id}>
                    <td className="cell-main" data-label="端末">
                      {s.device}
                      {s.current && <> <Badge tone="green">いま使っている端末</Badge></>}
                    </td>
                    <td className="mono text-sm" data-label="つないだ場所">{s.ip || '—'}</td>
                    <td className="text-sm" data-label="最後に使った日時">{formatDateTime(s.last_seen_at)}</td>
                    <td className="text-sm cell-more" data-label="ログインした日時">{formatDateTime(s.created_at)}</td>
                    <td className="actions">
                      {!forOther && !s.current && (
                        <button
                          type="button"
                          className="btn btn-sm btn-outline-danger"
                          disabled={revokeOne.isPending}
                          onClick={async () => {
                            const ok = await confirm({
                              title: 'この端末のログインを解除しますか？',
                              message: (
                                <p>
                                  「{s.device}」で開いている画面は、次の操作からログインし直しになります。
                                  いまあなたが使っている端末はそのまま使えます。
                                </p>
                              ),
                              confirmLabel: '解除する',
                              variant: 'danger',
                            })
                            if (ok) revokeOne.mutate(s.id)
                          }}
                        >
                          解除する
                        </button>
                      )}
                      {!forOther && s.current && <span className="text-sm text-weak">この端末です</span>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        )}

        {!forOther && others > 0 && (
          <div className="btn-row" style={{ marginTop: 16 }}>
            <button
              type="button"
              className="btn btn-danger"
              disabled={revokeOthers.isPending}
              onClick={async () => {
                const ok = await confirm({
                  title: 'いま使っている端末以外を、すべて解除しますか？',
                  message: (
                    <p>
                      ほかの {others} 台は、次の操作からログインし直しになります。
                      いまあなたが使っているこの端末は、そのまま使えます。
                    </p>
                  ),
                  confirmLabel: 'ほかの端末を解除する',
                  variant: 'danger',
                })
                if (ok) revokeOthers.mutate()
              }}
            >
              {revokeOthers.isPending ? '解除しています…' : `いま使っている端末以外（${others} 台）を解除する`}
            </button>
          </div>
        )}

        {forOther && canManageUsers && items.length > 0 && (
          <div className="btn-row" style={{ marginTop: 16 }}>
            <button
              type="button"
              className="btn btn-danger"
              disabled={revokeAllOf.isPending}
              onClick={async () => {
                const ok = await confirm({
                  title: 'この人のログインを、すべて解除しますか？',
                  message: (
                    <p>
                      {targetName || 'この利用者'} さんが開いている画面は、すべてログインし直しになります。
                      端末をなくしたときは、あわせてパスワードの再設定も行ってください。
                    </p>
                  ),
                  confirmLabel: 'すべて解除する',
                  variant: 'danger',
                })
                if (ok) revokeAllOf.mutate()
              }}
            >
              {revokeAllOf.isPending ? '解除しています…' : 'この人のログインをすべて解除する'}
            </button>
          </div>
        )}
      </div>

      <div className="card">
        <h2>安全のための注意</h2>
        <ul>
          <li>
            共有のパソコン・借りた端末では、使い終わったら必ず「ログアウト」を押してください。
            画面を閉じただけでは、しばらくログインしたままになります。
          </li>
          <li>端末をなくしたときは、この画面でその端末を解除し、続けてパスワードを変更してください。</li>
          <li>見覚えのない端末・場所があれば、解除したうえで管理者にお知らせください。</li>
        </ul>
      </div>
    </>
  )
}
