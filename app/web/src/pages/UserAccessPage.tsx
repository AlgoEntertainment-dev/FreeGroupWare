/**
 * 人ごとの使える機能（管理者が、会社全体の「使う機能の選択」とは別に、人ごとに使える機能を選ぶ）。
 *
 * - 「役割の設定を引き継ぐ」か「この人だけ個別に設定する」を選ぶ
 * - 機能を業務の区分ごとに並べ、「利用不可・閲覧のみ・作成・変更可能」を選ぶ。承認・削除・確定・管理などの強い操作は別に選ぶ
 * - 保存する前に、その人が実際に使える機能と操作・メニューに出る画面を確かめる（確かめてから保存する）
 * - 見える範囲（自分・部署・全社）は役割で決まる。ここでは広げられない（範囲はサーバーが役割から決める）
 */
import { useEffect, useMemo, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import type {
  AccessCatalog, AccessFeature, AccessLevel, AccessMode, AccessPlan, FeatureState, ManageKind, ManageScope,
  ManageScopeInput, UserAccess,
} from '../api/access'
import { LEVEL_LABEL, STRONG_KIND_LABEL, USER_MANAGE_PERMS, needsText, normalizeChoice, strongNeedsLevel } from '../api/access'
import type { ListResponse } from '../api/types'
import { useSession } from '../app/SessionContext'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { roleLabel } from '../components/Layout'
import { Badge, ErrorBox, Loading, Notice } from '../components/ui'
import { visibleNav } from '../components/navMenu'

const byKey = (states: FeatureState[]) => new Map(states.map((s) => [s.key, s]))

export function UserAccessPage() {
  const { id } = useParams()
  const userId = Number(id)
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const session = useSession()

  const catalog = useQuery({
    queryKey: ['access-features'],
    queryFn: () => api.get<AccessCatalog>('/api/access/features'),
  })
  const access = useQuery({
    queryKey: ['user-access', userId],
    queryFn: () => api.get<UserAccess>(`/api/users/${userId}/access`),
    enabled: userId > 0,
  })

  const [mode, setMode] = useState<AccessMode>('role')
  const [levels, setLevels] = useState<Record<string, AccessLevel>>({})
  const [strong, setStrong] = useState<string[]>([])
  const [plan, setPlan] = useState<AccessPlan | null>(null)
  const [message, setMessage] = useState('')
  // 「ユーザー」の管理を任せるときの範囲
  const [scope, setScope] = useState<ManageScopeInput>({ kind: 'departments', department_ids: [], user_ids: [] })

  // 読んだ設定を、画面の選択に入れる（役割を引き継ぐ人は、役割の内容をはじめの値にする）
  useEffect(() => {
    if (!access.data) return
    setMode(access.data.mode)
    setLevels({ ...access.data.choice.features })
    setStrong([...access.data.choice.strong])
    const m = access.data.manage_scope
    setScope({
      kind: m.kind === 'none' ? (m.options?.kinds[0]?.value ?? 'departments') : m.kind,
      department_ids: [...(m.department_ids ?? [])],
      user_ids: [...(m.user_ids ?? [])],
    })
    setPlan(null)
  }, [access.data])

  const features = useMemo(() => catalog.data?.features ?? [], [catalog.data])
  // 管理者の役割の人と自分の分は、「ユーザー」と「役割と権限」の管理を外せない（サーバーの accessKeep と同じ）
  const keepAll = Boolean(access.data && (access.data.user.is_admin || access.data.user.is_self))
  const choice = useMemo(() => {
    const c = normalizeChoice(features, levels, strong)
    if (mode === 'individual' && keepAll) {
      for (const key of ['users', 'roles']) if (!c.features[key]) c.features[key] = 'read'
      for (const perm of ['core.user:update', 'core.role:update']) if (!c.strong.includes(perm)) c.strong.push(perm)
    }
    return c
  }, [features, levels, strong, mode, keepAll])

  // 「ユーザー」の管理を任せるときだけ、範囲を送る（任せないときは、範囲を持たせない）
  const delegatesUsers = mode === 'individual' && (
    (choice.features.users ?? 'none') !== 'none' || USER_MANAGE_PERMS.some((p) => choice.strong.includes(p))
  )
  const scopeBody = () => (delegatesUsers ? { manage_scope: scope } : {})
  const preview = useMutation({
    mutationFn: () => api.post<AccessPlan>(`/api/users/${userId}/access/preview`, { mode, ...choice, ...scopeBody() }),
    onSuccess: (p) => setPlan(p),
  })
  const save = useMutation({
    mutationFn: () => api.put<{ message: string }>(`/api/users/${userId}/access`, {
      mode, ...choice, ...scopeBody(), version: access.data?.user.version ?? 0,
    }),
    onSuccess: async (res) => {
      setMessage(res.message)
      setPlan(null)
      await queryClient.invalidateQueries({ queryKey: ['user-access', userId] })
      await queryClient.invalidateQueries({ queryKey: ['users'] })
    },
  })

  // 選択を変えたら、確かめた内容は古くなる（もう一度確かめてから保存する）
  const touch = () => {
    setPlan(null)
    setMessage('')
    preview.reset()
    save.reset()
  }

  if (catalog.isLoading || access.isLoading) return <Loading />
  if (!catalog.data || !access.data) return <ErrorBox error={catalog.error ?? access.error} />

  const u = access.data.user
  const block = access.data.edit_block
  const editable = !block
  const roleStates = byKey(access.data.role_states)
  const shownStates = byKey(plan?.states ?? (mode === 'role' ? access.data.role_states : access.data.states))
  const individual = mode === 'individual'

  const setLevel = (key: string, level: AccessLevel) => {
    setLevels((cur) => ({ ...cur, [key]: level }))
    touch()
  }
  const toggleStrong = (perm: string, on: boolean) => {
    setStrong((cur) => (on ? [...cur, perm] : cur.filter((p) => p !== perm)))
    touch()
  }

  return (
    <>
      <div className="page-header">
        <div>
          <h1>使える機能の設定：{u.display_name}</h1>
          <p className="page-description">
            会社全体の「使う機能の選択」とは別に、この人が使える機能を決めます。
          </p>
        </div>
        <div className="spacer" />
        <Link to="/settings/users" className="btn">← ユーザーの一覧へ</Link>
      </div>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      {block && <Notice tone="warn"><p className="mb-0">{block}</p></Notice>}
      {!block && u.is_self && (
        <Notice tone="info">
          <p className="mb-0">自分の使える機能を変えます。「ユーザー」と「役割と権限」の管理は外せません（外すと、自分で戻せなくなるため）。変えた内容は、次の操作から自分の画面にも反映されます。</p>
        </Notice>
      )}

      <div className="card">
        <p>
          ログインID <span className="mono">{u.login_id}</span>　役割{' '}
          {u.roles.map((r) => <Badge key={r} tone={r === 'admin' ? 'green' : 'gray'}>{roleLabel(r)}</Badge>)}
        </p>
        <fieldset className="access-mode" disabled={!editable}>
          <legend>使える機能の決め方</legend>
          <label className="access-choice">
            <input
              type="radio" name="access-mode" value="role"
              checked={mode === 'role'}
              onChange={() => { setMode('role'); touch() }}
            />
            <span>
              <strong>役割の設定を引き継ぐ</strong>
              <span className="text-sm text-weak" style={{ display: 'block' }}>
                役割（{u.roles.map(roleLabel).join('・') || 'なし'}）で使える機能を、そのまま使います。
              </span>
            </span>
          </label>
          <label className="access-choice">
            <input
              type="radio" name="access-mode" value="individual"
              checked={mode === 'individual'}
              onChange={() => { setMode('individual'); touch() }}
            />
            <span>
              <strong>この人だけ個別に設定する</strong>
              <span className="text-sm text-weak" style={{ display: 'block' }}>
                下の表で、機能ごとに選びます。はじめは、いまの役割の内容が入っています。
                {keepAll && '「ユーザー」と「役割と権限」の管理は外せません（使える機能を戻せる人がいなくなるのを防ぐため）。'}
              </span>
            </span>
          </label>
        </fieldset>
        <ul className="text-sm text-weak mb-0 access-rules">
          <li>見える範囲（自分・部署・全社）は役割で決まります。ここでは広げられません。</li>
          <li>「ユーザー」の管理だけは、任せる相手の範囲（全社・指定部署・自部署・指定利用者）をここで選びます。自分が任されている範囲より広くはできません。</li>
          <li>会社で使っていない機能は選べません（「使う機能の選択」で使うようにしてから選びます）。</li>
          <li>承認・削除・確定・管理などの強い操作は、「作成・変更可能」を選んでも付きません。必要なものだけ、右の欄で選びます。</li>
          <li>機能を使えなくしても、その機能のデータは消えません。</li>
        </ul>
      </div>

      {delegatesUsers && (
        <ManageScopeCard
          current={access.data.manage_scope}
          value={scope}
          editable={editable && !(u.is_self && !session.user?.is_admin)}
          self={u.is_self}
          onChange={(v) => { setScope(v); touch() }}
        />
      )}

      {catalog.data.groups.map((group) => {
        const list = features.filter((f) => f.group === group)
        if (list.length === 0) return null
        return (
          <div className="card" key={group}>
            <h2>{group}</h2>
            <div className="table-wrap">
              <table className="data access-table">
                <thead>
                  <tr>
                    <th scope="col">機能</th>
                    <th scope="col">段階</th>
                    <th scope="col">強い操作（別に選ぶ）</th>
                    <th scope="col">見える範囲</th>
                  </tr>
                </thead>
                <tbody>
                  {list.map((f) => (
                    <FeatureRow
                      key={f.key}
                      feature={f}
                      all={features}
                      editable={editable && individual}
                      keep={keepAll && individual}
                      level={individual ? (choice.features[f.key] ?? (f.always_read ? 'read' : 'none')) : (roleStates.get(f.key)?.level ?? 'none')}
                      strong={individual ? choice.strong : (roleStates.get(f.key)?.strong ?? [])}
                      scopeLabel={shownStates.get(f.key)?.scope_label ?? ''}
                      onLevel={(l) => setLevel(f.key, l)}
                      onStrong={toggleStrong}
                    />
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        )
      })}

      <div className="card">
        <h2>保存する前に確かめる</h2>
        <p className="text-sm text-weak">
          選んだ内容で、この人が実際に使える機能と操作、メニューに出る画面を確かめてから保存します。
        </p>
        <ErrorBox error={preview.error} />
        <button
          type="button" className="btn btn-save"
          disabled={!editable || preview.isPending}
          onClick={() => preview.mutate()}
        >
          {preview.isPending ? '確かめています…' : '使える機能と操作を確かめる'}
        </button>
      </div>

      {plan && (
        <PlanView
          plan={plan}
          features={features}
          saving={save.isPending}
          error={save.error}
          onBack={() => setPlan(null)}
          onSave={async () => {
            const ok = await confirm({
              title: 'この内容で保存しますか？',
              message: (
                <p>
                  「{u.display_name}」の使える機能を、確かめた内容で保存します。
                  {u.is_self ? '自分の画面にも、次の操作から反映されます。' : 'ログイン中のその人の画面にも、次の操作から反映されます。'}
                </p>
              ),
              confirmLabel: '保存する', variant: 'save',
            })
            if (ok) save.mutate()
          }}
        />
      )}
    </>
  )
}

/**
 * 「ユーザー」の管理を任せるときの、扱ってよい範囲。
 *
 * - 選べる範囲は、任せる人が任されている範囲までにする（サーバーが options で返す）
 * - 自分の分は、自分では変えられない（いまの範囲を出すだけ）
 */
function ManageScopeCard({ current, value, editable, self, onChange }: {
  current: ManageScope
  value: ManageScopeInput
  editable: boolean
  self: boolean
  onChange: (v: ManageScopeInput) => void
}) {
  const kinds = current.options?.kinds ?? []
  const depts = current.options?.departments ?? []
  // 「指定利用者」で選ぶ相手は、いま自分が扱える人だけ（一覧はサーバーが絞って返す）
  const users = useQuery({
    queryKey: ['users', 'manage-scope'],
    queryFn: () => api.get<ListResponse<{ id: number; login_id: string; display_name: string }>>('/api/users'),
    enabled: value.kind === 'users',
  })
  const toggle = (list: number[], id: number) => (
    list.includes(id) ? list.filter((x) => x !== id) : [...list, id]
  )
  return (
    <div className="card">
      <h2>「ユーザー」の管理を任せる範囲</h2>
      <p className="text-sm text-weak">
        この人が、どの利用者を扱えるかを決めます。範囲の外の人は、一覧にも出ず、番号を指定しても扱えません。
        {current.options?.note && <> {current.options.note}</>}
      </p>
      {current.needs_confirm && (
        <Notice tone="warn">
          <p className="mb-0">
            この範囲は、前の版からの引き継ぎで仮に決めたものです（{current.text}）。
            {current.note && <> {current.note}</>} 内容を確かめて、決め直してください。
          </p>
        </Notice>
      )}
      {self && (
        <Notice tone="info">
          <p className="mb-0">
            自分の範囲（{current.text}）は、自分では変えられません。広げるときは、ほかの管理者に頼んでください。
          </p>
        </Notice>
      )}
      <fieldset disabled={!editable}>
        <legend className="text-sm text-weak">扱ってよい範囲</legend>
        <div className="access-levels" role="radiogroup" aria-label="扱ってよい範囲">
          {kinds.map((k) => (
            <label key={k.value}>
              <input
                type="radio" name="manage-scope-kind" value={k.value}
                checked={value.kind === k.value}
                onChange={() => onChange({ ...value, kind: k.value as ManageKind })}
              />
              {k.label}
            </label>
          ))}
        </div>
        {value.kind === 'departments' && (
          <div className="access-strong" style={{ marginTop: '0.5rem' }}>
            {depts.length === 0 && <p className="text-sm text-weak mb-0">選べる部署がありません。</p>}
            {depts.map((d) => (
              <label key={d.id}>
                <input
                  type="checkbox"
                  checked={value.department_ids.includes(d.id)}
                  onChange={() => onChange({ ...value, department_ids: toggle(value.department_ids, d.id) })}
                />
                <span>{d.name}</span>
              </label>
            ))}
            <p className="text-sm text-weak mb-0">選んだ部署と、その配下の部署の人を扱えます（部署の決まっていない人は入りません）。</p>
          </div>
        )}
        {value.kind === 'users' && (
          <div className="access-strong" style={{ marginTop: '0.5rem' }}>
            {users.isLoading && <Loading />}
            {(users.data?.items ?? []).map((x) => (
              <label key={x.id}>
                <input
                  type="checkbox"
                  checked={value.user_ids.includes(x.id)}
                  onChange={() => onChange({ ...value, user_ids: toggle(value.user_ids, x.id) })}
                />
                <span>{x.display_name}（{x.login_id}）</span>
              </label>
            ))}
            <p className="text-sm text-weak mb-0">選んだ人だけを扱えます。</p>
          </div>
        )}
      </fieldset>
      <p className="text-sm text-weak mb-0">
        いまの範囲: <strong>{current.text}</strong>
        {current.granted_by_name && <>（{current.granted_by_name} が設定）</>}
      </p>
    </div>
  )
}

/** 管理者の役割の人と自分の分で、外せない権限（サーバーの accessKeep と同じ） */
const KEEP = ['core.user:read', 'core.user:update', 'core.role:read', 'core.role:update']

function FeatureRow({ feature: f, all, editable, keep, level, strong, scopeLabel, onLevel, onStrong }: {
  feature: AccessFeature
  all: AccessFeature[]
  editable: boolean
  /** 外せない権限を守る（管理者の役割の人・自分の分を個別に設定するとき） */
  keep: boolean
  level: AccessLevel
  strong: string[]
  scopeLabel: string
  onLevel: (l: AccessLevel) => void
  onStrong: (perm: string, on: boolean) => void
}) {
  const off = !f.module_enabled
  const name = `level-${f.key}`
  const noLevels = f.levels.length <= 1
  const keepRead = keep && (f.read ?? []).some((p) => KEEP.includes(p))
  const hint = [
    level === 'read' && f.read_label,
    level === 'write' && f.write_label,
    f.levels.includes('write') && needsText(f, all),
  ].filter(Boolean).join(' ')
  return (
    <tr className={off ? 'access-row-off' : undefined}>
      <th scope="row">
        {f.label}
        {off && <> <Badge tone="gray">会社で使っていない</Badge></>}
        {f.note && <span className="text-sm text-weak" style={{ display: 'block', fontWeight: 400 }}>{f.note}</span>}
      </th>
      <td>
        {noLevels ? (
          // 段階の無い機能（申請の承認・お知らせの宛先など）は、右の強い操作だけで決まる（「利用不可」と見せない）
          <span className="text-weak">—</span>
        ) : editable && !off ? (
          <div className="access-levels" role="radiogroup" aria-label={`${f.label}の段階`}>
            {f.levels.map((l) => (
              <label key={l}>
                <input type="radio" name={name} value={l} checked={level === l} disabled={keepRead && l === 'none'} onChange={() => onLevel(l)} />
                {LEVEL_LABEL[l]}
              </label>
            ))}
          </div>
        ) : (
          <span>{off ? LEVEL_LABEL.none : LEVEL_LABEL[level]}</span>
        )}
        {keepRead && <span className="text-sm text-weak" style={{ display: 'block' }}>「利用不可」にはできません（外せない管理）。</span>}
        {hint && <span className="text-sm text-weak" style={{ display: 'block' }}>{hint}</span>}
      </td>
      <td>
        {(f.strong ?? []).length === 0 ? <span className="text-weak">—</span> : (
          <div className="access-strong">
            {(f.strong ?? []).map((s) => {
              const fixed = keep && KEEP.includes(s.perm)
              const checked = strong.includes(s.perm) || fixed
              const needLevel = strongNeedsLevel(f) && level === 'none'
              return (
                <label key={s.perm}>
                  <input
                    type="checkbox"
                    checked={checked && !off}
                    disabled={!editable || off || needLevel || fixed}
                    onChange={(e) => onStrong(s.perm, e.target.checked)}
                  />
                  <Badge tone={s.kind === 'delete' ? 'red' : 'gray'}>{STRONG_KIND_LABEL[s.kind]}</Badge>
                  <span>{s.label}{fixed && '（外せません）'}</span>
                </label>
              )
            })}
          </div>
        )}
      </td>
      <td className="nowrap text-sm">{level !== 'none' && !off ? (scopeLabel || '—') : '—'}</td>
    </tr>
  )
}

function PlanView({ plan, features, saving, error, onBack, onSave }: {
  plan: AccessPlan
  features: AccessFeature[]
  saving: boolean
  error: unknown
  onBack: () => void
  onSave: () => void
}) {
  const session = useSession()
  const states = byKey(plan.states)
  const perms = plan.effective
  const menu = visibleNav(
    { can: (p) => p in perms, hasModule: (m) => session.hasModule(m), scopeOf: (p) => perms[p] },
  )
  const usable = features.filter((f) => {
    const st = states.get(f.key)
    return f.module_enabled && st && (st.level !== 'none' || st.strong.length > 0)
  })
  const groups = [...new Set(usable.map((f) => f.group))]

  return (
    <div className="card access-plan" aria-live="polite">
      <h2>この内容で保存すると：この人が使える機能と操作</h2>
      <p className="text-sm text-weak">
        決め方: <strong>{plan.mode === 'individual' ? 'この人だけ個別に設定する' : '役割の設定を引き継ぐ'}</strong>
      </p>
      {plan.notices.map((n) => (
        <Notice key={n} tone="info"><p className="mb-0">{n}</p></Notice>
      ))}
      {(plan.more.length > 0 || plan.less.length > 0) && (
        <ul className="access-diff">
          {plan.more.length > 0 && <li>役割の設定より<strong>増える</strong>もの：{plan.more.join('、')}</li>}
          {plan.less.length > 0 && <li>役割の設定より<strong>減る</strong>もの：{plan.less.join('、')}</li>}
        </ul>
      )}

      {groups.length === 0 ? (
        <p>業務の機能は使えません（ホーム・お知らせ・自分の申請だけ）。</p>
      ) : (
        <div className="access-plan-groups">
          {groups.map((g) => (
            <div key={g}>
              <h3>{g}</h3>
              <ul className="access-summary">
                {usable.filter((f) => f.group === g).map((f) => {
                  const st = states.get(f.key)!
                  const ops = (f.strong ?? []).filter((s) => st.strong.includes(s.perm)).map((s) => s.label)
                  return (
                    <li key={f.key}>
                      <strong>{f.label}</strong>：{st.level === 'none' ? '（画面は使わない）' : LEVEL_LABEL[st.level]}
                      {st.scope_label && <span className="text-weak">（見える範囲: {st.scope_label}）</span>}
                      {ops.length > 0 && <span className="access-ops">　強い操作: {ops.join('、')}</span>}
                    </li>
                  )
                })}
              </ul>
            </div>
          ))}
        </div>
      )}

      <h3>メニューに出る画面</h3>
      <div className="access-menu-preview">
        {menu.map((c) => (
          <div className="cat" key={c.key}>
            <strong>{c.label}</strong>
            {c.items.length > 0 && (
              <span className="text-sm">{c.items.map((i) => i.label).join('・')}</span>
            )}
          </div>
        ))}
      </div>

      <ErrorBox error={error} />
      <div className="dialog-actions">
        <button type="button" className="btn" onClick={onBack}>戻って直す</button>
        <button type="button" className="btn btn-save" onClick={onSave} disabled={saving}>
          {saving ? '保存しています…' : 'この内容で保存する'}
        </button>
      </div>
    </div>
  )
}
