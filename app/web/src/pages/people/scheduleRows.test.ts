import { describe, expect, it } from 'vitest'
import type { Person, ScheduleEvent, ScheduleLeave } from '../../api/schedule'
import { rowCell, scheduleRows, shownPeople } from './scheduleRows'

const people: Person[] = [
  { id: 1, name: '営業 一郎', department: '営業部', department_id: 10 },
  { id: 2, name: '営業 花子', department: '営業部', department_id: 10 },
  { id: 3, name: '製造 次郎', department: '製造部', department_id: 20 },
  { id: 4, name: '所属なし 四郎', department: '', department_id: null },
]
const departments = [{ id: 10, name: '営業部' }, { id: 20, name: '製造部' }, { id: 30, name: '総務部' }]

function ev(id: number, over: Partial<ScheduleEvent>): ScheduleEvent {
  return {
    id, title: `予定${id}`, start_at: '', end_at: '', start_date: '2026-09-14', start_time: '10:00', end_date: '2026-09-14', end_time: '11:00',
    time_text: '', all_day: false, scope: 'personal', scope_label: '', owner_employee_id: null, owner_name: '', department_id: null,
    department_name: '', room_id: null, room_name: '', vehicle_id: null, vehicle_name: '', location: '', note: '', is_private: false,
    masked: false, attendees: [], created_by: '', created_by_id: 1, updated_by: '', updated_by_id: 1, created_by_proxy: false,
    updated_by_proxy: false, can_edit: false, can_delete: false, via_delegation: false, version: 1, recurring: false, series_id: null,
    occurrence_date: '', occurrence_no: 0, repeat: null, ...over,
  }
}

const base = { people, departments, selfEmployeeId: 1, selfDepartmentId: 10, deptId: null, events: [] as ScheduleEvent[] }

describe('予定の表の行（左の列に名前）', () => {
  it('全員: 社員名簿の在籍中の人を、予定が無くても部署ごとに行に出す（部署の無い人は最後）', () => {
    const rows = scheduleRows({ ...base, view: 'all' })
    expect(rows.map((r) => r.label)).toEqual([
      '全社', '営業部', '営業 一郎', '営業 花子', '製造部', '製造 次郎', '所属なし 四郎',
    ])
    expect(rows.filter((r) => r.kind === 'department').every((r) => r.sub === '部署の予定')).toBe(true)
    expect(rows.find((r) => r.employeeId === 1)?.self).toBe(true)
    expect(rows.find((r) => r.employeeId === 4)?.sub).toBe('部署なし')
  })

  it('わたしの予定: 全社の予定・自分の部署の予定・自分の名前の行', () => {
    const rows = scheduleRows({ ...base, view: 'me' })
    expect(rows.map((r) => r.label)).toEqual(['全社', '営業部', '営業 一郎'])
    expect(rows[2]?.sub).toBe('あなた・営業部')
  })

  it('部署のみんな: 選んだ部署の人だけ', () => {
    const rows = scheduleRows({ ...base, view: 'dept', deptId: 20 })
    expect(rows.map((r) => r.label)).toEqual(['全社', '製造部', '製造 次郎'])
  })

  it('個人の予定は持ち主と参加者の行に、全社・部署の予定はそれぞれの行に出す。休暇はその人の行に出す', () => {
    const events = [
      ev(1, { owner_employee_id: 1, attendees: [{ id: 3, name: '製造 次郎', department: '製造部' }] }),
      ev(2, { scope: 'company' }),
      ev(3, { scope: 'department', department_id: 20 }),
    ]
    const leaves: ScheduleLeave[] = [
      { key: 'l1', employee_id: 2, employee_name: '営業 花子', date: '2026-09-14', unit: 'full', label: '休暇', own: false },
    ]
    const rows = scheduleRows({ ...base, view: 'all', events })
    const shown = shownPeople(rows)
    const cell = (label: string) => rowCell(rows.find((r) => r.label === label)!, '2026-09-14', events, leaves, shown)
    expect(cell('営業 一郎').events.map((e) => e.id)).toEqual([1])
    expect(cell('製造 次郎').events.map((e) => e.id)).toEqual([1])
    expect(cell('全社').events.map((e) => e.id)).toEqual([2])
    expect(cell('製造部').events.map((e) => e.id)).toEqual([3])
    expect(cell('営業 花子').leaves.map((l) => l.key)).toEqual(['l1'])
    expect(cell('営業部').events).toEqual([])
    // その日にかからない予定は出さない
    expect(rowCell(rows.find((r) => r.label === '営業 一郎')!, '2026-09-15', events, leaves, shown).events).toEqual([])
  })

  it('わたしの予定: 予定を任せてくれた人の行も出す（自分・同じ人は重ねない）', () => {
    const rows = scheduleRows({
      ...base, view: 'me',
      delegatedOwners: [
        { employeeId: 3, name: '製造 次郎', levelLabel: '作る・変える' },
        { employeeId: 3, name: '製造 次郎', levelLabel: '作る・変える' },
        { employeeId: 1, name: '営業 一郎', levelLabel: '見るだけ' },
      ],
    })
    expect(rows.map((r) => r.label)).toEqual(['全社', '営業部', '営業 一郎', '製造 次郎'])
    expect(rows[3]).toMatchObject({ employeeId: 3, delegated: true, sub: '任されている（作る・変える）' })
    // 任されている人の個人の予定は、その人の行に出る
    const events = [ev(5, { owner_employee_id: 3 })]
    expect(rowCell(rows[3]!, '2026-09-14', events, [], shownPeople(rows)).events.map((e) => e.id)).toEqual([5])
  })

  it('ほかの部署・全社の予定でも、参加者になっている人の行に出す（わたしの予定に出るように）', () => {
    const events = [
      ev(6, { scope: 'department', department_id: 20, attendees: [{ id: 1, name: '営業 一郎', department: '営業部' }] }),
      ev(7, { scope: 'company', attendees: [{ id: 1, name: '営業 一郎', department: '営業部' }] }),
      ev(8, { scope: 'department', department_id: 20 }),
    ]
    const rows = scheduleRows({ ...base, view: 'me', events })
    const mine = rows.find((r) => r.self)!
    expect(rowCell(mine, '2026-09-14', events, [], shownPeople(rows)).events.map((e) => e.id)).toEqual([6, 7])
  })

  it('持ち主も参加者も行にいない個人の予定は「担当の決まっていない予定」の行に出す（無ければ行を出さない）', () => {
    expect(scheduleRows({ ...base, view: 'all' }).some((r) => r.kind === 'unassigned')).toBe(false)
    const events = [ev(9, { owner_employee_id: null })]
    const rows = scheduleRows({ ...base, view: 'all', events })
    const last = rows[rows.length - 1]!
    expect(last.label).toBe('担当の決まっていない予定')
    expect(rowCell(last, '2026-09-14', events, [], shownPeople(rows)).events.map((e) => e.id)).toEqual([9])
  })
})
