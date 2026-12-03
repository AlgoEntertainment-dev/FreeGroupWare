/**
 * 買掛（支払予定）と、支払の記録。2026-09-25 の持ち主の指示。
 *
 * **銀行への振込も口座引落しもしません。**払ったことを記録して、残りを見えるようにするだけです。
 *
 * 支払と買掛は 1 対 1 ではありません。
 *   まとめ払い … 1 回の支払を、複数の買掛へ分けて充てる
 *   分割払い   … 1 つの買掛へ、複数回の支払を充てる
 * どちらもこの画面で入れられます。**買掛の金額を超えて充てることはできません。**
 *
 * 手数料
 *   「振り込んだ額」… うちの口座から出た額
 *   「差し引かれた手数料」… 先方が負担したぶん（差し引いて振り込んだとき）
 *   充てた合計 ＝ 振り込んだ額 ＋ 差し引かれた手数料
 */
import { useEffect, useMemo, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { PAYMENT_METHODS, purchaseApi } from '../../api/purchase'
import { todayISO } from '../../api/sales'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDate, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'

/* ------------------------------------------------------------ 買掛（支払予定） */

export function PayablesPage() {
  const [supplierID, setSupplierID] = useState('')
  const [unpaidOnly, setUnpaidOnly] = useState(true)
  const [to, setTo] = useState('')
  const suppliers = useQuery({
    queryKey: ['suppliers', 'choices'],
    queryFn: () => purchaseApi.listSuppliers({ active: '1' }),
    staleTime: 30_000,
  })
  const { data, isLoading, error } = useQuery({
    queryKey: ['payables', { supplierID, unpaidOnly, to }],
    queryFn: () => purchaseApi.listPayables({
      supplier_id: Number(supplierID) || undefined,
      unpaid: unpaidOnly ? '1' : undefined,
      to: to || undefined,
    }),
  })
  const items = data?.items ?? []
  const sum = data?.summary

  return (
    <div className="page">
      <header className="page-head">
        <h1>買掛・支払予定</h1>
        <Link className="btn btn-primary" to="/supplier-payments/new">支払を記録する</Link>
      </header>

      <Notice tone="info" title="この画面は「記録」です。振込はしません">
        <p className="mb-0">
          銀行への振込や口座引落しは行いません。
          実際に払ったあとで「支払を記録する」を押して、いくらをどの買掛へ充てたかを入れてください。
        </p>
      </Notice>

      <div className="filters">
        <SelectField label="仕入先" value={supplierID} onChange={setSupplierID}
          options={[{ value: '', label: 'すべて' },
            ...(suppliers.data?.items ?? []).map((s) => ({ value: String(s.id), label: s.name }))]} />
        <TextField label="この日までの支払予定" type="date" value={to} onChange={setTo} />
        <label className="check">
          <input type="checkbox" checked={unpaidOnly} onChange={(e) => setUnpaidOnly(e.target.checked)} />
          まだ払っていないものだけ
        </label>
      </div>

      {sum && (
        <div className="stat-row">
          <div className="stat"><span className="stat-label">件数</span><span className="stat-value">{sum.count}</span></div>
          <div className="stat"><span className="stat-label">買掛の合計</span><span className="stat-value">{formatYen(sum.amount)}</span></div>
          <div className="stat"><span className="stat-label">払った額</span><span className="stat-value">{formatYen(sum.paid)}</span></div>
          <div className="stat"><span className="stat-label">残り</span><span className="stat-value">{formatYen(sum.remaining)}</span></div>
          {sum.overdue_count > 0 && (
            <div className="stat">
              <span className="stat-label">期日を過ぎたもの</span>
              <span className="stat-value">{sum.overdue_count} 件・{formatYen(sum.overdue_amount)}</span>
            </div>
          )}
        </div>
      )}

      <ErrorBox error={error} />
      {isLoading && <Loading />}
      {!isLoading && items.length === 0 && (
        <EmptyState title="支払予定がありません" hint="仕入を計上すると、仕入先の支払条件から支払予定が立ちます。" />
      )}

      {items.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>支払期日</th><th>仕入先</th><th>仕入番号</th><th>相手の請求書</th>
                <th className="num">金額</th><th className="num">払った額</th><th className="num">残り</th><th>状態</th>
              </tr>
            </thead>
            <tbody>
              {items.map((p) => (
                <tr key={p.id}>
                  <td className="nowrap">
                    {formatDate(p.due_on)}
                    {p.overdue && <> <Badge tone="red">期日超過</Badge></>}
                  </td>
                  <td><Link to={`/suppliers/${p.supplier_id}`}>{p.supplier_name}</Link></td>
                  <td className="nowrap">
                    <Link to={`/purchases/${p.purchase_id}`}>{p.purchase_no}</Link>
                    {p.kind === 'return' && <> <Badge tone="blue">返品</Badge></>}
                  </td>
                  <td>{p.supplier_invoice_no || <span className="text-weak">—</span>}</td>
                  <td className="num">{formatYen(p.amount)}</td>
                  <td className="num">{formatYen(p.paid_amount)}</td>
                  <td className="num"><strong>{formatYen(p.remaining)}</strong></td>
                  <td>{p.status_label}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ 支払の一覧 */

export function SupplierPaymentsPage() {
  const [supplierID, setSupplierID] = useState('')
  const suppliers = useQuery({
    queryKey: ['suppliers', 'choices'],
    queryFn: () => purchaseApi.listSuppliers({ active: '1' }),
    staleTime: 30_000,
  })
  const { data, isLoading, error } = useQuery({
    queryKey: ['supplier-payments', { supplierID }],
    queryFn: () => purchaseApi.listPayments({ supplier_id: Number(supplierID) || undefined }),
  })
  const items = data?.items ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>支払の記録</h1>
        <Link className="btn btn-primary" to="/supplier-payments/new">支払を記録する</Link>
      </header>

      <div className="filters">
        <SelectField label="仕入先" value={supplierID} onChange={setSupplierID}
          options={[{ value: '', label: 'すべて' },
            ...(suppliers.data?.items ?? []).map((s) => ({ value: String(s.id), label: s.name }))]} />
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}
      {!isLoading && items.length === 0 && (
        <EmptyState title="支払の記録がありません" hint="実際に払ったあとで記録します。振込はこの画面からは行いません。" />
      )}

      {items.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr><th>支払番号</th><th>支払日</th><th>仕入先</th><th>方法</th>
                <th className="num">振込額</th><th className="num">差引手数料</th><th>状態</th></tr>
            </thead>
            <tbody>
              {items.map((p) => (
                <tr key={p.id}>
                  <td className="nowrap"><Link to={`/supplier-payments/${p.id}`}>{p.payment_no}</Link></td>
                  <td className="nowrap">{formatDate(p.paid_on)}</td>
                  <td>{p.supplier_name}</td>
                  <td>{p.method_label}</td>
                  <td className="num">{formatYen(p.amount)}</td>
                  <td className="num">{p.fee > 0 ? formatYen(p.fee) : '—'}</td>
                  <td>{p.status === 'cancelled' ? <Badge tone="red">取消</Badge> : '記録済み'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ 支払を記録する */

export function SupplierPaymentEditPage() {
  const { id } = useParams()
  const paymentID = id && id !== 'new' ? Number(id) : 0
  const [params] = useSearchParams()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const feedback = useSaveFeedback()

  const [supplierID, setSupplierID] = useState(params.get('supplier') ?? '')
  const [paidOn, setPaidOn] = useState(todayISO)
  const [amount, setAmount] = useState('0')
  const [method, setMethod] = useState('bank')
  const [fee, setFee] = useState('0')
  const [note, setNote] = useState('')
  const [alloc, setAlloc] = useState<Record<number, string>>({})
  const [version, setVersion] = useState(0)
  const [saveError, setSaveError] = useState<unknown>(null)

  const suppliers = useQuery({
    queryKey: ['suppliers', 'choices'],
    queryFn: () => purchaseApi.listSuppliers({ active: '1' }),
    staleTime: 30_000,
  })
  const open = useQuery({
    queryKey: ['payables', 'open', supplierID],
    queryFn: () => purchaseApi.openPayables(Number(supplierID)),
    enabled: Number(supplierID) > 0,
  })
  const existing = useQuery({
    queryKey: ['supplier-payment', paymentID, 'edit'],
    queryFn: () => purchaseApi.getPayment(paymentID),
    enabled: paymentID > 0,
  })

  useEffect(() => {
    const p = existing.data?.payment
    if (!p) return
    setSupplierID(String(p.supplier_id))
    setPaidOn(p.paid_on)
    setAmount(String(p.amount))
    setMethod(p.method)
    setFee(String(p.fee))
    setNote(p.note)
    setVersion(p.version)
    const next: Record<number, string> = {}
    for (const a of p.allocations ?? []) next[a.payable_id] = String(a.amount)
    setAlloc(next)
  }, [existing.data])

  const payables = open.data?.items ?? []
  const allocSum = useMemo(
    () => Object.values(alloc).reduce((acc, v) => acc + (Number(v) || 0), 0),
    [alloc],
  )
  const target = (Number(amount) || 0) + (Number(fee) || 0)
  const matched = allocSum === target

  const save = useMutation({
    mutationFn: () => {
      const body = {
        supplier_id: Number(supplierID) || 0, paid_on: paidOn,
        amount: Number(amount) || 0, method, fee: Number(fee) || 0, note, version,
        allocations: Object.entries(alloc)
          .map(([payableID, v]) => ({ payable_id: Number(payableID), amount: Number(v) || 0 }))
          .filter((a) => a.amount !== 0),
      }
      return paymentID > 0 ? purchaseApi.updatePayment(paymentID, body) : purchaseApi.createPayment(body)
    },
    onSuccess: (res) => {
      setSaveError(null)
      void qc.invalidateQueries({ queryKey: ['payables'] })
      void qc.invalidateQueries({ queryKey: ['supplier-payments'] })
      void qc.invalidateQueries({ queryKey: ['purchase'] })
      feedback.succeed('支払を記録しました。')
      navigate(`/supplier-payments/${res.payment.id}`)
    },
    onError: setSaveError,
  })

  /** 残りのある買掛へ、上から順に自動で充てる。 */
  const fillFromTop = () => {
    let left = target
    const next: Record<number, string> = {}
    for (const p of payables) {
      if (left === 0) break
      if (p.remaining === 0) continue
      if (p.remaining < 0) {
        // 返品（マイナスの買掛）は、まず全額を相殺する
        next[p.id] = String(p.remaining)
        left -= p.remaining
        continue
      }
      const put = Math.min(left, p.remaining)
      if (put <= 0) continue
      next[p.id] = String(put)
      left -= put
    }
    setAlloc(next)
  }

  if (paymentID > 0 && existing.isLoading) return <Loading />

  return (
    <div className="page">
      <header className="page-head">
        <h1>{paymentID > 0 ? '支払の記録を直す' : '支払を記録する'}</h1>
      </header>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={saveError} />

      <Notice tone="warn" title="この画面では振込をしません">
        <p className="mb-0">
          実際に払ったあとで、その内容をここに記録します。銀行の操作・口座引落しの手続きは行いません。
        </p>
      </Notice>

      <form onSubmit={(e) => { e.preventDefault(); save.mutate() }}>
        <div className="card">
          <div className="form-grid">
            <SelectField
              label="仕入先" required value={supplierID}
              onChange={(v) => { setSupplierID(v); setAlloc({}) }}
              options={[{ value: '', label: '選んでください' },
                ...(suppliers.data?.items ?? []).map((s) => ({ value: String(s.id), label: s.name }))]}
              error={fieldError(saveError, 'supplier_id')}
            />
            <TextField label="支払日" required type="date" value={paidOn} onChange={setPaidOn}
              error={fieldError(saveError, 'paid_on')} />
            <TextField
              label="振り込んだ額" required type="number" value={amount} onChange={setAmount}
              hint="うちの口座から出た額。" error={fieldError(saveError, 'amount')}
            />
            <TextField
              label="差し引かれた手数料" type="number" value={fee} onChange={setFee}
              hint="先方が負担して、差し引いて振り込んだときの手数料。当方負担なら 0 のままにします。"
              error={fieldError(saveError, 'fee')}
            />
            <SelectField label="支払方法" value={method} onChange={setMethod} options={PAYMENT_METHODS}
              error={fieldError(saveError, 'method')} />
          </div>
        </div>

        <div className="card">
          <h2>どの買掛へ充てるか</h2>
          <p className="text-sm text-weak">
            充てた合計が <strong>{formatYen(target)}</strong>（振込 {formatYen(Number(amount) || 0)} ＋
            手数料 {formatYen(Number(fee) || 0)}）と同じになるように入れてください。
            1 回の支払を複数の買掛へ分けても、1 つの買掛へ何回かに分けて充てても構いません。
          </p>
          {fieldError(saveError, 'allocations') && (
            <p className="field-error">{fieldError(saveError, 'allocations')}</p>
          )}

          {Number(supplierID) > 0 && payables.length === 0 && !open.isLoading && (
            <EmptyState title="残りのある買掛がありません" hint="この仕入先には、まだ払っていない買掛がありません。" />
          )}

          {payables.length > 0 && (
            <>
              <button type="button" className="btn" onClick={fillFromTop}>期日の早いものから自動で充てる</button>
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th>支払期日</th><th>仕入番号</th><th>相手の請求書</th>
                      <th className="num">金額</th><th className="num">残り</th><th className="num">充てる額</th>
                    </tr>
                  </thead>
                  <tbody>
                    {payables.map((p) => {
                      const v = Number(alloc[p.id] ?? 0)
                      const over = Math.abs(v) > Math.abs(p.remaining)
                      return (
                        <tr key={p.id}>
                          <td className="nowrap">
                            {formatDate(p.due_on)}
                            {p.overdue && <> <Badge tone="red">期日超過</Badge></>}
                          </td>
                          <td className="nowrap">
                            <Link to={`/purchases/${p.purchase_id}`}>{p.purchase_no}</Link>
                            {p.kind === 'return' && <> <Badge tone="blue">返品</Badge></>}
                          </td>
                          <td>{p.supplier_invoice_no || <span className="text-weak">—</span>}</td>
                          <td className="num">{formatYen(p.amount)}</td>
                          <td className="num">{formatYen(p.remaining)}</td>
                          <td className="num">
                            <input
                              type="number" className="num" style={{ width: '8rem' }}
                              aria-label={`${p.purchase_no}へ充てる額`}
                              value={alloc[p.id] ?? ''}
                              onChange={(e) => setAlloc((a) => ({ ...a, [p.id]: e.target.value }))}
                            />
                            {over && <div className="field-error">残りを超えています</div>}
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
              <div className="totals-box">
                <table>
                  <tbody>
                    <tr><th>充てた合計</th><td>{formatYen(allocSum)}</td></tr>
                    <tr className={matched ? 'grand' : ''}>
                      <th>振込＋手数料</th><td>{formatYen(target)}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
              {!matched && (
                <p className="field-error">
                  充てた合計（{formatYen(allocSum)}）が、振り込んだ額と手数料の合計（{formatYen(target)}）と合っていません。
                </p>
              )}
            </>
          )}
        </div>

        <div className="card">
          <TextAreaField label="メモ" value={note} onChange={setNote} rows={3} />
        </div>

        <div className="form-actions">
          <SaveButton busy={save.isPending} disabled={!matched || target === 0}>記録する</SaveButton>
          <Link className="btn" to={paymentID > 0 ? `/supplier-payments/${paymentID}` : '/payables'}>やめる</Link>
        </div>
      </form>
    </div>
  )
}

/* ------------------------------------------------------------ 支払の詳細 */

export function SupplierPaymentDetailPage() {
  const { id } = useParams()
  const paymentID = Number(id)
  const qc = useQueryClient()
  const feedback = useSaveFeedback()
  const [reason, setReason] = useState('')
  const [showCancel, setShowCancel] = useState(false)
  const [actionError, setActionError] = useState<unknown>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['supplier-payment', paymentID],
    queryFn: () => purchaseApi.getPayment(paymentID),
    enabled: Number.isFinite(paymentID),
  })
  const cancel = useMutation({
    mutationFn: () => purchaseApi.cancelPayment(paymentID, reason),
    onSuccess: () => {
      setActionError(null)
      setShowCancel(false)
      void qc.invalidateQueries({ queryKey: ['supplier-payment', paymentID] })
      void qc.invalidateQueries({ queryKey: ['supplier-payments'] })
      void qc.invalidateQueries({ queryKey: ['payables'] })
      feedback.succeed('支払の記録を取り消しました。買掛の残りを戻しました。')
    },
    onError: setActionError,
  })

  if (isLoading) return <Loading />
  if (error) return <div className="page"><ErrorBox error={error} /></div>
  const p = data?.payment
  if (!p) return null
  const allocSum = (p.allocations ?? []).reduce((a, x) => a + x.amount, 0)

  return (
    <div className="page">
      <header className="page-head">
        <h1>支払 {p.payment_no}</h1>
        <div className="head-actions">
          {p.status !== 'cancelled' && <Link className="btn" to={`/supplier-payments/${p.id}/edit`}>直す</Link>}
        </div>
      </header>

      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={actionError} />

      {p.status === 'cancelled' && (
        <Notice tone="warn" title="この支払の記録は取り消されています">
          <p className="mb-0">理由：{p.cancel_reason}　買掛の残りは戻しました（この記録は残ります）。</p>
        </Notice>
      )}

      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>仕入先</th><td><Link to={`/suppliers/${p.supplier_id}`}>{p.supplier_name}</Link></td></tr>
            <tr><th>支払日</th><td>{formatDate(p.paid_on)}</td></tr>
            <tr><th>振り込んだ額</th><td>{formatYen(p.amount)}</td></tr>
            <tr><th>差し引かれた手数料</th><td>{p.fee > 0 ? formatYen(p.fee) : '—'}</td></tr>
            <tr><th>支払方法</th><td>{p.method_label}</td></tr>
            <tr><th>充てた合計</th><td>{formatYen(allocSum)}</td></tr>
            {p.note && <tr><th>メモ</th><td style={{ whiteSpace: 'pre-wrap' }}>{p.note}</td></tr>}
          </tbody>
        </table>

        {p.status !== 'cancelled' && (
          <div className="form-actions">
            <button type="button" className="btn btn-danger" onClick={() => setShowCancel(true)}>
              この記録を取り消す
            </button>
          </div>
        )}
        {showCancel && (
          <div className="card">
            <TextField label="取り消す理由" required value={reason} onChange={setReason}
              error={fieldError(actionError, 'reason')} />
            <div className="form-actions">
              <button type="button" className="btn btn-danger" disabled={cancel.isPending}
                onClick={() => cancel.mutate()}>取り消す</button>
              <button type="button" className="btn" onClick={() => setShowCancel(false)}>やめる</button>
            </div>
          </div>
        )}
      </div>

      <div className="card">
        <h2>充てた買掛</h2>
        <div className="table-wrap">
          <table className="data">
            <thead><tr><th>仕入番号</th><th>支払期日</th><th className="num">充てた額</th></tr></thead>
            <tbody>
              {(p.allocations ?? []).map((a, i) => (
                <tr key={i}>
                  <td className="nowrap"><Link to={`/payables/${a.payable_id}`}>{a.purchase_no}</Link></td>
                  <td className="nowrap">{formatDate(a.due_on)}</td>
                  <td className="num">{formatYen(a.amount)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------ 買掛 1 件 */

export function PayableDetailPage() {
  const { id } = useParams()
  const payableID = Number(id)
  const { data, isLoading, error } = useQuery({
    queryKey: ['payable', payableID],
    queryFn: () => purchaseApi.getPayable(payableID),
    enabled: Number.isFinite(payableID),
  })

  if (isLoading) return <Loading />
  if (error) return <div className="page"><ErrorBox error={error} /></div>
  const p = data?.payable
  if (!p) return null

  return (
    <div className="page">
      <header className="page-head"><h1>買掛 {p.purchase_no}</h1></header>
      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>仕入先</th><td><Link to={`/suppliers/${p.supplier_id}`}>{p.supplier_name}</Link></td></tr>
            <tr><th>仕入</th><td><Link to={`/purchases/${p.purchase_id}`}>{p.purchase_no}</Link></td></tr>
            <tr><th>相手の請求書番号</th><td>{p.supplier_invoice_no || <span className="text-weak">—</span>}</td></tr>
            <tr><th>支払期日</th><td>{formatDate(p.due_on)}{p.overdue && <> <Badge tone="red">期日超過</Badge></>}</td></tr>
            <tr><th>金額</th><td>{formatYen(p.amount)}</td></tr>
            <tr><th>払った額</th><td>{formatYen(p.paid_amount)}</td></tr>
            <tr><th>残り</th><td><strong>{formatYen(p.remaining)}</strong></td></tr>
            <tr><th>状態</th><td>{p.status_label}</td></tr>
          </tbody>
        </table>
        {p.remaining !== 0 && p.status !== 'cancelled' && (
          <Link className="btn btn-primary" to={`/supplier-payments/new?supplier=${p.supplier_id}`}>
            支払を記録する
          </Link>
        )}
      </div>

      <div className="card">
        <h2>充てた支払</h2>
        {(p.payments ?? []).length === 0 && <EmptyState title="まだ支払を充てていません" />}
        {(p.payments ?? []).length > 0 && (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>支払番号</th><th>支払日</th><th className="num">充てた額</th><th>状態</th></tr></thead>
              <tbody>
                {(p.payments ?? []).map((a, i) => (
                  <tr key={i}>
                    <td className="nowrap"><Link to={`/supplier-payments/${a.payment_id}`}>{a.payment_no}</Link></td>
                    <td className="nowrap">{formatDate(a.paid_on)}</td>
                    <td className="num">{formatYen(a.amount)}</td>
                    <td>{a.status === 'cancelled' ? <Badge tone="red">取消（合計から外れています）</Badge> : '記録済み'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  )
}
