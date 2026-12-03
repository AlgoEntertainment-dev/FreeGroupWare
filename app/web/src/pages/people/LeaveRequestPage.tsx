/** 休暇の申請 1 件（申請した人・承認する人が内容を確かめる画面）。 */
import { useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import { useSubmitKey } from '../../api/submit'
import type { LeaveRequest } from '../../api/people'
import { daysText, jpDate, leaveStatusTone } from '../../api/people'
import { useSession } from '../../app/SessionContext'
import { Badge, ConfirmDialog, ErrorBox, Loading, formatDateTime } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { ReasonDialog } from '../../components/sales'
import { GuardedLink } from '../../components/GuardedLink'

interface ApprovalInfo {
  id: number
  status: string
  status_label: string
  steps: { step_no: number; name: string; status: string; assignee_names: string[] | null }[] | null
}

interface LeaveRequestDetail {
  request: LeaveRequest
  approval: ApprovalInfo | null
  is_own: boolean
  can_withdraw: boolean
  can_cancel: boolean
}

export function LeaveRequestPage() {
  const { id } = useParams()
  const session = useSession()
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const [withdrawing, setWithdrawing] = useState(false)
  const [cancelling, setCancelling] = useState(false)

  const { data, isLoading, error } = useQuery({
    queryKey: ['leave-request', id],
    queryFn: () => api.get<LeaveRequestDetail>(`/api/leave/requests/${id ?? ''}`),
  })
  const refresh = async (message: string) => {
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['leave-request'] }),
      queryClient.invalidateQueries({ queryKey: ['leave-summary'] }),
      queryClient.invalidateQueries({ queryKey: ['leave-admin'] }),
      queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      // 予定の画面の休暇の印（承認済みの休暇）も読み直す
      queryClient.invalidateQueries({ queryKey: ['schedule-events'] }),
    ])
  }
  // 取下げ・取消の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const withdrawKey = useSubmitKey()
  const cancelKey = useSubmitKey()
  const withdraw = useMutation({
    mutationFn: () => withdrawKey.run((key) =>
      api.post<{ message: string }>(`/api/leave/requests/${id ?? ''}/withdraw`, { request_key: key })),
    onSuccess: async (res) => { setWithdrawing(false); await refresh(res.message) },
  })
  const cancel = useMutation({
    mutationFn: (reason: string) => cancelKey.run((key) =>
      api.post<{ message: string }>(`/api/leave/requests/${id ?? ''}/cancel`, { reason, request_key: key })),
    onSuccess: async (res) => { setCancelling(false); await refresh(res.message) },
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!data) return null
  const r = data.request
  const days = r.days ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>休暇の申請</h1>
          <p className="page-description">{r.employee_name} さん　{r.type_name}　{r.period_text}</p>
        </div>
        <div className="spacer" />
        {data.approval && <GuardedLink to={`/approvals/${data.approval.id}`} className="btn" fallback={null}>承認の画面を開く</GuardedLink>}
        <Link to={data.is_own ? '/leave' : '/leave/admin'} className="btn">← 休暇の画面へ</Link>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />

      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>申請した人</th><td>{r.employee_name}（{r.department || '部署なし'}）</td></tr>
            <tr><th>休暇の種類</th><td>{r.type_name}</td></tr>
            <tr><th>休む日</th><td>{days.length > 0 ? days.map((d) => jpDate(d)).join('、') : r.period_text}（{r.unit_label}）</td></tr>
            <tr><th>日数</th><td>{daysText(r.days_milli)}</td></tr>
            <tr><th>理由</th><td>{r.reason || '（書かれていません）'}</td></tr>
            <tr><th>状態</th><td><Badge tone={leaveStatusTone(r.status)}>{r.status_label}</Badge></td></tr>
            <tr><th>申請した日時</th><td>{formatDateTime(r.created_at)}（{r.requested_by}）</td></tr>
            {r.decided_at && <tr><th>決まった日時</th><td>{formatDateTime(r.decided_at)}</td></tr>}
            {r.cancelled_at && <tr><th>取り消した日時</th><td>{formatDateTime(r.cancelled_at)}（理由: {r.cancel_reason}）</td></tr>}
          </tbody>
        </table>
        {session.can('attendance.record:read') && session.hasModule('attendance') && (
          <p className="text-sm mb-0" style={{ marginTop: 12 }}>
            <Link to={`/attendance?${new URLSearchParams(data.is_own ? { period: r.start_date } : { employee_id: String(r.employee_id), period: r.start_date }).toString()}`}>
              この期間の勤務表を見る
            </Link>
          </p>
        )}
      </div>

      {data.approval && (
        <div className="card">
          <h2>承認の状況：{data.approval.status_label}</h2>
          <ol>
            {(data.approval.steps ?? []).map((st) => (
              <li key={st.step_no}>
                {st.name}（{(st.assignee_names ?? []).join('、') || '承認する人は未確定'}）：{st.status === 'approved' ? '承認済み' : st.status === 'active' ? '確認中' : st.status === 'waiting' ? 'これから' : st.status}
              </li>
            ))}
          </ol>
        </div>
      )}

      {(data.can_withdraw || data.can_cancel) && (
        <div className="btn-row">
          {data.can_withdraw && <button type="button" className="btn" onClick={() => setWithdrawing(true)}>申請を取り下げる</button>}
          {data.can_cancel && <button type="button" className="btn btn-outline-danger" onClick={() => setCancelling(true)}>休暇を取り消す</button>}
        </div>
      )}
      <ErrorBox error={withdraw.error} />

      {withdrawing && (
        <ConfirmDialog
          title="この申請を取り下げますか？"
          message={<p>{r.period_text} の{r.type_name}の申請を取り下げます。</p>}
          confirmLabel="取り下げる" busy={withdraw.isPending} error={withdraw.error}
          onCancel={() => setWithdrawing(false)} onConfirm={() => withdraw.mutate()}
        />
      )}
      {cancelling && (
        <ReasonDialog
          title="この休暇を取り消しますか？"
          message={<p>{r.period_text} の{r.type_name}（{daysText(r.days_milli)}）を取り消します。使った日数は残りに戻ります。</p>}
          label="取り消す理由" confirmLabel="休暇を取り消す" busy={cancel.isPending} error={cancel.error}
          onCancel={() => setCancelling(false)} onConfirm={(reason) => cancel.mutate(reason)}
        />
      )}
    </>
  )
}
