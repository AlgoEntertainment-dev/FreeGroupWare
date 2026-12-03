/**
 * 仕入計上と仕入返品。2026-09-25 の持ち主の指示。
 *
 * **金額は相手が決めます。**発注のときの金額も控えておき、相手の請求額との差を出します。
 *
 * **経費精算と二重に計上しません。**
 *   購買   … 会社が仕入先へ支払うもの（買掛が立つ）
 *   経費精算 … 社員が立て替えたものを会社が本人へ返すもの（買掛は立たない）
 * 立て替えから起こした仕入には買掛を作りません。同じ立て替えから 2 回起こすこともできません。
 */
import { useEffect, useMemo, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { COST_CATEGORIES, TAX_RATES, costCategoryLabel, milli, purchaseApi, toMilli } from '../../api/purchase'
import type { Project } from '../../api/ops'
import { PURCHASE_COST, bizLinkApi } from '../../api/bizlink'
import { api } from '../../api/client'
import type { PurchaseLineInput } from '../../api/purchase'
import { todayISO } from '../../api/sales'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, StatusBadge, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'

const TONE: Record<string, string> = { draft: 'gray', confirmed: 'green', cancelled: 'red' }

/* ------------------------------------------------------------ 一覧 */

export function PurchasesPage() {
  const [status, setStatus] = useState('')
  const [kind, setKind] = useState('')
  const [keyword, setKeyword] = useState('')
  const { data, isLoading, error } = useQuery({
    queryKey: ['purchases', { status, kind, keyword }],
    queryFn: () => purchaseApi.listPurchases({
      status: status || undefined, kind: kind || undefined, q: keyword || undefined,
    }),
  })
  const items = data?.items ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>仕入</h1>
        <Link className="btn btn-primary" to="/purchases/new">仕入を入れる</Link>
      </header>

      <p className="text-sm text-weak">
        仕入を計上すると、仕入先の締日・支払条件から<strong>支払予定（買掛）</strong>が立ちます。
        社員の立て替えは「経費精算」で扱います（ここで入れると二重になります）。
      </p>

      <div className="filters">
        <SelectField label="状態" value={status} onChange={setStatus} options={[
          { value: '', label: 'すべて' }, { value: 'draft', label: '作成中' },
          { value: 'confirmed', label: '計上済み' }, { value: 'cancelled', label: '取消' },
        ]} />
        <SelectField label="種類" value={kind} onChange={setKind} options={[
          { value: '', label: 'すべて' }, { value: 'purchase', label: '仕入' }, { value: 'return', label: '仕入返品' },
        ]} />
        <TextField label="番号・仕入先・相手の請求書番号でさがす" value={keyword} onChange={setKeyword} />
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}
      {!isLoading && items.length === 0 && (
        <EmptyState
          title="仕入がありません"
          hint="検収の終わった入荷から起こすか、入荷を通さない仕入（サービス・経費）を直接入れられます。"
          action={<Link className="btn btn-primary" to="/purchases/new">仕入を入れる</Link>}
        />
      )}

      {items.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>仕入番号</th><th>計上日</th><th>仕入先</th><th>種類</th>
                <th className="num">金額</th><th className="num">発注額との差</th><th>状態</th><th>相手の請求書</th>
              </tr>
            </thead>
            <tbody>
              {items.map((p) => (
                <tr key={p.id}>
                  <td className="nowrap"><Link to={`/purchases/${p.id}`}>{p.purchase_no}</Link></td>
                  <td className="nowrap">{formatDate(p.purchased_on)}</td>
                  <td>{p.supplier_name}</td>
                  <td className="nowrap">{p.kind_label}</td>
                  <td className="num">{formatYen(p.total)}</td>
                  <td className="num">
                    {p.order_amount > 0 && p.amount_diff !== 0
                      ? <Badge tone={p.amount_diff > 0 ? 'red' : 'blue'}>
                          {p.amount_diff > 0 ? '+' : ''}{formatYen(p.amount_diff)}
                        </Badge>
                      : <span className="text-weak">—</span>}
                  </td>
                  <td><StatusBadge status={TONE[p.status] ?? 'gray'} label={p.status_label} /></td>
                  <td>{p.supplier_invoice_no || <span className="text-weak">—</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ 作成・変更 */

export function PurchaseEditPage() {
  const { id } = useParams()
  const purchaseID = id && id !== 'new' ? Number(id) : 0
  const [params] = useSearchParams()
  const receiptFromQuery = Number(params.get('receipt') ?? 0)
  const navigate = useNavigate()
  const qc = useQueryClient()
  const feedback = useSaveFeedback()

  const [supplierID, setSupplierID] = useState('')
  const [purchasedOn, setPurchasedOn] = useState(todayISO)
  const [kind, setKind] = useState('purchase')
  const [invoiceNo, setInvoiceNo] = useState('')
  const [note, setNote] = useState('')
  const [lines, setLines] = useState<PurchaseLineInput[]>([emptyLine()])
  const [receiptID, setReceiptID] = useState<number | null>(receiptFromQuery || null)
  const [orderID, setOrderID] = useState<number | null>(null)
  const [claimID, setClaimID] = useState('')
  const [version, setVersion] = useState(0)
  const [saveError, setSaveError] = useState<unknown>(null)

  const suppliers = useQuery({
    queryKey: ['suppliers', 'choices'],
    queryFn: () => purchaseApi.listSuppliers({ active: '1' }),
    staleTime: 30_000,
  })
  // 案件の原価につなぐ連携（使わない会社では、案件の欄を出さない）
  const { data: linkSettings } = useQuery({
    queryKey: ['bizlinks-active'], queryFn: () => bizLinkApi.active(), staleTime: 60_000,
  })
  const useCostLink = Boolean(
    (linkSettings?.items ?? []).some((t) => t.code === PURCHASE_COST),
  )
  const projects = useQuery({
    queryKey: ['projects', 'for-purchase'],
    queryFn: () => api.get<{ items: Project[] }>('/api/projects'),
    enabled: useCostLink, staleTime: 30_000,
  })
  const draft = useQuery({
    queryKey: ['purchase-draft', receiptFromQuery],
    queryFn: () => purchaseApi.preparePurchase(receiptFromQuery),
    enabled: purchaseID === 0 && receiptFromQuery > 0,
    retry: false,
  })
  const existing = useQuery({
    queryKey: ['purchase', purchaseID, 'edit'],
    queryFn: () => purchaseApi.getPurchase(purchaseID),
    enabled: purchaseID > 0,
  })

  useEffect(() => {
    const d = draft.data?.draft
    if (!d) return
    setSupplierID(String(d.supplier_id))
    setPurchasedOn(d.purchased_on)
    setKind(d.kind)
    setReceiptID(d.goods_receipt_id ?? null)
    setOrderID(d.purchase_order_id ?? null)
    setLines(d.lines ?? [])
  }, [draft.data])

  useEffect(() => {
    const p = existing.data?.purchase
    if (!p) return
    setSupplierID(String(p.supplier_id))
    setPurchasedOn(p.purchased_on)
    setKind(p.kind)
    setInvoiceNo(p.supplier_invoice_no)
    setNote(p.note)
    setReceiptID(p.goods_receipt_id)
    setOrderID(p.purchase_order_id)
    setClaimID(p.expense_claim_id ? String(p.expense_claim_id) : '')
    setVersion(p.version)
    setLines((p.lines ?? []).map((l) => ({
      purchase_order_line_id: l.purchase_order_line_id, item_id: l.item_id, item_name: l.item_name,
      spec: l.spec, quantity_milli: l.quantity_milli, unit: l.unit, unit_price: l.unit_price,
      tax_rate: l.tax_rate, expense_category: l.expense_category, note: l.note,
      project_id: l.project_id ?? null, cost_category: l.cost_category ?? '',
    })))
  }, [existing.data])

  const totals = useMemo(() => {
    let subtotal = 0
    const byRate: Record<number, number> = {}
    for (const l of lines) {
      const amount = Math.round((l.unit_price * l.quantity_milli) / 1000)
      subtotal += amount
      byRate[l.tax_rate] = (byRate[l.tax_rate] ?? 0) + amount
    }
    let tax = 0
    for (const [rate, base] of Object.entries(byRate)) tax += Math.floor((base * Number(rate)) / 100)
    return { subtotal, tax, total: subtotal + tax }
  }, [lines])

  const save = useMutation({
    mutationFn: () => {
      const body = {
        supplier_id: Number(supplierID) || 0,
        goods_receipt_id: receiptID, purchase_order_id: orderID,
        purchased_on: purchasedOn, kind, supplier_invoice_no: invoiceNo,
        expense_claim_id: claimID ? Number(claimID) : null,
        note, lines, version,
      }
      return purchaseID > 0 ? purchaseApi.updatePurchase(purchaseID, body) : purchaseApi.createPurchase(body)
    },
    onSuccess: (res) => {
      setSaveError(null)
      void qc.invalidateQueries({ queryKey: ['purchases'] })
      void qc.invalidateQueries({ queryKey: ['purchase'] })
      feedback.succeed('保存しました。内容を確かめてから「計上する」を押してください。')
      navigate(`/purchases/${res.purchase.id}`)
    },
    onError: setSaveError,
  })

  const setLine = (i: number, patch: Partial<PurchaseLineInput>) =>
    setLines((ls) => ls.map((l, j) => (i === j ? { ...l, ...patch } : l)))

  if (purchaseID > 0 && existing.isLoading) return <Loading />
  if (draft.isLoading) return <Loading />

  return (
    <div className="page">
      <header className="page-head">
        <h1>{purchaseID > 0 ? '仕入を直す' : '仕入を入れる'}</h1>
      </header>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={saveError} />
      <ErrorBox error={draft.error} />

      {receiptID && (
        <Notice tone="info" title="検収した量で作っています">
          <p className="mb-0">
            数量は<strong>検収した量</strong>（届いた量ではありません）です。
            相手の請求額が違うときは、単価や数量を直してください。<strong>発注額との差は記録に残ります。</strong>
          </p>
        </Notice>
      )}

      <form onSubmit={(e) => { e.preventDefault(); save.mutate() }}>
        <div className="card">
          <div className="form-grid">
            <SelectField
              label="仕入先" required value={supplierID} onChange={setSupplierID}
              options={[{ value: '', label: '選んでください' },
                ...(suppliers.data?.items ?? []).map((s) => ({ value: String(s.id), label: s.name }))]}
              error={fieldError(saveError, 'supplier_id')}
            />
            <TextField label="計上日" required type="date" value={purchasedOn} onChange={setPurchasedOn}
              error={fieldError(saveError, 'purchased_on')} />
            <SelectField label="種類" value={kind} onChange={setKind} options={[
              { value: 'purchase', label: '仕入' }, { value: 'return', label: '仕入返品（返した・値引きしてもらった）' },
            ]} error={fieldError(saveError, 'kind')} />
            <TextField label="相手の請求書番号" value={invoiceNo} onChange={setInvoiceNo}
              hint="仕入先から届いた請求書の番号。元のファイルは「電子取引データ」に保存して紐づけます。" />
            <TextField
              label="立て替えの番号（経費精算）" value={claimID} onChange={setClaimID}
              hint="社員が立て替えたものを記録するときだけ。入れると買掛は立ちません（返す相手が仕入先ではなく社員のため）。"
              error={fieldError(saveError, 'expense_claim_id')}
            />
          </div>
        </div>

        <div className="card">
          <h2>仕入の明細</h2>
          {fieldError(saveError, 'lines') && <p className="field-error">{fieldError(saveError, 'lines')}</p>}
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>品名</th><th>仕様</th><th className="num">数量</th><th>単位</th>
                  <th className="num">単価</th><th>税率</th><th>費用の区分</th>
                  {useCostLink && <><th>案件</th><th>原価の区分</th></>}
                  <th className="num">金額</th><th></th>
                </tr>
              </thead>
              <tbody>
                {lines.map((l, i) => (
                  <tr key={i}>
                    <td>
                      <input value={l.item_name} aria-label={`${i + 1} 行目の品名`}
                        onChange={(e) => setLine(i, { item_name: e.target.value })} />
                    </td>
                    <td>
                      <input value={l.spec} aria-label={`${i + 1} 行目の仕様`}
                        onChange={(e) => setLine(i, { spec: e.target.value })} />
                    </td>
                    <td className="num">
                      <input type="number" step="0.001" className="num" style={{ width: '6rem' }}
                        aria-label={`${i + 1} 行目の数量`} value={l.quantity_milli / 1000}
                        onChange={(e) => setLine(i, { quantity_milli: toMilli(e.target.value) })} />
                    </td>
                    <td>
                      <input value={l.unit} style={{ width: '4rem' }} aria-label={`${i + 1} 行目の単位`}
                        onChange={(e) => setLine(i, { unit: e.target.value })} />
                    </td>
                    <td className="num">
                      <input type="number" className="num" style={{ width: '7rem' }}
                        aria-label={`${i + 1} 行目の単価`} value={l.unit_price}
                        onChange={(e) => setLine(i, { unit_price: Number(e.target.value) || 0 })} />
                    </td>
                    <td>
                      <select value={String(l.tax_rate)} aria-label={`${i + 1} 行目の税率`}
                        onChange={(e) => setLine(i, { tax_rate: Number(e.target.value) })}>
                        {TAX_RATES.map((t) => <option key={t.value} value={t.value}>{t.label}</option>)}
                      </select>
                    </td>
                    <td>
                      <input value={l.expense_category} style={{ width: '8rem' }}
                        aria-label={`${i + 1} 行目の費用の区分`} placeholder="例: 材料費"
                        onChange={(e) => setLine(i, { expense_category: e.target.value })} />
                    </td>
                    {useCostLink && (
                      <>
                        <td>
                          <select value={l.project_id ? String(l.project_id) : ''}
                            aria-label={`${i + 1} 行目の案件`}
                            title="どの案件のために買うかを記録します"
                            onChange={(e) => setLine(i, {
                              project_id: e.target.value ? Number(e.target.value) : null,
                              // 在庫の品物は、案件へ出したときに材料費へ入るので区分を持たない
                              cost_category: e.target.value && !l.item_id
                                ? (l.cost_category || 'material') : '',
                            })}>
                            <option value="">（付けない）</option>
                            {(projects.data?.items ?? []).map((pj) => (
                              <option key={pj.id} value={pj.id}>{pj.project_no}　{pj.name}</option>
                            ))}
                          </select>
                        </td>
                        <td>
                          <select value={l.cost_category ?? ''} aria-label={`${i + 1} 行目の原価の区分`}
                            disabled={!l.project_id || Boolean(l.item_id)}
                            onChange={(e) => setLine(i, { cost_category: e.target.value })}>
                            {COST_CATEGORIES.map((c) => (
                              <option key={c.value} value={c.value}>{c.label}</option>
                            ))}
                          </select>
                          {Boolean(l.item_id) && l.project_id ? (
                            <div className="text-sm text-weak">案件へ出したときに材料費へ入ります</div>
                          ) : null}
                        </td>
                      </>
                    )}
                    <td className="num">{formatYen(Math.round((l.unit_price * l.quantity_milli) / 1000))}</td>
                    <td>
                      <button type="button" className="btn btn-sm"
                        onClick={() => setLines((ls) => ls.filter((_, j) => j !== i))}>消す</button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <button type="button" className="btn" onClick={() => setLines((ls) => [...ls, emptyLine()])}>
            行を足す
          </button>
          <div className="totals-box">
            <table>
              <tbody>
                <tr><th>小計</th><td>{formatYen(totals.subtotal)}</td></tr>
                <tr><th>消費税（目安）</th><td>{formatYen(totals.tax)}</td></tr>
                <tr className="grand"><th>合計（目安）</th><td>{formatYen(totals.total)}</td></tr>
              </tbody>
            </table>
          </div>
        </div>

        <div className="card">
          <TextAreaField label="メモ" value={note} onChange={setNote} rows={3} />
        </div>

        <div className="form-actions">
          <SaveButton busy={save.isPending}>保存する</SaveButton>
          <Link className="btn" to={purchaseID > 0 ? `/purchases/${purchaseID}` : '/purchases'}>やめる</Link>
        </div>
      </form>
    </div>
  )
}

function emptyLine(): PurchaseLineInput {
  return {
    purchase_order_line_id: null, item_id: null, item_name: '', spec: '',
    quantity_milli: 1000, unit: '個', unit_price: 0, tax_rate: 10, expense_category: '', note: '',
  }
}

/* ------------------------------------------------------------ 詳細 */

export function PurchaseDetailPage() {
  const { id } = useParams()
  const purchaseID = Number(id)
  const navigate = useNavigate()
  const qc = useQueryClient()
  const feedback = useSaveFeedback()
  const [reason, setReason] = useState('')
  const [showCancel, setShowCancel] = useState(false)
  const [actionError, setActionError] = useState<unknown>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['purchase', purchaseID],
    queryFn: () => purchaseApi.getPurchase(purchaseID),
    enabled: Number.isFinite(purchaseID),
  })
  const act = useMutation({
    mutationFn: (body: { action: string; reason?: string }) => purchaseApi.purchaseAction(purchaseID, body),
    onSuccess: (_res, body) => {
      setActionError(null)
      setShowCancel(false)
      void qc.invalidateQueries({ queryKey: ['purchase', purchaseID] })
      void qc.invalidateQueries({ queryKey: ['purchases'] })
      void qc.invalidateQueries({ queryKey: ['payables'] })
      feedback.succeed(body.action === 'confirm' ? '計上しました。' : '計上を取り消しました。')
    },
    onError: setActionError,
  })
  const del = useMutation({
    mutationFn: () => purchaseApi.deletePurchase(purchaseID),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['purchases'] })
      navigate('/purchases')
    },
    onError: setActionError,
  })

  if (isLoading) return <Loading />
  if (error) return <div className="page"><ErrorBox error={error} /></div>
  const p = data?.purchase
  if (!p) return null
  // 案件を付けた行があるときだけ、案件の列を出す（連携を使わない会社では出ない）
  const hasProject = (p.lines ?? []).some((l) => l.project_id)

  return (
    <div className="page">
      <header className="page-head">
        <h1>{p.kind_label} {p.purchase_no}</h1>
        <div className="head-actions">
          {p.status === 'draft' && <Link className="btn" to={`/purchases/${p.id}/edit`}>直す</Link>}
        </div>
      </header>

      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={actionError} />

      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>状態</th><td><StatusBadge status={TONE[p.status] ?? 'gray'} label={p.status_label} /></td></tr>
            <tr><th>仕入先</th><td><Link to={`/suppliers/${p.supplier_id}`}>{p.supplier_name}</Link></td></tr>
            <tr><th>計上日</th><td>{formatDate(p.purchased_on)}</td></tr>
            {p.order_no && (
              <tr><th>発注</th><td><Link to={`/purchase-orders/${p.purchase_order_id}`}>{p.order_no}</Link></td></tr>
            )}
            {p.receipt_no && (
              <tr><th>入荷</th><td><Link to={`/goods-receipts/${p.goods_receipt_id}`}>{p.receipt_no}</Link></td></tr>
            )}
            <tr><th>相手の請求書番号</th><td>{p.supplier_invoice_no || <span className="text-weak">—</span>}</td></tr>
            {p.expense_claim_no && (
              <tr><th>立て替え（経費精算）</th><td>{p.expense_claim_no}</td></tr>
            )}
            {p.confirmed_at && <tr><th>計上した日時</th><td>{formatDateTime(p.confirmed_at)}</td></tr>}
            {p.note && <tr><th>メモ</th><td style={{ whiteSpace: 'pre-wrap' }}>{p.note}</td></tr>}
          </tbody>
        </table>

        {p.status === 'cancelled' && (
          <Notice tone="warn" title="この仕入は取り消されています">
            <p className="mb-0">理由：{p.cancel_reason}　買掛も取り消しました。</p>
          </Notice>
        )}
        {p.expense_claim_id && (
          <Notice tone="info" title="立て替えから起こした仕入です。買掛は立ちません">
            <p className="mb-0">
              払う相手が仕入先ではなく社員のためです。社員へ返す手続きは、これまでどおり
              <Link to="/expenses">経費精算</Link>で行います（<strong>同じ支出を二重に計上しません</strong>）。
            </p>
          </Notice>
        )}
        {p.order_amount > 0 && p.amount_diff !== 0 && (
          <Notice tone={p.amount_diff > 0 ? 'warn' : 'info'} title="発注のときの金額と違います">
            <p className="mb-0">
              発注額 {formatYen(p.order_amount)} → 相手の請求額 {formatYen(p.total)}
              （差 {p.amount_diff > 0 ? '+' : ''}{formatYen(p.amount_diff)}）。
              相手に確かめてから計上してください。
            </p>
          </Notice>
        )}
        {p.etrans_count > 0 && (
          <p className="text-sm text-weak">
            電子取引データに {p.etrans_count} 件のファイルを紐づけています。
          </p>
        )}

        <div className="form-actions">
          {p.status === 'draft' && (
            <button type="button" className="btn btn-primary" disabled={act.isPending}
              onClick={() => act.mutate({ action: 'confirm' })}>
              計上する{p.expense_claim_id ? '' : '（買掛が立ちます）'}
            </button>
          )}
          {p.status === 'confirmed' && (
            <button type="button" className="btn btn-danger" onClick={() => setShowCancel(true)}>取り消す</button>
          )}
          {p.status === 'draft' && (
            <button type="button" className="btn btn-danger" disabled={del.isPending}
              onClick={() => del.mutate()}>消す</button>
          )}
        </div>

        {showCancel && (
          <div className="card">
            <TextField label="取り消す理由" required value={reason} onChange={setReason}
              error={fieldError(actionError, 'reason')} />
            <p className="text-sm text-weak">
              すでに支払を充てた買掛は取り消せません。先に支払の記録を取り消してください。
            </p>
            <div className="form-actions">
              <button type="button" className="btn btn-danger" disabled={act.isPending}
                onClick={() => act.mutate({ action: 'cancel', reason })}>取り消す</button>
              <button type="button" className="btn" onClick={() => setShowCancel(false)}>やめる</button>
            </div>
          </div>
        )}
      </div>

      <div className="card">
        <h2>明細</h2>
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th className="col-no">No.</th><th>品名・仕様</th><th className="num">数量</th><th>単位</th>
                <th className="num">単価</th><th>税率</th><th>費用の区分</th>
                {hasProject && <><th>案件</th><th>原価の区分</th></>}
                <th className="num">金額</th>
              </tr>
            </thead>
            <tbody>
              {(p.lines ?? []).map((l) => (
                <tr key={l.id}>
                  <td className="col-no">{l.line_no}</td>
                  <td>
                    <div>{l.item_name}</div>
                    {l.spec && <div className="text-sm text-weak">{l.spec}</div>}
                  </td>
                  <td className="num">{milli(l.quantity_milli)}</td>
                  <td>{l.unit}</td>
                  <td className="num">{formatYen(l.unit_price)}</td>
                  <td>{l.tax_rate}%</td>
                  <td>{l.expense_category || <span className="text-weak">—</span>}</td>
                  {hasProject && (
                    <>
                      <td>
                        {l.project_id
                          ? <Link to={`/projects/${l.project_id}`}>{l.project_name}</Link>
                          : <span className="text-weak">—</span>}
                      </td>
                      <td>{costCategoryLabel(l.cost_category) || <span className="text-weak">—</span>}</td>
                    </>
                  )}
                  <td className="num">{formatYen(l.amount)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <div className="doc-summary">
          <div style={{ flex: 1 }} />
          <div className="totals-box">
            <table>
              <tbody>
                <tr><th>小計</th><td>{formatYen(p.subtotal)}</td></tr>
                <tr><th>消費税</th><td>{formatYen(p.tax_total)}</td></tr>
                <tr className="grand"><th>合計</th><td>{formatYen(p.total)}</td></tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      {p.payable && (
        <div className="card">
          <h2>支払予定（買掛）</h2>
          <table className="kv">
            <tbody>
              <tr><th>金額</th><td>{formatYen(p.payable.amount)}</td></tr>
              <tr><th>支払期日</th><td>{formatDate(p.payable.due_on)}{p.payable.overdue && <> <Badge tone="red">期日を過ぎています</Badge></>}</td></tr>
              <tr><th>払った額</th><td>{formatYen(p.payable.paid_amount)}</td></tr>
              <tr><th>残り</th><td><strong>{formatYen(p.payable.remaining)}</strong></td></tr>
              <tr><th>状態</th><td>{p.payable.status_label}</td></tr>
            </tbody>
          </table>
          {(p.payable.payments ?? []).length > 0 && (
            <div className="table-wrap">
              <table className="data">
                <thead><tr><th>支払番号</th><th>支払日</th><th className="num">充てた額</th><th>状態</th></tr></thead>
                <tbody>
                  {(p.payable.payments ?? []).map((a, i) => (
                    <tr key={i}>
                      <td className="nowrap"><Link to={`/supplier-payments/${a.payment_id}`}>{a.payment_no}</Link></td>
                      <td className="nowrap">{formatDate(a.paid_on)}</td>
                      <td className="num">{formatYen(a.amount)}</td>
                      <td>{a.status === 'cancelled' ? <Badge tone="red">取消</Badge> : '記録済み'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {p.payable.remaining !== 0 && p.payable.status !== 'cancelled' && (
            <Link className="btn btn-primary" to={`/supplier-payments/new?supplier=${p.supplier_id}`}>
              支払を記録する
            </Link>
          )}
        </div>
      )}
    </div>
  )
}
