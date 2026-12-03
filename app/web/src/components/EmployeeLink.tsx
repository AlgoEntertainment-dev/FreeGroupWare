/**
 * 社員名簿とのひも付け（本人の打刻・勤務表・休暇・作業時間・経費は、社員ごとの記録）。
 *
 * - ログインが社員名簿の社員とひも付いていない人に、エラーではなく、理由と次にすることを出す
 * - ユーザーを変更できる人（管理者など）は、その場で自分をひも付けられる:
 *   社員名簿の人を選ぶ（ほかのログインとひも付いていない在籍中の人）か、社員名簿に自分を登録してひも付ける
 * - ひも付けは「ユーザー」の画面の「社員と紐づける」と同じ（PATCH /api/users/{id}）。確認のポップアップを出してから保存する
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, api } from '../api/client'
import type { Employee, ListResponse, User } from '../api/types'
import { useSession } from '../app/SessionContext'
import { SearchSelect } from './form'
import { useConfirmPopup } from './ConfirmPopup'
import { ErrorBox, Loading, Notice, TextField, fieldError } from './ui'

/** 社員とひも付いていないため、本人の記録を扱えなかったか（サーバーの no_employee）。 */
export function isNoEmployee(error: unknown): boolean {
  return error instanceof ApiError && error.code === 'no_employee'
}

/** 社員とひも付いていない人への案内（what は「打刻と勤務表」など、使えない記録の名前）。 */
export function EmployeeLinkNotice({ what }: { what: string }) {
  const session = useSession()
  const [open, setOpen] = useState(false)
  const canEditUsers = session.can('core.user:read') && session.can('core.user:update')
  const moduleOff = !session.hasModule('employee')
  const canLink = canEditUsers && !moduleOff && session.can('core.employee:read')
  return (
    <Notice tone="info" title="あなたのログインは、社員名簿の社員とひも付いていません">
      <p className={canLink ? undefined : 'mb-0'}>
        {what}は、社員ごとの記録です。ログインを社員名簿の社員とひも付けると使えます。
        {!canEditUsers && '管理者に、「ユーザー」の画面で社員とのひも付けを依頼してください。'}
        {canEditUsers && moduleOff && '先に「使う機能の選択」で社員名簿を使うようにしてから、ひも付けてください。'}
        {canEditUsers && !moduleOff && !canLink && '社員名簿を見る権限が無いため、ここではひも付けられません。ほかの管理者に依頼してください。'}
      </p>
      {canLink && <button type="button" className="btn btn-save" onClick={() => setOpen(true)}>自分を社員名簿とひも付ける</button>}
      {open && <EmployeeLinkDialog onClose={() => setOpen(false)} />}
    </Notice>
  )
}

function EmployeeLinkDialog({ onClose }: { onClose: () => void }) {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const meId = session.user?.id ?? 0
  const canCreate = session.can('core.employee:create')
  const [mode, setMode] = useState<'pick' | 'new'>('pick')
  const [employeeId, setEmployeeId] = useState('')
  const [no, setNo] = useState('')
  const [last, setLast] = useState('')
  const [first, setFirst] = useState('')
  const users = useQuery({ queryKey: ['users', 'employee-link'], queryFn: () => api.get<ListResponse<User>>('/api/users') })
  const employees = useQuery({ queryKey: ['employees', 'employee-link'], queryFn: () => api.get<ListResponse<Employee>>('/api/employees?per_page=200') })
  const me = users.data?.items.find((u) => u.id === meId)
  // ほかのログインとひも付いている社員は選べない（1 人の社員に 2 つのログインを付けない）
  const taken = new Set((users.data?.items ?? []).filter((u) => u.id !== meId && u.employee_id).map((u) => u.employee_id))
  const choices = (employees.data?.items ?? []).filter((e) => e.status !== 'retired' && !taken.has(e.id))
  const save = useMutation({
    mutationFn: async () => {
      if (!me) throw new Error('あなたのユーザーの情報を読めませんでした。画面を読み込み直してください。')
      let empId = Number(employeeId)
      if (mode === 'new') {
        const created = await api.post<{ id: number }>('/api/employees', {
          employee_no: no.trim(), last_name: last.trim(), first_name: first.trim(), last_name_kana: '', first_name_kana: '',
          department_id: null, position: '', phone: '', mobile: '', email: '', hired_on: '', retired_on: '',
          employment_type: 'fulltime', status: 'active', version: 0,
        })
        empId = created.id
      }
      await api.patch(`/api/users/${me.id}`, {
        display_name: me.display_name, employee_id: empId, is_active: me.is_active, roles: me.roles, version: me.version,
      })
    },
    onSuccess: async () => {
      await session.refresh()
      await queryClient.invalidateQueries()
      onClose()
    },
  })
  const picked = choices.find((e) => String(e.id) === employeeId)
  const name = mode === 'pick' ? (picked ? `${picked.last_name} ${picked.first_name}` : '') : `${last.trim()} ${first.trim()}`
  const ready = mode === 'pick' ? Boolean(picked) : Boolean(no.trim() && last.trim() && first.trim())
  const busy = save.isPending
  const submit = async () => {
    const ok = await confirm({
      title: '自分のログインを社員名簿とひも付けますか？',
      message: (
        <p>
          ログイン「{session.user?.login_id}」を、社員名簿の「{name}」とひも付けます{mode === 'new' && '（社員名簿に新しく登録します）'}。
          ひも付けると、打刻・勤務表・休暇・作業時間・経費を、この社員の記録として使えます。あとから「ユーザー」の画面で変えられます。
        </p>
      ),
      confirmLabel: 'ひも付ける', variant: 'save',
    })
    if (ok) save.mutate()
  }
  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label="自分を社員名簿とひも付ける" onClick={() => { if (!busy) onClose() }}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>自分を社員名簿とひも付ける</h2>
        {users.isLoading || employees.isLoading ? <Loading /> : (
          <>
            <ErrorBox error={users.error ?? employees.error} />
            <fieldset className="access-mode">
              <legend>ひも付け方</legend>
              <label className="access-choice">
                <input type="radio" name="employee-link-mode" checked={mode === 'pick'} onChange={() => setMode('pick')} />
                <span>
                  <strong>社員名簿の人を選ぶ</strong>
                  <span className="text-sm text-weak" style={{ display: 'block' }}>社員名簿に、自分がすでに入っているとき</span>
                </span>
              </label>
              {canCreate && (
                <label className="access-choice">
                  <input type="radio" name="employee-link-mode" checked={mode === 'new'} onChange={() => setMode('new')} />
                  <span>
                    <strong>社員名簿に自分を登録する</strong>
                    <span className="text-sm text-weak" style={{ display: 'block' }}>社員名簿に、まだ自分がいないとき（部署・雇用区分などは、あとで社員名簿で直せます）</span>
                  </span>
                </label>
              )}
            </fieldset>
            {mode === 'pick' ? (
              choices.length === 0 ? (
                <p>選べる社員がいません（ほかのログインとひも付いていない、在籍中の社員がいません）。{canCreate && '「社員名簿に自分を登録する」を選んでください。'}</p>
              ) : (
                <SearchSelect
                  label="社員" required value={employeeId} onChange={setEmployeeId}
                  options={choices.map((e) => ({ value: String(e.id), label: `${e.last_name} ${e.first_name}`, hint: [e.employee_no, e.department_name].filter(Boolean).join('・') }))}
                  placeholder="名前・社員番号で探す" hint="ほかのログインとひも付いている社員は出しません。"
                />
              )
            ) : (
              <div className="form-grid">
                <TextField label="社員番号" required value={no} onChange={setNo} placeholder="例）001" error={fieldError(save.error, 'employee_no')} />
                <TextField label="姓" required value={last} onChange={setLast} placeholder="例）山田" error={fieldError(save.error, 'last_name')} />
                <TextField label="名" required value={first} onChange={setFirst} placeholder="例）花子" error={fieldError(save.error, 'first_name')} />
              </div>
            )}
          </>
        )}
        <ErrorBox error={save.error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={busy || !ready || !me} onClick={() => void submit()}>
            {busy ? 'ひも付けています…' : 'ひも付ける'}
          </button>
        </div>
      </div>
    </div>
  )
}
