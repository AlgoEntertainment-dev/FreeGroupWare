/**
 * 宛先を「一覧から選ぶ」ポップアップ（社内メールの宛先など。UserPicker から開く）。
 *
 * - 宛先の欄は「探していないときは候補を出さない」決まり（人が増えても欄が縦に伸びないため）。
 *   このポップアップは、その決まりを変えずに足した、もう 1 つの道（一覧から選ぶ）
 * - 一覧は、並べ替え（名前・部署・ログイン ID）・部署で絞る・文字で絞るができ、ページに切って出す
 * - 1 人ずつ「＋ 追加」でき、チェックして「選んだ ○ 人を宛先に入れる」でまとめても入れられる。
 *   すでに宛先に入っている人は「選択済み」と出し、二重には足せない
 * - 足すだけで、宛先を外すことはしない。閉じても、いままで選んだ宛先は消えない
 * - 文字の絞り込みは親機で行う（かなでも探せるようにするため）。部署だけを選んだときは、その部署の名前で親機に問い合わせる
 * - キーボードだけで操作できる（開くと絞り込みの欄に入る。Esc・背景・「閉じる」で閉じる）
 * - 部署をそのまま宛先に入れるところは、親機の口ができるまで差し込み口（departmentOptions・onAddDepartment）だけを用意している
 */
import { useEffect, useId, useRef, useState } from 'react'
import { SortNote, SortTh, listSorter } from './SortHeader'
import type { ListSorter } from './SortHeader'
import { ErrorBox, Notice } from './ui'
import {
  PICKER_SORTS, checkPage, departmentChoices, pageAllChecked, pickerListState, pickerRows, pickerSearchKey,
  selectedSummary, toggleChecked,
} from './pickList'
import type { PickerDepartment, PickerListState } from './pickList'
import type { PickerPerson } from './pickPeople'

/** 並べ替えられる項目の鍵（名前・部署・ログイン ID）。 */
type PickerSortKey = keyof typeof PICKER_SORTS

interface Props {
  /** 欄の名前（「宛先」など）。見出し・ボタンの文字に使う */
  label: string
  /** 一覧を読む（言葉が空なら、はじめの一覧）。宛先の欄と同じ口を使う */
  load: (q: string) => Promise<PickerPerson[]>
  /** いま宛先に入っている人（二重に足さないため） */
  selected: PickerPerson[]
  selfId?: number
  /** 選んだ人を宛先に足す（外すことはしない） */
  onAdd: (people: PickerPerson[]) => void
  onClose: () => void
  /** 宛先に入れられる部署の一覧（親機の口ができるまでは差し込み口。渡さないあいだは、部署は絞り込みだけに使う） */
  departmentOptions?: PickerDepartment[]
  /** いま宛先に入っている部署 */
  selectedDepartments?: PickerDepartment[]
  /** 部署を宛先に足す */
  onAddDepartment?: (d: PickerDepartment) => void
  /** 1 ページに出す人数 */
  perPage?: number
}

export function UserPickerDialog({
  label, load, selected, selfId, onAdd, onClose, departmentOptions, selectedDepartments = [], onAddDepartment, perPage = 10,
}: Props) {
  const id = useId()
  const [tab, setTab] = useState<'people' | 'departments'>('people')
  const [text, setText] = useState('')
  const [department, setDepartment] = useState('')
  const [page, setPage] = useState(1)
  const [checked, setChecked] = useState<PickerPerson[]>([])
  const [people, setPeople] = useState<PickerPerson[]>([])
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState<unknown>(null)
  // 部署の選択肢は、はじめに読んだ一覧から作る（絞り込んだあとの一覧で、選択肢が減らないように）
  const [seenDepartments, setSeenDepartments] = useState<string[]>([])
  const seq = useRef(0)
  const textInput = useRef<HTMLInputElement>(null)

  // 並べ替えは一覧の共通の決まり（listSort）に合わせる。ポップアップは URL を変えないので、条件はこの中だけで持つ
  const [cond, setCond] = useState<Record<string, string>>({})
  const sorter = listSorter({
    get: (key: string, def = '') => cond[key] ?? def,
    set: (patch) => {
      setCond((c) => {
        const next = { ...c }
        for (const [k, v] of Object.entries(patch)) {
          if (v === undefined || v === '' || v === false) delete next[k]
          else next[k] = String(v)
        }
        return next
      })
      // 並べ替えを変えたら 1 ページ目に戻す（一覧の決まりと同じ）
      setPage(1)
    },
  }, PICKER_SORTS)

  const key = pickerSearchKey(text, department)

  // 一覧を読む。部署を選び直したとき・開いたときはすぐに、文字を打っているあいだは打ち終えてから問い合わせる。
  // 遅れて届いた古い答えは使わない
  useEffect(() => {
    const n = ++seq.current
    setLoading(true)
    const run = () => {
      load(key)
        .then((items) => {
          if (seq.current !== n) return
          setPeople(items)
          setLoadError(null)
          setSeenDepartments((cur) => (cur.length > 0 ? cur : departmentChoices(items)))
        })
        .catch((e: unknown) => {
          if (seq.current === n) setLoadError(e)
        })
        .finally(() => {
          if (seq.current === n) setLoading(false)
        })
    }
    if (text.trim() === '') {
      run()
      return
    }
    const t = window.setTimeout(run, 250)
    return () => window.clearTimeout(t)
  }, [key, text, load])

  // 開いたら絞り込みの欄に入る（キーボードだけでも、すぐ探せる）
  useEffect(() => {
    textInput.current?.focus()
  }, [])

  // Esc でこのポップアップだけを閉じる（下の画面の Esc には渡さない）
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.stopImmediatePropagation()
      onClose()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [onClose])

  const selectedIds = selected.map((p) => p.id)
  const hidden = selfId === undefined ? people : people.filter((p) => p.id !== selfId)
  const shown = pickerRows(hidden, { department, page, perPage }, sorter.sort)
  const choices = departmentOptions ? departmentChoices(people, departmentOptions) : seenDepartments
  const filtered = department !== '' || text.trim() !== ''

  const addOne = (p: PickerPerson) => {
    onAdd([p])
    setChecked((c) => c.filter((x) => x.id !== p.id))
  }
  const addChecked = () => {
    if (checked.length === 0) return
    onAdd(checked)
    setChecked([])
    onClose()
  }
  const clearFilters = () => {
    setText('')
    setDepartment('')
    setPage(1)
  }
  // 絞り込みの欄で Enter を押しても、後ろの画面のフォーム（社内メールの「送る」など）を動かさない
  const keepEnter = (e: { key: string; preventDefault: () => void }) => {
    if (e.key === 'Enter') e.preventDefault()
  }

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label={`${label}を一覧から選ぶ`} onClick={(e) => { e.stopPropagation(); onClose() }}>
      <div className="dialog wide picker-dialog" onClick={(e) => e.stopPropagation()}>
        <div className="picker-dialog-body">
          <h2>{label}を一覧から選ぶ</h2>
          <p className="picker-current text-sm" role="status">
            いまの{label}（{selected.length} 人{selectedDepartments.length > 0 ? `・部署 ${selectedDepartments.length}` : ''}）：
            {selectedSummary(selected)}
            {selectedDepartments.length > 0 && `／${selectedDepartments.map((d) => d.name).join('、')}`}
          </p>
          <div className="picker-tabs">
            <button type="button" className={`btn btn-sm${tab === 'people' ? ' active' : ''}`} aria-pressed={tab === 'people'} onClick={() => setTab('people')}>
              人から選ぶ
            </button>
            <button type="button" className={`btn btn-sm${tab === 'departments' ? ' active' : ''}`} aria-pressed={tab === 'departments'} onClick={() => setTab('departments')}>
              部署から選ぶ
            </button>
          </div>

          {tab === 'people' ? (
            <>
              <div className="picker-filters">
                <div className="field">
                  <label htmlFor={`${id}-dept`}>部署</label>
                  <select
                    id={`${id}-dept`} value={department} onKeyDown={keepEnter}
                    onChange={(e) => { setDepartment(e.target.value); setPage(1) }}
                  >
                    <option value="">すべての部署</option>
                    {choices.map((name) => (
                      <option key={name} value={name}>{name}</option>
                    ))}
                  </select>
                </div>
                <div className="field">
                  <label htmlFor={`${id}-q`}>名前・ログイン ID・かなで絞り込む</label>
                  <input
                    id={`${id}-q`} ref={textInput} type="text" value={text} autoComplete="off" placeholder="例: やまだ・u12"
                    onKeyDown={keepEnter} onChange={(e) => { setText(e.target.value); setPage(1) }}
                  />
                </div>
                <button type="button" className="btn btn-sm" onClick={clearFilters} disabled={!filtered}>絞り込みをやめる</button>
              </div>
              <ErrorBox error={loadError} />
              <SortNote sorter={sorter} />
              <PickerPeopleTable
                view={pickerListState(loading, shown.rows.length)} label={label} rows={shown.rows} sorter={sorter}
                selectedIds={selectedIds} checked={checked} filtered={filtered}
                onCheck={(p) => setChecked((c) => toggleChecked(c, p))}
                onCheckPage={(on) => setChecked((c) => checkPage(c, shown.rows, selectedIds, on))}
                onAdd={addOne}
              />
              <PickerPager page={shown.page} last={shown.last} total={shown.total} onPage={setPage} />
            </>
          ) : (
            <PickerDepartmentTable
              label={label} departments={departmentOptions} selected={selectedDepartments} onAdd={onAddDepartment}
            />
          )}
        </div>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>閉じる</button>
          <button type="button" className="btn btn-save" onClick={addChecked} disabled={checked.length === 0}>
            選んだ {checked.length} 人を{label}に入れる
          </button>
        </div>
      </div>
    </div>
  )
}

/** 一覧の表（並べ替えられる見出し・チェック・1 人ずつの追加）。 */
export function PickerPeopleTable({
  view, label, rows, sorter, selectedIds, checked, filtered, onCheck, onCheckPage, onAdd,
}: {
  view: PickerListState
  label: string
  rows: PickerPerson[]
  sorter: ListSorter<PickerSortKey>
  /** すでに宛先に入っている人（二重に足せない） */
  selectedIds: number[]
  checked: PickerPerson[]
  /** 絞り込んでいるか（当てはまる人がいないときの案内を変える） */
  filtered?: boolean
  onCheck: (p: PickerPerson) => void
  onCheckPage: (on: boolean) => void
  onAdd: (p: PickerPerson) => void
}) {
  const picked = new Set(selectedIds)
  const on = new Set(checked.map((p) => p.id))
  const allOn = pageAllChecked(checked, rows, selectedIds)
  return (
    <div className="table-wrap picker-table-wrap">
      <table className="data picker-table" aria-label={`${label}にできる人の一覧`}>
        <thead>
          <tr>
            <th className="mail-check">
              <input
                type="checkbox" checked={allOn} disabled={view !== 'people'} aria-label="このページの人をまとめて選ぶ"
                onChange={(e) => onCheckPage(e.target.checked)}
              />
            </th>
            <SortTh sorter={sorter} k="name" />
            <SortTh sorter={sorter} k="department" />
            <SortTh sorter={sorter} k="login_id" />
            <th className="actions">{label}に入れる</th>
          </tr>
        </thead>
        <tbody>
          {view === 'loading' && (
            <tr><td colSpan={5} className="picker-empty text-sm text-weak">探しています…</td></tr>
          )}
          {view === 'empty' && (
            <tr>
              <td colSpan={5} className="picker-empty text-sm text-weak">
                {filtered ? '当てはまる人がいません。部署や文字の絞り込みを変えてください。' : `${label}にできる人がいません。`}
              </td>
            </tr>
          )}
          {view === 'people' && rows.map((p) => {
            const already = picked.has(p.id)
            return (
              <tr key={p.id} className={already ? 'is-picked' : undefined}>
                <td className="mail-check">
                  <input
                    type="checkbox" checked={on.has(p.id)} disabled={already} aria-label={`${p.name}を選ぶ`}
                    onChange={() => onCheck(p)}
                  />
                </td>
                <td className="picker-name">{p.name}</td>
                <td>{p.department}</td>
                <td>{p.login_id}</td>
                <td className="actions">
                  {already ? (
                    <span className="picker-picked">選択済み</span>
                  ) : (
                    <button type="button" className="btn btn-sm" onClick={() => onAdd(p)}>＋ 追加</button>
                  )}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

/**
 * 部署の一覧（部署の行を選ぶと、その部署が宛先に入る）。
 * 親機の口ができるまでは departments を渡せないので、そのあいだは作っている最中であることを出す。
 */
export function PickerDepartmentTable({ label, departments, selected = [], onAdd }: {
  label: string
  departments?: PickerDepartment[]
  selected?: PickerDepartment[]
  onAdd?: (d: PickerDepartment) => void
}) {
  if (!departments || !onAdd) {
    return (
      <Notice tone="info" title="部署をそのまま宛先に入れられるようにしています">
        <p className="mb-0">
          いまは「人から選ぶ」で部署を選ぶと、その部署の人を一覧から選べます。
        </p>
      </Notice>
    )
  }
  const picked = new Set(selected.map((d) => d.id))
  if (departments.length === 0) {
    return <p className="picker-empty text-sm text-weak">{label}に入れられる部署がありません。</p>
  }
  return (
    <div className="table-wrap picker-table-wrap">
      <table className="data picker-table" aria-label={`${label}にできる部署の一覧`}>
        <thead>
          <tr>
            <th>部署</th>
            <th>人数</th>
            <th className="actions">{label}に入れる</th>
          </tr>
        </thead>
        <tbody>
          {departments.map((d) => {
            const already = picked.has(d.id)
            return (
              <tr key={d.id} className={already ? 'is-picked' : undefined}>
                <td className="picker-name">{d.name}</td>
                <td>{d.count === undefined ? '' : `${d.count} 人`}</td>
                <td className="actions">
                  {already ? (
                    <span className="picker-picked">選択済み</span>
                  ) : (
                    <button type="button" className="btn btn-sm" onClick={() => onAdd(d)}>＋ 追加</button>
                  )}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

/** ページ送り（前へ・次へ）。 */
export function PickerPager({ page, last, total, onPage }: {
  page: number
  last: number
  total: number
  onPage: (page: number) => void
}) {
  if (total === 0) return null
  if (last <= 1) {
    return <div className="pagination"><span className="info">全 {total} 人</span></div>
  }
  return (
    <div className="pagination">
      <button type="button" className="btn btn-sm" disabled={page <= 1} onClick={() => onPage(page - 1)}>← 前へ</button>
      <span className="info">全 {total} 人（{page} / {last} ページ）</span>
      <button type="button" className="btn btn-sm" disabled={page >= last} onClick={() => onPage(page + 1)}>次へ →</button>
    </div>
  )
}
