/** 申請・承認の一覧と詳細。 */
import { useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../api/client'
import { useSubmitKey } from '../api/submit'
import type { ApprovalRequest, ListResponse } from '../api/types'
import { useSession } from '../app/SessionContext'
import {
  ConfirmDialog, DataCards, EmptyState, ErrorBox, Loading, Notice, StatusBadge,
  formatDateTime, formatYen,
} from '../components/ui'
import { Pager, useListParams } from '../components/sales'
import { SortNote, SortTh, listSorter } from '../components/SortHeader'
import { FLOW_SORT_WORDS } from '../components/listSort'
import type { SortDefs } from '../components/listSort'
import { GuardedLink } from '../components/GuardedLink'
import { ExportButtons } from '../components/ExportButtons'
import { DelegationPanel } from './DelegationPanel'

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const APPROVAL_SORTS = {
  status: { label: '状態', kind: 'text', words: FLOW_SORT_WORDS },
  target_type: { label: '種別', kind: 'text', words: { asc: '種別の順', desc: '種別の逆の順' } },
  title: { label: '件名', kind: 'text' },
  requester: { label: '申請者', kind: 'text' },
  amount: { label: '金額', kind: 'number' },
  requested_at: { label: '申請日時', kind: 'date' },
} satisfies SortDefs

const APPROVALS_PER_PAGE = 50

/** 申請を出す画面（申請はそれぞれの画面から出す。この画面は状況の確認と承認）。 */
const REQUEST_PLACES: { module: string; permission: string; to: string; label: string; how: string }[] = [
  { module: 'quote', permission: 'sales.quote:create', to: '/quotes', label: '見積の確定', how: '見積の画面の「承認を申請する」' },
  { module: 'invoice', permission: 'sales.invoice:create', to: '/invoices', label: '請求書の発行・取消', how: '請求書の画面の「発行の承認を申請する」「取消の承認を申請する」' },
  { module: 'attendance', permission: 'attendance.correction:create', to: '/attendance', label: '勤怠の修正', how: '勤務表のその日の「修正を申請」' },
  { module: 'leave', permission: 'leave.request:create', to: '/leave', label: '休暇', how: '休暇の画面の「この内容で申請する」' },
  { module: 'expense', permission: 'expense.claim:create', to: '/expenses', label: '経費', how: '経費の画面の「＋ 経費を申請する」' },
  { module: 'inventory', permission: 'inventory.stock:adjust', to: '/inventory/adjustments', label: '棚卸の調整', how: '「＋ 棚卸の調整を申請する」か、品目の画面の「棚卸の調整」' },
  { module: 'board', permission: 'board.post:create', to: '/board', label: '掲示板の投稿（承認が要る設定のとき）', how: '掲示板の「＋ 投稿する」' },
]

/** 申請はどこから出すか（会社で使っていて、本人が申請できるものだけ。開けない画面はリンクにしない）。 */
function RequestPlacesCard() {
  const session = useSession()
  const places = REQUEST_PLACES.filter((p) => session.hasModule(p.module) && session.can(p.permission))
  if (places.length === 0) return null
  return (
    <div className="card request-places">
      <h2>申請はどこから出すか</h2>
      <p className="text-sm text-weak">申請は、それぞれの画面から出します。この画面では、申請の状況の確認と、承認・差戻しを行います。</p>
      <ul>
        {places.map((p) => (
          <li key={p.label}>{p.to ? <GuardedLink to={p.to}>{p.label}</GuardedLink> : p.label}：{p.how}</li>
        ))}
      </ul>
    </div>
  )
}

export function ApprovalsPage() {
  // 表示・状態・並び順・ページは URL に持つ（申請を開いて「戻る」を押しても、同じ条件・同じ並び順で表示する）
  const list = useListParams()
  const view = list.get('view') || 'all'
  const status = list.get('status')
  const sorter = listSorter(list, APPROVAL_SORTS)
  const params = query({
    view: view === 'all' ? undefined : view, status: status || undefined, ...sorter.params,
    page: list.page, per_page: APPROVALS_PER_PAGE,
  })

  const { data, isLoading, error } = useQuery({
    queryKey: ['approvals', params],
    queryFn: () => api.get<ListResponse<ApprovalRequest>>(`/api/approvals${params}`),
  })
  // 保存は一覧と同じ条件・同じ並び順・同じ見られる範囲で（ページに分けずに、条件に合うものを保存する）
  const exportPath = `/api/approvals/export${query({
    view: view === 'all' ? undefined : view, status: status || undefined, ...sorter.params,
  })}`

  return (
    <>
      <div className="page-header">
        <div>
          <h1>申請・承認</h1>
          <p className="page-description">
            申請の状況を確認したり、承認・差戻しを行います。
          </p>
        </div>
        <div className="spacer" />
        <ExportButtons path={exportPath} label="申請・承認の一覧" />
      </div>

      <div className="card">
        <div className="toolbar">
          <label>
            表示{' '}
            <select value={view} onChange={(e) => list.set({ view: e.target.value === 'all' ? undefined : e.target.value })}>
              <option value="all">すべて</option>
              <option value="pending">自分の承認待ち</option>
              <option value="mine">自分の申請</option>
            </select>
          </label>
          <label>
            状態{' '}
            <select value={status} onChange={(e) => list.set({ status: e.target.value })}>
              <option value="">すべて</option>
              <option value="pending">申請中</option>
              <option value="approved">承認済み</option>
              <option value="returned">差戻し</option>
              <option value="rejected">却下</option>
              <option value="withdrawn">取下げ</option>
              <option value="draft">下書き</option>
            </select>
          </label>
        </div>

        <SortNote sorter={sorter} />
        <ErrorBox error={error} />
        {isLoading ? (
          <Loading />
        ) : !data || data.items.length === 0 ? (
          <EmptyState
            title="該当する申請はありません"
            hint="表示の条件を変えると、ほかの申請が見つかるかもしれません。"
          />
        ) : (
          <DataCards more>
            {/* 状態・種別・申請者・金額・日時・操作は折り返さず、長い件名は件名の列で折り返す（件名は 12 文字分より狭くしない）。
                1024px などでは表を横に送り、「開く」は右端に固定して隠さない。
                スマートフォンの幅では 1 件ずつのカードになる（件名を大きく、申請者・金額は「すべての項目を表示」で） */}
            <table className="data approvals-list cards">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="status" />
                  <SortTh sorter={sorter} k="target_type" />
                  <SortTh sorter={sorter} k="title" />
                  <SortTh sorter={sorter} k="requester" />
                  <SortTh sorter={sorter} k="amount" className="num" />
                  <SortTh sorter={sorter} k="requested_at" />
                  <th className="sticky-end"><span className="sr-only">操作</span></th>
                </tr>
              </thead>
              <tbody>
                {data.items.map((req) => (
                  <tr key={req.id}>
                    <td className="nowrap" data-label="状態"><StatusBadge status={req.status} label={req.status_label} /></td>
                    <td className="nowrap" data-label="種類">{req.target_type_name}</td>
                    <td className="cell-main" data-label="件名">
                      <div className="cell-wrap">
                        {req.title}
                        {req.delegated_from && req.delegated_from.length > 0 && (
                          <span className="text-sm text-weak" style={{ display: 'block' }}>
                            （{req.delegated_from.join('さん・')}さんの代理）
                          </span>
                        )}
                      </div>
                    </td>
                    <td className="nowrap" data-label="申請者">{req.requester_name}</td>
                    <td className="num nowrap" data-label="金額">{req.amount ? formatYen(req.amount) : ''}</td>
                    <td className="nowrap cell-more" data-label="申請日時">{formatDateTime(req.requested_at)}</td>
                    <td className="actions sticky-end">
                      <Link to={`/approvals/${req.id}`} className="btn btn-sm">開く</Link>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        )}
        <Pager page={list.page} perPage={APPROVALS_PER_PAGE} total={data?.total ?? 0} onPage={(pg) => list.set({ page: pg })} />
      </div>

      <RequestPlacesCard />

      {/* わたしの代理（出張・休みのあいだ、ほかの承認者に代わりに承認してもらう） */}
      <DelegationPanel mode="mine" />

    </>
  )
}

type ActionKind = 'approve' | 'return' | 'reject' | 'withdraw'

const ACTION_META: Record<ActionKind, { label: string; variant: 'approve' | 'danger' | 'submit'; warning: string }> = {
  approve: {
    label: '承認する',
    variant: 'approve',
    warning: 'この申請を承認します。次の承認者へ進むか、すべての承認が終われば確定します。',
  },
  return: {
    label: '差し戻す',
    variant: 'submit',
    warning: '申請者に修正を依頼します。申請者は内容を直して再申請できます。',
  },
  reject: {
    label: '却下する',
    variant: 'danger',
    warning: 'この申請を却下します。却下すると、この申請は終了します（取り消せません）。',
  },
  withdraw: {
    label: '取り下げる',
    variant: 'danger',
    warning: '自分の申請を取り下げます。承認者への依頼は取り消されます。',
  },
}

export function ApprovalDetailPage() {
  const { id } = useParams<{ id: string }>()
  const session = useSession()
  const queryClient = useQueryClient()

  const [comment, setComment] = useState('')
  const [pending, setPending] = useState<ActionKind | null>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['approval', id],
    queryFn: () => api.get<ApprovalRequest>(`/api/approvals/${id}`),
    enabled: Boolean(id),
  })

  // 承認・差戻し・却下・取下げの送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る。
  // 操作の種類が変われば別の識別子）
  const actKey = useSubmitKey()
  const act = useMutation({
    mutationFn: (action: ActionKind) =>
      actKey.run((key) => api.post(`/api/approvals/${id}/act`, {
        action,
        comment,
        version: data?.version ?? 0,
        request_key: key,
      }), action),
    onSuccess: async () => {
      setPending(null)
      setComment('')
      await queryClient.invalidateQueries({ queryKey: ['approval', id] })
      await queryClient.invalidateQueries({ queryKey: ['approvals'] })
      await queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      await session.refresh()
    },
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!data) return null

  const isRequester = data.requester_user_id === session.user?.id
  // 自分の枠か代理として操作できるときだけボタンを出す（viewer はサーバーが返す。無ければ権限で判断する）
  const canApprove = data.status === 'pending'
    && (data.viewer ? data.viewer.can_act : session.can('approval.request:approve'))
  const onBehalf = data.viewer?.on_behalf_of ?? []
  const canWithdraw = isRequester && ['pending', 'returned', 'draft'].includes(data.status)
  const target = targetLink(data)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{data.target_type_name}</h1>
          <p className="page-description">{data.title}</p>
        </div>
        <div className="spacer" />
        <StatusBadge status={data.status} label={data.status_label} />
      </div>

      <ErrorBox error={act.error} />

      <div className="card">
        <h2>申請の内容</h2>
        <table className="data">
          <tbody>
            <tr><th style={{ width: 180 }}>申請者</th><td>{data.requester_name}</td></tr>
            {target && (
              <tr>
                <th>対象の書類</th>
                <td><Link to={target.to}>{target.label}</Link></td>
              </tr>
            )}
            <tr><th>申請日時</th><td>{formatDateTime(data.requested_at) || '（未申請）'}</td></tr>
            {data.amount > 0 && <tr><th>金額</th><td>{formatYen(data.amount)}</td></tr>}
            {data.decided_at && <tr><th>決定日時</th><td>{formatDateTime(data.decided_at)}</td></tr>}
            {data.revision > 0 && (
              <tr>
                <th>再承認</th>
                <td>
                  {data.revision} 回目
                  {data.previous_approved_at &&
                    `（前回の承認: ${formatDateTime(data.previous_approved_at)}）`}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>

      <div className="card">
        <h2>承認の流れ</h2>
        <ul className="steps">
          {data.steps.map((step) => {
            const cls =
              step.status === 'approved' ? 'done'
              : step.step_no === data.current_step_no && data.status === 'pending' ? 'current'
              : ''
            return (
              <li key={step.step_no} className={cls}>
                <span className="step-no">{step.step_no}</span>
                <span style={{ flex: 1 }}>
                  <strong>{step.name}</strong>
                  <span className="text-sm text-weak" style={{ display: 'block' }}>
                    承認者: {step.assignee_names.join('、') || '（未確定）'}
                    {step.required_approvals > 1 &&
                      `　${step.approvals_done}/${step.required_approvals} 名が承認済み`}
                  </span>
                </span>
                <StatusBadge status={step.status} label={stepStatusLabel(step.status)} />
              </li>
            )
          })}
        </ul>
      </div>

      {(canApprove || canWithdraw) && (
        <div className="card">
          <h2>この申請への操作</h2>
          {canApprove && onBehalf.length > 0 && (
            <Notice tone="info">
              <p className="mb-0">
                <strong>{onBehalf.join('さん・')}さんの代理</strong>として操作します。
                履歴には「（{onBehalf.join('さん・')}さんの代理）」と残ります。
              </p>
            </Notice>
          )}
          <div className="field">
            <label htmlFor="approval-comment">コメント（任意）</label>
            <textarea
              id="approval-comment"
              rows={3}
              value={comment}
              onChange={(e) => setComment(e.target.value)}
              placeholder="差戻しや却下のときは、理由を書くと相手に伝わりやすくなります。"
            />
          </div>
          <div className="btn-row">
            {canApprove && (
              <>
                <button type="button" className="btn btn-approve" onClick={() => setPending('approve')}>
                  承認する
                </button>
                <button type="button" className="btn btn-outline-warn" onClick={() => setPending('return')}>
                  差し戻す
                </button>
                <button type="button" className="btn btn-outline-danger" onClick={() => setPending('reject')}>
                  却下する
                </button>
              </>
            )}
            {canWithdraw && (
              <button type="button" className="btn btn-outline-danger" onClick={() => setPending('withdraw')}>
                取り下げる
              </button>
            )}
          </div>
        </div>
      )}

      <div className="card">
        <h2>これまでの経過</h2>
        {data.actions.length === 0 ? (
          <p className="text-weak mb-0">まだ操作はありません。</p>
        ) : (
          <ul className="timeline">
            {data.actions.map((a) => (
              <li key={a.id}>
                <div className="when">{formatDateTime(a.acted_at)}</div>
                <div>
                  <span className="who">{a.actor_name}</span> が
                  <strong>{a.action_label}</strong>
                  {a.on_behalf_name && `（${a.on_behalf_name} さんの代理）`}
                </div>
                {a.comment && <div className="text-sm">{a.comment}</div>}
              </li>
            ))}
          </ul>
        )}
      </div>

      {pending && (
        <ConfirmDialog
          title={`${ACTION_META[pending].label}前に、内容をご確認ください`}
          message={
            <>
              <p><strong>{data.target_type_name}</strong>：{data.title}</p>
              <p>{ACTION_META[pending].warning}</p>
              {comment && <p className="text-sm">コメント：{comment}</p>}
            </>
          }
          confirmLabel={ACTION_META[pending].label}
          variant={ACTION_META[pending].variant}
          busy={act.isPending} error={act.error}
          onCancel={() => setPending(null)}
          onConfirm={() => act.mutate(pending)}
        />
      )}
    </>
  )
}

/** 申請の対象になっている書類の画面（承認する前に中身を確かめられるように）。 */
function targetLink(req: ApprovalRequest): { to: string; label: string } | null {
  switch (req.target_type) {
    case 'quote_confirm':
      return { to: `/quotes/${req.target_id}`, label: '見積を開いて内容を確かめる' }
    case 'invoice_issue':
    case 'invoice_cancel':
      return { to: `/invoices/${req.target_id}`, label: '請求書を開いて内容を確かめる' }
    case 'credit_note_issue':
      // 返還請求書（返品・値引き）の発行の申請。承認されるまで発行しない
      return { to: `/credit-note-requests/${req.target_id}`, label: '返品・値引きの内容を確かめる' }
    case 'attendance_correction':
      return { to: `/attendance/corrections/${req.target_id}`, label: '修正の内容と勤務表を確かめる' }
    case 'leave_request':
      return { to: `/leave/requests/${req.target_id}`, label: '休暇の申請の内容を確かめる' }
    case 'board_post':
      return { to: `/board/${req.target_id}`, label: '投稿の内容を確かめる' }
    case 'expense_request':
      return { to: `/expenses/${req.target_id}`, label: '経費の明細と領収書を確かめる' }
    case 'stock_adjustment':
      return { to: `/inventory/adjustments?focus=${req.target_id}`, label: '棚卸の調整の内容を確かめる' }
    default:
      return null
  }
}

function stepStatusLabel(status: string): string {
  switch (status) {
    case 'waiting': return '未着手'
    case 'active': return '承認待ち'
    case 'approved': return '承認済み'
    case 'returned': return '差戻し'
    case 'rejected': return '却下'
    case 'skipped': return '対象外'
    default: return status
  }
}
