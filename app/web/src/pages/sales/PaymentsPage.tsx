/** 入金の一覧と登録（請求書への割り当て＝消込）。 */
import { useEffect, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type { OutstandingInvoice, Payment } from '../../api/sales'
import { PAYMENT_METHODS, normalizeNumberInput, todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { useSession } from '../../app/SessionContext'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDate, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard } from '../../components/form'
import { ExportButtons } from '../../components/ExportButtons'
import {
  CustomerSelect, DepartmentFilter, DepartmentSelect, Pager, ReasonDialog, deptText, useFlash, useListParams,
  useNavigateAfterSave, withDepartment,
} from '../../components/sales'
import type { DepartmentValue } from '../../components/sales'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import { DEPARTMENT_SORT_WORDS } from '../../components/listSort'
import type { SortDefs } from '../../components/listSort'

/** 金額の入力を数値にする（表示の補助のため。登録時の確認はサーバーが行う）。 */
function yenValue(v: string): number {
  const n = parseInt(normalizeNumberInput(v).replace(/[,円￥¥\s]/g, ''), 10)
  return Number.isFinite(n) ? n : 0
}

/* ------------------------------------------------------------------ 一覧 */

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const PAYMENT_SORTS = {
  paid_on: { label: '入金日', kind: 'date' },
  customer: { label: 'お客様', kind: 'text' },
  amount: { label: '入金額', kind: 'number' },
  unallocated: { label: '未割り当て', kind: 'number' },
  department: { label: '担当部署', kind: 'text', words: DEPARTMENT_SORT_WORDS },
} satisfies SortDefs

export function PaymentsPage() {
  const session = useSession()
  const list = useListParams()
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  useFlash(saved)

  const customerId = Number(list.get('customer_id') || 0)
  const withCancelled = list.get('include_cancelled') === '1'
  const dept = list.get('department_id')
  const page = list.page
  const perPage = 50
  // 並び順も一覧の条件として URL に持ち、一覧と「保存・印刷」で同じ並び順にする
  const sorter = listSorter(list, PAYMENT_SORTS)
  const filters = {
    customer_id: customerId || undefined, include_cancelled: withCancelled ? '1' : undefined, department_id: dept,
    ...sorter.params,
  }

  const { data, isLoading, error } = useQuery({
    queryKey: ['payments', customerId, withCancelled, dept, sorter.params.sort, sorter.params.order, page],
    queryFn: () => api.get<ListResponse<Payment>>(`/api/payments${query({ ...filters, page, per_page: perPage })}`),
  })

  const [cancelling, setCancelling] = useState<Payment | null>(null)
  // 取消の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const cancelKey = useSubmitKey()
  const cancel = useMutation({
    mutationFn: ({ p, reason }: { p: Payment; reason: string }) =>
      cancelKey.run((key) => api.post(`/api/payments/${p.id}/cancel`, { reason, request_key: key }), p.id),
    onSuccess: async () => {
      setCancelling(null)
      saved.succeed('入金を取り消しました。請求書の入金済みの額も計算し直しました。')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['payments'] }),
        queryClient.invalidateQueries({ queryKey: ['invoices'] }),
        queryClient.invalidateQueries({ queryKey: ['invoice'] }),
        queryClient.invalidateQueries({ queryKey: ['outstanding'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
    },
  })

  const items = data?.items ?? []
  const canCreate = session.can('sales.payment:create')
  const canCancel = session.can('sales.payment:delete')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>入金</h1>
          <p className="page-description">入金を登録して、どの請求書への支払いかを割り当てます（消込）。</p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/payments/export${query(filters)}`} label="入金の一覧" />
        {canCreate && (
          <Link to={`/payments/new${customerId ? `?customer_id=${customerId}` : ''}`} className="btn btn-save">
            ＋ 入金を登録する
          </Link>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />
      <ErrorBox error={cancel.error} />

      <div className="card">
        <div className="toolbar">
          <DepartmentFilter perm="sales.payment:read" value={dept} onChange={(v) => list.set({ department_id: v })} />
          <div className="checkbox-row mb-0">
            <input
              type="checkbox" id="payments-cancelled" checked={withCancelled}
              onChange={(e) => list.set({ include_cancelled: e.target.checked ? '1' : '' })}
            />
            <label htmlFor="payments-cancelled" style={{ fontWeight: 400, marginBottom: 0 }}>取り消した入金も表示する</label>
          </div>
          {customerId > 0 && (
            <span className="filter-chip">
              お客様で絞り込み中
              <button type="button" className="btn btn-sm" onClick={() => list.set({ customer_id: '' })}>解除</button>
            </span>
          )}
        </div>

        <SortNote sorter={sorter} />

        {isLoading ? (
          <Loading />
        ) : items.length === 0 ? (
          customerId || dept ? (
            <EmptyState icon="🔍" title="条件に合う入金はありません" hint="条件を変えるか、消してください。" />
          ) : (
            <EmptyState
              icon="💴"
              title="入金はまだありません"
              hint="お客様から入金があったら登録します。請求書の画面の「入金を登録する」からも登録できます。"
              action={canCreate ? <Link to="/payments/new" className="btn btn-save">入金を登録する</Link> : undefined}
            />
          )
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="paid_on" /><SortTh sorter={sorter} k="customer" />
                  <SortTh sorter={sorter} k="amount" className="num" /><th>方法</th>
                  <th>割り当て先の請求書</th><SortTh sorter={sorter} k="unallocated" className="num" /><th>状態</th>
                  <th>領収書</th><SortTh sorter={sorter} k="department" /><th></th>
                </tr>
              </thead>
              <tbody>
                {items.map((p) => (
                  <tr key={p.id}>
                    <td className="nowrap">{formatDate(p.paid_on)}</td>
                    <td>{p.customer_name}</td>
                    <td className="num">{formatYen(p.amount)}</td>
                    <td>{p.method_label}</td>
                    <td>
                      {p.allocations.length === 0 && !(p.hidden_allocated > 0) ? '—' : (
                        <>
                          {p.allocations.map((a) => (
                            <div key={a.invoice_id}>
                              <GuardedLink to={`/invoices/${a.invoice_id}`} className="mono">{a.invoice_no}</GuardedLink>　{formatYen(a.amount)}
                            </div>
                          ))}
                          {p.hidden_allocated > 0 && (
                            <div className="text-sm text-weak">見る権限のない請求書へ {formatYen(p.hidden_allocated)}</div>
                          )}
                        </>
                      )}
                    </td>
                    <td className="num">{p.unallocated > 0 ? formatYen(p.unallocated) : '—'}</td>
                    <td>
                      {p.cancelled ? <Badge tone="red">取消</Badge> : <Badge tone="green">有効</Badge>}
                      {p.cancelled && p.cancel_reason && <div className="text-sm text-weak">{p.cancel_reason}</div>}
                    </td>
                    {/* 領収書は入金 1 件に 1 通。取り消していないものがあれば、それを開く */}
                    <td className="nowrap">
                      {(() => {
                        const live = (p.receipts ?? []).find((r) => r.status === 'issued')
                        if (live) {
                          return <Link to={`/receipts/${live.id}`} className="mono">{live.receipt_no}</Link>
                        }
                        if (p.cancelled) return <span className="text-weak">—</span>
                        return canCreate
                          ? <Link to={`/payments/${p.id}/receipts/new`} className="btn btn-sm">領収書を出す</Link>
                          : <span className="text-weak">—</span>
                      })()}
                    </td>
                    <td className="text-sm nowrap">{deptText(p.department_name)}</td>
                    <td className="actions">
                      {canCancel && !p.cancelled && (
                        <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setCancelling(p)}>
                          取り消す
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={page} perPage={perPage} total={data?.total ?? 0} onPage={(p) => list.set({ page: p })} />
      </div>


      {cancelling && (
        <ReasonDialog
          title="この入金を取り消しますか？"
          message={
            <p>
              {formatDate(cancelling.paid_on)} の入金 {formatYen(cancelling.amount)}（{cancelling.customer_name}）を取り消します。
              記録は残り、割り当てていた請求書は入金前の状態に戻ります。
            </p>
          }
          label="取り消す理由"
          placeholder="例）金額を入力し間違えた"
          confirmLabel="入金を取り消す"
          busy={cancel.isPending}
          error={cancel.error}
          onCancel={() => setCancelling(null)}
          onConfirm={(reason) => cancel.mutate({ p: cancelling, reason })}
        />
      )}
    </>
  )
}

/* ------------------------------------------------------------------ 登録 */

export function PaymentNewPage() {
  const [params] = useSearchParams()
  return <PaymentNewForm key={`${params.get('customer_id') ?? ''}-${params.get('invoice_id') ?? ''}`} />
}

function PaymentNewForm() {
  const [params] = useSearchParams()
  const queryClient = useQueryClient()
  const after = useNavigateAfterSave()
  // 登録の送信の識別子（api/submit.ts の決まり。通信が切れて押し直しても入金は 1 件だけ）
  const createKey = useSubmitKey()
  const presetInvoice = Number(params.get('invoice_id') || 0)

  const [customerId, setCustomerId] = useState(Number(params.get('customer_id') || 0))
  const [paidOn, setPaidOn] = useState(todayISO)
  const [amount, setAmount] = useState('')
  const [method, setMethod] = useState('transfer')
  const [note, setNote] = useState('')
  const [alloc, setAlloc] = useState<Record<number, string>>({})
  const [presetDone, setPresetDone] = useState(false)
  // 担当部署（undefined は、割り当てる請求書の担当部署に合わせてサーバーが決める）
  const [departmentId, setDepartmentId] = useState<DepartmentValue>(undefined)

  const outstanding = useQuery({
    queryKey: ['outstanding', customerId],
    queryFn: () => api.get<{ items: OutstandingInvoice[] }>(`/api/payments/outstanding?customer_id=${customerId}`),
    enabled: customerId > 0,
  })
  const items = outstanding.data?.items ?? []

  // 請求書の画面から来たときは、その請求書の残高をはじめから入れておく
  useEffect(() => {
    if (presetDone || !presetInvoice || !outstanding.data) return
    const inv = items.find((i) => i.id === presetInvoice)
    if (inv) {
      setAmount(String(inv.outstanding))
      setAlloc({ [inv.id]: String(inv.outstanding) })
    }
    setPresetDone(true)
  }, [items, outstanding.data, presetInvoice, presetDone])

  const amountValue = yenValue(amount)
  const allocSum = Object.values(alloc).reduce((sum, v) => sum + yenValue(v), 0)
  const unallocated = amountValue - allocSum

  const autoFill = () => {
    let left = amountValue
    const next: Record<number, string> = {}
    for (const i of items) {
      if (left <= 0) break
      const a = Math.min(left, i.outstanding)
      next[i.id] = String(a)
      left -= a
    }
    setAlloc(next)
  }

  const dirty = customerId > 0 && amount.trim() !== ''
  const blocker = useUnsavedGuard(dirty && !after.leaving)

  const create = useMutation({
    mutationFn: () => createKey.run((key) => api.post<{ id: number }>('/api/payments', withDepartment({
      request_key: key, customer_id: customerId, paid_on: paidOn,
      amount: normalizeNumberInput(amount), method, note,
      allocations: Object.entries(alloc)
        .filter(([, v]) => yenValue(v) > 0)
        .map(([k, v]) => ({ invoice_id: Number(k), amount: normalizeNumberInput(v) })),
      auto_allocate: false,
    }, departmentId))),
    onSuccess: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['payments'] }),
        queryClient.invalidateQueries({ queryKey: ['invoices'] }),
        queryClient.invalidateQueries({ queryKey: ['invoice'] }),
        queryClient.invalidateQueries({ queryKey: ['outstanding'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
      after.go(presetInvoice ? `/invoices/${presetInvoice}` : '/payments', { saved: '入金を登録しました。' })
    },
  })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>入金を登録する</h1>
          <p className="page-description">
            入金額を入れて、どの請求書への支払いかを割り当てます。1 回の入金を複数の請求書に分けることも、一部だけの入金もできます。
          </p>
        </div>
      </div>

      <ErrorBox error={create.error} />

      <div className="card">
        <h2>入金の内容</h2>
        <div className="form-grid">
          <CustomerSelect
            value={customerId} required
            onChange={(v) => { setCustomerId(v); setAlloc({}) }}
            error={fieldError(create.error, 'customer_id')}
          />
          <TextField
            label="入金日" type="date" required value={paidOn} onChange={setPaidOn}
            error={fieldError(create.error, 'paid_on')}
          />
          <TextField
            label="入金額（円）" required value={amount} onChange={setAmount} placeholder="例）22000"
            error={fieldError(create.error, 'amount')}
          />
          <SelectField
            label="入金方法" value={method} onChange={setMethod} options={PAYMENT_METHODS}
            error={fieldError(create.error, 'method')}
          />
          <DepartmentSelect
            perm="sales.payment:create" value={departmentId} onChange={setDepartmentId}
            autoLabel="割り当てる請求書の担当部署に合わせる（自動）"
            hint="割り当てる請求書が無いときや、担当部署がそろっていないときは、あなたの部署になります。"
            error={fieldError(create.error, 'department_id')}
          />
        </div>
        <TextAreaField label="メモ（任意）" value={note} onChange={setNote} rows={2} hint="振込名義などを残しておくと、あとで確かめやすくなります。" />
      </div>

      {customerId > 0 && (
        <div className="card">
          <h2>どの請求書への入金ですか？</h2>
          {outstanding.isLoading ? (
            <Loading />
          ) : items.length === 0 ? (
            <Notice tone="info" title="入金待ちの請求書はありません">
              <p className="mb-0">
                このお客様には、発行済みで残高のある請求書がありません。このまま登録すると、どの請求書にも割り当てない入金として記録されます（売上の集計には含まれません）。
              </p>
            </Notice>
          ) : (
            <>
              {fieldError(create.error, 'allocations') && (
                <div className="field-error" role="alert">{fieldError(create.error, 'allocations')}</div>
              )}
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th>請求番号</th><th>請求日</th><th>入金予定日</th>
                      <th className="num">請求額</th><th className="num">残高</th><th style={{ width: 170 }}>今回割り当てる額</th>
                    </tr>
                  </thead>
                  <tbody>
                    {items.map((i) => (
                      <tr key={i.id}>
                        <td className="mono nowrap"><GuardedLink to={`/invoices/${i.id}`}>{i.invoice_no}</GuardedLink></td>
                        <td className="nowrap">{formatDate(i.invoiced_on)}</td>
                        <td className="nowrap">{i.payment_due_on ? formatDate(i.payment_due_on) : '—'}</td>
                        <td className="num">{formatYen(i.total)}</td>
                        <td className="num">{formatYen(i.outstanding)}</td>
                        <td>
                          <input
                            type="text" inputMode="numeric" aria-label={`${i.invoice_no} に割り当てる額`}
                            value={alloc[i.id] ?? ''} placeholder="0"
                            onChange={(e) => setAlloc({ ...alloc, [i.id]: e.target.value })}
                          />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <div className="btn-row" style={{ marginTop: 8 }}>
                <button type="button" className="btn btn-sm" onClick={autoFill} disabled={amountValue <= 0}>
                  入金予定日の早い順に割り当てる
                </button>
                <button type="button" className="btn btn-sm" onClick={() => setAlloc({})}>割り当てを消す</button>
              </div>
              <table className="kv" style={{ marginTop: 12, maxWidth: 420 }}>
                <tbody>
                  <tr><th>入金額</th><td>{formatYen(amountValue)}</td></tr>
                  <tr><th>割り当ての合計</th><td>{formatYen(allocSum)}</td></tr>
                  <tr>
                    <th>割り当てていない額</th>
                    <td>
                      {unallocated < 0
                        ? <strong style={{ color: 'var(--danger)' }}>入金額を {formatYen(-unallocated)} 超えています</strong>
                        : formatYen(unallocated)}
                    </td>
                  </tr>
                </tbody>
              </table>
              <p className="text-sm text-weak mb-0">
                割り当てていない額は「未割り当て」として記録され、売上（入金日ベース）には数えません。
              </p>
            </>
          )}
        </div>
      )}

      <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
        <Link to="/payments" className="btn">やめる</Link>
        <SaveButton
          type="button" busy={create.isPending} disabled={customerId === 0 || amountValue <= 0 || unallocated < 0}
          onClick={() => create.mutate()} busyLabel="登録しています…"
        >
          この入金を登録する
        </SaveButton>
      </div>

      <UnsavedDialog blocker={blocker} />
    </>
  )
}
