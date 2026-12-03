/** ユーザー・役割・会社情報・モジュールの管理。 */
import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LONG_TIMEOUT_MS, api, query } from '../api/client'
import type {
  Company, Employee, ListResponse, Module, PermissionDef, Role, User,
} from '../api/types'
import { useSession } from '../app/SessionContext'
import { AppBrand, companyLogoUrl, roleLabel } from '../components/Layout'
import type { CompanyBrand } from '../components/Layout'
import {
  Badge, ConfirmDialog, DataCards, EmptyState, ErrorBox, Field, Loading, Notice,
  SelectField, TextAreaField, TextField, fieldError, formatBytes, formatDateTime,
} from '../components/ui'
import { SaveButton } from '../components/form'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { DeleteDialog } from '../components/DeleteDialog'
import { GuardedLink } from '../components/GuardedLink'
import { useListParams } from '../components/sales'
import { SortNote, SortTh, listSorter } from '../components/SortHeader'
import type { SortDefs } from '../components/listSort'
import { InvitationsPanel } from './InvitationsPanel'

/* -------------------------------------------------------------- ユーザー */

interface UserForm {
  id: number
  login_id: string
  display_name: string
  employee_id: number | null
  password: string
  roles: string[]
  is_active: boolean
  version: number
}

function emptyUserForm(): UserForm {
  return {
    id: 0, login_id: '', display_name: '', employee_id: null,
    password: '', roles: ['employee'], is_active: true, version: 0,
  }
}

/** ユーザーの一覧で、見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const USER_SORTS = {
  login_id: { label: 'ログインID', kind: 'code', words: { asc: 'ログインIDの順', desc: 'ログインIDの逆の順' } },
  display_name: { label: '表示名', kind: 'text' },
  employee: { label: '社員', kind: 'text' },
  status: { label: '状態', kind: 'text', words: { asc: '有効な人から', desc: '無効な人から' } },
  last_login_at: { label: '最終ログイン', kind: 'date' },
} satisfies SortDefs

export function UsersPage() {
  const session = useSession()
  const queryClient = useQueryClient()

  const [editing, setEditing] = useState<UserForm | null>(null)
  const [resetting, setResetting] = useState<User | null>(null)
  const [newPassword, setNewPassword] = useState('')
  const [deleting, setDeleting] = useState<User | null>(null)
  const [message, setMessage] = useState('')
  const confirm = useConfirmPopup()

  // 並び順は URL に持つ（sort・order）。指定が無ければログイン ID の順
  const list = useListParams()
  const sorter = listSorter(list, USER_SORTS)
  const userParams = query({ ...sorter.params })
  const users = useQuery({
    queryKey: ['users', userParams],
    queryFn: () => api.get<ListResponse<User>>(`/api/users${userParams}`),
  })
  const roles = useQuery({
    queryKey: ['roles'],
    queryFn: () => api.get<ListResponse<Role>>('/api/roles'),
    enabled: session.can('core.role:read'),
  })
  const employees = useQuery({
    queryKey: ['employees', '', ''],
    queryFn: () => api.get<ListResponse<Employee>>('/api/employees?per_page=200'),
    enabled: session.hasModule('employee') && session.can('core.employee:read'),
  })
  const save = useMutation({
    mutationFn: (form: UserForm) =>
      form.id
        ? api.patch(`/api/users/${form.id}`, {
            display_name: form.display_name,
            employee_id: form.employee_id,
            is_active: form.is_active,
            roles: form.roles,
            version: form.version,
          })
        : api.post('/api/users', {
            login_id: form.login_id,
            display_name: form.display_name,
            employee_id: form.employee_id,
            password: form.password,
            roles: form.roles,
          }),
    onSuccess: async (result: unknown) => {
      setEditing(null)
      setMessage((result as { message?: string } | null)?.message ?? '保存しました。')
      await queryClient.invalidateQueries({ queryKey: ['users'] })
    },
  })

  const resetPassword = useMutation({
    mutationFn: (user: User) =>
      api.post(`/api/users/${user.id}/password`, { new_password: newPassword }),
    onSuccess: async (result: unknown) => {
      setResetting(null)
      setNewPassword('')
      setMessage((result as { message?: string } | null)?.message ?? 'パスワードを再設定しました。')
      await queryClient.invalidateQueries({ queryKey: ['users'] })
    },
  })

  const unlock = useMutation({
    mutationFn: (user: User) => api.post(`/api/users/${user.id}/unlock`),
    onSuccess: async () => {
      setMessage('ログインのロックを解除しました。')
      await queryClient.invalidateQueries({ queryKey: ['users'] })
    },
  })

  const roleOptions = (roles.data?.items ?? []).map((r) => ({ code: r.code, name: r.name }))
  // 招待のリンクで付けられる役割（役割の一覧を見られない人には、初めからある役割〈管理者のほか〉を出す。付けてよいかはサーバーが確かめる）
  const inviteRoles = roleOptions.length > 0
    ? roleOptions
    : ['approver', 'employee', 'viewer'].map((code) => ({ code, name: roleLabel(code) }))
  // 招待でひも付けられる社員（すでにユーザーのある社員は出さない）
  const linkedEmployees = new Set((users.data?.items ?? []).map((u) => u.employee_id).filter((id): id is number => id !== null))
  const inviteEmployees = employees.data?.items.filter((e) => !linkedEmployees.has(e.id))
  const employeeOptions = [
    { value: '', label: '（社員と紐づけない）' },
    ...(employees.data?.items ?? []).map((e) => ({
      value: String(e.id),
      label: `${e.employee_no} ${e.last_name} ${e.first_name}`,
    })),
  ]

  return (
    <>
      <div className="page-header">
        <div>
          <h1>ユーザー</h1>
          <p className="page-description">ログインできる人と、その役割を管理します。</p>
        </div>
        <div className="spacer" />
        {session.can('core.user:create') && (
          <button type="button" className="btn btn-save" onClick={() => setEditing(emptyUserForm())}>
            ＋ ユーザーを追加
          </button>
        )}
      </div>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={users.error} />
      <ErrorBox error={unlock.error} />

      <div className="card">
        <SortNote sorter={sorter} />
        {users.isLoading ? (
          <Loading />
        ) : (
          /* スマートフォンの幅では 1 人ずつのカードになる */
          <DataCards more>
            <table className="data cards">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="login_id" />
                  <SortTh sorter={sorter} k="display_name" />
                  <SortTh sorter={sorter} k="employee" />
                  <th>役割</th>
                  <SortTh sorter={sorter} k="status" />
                  <SortTh sorter={sorter} k="last_login_at" />
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {(users.data?.items ?? []).map((u) => (
                  <tr key={u.id}>
                    <td className="mono" data-label="ログインID">{u.login_id}</td>
                    <td className="cell-main" data-label="表示名">{u.display_name}</td>
                    <td className="text-weak cell-more" data-label="社員">{u.employee_name}</td>
                    <td data-label="役割">
                      {u.roles.map((r) => (
                        <Badge key={r} tone={r === 'admin' ? 'green' : 'gray'}>{roleLabel(r)}</Badge>
                      ))}
                      {u.access_mode === 'individual' && <Badge tone="blue">使える機能を個別に設定</Badge>}
                    </td>
                    <td data-label="状態">
                      {u.is_active ? <Badge tone="green">有効</Badge> : <Badge tone="gray">無効</Badge>}
                      {u.is_locked && <Badge tone="red">ロック中</Badge>}
                    </td>
                    <td className="nowrap text-sm cell-more" data-label="最後のログイン">{formatDateTime(u.last_login_at) || '—'}</td>
                    <td className="actions">
                      {!session.user?.is_admin && u.roles.includes('admin') && (
                        <span className="text-sm text-weak">管理者の役割の人は、管理者だけが変えられます</span>
                      )}
                      {session.can('core.user:update') && !(u.roles.includes('admin') && !session.user?.is_admin) && (
                        <button
                          type="button" className="btn btn-sm"
                          onClick={() => setEditing({
                            id: u.id, login_id: u.login_id, display_name: u.display_name,
                            employee_id: u.employee_id, password: '', roles: [...u.roles],
                            is_active: u.is_active, version: u.version,
                          })}
                        >
                          編集
                        </button>
                      )}{' '}
                      {session.can('core.role:read') && (
                        <Link to={`/settings/users/${u.id}/access`} className="btn btn-sm">
                          使える機能を設定する
                        </Link>
                      )}{' '}
                      {/* ログイン中の端末（端末をなくした・辞めた人の締め出し） */}
                      <Link to={`/sessions?user=${u.id}`} className="btn btn-sm">
                        ログイン中の端末
                      </Link>{' '}
                      {session.can('core.user:reset_password') && !(u.roles.includes('admin') && !session.user?.is_admin) && (
                        <button type="button" className="btn btn-sm" onClick={() => setResetting(u)}>
                          パスワード再設定
                        </button>
                      )}{' '}
                      {u.is_locked && session.can('core.user:update') && (
                        <button
                          type="button" className="btn btn-sm"
                          onClick={async () => {
                            const ok = await confirm({
                              title: `${u.display_name} さんのロックを解除しますか？`,
                              message: <p>パスワードのまちがいが続いて止まっているログインを、すぐにできるようにします。本人に心当たりがないロックなら、解除する前に本人に確かめてください。</p>,
                              confirmLabel: 'ロックを解除する', variant: 'save',
                            })
                            if (ok) unlock.mutate(u)
                          }}
                          disabled={unlock.isPending}
                        >
                          ロック解除
                        </button>
                      )}{' '}
                      {session.can('core.user:delete') && u.id !== session.user?.id && !(u.roles.includes('admin') && !session.user?.is_admin) && (
                        <button
                          type="button" className="btn btn-sm btn-outline-danger"
                          onClick={() => setDeleting(u)}
                        >
                          削除
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        )}
      </div>


      {/* 社員の招待のリンク（利用者を作れる人だけ。本人がログインID とパスワードを決めて参加する） */}
      {session.can('core.user:create') && <InvitationsPanel roleOptions={inviteRoles} employees={inviteEmployees} />}

      {editing && (
        <div className="dialog-backdrop" onClick={() => setEditing(null)}>
          <div className="dialog" onClick={(e) => e.stopPropagation()}>
            <h2>{editing.id ? 'ユーザーの編集' : 'ユーザーの追加'}</h2>
            <ErrorBox error={save.error} />
            <form
              onSubmit={async (e) => {
                e.preventDefault()
                // 登録済みのユーザーを変えるときは、保存の前に確かめる（新しく追加するときは、そのまま保存する）
                if (editing.id) {
                  const before = users.data?.items.find((u) => u.id === editing.id)
                  const deactivating = Boolean(before?.is_active && !editing.is_active)
                  const rolesChanged = Boolean(before && (
                    before.roles.length !== editing.roles.length || before.roles.some((r) => !editing.roles.includes(r))
                  ))
                  const ok = await confirm({
                    title: `${before?.display_name || editing.display_name} さんの内容を保存しますか？`,
                    message: (
                      <>
                        {deactivating && <p><strong>利用を無効にします。</strong>この方はすぐにログアウトされ、ログインできなくなります。</p>}
                        {rolesChanged && (
                          <p>役割を「{editing.roles.map((r) => roleLabel(r)).join('・') || 'なし'}」に変えます。使える機能と見える範囲が変わります。</p>
                        )}
                        {!deactivating && !rolesChanged && <p>表示名や社員とのひも付けの変更を保存します。</p>}
                      </>
                    ),
                    confirmLabel: '保存する', variant: deactivating ? 'danger' : 'save',
                  })
                  if (!ok) return
                }
                save.mutate(editing)
              }}
            >
              {!editing.id && (
                <TextField
                  label="ログインID" required
                  value={editing.login_id}
                  onChange={(v) => setEditing({ ...editing, login_id: v })}
                  hint="3文字以上。あとから変更できません。"
                  error={fieldError(save.error, 'login_id')}
                />
              )}
              <TextField
                label="表示名" required
                value={editing.display_name}
                onChange={(v) => setEditing({ ...editing, display_name: v })}
                error={fieldError(save.error, 'display_name')}
              />
              {employees.data && (
                <SelectField
                  label="社員と紐づける"
                  value={editing.employee_id ? String(editing.employee_id) : ''}
                  onChange={(v) => setEditing({ ...editing, employee_id: v ? Number(v) : null })}
                  options={employeeOptions}
                  hint="部署ごとの閲覧範囲や承認ルートの判定に使います。"
                />
              )}
              {!editing.id && (
                <TextField
                  label="初期パスワード" required type="password"
                  value={editing.password}
                  onChange={(v) => setEditing({ ...editing, password: v })}
                  hint="10文字以上。本人には別の手段で伝え、初回ログイン時に変更してもらいます。"
                  error={fieldError(save.error, 'password')}
                />
              )}

              <div className="field">
                <label>役割<span className="required">必須</span></label>
                {roleOptions.map((r) => (
                  <div className="checkbox-row" key={r.code}>
                    <input
                      type="checkbox"
                      id={`role-${r.code}`}
                      checked={editing.roles.includes(r.code)}
                      disabled={r.code === 'admin' && !session.user?.is_admin}
                      onChange={(e) => {
                        const next = e.target.checked
                          ? [...editing.roles, r.code]
                          : editing.roles.filter((c) => c !== r.code)
                        setEditing({ ...editing, roles: next })
                      }}
                    />
                    <label htmlFor={`role-${r.code}`} style={{ fontWeight: 400, marginBottom: 0 }}>
                      {r.name}
                    </label>
                  </div>
                ))}
                {!session.user?.is_admin && (
                  <div className="text-sm text-weak">
                    管理者の役割は、管理者の役割の人だけが付け外しできます。あなたが持っていない権限を含む役割も付けられません。
                  </div>
                )}
                {fieldError(save.error, 'roles') && (
                  <div className="field-error">{fieldError(save.error, 'roles')}</div>
                )}
              </div>

              {editing.id && (
                <div className="checkbox-row">
                  <input
                    type="checkbox" id="user-active"
                    checked={editing.is_active}
                    onChange={(e) => setEditing({ ...editing, is_active: e.target.checked })}
                  />
                  <label htmlFor="user-active" style={{ fontWeight: 400, marginBottom: 0 }}>
                    このユーザーの利用を有効にする
                    <span className="text-sm text-weak" style={{ display: 'block' }}>
                      無効にすると、すぐにログアウトされ、ログインできなくなります。
                    </span>
                  </label>
                </div>
              )}

              <div className="dialog-actions">
                <button type="button" className="btn" onClick={() => setEditing(null)}>キャンセル</button>
                <button type="submit" className="btn btn-save" disabled={save.isPending}>
                  {save.isPending ? '保存しています…' : '保存する'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {resetting && (
        <div className="dialog-backdrop" onClick={() => setResetting(null)}>
          <div className="dialog" onClick={(e) => e.stopPropagation()}>
            <h2>パスワードの再設定</h2>
            <p>
              <strong>{resetting.display_name}</strong>（{resetting.login_id}）の
              パスワードを新しくします。
            </p>
            <Notice tone="warn">
              <p className="mb-0">
                再設定すると、その方は現在ログイン中の画面から強制的にログアウトされます。
                新しいパスワードは口頭など、安全な方法で本人にお伝えください。
              </p>
            </Notice>
            <ErrorBox error={resetPassword.error} />
            <TextField
              label="新しいパスワード" required type="password"
              value={newPassword} onChange={setNewPassword}
              hint="10文字以上"
              error={fieldError(resetPassword.error, 'new_password')}
            />
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={() => setResetting(null)}>キャンセル</button>
              <button
                type="button" className="btn btn-danger"
                onClick={() => resetPassword.mutate(resetting)}
                disabled={resetPassword.isPending || !newPassword}
              >
                {resetPassword.isPending ? '設定しています…' : 'パスワードを再設定する'}
              </button>
            </div>
          </div>
        </div>
      )}

      {deleting && (
        <DeleteDialog
          kind="app_user" id={deleting.id} label={`${deleting.display_name}（${deleting.login_id}）`} path={`/api/users/${deleting.id}`}
          note={<p className="text-sm text-weak">削除するとログインできなくなります。過去の操作履歴は記録として残ります。戻すと、削除する前の「利用する・しない」に戻ります。</p>}
          onCancel={() => setDeleting(null)}
          onDeleted={async (_res, message) => {
            setDeleting(null)
            setMessage(message)
            await queryClient.invalidateQueries({ queryKey: ['users'] })
          }}
        />
      )}
    </>
  )
}

/* ------------------------------------------------------------ 役割と権限 */

export function RolesPage() {
  const session = useSession()
  // 役割の権限を変えられる人（core.role:update）にだけ、変える操作を出す。見るだけの人には、中身を見る画面だけを出す
  const canUpdate = session.can('core.role:update')
  const queryClient = useQueryClient()
  const [editing, setEditing] = useState<Role | null>(null)
  const [draft, setDraft] = useState<Record<string, string>>({})
  const [message, setMessage] = useState('')
  const confirm = useConfirmPopup()

  const roles = useQuery({
    queryKey: ['roles'],
    queryFn: () => api.get<ListResponse<Role>>('/api/roles'),
  })
  const catalog = useQuery({
    queryKey: ['permissions'],
    queryFn: () => api.get<{ permissions: PermissionDef[]; scopes: { value: string; label: string }[] }>(
      '/api/permissions',
    ),
  })

  const save = useMutation({
    mutationFn: (role: Role) =>
      api.put(`/api/roles/${role.id}/permissions`, { permissions: draft }),
    onSuccess: async () => {
      setEditing(null)
      setMessage('権限を保存しました。対象の方が次に操作するときから反映されます。')
      await queryClient.invalidateQueries({ queryKey: ['roles'] })
    },
  })

  useEffect(() => {
    if (editing) setDraft({ ...editing.permissions })
  }, [editing])

  return (
    <>
      <div className="page-header">
        <div>
          <h1>役割と権限</h1>
          <p className="page-description">
            役割ごとに、できることと見える範囲を決めます。役割は「管理者・承認者・一般社員・閲覧専用」の 4 つで、新しく作ったり消したりはできません（設計上の決まりです）。
            人ごとに使える機能を変えるときは、<GuardedLink to="/settings/users">ユーザー</GuardedLink>の画面の「使える機能」で設定します。
          </p>
        </div>
      </div>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={roles.error} />

      <Notice tone="info">
        <p className="mb-0">
          権限の確認は必ずサーバー側で行われます。画面にボタンが表示されていなくても、
          権限のない操作は実行できません。
        </p>
      </Notice>

      <div className="card">
        {roles.isLoading ? (
          <Loading />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>役割</th>
                  <th>説明</th>
                  <th className="num">権限の数</th>
                  <th className="num">利用者</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {(roles.data?.items ?? []).map((r) => (
                  <tr key={r.id}>
                    <td>
                      <strong>{r.name}</strong>
                      {r.is_system && <Badge tone="gray">初期</Badge>}
                    </td>
                    <td className="text-sm">{r.description}</td>
                    <td className="num">{Object.keys(r.permissions).length}</td>
                    <td className="num">{r.user_count}</td>
                    <td className="actions">
                      <button type="button" className="btn btn-sm" onClick={() => setEditing(r)}>
                        {canUpdate ? '権限を編集' : '権限を見る'}
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {editing && catalog.data && (
        <div className="dialog-backdrop" onClick={() => setEditing(null)}>
          <div className="dialog" style={{ maxWidth: 820 }} onClick={(e) => e.stopPropagation()}>
            <h2>「{editing.name}」の権限</h2>
            {!canUpdate && (
              <Notice tone="info">
                <p className="mb-0">見るだけです。権限を変えるときは、管理者に依頼してください。</p>
              </Notice>
            )}
            <ErrorBox error={save.error} />
            <div className="table-wrap" style={{ maxHeight: '50vh', overflowY: 'auto' }}>
              <table className="data">
                <thead>
                  <tr>
                    <th style={{ width: 60 }}>許可</th>
                    <th>できること</th>
                    <th style={{ width: 180 }}>見える範囲</th>
                  </tr>
                </thead>
                <tbody>
                  {catalog.data.permissions.map((p) => {
                    const enabled = p.key in draft
                    return (
                      <tr key={p.key}>
                        <td>
                          <input
                            type="checkbox"
                            aria-label={p.description}
                            style={{ width: 22, height: 22 }}
                            checked={enabled}
                            disabled={!canUpdate}
                            onChange={(e) => {
                              const next = { ...draft }
                              if (e.target.checked) next[p.key] = 'all'
                              else delete next[p.key]
                              setDraft(next)
                            }}
                          />
                        </td>
                        <td>
                          {p.description}
                          <span className="text-sm text-weak mono" style={{ display: 'block' }}>
                            {p.key}
                          </span>
                        </td>
                        <td>
                          <select
                            value={draft[p.key] ?? 'all'}
                            disabled={!enabled || !canUpdate}
                            onChange={(e) => setDraft({ ...draft, [p.key]: e.target.value })}
                          >
                            {catalog.data.scopes.map((s) => (
                              <option key={s.value} value={s.value}>{s.label}</option>
                            ))}
                          </select>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={() => setEditing(null)}>{canUpdate ? 'キャンセル' : '閉じる'}</button>
              {canUpdate && <button
                type="button" className="btn btn-save"
                onClick={async () => {
                  const before = editing.permissions
                  const added = Object.keys(draft).filter((k) => !(k in before)).length
                  const removed = Object.keys(before).filter((k) => !(k in draft)).length
                  const scoped = Object.keys(draft).filter((k) => k in before && before[k] !== draft[k]).length
                  const ok = await confirm({
                    title: `「${editing.name}」の権限を保存しますか？`,
                    message: (
                      <>
                        <p>許可を足す {added} 件・外す {removed} 件・見える範囲を変える {scoped} 件です。</p>
                        <p>この役割の {editing.user_count} 人の、できることと見える範囲が、次に操作するときから変わります。</p>
                      </>
                    ),
                    confirmLabel: '保存する', variant: removed > 0 ? 'danger' : 'save',
                  })
                  if (ok) save.mutate(editing)
                }}
                disabled={save.isPending}
              >
                {save.isPending ? '保存しています…' : '保存する'}
              </button>}
            </div>
          </div>
        </div>
      )}
    </>
  )
}

/* -------------------------------------------------------------- 会社情報 */

export function CompanyPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const [form, setForm] = useState<Company | null>(null)
  const [message, setMessage] = useState('')
  const confirm = useConfirmPopup()

  const { data, isLoading, error } = useQuery({
    queryKey: ['company'],
    queryFn: () => api.get<Company>('/api/company'),
  })

  useEffect(() => {
    if (data) setForm(data)
  }, [data])

  const save = useMutation({
    mutationFn: (c: Company) => api.patch('/api/company', c),
    onSuccess: async () => {
      setMessage('会社情報を保存しました。')
      await queryClient.invalidateQueries({ queryKey: ['company'] })
      // 会社名を変えたら、画面の左上（会社名を出しているとき）も直す
      await queryClient.invalidateQueries({ queryKey: ['company-brand'] })
    },
  })

  if (isLoading || !form) return <Loading />

  const readonly = !session.can('core.company:update')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>会社情報</h1>
          <p className="page-description">帳票や集計の基準になる情報です。</p>
        </div>
      </div>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={error} />
      <ErrorBox error={save.error} />

      <form
        onSubmit={async (e) => {
          e.preventDefault()
          // 年度の開始月・消費税の端数処理は、番号の振り方・年度の集計・税額の計算に効く（会社情報の締日はどの計算にも使っていないため、画面に出さない）
          const closingChanged = Boolean(data && (
            data.fiscal_year_start_month !== form.fiscal_year_start_month
            || data.tax_rounding !== form.tax_rounding
          ))
          const ok = await confirm({
            title: '会社情報を保存しますか？',
            message: (
              <>
                <p>会社名・住所・登録番号・振込先などは、これから作る見積書・請求書などの帳票にそのまま印字されます。</p>
                {closingChanged && <p><strong>年度の開始月・消費税の端数処理を変えています。</strong>これから作る帳票の番号と年度の集計の区切り、税額の計算が変わります。</p>}
              </>
            ),
            confirmLabel: '保存する', variant: closingChanged ? 'danger' : 'save',
          })
          if (ok) save.mutate(form)
        }}
      >
        <div className="card">
          <h2>基本情報</h2>
          <div className="form-grid">
            <TextField label="会社名" required value={form.name} disabled={readonly}
              onChange={(v) => setForm({ ...form, name: v })}
              error={fieldError(save.error, 'name')} />
            <TextField label="会社名（カナ）" value={form.name_kana} disabled={readonly}
              onChange={(v) => setForm({ ...form, name_kana: v })} />
            <TextField label="代表者名" value={form.representative} disabled={readonly}
              onChange={(v) => setForm({ ...form, representative: v })} />
            <TextField label="郵便番号" value={form.postal_code} disabled={readonly}
              onChange={(v) => setForm({ ...form, postal_code: v })} placeholder="例）100-0001" />
            <TextField label="住所1" value={form.address1} disabled={readonly}
              onChange={(v) => setForm({ ...form, address1: v })} />
            <TextField label="住所2（建物名など）" value={form.address2} disabled={readonly}
              onChange={(v) => setForm({ ...form, address2: v })} />
            <TextField label="電話番号" type="tel" value={form.phone} disabled={readonly}
              onChange={(v) => setForm({ ...form, phone: v })} />
            <TextField label="FAX" type="tel" value={form.fax} disabled={readonly}
              onChange={(v) => setForm({ ...form, fax: v })} />
            <TextField label="メールアドレス" type="email" value={form.email} disabled={readonly}
              onChange={(v) => setForm({ ...form, email: v })} />
          </div>
        </div>

        <div className="card">
          <h2>年度と消費税</h2>
          <p className="text-sm text-weak">締日は、勤怠は「勤怠の設定」で、請求書の入金予定日はお客様ごとの締日で決めます。</p>
          <div className="form-grid">
            <SelectField
              label="年度の開始月" required disabled={readonly}
              value={String(form.fiscal_year_start_month)}
              onChange={(v) => setForm({ ...form, fiscal_year_start_month: Number(v) })}
              options={Array.from({ length: 12 }, (_, i) => ({
                value: String(i + 1), label: `${i + 1} 月`,
              }))}
              error={fieldError(save.error, 'fiscal_year_start_month')}
            />
            <SelectField
              label="消費税の端数処理" required disabled={readonly}
              value={form.tax_rounding}
              onChange={(v) => setForm({ ...form, tax_rounding: v })}
              options={[
                { value: 'floor', label: '切り捨て' },
                { value: 'ceil', label: '切り上げ' },
                { value: 'round', label: '四捨五入' },
              ]}
              error={fieldError(save.error, 'tax_rounding')}
            />
            <TextField
              label="適格請求書発行事業者 登録番号" disabled={readonly}
              value={form.invoice_registration_number}
              onChange={(v) => setForm({ ...form, invoice_registration_number: v })}
              placeholder="例）T1234567890123"
              hint="お持ちの場合に入力してください（T と数字 13 桁）。見積書・納品書・請求書・返還請求書に印字します。空のときは印字せず、適格請求書になりません。"
              error={fieldError(save.error, 'invoice_registration_number')}
            />
          </div>
          {/* 時間帯は表示だけ（勤怠・休暇・祝日の決まりが日本時間を前提にしているため、日本時間に固定） */}
          <p className="text-sm text-weak mb-0">時間帯：日本時間（打刻・申請・帳票の日付は、親機の時計の日本時間で記録します。変えることはできません）</p>
        </div>

        <div className="card">
          <h2>請求書に載せる振込先</h2>
          {readonly ? (
            <p className="mb-0" style={{ whiteSpace: 'pre-wrap' }}>{form.bank_account || '（まだ設定されていません）'}</p>
          ) : (
            <TextAreaField
              label="振込先" rows={3} value={form.bank_account ?? ''}
              onChange={(v) => setForm({ ...form, bank_account: v })}
              hint="例）サンプル銀行 本店営業部 普通 1234567 カ）サンプル。請求書の下のほうに印字されます。"
            />
          )}
        </div>

        {!readonly && (
          <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
            <button type="submit" className="btn btn-save" disabled={save.isPending}>
              {save.isPending ? '保存しています…' : '保存する'}
            </button>
          </div>
        )}
      </form>

      {/* 画面の左上の表示（会社名か、会社の画像）。帳票には出ないため、会社情報の保存とは分けている */}
      <CompanyHeaderCard readonly={readonly} />
    </>
  )
}

/**
 * 画面の左上に出すもの（会社名か、会社の画像）を選び、画像を登録・差し替え・削除する。
 *
 * ここで選んだことはすぐに変わる（会社情報の「保存する」とは別）。左上（Layout.tsx）と同じ問い合わせを
 * 使っているので、選び直すとその場で左上も変わる。
 */
function CompanyHeaderCard({ readonly }: { readonly: boolean }) {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [message, setMessage] = useState('')
  const [file, setFile] = useState<File | null>(null)
  // 読めなかった画像の印（差し替えたら、もう一度試す）
  const [broken, setBroken] = useState('')

  const { data, isLoading, error } = useQuery({
    queryKey: ['company-brand'],
    queryFn: () => api.get<CompanyBrand>('/api/company/brand'),
  })

  const finish = async (text: string) => {
    setMessage(text)
    await queryClient.invalidateQueries({ queryKey: ['company-brand'] })
  }

  const choose = useMutation({
    mutationFn: (display: 'name' | 'logo') => api.put<CompanyBrand>('/api/company/brand', { display }),
    onSuccess: (_res, display) => finish(display === 'logo' ? '左上に会社画像を表示します。' : '左上に会社名を表示します。'),
  })
  const upload = useMutation({
    mutationFn: (chosen: File) => {
      const form = new FormData()
      form.append('file', chosen)
      return api.upload<CompanyBrand>('/api/company/logo', form)
    },
    onSuccess: async () => {
      setFile(null)
      setBroken('')
      await finish('会社画像を登録しました。')
    },
  })
  const remove = useMutation({
    mutationFn: () => api.del<CompanyBrand>('/api/company/logo'),
    onSuccess: () => finish('会社画像を削除しました。'),
  })

  if (isLoading || !data) {
    return (
      <div className="card">
        <h2>画面の左上の表示</h2>
        {error ? <ErrorBox error={error} /> : <Loading />}
      </div>
    )
  }

  const limits = data.limits
  const busy = choose.isPending || upload.isPending || remove.isPending
  // 画像を読めなかった（壊れている・置き場から消えた）
  const unreadable = data.has_logo && broken !== '' && broken === data.logo_version

  return (
    <div className="card">
      <h2>画面の左上の表示</h2>
      <p className="text-sm text-weak">
        どの画面でも左上に出ます。ここで選んだことはすぐに変わります（上の「保存する」は要りません）。
        見積書・請求書などの帳票には、いつも会社名を印字します。
      </p>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={choose.error} />
      <ErrorBox error={upload.error} />
      <ErrorBox error={remove.error} />

      <fieldset className="plain-fieldset" disabled={readonly || busy}>
        <legend>左上に出すもの</legend>
        <label className="radio-card">
          <input
            type="radio" name="company-header-display" value="name"
            checked={data.display === 'name'}
            onChange={() => choose.mutate('name')}
          />
          <span>
            <strong>会社名を表示</strong>
            <span className="hint" style={{ display: 'block' }}>
              会社情報に登録した会社名（{data.company_name || 'まだ登録していません'}）を出します。
            </span>
          </span>
        </label>
        <label className="radio-card">
          <input
            type="radio" name="company-header-display" value="logo"
            checked={data.display === 'logo'}
            onChange={() => choose.mutate('logo')}
          />
          <span>
            <strong>会社画像を表示</strong>
            <span className="hint" style={{ display: 'block' }}>
              下で登録した画像を出します。画像が無いときや読めないときは、会社名を出します。
            </span>
          </span>
        </label>
      </fieldset>

      {data.display === 'logo' && !data.has_logo && (
        <Notice tone="warn">
          <p className="mb-0">「会社画像を表示」を選んでいますが、まだ画像がありません。いまは会社名を出しています。</p>
        </Notice>
      )}
      {unreadable && (
        <Notice tone="warn">
          <p className="mb-0">登録した画像を読めませんでした。いまは会社名を出しています。別の画像を登録してください。</p>
        </Notice>
      )}

      {/* いまの見え方（左上とまったく同じ出し方で確かめる） */}
      <p className="text-sm text-weak" style={{ marginTop: 14, marginBottom: 4 }}>いまの左上の見え方</p>
      <div className="appbar-brand" style={{ display: 'inline-flex', alignItems: 'center', minHeight: 40 }}>
        <AppBrand brand={data} productName={session.branding.displayName} />
      </div>

      <h3 style={{ marginTop: 20 }}>会社の画像</h3>
      {data.has_logo ? (
        <div className="btn-row" style={{ alignItems: 'center' }}>
          <img
            src={companyLogoUrl(data.logo_version)} alt="登録した会社の画像"
            style={{
              maxHeight: 48, maxWidth: 240, width: 'auto', height: 'auto', objectFit: 'contain',
              border: '1px solid var(--border)', padding: 4,
            }}
            onError={() => setBroken(data.logo_version)}
          />
          <span className="text-sm text-weak">
            {data.logo_original_name}（{formatBytes(data.logo_size_bytes)}）
          </span>
        </div>
      ) : (
        <p className="text-sm text-weak">まだ画像を登録していません。</p>
      )}

      {!readonly && (
        <>
          <Field
            label={data.has_logo ? '画像を差し替える' : '画像を登録する'}
            hint={`${limits.allowed_text} の画像を、${limits.max_label} まで登録できます。動く仕掛けを入れられる形式（SVG など）は登録できません。`}
            error={fieldError(upload.error, 'file')}
          >
            {(id) => (
              <input
                id={id} type="file" accept={limits.allowed_ext.join(',')} disabled={busy}
                onChange={(e) => setFile(e.target.files?.[0] ?? null)}
              />
            )}
          </Field>
          <div className="btn-row">
            <SaveButton
              busy={upload.isPending} disabled={!file || busy} type="button"
              onClick={() => { if (file) upload.mutate(file) }}
            >
              {data.has_logo ? '画像を差し替える' : '画像を登録する'}
            </SaveButton>
            {data.has_logo && (
              <button
                type="button" className="btn btn-danger" disabled={busy}
                onClick={async () => {
                  const ok = await confirm({
                    title: '会社の画像を削除しますか？',
                    message: <p>左上には会社名を出します。画像は元に戻せません（登録し直すことはできます）。</p>,
                    confirmLabel: '削除する', variant: 'danger',
                  })
                  if (ok) remove.mutate()
                }}
              >
                画像を削除する
              </button>
            )}
          </div>
        </>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ モジュール */

export function ModulesPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const [message, setMessage] = useState('')
  const [confirmTarget, setConfirmTarget] = useState<{ module: Module; enable: boolean } | null>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['modules'],
    queryFn: () => api.get<ListResponse<Module>>('/api/modules'),
  })

  const change = useMutation({
    mutationFn: ({ module, enable }: { module: Module; enable: boolean }) =>
      enable
        ? api.post(`/api/modules/${module.id}/enable?with_dependencies=true`)
        : api.post(`/api/modules/${module.id}/disable`),
    onSuccess: async (result: unknown) => {
      setConfirmTarget(null)
      setMessage((result as { message?: string } | null)?.message ?? '設定を変更しました。')
      await queryClient.invalidateQueries({ queryKey: ['modules'] })
      await session.refresh()
    },
  })

  const byId = new Map((data?.items ?? []).map((m) => [m.id, m]))
  const nameOf = (id: string) => byId.get(id)?.name ?? id

  const phases: Record<number, string> = {
    1: '共通の機能',
    2: '販売（見積・受注・請求）',
    3: '人と予定（勤怠・スケジュール）',
    4: '製造・在庫・経費',
  }

  const grouped = new Map<number, Module[]>()
  for (const m of data?.items ?? []) {
    // いまは出さない機能（is_obsolete）は、選べないので一覧にも出さない。
    // データ・表・権限は残っているので、コード側で戻せばまた出る（modules.retired）
    if (m.is_obsolete) continue
    if (!grouped.has(m.phase)) grouped.set(m.phase, [])
    grouped.get(m.phase)!.push(m)
  }

  return (
    <>
      <div className="page-header">
        <div>
          <h1>使う機能の選択</h1>
          <p className="page-description">
            必要な機能だけを表示できます。使わない機能は非表示にしておくと、画面が分かりやすくなります。
          </p>
        </div>
      </div>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={error} />
      <ErrorBox error={change.error} />

      <Notice tone="info">
        <p className="mb-0">
          機能を「使わない」にしても、これまでに入力したデータは削除されません。
          もう一度「使う」にすれば、そのまま元どおり利用できます。
        </p>
      </Notice>

      {isLoading ? (
        <Loading />
      ) : (
        [...grouped.entries()].sort((a, b) => a[0] - b[0]).map(([phase, mods]) => (
          <div className="card" key={phase}>
            <h2>{phases[phase] ?? `その他`}</h2>
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th>機能</th>
                    <th>説明</th>
                    <th>必要な機能</th>
                    <th>状態</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {mods.map((m) => (
                    <tr key={m.id}>
                      <td><strong>{m.name}</strong></td>
                      <td className="text-sm">{m.description}</td>
                      <td className="text-sm text-weak">
                        {m.depends_on.length === 0 ? '—' : m.depends_on.map(nameOf).join('、')}
                      </td>
                      <td>
                        {m.is_core || m.always_on ? (
                          <Badge tone="gray">常に使用</Badge>
                        ) : m.enabled ? (
                          <Badge tone="green">使う</Badge>
                        ) : (
                          <Badge tone="gray">使わない</Badge>
                        )}
                      </td>
                      <td className="actions">
                        {!m.is_core && !m.always_on && session.can('core.module:update') && (
                          <button
                            type="button"
                            className={`btn btn-sm ${m.enabled ? '' : 'btn-save'}`}
                            onClick={() => setConfirmTarget({ module: m, enable: !m.enabled })}
                          >
                            {m.enabled ? '使わない' : '使う'}
                          </button>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        ))
      )}

      {/* 機能の一覧を読み込んでから出す（先に出すと、一覧が出たときに押し下げられて位置がずれる） */}
      {!isLoading && session.can('core.demo:manage') && <DemoDataCard />}

      {confirmTarget && (
        <ConfirmDialog
          title={confirmTarget.enable ? 'この機能を使いますか？' : 'この機能を使わないようにしますか？'}
          message={
            confirmTarget.enable ? (
              <>
                <p><strong>{confirmTarget.module.name}</strong> をメニューに表示します。</p>
                {confirmTarget.module.depends_on.length > 0 && (
                  <p>
                    この機能には{' '}
                    <strong>{confirmTarget.module.depends_on.map(nameOf).join('、')}</strong>{' '}
                    が必要です。まだ使っていない場合は、あわせて使うようにします。
                  </p>
                )}
              </>
            ) : (
              <>
                <p><strong>{confirmTarget.module.name}</strong> をメニューから隠します。</p>
                <p>入力済みのデータは削除されません。あとから元に戻せます。</p>
                {confirmTarget.module.required_by.filter((id) => byId.get(id)?.enabled).length > 0 && (
                  <p className="field-error">
                    {confirmTarget.module.required_by.filter((id) => byId.get(id)?.enabled).map(nameOf).join('、')}
                    {' '}がこの機能を使っているため、先にそちらを止める必要があります。
                  </p>
                )}
              </>
            )
          }
          confirmLabel={confirmTarget.enable ? '使う' : '使わない'}
          variant={confirmTarget.enable ? 'save' : 'danger'}
          busy={change.isPending} error={change.error}
          onCancel={() => setConfirmTarget(null)}
          onConfirm={() => change.mutate(confirmTarget)}
        />
      )}
    </>
  )
}

/* -------------------------------------------------------- お試し用データ */

/**
 * 練習用の架空データを入れる／消す。
 *
 * 実際の運用データに紛れないよう、名前にはすべて「デモ」が付く。
 */
function DemoDataCard() {
  const session = useSession()
  const queryClient = useQueryClient()
  const [message, setMessage] = useState('')
  const [confirmRemove, setConfirmRemove] = useState(false)

  const status = useQuery({
    queryKey: ['demo'],
    queryFn: () => api.get<{
      seeded: boolean
      password?: string
      retained_notice: string
      retained: {
        quotes: number; deliveries: number; invoices: number; credit_notes: number
        orders: number; payments: number; customers: number
      }
    }>('/api/demo'),
  })

  // 消しても残る発行済みの帳票（確定した見積・納品書・請求書・返還請求書）の件数
  const kept = status.data?.retained
  const keptDocs = kept ? kept.quotes + kept.deliveries + kept.invoices + kept.credit_notes : 0

  // お試し用のデータは、ホーム・一覧・集計・メニュー（使う機能）など多くの画面に関わるため、まとめて読み直す
  const refreshAll = async () => {
    await queryClient.invalidateQueries()
    await session.refresh()
  }

  const install = useMutation({
    // お試し用データの作成・削除は親機で時間がかかるため、時間切れを長くする
    mutationFn: () => api.post<{ message: string }>('/api/demo', {}, { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async (res) => {
      setMessage(res.message)
      await refreshAll()
    },
  })

  const remove = useMutation({
    mutationFn: () => api.del<{ message: string }>('/api/demo', { timeoutMs: LONG_TIMEOUT_MS }),
    onSuccess: async (res) => {
      setConfirmRemove(false)
      setMessage(res.message)
      await refreshAll()
    },
  })

  const seeded = status.data?.seeded ?? false

  return (
    <div className="card">
      <h2>お試し用のデータ</h2>
      <p>
        操作を練習するための架空のデータを入れられます。
        名前にはすべて「デモ」が付くので、実際のデータと見分けられます。
      </p>
      <ul>
        <li>部署・社員・ユーザーと、経費の承認のきまり</li>
        <li>
          お客様 3 件と、見積 → 受注 → 納品（一部）→ 請求書 → 入金（一部）まで進んだ取引。
          作成中の見積と、まだ納品していない受注も 1 件ずつ
        </li>
        <li>受注から作った案件と、工程 4 つ（1 つは予定より遅れています）</li>
        <li>品目 4 つと、入庫・案件への引当・使用の記録</li>
      </ul>
      <p className="text-sm text-weak">
        入れると、これらを見るための機能（見積・受注・納品書・請求書・売上・案件・作業工程表・在庫など）も「使う」になります。
        伝票番号はふだんと同じ番号を使うため、消したあとも、お試しで使った番号は飛ばして続きから付きます。
      </p>

      <Notice tone="warn" title="入れる前に：発行した帳票は、あとから消せません">
        <p className="mb-0">
          お試しのデータにも、確定した見積・納品書・発行した請求書が含まれます。
          これらはお客様に渡した内容の記録として、法律で決まった期間残すため、消す操作ではアプリもデータベースも削除を断ります
          （売上の集計にも残ります）。すっかり元に戻したいときは、入れる前のバックアップから戻すか、データベースを作り直してください。
        </p>
      </Notice>

      {keptDocs > 0 && (
        <Notice tone="warn" title="お試しで発行した帳票が残っています">
          <p>
            確定した見積 {kept?.quotes ?? 0} 件・納品 {kept?.deliveries ?? 0} 件・請求書 {kept?.invoices ?? 0} 件
            {(kept?.credit_notes ?? 0) > 0 && <>・返還請求書 {kept?.credit_notes} 件</>}
            は消していません。たどれるように、お客様 {kept?.customers ?? 0} 件・受注 {kept?.orders ?? 0} 件・
            入金 {kept?.payments ?? 0} 件も残しています。
          </p>
          <p className="mb-0 text-sm text-weak">{status.data?.retained_notice}</p>
        </Notice>
      )}

      {message && <Notice tone="ok"><p className="mb-0" style={{ whiteSpace: 'pre-line' }}>{message}</p></Notice>}
      <ErrorBox error={install.error} />
      <ErrorBox error={remove.error} />

      <p>
        現在の状態：{seeded
          ? <Badge tone="green">入っています</Badge>
          : <Badge tone="gray">入っていません</Badge>}
      </p>

      <div className="btn-row">
        {seeded ? (
          <button
            type="button"
            className="btn btn-outline-danger"
            onClick={() => setConfirmRemove(true)}
          >
            お試し用データを消す
          </button>
        ) : (
          <SaveButton
            type="button"
            busy={install.isPending}
            busyLabel="入れています…"
            onClick={() => install.mutate()}
          >
            お試し用データを入れる
          </SaveButton>
        )}
      </div>

      {seeded && status.data && (
        <Notice tone="info" title="お試し用アカウント">
          <p>
            <span className="mono">demo-kacho</span>（承認する人）、
            <span className="mono">demo-eigyo</span>（一般社員）などでログインすると、
            立場の違う画面を確認できます。
          </p>
          <p>
            ホーム・見積・受注・請求書・売上の集計・案件・作業工程表・在庫の画面で、お試しの取引を確かめられます。
          </p>
          {status.data.password ? (
            <p className="mb-0">
              パスワードはどれも <strong className="mono">{status.data.password}</strong> です。
            </p>
          ) : (
            <p className="mb-0">
              この環境では、お試し用アカウントに共通のパスワードを付けていません。
              ほかの立場で試すときは、「ユーザー」の画面で、そのアカウントの「パスワード再設定」をしてください。
            </p>
          )}
        </Notice>
      )}

      {confirmRemove && (
        <ConfirmDialog
          title="お試し用データを消しますか？"
          message={
            <>
              <p>
                「デモ」が付いた部署・社員・ユーザー・承認のきまりと、お試しのお客様・作成中の見積・納品していない受注、
                案件と工程、品目を消します。
              </p>
              <p>
                <strong>発行した帳票（確定した見積・納品書・発行した請求書・返還請求書）は消えません。</strong>
                お客様に渡した内容の記録を、法律で決まった期間残すためです。たどれるように、その帳票のお客様・受注・入金も残ります
                （売上の集計にも入ります）。
              </p>
              <p><strong>実際に入力されたデータは消えません。</strong>使うようにした機能はそのままです。</p>
            </>
          }
          confirmLabel="消す"
          busy={remove.isPending} error={remove.error}
          onCancel={() => setConfirmRemove(false)}
          onConfirm={() => remove.mutate()}
        />
      )}
    </div>
  )
}

/* ---------------------------------------------------------- 空一覧の予備 */

export function NotFoundPage() {
  return (
    <div className="card">
      <EmptyState
        title="お探しの画面が見つかりませんでした"
        hint="上のメニューから操作を選んでください。"
      />
    </div>
  )
}
