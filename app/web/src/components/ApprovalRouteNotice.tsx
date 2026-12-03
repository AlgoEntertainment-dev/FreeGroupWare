/**
 * 承認が必要なのに、承認する人（承認ルート）が決まっていない手続きの案内。
 *
 * - 申請を押して初めて断られるのではなく、申請の画面・操作の近くに、操作の前に「！」で知らせる
 * - 承認が必要で、使える承認ルートが無いときだけ出す（承認が不要な手続き・ルートがある手続きには出さない）
 * - 承認設定を変えられる人には、その手続きの承認設定へのリンク（新しいタブで開くので、入力中の内容を失わない）。
 *   ほかの人には「管理者に設定を依頼してください」
 * - 承認を勝手に不要にしたり、承認する人を決めたりはしない（ルートの無い申請は、これまでどおりサーバーが断る）
 */
import { useQuery } from '@tanstack/react-query'
import { api } from '../api/client'
import type { ApprovalReadiness } from '../api/types'

export const APPROVAL_READINESS_KEY = ['approval-readiness']

export function useApprovalReadiness() {
  return useQuery({
    queryKey: APPROVAL_READINESS_KEY,
    queryFn: () => api.get<ApprovalReadiness>('/api/approval-readiness'),
    staleTime: 30_000,
  })
}

/** target は承認の対象の種類（leave_request・attendance_correction・invoice_cancel・stock_adjustment など）。 */
export function ApprovalRouteNotice({ target }: { target: string }) {
  const { data } = useApprovalReadiness()
  const item = data?.items.find((i) => i.code === target)
  if (!data || !item?.needs_route) return null
  return (
    <div className="route-notice" role="note" data-approval-target={item.code}>
      <span className="route-notice-mark" aria-hidden="true">！</span>
      <div className="route-notice-body">
        <strong>{data.can_configure ? '承認する人が未設定です' : '承認する人が未設定です。管理者に設定を依頼してください'}</strong>
        <span className="route-notice-detail">
          「{item.name}」は承認が必要な設定ですが、承認する人（承認ルート）が決まっていないため、いまは申請できません。
          {data.can_configure ? '承認設定で、承認する人を決めてください。' : '設定されると申請できるようになります。'}
        </span>
        {data.can_configure && (
          <a href={`/settings/approval?target=${encodeURIComponent(item.code)}`} target="_blank" rel="noopener noreferrer">
            「{item.name}」の承認設定を開く（新しいタブ）
          </a>
        )}
      </div>
    </div>
  )
}
