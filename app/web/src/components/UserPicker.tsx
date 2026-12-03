/**
 * 人を選ぶ欄（社内メールの宛先など。ほかの画面でも使える）。
 *
 * - 氏名・部署・ログイン ID で探し、何人でも選べる（同じ人は 1 回だけ。自分は選べない）
 * - 候補は探したときだけ出す（人が増えても欄が縦に伸びないよう、何も探していないときは出さず、親機へも問い合わせない）
 * - 名前が分からないときは「一覧から選ぶ」でポップアップを開き、並べ替え・部署・文字で絞りながら一覧から選ぶ
 *   （上の「探したときだけ出す」決まりは変えない。ポップアップは、それとは別の道）
 * - 選んだ人は、探していても探していなくても、いつも上に出す（いつでも外せる）
 * - 「全員を選択」は、全員宛て送信の権限を持つ人にだけ出す（allowAll）。押すと実際の人数を出して確かめてから全員宛てにする
 * - いまは選べない人（無効・削除・権限の無い人）は「送れない宛先」として赤く出し、外してもらう
 * - 画面の出し分けは利便性のため。宛先は親機でも必ず確かめる
 */
import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { useConfirmPopup } from './ConfirmPopup'
import { ErrorBox } from './ui'
import { UserPickerDialog } from './UserPickerDialog'
import { departmentCount, toggleDepartmentChildren } from './pickList'
import type { PickerDepartment } from './pickList'
import { addPeople, personHint, removePerson, unpicked } from './pickPeople'
import type { PickerPerson } from './pickPeople'

interface Props {
  label: string
  value: PickerPerson[]
  onChange: (next: PickerPerson[]) => void
  /** 候補を探す（空の文字なら、はじめの候補） */
  search: (q: string) => Promise<PickerPerson[]>
  selfId?: number
  /** 選んだ人のうち、いまは選べない人（親機が「送れない」と返した人） */
  invalidIds?: number[]
  /** 「全員を選択」を出すか（全員宛て送信の権限を持つ人だけ） */
  allowAll?: boolean
  toAll?: boolean
  /** 全員宛てにした・やめた（count は確かめた人数） */
  onToAllChange?: (on: boolean, count?: number) => void
  /** 送れる人全員の、いまの実際の人数 */
  countAll?: () => Promise<number>
  /**
   * 「一覧から選ぶ」で、そのまま宛先に入れられる部署の一覧。
   * 親機の口ができるまでの差し込み口（渡さないあいだは、ポップアップの部署は絞り込みだけに使う）
   */
  departmentOptions?: PickerDepartment[]
  /** 宛先に入れた部署 */
  departments?: PickerDepartment[]
  onDepartmentsChange?: (next: PickerDepartment[]) => void
  disabled?: boolean
  error?: string
  hint?: string
}

export function UserPicker({
  label, value, onChange, search, selfId, invalidIds = [], allowAll, toAll, onToAllChange, countAll,
  departmentOptions, departments, onDepartmentsChange, disabled, error, hint,
}: Props) {
  const id = useId()
  const confirm = useConfirmPopup()
  const [q, setQ] = useState('')
  const [results, setResults] = useState<PickerPerson[]>([])
  const [loading, setLoading] = useState(false)
  const [searchError, setSearchError] = useState<unknown>(null)
  const [allCount, setAllCount] = useState<number | null>(null)
  const [browsing, setBrowsing] = useState(false)
  const seq = useRef(0)
  const browseButton = useRef<HTMLButtonElement>(null)

  // ポップアップを閉じたら、開いたボタンに戻る（キーボードだけでも、そのまま操作を続けられる）
  const closeBrowse = useCallback(() => {
    setBrowsing(false)
    window.setTimeout(() => browseButton.current?.focus(), 0)
  }, [])

  // 打ち終えてから探す（1 文字ごとに問い合わせない）。遅れて届いた古い答えは使わない
  useEffect(() => {
    if (toAll) return
    const n = ++seq.current
    // 何も探していないときは候補を出さない（探しかけの答えが遅れて届いても、ここで捨てる）
    if (q.trim() === '') {
      setResults([])
      setSearchError(null)
      setLoading(false)
      return
    }
    const t = window.setTimeout(() => {
      setLoading(true)
      search(q)
        .then((items) => {
          if (seq.current === n) {
            setResults(items)
            setSearchError(null)
          }
        })
        .catch((e: unknown) => {
          if (seq.current === n) setSearchError(e)
        })
        .finally(() => {
          if (seq.current === n) setLoading(false)
        })
    }, 250)
    return () => window.clearTimeout(t)
  }, [q, search, toAll])

  const bad = new Set(invalidIds)
  const candidates = unpicked(results, value, selfId)

  const chooseAll = async () => {
    if (!countAll || !onToAllChange) return
    try {
      const n = await countAll()
      setAllCount(n)
      const ok = await confirm({
        title: `送れる人全員（${n} 人）を宛先にしますか？`,
        message: (
          <>
            <p>社内メールを使える人全員（あなたを除く {n} 人）に届きます。</p>
            <p>送るときに、そのときの実際の人数をもう一度確かめます。</p>
          </>
        ),
        confirmLabel: `全員（${n} 人）にする`,
        variant: 'submit',
      })
      if (ok) onToAllChange(true, n)
    } catch (e) {
      setSearchError(e)
    }
  }

  return (
    <div className={`field user-picker${error ? ' has-error' : ''}`}>
      <label htmlFor={toAll ? undefined : id}>{label}</label>
      {toAll ? (
        <div className="picker-all">
          <span className="picker-chip is-all">全員{allCount !== null ? `（${allCount} 人）` : ''}</span>
          <button type="button" className="btn btn-sm" onClick={() => onToAllChange?.(false)} disabled={disabled}>
            全員宛てをやめる
          </button>
        </div>
      ) : (
        <>
          {value.length > 0 && (
            <ul className="picker-chips" aria-label="選んだ人">
              {value.map((p) => (
                <li key={p.id} className={`picker-chip${bad.has(p.id) ? ' is-invalid' : ''}`}>
                  <span>{p.name}</span>
                  {p.department && <span className="text-sm text-weak">{p.department}</span>}
                  {bad.has(p.id) && <span className="picker-invalid-note">送れない宛先</span>}
                  <button
                    type="button" className="picker-remove" aria-label={`${p.name}を外す`}
                    onClick={() => onChange(removePerson(value, p.id))} disabled={disabled}
                  >
                    ×
                  </button>
                </li>
              ))}
            </ul>
          )}
          {departments && departments.length > 0 && (
            <ul className="picker-chips" aria-label="選んだ部署">
              {departments.map((d) => (
                <li key={`dept-${d.id}`} className="picker-chip is-department">
                  <span>{d.name}</span>
                  <span className="text-sm text-weak">
                    部署{departmentCount(d) === undefined ? '' : `・${departmentCount(d)} 人`}
                  </span>
                  {/* 配下の部署も含めるか（既定は、その部署だけ） */}
                  {d.countWithChildren !== undefined && d.countWithChildren !== d.count && (
                    <label className="picker-chip-opt">
                      <input
                        type="checkbox" checked={!!d.includeChildren} disabled={disabled}
                        onChange={() => onDepartmentsChange?.(toggleDepartmentChildren(departments, d.id))}
                      />
                      配下も
                    </label>
                  )}
                  <button
                    type="button" className="picker-remove" aria-label={`${d.name}を外す`}
                    onClick={() => onDepartmentsChange?.(removePerson(departments, d.id))} disabled={disabled}
                  >
                    ×
                  </button>
                </li>
              ))}
            </ul>
          )}
          <div className="picker-search">
            <input
              id={id} type="text" value={q} placeholder="名前・部署・ログイン ID で探す" autoComplete="off"
              onChange={(e) => setQ(e.target.value)} disabled={disabled}
              onKeyDown={(e) => {
                if (e.key !== 'Enter') return
                // この欄の Enter で、書いている途中のメールを送らない（探す欄であって、送る欄ではない）。
                // 候補が 1 人に絞れているときだけ、その人を宛先に入れる
                e.preventDefault()
                const only = enterPick(candidates)
                if (only) {
                  onChange(addPeople(value, [only], selfId))
                  setQ('')
                }
              }}
            />
            {/* 名前が分からないときの、もう 1 つの道（一覧から選ぶ）。この欄の「探したときだけ候補を出す」決まりは変えない */}
            <button
              type="button" className="btn btn-sm" ref={browseButton} onClick={() => setBrowsing(true)} disabled={disabled}
              aria-haspopup="dialog" aria-expanded={browsing}
            >
              一覧から選ぶ
            </button>
            {allowAll && (
              <button type="button" className="btn btn-sm" onClick={() => void chooseAll()} disabled={disabled}>
                全員を選択
              </button>
            )}
          </div>
          <ErrorBox error={searchError} />
          <PickerResults
            view={pickerListView(q, loading, candidates.length)} label={label} candidates={candidates} disabled={disabled}
            onAdd={(p) => onChange(addPeople(value, [p], selfId))}
          />
          {browsing && (
            <UserPickerDialog
              label={label} load={search} selected={value} selfId={selfId} onClose={closeBrowse}
              onAdd={(people) => onChange(addPeople(value, people, selfId))}
              departmentOptions={departmentOptions} selectedDepartments={departments}
              onAddDepartment={onDepartmentsChange ? (d) => onDepartmentsChange(addPeople(departments ?? [], [d])) : undefined}
            />
          )}
        </>
      )}
      {hint && <div className="hint">{hint}</div>}
      {error && <div className="field-error">{error}</div>}
    </div>
  )
}

/**
 * 探す欄で Enter を押したときに宛先へ入れる人。
 * 候補が 1 人に絞れているときだけ返す（誰にするかが決まらないうちは、何もしない）。
 * どの場合でも、Enter でメールを送らないのは呼ぶ側の決まり。
 */
export function enterPick(candidates: PickerPerson[]): PickerPerson | undefined {
  return candidates.length === 1 ? candidates[0] : undefined
}

/** 候補の欄に出すもの。idle: 案内だけ（候補を出さない）／loading: 探している最中／empty: いない／people: 候補 */
export type PickerListView = 'idle' | 'loading' | 'empty' | 'people'

/** 探していないとき（欄が空のとき）は idle。探しているあいだで、まだ 1 人も出せないときは loading。 */
export function pickerListView(q: string, loading: boolean, candidateCount: number): PickerListView {
  if (q.trim() === '') return 'idle'
  if (loading && candidateCount === 0) return 'loading'
  if (candidateCount === 0) return 'empty'
  return 'people'
}

/** 候補の欄（探していないときは、探し方の案内だけを出す）。 */
export function PickerResults({ view, label, candidates, disabled, onAdd }: {
  view: PickerListView
  label: string
  candidates: PickerPerson[]
  disabled?: boolean
  onAdd: (p: PickerPerson) => void
}) {
  if (view === 'idle') {
    return <p className="picker-idle text-sm text-weak">名前・部署・ログイン ID を入れて探してください。</p>
  }
  return (
    <ul className="picker-results" aria-label={`${label}の候補`}>
      {view === 'loading' ? (
        <li className="picker-empty text-sm text-weak">探しています…</li>
      ) : view === 'empty' ? (
        <li className="picker-empty text-sm text-weak">当てはまる人がいません。</li>
      ) : (
        candidates.map((p) => (
          <li key={p.id}>
            <button type="button" className="picker-result" disabled={disabled} onClick={() => onAdd(p)}>
              <span className="picker-result-name">{p.name}</span>
              <span className="text-sm text-weak">{personHint(p)}</span>
              <span className="picker-add" aria-hidden="true">＋ 追加</span>
            </button>
          </li>
        ))
      )}
    </ul>
  )
}
