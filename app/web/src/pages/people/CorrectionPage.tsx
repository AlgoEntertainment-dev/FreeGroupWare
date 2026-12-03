/** 勤怠の修正申請 1 件（承認する人が、承認する前に内容と勤務表を確かめる画面）。 */
import { Link, useParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { CorrectionView } from '../../api/people'
import { Badge, ErrorBox, Loading, formatDateTime } from '../../components/ui'

export function CorrectionPage() {
  const { id } = useParams()
  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-correction', id],
    queryFn: () => api.get<{ correction: CorrectionView; employee_id: number }>(`/api/attendance/corrections/${id ?? ''}`),
  })
  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!data) return null
  const c = data.correction
  const timecard = `/attendance?${new URLSearchParams({ employee_id: String(data.employee_id), period: c.work_date }).toString()}`

  return (
    <>
      <div className="page-header">
        <div>
          <h1>勤怠の修正申請</h1>
          <p className="page-description">{c.work_date_text} の勤怠の修正です。前後の日と見比べてから承認してください。</p>
        </div>
        <div className="spacer" />
        <Link to="/approvals" className="btn">← 申請・承認へ</Link>
      </div>
      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>日付</th><td>{c.work_date_text}</td></tr>
            <tr>
              <th>修正後</th>
              <td>
                {c.clock_in ? `出勤 ${c.clock_in}・退勤 ${c.clock_out || 'なし'}` : '記録を消す'}
                {c.break_minutes !== null && `・休憩 ${c.break_minutes}分`}
                {c.break_minutes === null && c.clock_in && '（休憩は打刻または会社の設定で計算）'}
              </td>
            </tr>
            {c.before && <tr><th>修正前</th><td>{c.before}</td></tr>}
            <tr><th>理由</th><td>{c.reason}</td></tr>
            <tr><th>状態</th><td><Badge tone={c.status === 'applied' ? 'green' : c.status === 'pending' ? 'blue' : 'gray'}>{c.status_label}</Badge></td></tr>
            <tr><th>申請した人</th><td>{c.requested_by}（{formatDateTime(c.created_at)}）</td></tr>
            {c.decided_at && <tr><th>決まった日時</th><td>{formatDateTime(c.decided_at)}</td></tr>}
          </tbody>
        </table>
        <p className="mb-0" style={{ marginTop: 12 }}>
          <Link to={timecard} className="btn">この人の勤務表を開く</Link>
        </p>
      </div>
    </>
  )
}
