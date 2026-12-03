/** 請求書の一覧・作成（合算請求）・詳細。 */
import { useMemo, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type { DocAction, Invoice, InvoiceCandidatesResponse } from '../../api/sales'
import { normalizeNumberInput, todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { useSession } from '../../app/SessionContext'
import {
  Badge, ConfirmDialog, EmptyState, ErrorBox, Loading, Notice, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard } from '../../components/form'
import { AttachmentPanel } from '../../components/AttachmentPanel'
import { ApprovalRouteNotice } from '../../components/ApprovalRouteNotice'
import { ExportButtons } from '../../components/ExportButtons'
import {
  ActionBar, ApprovalNotice, CustomerSelect, DepartmentFilter, DepartmentSelect, DocStatusBadge, FlowStepper,
  FreezeLegacyDialog, IssuedDocument, LinesTable, Pager, ReasonDialog, SearchBox, TotalsBox, deptText, downloadFile,
  openDocument, useCalc, useFlash, useListParams, useNavigateAfterSave, withDepartment,
} from '../../components/sales'
import type { DepartmentValue, LineInput } from '../../components/sales'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import { DEPARTMENT_SORT_WORDS } from '../../components/listSort'
import type { SortDefs } from '../../components/listSort'

const INVOICE_STATUSES = [
  { value: '', label: 'すべての状態' },
  { value: 'draft', label: '作成中' },
  { value: 'pending', label: '発行の承認待ち' },
  { value: 'issued', label: '発行済み' },
  { value: 'cancelled', label: '取消' },
]

const PAYMENT_STATES = [
  { value: '', label: '入金の状況（すべて）' },
  { value: 'unpaid', label: '未入金' },
  { value: 'partial', label: '一部入金' },
  { value: 'paid', label: '入金済み' },
]

function paymentTone(state: string): 'gray' | 'blue' | 'green' | 'orange' | 'red' {
  switch (state) {
    case '入金済み': return 'green'
    case '一部入金': return 'orange'
    case '未入金': return 'blue'
    default: return 'gray'
  }
}

/* ------------------------------------------------------------------ 一覧 */

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const INVOICE_SORTS = {
  invoice_no: { label: '請求番号', kind: 'code' },
  invoiced_on: { label: '請求日', kind: 'date' },
  customer: { label: 'お客様', kind: 'text' },
  total: { label: '合計（税込）', kind: 'number' },
  paid: { label: '入金済み', kind: 'number' },
  outstanding: { label: '残高', kind: 'number' },
  payment_due_on: { label: '入金予定日', kind: 'date' },
  department: { label: '担当部署', kind: 'text', words: DEPARTMENT_SORT_WORDS },
} satisfies SortDefs

export function InvoicesPage() {
  const session = useSession()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)

  const q = list.get('q')
  const status = list.get('status')
  const payment = list.get('payment')
  const overdue = list.get('overdue') === '1'
  const customerId = Number(list.get('customer_id') || 0)
  const dept = list.get('department_id')
  const page = list.page
  const perPage = 50
  // 並び順も一覧の条件として URL に持ち、一覧と「保存・印刷」で同じ並び順にする
  const sorter = listSorter(list, INVOICE_SORTS)
  const filters = {
    q, status, payment, overdue: overdue ? '1' : undefined, customer_id: customerId || undefined, department_id: dept,
    ...sorter.params,
  }

  const { data, isLoading, error } = useQuery({
    queryKey: ['invoices', q, status, payment, overdue, customerId, dept, sorter.params.sort, sorter.params.order, page],
    queryFn: () => api.get<ListResponse<Invoice>>(`/api/invoices${query({ ...filters, page, per_page: perPage })}`),
  })
  const items = data?.items ?? []
  const filtered = Boolean(q || status || payment || overdue || customerId || dept)
  const canCreate = session.can('sales.invoice:create')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>請求書</h1>
          <p className="page-description">納品した分をまとめて請求書にし、入金の状況まで確認できます。</p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/invoices/export${query(filters)}`} label="請求書の一覧" />
        {canCreate && <Link to="/invoices/new" className="btn btn-save">＋ 請求書を作る</Link>}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />

      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="請求番号・お客様で探す" />
          <select aria-label="状態で絞り込む" value={status} onChange={(e) => list.set({ status: e.target.value })}>
            {INVOICE_STATUSES.map((s) => <option key={s.value} value={s.value}>{s.label}</option>)}
          </select>
          <select aria-label="入金の状況で絞り込む" value={payment} onChange={(e) => list.set({ payment: e.target.value })}>
            {PAYMENT_STATES.map((s) => <option key={s.value} value={s.value}>{s.label}</option>)}
          </select>
          <DepartmentFilter perm="sales.invoice:read" value={dept} onChange={(v) => list.set({ department_id: v })} />
          <div className="checkbox-row mb-0">
            <input
              type="checkbox" id="invoices-overdue" checked={overdue}
              onChange={(e) => list.set({ overdue: e.target.checked ? '1' : '' })}
            />
            <label htmlFor="invoices-overdue" style={{ fontWeight: 400, marginBottom: 0 }}>入金予定日を過ぎたものだけ</label>
          </div>
        </div>

        <SortNote sorter={sorter} />

        {isLoading ? (
          <Loading />
        ) : items.length === 0 ? (
          filtered ? (
            <EmptyState icon="🔍" title="条件に合う請求書はありません" hint="条件を変えるか、消してください。" />
          ) : (
            <EmptyState
              icon="🧾"
              title="請求書はまだありません"
              hint="納品を登録すると、まだ請求していない納品をまとめて請求書にできます。"
              action={canCreate ? <Link to="/invoices/new" className="btn btn-save">請求書を作る</Link> : undefined}
            />
          )
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="invoice_no" /><SortTh sorter={sorter} k="invoiced_on" /><SortTh sorter={sorter} k="customer" />
                  <SortTh sorter={sorter} k="total" className="num" /><SortTh sorter={sorter} k="paid" className="num" />
                  <SortTh sorter={sorter} k="outstanding" className="num" />
                  <SortTh sorter={sorter} k="payment_due_on" /><th>状態</th><th>入金</th><SortTh sorter={sorter} k="department" />
                </tr>
              </thead>
              <tbody>
                {items.map((i) => (
                  <tr key={i.id}>
                    <td className="mono nowrap"><Link to={`/invoices/${i.id}`}>{i.invoice_no}</Link></td>
                    <td className="nowrap">{formatDate(i.invoiced_on)}</td>
                    <td>{i.customer_name}</td>
                    <td className="num">{formatYen(i.total)}</td>
                    <td className="num">{formatYen(i.paid_amount)}</td>
                    <td className="num">{i.status === 'issued' ? formatYen(i.outstanding) : '—'}</td>
                    <td className="nowrap">
                      {i.payment_due_on ? formatDate(i.payment_due_on) : '—'}
                      {i.overdue && <> <Badge tone="red">期限切れ</Badge></>}
                    </td>
                    <td><DocStatusBadge status={i.status} label={i.status_label} /></td>
                    <td>{i.status === 'issued' ? <Badge tone={paymentTone(i.payment_state)}>{i.payment_state}</Badge> : '—'}</td>
                    <td className="text-sm nowrap">{deptText(i.department_name)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={page} perPage={perPage} total={data?.total ?? 0} onPage={(p) => list.set({ page: p })} />
      </div>

    </>
  )
}

/* ------------------------------------------------------------ 作成（合算請求） */

export function InvoiceNewPage() {
  const [params] = useSearchParams()
  return <InvoiceNewForm key={params.get('customer_id') ?? 'none'} />
}

function InvoiceNewForm() {
  const [params] = useSearchParams()
  const queryClient = useQueryClient()
  const after = useNavigateAfterSave()
  // 作成の送信の識別子（api/submit.ts の決まり。通信が切れて押し直しても請求書は 1 通だけ）
  const createKey = useSubmitKey()

  // 訂正版（修正インボイス）として作るとき（取り消した請求書の画面から来たとき）
  const correctsId = Number(params.get('corrects') || 0)
  const [correctionReason, setCorrectionReason] = useState('')

  const [customerId, setCustomerId] = useState(Number(params.get('customer_id') || 0))
  const [periodFrom, setPeriodFrom] = useState('')
  const [periodTo, setPeriodTo] = useState('')
  const [invoicedOn, setInvoicedOn] = useState(todayISO)
  const [dueOn, setDueOn] = useState<string | null>(null)
  const [discount, setDiscount] = useState('')
  const [note, setNote] = useState('')
  // 担当部署（undefined は、選んだ納品の担当部署に合わせてサーバーが決める）
  const [departmentId, setDepartmentId] = useState<DepartmentValue>(undefined)
  // 外した明細を覚える（はじめはすべて請求する）
  const [excluded, setExcluded] = useState<Set<number>>(new Set())

  const candidates = useQuery({
    queryKey: ['invoice-candidates', customerId, periodFrom, periodTo, invoicedOn],
    queryFn: () => api.get<InvoiceCandidatesResponse>(
      `/api/invoice-candidates${query({ customer_id: customerId, from: periodFrom, to: periodTo, invoiced_on: invoicedOn })}`,
    ),
    enabled: customerId > 0,
  })

  const groups = candidates.data?.items ?? []
  const allLines = groups.flatMap((g) => g.lines)
  const selectedLines = allLines.filter((l) => !excluded.has(l.delivery_line_id))
  const suggestedDue = candidates.data?.suggested.payment_due_on ?? ''
  const due = dueOn ?? suggestedDue

  // 合計の目安（計算はサーバーで行う）
  const calcLines: LineInput[] = useMemo(() => selectedLines.map((l) => ({
    key: String(l.delivery_line_id), id: 0, item_name: l.item_name, spec: '', quantity: l.quantity_text,
    unit: l.unit, unit_price: String(l.unit_price), tax_rate: l.tax_rate, note: '',
  })), [selectedLines.map((l) => l.delivery_line_id).join(',')]) // eslint-disable-line react-hooks/exhaustive-deps
  const calc = useCalc(calcLines, discount)

  const dirty = customerId > 0 && selectedLines.length > 0
  const blocker = useUnsavedGuard(dirty && !after.leaving)

  const create = useMutation({
    mutationFn: () => createKey.run((key) => api.post<{ id: number }>('/api/invoices', withDepartment({
      request_key: key, customer_id: customerId, invoiced_on: invoicedOn,
      period_from: periodFrom, period_to: periodTo, payment_due_on: due,
      delivery_line_ids: selectedLines.map((l) => l.delivery_line_id),
      discount: normalizeNumberInput(discount), note,
      corrects_invoice_id: correctsId || undefined,
      correction_reason: correctsId ? correctionReason : undefined,
    }, departmentId))),
    onSuccess: async (res) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['invoices'] }),
        queryClient.invalidateQueries({ queryKey: ['invoice-candidates'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
      after.go(`/invoices/${res.id}`, { saved: '請求書を作成しました（まだ発行していません）。内容を確かめて発行してください。' })
    },
  })

  const toggle = (ids: number[], include: boolean) => {
    const next = new Set(excluded)
    for (const id of ids) {
      if (include) next.delete(id)
      else next.add(id)
    }
    setExcluded(next)
  }

  const totals = calc?.totals

  return (
    <>
      <div className="page-header">
        <div>
          <h1>請求書を作る</h1>
          <p className="page-description">
            お客様を選ぶと、まだ請求していない納品が並びます。複数の納品をまとめて 1 枚の請求書にできます（合算請求）。
          </p>
        </div>
      </div>

      <ErrorBox error={create.error} />

      {correctsId > 0 && (
        <div className="card">
          <h2>訂正版（修正インボイス）として作る</h2>
          <p className="text-sm">
            取り消した請求書（<Link to={`/invoices/${correctsId}`}>ID {correctsId}</Link>）の訂正版として作ります。
            作った請求書には「訂正前の請求番号」を記載し、どちらの請求書からも関連をたどれるようにします。
          </p>
          <TextField
            label="訂正する理由" required value={correctionReason} onChange={setCorrectionReason}
            placeholder="例）数量の誤りのため、納品を直して作り直し"
            error={fieldError(create.error, 'correction_reason') || fieldError(create.error, 'corrects_invoice_id')}
          />
        </div>
      )}

      <div className="card">
        <h2>1. お客様と期間</h2>
        <div className="form-grid">
          <CustomerSelect
            value={customerId} required
            onChange={(v) => { setCustomerId(v); setExcluded(new Set()); setDueOn(null) }}
            error={fieldError(create.error, 'customer_id')}
          />
          <TextField
            label="対象期間（はじめ）" type="date" value={periodFrom} onChange={setPeriodFrom}
            hint="空欄なら、すべての未請求の納品が対象です。"
          />
          <TextField label="対象期間（おわり）" type="date" value={periodTo} onChange={setPeriodTo} />
        </div>
      </div>

      {customerId > 0 && (
        <div className="card">
          <h2>2. 請求する納品を選ぶ</h2>
          {candidates.isLoading ? (
            <Loading />
          ) : candidates.error ? (
            <ErrorBox error={candidates.error} />
          ) : groups.length === 0 ? (
            <EmptyState
              icon="✅"
              title="このお客様には、まだ請求していない納品がありません"
              hint="納品は受注の画面の「納品を登録する」から登録します。すでに請求書に入れた納品は、ここには出ません。"
            />
          ) : (
            <>
              {fieldError(create.error, 'delivery_line_ids') && (
                <div className="field-error" role="alert">{fieldError(create.error, 'delivery_line_ids')}</div>
              )}
              {groups.map((g) => {
                const ids = g.lines.map((l) => l.delivery_line_id)
                const allOn = ids.every((id) => !excluded.has(id))
                return (
                  <div className="candidate" key={g.delivery_id}>
                    <div className="checkbox-row mb-0">
                      <input
                        type="checkbox" id={`delivery-${g.delivery_id}`} checked={allOn}
                        onChange={(e) => toggle(ids, e.target.checked)}
                      />
                      <label htmlFor={`delivery-${g.delivery_id}`} style={{ marginBottom: 0 }}>
                        納品 <span className="mono">{g.delivery_no}</span>（{formatDate(g.delivered_on)}）
                        {g.order_no && `　受注 ${g.order_no}`}{g.subject && `　${g.subject}`}　税抜 {formatYen(g.subtotal)}
                        <span className="text-sm text-weak nowrap">　担当部署：{deptText(g.department_name)}</span>
                      </label>
                    </div>
                    <table className="data candidate-lines">
                      <tbody>
                        {g.lines.map((l) => (
                          <tr key={l.delivery_line_id}>
                            <td style={{ width: 44 }}>
                              <input
                                type="checkbox" aria-label={`${l.item_name} を請求する`}
                                checked={!excluded.has(l.delivery_line_id)}
                                onChange={(e) => toggle([l.delivery_line_id], e.target.checked)}
                              />
                            </td>
                            <td>{l.item_name}</td>
                            <td className="num nowrap">{l.quantity_text} {l.unit}</td>
                            <td className="num nowrap">{formatYen(l.unit_price)}</td>
                            <td className="num nowrap">{formatYen(l.amount)}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )
              })}
            </>
          )}
        </div>
      )}

      {customerId > 0 && groups.length > 0 && (
        <div className="card">
          <h2>3. 請求日と入金予定日</h2>
          <div className="form-grid">
            <TextField
              label="請求日" type="date" required value={invoicedOn}
              onChange={(v) => { setInvoicedOn(v); setDueOn(null) }}
              error={fieldError(create.error, 'invoiced_on')}
            />
            <TextField
              label="入金予定日" type="date" value={due} onChange={(v) => setDueOn(v)}
              hint={candidates.data ? `お客様の条件（${candidates.data.customer.terms_label}）から自動で入れています。` : undefined}
              error={fieldError(create.error, 'payment_due_on')}
            />
            <TextField
              label="値引き（税抜・円）" value={discount} onChange={setDiscount} placeholder="0"
              error={fieldError(create.error, 'discount')}
            />
            <DepartmentSelect
              perm="sales.invoice:create" value={departmentId} onChange={setDepartmentId}
              autoLabel="選んだ納品の担当部署に合わせる（自動）"
              hint="納品の担当部署がそろっていないときは、あなたの部署になります。"
              error={fieldError(create.error, 'department_id')}
            />
          </div>
          <TextAreaField label="請求書の備考（任意）" value={note} onChange={setNote} rows={2} />
          <div className="doc-summary">
            <p className="text-sm text-weak" style={{ flex: 1 }}>
              選んだ明細：{selectedLines.length} 行。消費税は税率ごとにまとめて計算します。
              作成した時点では「作成中」です。内容を確かめてから発行します。
            </p>
            {totals && (
              <TotalsBox
                subtotal={totals.subtotal} discount={totals.discount} taxRows={totals.tax_rows}
                taxTotal={totals.tax_total} total={totals.total}
              />
            )}
          </div>
          <div className="btn-row" style={{ justifyContent: 'flex-end', marginTop: 16 }}>
            <Link to="/invoices" className="btn">やめる</Link>
            <SaveButton
              type="button" busy={create.isPending} disabled={selectedLines.length === 0}
              onClick={() => create.mutate()} busyLabel="作成しています…"
            >
              この内容で請求書を作る
            </SaveButton>
          </div>
        </div>
      )}

      <UnsavedDialog blocker={blocker} />
    </>
  )
}

/* ------------------------------------------------------------------ 詳細 */

type InvoiceDialog = '' | 'issue' | 'submit_issue' | 'cancel' | 'submit_cancel' | 'reissue' | 'correct'

export function InvoiceDetailPage() {
  const { id } = useParams<{ id: string }>()
  const invoiceId = Number(id)
  const session = useSession()
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  useFlash(saved)
  const after = useNavigateAfterSave()
  const [dialog, setDialog] = useState<InvoiceDialog>('')
  // この仕組みの前に発行した請求書を、いまの情報で固定する確認（管理者だけ）
  const [freezeOpen, setFreezeOpen] = useState(false)

  const { data: inv, isLoading, error } = useQuery({
    queryKey: ['invoice', invoiceId],
    queryFn: () => api.get<Invoice>(`/api/invoices/${invoiceId}`),
  })

  // 訂正版（修正インボイス）: 発行済みならこの操作で取り消し、同じ納品で新しい番号の請求書を作成中で作る
  const correctKey = useSubmitKey()
  const correct = useMutation({
    mutationFn: (reason: string) => correctKey.run((request_key) => api.post<{ id: number }>(
      `/api/invoices/${invoiceId}/correct`, { reason, version: inv?.version ?? 0, request_key })),
    onSuccess: async (res) => {
      setDialog('')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['invoice', invoiceId] }),
        queryClient.invalidateQueries({ queryKey: ['invoices'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
      after.go(`/invoices/${res.id}`, {
        saved: '訂正版を作成中で作りました。内容を確かめてから発行してください（訂正前の請求書は取り消し、関連を記録しました）。',
      })
    },
  })

  // 発行・申請・再発行・取消の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る。
  // 操作の種類が変われば別の識別子）
  const actKey = useSubmitKey()
  const act = useMutation({
    mutationFn: (v: { kind: Exclude<InvoiceDialog, ''>; text?: string }) => {
      const version = inv?.version ?? 0
      return actKey.run((request_key) => {
        switch (v.kind) {
          case 'issue':
            return api.post(`/api/invoices/${invoiceId}/issue`, { version, request_key })
          case 'submit_issue':
            return api.post(`/api/invoices/${invoiceId}/submit-issue`, { comment: v.text ?? '', request_key })
          case 'submit_cancel':
            return api.post(`/api/invoices/${invoiceId}/submit-cancel`, { reason: v.text ?? '', version, request_key })
          case 'reissue':
            return api.post(`/api/invoices/${invoiceId}/reissue`, { reason: v.text ?? '', version, request_key })
          default:
            // 作成中の請求書は「取りやめ」、発行済みは「取消」
            return inv?.status === 'draft'
              ? api.post(`/api/invoices/${invoiceId}/discard`, { reason: v.text ?? '', version, request_key })
              : api.post(`/api/invoices/${invoiceId}/cancel`, { reason: v.text ?? '', version, request_key })
        }
      }, v.kind)
    },
    onSuccess: async (_d, v) => {
      setDialog('')
      const messages: Record<string, string> = {
        issue: '請求書を発行しました。PDF を印刷またはお客様へ送ってください。',
        submit_issue: '発行の承認を申請しました。承認が終わると自動で発行されます。',
        submit_cancel: '取消の承認を申請しました。',
        reissue: '再発行を記録しました。PDF には「再発行」と印字されます。',
        cancel: inv?.status === 'draft' ? '請求書を取りやめました。含めていた納品は「未請求」に戻りました。' : '請求書を取り消しました。含めていた納品は「未請求」に戻りました。',
      }
      saved.succeed(messages[v.kind] ?? '更新しました。')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['invoice', invoiceId] }),
        queryClient.invalidateQueries({ queryKey: ['invoices'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
        queryClient.invalidateQueries({ queryKey: ['invoice-candidates'] }),
      ])
      await session.refresh()
    },
    onError: (_e, v) => {
      if (v.kind === 'issue') setDialog('')
    },
  })

  const onAction = (a: DocAction) => {
    switch (a.key) {
      case 'pdf':
        openDocument(`/api/invoices/${invoiceId}/pdf`)
        break
      case 'excel':
        downloadFile(`/api/invoices/${invoiceId}/xlsx`)
        break
      case 'issue':
      case 'submit_issue':
      case 'cancel':
      case 'submit_cancel':
      case 'reissue':
      case 'correct':
        setDialog(a.key)
        break
    }
  }

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!inv) return null

  const payments = inv.payments ?? []
  const log = inv.issue_log ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            請求書 <span className="mono">{inv.invoice_no}</span>{' '}
            <DocStatusBadge status={inv.status} label={inv.status_label} />{' '}
            {inv.status === 'issued' && <Badge tone={paymentTone(inv.payment_state)}>{inv.payment_state}</Badge>}
          </h1>
          <p className="page-description">{inv.customer_name}</p>
        </div>
        <div className="spacer" />
        <div className="doc-amount">{formatYen(inv.total)}<span className="text-sm text-weak">（税込）</span></div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <FlowStepper stages={inv.flow} />
      <ApprovalNotice approval={inv.issue_approval} what="請求書の発行" />
      {inv.status === 'issued' && <ApprovalNotice approval={inv.cancel_approval} what="請求書の取消" />}
      {inv.status === 'cancelled' && (
        <Notice tone="warn" title="この請求書は取り消されています">
          <p className="mb-0">
            {formatDateTime(inv.cancelled_at)}　理由：{inv.cancel_reason || '（記録なし）'}。
            含めていた納品は「未請求」に戻っています。
          </p>
        </Notice>
      )}
      {inv.overdue && (
        <Notice tone="danger" title="入金予定日を過ぎています">
          <p className="mb-0">入金予定日 {formatDate(inv.payment_due_on)} を過ぎましたが、残高 {formatYen(inv.outstanding)} の入金がありません。</p>
        </Notice>
      )}

      {/* 発行・取消に承認が要る設定で、承認する人が未設定なら、申請の前に知らせる */}
      {inv.actions?.some((a) => a.key === 'submit_issue') && <ApprovalRouteNotice target="invoice_issue" />}
      {inv.actions?.some((a) => a.key === 'submit_cancel') && <ApprovalRouteNotice target="invoice_cancel" />}
      <div className="card">
        <h2>次にできること</h2>
        <ActionBar actions={inv.actions} onAction={onAction} busy={act.isPending} />
        {(inv.status === 'draft' || inv.status === 'pending') && (
          <p className="text-sm text-weak mb-0">発行する前の PDF・Excel には「{inv.status === 'draft' ? '下書き' : '承認待ち'}」の印が入ります。</p>
        )}
        <ErrorBox error={act.error} />
      </div>

      <div className="two-col">
        <div className="card">
          <h2>請求の内容</h2>
          <table className="kv">
            <tbody>
              <tr><th>お客様</th><td><GuardedLink to={`/customers/${inv.customer_id}`}>{inv.customer_name}</GuardedLink></td></tr>
              <tr><th>請求日</th><td>{formatDate(inv.invoiced_on)}</td></tr>
              {inv.period_from && inv.period_to && (
                <tr><th>対象期間</th><td>{formatDate(inv.period_from)} 〜 {formatDate(inv.period_to)}</td></tr>
              )}
              <tr>
                <th>入金予定日</th>
                <td>{inv.payment_due_on ? formatDate(inv.payment_due_on) : '—'}{inv.overdue && <> <Badge tone="red">期限切れ</Badge></>}</td>
              </tr>
              <tr><th>納品</th><td className="mono">{(inv.delivery_nos ?? []).join('、') || '—'}</td></tr>
              <tr><th>受注</th><td className="mono">{(inv.order_nos ?? []).join('、') || '—'}</td></tr>
              {inv.corrects && (
                <tr>
                  <th>訂正前の請求書</th>
                  <td>
                    <Link to={`/invoices/${inv.corrects.id}`} className="mono">{inv.corrects.invoice_no}</Link>
                    <span className="text-sm text-weak">　この請求書は、その請求書を訂正したものです（修正インボイス）</span>
                  </td>
                </tr>
              )}
              {(inv.corrected_by ?? []).length > 0 && (
                <tr>
                  <th>訂正版</th>
                  <td>
                    {(inv.corrected_by ?? []).map((c, i) => (
                      <span key={c.id}>
                        {i > 0 && '、'}
                        <Link to={`/invoices/${c.id}`} className="mono">{c.invoice_no}</Link>
                        <span className="text-sm text-weak">（{c.status_label}）</span>
                      </span>
                    ))}
                  </td>
                </tr>
              )}
              <tr><th>担当部署（自社）</th><td>{deptText(inv.department_name)}</td></tr>
              {inv.issued_at && (
                <tr>
                  <th>発行</th>
                  <td>{formatDateTime(inv.issued_at)}{inv.issue_count > 1 && `（${inv.issue_count} 回発行）`}</td>
                </tr>
              )}
              {inv.issuer_name && (
                <tr>
                  <th>発行者（発行時点）</th>
                  <td>{inv.issuer_name}{inv.issuer_reg_no ? `　登録番号 ${inv.issuer_reg_no}` : '　（登録番号なし）'}</td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>金額と入金</h2>
          <TotalsBox
            subtotal={inv.subtotal} discount={inv.discount} taxRows={inv.tax_rows}
            taxTotal={inv.tax_total} total={inv.total}
          />
          {inv.status === 'issued' && (
            <table className="kv" style={{ marginTop: 12 }}>
              <tbody>
                <tr><th>入金済み</th><td>{formatYen(inv.paid_amount)}</td></tr>
                {inv.credited_amount > 0 && (
                  <tr>
                    <th>返還済み（返品・値引き）</th>
                    <td>−{formatYen(inv.credited_amount)}<span className="text-sm text-weak">　返還請求書の分</span></td>
                  </tr>
                )}
                <tr><th>残高</th><td><strong>{formatYen(inv.outstanding)}</strong></td></tr>
                {inv.overpaid > 0 && (
                  <tr>
                    <th>過入金</th>
                    <td>
                      <strong>{formatYen(inv.overpaid)}</strong>
                      <span className="text-sm text-weak">　返金するか、次のご請求で相殺してください</span>
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          )}
        </div>
      </div>

      {/* 発行済みの請求書は、発行の時点で固定した内容（PDF・Excel と同じ）を出す */}
      <IssuedDocument frozen={inv.frozen} onFreeze={() => setFreezeOpen(true)} />

      {(inv.credit_notes ?? []).length > 0 && (
        <div className="card">
          <h2>返品・値引き（返還請求書）</h2>
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>返還番号</th><th>日付</th><th>種類</th><th className="num">返還額（税込）</th><th>状態</th></tr>
              </thead>
              <tbody>
                {(inv.credit_notes ?? []).map((c) => (
                  <tr key={c.id}>
                    <td className="mono nowrap"><Link to={`/credit-notes/${c.id}`}>{c.credit_no}</Link></td>
                    <td className="nowrap">{formatDate(c.credited_on)}</td>
                    <td>{c.kind_label}</td>
                    <td className="num">{formatYen(c.total)}</td>
                    <td><Badge tone={c.status === 'issued' ? 'green' : 'red'}>{c.status_label}</Badge></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="text-sm text-weak mb-0">
            取り消していない返還請求書の分だけ、請求の残高が減ります。適格返還請求書として PDF で渡せます。
          </p>
        </div>
      )}

      {(inv.credit_requests ?? []).length > 0 && (
        <div className="card">
          <h2>返品・値引きの申請（承認）</h2>
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>申請</th><th>日付</th><th>種類</th><th className="num">返還額（税込）</th><th>状態</th><th>発行した返還請求書</th></tr>
              </thead>
              <tbody>
                {(inv.credit_requests ?? []).map((q) => (
                  <tr key={q.id}>
                    <td><Link to={`/credit-note-requests/${q.id}`}>内容を見る</Link></td>
                    <td className="nowrap">{formatDate(q.credited_on)}</td>
                    <td>{q.kind_label}</td>
                    <td className="num">{formatYen(q.total)}</td>
                    <td>
                      <Badge tone={q.status === 'issued' ? 'green' : q.status === 'pending' ? 'blue' : 'gray'}>
                        {q.status_label}
                      </Badge>
                    </td>
                    <td className="mono nowrap">
                      {q.credit_note_id ? <Link to={`/credit-notes/${q.credit_note_id}`}>{q.credit_no}</Link> : '—'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="text-sm text-weak mb-0">
            承認されるまで返還請求書は発行しません（請求の残高・売上の集計・在庫も動きません）。
          </p>
        </div>
      )}

      <div className="card">
        <h2>請求する明細</h2>
        <LinesTable lines={inv.lines} />
      </div>

      <div className="two-col">
        <div className="card">
          <h2>入金</h2>
          {payments.length === 0 ? (
            <p className="text-weak mb-0">まだ入金はありません。</p>
          ) : (
            <table className="data">
              <thead><tr><th>入金日</th><th className="num">この請求書への入金</th><th>方法</th><th>状態</th></tr></thead>
              <tbody>
                {payments.map((p) => (
                  <tr key={p.payment_id}>
                    <td className="nowrap">{formatDate(p.paid_on)}</td>
                    <td className="num">{formatYen(p.amount)}</td>
                    <td>{p.method_label}</td>
                    <td>{p.cancelled ? <Badge tone="red">取消</Badge> : <Badge tone="green">有効</Badge>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {session.can('sales.payment:read') && (
            <p className="text-sm mb-0" style={{ marginTop: 8 }}>
              <Link to={`/payments?customer_id=${inv.customer_id}`}>このお客様の入金をすべて見る</Link>
            </p>
          )}
        </div>
        <div className="card">
          <h2>発行の記録</h2>
          {log.length === 0 ? (
            <p className="text-weak mb-0">まだ発行していません。</p>
          ) : (
            <ul className="timeline">
              {log.map((e, i) => (
                <li key={i}>
                  <div className="when">{formatDateTime(e.acted_at)}</div>
                  <div><strong>{e.action_label}</strong>{e.actor_name && `（${e.actor_name}）`}</div>
                  {e.note && <div className="text-sm">{e.note}</div>}
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>

      {inv.note && (
        <div className="card">
          <h2>備考（請求書に印字）</h2>
          <p className="mb-0" style={{ whiteSpace: 'pre-wrap' }}>{inv.note}</p>
        </div>
      )}

      <div className="card">
        <AttachmentPanel ownerType="invoice" ownerId={inv.id} canEdit={session.can('sales.invoice:create')} />
      </div>


      {dialog === 'issue' && (
        <ConfirmDialog
          title="この請求書を発行しますか？"
          message={
            <>
              <p>請求書 {inv.invoice_no}（{formatYen(inv.total)}）を発行します。</p>
              <p>発行すると、お客様へ渡せる正式な請求書になり、内容は変更できなくなります。発行時点の会社名・住所・登録番号が記録されます。</p>
            </>
          }
          confirmLabel="請求書を発行する"
          variant="save"
          busy={act.isPending} error={act.error}
          onCancel={() => setDialog('')}
          onConfirm={() => act.mutate({ kind: 'issue' })}
        />
      )}
      {dialog === 'submit_issue' && (
        <ReasonDialog
          title="発行の承認を申請しますか？"
          message={<p>請求書 {inv.invoice_no}（{formatYen(inv.total)}）の発行について、承認を申請します。</p>}
          label="承認する人へのひとこと（任意）" required={false}
          confirmLabel="承認を申請する" variant="submit"
          busy={act.isPending} error={act.error}
          onCancel={() => setDialog('')}
          onConfirm={(text) => act.mutate({ kind: 'submit_issue', text })}
        />
      )}
      {dialog === 'cancel' && (
        <ReasonDialog
          title={inv.status === 'draft' ? 'この請求書を取りやめますか？' : 'この請求書を取り消しますか？'}
          message={
            <p>
              請求書 {inv.invoice_no} を{inv.status === 'draft' ? '取りやめます' : '取り消します'}。
              記録は残り、含めていた納品は「未請求」に戻ります（あらためて請求書を作れます）。
            </p>
          }
          label="理由" placeholder="例）宛先を間違えた"
          confirmLabel={inv.status === 'draft' ? '取りやめる' : '取り消す'}
          busy={act.isPending} error={act.error}
          onCancel={() => setDialog('')}
          onConfirm={(text) => act.mutate({ kind: 'cancel', text })}
        />
      )}
      {dialog === 'submit_cancel' && (
        <ReasonDialog
          title="請求書の取消を申請しますか？"
          message={<p>発行済みの請求書 {inv.invoice_no} の取消について、承認を申請します。承認されると取り消され、納品は「未請求」に戻ります。</p>}
          label="取り消す理由" placeholder="例）金額に誤りがあった"
          confirmLabel="取消の承認を申請する"
          busy={act.isPending} error={act.error}
          onCancel={() => setDialog('')}
          onConfirm={(text) => act.mutate({ kind: 'submit_cancel', text })}
        />
      )}
      {inv.status === 'cancelled' && inv.issued_at && (inv.corrected_by ?? []).length === 0 && (
        <div className="card">
          <h2>この請求書を作り直す</h2>
          <p className="text-sm mb-0">
            金額や明細の誤りを直すときは、先に納品を直してから、
            <Link to={`/invoices/new?customer_id=${inv.customer_id}&corrects=${inv.id}`}>納品を選び直して訂正版を作る</Link>
            こともできます（同じ納品でよければ「訂正版を作る（修正インボイス）」を押してください）。
          </p>
        </div>
      )}

      {dialog === 'correct' && (
        <ReasonDialog
          title="訂正版（修正インボイス）を作りますか？"
          message={(
            <>
              <p>
                請求書 {inv.invoice_no} を{inv.status === 'issued' ? '取り消し、' : ''}
                同じ納品の内容で、新しい番号の請求書（訂正版）を作成中で作ります。
              </p>
              <p className="mb-0">
                訂正前の請求書は記録として残り（取消）、訂正版には「訂正前の請求番号」を記載します。
                作ったあと、内容を確かめてから発行してください。
              </p>
            </>
          )}
          label="訂正する理由"
          placeholder="例）宛先の会社名の誤り"
          confirmLabel="訂正版を作る"
          variant="save"
          busy={correct.isPending} error={correct.error}
          onCancel={() => setDialog('')}
          onConfirm={(reason) => correct.mutate(reason)}
        />
      )}

      <FreezeLegacyDialog
        kind="invoices" id={inv.id} docLabel="この請求書" open={freezeOpen}
        onCancel={() => setFreezeOpen(false)}
        onDone={async (message) => {
          setFreezeOpen(false)
          saved.succeed(message)
          await queryClient.invalidateQueries({ queryKey: ['invoice', invoiceId] })
        }}
      />

      {dialog === 'reissue' && (
        <ReasonDialog
          title="再発行を記録しますか？"
          message={<p>紛失などで、もう一度お渡しするときに使います。回数が記録され、PDF に「再発行」と印字されます。内容は変わりません。</p>}
          label="理由（任意）" required={false} placeholder="例）お客様が紛失したため"
          confirmLabel="再発行する" variant="save"
          busy={act.isPending} error={act.error}
          onCancel={() => setDialog('')}
          onConfirm={(text) => act.mutate({ kind: 'reissue', text })}
        />
      )}
    </>
  )
}
