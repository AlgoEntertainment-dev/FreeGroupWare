import { describe, expect, it } from 'vitest'
import { addPeople, personHint, removePerson, splitInvalid, unpicked } from './pickPeople'

const p = (id: number, name = `人${id}`) => ({ id, name, department: '営業部', login_id: `u${id}` })

describe('人を選ぶ欄', () => {
  it('同じ人は 1 回だけ。自分は選べない。選んだ順を保つ', () => {
    const got = addPeople([p(2)], [p(3), p(2), p(1), p(3), p(4)], 1)
    expect(got.map((x) => x.id)).toEqual([2, 3, 4])
  })

  it('外すと、その人だけがいなくなる', () => {
    expect(removePerson([p(2), p(3), p(4)], 3).map((x) => x.id)).toEqual([2, 4])
  })

  it('候補には、選んだ人と自分を出さない', () => {
    expect(unpicked([p(1), p(2), p(3)], [p(2)], 1).map((x) => x.id)).toEqual([3])
  })

  it('選べない宛先を分けて示す', () => {
    const { valid, invalid } = splitInvalid([p(2), p(3), p(4)], [3])
    expect(valid.map((x) => x.id)).toEqual([2, 4])
    expect(invalid.map((x) => x.id)).toEqual([3])
  })

  it('補足は部署とログイン ID（無いものは出さない）', () => {
    expect(personHint(p(5))).toBe('営業部・u5')
    expect(personHint({ id: 6, name: '管理者', department: '', login_id: 'admin' })).toBe('admin')
  })
})
