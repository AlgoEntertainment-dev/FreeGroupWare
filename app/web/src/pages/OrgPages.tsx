/** 部署と社員名簿。 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../api/client'
import type { Department, Employee, ListResponse } from '../api/types'
import { useSession } from '../app/SessionContext'
import {
  EmptyState, ErrorBox, Loading, SelectField, TextField,
  fieldError, formatDate,
} from '../components/ui'
import { DeleteDialog } from '../components/DeleteDialog'
import { MoreDetails, SaveButton, SavedBanner, SearchSelect, useSaveFeedback } from '../components/form'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { AttachmentPanel } from '../components/AttachmentPanel'
import { ExportButtons } from '../components/ExportButtons'
import { Pager, SearchBox, useListParams } from '../components/sales'
import { SortNote, SortTh, listSorter } from '../components/SortHeader'
import { DEPARTMENT_SORT_WORDS } from '../components/listSort'
import type { SortDefs } from '../components/listSort'

/* ------------------------------------------------------------------ 部署 */

const EMPTY_DEPARTMENT = { id: 0, code: '', name: '', parent_id: null as number | null, sort_order: 0, version: 0 }

export function DepartmentsPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()

  const saved = useSaveFeedback()
  const [editing, setEditing] = useState<typeof EMPTY_DEPARTMENT | null>(null)
  const [deleting, setDeleting] = useState<Department | null>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['departments'],
    queryFn: () => api.get<ListResponse<Department>>('/api/departments'),
  })

  const save = useMutation({
    mutationFn: (dept: typeof EMPTY_DEPARTMENT) => {
      const body = {
        code: dept.code,
        name: dept.name,
        parent_id: dept.parent_id,
        sort_order: dept.sort_order,
        version: dept.version,
      }
      return dept.id
        ? api.patch(`/api/departments/${dept.id}`, body)
        : api.post('/api/departments', body)
    },
    onSuccess: async (_data, variables) => {
      setEditing(null)
      saved.succeed(variables.id ? '部署の内容を更新しました。' : '部署を登録しました。')
      await queryClient.invalidateQueries({ queryKey: ['departments'] })
    },
  })

  const departments = data?.items ?? []
  const nameOf = (id: number | null) =>
    id ? (departments.find((d) => d.id === id)?.name ?? '') : ''

  return (
    <>
      <div className="page-header">
        <div>
          <h1>部署</h1>
          <p className="page-description">部署の一覧です。上位部署を指定すると階層になります。</p>
        </div>
        <div className="spacer" />
        <ExportButtons path="/api/departments/export" label="部署一覧" />
        {session.can('core.department:create') && (
          <button type="button" className="btn btn-save" onClick={() => setEditing({ ...EMPTY_DEPARTMENT })}>
            ＋ 部署を登録する
          </button>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />

      <div className="card">
        {isLoading ? (
          <Loading />
        ) : departments.length === 0 ? (
          <EmptyState
            icon="🏢"
            title="部署がまだ登録されていません"
            hint="「営業部」「製造部」のように、会社の組織を登録します。社員を登録するときに選べるようになります。"
            action={
              session.can('core.department:create') ? (
                <button
                  type="button"
                  className="btn btn-save"
                  onClick={() => setEditing({ ...EMPTY_DEPARTMENT })}
                >
                  最初の部署を登録する
                </button>
              ) : undefined
            }
          />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>コード</th>
                  <th>部署名</th>
                  <th>上位部署</th>
                  <th className="num">所属人数</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {departments.map((d) => (
                  <tr key={d.id}>
                    <td className="mono">{d.code}</td>
                    <td>{d.name}</td>
                    <td className="text-weak">{nameOf(d.parent_id) || '（最上位）'}</td>
                    <td className="num">{d.employee_count}</td>
                    <td className="actions">
                      {session.can('core.department:update') && (
                        <button
                          type="button"
                          className="btn btn-sm"
                          onClick={() => setEditing({ ...d })}
                        >
                          編集
                        </button>
                      )}{' '}
                      {session.can('core.department:delete') && (
                        <button
                          type="button"
                          className="btn btn-sm btn-outline-danger"
                          onClick={() => setDeleting(d)}
                        >
                          削除
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>


      {editing && (
        <div className="dialog-backdrop" onClick={() => setEditing(null)}>
          <div className="dialog" onClick={(e) => e.stopPropagation()}>
            <h2>{editing.id ? '部署を編集' : '部署を追加'}</h2>
            <ErrorBox error={save.error} />
            <form
              onSubmit={(e) => {
                e.preventDefault()
                void (async () => {
                  // 登録済みの部署を変えるときは、保存の前に確かめる（新しく登録するときは、そのまま保存する）
                  const before = departments.find((d) => d.id === editing.id)
                  if (editing.id && !(await confirm({
                    title: 'この内容で部署を保存しますか？',
                    message: (
                      <p>
                        部署「{before?.name ?? editing.name}」を、入力した内容に更新します。
                        {before && before.parent_id !== editing.parent_id && '上位部署を変えると、「申請した人の上長が承認する」きまりで承認する人も変わることがあります。'}
                      </p>
                    ),
                    confirmLabel: 'この内容に更新する', variant: 'save',
                  }))) return
                  save.mutate(editing)
                })()
              }}
            >
              <TextField
                label="部署コード" required
                value={editing.code}
                onChange={(v) => setEditing({ ...editing, code: v })}
                hint="社内で重複しない短い記号（例: SALES）"
                error={fieldError(save.error, 'code')}
              />
              <TextField
                label="部署名" required
                value={editing.name}
                onChange={(v) => setEditing({ ...editing, name: v })}
                error={fieldError(save.error, 'name')}
              />
              <SelectField
                label="上位部署"
                value={editing.parent_id ? String(editing.parent_id) : ''}
                onChange={(v) => setEditing({ ...editing, parent_id: v ? Number(v) : null })}
                options={[
                  { value: '', label: '（最上位）' },
                  ...departments
                    .filter((d) => d.id !== editing.id)
                    .map((d) => ({ value: String(d.id), label: d.name })),
                ]}
                error={fieldError(save.error, 'parent_id')}
              />
              <div className="dialog-actions">
                <button type="button" className="btn" onClick={() => setEditing(null)} disabled={save.isPending}>
                  キャンセル
                </button>
                <SaveButton busy={save.isPending}>
                  {editing.id ? 'この内容に更新する' : 'この部署を登録する'}
                </SaveButton>
              </div>
            </form>
          </div>
        </div>
      )}

      {deleting && (
        <DeleteDialog
          kind="department" id={deleting.id} label={deleting.name} path={`/api/departments/${deleting.id}`}
          note={<p className="text-sm text-weak">一覧や選択肢には出なくなります。所属している社員・配下の部署がある部署は削除できません。</p>}
          onCancel={() => setDeleting(null)}
          onDeleted={async (_res, message) => {
            setDeleting(null)
            saved.succeed(message)
            await queryClient.invalidateQueries({ queryKey: ['departments'] })
          }}
        />
      )}
    </>
  )
}

/* ------------------------------------------------------------------ 社員 */

const EMPLOYMENT_TYPES = [
  { value: 'fulltime', label: '正社員' },
  { value: 'contract', label: '契約社員' },
  { value: 'parttime', label: 'パート・アルバイト' },
  { value: 'temporary', label: '派遣' },
  { value: 'officer', label: '役員' },
]

const EMPLOYEE_STATUSES = [
  { value: 'active', label: '在籍' },
  { value: 'leave', label: '休職' },
  { value: 'retired', label: '退職' },
]

function emptyEmployee(): Employee {
  return {
    id: 0, employee_no: '', last_name: '', first_name: '',
    last_name_kana: '', first_name_kana: '', department_id: null,
    position: '', phone: '', mobile: '', email: '',
    hired_on: '', retired_on: '', employment_type: 'fulltime',
    status: 'active', version: 0,
    birth_date: '', emergency_contact_name: '',
    emergency_contact_relation: '', emergency_contact_phone: '', note: '',
  }
}

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const EMPLOYEE_SORTS = {
  employee_no: { label: '社員番号', kind: 'code' },
  name: { label: '氏名', kind: 'text' },
  department: { label: '部署', kind: 'text', words: DEPARTMENT_SORT_WORDS },
  position: { label: '役職', kind: 'text' },
  hired_on: { label: '入社日', kind: 'date' },
} satisfies SortDefs

export function EmployeesPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  // 検索・在籍状態・並び順・ページは URL に持つ（ほかの一覧と同じく、戻ったときに同じ条件で出す）
  const list = useListParams()

  const saved = useSaveFeedback()
  const search = list.get('q')
  const statusFilter = list.get('status')
  const sorter = listSorter(list, EMPLOYEE_SORTS)
  const perPage = 200
  const filters = { q: search, status: statusFilter, ...sorter.params }
  const [editing, setEditing] = useState<Employee | null>(null)
  const [deleting, setDeleting] = useState<Employee | null>(null)

  const canSeeConfidential = session.can('core.employee.confidential:read')

  const { data, isLoading, error } = useQuery({
    queryKey: ['employees', search, statusFilter, sorter.params.sort, sorter.params.order, list.page],
    queryFn: () => api.get<ListResponse<Employee>>(
      `/api/employees${query({ ...filters, page: list.page, per_page: perPage })}`,
    ),
  })

  const departments = useQuery({
    queryKey: ['departments'],
    queryFn: () => api.get<ListResponse<Department>>('/api/departments'),
  })

  const save = useMutation({
    mutationFn: (emp: Employee) =>
      emp.id ? api.patch(`/api/employees/${emp.id}`, emp) : api.post('/api/employees', emp),
    onSuccess: async (_data, variables) => {
      setEditing(null)
      saved.succeed(variables.id ? '社員の情報を更新しました。' : '社員を登録しました。')
      await queryClient.invalidateQueries({ queryKey: ['employees'] })
    },
  })


  return (
    <>
      <div className="page-header">
        <div>
          <h1>社員名簿</h1>
          <p className="page-description">
            {canSeeConfidential
              ? '緊急連絡先などの管理者限定項目も表示しています。取り扱いにご注意ください。'
              : '閲覧できる範囲の社員を表示しています。'}
          </p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/employees/export${query(filters)}`} label="社員名簿" />
        {session.can('core.employee:create') && (
          <button type="button" className="btn btn-save" onClick={() => setEditing(emptyEmployee())}>
            ＋ 社員を登録する
          </button>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />

      <div className="card">
        <div className="toolbar">
          <SearchBox value={search} onSearch={(v) => list.set({ q: v })} placeholder="氏名・カナ・社員番号・メールで探す" />
          <label>
            在籍状態{' '}
            <select value={statusFilter} onChange={(e) => list.set({ status: e.target.value })}>
              <option value="">すべて</option>
              {EMPLOYEE_STATUSES.map((s) => (
                <option key={s.value} value={s.value}>{s.label}</option>
              ))}
            </select>
          </label>
        </div>
        <SortNote sorter={sorter} />

        {isLoading ? (
          <Loading />
        ) : !data || data.items.length === 0 ? (
          <EmptyState
            icon="👥"
            title={search || statusFilter ? '条件に合う社員が見つかりません' : 'まだ社員が登録されていません'}
            hint={
              search || statusFilter
                ? '検索の言葉を変えるか、絞り込みを「すべて」に戻してみてください。'
                : '社員を登録すると、連絡先や所属をすぐ調べられるようになります。'
            }
            action={
              !search && !statusFilter && session.can('core.employee:create') ? (
                <button
                  type="button"
                  className="btn btn-save"
                  onClick={() => setEditing(emptyEmployee())}
                >
                  最初の社員を登録する
                </button>
              ) : undefined
            }
          />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="employee_no" />
                  <SortTh sorter={sorter} k="name" />
                  <SortTh sorter={sorter} k="department" />
                  <SortTh sorter={sorter} k="position" />
                  <th>雇用区分</th>
                  <th>在籍状態</th>
                  <SortTh sorter={sorter} k="hired_on" />
                  {canSeeConfidential && <th>緊急連絡先</th>}
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {data.items.map((e) => (
                  <tr key={e.id}>
                    <td className="mono">{e.employee_no}</td>
                    <td>
                      {e.last_name} {e.first_name}
                      {(e.last_name_kana || e.first_name_kana) && (
                        <span className="text-sm text-weak" style={{ display: 'block' }}>
                          {e.last_name_kana} {e.first_name_kana}
                        </span>
                      )}
                    </td>
                    <td>{e.department_name}</td>
                    <td>{e.position}</td>
                    <td>{EMPLOYMENT_TYPES.find((t) => t.value === e.employment_type)?.label}</td>
                    <td>{EMPLOYEE_STATUSES.find((s) => s.value === e.status)?.label}</td>
                    <td className="nowrap">{formatDate(e.hired_on)}</td>
                    {canSeeConfidential && (
                      <td className="text-sm">
                        {e.emergency_contact_name}
                        {e.emergency_contact_phone && ` (${e.emergency_contact_phone})`}
                      </td>
                    )}
                    <td className="actions">
                      {session.can('core.employee:update') && (
                        <button type="button" className="btn btn-sm" onClick={() => setEditing({ ...e })}>
                          編集
                        </button>
                      )}{' '}
                      {session.can('core.employee:delete') && (
                        <button
                          type="button"
                          className="btn btn-sm btn-outline-danger"
                          onClick={() => setDeleting(e)}
                        >
                          削除
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={list.page} perPage={perPage} total={data?.total ?? 0} onPage={(p) => list.set({ page: p })} />
      </div>


      {editing && (
        <div className="dialog-backdrop" onClick={() => setEditing(null)}>
          <div className="dialog" style={{ maxWidth: 720 }} onClick={(e) => e.stopPropagation()}>
            <h2>{editing.id ? '社員情報の編集' : '社員の登録'}</h2>
            <ErrorBox error={save.error} />
            <form
              onSubmit={(e) => {
                e.preventDefault()
                void (async () => {
                  // 登録済みの社員を変えるときは、保存の前に確かめる（新しく登録するときは、そのまま保存する）
                  const before = data?.items.find((x) => x.id === editing.id)
                  const name = `${editing.last_name} ${editing.first_name}`
                  if (editing.id && !(await confirm({
                    title: 'この内容で社員の情報を保存しますか？',
                    message: editing.status === 'retired' && before?.status !== 'retired'
                      ? <p>{name} さんの情報を更新し、在籍状態を「退職」にします。退職した社員には、お知らせが届かなくなります。</p>
                      : <p>{name} さんの情報を、入力した内容に更新します。</p>,
                    confirmLabel: 'この内容に更新する', variant: 'save',
                  }))) return
                  save.mutate(editing)
                })()
              }}
            >
              <div className="form-grid">
                <TextField
                  label="社員番号" required
                  value={editing.employee_no}
                  onChange={(v) => setEditing({ ...editing, employee_no: v })}
                  error={fieldError(save.error, 'employee_no')}
                />
                <SearchSelect
                  label="部署"
                  value={editing.department_id ? String(editing.department_id) : ''}
                  onChange={(v) => setEditing({ ...editing, department_id: v ? Number(v) : null })}
                  options={(departments.data?.items ?? []).map((d) => ({
                    value: String(d.id),
                    label: d.name,
                  }))}
                  emptyLabel="（部署を決めていない）"
                  hint="部署名を入力すると絞り込めます。"
                />
                <TextField
                  label="姓" required
                  value={editing.last_name}
                  onChange={(v) => setEditing({ ...editing, last_name: v })}
                  error={fieldError(save.error, 'last_name')}
                />
                <TextField
                  label="名" required
                  value={editing.first_name}
                  onChange={(v) => setEditing({ ...editing, first_name: v })}
                  error={fieldError(save.error, 'first_name')}
                />
                <TextField
                  label="姓（カナ）"
                  value={editing.last_name_kana}
                  onChange={(v) => setEditing({ ...editing, last_name_kana: v })}
                />
                <TextField
                  label="名（カナ）"
                  value={editing.first_name_kana}
                  onChange={(v) => setEditing({ ...editing, first_name_kana: v })}
                />
                <TextField
                  label="役職"
                  value={editing.position}
                  onChange={(v) => setEditing({ ...editing, position: v })}
                />
                <SelectField
                  label="雇用区分" required
                  value={editing.employment_type}
                  onChange={(v) => setEditing({ ...editing, employment_type: v })}
                  options={EMPLOYMENT_TYPES}
                  error={fieldError(save.error, 'employment_type')}
                />
                <TextField
                  label="電話番号" type="tel"
                  value={editing.phone}
                  onChange={(v) => setEditing({ ...editing, phone: v })}
                />
                <TextField
                  label="携帯番号" type="tel"
                  value={editing.mobile}
                  onChange={(v) => setEditing({ ...editing, mobile: v })}
                />
                <TextField
                  label="メールアドレス" type="email"
                  value={editing.email}
                  onChange={(v) => setEditing({ ...editing, email: v })}
                />
                <SelectField
                  label="在籍状態" required
                  value={editing.status}
                  onChange={(v) => setEditing({ ...editing, status: v })}
                  options={EMPLOYEE_STATUSES}
                  error={fieldError(save.error, 'status')}
                />
                <TextField
                  label="入社日" type="date"
                  value={editing.hired_on}
                  onChange={(v) => setEditing({ ...editing, hired_on: v })}
                  error={fieldError(save.error, 'hired_on')}
                />
                <TextField
                  label="退職日" type="date"
                  value={editing.retired_on}
                  onChange={(v) => setEditing({ ...editing, retired_on: v })}
                  hint="退職していない場合は空のままにしてください。"
                  error={fieldError(save.error, 'retired_on')}
                />
              </div>

              {/* 管理者限定項目は、権限がある場合だけ編集欄を出す */}
              {canSeeConfidential && (
                <MoreDetails label="緊急連絡先などを入力する（管理者のみ）">
                  <p className="text-sm text-weak">
                    ここに入力した内容は、権限のある方だけが見られます。
                  </p>
                  <div className="form-grid">
                    <TextField
                      label="生年月日" type="date"
                      value={editing.birth_date ?? ''}
                      onChange={(v) => setEditing({ ...editing, birth_date: v })}
                    />
                    <TextField
                      label="緊急連絡先（お名前）"
                      value={editing.emergency_contact_name ?? ''}
                      onChange={(v) => setEditing({ ...editing, emergency_contact_name: v })}
                    />
                    <TextField
                      label="続柄"
                      value={editing.emergency_contact_relation ?? ''}
                      onChange={(v) => setEditing({ ...editing, emergency_contact_relation: v })}
                    />
                    <TextField
                      label="緊急連絡先（電話番号）" type="tel"
                      value={editing.emergency_contact_phone ?? ''}
                      onChange={(v) => setEditing({ ...editing, emergency_contact_phone: v })}
                    />
                  </div>
                </MoreDetails>
              )}

              {/* 添付ファイルは登録済みの社員にだけ表示する */}
              {editing.id > 0 && session.can('attachment.file:read') && (
                <div style={{ marginTop: 16 }}>
                  <AttachmentPanel
                    ownerType="employee"
                    ownerId={editing.id}
                    canEdit={session.can('attachment.file:create') && session.can('core.employee:update')}
                  />
                </div>
              )}

              <div className="dialog-actions">
                <button type="button" className="btn" onClick={() => setEditing(null)} disabled={save.isPending}>
                  キャンセル
                </button>
                <SaveButton busy={save.isPending}>
                  {editing.id ? 'この内容に更新する' : 'この社員を登録する'}
                </SaveButton>
              </div>
            </form>
          </div>
        </div>
      )}

      {deleting && (
        <DeleteDialog
          kind="employee" id={deleting.id} label={`${deleting.last_name} ${deleting.first_name}`} path={`/api/employees/${deleting.id}`}
          note={<p className="text-sm text-weak">退職された方は、削除ではなく在籍状態を「退職」にすることをおすすめします。</p>}
          onCancel={() => setDeleting(null)}
          onDeleted={async (_res, message) => {
            setDeleting(null)
            saved.succeed(message)
            await queryClient.invalidateQueries({ queryKey: ['employees'] })
          }}
        />
      )}
    </>
  )
}
