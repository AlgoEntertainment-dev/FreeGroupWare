/**
 * 予定: わたしの予定・部署のみんな・全員（週ごと）。
 *
 * 表のいちばん左の列に名前を出し、だれの予定か一目で分かるようにする（行の作り方は scheduleRows.ts）。
 * 行は社員名簿の在籍中の社員から作るので、予定の無い人も表に出る。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { PeopleOptions, Room, ScheduleEvent, ScheduleEventsResponse, ScheduleLeave } from '../../api/schedule'
import type { Vehicle } from '../../api/ops'
import { leaveText, mondayOf, weekDates } from '../../api/schedule'
import { jpDate } from '../../api/people'
import { todayISO } from '../../api/sales'
import { useSession } from '../../app/SessionContext'
import { ErrorBox, Loading, Notice } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { useListParams } from '../../components/sales'
import { EventDialog } from './EventDialog'
import { eventKey } from './repeatForm'
import { rowCell, scheduleRows, shownPeople } from './scheduleRows'
import type { ScheduleView } from './scheduleRows'

export function EventChip({ e, onOpen }: { e: ScheduleEvent; onOpen: (e: ScheduleEvent) => void }) {
  // 週の表では予定名を枠の中で折り返す（3 行まで）。全文は、押して開く予定の画面と、指を置いたときの説明で見られる
  const tip = [
    e.all_day ? '終日' : e.start_time, e.title, e.room_name && `（${e.room_name}）`, e.vehicle_name && `（車: ${e.vehicle_name}）`,
    e.repeat && `くり返し: ${e.repeat.text}`,
  ].filter(Boolean).join(' ')
  return (
    <button type="button" className={`ev-chip ev-${e.scope}${e.masked ? ' ev-masked' : ''}`} onClick={() => onOpen(e)}
      title={tip}>
      <span className="ev-time">{e.all_day ? '終日' : e.start_time}</span>{' '}
      {e.recurring && <span className="ev-repeat" aria-label="くり返しの予定">↻</span>}
      <span className="ev-title">{e.title}</span>
      {e.room_name && <span className="ev-room">（{e.room_name}）</span>}
      {e.vehicle_name && <span className="ev-room">（車: {e.vehicle_name}）</span>}
    </button>
  )
}

/**
 * 承認された休暇の印（休暇の申請から自動で出る。予定の画面からは変えられない）。
 * 本人の休暇は、押すと休暇の申請の画面を開く。本人以外の休暇は押せない（「休暇」と午前・午後だけ）。
 */
export function LeaveChip({ l, withName, canOpen }: { l: ScheduleLeave; withName: boolean; canOpen: boolean }) {
  const text = leaveText(l, withName)
  const body = <><span aria-hidden="true">🌴</span> <span className="ev-title">{text}</span></>
  if (l.own && l.request_id && canOpen) {
    return (
      <Link to={`/leave/requests/${l.request_id}`} className="ev-chip ev-leave" aria-label={`${text}（休暇の申請を開く）`}>
        {body}
      </Link>
    )
  }
  return <span className="ev-chip ev-leave">{body}</span>
}

export function SchedulePage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const list = useListParams()
  const saved = useSaveFeedback()
  const today = todayISO()
  const week = list.get('week') || mondayOf(today)
  // ownerEmployeeId は、予定を任せてくれた人の行の「＋」から開いたときの「誰の予定」
  const [editing, setEditing] = useState<{ event: ScheduleEvent | null; date: string; ownerEmployeeId?: number } | null>(null)
  const [warnings, setWarnings] = useState<string[]>([])

  const opts = useQuery({ queryKey: ['schedule-people'], queryFn: () => api.get<PeopleOptions>('/api/schedule/people') })
  const rooms = useQuery({
    queryKey: ['rooms'], queryFn: () => api.get<{ items: Room[] }>('/api/rooms'), enabled: session.hasModule('room'),
  })
  // 車の予約も予定と同じ仕組み（車両の機能を使っていて、車を見られる人だけ）
  const vehicles = useQuery({
    queryKey: ['vehicles', 'active'], queryFn: () => api.get<{ items: Vehicle[] }>('/api/vehicles'),
    enabled: session.hasModule('vehicle') && session.can('vehicle.vehicle:read'),
  })
  const o = opts.data
  // 社員名簿と結びついていない人（管理者など）には「わたしの予定」が無いので、はじめは「全員」を出す
  const hasSelf = o ? o.self_employee_id !== null : true
  const view = (list.get('view') || (hasSelf ? 'me' : 'all')) as ScheduleView
  const days = weekDates(week)
  // 部署のみんな: 選んだ部署。選んでいなければ自分の部署、自分の部署が無ければ最初の部署
  const deptId = list.get('department_id') || String(o?.self_department_id ?? o?.departments[0]?.id ?? '')
  // わたしの予定には、予定を任せてくれた人の予定も出す（delegated=1。いま効いている代理だけをサーバーが足す）
  const filter = view === 'dept' ? { department_id: deptId } : view === 'all' ? { all: 1 } : { delegated: 1 }
  const events = useQuery({
    queryKey: ['schedule-events', week, view, deptId],
    queryFn: () => api.get<ScheduleEventsResponse>(`/api/schedule/events${query({ from: days[0], to: days[6], ...filter })}`),
    enabled: !!o && (view !== 'dept' || deptId !== ''),
  })

  const onSaved = async (message: string, w: string[]) => {
    setEditing(null)
    setWarnings(w)
    saved.succeed(message)
    await queryClient.invalidateQueries({ queryKey: ['schedule-events'] })
    await queryClient.invalidateQueries({ queryKey: ['schedule-event'] })
    await queryClient.invalidateQueries({ queryKey: ['dashboard'] })
    await queryClient.invalidateQueries({ queryKey: ['vehicle'] })
  }

  const items = events.data?.items ?? []
  // 承認された休暇（休暇の申請から自動で出る。予定の画面からは変えられない）
  const leaves = events.data?.leave ?? []
  const canOpenLeave = session.hasModule('leave') && session.can('leave.request:read')
  const canCreate = session.can('schedule.event:create')
  const grants = o?.delegations ?? []
  const rows = o
    ? scheduleRows({
        view, people: o.people, departments: o.departments, selfEmployeeId: o.self_employee_id,
        selfDepartmentId: o.self_department_id, deptId: deptId ? Number(deptId) : null, events: items,
        delegatedOwners: grants.map((g) => ({ employeeId: g.owner_employee_id, name: g.owner_name, levelLabel: g.level_label })),
      })
    : []
  // 「＋」を出す行: 自分の行と、予定を「作る・変える」以上で任せてくれた人の行
  const canAddOn = (employeeId: number | undefined, self: boolean | undefined) =>
    canCreate && (Boolean(self) || grants.some((g) => g.owner_employee_id === employeeId && g.can_create))
  const shown = shownPeople(rows)
  const tabs = ([['me', 'わたしの予定'], ['dept', '部署のみんな'], ['all', '全員']] as const).filter(([v]) => v !== 'me' || hasSelf)
  const go = (next: { view?: ScheduleView; week?: string; department_id?: string }) =>
    list.set({ view: next.view ?? view, week: next.week ?? week, department_id: next.department_id })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>予定</h1>
          <p className="page-description">いちばん左の列の人の予定を、週ごとに表示します。予定を押すと中身を見られます。</p>
        </div>
        <div className="spacer" />
        <div className="btn-row">
          {/* 自分の予定をほかの人に任せる・任されている予定を見る */}
          <Link to="/schedule/delegations" className="btn">予定の代理{grants.length > 0 ? `（任されている ${grants.length} 人）` : ''}</Link>
          {canCreate && o && (
            <button type="button" className="btn btn-save" onClick={() => setEditing({ event: null, date: today >= days[0]! && today <= days[6]! ? today : days[0]! })}>
              ＋ 予定を入れる
            </button>
          )}
        </div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      {warnings.length > 0 && (
        <Notice tone="warn" title="参加者の予定と重なっています（登録はしました）">
          <ul>{warnings.map((w) => <li key={w}>{w}</li>)}</ul>
        </Notice>
      )}
      <ErrorBox error={opts.error ?? events.error} />

      <div className="toolbar">
        <div className="seg seg-inline" role="tablist" aria-label="表示">
          {tabs.map(([v, label]) => (
            <button key={v} type="button" role="tab" aria-selected={view === v}
              className={`seg-item${view === v ? ' active' : ''}`} onClick={() => go({ view: v, department_id: '' })}>
              <strong>{label}</strong>
            </button>
          ))}
        </div>
        {view === 'dept' && o && o.departments.length > 0 && (
          <select aria-label="部署" value={deptId} onChange={(e) => go({ department_id: e.target.value })}>
            {o.departments.map((d) => <option key={d.id} value={d.id}>{d.name}</option>)}
          </select>
        )}
      </div>

      <div className="month-nav">
        <button type="button" className="btn" onClick={() => go({ week: mondayOf(addWeek(week, -1)), department_id: list.get('department_id') })}>← 前の週</button>
        <h2 className="month-title">{jpDate(days[0] ?? week)}〜{jpDate(days[6] ?? week)}</h2>
        <button type="button" className="btn" onClick={() => go({ week: mondayOf(addWeek(week, 1)), department_id: list.get('department_id') })}>次の週 →</button>
        <button type="button" className="btn" onClick={() => go({ week: '', department_id: list.get('department_id') })}>今週</button>
      </div>

      {events.isLoading || opts.isLoading ? <Loading /> : (
        <div className="card">
          {view === 'dept' && o && o.departments.length === 0 && (
            <p className="text-weak">部署が登録されていません。「全員」で、社員名簿の人の予定を見られます。</p>
          )}
          {/* 広い画面は週の表。スマートフォンの幅では、人ごとに 7 日を縦に並べる */}
          <div className="table-wrap">
            <table className="data week-grid cards">
              <thead>
                <tr>
                  <th className="names" scope="col">名前</th>
                  {days.map((d) => <th key={d} scope="col" className={d === today ? 'is-today' : ''}>{jpDate(d)}</th>)}
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr key={row.key} className={`sched-row sched-${row.kind}${row.self ? ' is-self' : ''}${row.delegated ? ' is-delegated' : ''}`}>
                    <th scope="row" className="names">
                      <span className="sched-name">{row.label}</span>
                      {row.sub && <span className="sched-sub">{row.sub}</span>}
                    </th>
                    {days.map((d) => {
                      const cell = rowCell(row, d, items, leaves, shown)
                      return (
                        <td key={d} className={d === today ? 'is-today' : ''} data-label={jpDate(d)}>
                          {cell.leaves.map((l) => <LeaveChip key={l.key} l={l} withName={false} canOpen={canOpenLeave} />)}
                          {cell.events.map((e) => <EventChip key={eventKey(e)} e={e} onOpen={(ev) => setEditing({ event: ev, date: d })} />)}
                          {row.kind === 'person' && o && canAddOn(row.employeeId, row.self) && (
                            <button type="button" className="btn btn-sm ev-add"
                              aria-label={row.self ? `${jpDate(d)}に予定を入れる` : `${jpDate(d)}に${row.label}さんの予定を入れる（代理）`}
                              onClick={() => setEditing({ event: null, date: d, ownerEmployeeId: row.self ? undefined : row.employeeId })}>＋</button>
                          )}
                        </td>
                      )
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="text-sm text-weak mb-0">
            いちばん左の列の人の予定です（持ち主か参加者の予定。社員名簿の在籍中の人は、予定が無くても表示します）。
            色の違い：全社（緑）・部署（青）・個人（灰）。<span className="ev-repeat">↻</span> はくり返しの予定です。
            非公開の予定は、持ち主・参加者・中身も任された代理の人のほかには（予定を管理する人にも）「予定あり」と表示します。
            {view === 'me' && grants.length > 0 && '「わたしの予定」には、予定を任せてくれた人の行も出ます。'}
            {session.hasModule('leave') && (
              <>「<span aria-hidden="true">🌴</span> 休暇」は承認された休暇です（休暇の申請から自動で表示し、ここでは変えられません。本人以外には休暇の種類や理由を表示しません）。</>
            )}
          </p>
        </div>
      )}


      {editing && o && (
        <EventDialog
          event={editing.event} defaults={{ date: editing.date, ownerEmployeeId: editing.ownerEmployeeId }} opts={o} rooms={rooms.data?.items ?? []}
          canReserve={o.can_reserve && session.hasModule('room')}
          vehicles={vehicles.data?.items ?? []}
          canReserveVehicle={session.hasModule('vehicle') && session.can('vehicle.use:create')}
          onClose={() => setEditing(null)} onSaved={(m, w) => void onSaved(m, w)}
        />
      )}
    </>
  )
}

function addWeek(monday: string, n: number): string {
  const [y, m, d] = monday.split('-').map(Number)
  const t = new Date(y ?? 1970, (m ?? 1) - 1, (d ?? 1) + n * 7)
  return `${t.getFullYear()}-${String(t.getMonth() + 1).padStart(2, '0')}-${String(t.getDate()).padStart(2, '0')}`
}
