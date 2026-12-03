/**
 * 予定の代理（自分の予定をほかの人に任せる）。
 *
 *   - 予定の代理（/schedule/delegations）: 「あなたの予定を任せている人」（任せる・段階や期限を変える・取り消す。持ち主はいつも自分）と、
 *     「あなたに任されている予定」（任せてくれた人と、いまできること。止まっている理由つき）
 *   - 予定の代理の一覧（/settings/schedule-delegations。schedule.delegation:manage）: 全員分の一覧と取り消し（付けることはできない）
 *
 * 決まりの判断はサーバー。画面は分かりやすく案内するだけ。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSession } from '../../app/SessionContext'
import {
  DELEGATION_LEVELS, delegationDraftProblem, delegationStatusTone, emptyDelegationDraft, expiresText, privateText,
  scheduleDelegationsApi, toDelegationDraft,
} from '../../api/scheduleDelegations'
import type { DelegationDraft, ScheduleDelegation } from '../../api/scheduleDelegations'
import { Badge, ErrorBox, Loading, Notice, TextField, fieldError } from '../../components/ui'
import { SaveButton, SavedBanner, SearchSelect, useSaveFeedback } from '../../components/form'
import type { SearchOption } from '../../components/form'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { Dialog } from '../ops/common'

/** 予定の代理（本人の画面）。 */
export function ScheduleDelegationsPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()
  const confirm = useConfirmPopup()
  const [draft, setDraft] = useState<DelegationDraft | null>(null)
  const mine = useQuery({ queryKey: ['schedule-delegations', 'mine'], queryFn: () => scheduleDelegationsApi.mine() })

  const refresh = async (message: string) => {
    feedback.succeed(message)
    await queryClient.invalidateQueries({ queryKey: ['schedule-delegations'] })
    await queryClient.invalidateQueries({ queryKey: ['schedule-people'] })
    await queryClient.invalidateQueries({ queryKey: ['schedule-events'] })
  }
  const revoke = useMutation({
    mutationFn: (d: ScheduleDelegation) => scheduleDelegationsApi.revoke(d.id),
    onSuccess: (res) => void refresh(res.message),
  })
  const askRevoke = async (d: ScheduleDelegation) => {
    const ok = await confirm({
      title: `${d.delegate_name}さんに任せている予定の代理を取り消しますか？`,
      message: (
        <p>
          {d.delegate_name}さんは、次の操作から、あなたの予定を代理で見る・入れる・変えることができなくなります（入っている予定は、そのまま残ります）。
          {d.delegate_name}さんにはお知らせが届きます。
        </p>
      ),
      confirmLabel: '取り消す',
    })
    if (ok) revoke.mutate(d)
  }

  const data = mine.data
  return (
    <>
      <div className="page-header">
        <div>
          <h1>予定の代理</h1>
          <p className="page-description">
            自分の予定を、ほかの社員に見てもらったり、代わりに入れて・変えて・取り消してもらったりできます。任せるのは予定の持ち主だけです。
          </p>
        </div>
        <div className="spacer" />
        <Link to="/schedule" className="btn">← 予定に戻る</Link>
      </div>

      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={mine.error ?? revoke.error} />

      {mine.isLoading || !data ? <Loading /> : (
        <>
          <div className="card">
            <div className="card-head">
              <h2>あなたの予定を任せている人</h2>
              {data.can_grant && (
                <button type="button" className="btn btn-save btn-sm" onClick={() => setDraft(emptyDelegationDraft())}>＋ 予定を任せる</button>
              )}
            </div>
            {!data.can_grant && (
              <Notice tone="info">
                <p className="mb-0">
                  このユーザーは社員名簿とひも付いていないため、予定を任せられません（任せられるのは社員の個人の予定です）。
                  管理者に「ユーザー」の画面で、社員とのひも付けを依頼してください。
                </p>
              </Notice>
            )}
            {data.granted.length === 0 ? <p className="text-weak">いまは、だれにも任せていません。</p> : (
              <DelegationTable
                rows={data.granted} who="delegate" busy={revoke.isPending}
                onEdit={(d) => setDraft(toDelegationDraft(d))} onRevoke={(d) => void askRevoke(d)}
              />
            )}
          </div>

          <div className="card">
            <h2>あなたに任されている予定</h2>
            {data.received.length === 0 ? <p className="text-weak">いまは、だれからも任されていません。</p> : (
              <>
                <DelegationTable rows={data.received} who="owner" />
                <p className="text-sm text-weak mb-0">
                  効いている代理は、<Link to="/schedule?view=me">予定の「わたしの予定」</Link>に、任せてくれた人の行が出ます。
                  予定を入れるときは「誰の予定」で選びます。任された代理を変える・取り消すのは、任せた人か管理者です（ほかの人に任せ直すことはできません）。
                </p>
              </>
            )}
          </div>

          <Notice tone="info" title="代理が効かなくなるとき">
            <ul className="mb-0">
              <li>期限の日が過ぎたとき（「期限切れ」と出ます）</li>
              <li>任せた人か任された人のユーザーが無効になったとき（「止まっている」と出ます。有効に戻すと、また効きます）</li>
              <li>任された人が予定を見られなくなったとき。予定を登録する権限の無い人は、どの段階で任されても見るだけです</li>
              <li>ユーザーが削除されたときは、その人が任せた・任された代理は消えます</li>
            </ul>
          </Notice>
          {data.can_manage_all && (
            <p><Link to="/settings/schedule-delegations">全員の予定の代理の一覧（管理者）を開く</Link></p>
          )}
        </>
      )}

      {draft && data && (
        <DelegationDialog
          draft={draft} today={data.today} selfUserId={session.user?.id}
          delegateName={data.granted.find((d) => d.id === draft.id)?.delegate_name ?? ''}
          onClose={() => setDraft(null)}
          onSaved={(m) => { setDraft(null); void refresh(m) }}
        />
      )}
    </>
  )
}

/** 予定の代理の一覧（管理者。全員分の一覧と取り消し。付けることはできない）。 */
export function ScheduleDelegationsAdminPage() {
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()
  const confirm = useConfirmPopup()
  const [keyword, setKeyword] = useState('')
  const all = useQuery({ queryKey: ['schedule-delegations', 'all'], queryFn: () => scheduleDelegationsApi.all() })
  const revoke = useMutation({
    mutationFn: (d: ScheduleDelegation) => scheduleDelegationsApi.revoke(d.id),
    onSuccess: async (res) => {
      feedback.succeed(res.message)
      await queryClient.invalidateQueries({ queryKey: ['schedule-delegations'] })
    },
  })
  const askRevoke = async (d: ScheduleDelegation) => {
    const ok = await confirm({
      title: `${d.owner_name}さんが${d.delegate_name}さんに任せている代理を取り消しますか？`,
      message: (
        <p>
          {d.delegate_name}さんは、次の操作から{d.owner_name}さんの予定を代理で見る・入れる・変えることができなくなります。
          お二人にお知らせが届きます。管理者は取り消せますが、代理を付けることはできません（付けるのは予定の持ち主だけです）。
        </p>
      ),
      confirmLabel: '取り消す',
    })
    if (ok) revoke.mutate(d)
  }
  const k = keyword.trim()
  const rows = (all.data?.items ?? []).filter((d) => !k || `${d.owner_name} ${d.delegate_name} ${d.delegate_login_id}`.includes(k))

  return (
    <>
      <div className="page-header">
        <div>
          <h1>予定の代理の一覧</h1>
          <p className="page-description">
            だれが、だれに、自分の予定を任せているかの一覧です（全員分）。取り消すことはできますが、代理を付けることはできません。
          </p>
        </div>
      </div>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={all.error ?? revoke.error} />
      <div className="card">
        <div className="toolbar">
          <input type="text" aria-label="名前で絞り込む" placeholder="名前・ログイン ID で絞り込む" value={keyword} onChange={(e) => setKeyword(e.target.value)} />
        </div>
        {all.isLoading ? <Loading /> : rows.length === 0 ? <p className="text-weak">予定の代理はありません。</p> : (
          <DelegationTable rows={rows} who="both" busy={revoke.isPending} onRevoke={(d) => void askRevoke(d)} />
        )}
        <p className="text-sm text-weak mb-0">
          「止まっている」は、ユーザーが無効になっている・予定を見る権限が無いなどで、いまは効いていない代理です（行は残り、条件が戻れば、また効きます）。
          管理者でも、ほかの人の非公開の予定の中身は見えません。
        </p>
      </div>
    </>
  )
}

function DelegationTable({ rows, who, onEdit, onRevoke, busy }: {
  rows: ScheduleDelegation[]
  /** delegate: 任された人を並べる（任せている一覧）/ owner: 任せてくれた人を並べる / both: 両方（管理者の一覧） */
  who: 'delegate' | 'owner' | 'both'
  onEdit?: (d: ScheduleDelegation) => void
  onRevoke?: (d: ScheduleDelegation) => void
  busy?: boolean
}) {
  const withActions = Boolean(onEdit || onRevoke)
  const sub = { display: 'block' } as const
  return (
    <div className="table-wrap">
      <table className={`data delegation-list${who === 'both' ? ' is-all' : ''}`}>
        <thead>
          <tr>
            {who !== 'delegate' && <th>任せた人（持ち主）</th>}
            {who !== 'owner' && <th>任された人（代理）</th>}
            <th>段階</th>
            <th>非公開の予定</th>
            <th>期限</th>
            <th>状態</th>
            {withActions && <th></th>}
          </tr>
        </thead>
        <tbody>
          {rows.map((d) => (
            <tr key={d.id}>
              {who !== 'delegate' && (
                <td>
                  {d.owner_name}
                  {d.owner_department && <span className="text-sm text-weak" style={sub}>{d.owner_department}</span>}
                </td>
              )}
              {who !== 'owner' && (
                <td>
                  {d.delegate_name}
                  <span className="text-sm text-weak" style={sub}>{[d.delegate_department, d.delegate_login_id].filter(Boolean).join('・')}</span>
                </td>
              )}
              <td>
                {d.level_label}
                {d.effective_level !== '' && d.effective_level !== d.level && (
                  <span className="text-sm text-weak" style={sub}>いまは「{d.effective_label}」（予定を登録する権限がありません）</span>
                )}
              </td>
              <td>{privateText(d.include_private)}</td>
              <td className="nowrap">{expiresText(d.expires_on)}</td>
              <td>
                <Badge tone={delegationStatusTone(d.status)}>{d.status_label}</Badge>
                {d.status === 'stopped' && d.stop_reasons.length > 0 && (
                  <span className="text-sm text-weak" style={sub}>{d.stop_reasons.join('。')}</span>
                )}
              </td>
              {withActions && (
                <td className="actions">
                  {onEdit && <button type="button" className="btn btn-sm" disabled={busy} onClick={() => onEdit(d)}>変える</button>}{' '}
                  {onRevoke && (
                    <button type="button" className="btn btn-sm btn-outline-danger" disabled={busy} onClick={() => onRevoke(d)}>取り消す</button>
                  )}
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function DelegationDialog({ draft, today, selfUserId, delegateName, onClose, onSaved }: {
  draft: DelegationDraft
  today: string
  selfUserId?: number
  /** 変えるときの、任された人の名前 */
  delegateName: string
  onClose: () => void
  onSaved: (message: string) => void
}) {
  const [d, setD] = useState(draft)
  const confirm = useConfirmPopup()
  const isNew = d.id === 0
  const candidates = useQuery({
    queryKey: ['schedule-delegation-candidates'],
    queryFn: () => scheduleDelegationsApi.candidates(),
    staleTime: 60_000,
    enabled: isNew,
  })
  const save = useMutation({
    mutationFn: () => (isNew ? scheduleDelegationsApi.grant(d) : scheduleDelegationsApi.update(d)),
    onSuccess: (res) => onSaved(res.message),
  })
  const problem = delegationDraftProblem(d, today, selfUserId)
  const options: SearchOption[] = (candidates.data?.items ?? []).map((c) => ({
    value: String(c.id), label: c.name, hint: [c.department, c.login_id].filter(Boolean).join('・'),
  }))
  const levelError = fieldError(save.error, 'level')

  return (
    <Dialog
      title={isNew ? '予定を任せる' : `${delegateName}さんに任せている内容を変える`}
      onClose={onClose}
      busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <SaveButton
            type="button" busy={save.isPending} disabled={Boolean(problem)}
            onClick={async () => {
              // 任せている内容を変えるときは、保存の前に確かめる（新しく任せるときは、そのまま保存する）
              if (!isNew && !(await confirm({
                title: 'この内容で代理を変えますか？',
                message: <p>{delegateName}さんに任せている内容を、入力した内容に変えます。{delegateName}さんにはお知らせが届きます。</p>,
                confirmLabel: '変更を保存する', variant: 'save',
              }))) return
              save.mutate()
            }}
          >
            {isNew ? '任せる' : '変更を保存する'}
          </SaveButton>
        </>
      )}
    >
      <ErrorBox error={candidates.error ?? save.error} />
      {isNew ? (
        <SearchSelect
          label="任せる人" required value={d.delegateUserId} onChange={(v) => setD({ ...d, delegateUserId: v })}
          options={options} placeholder="名前・部署・ログイン ID で探す"
          hint="有効で、予定を見られる人から選べます。" error={fieldError(save.error, 'delegate_user_id')}
        />
      ) : (
        <p>任せる人: <strong>{delegateName}</strong> さん（別の人に替えるときは、取り消してから新しく任せます）</p>
      )}
      <fieldset className="plain-fieldset delegation-levels">
        <legend>任せる段階</legend>
        {DELEGATION_LEVELS.map((l) => (
          <label key={l.value} className="radio-card">
            <input type="radio" name="delegation-level" value={l.value} checked={d.level === l.value} onChange={() => setD({ ...d, level: l.value })} />
            <span>
              <strong>{l.label}</strong>
              <span className="hint" style={{ display: 'block' }}>{l.hint}</span>
            </span>
          </label>
        ))}
        {levelError && <div className="field-error">{levelError}</div>}
      </fieldset>
      <div className="checkbox-row">
        <input type="checkbox" id="deleg-private" checked={d.includePrivate} onChange={(e) => setD({ ...d, includePrivate: e.target.checked })} />
        <label htmlFor="deleg-private">
          非公開の予定の中身も見せる
          <span className="hint" style={{ display: 'block' }}>
            印を付けないと、あなたの非公開の予定は「予定あり」とだけ見え、代理の人は変えることもできません。
          </span>
        </label>
      </div>
      <TextField
        label="期限（この日まで・任意）" type="date" value={d.expiresOn} onChange={(v) => setD({ ...d, expiresOn: v })}
        hint="空にすると期限なしです。期限の日が過ぎると、自動で止まります。" error={fieldError(save.error, 'expires_on')}
      />
      {problem && <p className="field-error mb-0" role="status">{problem}</p>}
    </Dialog>
  )
}
