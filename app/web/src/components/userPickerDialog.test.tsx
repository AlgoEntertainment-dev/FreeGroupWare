import { describe, expect, it } from 'vitest'
import type { ReactElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { listSorter } from './SortHeader'
import { PickerDepartmentTable, PickerPager, PickerPeopleTable, UserPickerDialog } from './UserPickerDialog'
import {
  PICKER_SORTS, checkPage, departmentChoices, departmentCount, pageAllChecked, pagePeople, pickerListState, pickerRows,
  pickerSearchKey, selectedSummary, sortPeople, toggleChecked, toggleDepartmentChildren,
} from './pickList'
import type { PickerDepartment } from './pickList'
import type { PickerPerson } from './pickPeople'
import { addPeople } from './pickPeople'

// 宛先を「一覧から選ぶ」ポップアップ（部品を HTML にして確かめる。親機への要求はしない）。
//
// - ボタンで開く一覧。並べ替え（名前・部署・ログイン ID）・部署で絞る・文字で絞るができ、ページに切って出す
// - すでに宛先に入っている人は「選択済み」と出し、二重には足せない
// - 足すだけで、宛先を外すことはしない（閉じても、いままで選んだ宛先は消えない）

const html = (el: ReactElement) => renderToStaticMarkup(el)
const noop = () => {}

const p = (id: number, name: string, department: string, login_id: string): PickerPerson => ({ id, name, department, login_id })

// 名前はかなで並べ替えられる（さ → す → た → や）。田中さんはどの部署にも入っていない
const people = [
  p(2, 'やまだ たろう', '営業部', 'u02'),
  p(3, 'すずき はなこ', '総務部', 'u10'),
  p(4, 'さとう じろう', '営業部', 'u07'),
  p(5, 'たなか さぶろう', '', 'u01'),
]
const ids = (list: PickerPerson[]) => list.map((x) => x.id)

/** 並べ替えの状態（URL は使わないので、この中だけで持つ）。 */
const sorterOf = (sort = '', order = '') =>
  listSorter({ get: (k: string, def = '') => (k === 'sort' ? sort : k === 'order' ? order : def), set: noop }, PICKER_SORTS)

describe('一覧の並べ替え', () => {
  it('指定が無いときは、親機が返した順のまま', () => {
    expect(ids(sortPeople(people, null))).toEqual([2, 3, 4, 5])
    expect(ids(sortPeople(people, { key: 'unknown', dir: 'asc' }))).toEqual([2, 3, 4, 5])
  })

  it('名前で並べ替えられる（逆順にもできる）', () => {
    expect(ids(sortPeople(people, { key: 'name', dir: 'asc' }))).toEqual([4, 3, 5, 2])
    expect(ids(sortPeople(people, { key: 'name', dir: 'desc' }))).toEqual([2, 5, 3, 4])
  })

  it('ログイン ID で並べ替えられる', () => {
    expect(ids(sortPeople(people, { key: 'login_id', dir: 'asc' }))).toEqual([5, 2, 4, 3])
    expect(ids(sortPeople(people, { key: 'login_id', dir: 'desc' }))).toEqual([3, 4, 2, 5])
  })

  it('部署で並べ替えると、同じ部署がまとまり（同じ部署の中は名前の順）、部署の無い人はどちらの向きでも最後', () => {
    const asc = ids(sortPeople(people, { key: 'department', dir: 'asc' }))
    const desc = ids(sortPeople(people, { key: 'department', dir: 'desc' }))
    expect(asc.at(-1)).toBe(5)
    expect(desc.at(-1)).toBe(5)
    // 営業部の 2 人は隣り合い、その中は名前の順（さとう → やまだ）
    expect(asc.join(',')).toContain('4,2')
    expect(desc.join(',')).toContain('4,2')
    // 向きを変えると、部署の並びは逆になる
    expect(asc.slice(0, 3)).not.toEqual(desc.slice(0, 3))
  })
})

describe('一覧の絞り込み', () => {
  it('文字を入れていればその文字を、部署だけを選んでいれば部署の名前を親機へ送る', () => {
    expect(pickerSearchKey('やまだ', '')).toBe('やまだ')
    expect(pickerSearchKey('', '営業部')).toBe('営業部')
    // 文字と部署を重ねたときは、文字で親機に探してもらい、部署は画面で絞る
    expect(pickerSearchKey(' やまだ ', '営業部')).toBe('やまだ')
    expect(pickerSearchKey('', '')).toBe('')
  })

  it('部署で絞れる（部署の名前が名前・ログイン ID に含まれる人は混ざらない）', () => {
    expect(ids(pickerRows(people, { department: '営業部', page: 1, perPage: 10 }, null).rows)).toEqual([2, 4])
    expect(ids(pickerRows(people, { department: '', page: 1, perPage: 10 }, null).rows)).toEqual([2, 3, 4, 5])
  })

  it('文字の絞り込みと部署の絞り込みを重ねられる', () => {
    // 親機が「う」で絞って返した人を、さらに営業部で絞る
    const fromServer = [people[0] as PickerPerson, people[1] as PickerPerson, people[3] as PickerPerson]
    const got = pickerRows(fromServer, { department: '営業部', page: 1, perPage: 10 }, { key: 'name', dir: 'asc' })
    expect(ids(got.rows)).toEqual([2])
    expect(got.total).toBe(1)
  })

  it('部署の選択肢は、親機の一覧があればそれ、無ければ読んだ人の部署から作る', () => {
    expect(departmentChoices(people)).toEqual(['営業部', '総務部'])
    const options: PickerDepartment[] = [{ id: 1, name: '営業部' }, { id: 2, name: '製造部' }]
    expect(departmentChoices(people, options)).toEqual(['営業部', '製造部'])
  })
})

describe('一覧のページ送り', () => {
  it('ページに切って出す（人が増えても、縦に伸び切らない）', () => {
    const first = pagePeople(people, 1, 2)
    expect(ids(first.rows)).toEqual([2, 3])
    expect(first.last).toBe(2)
    expect(first.total).toBe(4)
    expect(ids(pagePeople(people, 2, 2).rows)).toEqual([4, 5])
  })

  it('範囲の外のページを指していたら、いちばん近いページを出す', () => {
    expect(pagePeople(people, 9, 2).page).toBe(2)
    expect(pagePeople(people, 0, 2).page).toBe(1)
    expect(pagePeople([], 3, 10)).toEqual({ rows: [], page: 1, last: 1, total: 0 })
  })

  it('1 ページに収まるときは件数だけ、そうでなければ前へ・次へを出す', () => {
    expect(html(<PickerPager page={1} last={1} total={4} onPage={noop} />)).toContain('全 4 人')
    expect(html(<PickerPager page={1} last={1} total={0} onPage={noop} />)).toBe('')
    const out = html(<PickerPager page={2} last={3} total={24} onPage={noop} />)
    expect(out).toContain('全 24 人（2 / 3 ページ）')
    expect(out).toContain('← 前へ')
    expect(out).toContain('次へ →')
  })
})

describe('まとめて選ぶ', () => {
  it('チェックは付け外しでき、同じ人は 1 回だけ', () => {
    const one = toggleChecked([], people[0] as PickerPerson)
    expect(ids(one)).toEqual([2])
    expect(ids(toggleChecked(one, people[0] as PickerPerson))).toEqual([])
  })

  it('いまのページの人をまとめて選べる（すでに宛先に入っている人は入れない）', () => {
    const got = checkPage([], people, [3], true)
    expect(ids(got)).toEqual([2, 4, 5])
    // もう一度押すと、そのページの分だけ外れる
    expect(ids(checkPage(got, people, [3], false))).toEqual([])
  })

  it('チェックできる人が全員チェック済みかどうかが分かる', () => {
    expect(pageAllChecked([], people, [])).toBe(false)
    expect(pageAllChecked(checkPage([], people, [3], true), people, [3])).toBe(true)
    // 選べる人が 1 人もいないページでは、まとめてのチェックは付かない
    expect(pageAllChecked([], people, [2, 3, 4, 5])).toBe(false)
  })

  it('選んだ人を宛先に入れても、すでに入っている人は二重にならない', () => {
    const now = [people[0] as PickerPerson]
    expect(ids(addPeople(now, [people[0] as PickerPerson, people[1] as PickerPerson]))).toEqual([2, 3])
  })
})

describe('一覧の表の見え方', () => {
  const table = (over: Partial<Parameters<typeof PickerPeopleTable>[0]> = {}) =>
    html(
      <PickerPeopleTable
        view="people" label="宛先" rows={people} sorter={sorterOf()} selectedIds={[]} checked={[]}
        onCheck={noop} onCheckPage={noop} onAdd={noop} {...over}
      />,
    )

  it('名前・部署・ログイン ID を出し、1 人ずつ追加できる', () => {
    const out = table()
    expect(out).toContain('やまだ たろう')
    expect(out).toContain('営業部')
    expect(out).toContain('u02')
    expect(out).toContain('＋ 追加')
  })

  it('見出しを押すと並べ替えられる（並べ替えている見出しには印と aria-sort を付ける）', () => {
    const out = table({ sorter: sorterOf('name', 'desc') })
    expect(out).toContain('aria-sort="descending"')
    expect(out).toContain('▼')
    for (const label of ['名前', '部署', 'ログイン ID']) expect(out).toContain(label)
  })

  it('すでに宛先に入っている人は「選択済み」と出し、二重に足せない（追加もチェックもできない）', () => {
    const out = table({ selectedIds: [3] })
    expect(out).toContain('選択済み')
    expect(out).toContain('disabled="" aria-label="すずき はなこを選ぶ"')
    // ほかの人は、いままでどおり追加できる
    expect(out).toContain('aria-label="やまだ たろうを選ぶ"')
    expect(out).not.toContain('disabled="" aria-label="やまだ たろうを選ぶ"')
  })

  it('当てはまる人がいないときは、その旨を出す（絞り込んでいるかで案内を変える）', () => {
    expect(table({ view: 'empty', rows: [], filtered: true })).toContain('当てはまる人がいません。部署や文字の絞り込みを変えてください。')
    expect(table({ view: 'empty', rows: [] })).toContain('宛先にできる人がいません。')
    expect(table({ view: 'loading', rows: [] })).toContain('探しています…')
  })

  it('読み込む前・いないときは、まとめてのチェックを押せない', () => {
    expect(pickerListState(true, 0)).toBe('loading')
    expect(pickerListState(false, 0)).toBe('empty')
    expect(pickerListState(true, 3)).toBe('people')
    expect(table({ view: 'loading', rows: [] })).toContain('disabled="" aria-label="このページの人をまとめて選ぶ"')
  })
})

describe('部署の一覧', () => {
  const departments: PickerDepartment[] = [{ id: 1, name: '営業部', count: 4 }, { id: 2, name: '総務部' }]

  it('部署の行を選ぶと、その部署が宛先に入る', () => {
    const out = html(<PickerDepartmentTable label="宛先" departments={departments} onAdd={noop} />)
    expect(out).toContain('営業部')
    expect(out).toContain('4 人')
    expect(out).toContain('＋ 追加')
  })

  it('すでに宛先に入っている部署は「選択済み」と出す', () => {
    const out = html(<PickerDepartmentTable label="宛先" departments={departments} selected={[departments[0] as PickerDepartment]} onAdd={noop} />)
    expect(out).toContain('選択済み')
  })

  it('親機の口がまだ無いあいだは、作っている最中であることを出す', () => {
    const out = html(<PickerDepartmentTable label="宛先" onAdd={noop} />)
    expect(out).toContain('部署をそのまま宛先に入れられるようにしています')
    expect(out).not.toContain('＋ 追加')
  })

  it('入れられる部署が無いときは、その旨を出す', () => {
    expect(html(<PickerDepartmentTable label="宛先" departments={[]} onAdd={noop} />)).toContain('宛先に入れられる部署がありません。')
  })
})

describe('ポップアップの見え方', () => {
  const load = async () => people
  const dialog = (selected: PickerPerson[] = []) =>
    html(<UserPickerDialog label="宛先" load={load} selected={selected} onAdd={noop} onClose={noop} />)

  it('ダイアログとして開き、閉じるボタンと絞り込み・並べ替えの欄を出す', () => {
    const out = dialog()
    expect(out).toContain('role="dialog"')
    expect(out).toContain('aria-modal="true"')
    expect(out).toContain('宛先を一覧から選ぶ')
    expect(out).toContain('すべての部署')
    expect(out).toContain('名前・ログイン ID・かなで絞り込む')
    expect(out).toContain('絞り込みをやめる')
    expect(out).toContain('見出しの項目名を押すと、その順に並べ替えられます。')
    expect(out).toContain('閉じる')
  })

  it('いま宛先に入っている人が分かる（何も選んでいなければ、その旨）', () => {
    expect(dialog()).toContain('いまの宛先（0 人）：まだ選んでいません。')
    expect(dialog([people[0] as PickerPerson, people[1] as PickerPerson])).toContain('いまの宛先（2 人）：やまだ たろう、すずき はなこ')
    expect(selectedSummary(people, 2)).toBe('やまだ たろう、すずき はなこ ほか 2 人')
  })

  it('まとめて入れるボタンは、1 人も選んでいないあいだは押せない', () => {
    expect(dialog()).toContain('disabled="">選んだ 0 人を宛先に入れる</button>')
  })

  it('宛先を外すところは無い（閉じても、いままで選んだ宛先は消えない）', () => {
    const out = dialog([people[0] as PickerPerson])
    expect(out).not.toContain('を外す')
    expect(out).not.toContain('picker-remove')
  })
})

// 部署の「配下の部署も含める」の切り替え（2026-09-17・持ち主の指示で部署宛てを足したときに用意した）。
describe('部署の配下を含める', () => {
  const sales: PickerDepartment = { id: 1, name: '営業部', count: 12, countWithChildren: 20 }
  const make: PickerDepartment = { id: 2, name: '製造部', count: 5, countWithChildren: 5 }
  const list: PickerDepartment[] = [sales, make]
  const at = (l: PickerDepartment[], i: number): PickerDepartment => {
    const d = l[i]
    if (!d) throw new Error(`${i} 番目の部署がありません`)
    return d
  }

  it('既定は「その部署だけ」の人数を出す', () => {
    expect(departmentCount(sales)).toBe(12)
  })

  it('配下も含めると、その人数を出す', () => {
    expect(departmentCount({ ...sales, includeChildren: true })).toBe(20)
  })

  it('配下の人数が分からないときは、その部署だけの人数のまま', () => {
    expect(departmentCount({ id: 9, name: '総務部', count: 3, includeChildren: true })).toBe(3)
  })

  it('切り替えは、その部署だけを入れ替え、元の配列は変えない', () => {
    const next = toggleDepartmentChildren(list, 1)
    expect(at(next, 0).includeChildren).toBe(true)
    expect(at(next, 1).includeChildren).toBeUndefined()
    expect(sales.includeChildren).toBeUndefined()
  })

  it('もう一度切り替えると戻る', () => {
    expect(at(toggleDepartmentChildren(toggleDepartmentChildren(list, 1), 1), 0).includeChildren).toBe(false)
  })
})
