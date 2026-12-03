/**
 * 「資料」の共有資料と、「リンク」の画面で共通に使う部品。
 *
 * - 対象部署の選び方（全社／部署）は、共有資料もリンクも同じ形（target_all・department_ids）なので、ここで 1 つにまとめる
 * - 資料の種類・リンクの分類は、どちらも「名前・表示順」だけの単純な分類で、登録・変更・削除の形も同じなので、
 *   ダイアログを 1 つにまとめて両方から使う
 */
import { useState } from 'react'
import type { DepartmentRef } from '../../api/library'
import { addTags } from '../../api/library'
import { DeleteDialog } from '../../components/DeleteDialog'
import { ErrorBox, Field, TextField } from '../../components/ui'

/* ------------------------------------------------------------ 対象部署 */

export interface TargetValue {
  targetAll: boolean
  departmentIds: number[]
}

/**
 * 対象部署の選択（全社／部署の複数選択）。
 * 全社を選べるのは canTargetAll のときだけ。部署は selectableIds に入っているものだけ選べる。
 */
export function TargetDepartmentsField({
  label = '対象部署', departments, selectableIds, canTargetAll, value, onChange, error,
}: {
  label?: string
  departments: DepartmentRef[]
  selectableIds: number[]
  canTargetAll: boolean
  value: TargetValue
  onChange: (value: TargetValue) => void
  error?: string
}) {
  const selectable = departments.filter((d) => selectableIds.includes(d.id))
  return (
    <Field label={label} required hint="ここで選んだ部署の人（全社なら全員）だけが見られます。" error={error}>
      {() => (
        <div>
          {canTargetAll && (
            <label className="checkbox-inline" style={{ marginBottom: 8 }}>
              <input
                type="checkbox"
                checked={value.targetAll}
                onChange={(e) => onChange({ targetAll: e.target.checked, departmentIds: e.target.checked ? [] : value.departmentIds })}
              />
              全社（すべての部署の人が見られます）
            </label>
          )}
          {!value.targetAll && (
            selectable.length === 0 ? (
              <p className="text-sm text-weak mb-0">選べる部署がありません。管理者にご確認ください。</p>
            ) : (
              <div className="weekday-row">
                {selectable.map((d) => (
                  <label className="checkbox-inline" key={d.id}>
                    <input
                      type="checkbox"
                      checked={value.departmentIds.includes(d.id)}
                      onChange={(e) => onChange({
                        targetAll: false,
                        departmentIds: e.target.checked
                          ? [...value.departmentIds, d.id]
                          : value.departmentIds.filter((id) => id !== d.id),
                      })}
                    />
                    {d.name}
                  </label>
                ))}
              </div>
            )
          )}
        </div>
      )}
    </Field>
  )
}

/* ------------------------------------------------------------ タグ */

export function TagsField({ value, onChange, error }: {
  value: string[]
  onChange: (value: string[]) => void
  error?: string
}) {
  const [text, setText] = useState('')
  const commit = () => {
    if (!text.trim()) return
    onChange(addTags(value, text))
    setText('')
  }
  return (
    <Field label="タグ" hint="Enter か「,」で区切って追加します。あとで一覧の絞り込みに使えます。" error={error}>
      {(id) => (
        <>
          <div className="btn-row">
            <input
              id={id} type="text" value={text} placeholder="タグを入力"
              onChange={(e) => setText(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ',') {
                  e.preventDefault()
                  commit()
                }
              }}
              style={{ flex: '1 1 200px', minWidth: 160 }}
            />
            <button type="button" className="btn btn-sm" onClick={commit} disabled={!text.trim()}>追加</button>
          </div>
          {value.length > 0 && (
            <div className="btn-row" style={{ marginTop: 8 }}>
              {value.map((t) => (
                <span className="filter-chip" key={t}>
                  {t}
                  <button
                    type="button" className="linklike" aria-label={`タグ「${t}」を外す`}
                    onClick={() => onChange(value.filter((x) => x !== t))}
                  >
                    ×
                  </button>
                </span>
              ))}
            </div>
          )}
        </>
      )}
    </Field>
  )
}

/* ------------------------------------------------------------ 資料の種類・リンクの分類 */

export interface CategoryLike {
  id: number
  name: string
  sort_order: number
  version: number
}

interface CategoryEdit {
  id: number
  name: string
  sort_order: number
  version: number
}

/**
 * 資料の種類・リンクの分類を管理するダイアログ（名前・表示順だけの単純な分類。登録・変更の形が
 * 共有資料とリンクで同じため、1 つの部品を両方から使う）。削除は共通の削除の確かめのダイアログを使う。
 */
export function CategoryManagerDialog<T extends CategoryLike>({
  title, itemLabel, kind, deletePath, items, onCreate, onUpdate, onDeleted, onClose,
}: {
  title: string
  /** 一覧・削除の確認に出す呼び方（例: 「資料の種類」「分類」）。 */
  itemLabel: string
  /** ごみ箱の種類の鍵（document_category・link_category）。 */
  kind: string
  /** 削除の経路（DELETE）を組み立てる。 */
  deletePath: (item: T) => string
  items: T[]
  onCreate: (name: string, sortOrder: number) => Promise<unknown>
  onUpdate: (id: number, name: string, sortOrder: number, version: number) => Promise<unknown>
  /** 削除して閉じたときに呼ぶ（一覧を読み直す・保存の文を出す）。 */
  onDeleted: (message: string) => void
  onClose: () => void
}) {
  const [editing, setEditing] = useState<CategoryEdit | null>(null)
  const [deleting, setDeleting] = useState<T | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)

  const startNew = () => {
    setError(null)
    setEditing({ id: 0, name: '', sort_order: (items.length + 1) * 10, version: 0 })
  }

  const save = async () => {
    if (!editing) return
    setBusy(true)
    setError(null)
    try {
      if (editing.id) await onUpdate(editing.id, editing.name, editing.sort_order, editing.version)
      else await onCreate(editing.name, editing.sort_order)
      setEditing(null)
    } catch (e) {
      setError(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={onClose}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        <ErrorBox error={error} />

        {items.length === 0 ? (
          <p className="text-weak">まだ{itemLabel}が登録されていません。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>名前</th><th className="num">表示順</th><th></th></tr>
              </thead>
              <tbody>
                {items.map((c) => (
                  <tr key={c.id}>
                    <td>{c.name}</td>
                    <td className="num">{c.sort_order}</td>
                    <td className="actions">
                      <button
                        type="button" className="btn btn-sm" disabled={busy}
                        onClick={() => { setError(null); setEditing({ id: c.id, name: c.name, sort_order: c.sort_order, version: c.version }) }}
                      >
                        編集
                      </button>{' '}
                      <button type="button" className="btn btn-sm btn-outline-danger" disabled={busy} onClick={() => setDeleting(c)}>
                        削除
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}

        {editing ? (
          <div className="card" style={{ marginTop: 16 }}>
            <h3 className="mt-0">{editing.id ? `${itemLabel}を編集` : `${itemLabel}を追加`}</h3>
            <TextField label="名前" required value={editing.name} onChange={(v) => setEditing({ ...editing, name: v })} />
            <TextField
              label="表示順" type="number" value={String(editing.sort_order)}
              onChange={(v) => setEditing({ ...editing, sort_order: Number(v) || 0 })}
              hint="小さいほど先に出ます。"
            />
            <div className="btn-row">
              <button type="button" className="btn" onClick={() => setEditing(null)} disabled={busy}>キャンセル</button>
              <button type="button" className="btn btn-save" onClick={() => void save()} disabled={busy || !editing.name.trim()}>
                {busy ? '保存しています…' : '保存する'}
              </button>
            </div>
          </div>
        ) : (
          <div className="btn-row" style={{ marginTop: 16 }}>
            <button type="button" className="btn btn-save" onClick={startNew}>＋ {itemLabel}を追加する</button>
          </div>
        )}

        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>閉じる</button>
        </div>

        {deleting && (
          <DeleteDialog
            kind={kind} id={deleting.id} label={deleting.name} path={deletePath(deleting)}
            onCancel={() => setDeleting(null)}
            onDeleted={(_res, message) => { setDeleting(null); onDeleted(message) }}
          />
        )}
      </div>
    </div>
  )
}
