/**
 * 予定の参加者を選ぶ欄（名前・部署・ログイン ID で探す・表示中の人をすべて選ぶ・同じ人は 1 回・無効の人は選べない）。
 * 選び方の決まりは eventPeople.ts（画面の出し分けだけ。新しく加えられる人かは、サーバーが保存のときに確かめる）。
 */
import { useMemo, useState } from 'react'
import type { Person } from '../../api/schedule'
import { Field } from '../../components/ui'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { matchPeople, pickerPeople, selectShown, selectable, togglePerson } from './eventPeople'

export function AttendeePicker({ people, current, selected, onChange, error, disabled }: {
  /** 参加者に選べる人（在籍中の社員。ログインが無効の人は inactive） */
  people: Person[]
  /** 予定のいまの参加者（無効の印つき。退職した人など、選べる人の一覧にいない人も出すため） */
  current: Person[]
  selected: Set<number>
  onChange: (next: Set<number>) => void
  error?: string
  disabled?: boolean
}) {
  const [keyword, setKeyword] = useState('')
  const confirm = useConfirmPopup()
  const rows = useMemo(() => pickerPeople(people, selected, current), [people, selected, current])
  const shown = useMemo(() => matchPeople(rows, keyword), [rows, keyword])
  const addable = shown.filter((p) => selectable(p) && !selected.has(p.id)).length
  const k = keyword.trim()

  // 表示中の人をまとめて加える前に、何人を加えるかを確かめる（無効の人・選んでいる人は数えない）
  const selectAll = async () => {
    const { next, added } = selectShown(selected, shown)
    if (added === 0) return
    const ok = await confirm({
      title: `${added} 人を参加者に加えますか？`,
      message: (
        <p>
          {k ? `「${k}」で探した人のうち、` : '表示中の人のうち、'}まだ選んでいない {added} 人を加えます（「無効」の人は加えません）。
          参加者は全部で {next.size} 人になります。保存するまで、予定は変わりません。
        </p>
      ),
      confirmLabel: `${added} 人を加える`, variant: 'save',
    })
    if (ok) onChange(next)
  }
  const clearAll = async () => {
    if (selected.size === 0) return
    const ok = await confirm({
      title: '選んだ参加者をすべて外しますか？',
      message: <p>いま選んでいる {selected.size} 人を、参加者から外します。保存するまで、予定は変わりません。</p>,
      confirmLabel: 'すべて外す',
    })
    if (ok) onChange(new Set())
  }

  return (
    <Field
      label={`参加者（${selected.size}人を選んでいます）`} error={error}
      hint="名前・部署・ログイン ID で探せます（空白で区切ると、どの言葉にも合う人）。「無効」の人は新しく選べません。参加者の予定と重なるときは、登録した後にお知らせします。"
    >
      {(id) => (
        <div className="people-picker">
          <div className="pp-tools">
            <input
              id={id} type="text" value={keyword} placeholder="名前・部署・ログイン ID で探す" disabled={disabled}
              onChange={(e) => setKeyword(e.target.value)}
            />
            <button type="button" className="btn btn-sm" disabled={disabled || addable === 0} onClick={() => void selectAll()}>
              表示中の人をすべて選ぶ（{addable}人）
            </button>
            <button type="button" className="btn btn-sm" disabled={disabled || selected.size === 0} onClick={() => void clearAll()}>
              すべて外す
            </button>
          </div>
          <ul aria-label="参加者に選べる人">
            {shown.length === 0 && <li className="text-sm text-weak">該当する人がいません。</li>}
            {shown.map((p) => {
              const checked = selected.has(p.id)
              // 無効の人は、前から入っている（選んでいる）ときだけ、外すために触れる
              const locked = !selectable(p) && !checked
              return (
                <li key={p.id} className={p.inactive ? 'pp-inactive' : undefined}>
                  <label className="checkbox-inline">
                    <input
                      type="checkbox" checked={checked} disabled={disabled || locked}
                      onChange={(e) => onChange(togglePerson(selected, p, e.target.checked))}
                    />
                    {p.name}
                    <span className="text-sm text-weak">（{p.department || '部署なし'}{p.login_id ? `・${p.login_id}` : ''}）</span>
                    {p.inactive && <span className="badge badge-gray">無効{p.inactive_reason ? `（${p.inactive_reason}）` : ''}</span>}
                  </label>
                </li>
              )
            })}
          </ul>
        </div>
      )}
    </Field>
  )
}
