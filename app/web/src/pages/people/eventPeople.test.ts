import { describe, expect, it } from 'vitest'
import { ApiError } from '../../api/client'
import type { Person, ScheduleGrant } from '../../api/schedule'
import { isVersionConflict, matchPeople, ownerChoices, pickerPeople, recordLines, selectShown, togglePerson } from './eventPeople'

const people: Person[] = [
  { id: 1, name: '佐藤 花子', department: '営業部', login_id: 'sato' },
  { id: 2, name: '鈴木 一郎', department: '営業部', login_id: 'suzuki' },
  { id: 3, name: '田中 太郎', department: '製造部', login_id: 'Tanaka' },
  { id: 4, name: '無効 次郎', department: '製造部', login_id: 'mukou', inactive: true, inactive_reason: 'ログインが無効' },
  { id: 5, name: '現場 四郎', department: '製造部' },
]

const grant = (over: Partial<ScheduleGrant>): ScheduleGrant => ({
  delegation_id: 1, owner_user_id: 10, owner_employee_id: 20, owner_name: '高橋 三郎', level: 'edit', level_label: '作る・変える',
  include_private: false, can_create: true, can_delete: false, ...over,
})

describe('参加者を探す・選ぶ', () => {
  it('名前・部署・ログイン ID で探せる（大文字・小文字は区別しない。空白で区切ると、どの言葉にも合う人）', () => {
    expect(matchPeople(people, '').map((p) => p.id)).toEqual([1, 2, 3, 4, 5])
    expect(matchPeople(people, '鈴木').map((p) => p.id)).toEqual([2])
    expect(matchPeople(people, '製造').map((p) => p.id)).toEqual([3, 4, 5])
    expect(matchPeople(people, 'tanaka').map((p) => p.id)).toEqual([3])
    expect(matchPeople(people, '営業 sato').map((p) => p.id)).toEqual([1])
    expect(matchPeople(people, '佐藤 花子').map((p) => p.id)).toEqual([1])
  })

  it('表示中の人をすべて選ぶ: 無効の人は選ばず、同じ人は 1 回。増えた人数を返す', () => {
    const { next, added } = selectShown(new Set([3]), matchPeople(people, '製造'))
    expect([...next].sort()).toEqual([3, 5])
    expect(added).toBe(1)
    const again = selectShown(next, matchPeople(people, '製造'))
    expect(again.added).toBe(0)
    expect(again.next.size).toBe(2)
  })

  it('無効の人は新しく選べないが、前から入っている人は外せる', () => {
    const inactive = people[3]!
    expect(togglePerson(new Set(), inactive, true).has(4)).toBe(false)
    expect(togglePerson(new Set([4]), inactive, false).has(4)).toBe(false)
    expect(togglePerson(new Set(), people[0]!, true).has(1)).toBe(true)
  })

  it('退職した前からの参加者は、一覧の先頭に「無効」として出す（外せるように）', () => {
    const current: Person[] = [{ id: 9, name: '退職 一郎', department: '営業部', inactive: true, inactive_reason: '退職' }, people[0]!]
    const rows = pickerPeople(people, new Set([9, 1]), current)
    expect(rows[0]).toMatchObject({ id: 9, inactive: true, inactive_reason: '退職' })
    expect(rows).toHaveLength(people.length + 1)
    // 外した人は出さない
    expect(pickerPeople(people, new Set([1]), current)).toHaveLength(people.length)
  })
})

describe('誰の予定・記録', () => {
  it('自分と、「作る・変える」以上で任せてくれた人だけを選べる', () => {
    const choices = ownerChoices({
      self_employee_id: 1, people,
      delegations: [grant({}), grant({ owner_employee_id: 21, owner_name: '見るだけ 太郎', level: 'view', can_create: false })],
    })
    expect(choices).toEqual([
      { value: '1', label: '自分（佐藤 花子）' },
      { value: '20', label: '高橋 三郎（代理で入れる）' },
    ])
    // 社員名簿とひも付かない人は、任された人の予定だけ
    expect(ownerChoices({ self_employee_id: null, people, delegations: [grant({})] })).toEqual([{ value: '20', label: '高橋 三郎（代理で入れる）' }])
  })

  it('作った人・最後に変えた人に「代理」の印', () => {
    expect(recordLines({ created_by: '鈴木 一郎', updated_by: '佐藤 花子', created_by_proxy: true, updated_by_proxy: false })).toEqual([
      { label: '作った人', name: '鈴木 一郎', proxy: true },
      { label: '最後に変えた人', name: '佐藤 花子', proxy: false },
    ])
  })

  it('版の競合（409 conflict）だけを「ほかの人が先に変えた」とする（部屋の重なりは違う）', () => {
    expect(isVersionConflict(new ApiError(409, 'conflict', '', '', {}))).toBe(true)
    expect(isVersionConflict(new ApiError(409, 'room_conflict', '', '', {}))).toBe(false)
    expect(isVersionConflict(new ApiError(403, 'not_editable', '', '', {}))).toBe(false)
    expect(isVersionConflict(new Error('x'))).toBe(false)
  })
})
