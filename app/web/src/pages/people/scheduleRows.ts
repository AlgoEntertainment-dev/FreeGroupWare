/**
 * 予定の週の表の行（左の列に名前を出し、だれの予定か一目で分かるようにする）。
 *
 * - 予定は社員名簿の社員にひも付く（個人の予定の持ち主・参加者は社員）。表の行は社員名簿の在籍中の社員から作り、
 *   予定の無い社員も行を出す（社員名簿の人が予定表に出ないことが無いように）
 * - 1 行目は全社の予定、部署の行はその部署の予定（部署の予定）、社員の行はその人が持ち主の個人の予定と、
 *   その人が参加者になっている予定（部署・全社の予定でも出す）と、承認された休暇
 * - わたしの予定には、予定を任せてくれた人（代理）の行も出す
 * - 持ち主も参加者も表の行にいない個人の予定（社員名簿と結びついていない人が入れた予定など）は、最後の「担当の決まっていない予定」の行に出す
 * - 画面の出し分けだけに使う（見てよい予定はサーバーが決める。非公開の予定は「予定あり」で届く）
 */
import type { Person, ScheduleEvent, ScheduleLeave } from '../../api/schedule'
import { leaveOn, onDay } from '../../api/schedule'

export type ScheduleView = 'me' | 'dept' | 'all'

export interface ScheduleRow {
  key: string
  kind: 'company' | 'department' | 'person' | 'unassigned'
  /** 左の列に出す名前 */
  label: string
  /** 名前の下に小さく出す文（部署・「あなた」など） */
  sub?: string
  employeeId?: number
  departmentId?: number
  /** 見ている人本人の行 */
  self?: boolean
  /** 予定を任せてくれた人の行（わたしの予定に出す） */
  delegated?: boolean
}

/** 予定を任せてくれた人（わたしの予定に行を出す）。 */
export interface DelegatedOwner {
  employeeId: number
  name: string
  /** 任された段階（見るだけ など） */
  levelLabel: string
}

export interface RowInput {
  view: ScheduleView
  people: Person[]
  departments: { id: number; name: string }[]
  selfEmployeeId: number | null
  selfDepartmentId: number | null
  /** 部署のみんなで選んだ部署 */
  deptId: number | null
  /** その週の予定（担当の決まっていない予定の行を出すかに使う） */
  events: ScheduleEvent[]
  /** 予定を任せてくれた人（わたしの予定に、その人の行を出す） */
  delegatedOwners?: DelegatedOwner[]
}

const personRow = (p: Person, selfId: number | null, withDept: boolean): ScheduleRow => ({
  key: `p-${p.id}`, kind: 'person', label: p.name, employeeId: p.id,
  sub: p.id === selfId ? (withDept && p.department ? `あなた・${p.department}` : 'あなた') : (withDept ? p.department || '部署なし' : undefined),
  self: p.id === selfId,
})

const deptRow = (id: number, name: string): ScheduleRow => ({
  key: `d-${id}`, kind: 'department', label: name, sub: '部署の予定', departmentId: id,
})

/** 表の行（上から順）。 */
export function scheduleRows(input: RowInput): ScheduleRow[] {
  const { view, people, departments, selfEmployeeId, selfDepartmentId, deptId } = input
  const rows: ScheduleRow[] = [{ key: 'company', kind: 'company', label: '全社', sub: '全社の予定' }]
  const deptName = (id: number | null) => departments.find((d) => d.id === id)?.name ?? ''

  if (view === 'me') {
    if (selfDepartmentId !== null && deptName(selfDepartmentId)) rows.push(deptRow(selfDepartmentId, deptName(selfDepartmentId)))
    const me = people.find((p) => p.id === selfEmployeeId)
    if (me) rows.push(personRow(me, selfEmployeeId, true))
    // 予定を任せてくれた人の行（同じ人を 2 回は出さない）
    for (const o of input.delegatedOwners ?? []) {
      if (o.employeeId === selfEmployeeId || rows.some((r) => r.employeeId === o.employeeId)) continue
      const p = people.find((x) => x.id === o.employeeId)
      rows.push({
        key: `p-${o.employeeId}`, kind: 'person', label: p?.name ?? o.name, employeeId: o.employeeId,
        sub: `任されている（${o.levelLabel}）`, delegated: true,
      })
    }
  } else if (view === 'dept') {
    if (deptId !== null) {
      rows.push(deptRow(deptId, deptName(deptId)))
      for (const p of people.filter((x) => (x.department_id ?? null) === deptId)) rows.push(personRow(p, selfEmployeeId, false))
    }
  } else {
    // 全員: 部署ごとに、部署の予定の行と、その部署の社員の行（社員名簿の並び）。部署の無い社員は最後
    for (const d of departments) {
      const members = people.filter((x) => (x.department_id ?? null) === d.id)
      const hasDeptEvents = input.events.some((e) => e.scope === 'department' && e.department_id === d.id)
      if (members.length === 0 && !hasDeptEvents) continue
      rows.push(deptRow(d.id, d.name))
      for (const p of members) rows.push(personRow(p, selfEmployeeId, false))
    }
    const known = new Set(departments.map((d) => d.id))
    for (const p of people.filter((x) => x.department_id == null || !known.has(x.department_id))) {
      rows.push(personRow(p, selfEmployeeId, true))
    }
  }

  // 持ち主も参加者も表の行にいない個人の予定があれば、最後にその行を出す
  const shown = new Set(rows.filter((r) => r.kind === 'person').map((r) => r.employeeId))
  if (input.events.some((e) => e.scope === 'personal' && !involvesAny(e, shown))) {
    rows.push({ key: 'unassigned', kind: 'unassigned', label: '担当の決まっていない予定', sub: '社員名簿と結びついていない人の予定など' })
  }
  return rows
}

function involvesAny(e: ScheduleEvent, ids: Set<number | undefined>): boolean {
  if (e.owner_employee_id !== null && ids.has(e.owner_employee_id)) return true
  return e.attendees.some((a) => ids.has(a.id))
}

/** その行・その日に出す予定と休暇。 */
export function rowCell(
  row: ScheduleRow, day: string, events: ScheduleEvent[], leaves: ScheduleLeave[], shownPeople: Set<number | undefined>,
): { events: ScheduleEvent[]; leaves: ScheduleLeave[] } {
  const today = events.filter((e) => onDay(e, day))
  switch (row.kind) {
    case 'company':
      return { events: today.filter((e) => e.scope === 'company'), leaves: [] }
    case 'department':
      return { events: today.filter((e) => e.scope === 'department' && e.department_id === row.departmentId), leaves: [] }
    case 'person': {
      const id = row.employeeId
      return {
        // 持ち主の個人の予定と、参加者になっている予定（部署・全社の予定でも、参加者の本人の行に出す）
        events: today.filter((e) => (e.scope === 'personal' && e.owner_employee_id === id) || e.attendees.some((a) => a.id === id)),
        leaves: id === undefined ? [] : leaveOn(leaves, day, id),
      }
    }
    case 'unassigned':
      return { events: today.filter((e) => e.scope === 'personal' && !involvesAny(e, shownPeople)), leaves: [] }
  }
}

/** 行に出している社員（担当の決まっていない予定を分けるのに使う）。 */
export function shownPeople(rows: ScheduleRow[]): Set<number | undefined> {
  return new Set(rows.filter((r) => r.kind === 'person').map((r) => r.employeeId))
}
