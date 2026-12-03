/**
 * 勤怠と案件の作業時間の突き合わせ（2026-09-25 の持ち主の指示 §4-⑧）。
 *
 * **原価は変わりません。**案件の労務費は、これまでどおり作業の記録だけから出ます。
 * 勤怠の時間を原価へ足すことはしません（同じ 1 時間を二度数えてしまうため）。
 *
 * ここで見えるのは「働いた時間のうち、どの案件にも付いていない時間」です。
 * 付け忘れに気づくための画面で、**こちらから勝手に振り分けることはしません。**
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import { ATTENDANCE_COST, useBizLink } from '../../api/bizlink'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, TextField, formatYen,
} from '../../components/ui'

type Row = {
  employee_id: number
  employee_name: string
  department_name: string
  worked_minutes: number
  overtime_minutes: number
  scheduled_minutes: number
  break_minutes: number
  logged_minutes: number
  unassigned_minutes: number
  over_logged: boolean
  days: number
  unconfirmed_days: number
  labor_amount: number
  zero_rate_minutes: number
}

type Compare = {
  from: string
  to: string
  rows: Row[] | null
  worked_minutes: number
  logged_minutes: number
  unassigned_minutes: number
  unconfirmed_days: number
  break_minutes: number
  labor_amount: number
  show_amounts: boolean
}

/** 分を「7 時間 30 分」の形にする */
function hours(minutes: number): string {
  if (minutes <= 0) return '—'
  const h = Math.floor(minutes / 60)
  const m = minutes % 60
  if (h === 0) return `${m} 分`
  if (m === 0) return `${h} 時間`
  return `${h} 時間 ${m} 分`
}

/** 月のはじめ・終わり */
function monthRange(): { from: string; to: string } {
  const now = new Date()
  const y = now.getFullYear()
  const m = now.getMonth()
  const pad = (v: number) => String(v).padStart(2, '0')
  const last = new Date(y, m + 1, 0).getDate()
  return { from: `${y}-${pad(m + 1)}-01`, to: `${y}-${pad(m + 1)}-${pad(last)}` }
}

export function AttendanceCostPage() {
  const initial = monthRange()
  const [from, setFrom] = useState(initial.from)
  const [to, setTo] = useState(initial.to)
  const available = useBizLink(ATTENDANCE_COST)

  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-compare', from, to],
    queryFn: () => api.get<Compare>(`/api/cost/attendance${query({ from, to })}`),
    enabled: available && Boolean(from) && Boolean(to) && to >= from,
  })

  if (!available) {
    return (
      <div className="page">
        <header className="page-head"><h1>勤怠と作業時間の突き合わせ</h1></header>
        <EmptyState
          title="この連携を使わない設定です"
          hint="管理者が「設定」→「業務のつながり」で「勤怠と案件の作業時間を突き合わせる」を使うようにすると、この画面が使えます。"
          action={<Link className="btn" to="/settings/bizlinks">業務のつながりを開く</Link>}
        />
      </div>
    )
  }

  const rows = data?.rows ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>勤怠と作業時間の突き合わせ</h1>
        <Link className="btn" to="/work-logs">作業時間を入れる</Link>
      </header>

      <Notice tone="info" title="労務費は作業の記録から計算します">
        <p>
          <strong>勤怠の時間を原価へ足すことはしません。</strong>
          案件の労務費は、<Link to="/work-logs">作業時間の記録</Link>（案件・工程ごと）に、
          社員の<Link to="/cost">時間単価（適用を始める日つき）</Link>を掛けて計算します。
          単価の無い社員は、原価の設定の「標準の単価」を使います。
        </p>
        <p className="mb-0">
          この画面は<strong>突き合わせ</strong>です。働いた時間のうち、どの案件にも付いていない時間
          （社内の作業・移動・研修など）が分かります。こちらから勝手に案件へ振り分けることはしません。
          作業時間を入れるときは、その日の勤怠を超える記録を受け付けないので、入れすぎはその場で止まります。
        </p>
      </Notice>

      <div className="filters">
        <TextField label="はじめの日" type="date" value={from} onChange={setFrom} />
        <TextField label="終わりの日" type="date" value={to} onChange={setTo} />
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}

      {data && (
        <>
          <div className="card">
            <div className="stat-grid">
              <div><div className="stat-label">勤怠の実働時間</div><div className="stat-value">{hours(data.worked_minutes)}</div></div>
              <div><div className="stat-label">案件に付けた時間</div><div className="stat-value">{hours(data.logged_minutes)}</div></div>
              <div>
                <div className="stat-label">どの案件にも付いていない時間</div>
                <div className="stat-value">{hours(data.unassigned_minutes)}</div>
              </div>
              <div>
                <div className="stat-label">休憩（実働には入りません）</div>
                <div className="stat-value">{hours(data.break_minutes)}</div>
              </div>
              {data.show_amounts && (
                <div>
                  <div className="stat-label">労務費（作業の記録から）</div>
                  <div className="stat-value">{formatYen(data.labor_amount)}</div>
                </div>
              )}
            </div>
            {data.unconfirmed_days > 0 && (
              <p className="text-sm text-weak">
                まだ締めていない勤怠が {data.unconfirmed_days} 日ぶんあります。
                締めるまでは、実働時間があとで変わることがあります。
              </p>
            )}
          </div>

          {rows.length === 0 && (
            <EmptyState
              title="この期間の勤怠がありません"
              hint="勤怠の打刻がある期間を選んでください。"
            />
          )}

          {rows.length > 0 && (
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th>社員</th><th>部署</th><th className="num">出勤した日</th>
                    <th className="num">所定（予定）</th><th className="num">勤怠の実働</th>
                    <th className="num">うち残業</th><th className="num">休憩</th>
                    <th className="num">案件に付けた時間</th><th className="num">付いていない時間</th>
                    {data.show_amounts && <th className="num">労務費</th>}
                    <th>勤怠の締め</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((r) => (
                    <tr key={r.employee_id}>
                      <td>{r.employee_name}</td>
                      <td>{r.department_name || '—'}</td>
                      <td className="num">{r.days > 0 ? `${r.days} 日` : '—'}</td>
                      <td className="num text-weak">{hours(r.scheduled_minutes)}</td>
                      <td className="num">{hours(r.worked_minutes)}</td>
                      <td className="num">{hours(r.overtime_minutes)}</td>
                      <td className="num text-weak">{hours(r.break_minutes)}</td>
                      <td className="num">{hours(r.logged_minutes)}</td>
                      <td className="num">
                        {r.over_logged ? (
                          <Badge tone="orange">実働より多い</Badge>
                        ) : r.unassigned_minutes > 0 ? (
                          <strong>{hours(r.unassigned_minutes)}</strong>
                        ) : (
                          <span className="text-weak">なし</span>
                        )}
                      </td>
                      {data.show_amounts && (
                        <td className="num">
                          {r.labor_amount > 0 ? formatYen(r.labor_amount) : <span className="text-weak">—</span>}
                          {r.zero_rate_minutes > 0 && (
                            <div className="text-sm text-weak">
                              単価が未設定 {hours(r.zero_rate_minutes)}
                            </div>
                          )}
                        </td>
                      )}
                      <td>
                        {r.unconfirmed_days > 0
                          ? <Badge tone="gray">未締め {r.unconfirmed_days} 日</Badge>
                          : <span className="text-weak">済み</span>}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}

          <p className="text-sm text-weak">
            「付いていない時間」は、案件に付かない仕事（社内の作業・移動・研修など）のこともあります。
            案件の仕事だったときは、<Link to="/work-logs">作業時間</Link>から入れてください。
            「実働より多い」と出たときは、作業時間の入れすぎか、勤怠の打刻漏れです。
          </p>
        </>
      )}
    </div>
  )
}
