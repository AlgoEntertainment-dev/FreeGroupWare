/**
 * 社員の招待のリンク（「管理」→「ユーザー」の画面の中。2026-09-28）。
 *
 * - 利用者を作れる人だけに出す（サーバーも、利用者の追加と同じ判定で確かめる）
 * - リンクは 1 回だけ使え、期限がある。取り消せる。まだ使われていない招待の一覧を出す
 * - アプリからはメールを送らない。作ったリンクをコピーして、管理者が本人へ渡す（「送りました」とは出さない）
 * - リンクは、作った直後のこの画面でだけ見られる（サーバーには合言葉のハッシュしか残らない）
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import type { Employee } from '../api/types'
import type { CreatedInvitation, InvitationList } from '../api/invitations'
import { inviteLink, inviteLinkBase } from '../api/invitations'
import { useSession } from '../app/SessionContext'
import { useConfirmPopup } from '../components/ConfirmPopup'
import {
  Badge, DataCards, EmptyState, ErrorBox, Loading, Notice, SelectField, TextField, fieldError, formatDateTime,
} from '../components/ui'

interface Props {
  /** 付けられる役割（役割の一覧を見られない人には、管理者のほかの初めからある役割） */
  roleOptions: { code: string; name: string }[]
  /** ひも付けられる社員（社員名簿を使う会社で、見られる人だけ。すでにユーザーのある社員は除いて渡す） */
  employees: Employee[] | undefined
}

interface InviteForm {
  email: string
  roles: string[]
  employee_id: number | null
  hours: number
}

export function InvitationsPanel({ roleOptions, employees }: Props) {
  const session = useSession()
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [form, setForm] = useState<InviteForm | null>(null)
  const [created, setCreated] = useState<CreatedInvitation | null>(null)
  const [message, setMessage] = useState('')
  const [defaultHours, setDefaultHours] = useState<number | null>(null)

  const list = useQuery({
    queryKey: ['user-invitations'],
    queryFn: () => api.get<InvitationList>('/api/user-invitations'),
  })

  const create = useMutation({
    mutationFn: (f: InviteForm) => api.post<CreatedInvitation>('/api/user-invitations', f),
    onSuccess: async (res) => {
      setForm(null)
      setCreated(res)
      setMessage('')
      await queryClient.invalidateQueries({ queryKey: ['user-invitations'] })
    },
  })

  const revoke = useMutation({
    mutationFn: (id: number) => api.del<{ message: string }>(`/api/user-invitations/${id}`),
    onSuccess: async (res) => {
      setMessage(res?.message ?? '招待のリンクを取り消しました。')
      await queryClient.invalidateQueries({ queryKey: ['user-invitations'] })
    },
  })

  const saveDefault = useMutation({
    mutationFn: (hours: number) => api.put<{ message: string }>('/api/user-invitations/settings', { default_hours: hours }),
    onSuccess: async (res) => {
      setMessage(res?.message ?? '有効期間の既定を保存しました。')
      setDefaultHours(null)
      await queryClient.invalidateQueries({ queryKey: ['user-invitations'] })
    },
  })

  const choices = list.data?.hour_choices ?? []
  const employeeOptions = [
    { value: '', label: '（社員と紐づけない）' },
    ...(employees ?? []).map((e) => ({
      value: String(e.id),
      label: `${e.employee_no} ${e.last_name} ${e.first_name}${e.department_name ? `（${e.department_name}）` : ''}`,
    })),
  ]

  return (
    <div className="card">
      <div className="page-header" style={{ marginBottom: 12 }}>
        <div>
          <h2 className="mt-0">招待のリンク</h2>
          <p className="page-description">
            本人にログインID とパスワードを決めてもらい、この会社のユーザーとして参加してもらいます。リンクは 1 回だけ使え、期限があります。
          </p>
        </div>
        <div className="spacer" />
        <button
          type="button" className="btn btn-save"
          onClick={() => {
            create.reset()
            setForm({ email: '', roles: ['employee'], employee_id: null, hours: list.data?.default_hours ?? 72 })
          }}
          disabled={!list.data}
        >
          ＋ 招待のリンクを作る
        </button>
      </div>

      {message && <Notice tone="ok"><p className="mb-0">{message}</p></Notice>}
      <ErrorBox error={list.error} />
      <ErrorBox error={revoke.error} />

      {list.isLoading ? (
        <Loading />
      ) : (list.data?.items.length ?? 0) === 0 ? (
        <EmptyState title="まだ使われていない招待はありません" hint="「招待のリンクを作る」で、参加してもらう人へ渡すリンクを作れます。" />
      ) : (
        <DataCards>
          <table className="data cards">
            <thead>
              <tr>
                <th>宛先</th>
                <th>役割</th>
                <th>社員（部署）</th>
                <th>期限</th>
                <th>作った人</th>
                <th>状態</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {(list.data?.items ?? []).map((inv) => (
                <tr key={inv.id}>
                  <td className="cell-main" data-label="宛先">{inv.email}</td>
                  <td data-label="役割">{inv.role_names.join('・')}</td>
                  <td data-label="社員（部署）">
                    {inv.employee_name ? `${inv.employee_name}${inv.department_name ? `（${inv.department_name}）` : ''}` : '—'}
                  </td>
                  <td className="nowrap text-sm" data-label="期限">{formatDateTime(inv.expires_at)}</td>
                  <td data-label="作った人">{inv.created_by_name || '—'}</td>
                  <td data-label="状態">
                    {inv.state === 'open' ? <Badge tone="green">使える</Badge> : <Badge tone="gray">期限切れ</Badge>}
                  </td>
                  <td className="actions">
                    <button
                      type="button" className="btn btn-sm btn-outline-danger"
                      disabled={revoke.isPending}
                      onClick={async () => {
                        const ok = await confirm({
                          title: `${inv.email} への招待のリンクを取り消しますか？`,
                          message: inv.state === 'open'
                            ? <p>取り消すと、このリンクでは参加できなくなります。渡してしまったリンクを止めるときにも使います。</p>
                            : <p>期限の切れた招待を、一覧から外します。</p>,
                          confirmLabel: '取り消す', variant: 'danger',
                        })
                        if (ok) revoke.mutate(inv.id)
                      }}
                    >
                      取り消す
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </DataCards>
      )}

      {list.data?.can_change_default && (
        <div className="btn-row" style={{ marginTop: 16, alignItems: 'flex-end' }}>
          <div style={{ minWidth: 220 }}>
            <SelectField
              label="招待のリンクの有効期間（作るときの既定）"
              value={String(defaultHours ?? list.data.default_hours)}
              onChange={(v) => setDefaultHours(Number(v))}
              options={choices.map((c) => ({ value: String(c.hours), label: c.label }))}
              error={fieldError(saveDefault.error, 'default_hours')}
            />
          </div>
          <button
            type="button" className="btn"
            style={{ marginBottom: 16 }}
            disabled={saveDefault.isPending || defaultHours === null || defaultHours === list.data.default_hours}
            onClick={() => defaultHours !== null && saveDefault.mutate(defaultHours)}
          >
            既定を保存する
          </button>
        </div>
      )}
      <ErrorBox error={saveDefault.error} />

      {form && (
        <div className="dialog-backdrop" onClick={() => setForm(null)}>
          <div className="dialog" role="dialog" aria-modal="true" aria-labelledby="invite-dialog-title" onClick={(e) => e.stopPropagation()}>
            <h2 id="invite-dialog-title">招待のリンクを作る</h2>
            <ErrorBox error={create.error} />
            <form
              onSubmit={(e) => {
                e.preventDefault()
                create.mutate(form)
              }}
            >
              <TextField
                label="宛先のメールアドレス" required type="email" autoComplete="off"
                value={form.email}
                onChange={(v) => setForm({ ...form, email: v })}
                hint="だれへの招待かを見分けるための控えです。この画面からメールは送りません。"
                error={fieldError(create.error, 'email')}
              />
              <div className="field">
                <label>役割<span className="required">必須</span></label>
                {roleOptions.filter((r) => r.code !== 'admin').map((r) => (
                  <div className="checkbox-row" key={r.code}>
                    <input
                      type="checkbox"
                      id={`invite-role-${r.code}`}
                      checked={form.roles.includes(r.code)}
                      onChange={(e) => {
                        const next = e.target.checked ? [...form.roles, r.code] : form.roles.filter((c) => c !== r.code)
                        setForm({ ...form, roles: next })
                      }}
                    />
                    <label htmlFor={`invite-role-${r.code}`} style={{ fontWeight: 400, marginBottom: 0 }}>{r.name}</label>
                  </div>
                ))}
                <div className="text-sm text-weak">
                  管理者の役割は、招待では付けられません（リンクが漏れたときの害が大きいため）。参加したあとに、ユーザーの「編集」で付けてください。
                  {!session.user?.is_admin && ' あなたが持っていない権限を含む役割も付けられません。'}
                </div>
                {fieldError(create.error, 'roles') && <div className="field-error">{fieldError(create.error, 'roles')}</div>}
              </div>
              {employees && (
                <SelectField
                  label="社員と紐づける"
                  value={form.employee_id ? String(form.employee_id) : ''}
                  onChange={(v) => setForm({ ...form, employee_id: v ? Number(v) : null })}
                  options={employeeOptions}
                  hint="部署は、紐づけた社員の部署になります（部署ごとの閲覧範囲や承認ルートの判定に使います）。すでにユーザーのある社員は出ません。"
                  error={fieldError(create.error, 'employee_id')}
                />
              )}
              <SelectField
                label="有効期間"
                value={String(form.hours)}
                onChange={(v) => setForm({ ...form, hours: Number(v) })}
                options={choices.map((c) => ({ value: String(c.hours), label: c.label }))}
                hint="この長さを過ぎると、リンクは使えなくなります。"
                error={fieldError(create.error, 'hours')}
              />
              <div className="dialog-actions">
                <button type="button" className="btn" onClick={() => setForm(null)}>キャンセル</button>
                <button type="submit" className="btn btn-save" disabled={create.isPending || !form.email || form.roles.length === 0}>
                  {create.isPending ? '作っています…' : '招待のリンクを作る'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {created && <CreatedDialog created={created} onClose={() => setCreated(null)} />}
    </div>
  )
}

/** 作った招待のリンク（この画面を閉じると、二度と出せない）。 */
function CreatedDialog({ created, onClose }: {
  created: CreatedInvitation
  onClose: () => void
}) {
  const { base, note } = inviteLinkBase(window.location.origin, window.location.hostname, created.lan_urls)
  const link = inviteLink(base, created.path)
  const [copied, setCopied] = useState<'yes' | 'no' | null>(null)
  return (
    <div className="dialog-backdrop">
      <div className="dialog" role="dialog" aria-modal="true" aria-labelledby="invite-created-title">
        <h2 id="invite-created-title">招待のリンクを作りました</h2>
        <Notice tone="warn">
          <p className="mb-0">
            このリンクは、この画面を閉じると二度と表示できません。コピーして、メールやチャットで本人へ渡してください（この画面からは送りません）。
            なくしたときは、一覧から取り消して、作り直してください。
          </p>
        </Notice>
        <div className="field">
          <label htmlFor="invite-link">招待のリンク</label>
          <input
            id="invite-link" type="text" readOnly value={link} className="mono"
            onFocus={(e) => e.currentTarget.select()}
          />
          <div className="hint">期限: {formatDateTime(created.expires_at)}（1 回だけ使えます）</div>
        </div>
        <div className="btn-row" style={{ marginBottom: 12 }}>
          <button
            type="button" className="btn btn-save"
            onClick={async () => {
              try {
                await navigator.clipboard.writeText(link)
                setCopied('yes')
              } catch {
                setCopied('no')
              }
            }}
          >
            {copied === 'yes' ? 'コピーしました' : 'リンクをコピー'}
          </button>
          {copied === 'no' && <span className="text-sm">コピーできませんでした。上の欄のリンクを選んでコピーしてください。</span>}
        </div>
        {note === 'lan' && (
          <Notice tone="info">
            <p className="mb-0">このパソコン（親機）で開いているため、社内のほかのパソコンから開けるアドレスでリンクを作りました。</p>
          </Notice>
        )}
        {note === 'local-only' && (
          <Notice tone="warn">
            <p className="mb-0">
              このリンクは、このパソコン（親機）でしか開けません。社内のほかのパソコン・スマートフォンから開くには、
              管理者が「設定」→「接続設定」で「社内LANへ公開する」にしてから、作り直してください。
            </p>
          </Notice>
        )}
        <p className="text-sm text-weak">
          本人がリンクを開き、ログインID・表示名・パスワードを決めると、この会社のユーザーとして参加します。参加すると、一覧から消えます。
        </p>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>閉じる</button>
        </div>
      </div>
    </div>
  )
}
