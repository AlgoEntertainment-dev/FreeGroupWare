/** 休暇: わたしの休暇（残りの日数・申請・履歴）。employee_id を付けると、見てよい範囲の社員の休暇を見る。 */
import { useEffect, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { LeaveBalance, LeavePreview, LeaveRequest, LeaveSummary } from '../../api/people'
import { LEAVE_UNITS, daysText, jpDate, leaveStatusTone } from '../../api/people'
import { todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import {
  Badge, ConfirmDialog, DataCards, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime,
} from '../../components/ui'
import { MoreDetails, SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'
import { ReasonDialog } from '../../components/sales'
import { ApprovalRouteNotice } from '../../components/ApprovalRouteNotice'
import { EmployeeLinkNotice, isNoEmployee } from '../../components/EmployeeLink'
import { useConfirmPopup } from '../../components/ConfirmPopup'

type LeaveGrantRow = LeaveBalance['grants'][number]

export function LeavePage() {
  const [params] = useSearchParams()
  const employeeId = params.get('employee_id') ?? ''
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const [withdrawing, setWithdrawing] = useState<LeaveRequest | null>(null)
  const [cancelling, setCancelling] = useState<LeaveRequest | null>(null)

  const summary = useQuery({
    queryKey: ['leave-summary', employeeId],
    queryFn: () => api.get<LeaveSummary>(`/api/leave/summary${query({ employee_id: employeeId })}`),
  })

  const done = async (message: string) => {
    saved.succeed(message)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['leave-summary'] }),
      queryClient.invalidateQueries({ queryKey: ['leave-admin'] }),
      queryClient.invalidateQueries({ queryKey: ['leave-request'] }),
      queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
      queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      // 予定の画面の休暇の印（承認済みの休暇）も読み直す
      queryClient.invalidateQueries({ queryKey: ['schedule-events'] }),
    ])
  }

  // 取下げ・取消の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const withdrawKey = useSubmitKey()
  const cancelKey = useSubmitKey()
  const cancelGrantKey = useSubmitKey()
  const withdraw = useMutation({
    mutationFn: (r: LeaveRequest) =>
      withdrawKey.run((key) => api.post<{ message: string }>(`/api/leave/requests/${r.id}/withdraw`, { request_key: key }), r.id),
    onSuccess: async (res) => {
      setWithdrawing(null)
      await done(res.message)
    },
  })
  const cancel = useMutation({
    mutationFn: ({ r, reason }: { r: LeaveRequest; reason: string }) =>
      cancelKey.run((key) => api.post<{ message: string }>(`/api/leave/requests/${r.id}/cancel`, { reason, request_key: key }), r.id),
    onSuccess: async (res) => {
      setCancelling(null)
      await done(res.message)
    },
  })
  // 付与の取消（付与を管理する人だけ。その付与から休暇を取っていないときだけ、サーバーが受け付ける）
  const [cancellingGrant, setCancellingGrant] = useState<LeaveGrantRow | null>(null)
  const cancelGrant = useMutation({
    mutationFn: ({ g, reason }: { g: LeaveGrantRow; reason: string }) =>
      cancelGrantKey.run((key) => api.post<{ message: string }>(`/api/leave/grants/${g.id}/cancel`, { reason, request_key: key }), g.id),
    onSuccess: async (res) => {
      setCancellingGrant(null)
      await done(res.message)
    },
  })

  if (summary.isLoading) return <Loading />
  if (summary.error) {
    if (!isNoEmployee(summary.error)) return <ErrorBox error={summary.error} />
    return (
      <>
        <div className="page-header"><div><h1>休暇（わたしの休暇）</h1></div></div>
        <EmployeeLinkNotice what="休暇の申請と残りの日数" />
      </>
    )
  }
  const s = summary.data
  if (!s) return null
  const alerts = s.mandatory.filter((m) => m.level !== 'ok')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{s.is_self ? '休暇（わたしの休暇）' : `${s.employee.name} さんの休暇`}</h1>
          <p className="page-description">
            {s.is_self
              ? '休暇の残りの日数を確かめて、申請します。'
              : `${s.employee.department || '部署なし'}　社員番号 ${s.employee.employee_no}`}
          </p>
        </div>
        <div className="spacer" />
        {!s.is_self && <Link to="/leave/admin" className="btn">← 休暇の管理に戻る</Link>}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={withdraw.error} />

      {alerts.map((m) => (
        <Notice
          key={m.grant_id}
          tone={m.level === 'exceeded' ? 'danger' : m.level === 'caution' ? 'warn' : 'info'}
          title="年5日の年次有給休暇の取得"
        >
          <p className="mb-0">
            {m.message}（{formatDate(m.granted_on)} に付与された {daysText(m.grant_days_milli)} について）
          </p>
        </Notice>
      ))}

      <div className="card">
        <h2>残りの日数</h2>
        {s.balances.length === 0
          ? <p className="text-weak mb-0">残りの日数を管理する休暇はありません。</p>
          : s.balances.map((b) => <BalanceBox key={b.type_id} b={b} canManage={s.can_manage} onCancelGrant={setCancellingGrant} />)}
      </div>

      {s.can_request && <RequestForm summary={s} onDone={(m) => void done(m)} />}

      <div className="card">
        <h2>申請の履歴</h2>
        {s.requests.length === 0 ? (
          <EmptyState icon="🌴" title="休暇の申請はまだありません" />
        ) : (
          /* スマートフォンの幅では 1 件ずつのカードになる */
          <DataCards more>
            <table className="data cards">
              <thead>
                <tr><th>休む日</th><th>種類</th><th className="num">日数</th><th>状態</th><th>理由</th><th>申請日時</th><th></th></tr>
              </thead>
              <tbody>
                {s.requests.map((r) => (
                  <tr key={r.id}>
                    <td className="cell-main" data-label="休む日"><Link to={`/leave/requests/${r.id}`}>{r.period_text}</Link></td>
                    <td data-label="種類">{r.type_name}</td>
                    <td className="num" data-label="日数">{daysText(r.days_milli)}</td>
                    <td data-label="状態">
                      <Badge tone={leaveStatusTone(r.status)}>{r.status_label}</Badge>
                      {r.cancel_reason && <div className="text-sm text-weak">{r.cancel_reason}</div>}
                    </td>
                    <td className="text-sm cell-more" data-label="理由">{r.reason}</td>
                    <td className="nowrap text-sm cell-more" data-label="申請日時">{formatDateTime(r.created_at)}</td>
                    <td className="actions">
                      {s.is_self && r.status === 'pending' && (
                        <button type="button" className="btn btn-sm" onClick={() => setWithdrawing(r)}>取り下げる</button>
                      )}
                      {r.status === 'approved' && (s.is_self || s.can_manage) && (
                        <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setCancelling(r)}>取り消す</button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        )}
      </div>


      {withdrawing && (
        <ConfirmDialog
          title="この申請を取り下げますか？"
          message={<p>{withdrawing.period_text} の{withdrawing.type_name}（{daysText(withdrawing.days_milli)}）の申請を取り下げます。承認する人の一覧からも消えます。</p>}
          confirmLabel="取り下げる" variant="danger" busy={withdraw.isPending} error={withdraw.error}
          onCancel={() => setWithdrawing(null)} onConfirm={() => withdraw.mutate(withdrawing)}
        />
      )}
      {cancelling && (
        <ReasonDialog
          title="この休暇を取り消しますか？"
          message={<p>{cancelling.period_text} の{cancelling.type_name}（{daysText(cancelling.days_milli)}）を取り消します。使った日数は残りに戻ります。</p>}
          label="取り消す理由" placeholder="例）予定が変わって出勤することになった"
          confirmLabel="休暇を取り消す" busy={cancel.isPending} error={cancel.error}
          onCancel={() => setCancelling(null)} onConfirm={(reason) => cancel.mutate({ r: cancelling, reason })}
        />
      )}
      {cancellingGrant && (
        <ReasonDialog
          title="この付与を取り消しますか？"
          message={<p>{formatDate(cancellingGrant.granted_on)} に付与した {daysText(cancellingGrant.days_milli)} を取り消します。記録は「取消」として残ります（この付与から休暇を取っていないときだけ取り消せます）。</p>}
          label="取り消す理由" placeholder="例）付与の日数を間違えた"
          confirmLabel="付与を取り消す" busy={cancelGrant.isPending} error={cancelGrant.error}
          onCancel={() => setCancellingGrant(null)} onConfirm={(reason) => cancelGrant.mutate({ g: cancellingGrant, reason })}
        />
      )}
    </>
  )
}

function grantState(g: LeaveBalance['grants'][number]): string {
  if (g.cancelled) return '取消'
  if (g.expired) return '期限切れ'
  if (g.not_yet) return 'これから'
  return '使える'
}

function BalanceBox({ b, canManage, onCancelGrant }: { b: LeaveBalance; canManage: boolean; onCancelGrant: (g: LeaveGrantRow) => void }) {
  const active = b.grants.filter((g) => !g.cancelled)
  return (
    <div className="balance">
      <div className="balance-main">
        <span>{b.type_name}の残り</span>
        <span className="balance-value">{daysText(b.remaining_milli)}</span>
      </div>
      <div className="text-sm">承認待ち {daysText(b.pending_milli)}・これから申請できる日数 {daysText(b.available_milli)}</div>
      {b.next_expiry_on && (
        <div className="text-sm">
          {formatDate(b.next_expiry_on)} に {daysText(b.next_expiry_milli)} の使える期限が来ます（それまでに使わない分は消えます）。
        </div>
      )}
      {active.length === 0 && (
        <div className="text-sm text-weak">まだ付与されていません。年次有給休暇は、入社から6か月たつと管理者が付与します。</div>
      )}
      {b.grants.length > 0 && (
        <MoreDetails label="付与の内訳を見る">
          {canManage && <p className="text-sm text-weak">付与を間違えたときは、その付与から休暇を取っていなければ「取り消す」で取り消せます。</p>}
          <DataCards more>
            <table className="data cards">
              <thead>
                <tr>
                  <th>付与した日</th><th className="num">日数</th><th className="num">使った日数</th><th className="num">残り</th><th>使える期限</th><th>状態</th><th>根拠・メモ</th>
                  {canManage && <th></th>}
                </tr>
              </thead>
              <tbody>
                {b.grants.map((g) => (
                  <tr key={g.id}>
                    <td className="cell-main" data-label="付与した日">{formatDate(g.granted_on)}</td>
                    <td className="num cell-more" data-label="日数">{daysText(g.days_milli)}</td>
                    <td className="num cell-more" data-label="使った日数">{daysText(g.used_milli)}</td>
                    <td className="num" data-label="残り">{daysText(g.remaining_milli)}</td>
                    <td className="nowrap" data-label="使える期限">{formatDate(g.expires_on)}</td>
                    <td data-label="状態">{grantState(g)}</td>
                    <td className="text-sm cell-more" data-label="根拠・メモ">{g.basis}{g.cancel_reason && `（取消: ${g.cancel_reason}）`}</td>
                    {canManage && (
                      <td className="actions">
                        {!g.cancelled && g.used_milli === 0 && (
                          <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => onCancelGrant(g)}>取り消す</button>
                        )}
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </DataCards>
        </MoreDetails>
      )}
    </div>
  )
}

/** 入力に合わせて、休む日の数と残りをサーバーで確かめる（保存はしない）。 */
function usePreview(body: Record<string, unknown>, enabled: boolean): LeavePreview | null {
  const [result, setResult] = useState<LeavePreview | null>(null)
  const payload = JSON.stringify(body)
  useEffect(() => {
    if (!enabled) {
      setResult(null)
      return
    }
    let cancelled = false
    const t = window.setTimeout(() => {
      api.post<LeavePreview>('/api/leave/preview', JSON.parse(payload) as unknown)
        .then((r) => { if (!cancelled) setResult(r) })
        .catch(() => { if (!cancelled) setResult(null) })
    }, 300)
    return () => {
      cancelled = true
      window.clearTimeout(t)
    }
  }, [payload, enabled])
  return result
}

function RequestForm({ summary, onDone }: { summary: LeaveSummary; onDone: (message: string) => void }) {
  const types = summary.types
  const [typeId, setTypeId] = useState(types[0] ? String(types[0].id) : '')
  const [start, setStart] = useState(todayISO)
  const [end, setEnd] = useState(todayISO)
  const [unit, setUnit] = useState('full')
  const [reason, setReason] = useState('')
  // 申請の送信の識別子（api/submit.ts の決まり。通信が切れて押し直しても申請は 1 件だけ）
  const requestKey = useSubmitKey()
  const confirm = useConfirmPopup()

  const typ = types.find((t) => String(t.id) === typeId)
  const half = unit !== 'full'
  useEffect(() => {
    if (typ && !typ.allow_half && unit !== 'full') setUnit('full')
  }, [typ, unit])

  const body = { type_id: Number(typeId) || 0, start_date: start, end_date: half ? start : end, unit, reason }
  const preview = usePreview(body, Boolean(typeId && start && (half || end)))

  const submit = useMutation({
    mutationFn: () => requestKey.run((key) => api.post<{ message: string }>('/api/leave/requests', { ...body, request_key: key })),
    onSuccess: (res) => {
      setReason('')
      onDone(res.message)
    },
  })
  const unitOptions = typ && !typ.allow_half ? LEAVE_UNITS.filter((u) => u.value === 'full') : LEAVE_UNITS

  return (
    <div className="card">
      <h2>休暇を申請する</h2>
      <ApprovalRouteNotice target="leave_request" />
      <div className="form-grid">
        <SelectField
          label="休暇の種類" required value={typeId} onChange={setTypeId}
          options={types.map((t) => ({ value: String(t.id), label: t.paid ? t.name : `${t.name}（無給）` }))}
          error={fieldError(submit.error, 'type_id')}
        />
        <SelectField label="取り方" value={unit} onChange={setUnit} options={unitOptions} error={fieldError(submit.error, 'unit')} />
        <TextField
          label={half ? '休む日' : '休む日（はじめ）'} type="date" required value={start}
          onChange={(v) => { setStart(v); if (end < v) setEnd(v) }}
          error={fieldError(submit.error, 'start_date')}
        />
        {!half && (
          <TextField label="休む日（おわり）" type="date" required value={end} onChange={setEnd} error={fieldError(submit.error, 'end_date')} />
        )}
      </div>
      <TextAreaField
        label="理由（任意）" value={reason} onChange={setReason} rows={2}
        hint="年次有給休暇は、理由を書かなくても申請できます。" error={fieldError(submit.error, 'reason')}
      />
      {preview && <PreviewBox p={preview} />}
      <ErrorBox error={submit.error} />
      <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
        <span className="text-sm text-weak">
          {summary.approval_required ? '申請すると、承認する人に届きます。' : '承認を使わない設定のため、申請するとすぐに確定します。'}
        </span>
        <SaveButton
          type="button" variant="submit" busy={submit.isPending} busyLabel="申請しています…"
          disabled={!typeId || Boolean(preview?.problem)}
          onClick={async () => {
            const unitLabel = LEAVE_UNITS.find((u) => u.value === unit)?.label ?? ''
            const ok = await confirm({
              title: 'この内容で休暇を申請しますか？',
              message: (
                <p>
                  {typ?.name ?? '休暇'}（{unitLabel}）{jpDate(start)}{!half && end !== start && `〜${jpDate(end)}`}
                  {preview && `・計 ${daysText(preview.days_milli)}`} を申請します。
                  {summary.approval_required ? '承認する人に届きます。' : '承認を使わない設定のため、すぐに確定します。'}
                </p>
              ),
              confirmLabel: 'この内容で申請する', variant: 'submit',
            })
            if (ok) submit.mutate()
          }}
        >
          この内容で申請する
        </SaveButton>
      </div>
    </div>
  )
}

function PreviewBox({ p }: { p: LeavePreview }) {
  if (p.problem) {
    return <Notice tone="warn" title="このままでは申請できません"><p className="mb-0">{p.problem}</p></Notice>
  }
  return (
    <div className="preview-box">
      <div>休む日：{p.days.map((d) => jpDate(d)).join('、')}（計 <strong>{daysText(p.days_milli)}</strong>）</div>
      {p.skipped.length > 0 && (
        <div className="text-sm text-weak">{p.skipped.map((d) => jpDate(d)).join('、')} は会社の休日のため数えません。</div>
      )}
      {p.uses_balance && (
        <div>申請できる残り {daysText(p.available_milli)} → 申請した後 <strong>{daysText(p.after_milli)}</strong></div>
      )}
    </div>
  )
}
