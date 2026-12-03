/**
 * 作業時間の記録: 勤怠の労働時間のうち、どの案件・工程に何時間使ったかを記録する（労務費の元になる）。
 *
 * - ふだんは本人の記録。記録を扱える範囲が本人より広い人（管理者の既定は全社）は、「だれの記録」で社員を選んで、
 *   その人の記録を見る・代わりに記録する・取り消すことができ、「みんなの作業時間」で週の合計を見られる
 * - 見てよい社員はサーバーが決める（範囲の外の社員は「見つからない」）
 */
import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import { ATTENDANCE_COST, useBizLink } from '../../api/bizlink'
import type { Task, WorkDay, WorkLog } from '../../api/ops'
import { parseDuration } from '../../api/ops'
import { addDaysISO, todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { hm, hoursText, jpDate } from '../../api/people'
import { mondayOf } from '../../api/schedule'
import { EmptyState, ErrorBox, Loading, Notice, SelectField, TextField, fieldError } from '../../components/ui'
import { SavedBanner, SearchSelect, useSaveFeedback } from '../../components/form'
import { useListParams } from '../../components/sales'
import { ExportButtons } from '../../components/ExportButtons'
import { useSession } from '../../app/SessionContext'
import { DeleteDialog } from '../../components/DeleteDialog'
import { EmployeeLinkNotice } from '../../components/EmployeeLink'
import { ProjectPick } from './common'

/**
 * 日付を選ぶ欄。打っている途中の日付では画面を移らず、正しい日付（2000 年から、きょうまで）になったときだけ移る。
 * （打つたびに画面の行き先を変えると、欄が前の日付に戻ってしまい、日付を打ち込めない。カレンダーから選んだときは、すぐ移る）
 */
function DateJump({ value, max, onPick }: { value: string; max: string; onPick: (v: string) => void }) {
  const [text, setText] = useState(value)
  useEffect(() => setText(value), [value])
  const usable = (v: string) => /^\d{4}-\d{2}-\d{2}$/.test(v) && v >= '2000-01-01' && v <= max
  return (
    <input
      type="date" aria-label="日付を選ぶ" value={text} max={max} style={{ width: 'auto' }}
      onChange={(e) => {
        const v = e.target.value
        setText(v)
        if (usable(v) && v !== value) onPick(v)
      }}
      onBlur={() => { if (!usable(text)) setText(value) }}
    />
  )
}
import { monthEndISO, monthLabel, monthStartISO } from './exportPeriod'

/** 社員 1 人の、週の日ごとの作業時間（分）。 */
interface WorkTeamRow {
  employee_id: number
  name: string
  department: string
  days: Record<string, number>
  total_minutes: number
}

interface WorkTeam {
  items: WorkTeamRow[]
  from: string
  to: string
  self_employee_id: number | null
}

export function WorkLogPage() {
  const session = useSession()
  const selfId = session.user?.employee_id ?? null
  // 本人より広い範囲の社員の記録を扱えるか（管理者の既定は全社。部門長・一般社員の既定は本人だけ）
  const scope = session.permissions['cost.worklog:create']
  const wide = scope !== undefined && scope !== 'self'
  const list = useListParams()
  const saved = useSaveFeedback()
  const queryClient = useQueryClient()
  const today = todayISO()
  const date = list.get('date') || today
  const monday = mondayOf(date)
  const sunday = addDaysISO(monday, 6)
  const team = useQuery({
    queryKey: ['work-team', monday],
    queryFn: () => api.get<WorkTeam>(`/api/work-logs/team${query({ from: monday, to: sunday })}`),
    enabled: wide,
  })
  const members = team.data?.items ?? []
  // だれの記録を見るか: 選んだ社員。選んでいなければ本人（社員とひも付いていない人は、範囲の最初の社員）
  const picked = Number(list.get('employee_id') || 0) || null
  const who = wide ? (picked ?? selfId ?? members[0]?.employee_id ?? null) : selfId
  const isSelf = who !== null && who === selfId
  const whoName = members.find((m) => m.employee_id === who)?.name ?? ''
  const forWhom = isSelf || !whoName ? '' : `${whoName}さんの`
  const target = who !== null && !isSelf ? { employee_id: who } : {}
  const day = useQuery({
    queryKey: ['work-day', who, date],
    queryFn: () => api.get<WorkDay>(`/api/work-logs/day${query({ date, ...target })}`),
    enabled: who !== null,
  })
  const week = useQuery({
    queryKey: ['work-week', who, monday],
    queryFn: () => api.get<{ items: WorkLog[]; total_minutes: number }>(`/api/work-logs${query({ from: monday, to: sunday, ...target })}`),
    enabled: who !== null,
  })
  const [deletingLog, setDeletingLog] = useState<WorkLog | null>(null)
  const refresh = async (message: string) => {
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['work-day'] }),
      queryClient.invalidateQueries({ queryKey: ['work-week'] }),
      queryClient.invalidateQueries({ queryKey: ['work-team'] }),
      queryClient.invalidateQueries({ queryKey: ['project-work-logs'] }),
      queryClient.invalidateQueries({ queryKey: ['project-cost'] }),
    ])
  }
  const pick = (id: number, on?: string) => list.set({
    employee_id: id === selfId ? undefined : String(id),
    ...(on ? { date: on === today ? undefined : on } : {}),
  })
  const d = day.data
  const perDay = useMemo(() => {
    const m = new Map<string, number>()
    for (const l of week.data?.items ?? []) m.set(l.work_date, (m.get(l.work_date) ?? 0) + l.minutes)
    return m
  }, [week.data])

  return (
    <>
      <div className="page-header">
        <div>
          <h1>作業時間の記録</h1>
          <p className="page-description">
            勤怠の労働時間のうち、どの案件に何時間使ったかを記録します。案件の労務費（原価）は、この記録から計算します。
            {wide && '「だれの記録」で社員を選ぶと、その人の記録を見たり、代わりに記録したりできます。'}
          </p>
        </div>
        <div className="spacer" />
        {/* 勤怠との突き合わせ（連携。使わない会社には出ません） */}
        {useBizLink(ATTENDANCE_COST) && (
          <Link className="btn" to="/cost/attendance">勤怠と突き合わせる</Link>
        )}
        {who !== null && (
          <ExportButtons
            path={`/api/work-logs/export${query({ from: monthStartISO(date), to: monthEndISO(date), ...target })}`}
            label={`${forWhom}${monthLabel(date.slice(0, 7))}の作業時間の記録`}
          />
        )}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {wide && (
        <div className="card">
          <ErrorBox error={team.error} />
          <SearchSelect
            label="だれの記録" value={who !== null ? String(who) : ''} onChange={(v) => { if (v) pick(Number(v)) }}
            options={members.map((m) => ({ value: String(m.employee_id), label: m.employee_id === selfId ? `${m.name}（あなた）` : m.name, hint: m.department || '部署なし' }))}
            placeholder="名前・部署で探す"
            hint={team.isLoading ? '読み込んでいます…' : '選んだ人の記録を見る・代わりに記録する・取り消すことができます。記録できるのは、その人の勤怠の労働時間までです。'}
          />
        </div>
      )}
      {who === null ? (
        wide ? (team.isLoading ? <Loading /> : <EmptyState icon="⏱️" title="記録を扱える社員がいません" hint="社員名簿に在籍中の社員が入ると、ここで選べます。" />) : (
          <EmployeeLinkNotice what="作業時間の記録" />
        )
      ) : (
        <>
          <div className="month-nav">
            <button type="button" className="btn" onClick={() => list.set({ date: addDaysISO(date, -1) })}>← 前の日</button>
            <h2 className="month-title">{jpDate(date)}{date === today && '（きょう）'}</h2>
            <button type="button" className="btn" disabled={date >= today} onClick={() => list.set({ date: addDaysISO(date, 1) })}>次の日 →</button>
            <DateJump value={date} max={today} onPick={(v) => list.set({ date: v })} />
          </div>
          <ErrorBox error={day.error} />
          {day.isLoading ? <Loading /> : d && (
            <>
              <div className="card">
                <h2>{forWhom}この日の勤怠と記録した時間</h2>
                {d.attendance_state === 'closed' && d.attendance_minutes !== null && (
                  <p>
                    勤怠の労働時間 <strong>{hm(d.attendance_minutes)}</strong> のうち、<strong>{hm(d.logged_minutes)}</strong> を案件に記録しています
                    {d.remaining_minutes !== null && d.remaining_minutes > 0 && <>（残り <strong>{hm(d.remaining_minutes)}</strong>）</>}。
                  </p>
                )}
                {d.attendance_state === 'open' && <p>まだ退勤していません。退勤した後は、勤怠の労働時間を超えて記録できなくなります。記録済み {hm(d.logged_minutes)}。</p>}
                {d.attendance_state === 'none' && <p>この日の勤怠の記録はありません（勤怠を使っていない場合は、そのまま記録できます）。記録済み {hm(d.logged_minutes)}。</p>}
                {d.closed_period && (
                  <Notice tone="warn" title={`${d.closed_period} の勤怠は締め済みです`}>
                    この日の作業の記録は、追加も取消もできません。直すときは、勤怠の締めを解除してもらってください。
                  </Notice>
                )}
                {d.logs.length === 0 ? <p className="text-weak mb-0">この日の作業の記録はありません。</p> : (
                  <div className="table-wrap">
                    <table className="data">
                      <thead><tr><th>案件</th><th>工程</th><th className="num">時間</th><th>メモ</th><th></th></tr></thead>
                      <tbody>
                        {d.logs.map((l) => (
                          <tr key={l.id}>
                            <td><GuardedLink to={`/projects/${l.project_id}`}>{l.project_no} {l.project_name}</GuardedLink></td>
                            <td>{l.task_name || <span className="text-weak">—</span>}</td>
                            <td className="num">{hm(l.minutes)}</td>
                            <td>{l.note}</td>
                            <td className="actions">
                              {!d.closed_period && (
                                <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setDeletingLog(l)}>
                                  取り消す
                                </button>
                              )}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
              {!d.closed_period && (
                <AddWorkLog
                  key={`${who}-${date}`} date={date} employeeId={isSelf ? null : who} forWhom={forWhom}
                  remaining={d.remaining_minutes} onDone={(m) => void refresh(m)}
                />
              )}
              {deletingLog && (
                <DeleteDialog
                  kind="work_log" id={deletingLog.id} label={`${jpDate(deletingLog.work_date)} ${deletingLog.project_no} ${deletingLog.project_name}`}
                  path={`/api/work-logs/${deletingLog.id}`}
                  note={<p className="text-sm text-weak">{forWhom}{hm(deletingLog.minutes)} の記録です。案件の労務費からも外れます。</p>}
                  onCancel={() => setDeletingLog(null)}
                  onDeleted={(_res, message) => { setDeletingLog(null); void refresh(message) }}
                />
              )}
            </>
          )}

          <div className="card">
            <h2>{forWhom}この週の記録（{jpDate(monday)}〜{jpDate(sunday)}・合計 {hoursText(week.data?.total_minutes ?? 0)}）</h2>
            <ErrorBox error={week.error} />
            <div className="table-wrap">
              <table className="data">
                <thead><tr>{Array.from({ length: 7 }, (_, i) => addDaysISO(monday, i)).map((dt) => <th key={dt} className="num">{jpDate(dt)}</th>)}</tr></thead>
                <tbody>
                  <tr>
                    {Array.from({ length: 7 }, (_, i) => addDaysISO(monday, i)).map((dt) => (
                      <td key={dt} className="num">
                        {/* 押しやすいように、ます目いっぱいをボタンにする */}
                        <button
                          type="button" className={`linklike week-cell${perDay.get(dt) ? '' : ' is-empty'}`}
                          aria-label={`${jpDate(dt)}（${perDay.get(dt) ? hm(perDay.get(dt) ?? 0) : '記録なし'}）の記録を開く`}
                          onClick={() => list.set({ date: dt === today ? undefined : dt })}
                        >
                          {perDay.get(dt) ? hm(perDay.get(dt) ?? 0) : '—'}
                        </button>
                      </td>
                    ))}
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </>
      )}
      {wide && <TeamCard rows={members} monday={monday} who={who} selfId={selfId} loading={team.isLoading} onPick={pick} />}
    </>
  )
}

/** みんなの作業時間（見てよい範囲の社員の、週の日ごとの合計）。名前か日を押すと、その人・その日の記録を開く。 */
function TeamCard({ rows, monday, who, selfId, loading, onPick }: {
  rows: WorkTeamRow[]
  monday: string
  who: number | null
  selfId: number | null
  loading: boolean
  onPick: (id: number, date?: string) => void
}) {
  const days = Array.from({ length: 7 }, (_, i) => addDaysISO(monday, i))
  const total = rows.reduce((s, r) => s + r.total_minutes, 0)
  return (
    <div className="card work-team">
      <h2>みんなの作業時間（{jpDate(days[0] ?? monday)}〜{jpDate(days[6] ?? monday)}・合計 {hoursText(total)}）</h2>
      <p className="text-sm text-weak">あなたが記録を扱える範囲の社員です（在籍中の人は、記録が無くても並べます）。名前か日を押すと、その人・その日の記録を開きます。</p>
      {loading ? <Loading /> : rows.length === 0 ? <p className="text-weak mb-0">範囲の社員がいません。</p> : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>社員</th>
                {days.map((dt) => <th key={dt} className="num">{jpDate(dt)}</th>)}
                <th className="num">合計</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.employee_id} className={r.employee_id === who ? 'is-selected' : undefined}>
                  <td>
                    <button type="button" className="linklike" onClick={() => onPick(r.employee_id)}>
                      {r.name}{r.employee_id === selfId && '（あなた）'}
                    </button>
                    <div className="text-sm text-weak">{r.department || '部署なし'}</div>
                  </td>
                  {days.map((dt) => (
                    <td key={dt} className="num">
                      <button
                        type="button" className={`linklike week-cell${r.days[dt] ? '' : ' is-empty'}`}
                        aria-label={`${r.name}さんの${jpDate(dt)}（${r.days[dt] ? hm(r.days[dt] ?? 0) : '記録なし'}）の記録を開く`}
                        onClick={() => onPick(r.employee_id, dt)}
                      >
                        {r.days[dt] ? hm(r.days[dt] ?? 0) : '—'}
                      </button>
                    </td>
                  ))}
                  <td className="num"><strong>{r.total_minutes ? hm(r.total_minutes) : '—'}</strong></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

function AddWorkLog({ date, employeeId, forWhom, remaining, onDone }: {
  date: string
  /** 代わりに記録する社員（本人の分なら null） */
  employeeId: number | null
  forWhom: string
  remaining: number | null
  onDone: (message: string) => void
}) {
  const [projectId, setProjectId] = useState<number | null>(null)
  const [taskId, setTaskId] = useState('')
  const [time, setTime] = useState('')
  const [note, setNote] = useState('')
  // 記録の送信の識別子（api/submit.ts の決まり。押し直しても作業時間は 1 件だけ）
  const createKey = useSubmitKey()
  const tasks = useQuery({
    queryKey: ['project-tasks', projectId],
    queryFn: () => api.get<{ items: Task[] }>(`/api/projects/${projectId ?? 0}/tasks`),
    enabled: projectId !== null,
  })
  const minutes = parseDuration(time)
  const save = useMutation({
    mutationFn: () => createKey.run((key) => api.post<{ message: string }>('/api/work-logs', {
      ...(employeeId !== null ? { employee_id: employeeId } : {}),
      work_date: date, project_id: projectId, task_id: taskId ? Number(taskId) : null, minutes: minutes ?? 0, note, request_key: key,
    })),
    onSuccess: (res) => {
      setTime('')
      setNote('')
      onDone(res.message)
    },
  })
  const fe = (n: string) => fieldError(save.error, n)
  const taskOptions = (tasks.data?.items ?? []).filter((t) => t.status !== 'done' || String(t.id) === taskId)
  return (
    <div className="card">
      <h2>{employeeId !== null ? `${forWhom}作業を代わりに記録する` : '作業を記録する'}</h2>
      <ProjectPick value={projectId} onChange={(v) => { setProjectId(v); setTaskId('') }} required emptyLabel="" error={fe('project_id')} />
      <div className="form-grid">
        {projectId !== null && taskOptions.length > 0 && (
          <SelectField label="工程（任意）" value={taskId} onChange={setTaskId}
            options={[{ value: '', label: '（工程を選ばない）' }, ...taskOptions.map((t) => ({ value: String(t.id), label: t.name }))]} error={fe('task_id')} />
        )}
        <TextField label="作業した時間" required value={time} onChange={setTime} placeholder="例）1:30 または 1.5"
          hint={minutes !== null && time ? `${hoursText(minutes)} として記録します。` : '「1:30」「1.5」（時間）や「90」（分）で入力できます。'}
          error={time && minutes === null ? '「1:30」のように入力してください。' : fe('minutes')} />
      </div>
      {remaining !== null && remaining > 0 && (
        <p className="text-sm">
          <button type="button" className="btn btn-sm" onClick={() => setTime(hm(remaining))}>残りの {hm(remaining)} を入れる</button>
        </p>
      )}
      <TextField label="メモ（任意）" value={note} onChange={setNote} placeholder="例）組立と検査" error={fe('note')} />
      <ErrorBox error={save.error} />
      {projectId === null && <EmptyState title="案件を選んでください" hint="進行中の案件から選べます。" />}
      <div className="btn-row">
        <button type="button" className="btn btn-save" disabled={save.isPending || projectId === null || minutes === null || minutes <= 0} onClick={() => save.mutate()}>
          {save.isPending ? '記録しています…' : '記録する'}
        </button>
      </div>
    </div>
  )
}
