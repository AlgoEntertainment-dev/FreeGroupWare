/** 勤怠: 部署・全社の一覧（今日の出勤の状況と月の集計）。 */
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { TeamView } from '../../api/people'
import { daysText, hm, levelLabel, levelTone } from '../../api/people'
import { useSession } from '../../app/SessionContext'
import { Badge, EmptyState, ErrorBox, Loading, Notice } from '../../components/ui'
import { ExportButtons } from '../../components/ExportButtons'
import { useListParams } from '../../components/sales'
import { isComputed } from './attendanceCalc'

const TODAY_TONE: Record<string, 'green' | 'blue' | 'gray' | 'orange'> = {
  working: 'green', on_break: 'orange', done: 'gray', before: 'gray',
}

export function AttendanceTeamPage() {
  const session = useSession()
  const list = useListParams()
  const period = list.get('period')
  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-team', period],
    queryFn: () => api.get<TeamView>(`/api/attendance/team${query({ period })}`),
  })

  const rows = data?.rows ?? []
  const working = rows.filter((r) => r.today_state === 'working' || r.today_state === 'on_break').length
  const done = rows.filter((r) => r.today_state === 'done').length
  // 未対応の労働時間制では、時間外・休日労働・深夜の欄を出さない（0 と見せない）
  const computed = isComputed(data?.calculation)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>勤怠の一覧</h1>
          <p className="page-description">
            見てよい範囲の社員の、今日の出勤の状況と、月の集計です。名前を押すと勤務表を開きます。
            {session.can('attendance.record:update') && '打刻の漏れや間違いは、勤務表のその日の「修正する」で直せます（締めた月は、先に「月の締め」で締めを解除します）。'}
          </p>
        </div>
        <div className="spacer" />
        {data && <ExportButtons path={`/api/attendance/team/export${query({ period: data.period.label })}`} label="勤怠の集計" />}
        {session.can('attendance.month:close') && <Link to="/attendance/close" className="btn">月の締め</Link>}
        {session.can('attendance.setting:update') && <Link to="/attendance/settings" className="btn">勤怠の設定</Link>}
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}

      {data && (
        <>
          <div className="month-nav">
            <button type="button" className="btn" onClick={() => list.set({ period: data.prev })}>← 前の月</button>
            <h2 className="month-title">{data.title}</h2>
            <button type="button" className="btn" onClick={() => list.set({ period: data.next })}>次の月 →</button>
          </div>

          {!computed && (
            <Notice tone="danger" title={`時間外・休日労働・深夜は計算していません（${data.calculation.system_label}）`}>
              <p className="mb-0">{data.calculation.message} 下の一覧と「勤怠の集計」の出力には、これらの欄を出していません（出力では「未対応の制度のため計算していません」と書きます）。</p>
            </Notice>
          )}

          <div className="card">
            {data.is_current && rows.length > 0 && (
              <p>今日：勤務中 <strong>{working}</strong> 人・退勤済み {done} 人・全 {rows.length} 人</p>
            )}
            {rows.length === 0 ? (
              <EmptyState icon="🕘" title="表示できる社員がいません" hint="社員名簿に在籍中の社員を登録すると、ここに表示されます。" />
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th>社員</th><th>部署</th>
                      {data.is_current && <th>今日</th>}
                      <th className="num">出勤日数</th><th className="num">労働時間</th>
                      {computed && <><th className="num">時間外</th><th className="num">休日労働</th><th className="num">深夜</th></>}
                      <th className="num">休暇</th>
                      <th className="num">欠勤</th><th className="num">未確認</th><th>確認してほしいこと</th><th>締め</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((r) => (
                      <tr key={r.employee.id}>
                        <td className="nowrap">
                          <Link to={`/attendance?${new URLSearchParams({ employee_id: String(r.employee.id), period: data.period.label }).toString()}`}>
                            {r.employee.name}
                          </Link>
                        </td>
                        <td>{r.employee.department}</td>
                        {data.is_current && (
                          <td className="nowrap">
                            <Badge tone={TODAY_TONE[r.today_state] ?? 'gray'}>{r.today_label}</Badge>
                            {r.clock_in && <span className="text-sm"> {r.clock_in}〜{r.clock_out}</span>}
                          </td>
                        )}
                        <td className="num">{r.summary.work_days}日</td>
                        <td className="num">{hm(r.summary.work_minutes)}</td>
                        {computed && (
                          <>
                            <td className="num">{hm(r.summary.overtime_minutes)}</td>
                            <td className="num">{hm(r.summary.holiday_minutes)}</td>
                            <td className="num">{hm(r.summary.night_minutes)}</td>
                          </>
                        )}
                        <td className="num">{daysText(r.summary.leave_days_milli)}</td>
                        <td className="num">{r.summary.absent_days}日</td>
                        <td className="num">
                          {r.summary.unconfirmed_days > 0
                            ? <Badge tone="red">{r.summary.unconfirmed_days}日</Badge>
                            : '0日'}
                        </td>
                        <td>
                          {r.warning_level && r.warning_level !== 'info' && (
                            <Badge tone={levelTone(r.warning_level)}>{levelLabel(r.warning_level)}</Badge>
                          )}
                          {r.warning_titles.map((t) => <div key={t} className="text-sm">{t}</div>)}
                          {r.summary.incomplete_days > 0 && <div className="text-sm">退勤の打刻が無い日 {r.summary.incomplete_days}日</div>}
                        </td>
                        <td>{r.status === 'closed' ? <Badge tone="green">締め済み</Badge> : <span className="text-sm text-weak">未締め</span>}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
          <p className="text-sm text-weak">{data.disclaimer}</p>
        </>
      )}

    </>
  )
}
