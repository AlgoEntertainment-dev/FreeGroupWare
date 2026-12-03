/**
 * 代理承認の設定（open-issues P1-7）。
 *
 *   - mode="mine": 申請・承認の画面に置く「わたしの代理」（自分が頼んでいる代理と、頼まれている代理）
 *   - mode="all" : 承認設定の画面に置く「代理承認（全員分）」（管理者が、だれの代理でも見て・設定・終了する）
 *
 * 決まり（自分を代理にしない・期間の重なり・代理の代理など）の判断はサーバー。画面は分かりやすく案内するだけ。
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSession } from '../app/SessionContext'
import { useSubmitKey } from '../api/submit'
import {
  delegationsApi, draftProblem, emptyDelegationDraft, statusTone, toDelegationDraft,
} from '../api/delegations'
import type { Delegation, DelegationDraft } from '../api/delegations'
import { Badge, ConfirmDialog, ErrorBox, Loading, Notice, TextField, fieldError } from '../components/ui'
import { SaveButton, SavedBanner, SearchSelect, useSaveFeedback } from '../components/form'
import type { SearchOption } from '../components/form'
import { useConfirmPopup } from '../components/ConfirmPopup'
import { Dialog } from './ops/common'

export function DelegationPanel({ mode }: { mode: 'mine' | 'all' }) {
  const session = useSession()
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()
  const [includeClosed, setIncludeClosed] = useState(false)
  const [draft, setDraft] = useState<DelegationDraft | null>(null)
  const [ending, setEnding] = useState<Delegation | null>(null)

  const allowed = session.can('approval.delegation:read')
  const list = useQuery({
    queryKey: ['delegations', mode, includeClosed],
    queryFn: () => delegationsApi.list(mode, includeClosed),
    enabled: allowed,
  })

  const refresh = async () => {
    await queryClient.invalidateQueries({ queryKey: ['delegations'] })
    await queryClient.invalidateQueries({ queryKey: ['approvals'] })
  }

  // 終了の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const endKey = useSubmitKey()
  const end = useMutation({
    mutationFn: (d: Delegation) => endKey.run((key) => delegationsApi.end(d, key), d.id),
    onSuccess: async (res) => {
      setEnding(null)
      feedback.succeed(res.message)
      await refresh()
    },
  })

  if (!allowed) return null
  const data = list.data
  // 全員分は、自部署以上の範囲で見られる人だけに出す
  if (mode === 'all' && data && !data.can_view_all) return null

  const today = data?.today ?? ''
  const canCreate = mode === 'all' ? Boolean(data?.can_manage_others) : Boolean(data?.can_create_own)
  const items = data?.items ?? []
  const me = session.user?.id
  const mine = items.filter((d) => d.from_user_id === me)
  const forMe = items.filter((d) => d.to_user_id === me)

  return (
    <div className="card">
      <div className="card-head">
        <h2>{mode === 'all' ? '代理承認（全員分）' : 'わたしの代理'}</h2>
        {canCreate && (
          <button
            type="button" className="btn btn-save btn-sm"
            onClick={() => setDraft(emptyDelegationDraft(today, mode === 'mine' && me ? String(me) : ''))}
          >
            {mode === 'all' ? '＋ 代理を設定する' : '＋ 代理を頼む'}
          </button>
        )}
      </div>
      <p className="text-sm text-weak">
        {mode === 'all'
          ? 'だれが、いつ、だれに代理を頼んでいるかの一覧です。出張やお休みの人の代わりに、管理者が設定・終了することもできます。'
          : '出張やお休みで承認できない日は、代理の人を決めておくと申請が止まりません。代理の人は、期間中だけ、あなたの承認待ちを代わりに承認・差戻し・却下できます（履歴には「○○さんの代理」と残ります）。'}
      </p>

      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={list.error ?? end.error} />

      {list.isLoading ? (
        <Loading />
      ) : mode === 'all' ? (
        items.length === 0 ? (
          <p className="text-weak">いま設定されている代理はありません。</p>
        ) : (
          <DelegationTable rows={items} showFrom onEdit={(d) => setDraft(toDelegationDraft(d, today))} onEnd={setEnding} />
        )
      ) : (
        <>
          <h3 className="mt-0">あなたが頼んでいる代理</h3>
          {mine.length === 0 ? (
            <p className="text-weak">
              いまは代理を頼んでいません。
              {!canCreate && '（承認の権限がある人だけが、代理を頼めます）'}
            </p>
          ) : (
            <DelegationTable rows={mine} onEdit={(d) => setDraft(toDelegationDraft(d, today))} onEnd={setEnding} />
          )}
          {forMe.length > 0 && (
            <>
              <h3>あなたが頼まれている代理</h3>
              <p className="text-sm text-weak">
                期間中は、表示を「自分の承認待ち」にすると、頼んだ人の承認待ちも「（○○さんの代理）」として出ます。
              </p>
              <DelegationTable rows={forMe} showFrom hideTo />
            </>
          )}
        </>
      )}

      <div className="checkbox-row" style={{ marginTop: 12, marginBottom: 0 }}>
        <input
          type="checkbox" id={`delegation-closed-${mode}`}
          checked={includeClosed} onChange={(e) => setIncludeClosed(e.target.checked)}
        />
        <label htmlFor={`delegation-closed-${mode}`} style={{ fontWeight: 400, marginBottom: 0 }}>
          終わった代理も表示する
        </label>
      </div>

      {draft && (
        <DelegationDialog
          mode={mode}
          draft={draft}
          today={today}
          fromName={items.find((d) => d.id === draft.id)?.from_name ?? ''}
          onClose={() => setDraft(null)}
          onSaved={async (message) => {
            setDraft(null)
            feedback.succeed(message)
            await refresh()
          }}
        />
      )}

      {ending && (
        <ConfirmDialog
          title={ending.status === 'scheduled' ? 'この代理を取り消しますか？' : 'この代理を終了しますか？'}
          message={
            <>
              <p>
                <strong>{ending.from_name}</strong> さんの代理（代理: <strong>{ending.to_name}</strong> さん・{ending.period_label}）を
                {ending.status === 'scheduled' ? '取り消します' : '終了します'}。
              </p>
              <p>
                {ending.to_name} さんは、{ending.from_name} さんの代わりに承認できなくなります。{ending.to_name} さんにはお知らせが届きます。
              </p>
            </>
          }
          confirmLabel={ending.status === 'scheduled' ? '取り消す' : '終了する'}
          busy={end.isPending} error={end.error}
          onCancel={() => setEnding(null)}
          onConfirm={() => end.mutate(ending)}
        />
      )}
    </div>
  )
}

function DelegationTable({ rows, showFrom, hideTo, onEdit, onEnd }: {
  rows: Delegation[]
  showFrom?: boolean
  hideTo?: boolean
  onEdit?: (d: Delegation) => void
  onEnd?: (d: Delegation) => void
}) {
  const withActions = Boolean(onEdit || onEnd)
  return (
    <div className="table-wrap">
      <table className="data">
        <thead>
          <tr>
            {showFrom && <th>本来の承認者</th>}
            {!hideTo && <th>代理の人</th>}
            <th>期間</th>
            <th>理由</th>
            <th>状態</th>
            {withActions && <th></th>}
          </tr>
        </thead>
        <tbody>
          {rows.map((d) => (
            <tr key={d.id}>
              {showFrom && (
                <td>
                  {d.from_name}
                  {d.from_department && <span className="text-sm text-weak" style={{ display: 'block' }}>{d.from_department}</span>}
                </td>
              )}
              {!hideTo && (
                <td>
                  {d.to_name}
                  {d.to_department && <span className="text-sm text-weak" style={{ display: 'block' }}>{d.to_department}</span>}
                </td>
              )}
              <td className="nowrap">{d.period_label}</td>
              <td className="text-sm">
                {d.reason || <span className="text-weak">（なし）</span>}
                {d.updated_by_name && (
                  <span className="text-weak" style={{ display: 'block' }}>設定・変更: {d.updated_by_name}</span>
                )}
              </td>
              <td><Badge tone={statusTone(d.status)}>{d.status_label}</Badge></td>
              {withActions && (
                <td className="actions">
                  {d.can_manage && onEdit && (
                    <button type="button" className="btn btn-sm" onClick={() => onEdit(d)}>変更</button>
                  )}{' '}
                  {d.can_manage && onEnd && (
                    <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => onEnd(d)}>
                      {d.status === 'scheduled' ? '取り消す' : '終了する'}
                    </button>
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

function DelegationDialog({ mode, draft, today, fromName, onClose, onSaved }: {
  mode: 'mine' | 'all'
  draft: DelegationDraft
  today: string
  fromName: string
  onClose: () => void
  onSaved: (message: string) => void
}) {
  const [d, setD] = useState(draft)
  const confirm = useConfirmPopup()
  const candidates = useQuery({
    queryKey: ['delegation-candidates'],
    queryFn: () => delegationsApi.candidates(),
    staleTime: 60_000,
  })
  // 設定の送信の識別子（api/submit.ts の決まり。押し直しても代理は 1 件だけ設定される）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => (d.id ? delegationsApi.update(d) : createKey.run((key) => delegationsApi.create(d, key))),
    onSuccess: (res) => onSaved(res.message),
  })

  const isNew = d.id === 0
  const chooseFrom = mode === 'all' && isNew
  const problem = draftProblem(d, today)
  const options: SearchOption[] = (candidates.data?.items ?? []).map((c) => ({
    value: String(c.id), label: c.name, hint: c.department,
  }))
  const toOptions = options.filter((o) => o.value !== d.fromUserId)
  const title = isNew ? (mode === 'all' ? '代理を設定する' : '代理を頼む') : '代理の内容を変える'

  return (
    <Dialog
      title={title}
      onClose={onClose}
      busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <SaveButton
            type="button" busy={save.isPending} disabled={Boolean(problem)}
            onClick={async () => {
              // 設定済みの代理を変えるときは、保存の前に確かめる（新しく頼むときは、そのまま保存する）
              if (!isNew && !(await confirm({
                title: 'この内容で代理の設定を保存しますか？',
                message: d.toUserId !== draft.toUserId
                  ? <p>代理の人を替えます。前の代理の人には代理が終わったこと、新しい代理の人には代理を頼まれたことのお知らせが届きます。</p>
                  : <p>代理の期間・理由を、入力した内容で保存します。代理の人には、内容が変わったことのお知らせが届きます。</p>,
                confirmLabel: '変更を保存する', variant: 'save',
              }))) return
              save.mutate()
            }}
          >
            {isNew ? (mode === 'all' ? '設定する' : '代理を頼む') : '変更を保存する'}
          </SaveButton>
        </>
      )}
    >
      <ErrorBox error={candidates.error ?? save.error} />
      {chooseFrom ? (
        <SearchSelect
          label="代理を頼む人（本来の承認者）" required
          value={d.fromUserId} onChange={(v) => setD({ ...d, fromUserId: v })}
          options={options} error={fieldError(save.error, 'from_user_id')}
        />
      ) : (!isNew && mode === 'all' && fromName && (
        <p>本来の承認者: <strong>{fromName}</strong> さん</p>
      ))}
      <SearchSelect
        label="代理の人" required
        value={d.toUserId} onChange={(v) => setD({ ...d, toUserId: v })}
        options={toOptions}
        hint="承認の権限（申請を見る・承認する）がある、ログインできる人から選べます。"
        error={fieldError(save.error, 'to_user_id')}
      />
      <div className="form-grid">
        <TextField
          label="開始日" type="date" required value={d.startsOn}
          onChange={(v) => setD({ ...d, startsOn: v })} disabled={d.started}
          hint={d.started ? '始まっている代理の開始日は変えられません。' : 'きょう以降の日を選べます。'}
          error={fieldError(save.error, 'starts_on')}
        />
        <TextField
          label="終了日" type="date" required value={d.endsOn}
          onChange={(v) => setD({ ...d, endsOn: v })}
          hint="1 日だけのときは開始日と同じ日にします（1 年以内）。"
          error={fieldError(save.error, 'ends_on')}
        />
      </div>
      <TextField
        label="理由（任意）" value={d.reason} onChange={(v) => setD({ ...d, reason: v })}
        placeholder="例: 出張のため" error={fieldError(save.error, 'reason')}
      />
      <Notice tone="info">
        <p>
          期間は日本時間の日付です（開始日の 0 時から終了日の 23 時 59 分まで）。代理の人は期間中だけ、代わりに承認・差戻し・却下でき、
          履歴には「（○○さんの代理）」と残ります。代理の人にはお知らせが届きます。
        </p>
        <p className="mb-0">
          代理の代理はできません（その期間にご自身の代理を立てている人は選べません）。代理の人自身の申請は、代理では承認できません。
        </p>
      </Notice>
      {problem && <p className="field-error mb-0" role="status">{problem}</p>}
    </Dialog>
  )
}
