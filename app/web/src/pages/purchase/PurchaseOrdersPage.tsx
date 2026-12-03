/**
 * 発注（作成 → 承認 → 発注書発行 → 入荷／検収）。2026-09-25 の持ち主の指示。
 *
 * **承認は既存の仕組みを通る。**承認が要る設定の会社では、承認が終わるまで
 * 発注書を出せません（画面にボタンが無いだけでなく、口の側でも止めます）。
 *
 * **出したあとの発注書は直せません。**中身を変えるときは取り消して作り直します。
 * これは「相手へ出した内容」と手元の記録がずれないようにするためです。
 */
import { useMemo, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { Item, Project } from '../../api/ops'
import { PURCHASE_COST, STOCK_PURCHASE, bizLinkApi, useBizLink } from '../../api/bizlink'
import {
  COST_CATEGORIES, ORDER_STATUSES, TAX_RATES, costCategoryLabel, emptyOrderLine, milli, purchaseApi, toMilli,
} from '../../api/purchase'
import type { OrderLineInput } from '../../api/purchase'
import { todayISO } from '../../api/sales'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, StatusBadge, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import { GuardedLink } from '../../components/GuardedLink'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'
import { PrintMeta, printCurrentPage } from '../../components/PrintMeta'

const TONE: Record<string, string> = {
  draft: 'gray', pending: 'orange', approved: 'blue', issued: 'green', closed: 'gray', cancelled: 'red',
}

function useSuppliers() {
  return useQuery({
    queryKey: ['suppliers', 'choices'],
    queryFn: () => purchaseApi.listSuppliers({ active: '1' }),
    staleTime: 30_000,
  })
}

function useItems() {
  return useQuery({
    queryKey: ['items', 'purchase'],
    queryFn: () => api.get<{ items: Item[] }>('/api/items'),
    staleTime: 30_000,
  })
}

/* ------------------------------------------------------------ 一覧 */

export function PurchaseOrdersPage() {
  const [status, setStatus] = useState('')
  const [keyword, setKeyword] = useState('')
  const [openOnly, setOpenOnly] = useState(false)
  const { data, isLoading, error } = useQuery({
    queryKey: ['purchase-orders', { status, keyword, openOnly }],
    queryFn: () => purchaseApi.listOrders({
      status: status || undefined, q: keyword || undefined, open: openOnly ? '1' : undefined,
    }),
  })
  const items = data?.items ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>発注</h1>
        {useBizLink(STOCK_PURCHASE) && (
          <Link className="btn" to="/purchase-orders/from-stock">在庫の不足から作る</Link>
        )}
        <Link className="btn btn-primary" to="/purchase-orders/new">発注を作る</Link>
      </header>

      <div className="filters">
        <SelectField label="状態" value={status} onChange={setStatus}
          options={[{ value: '', label: 'すべて' }, ...ORDER_STATUSES]} />
        <TextField label="番号・仕入先・品名でさがす" value={keyword} onChange={setKeyword} />
        <label className="check">
          <input type="checkbox" checked={openOnly} onChange={(e) => setOpenOnly(e.target.checked)} />
          まだ届いていないものだけ
        </label>
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}
      {!isLoading && items.length === 0 && (
        <EmptyState
          title="発注がありません"
          hint="仕入先へ注文するときは、ここで発注を作ります。承認が終わると発注書を出せます。"
          action={<Link className="btn btn-primary" to="/purchase-orders/new">発注を作る</Link>}
        />
      )}

      {items.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>発注番号</th><th>発注日</th><th>仕入先</th><th className="num">金額</th>
                <th>状態</th><th>未入荷</th><th>希望納期</th>
              </tr>
            </thead>
            <tbody>
              {items.map((o) => (
                <tr key={o.id}>
                  <td className="nowrap"><Link to={`/purchase-orders/${o.id}`}>{o.order_no}</Link></td>
                  <td className="nowrap">{formatDate(o.ordered_on)}</td>
                  <td>{o.supplier_name}</td>
                  <td className="num">{formatYen(o.total)}</td>
                  <td><StatusBadge status={TONE[o.status] ?? 'gray'} label={o.status_label} /></td>
                  <td>{o.open_lines > 0 ? <Badge tone="orange">{o.open_lines} 行</Badge> : <span className="text-weak">—</span>}</td>
                  <td className="nowrap">{o.due_on ? formatDate(o.due_on) : '—'}</td>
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

export function PurchaseOrderEditPage() {
  const { id } = useParams()
  const orderID = id && id !== 'new' ? Number(id) : 0
  const [params] = useSearchParams()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const feedback = useSaveFeedback()
  const suppliers = useSuppliers()
  const items = useItems()
  // 案件の原価につなぐ連携（使わない会社では、案件の欄を出さない）
  const { data: linkSettings } = useQuery({ queryKey: ['bizlinks-active'], queryFn: () => bizLinkApi.active(), staleTime: 60_000 })
  const useCostLink = Boolean(
    (linkSettings?.items ?? []).some((t) => t.code === PURCHASE_COST),
  )
  const projects = useQuery({
    queryKey: ['projects', 'for-purchase'],
    queryFn: () => api.get<{ items: Project[] }>('/api/projects'),
    enabled: useCostLink, staleTime: 30_000,
  })

  const [supplierID, setSupplierID] = useState(params.get('supplier') ?? '')
  const [orderedOn, setOrderedOn] = useState(todayISO)
  const [dueOn, setDueOn] = useState('')
  const [shipTo, setShipTo] = useState('')
  const [note, setNote] = useState('')
  const [lines, setLines] = useState<OrderLineInput[]>([emptyOrderLine()])
  const [version, setVersion] = useState(0)
  const [loaded, setLoaded] = useState(orderID === 0)
  const [saveError, setSaveError] = useState<unknown>(null)

  const { isLoading } = useQuery({
    queryKey: ['purchase-order', orderID, 'edit'],
    queryFn: async () => {
      const res = await purchaseApi.getOrder(orderID)
      const o = res.order
      setSupplierID(String(o.supplier_id))
      setOrderedOn(o.ordered_on)
      setDueOn(o.due_on)
      setShipTo(o.ship_to)
      setNote(o.note)
      setVersion(o.version)
      setLines((o.lines ?? []).map((l) => ({
        item_id: l.item_id, item_name: l.item_name, spec: l.spec, quantity_milli: l.quantity_milli,
        unit: l.unit, unit_price: l.unit_price, tax_rate: l.tax_rate,
        expense_category: l.expense_category, note: l.note,
        project_id: l.project_id ?? null, cost_category: l.cost_category ?? '',
      })))
      setLoaded(true)
      return res
    },
    enabled: orderID > 0,
  })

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
        supplier_id: Number(supplierID) || 0, ordered_on: orderedOn, due_on: dueOn,
        ship_to: shipTo, note, lines, version,
      }
      return orderID > 0 ? purchaseApi.updateOrder(orderID, body) : purchaseApi.createOrder(body)
    },
    onSuccess: (res) => {
      setSaveError(null)
      void qc.invalidateQueries({ queryKey: ['purchase-orders'] })
      void qc.invalidateQueries({ queryKey: ['purchase-order'] })
      feedback.succeed('保存しました。')
      navigate(`/purchase-orders/${res.order.id}`)
    },
    onError: setSaveError,
  })

  const setLine = (i: number, patch: Partial<OrderLineInput>) =>
    setLines((ls) => ls.map((l, j) => (i === j ? { ...l, ...patch } : l)))

  const pickItem = (i: number, itemID: string) => {
    const it = (items.data?.items ?? []).find((x) => String(x.id) === itemID)
    if (!it) {
      setLine(i, { item_id: null })
      return
    }
    setLine(i, { item_id: it.id, item_name: it.name, unit: it.unit, unit_price: it.unit_cost })
  }

  if (orderID > 0 && isLoading) return <Loading />
  if (!loaded) return <Loading />

  return (
    <div className="page">
      <header className="page-head">
        <h1>{orderID > 0 ? '発注を直す' : '発注を作る'}</h1>
      </header>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={saveError} />

      <Notice tone="info" title="在庫に入れるものは、品目を選んでください">
        <p className="mb-0">
          品目を選んだ行は、検収したときに<strong>その数だけ在庫が増えます</strong>。
          サービスや経費（保守費用・運賃など）は品目を選ばずに品名だけを書きます。在庫は動きません。
        </p>
      </Notice>

      <form onSubmit={(e) => { e.preventDefault(); save.mutate() }}>
        <div className="card">
          <div className="form-grid">
            <SelectField
              label="仕入先" required value={supplierID} onChange={setSupplierID}
              options={[{ value: '', label: '選んでください' },
                ...(suppliers.data?.items ?? []).map((s) => ({ value: String(s.id), label: s.name }))]}
              error={fieldError(saveError, 'supplier_id')}
            />
            <TextField label="発注日" required type="date" value={orderedOn} onChange={setOrderedOn}
              error={fieldError(saveError, 'ordered_on')} />
            <TextField label="希望納期" type="date" value={dueOn} onChange={setDueOn}
              error={fieldError(saveError, 'due_on')} />
            <TextField label="届け先" value={shipTo} onChange={setShipTo}
              hint="自社の住所と違うところへ届けてもらうときに書きます。" />
          </div>
        </div>

        <div className="card">
          <h2>注文する品物</h2>
          {fieldError(saveError, 'lines') && <p className="field-error">{fieldError(saveError, 'lines')}</p>}
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>品目（在庫）</th><th>品名</th><th>仕様</th>
                  <th className="num">数量</th><th>単位</th><th className="num">単価</th><th>税率</th>
                  {useCostLink && <><th>案件</th><th>原価の区分</th></>}
                  <th className="num">金額</th><th></th>
                </tr>
              </thead>
              <tbody>
                {lines.map((l, i) => (
                  <tr key={i}>
                    <td>
                      <select value={l.item_id ? String(l.item_id) : ''} onChange={(e) => pickItem(i, e.target.value)}
                        aria-label={`${i + 1} 行目の品目`}>
                        <option value="">（在庫にしない）</option>
                        {(items.data?.items ?? []).filter((x) => x.is_active).map((x) => (
                          <option key={x.id} value={x.id}>{x.code}　{x.name}</option>
                        ))}
                      </select>
                    </td>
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
                        aria-label={`${i + 1} 行目の数量`}
                        value={l.quantity_milli / 1000}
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
                    {useCostLink && (
                      <>
                        <td>
                          <select
                            value={l.project_id ? String(l.project_id) : ''}
                            aria-label={`${i + 1} 行目の案件`}
                            title="どの案件のために買うかを記録します"
                            onChange={(e) => setLine(i, {
                              project_id: e.target.value ? Number(e.target.value) : null,
                              // 在庫の品物は、案件へ出したときに材料費へ入るので区分を持たない
                              cost_category: e.target.value && !l.item_id
                                ? (l.cost_category || 'material') : '',
                            })}
                          >
                            <option value="">（付けない）</option>
                            {(projects.data?.items ?? []).map((p) => (
                              <option key={p.id} value={p.id}>{p.project_no}　{p.name}</option>
                            ))}
                          </select>
                        </td>
                        <td>
                          <select
                            value={l.cost_category ?? ''} aria-label={`${i + 1} 行目の原価の区分`}
                            disabled={!l.project_id || Boolean(l.item_id)}
                            onChange={(e) => setLine(i, { cost_category: e.target.value })}
                          >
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
          <button type="button" className="btn" onClick={() => setLines((ls) => [...ls, emptyOrderLine()])}>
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
          <p className="text-sm text-weak">
            消費税は保存したときに、会社の設定（端数処理）で税率ごとに計算し直します。
          </p>
        </div>

        <div className="card">
          <TextAreaField label="備考（発注書に出ます）" value={note} onChange={setNote} rows={3} />
        </div>

        <div className="form-actions">
          <SaveButton busy={save.isPending}>保存する</SaveButton>
          <Link className="btn" to={orderID > 0 ? `/purchase-orders/${orderID}` : '/purchase-orders'}>やめる</Link>
        </div>
      </form>
    </div>
  )
}

/* ------------------------------------------------------------ 詳細 */

export function PurchaseOrderDetailPage() {
  const { id } = useParams()
  const orderID = Number(id)
  const navigate = useNavigate()
  const qc = useQueryClient()
  const feedback = useSaveFeedback()
  const [reason, setReason] = useState('')
  const [showCancel, setShowCancel] = useState(false)
  const [actionError, setActionError] = useState<unknown>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['purchase-order', orderID],
    queryFn: () => purchaseApi.getOrder(orderID),
    enabled: Number.isFinite(orderID),
  })

  const act = useMutation({
    mutationFn: (body: { action: string; reason?: string; comment?: string }) =>
      purchaseApi.orderAction(orderID, body),
    onSuccess: (_res, body) => {
      setActionError(null)
      setShowCancel(false)
      void qc.invalidateQueries({ queryKey: ['purchase-order', orderID] })
      void qc.invalidateQueries({ queryKey: ['purchase-orders'] })
      const msg: Record<string, string> = {
        submit: '承認を申請しました。承認が終わると発注書を出せます。',
        approve: '承認済みにしました。発注書を出せます。',
        issue: '発注書を出しました。印刷して仕入先へお渡しください。',
        cancel: '発注を取り消しました。',
        close: '発注を完了にしました。残りは締めました。',
      }
      feedback.succeed(msg[body.action] ?? '処理しました。')
    },
    onError: setActionError,
  })

  const del = useMutation({
    mutationFn: () => purchaseApi.deleteOrder(orderID),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['purchase-orders'] })
      navigate('/purchase-orders')
    },
    onError: setActionError,
  })

  if (isLoading) return <Loading />
  if (error) return <div className="page"><ErrorBox error={error} /></div>
  const o = data?.order
  if (!o) return null
  // 案件を付けた行があるときだけ、案件の列を出す。**発注書には刷らない**（社内の情報のため）
  const hasProject = (o.lines ?? []).some((l) => l.project_id)

  const canEdit = o.status === 'draft'
  const canSubmit = o.status === 'draft' && o.approval_required
  const canApprove = o.status === 'draft' && !o.approval_required
  const canIssue = o.status === 'approved' || o.status === 'issued'
  const canReceive = o.status === 'approved' || o.status === 'issued'
  const canCancel = o.status !== 'cancelled' && o.status !== 'closed'

  return (
    <div className="page">
      <header className="page-head no-print">
        <h1>発注 {o.order_no}</h1>
        <div className="head-actions">
          {canEdit && <Link className="btn" to={`/purchase-orders/${o.id}/edit`}>直す</Link>}
          {canReceive && (
            <Link className="btn btn-primary" to={`/goods-receipts/new?order=${o.id}`}>入荷を登録する</Link>
          )}
        </div>
      </header>

      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={actionError} />

      {o.source_order_id && (
        <div className="card no-print">
          <h2>元になった受注</h2>
          <p className="mb-0">
            <GuardedLink to={`/orders/${o.source_order_id}`}>{o.source_order_no}</GuardedLink>
            　{o.source_order_subject}
          </p>
          <p className="text-sm text-weak">
            この発注は、その受注から作りました。受注をあとから直しても、この発注は変わりません。
          </p>
        </div>
      )}

      <div className="card no-print">
        <h2>いまの状態</h2>
        <p>
          <StatusBadge status={TONE[o.status] ?? 'gray'} label={o.status_label} />
          {o.issued_at && <span className="text-sm text-weak">　発注書を出した日時：{formatDateTime(o.issued_at)}（{o.issue_count} 回）</span>}
        </p>
        {o.status === 'cancelled' && (
          <Notice tone="warn" title="この発注は取り消されています">
            <p className="mb-0">理由：{o.cancel_reason}</p>
          </Notice>
        )}
        {o.approval && (
          <Notice tone="info" title={`承認：${o.approval.status_label}`}>
            <p className="mb-0">
              {o.approval.step_name && <>いまの段階：{o.approval.step_name}　</>}
              {o.approval.last_comment}
              　<Link to={`/approvals/${o.approval.request_id}`}>申請の画面を開く</Link>
            </p>
          </Notice>
        )}
        {o.status === 'draft' && o.approval_required && !o.approval && (
          <Notice tone="warn" title="承認が終わるまで発注書は出せません">
            <p className="mb-0">この会社は、発注に承認が要る設定です。「承認を申請する」を押してください。</p>
          </Notice>
        )}

        <div className="form-actions">
          {canSubmit && (
            <button type="button" className="btn btn-primary" disabled={act.isPending}
              onClick={() => act.mutate({ action: 'submit' })}>承認を申請する</button>
          )}
          {canApprove && (
            <button type="button" className="btn btn-primary" disabled={act.isPending}
              onClick={() => act.mutate({ action: 'approve' })}>承認済みにする</button>
          )}
          {canIssue && (
            <button type="button" className="btn btn-primary" disabled={act.isPending}
              onClick={() => act.mutate({ action: 'issue' })}>
              {o.status === 'issued' ? '発注書を出し直す' : '発注書を出す'}
            </button>
          )}
          {o.status === 'issued' && (
            <button type="button" className="btn" onClick={printCurrentPage}>発注書を印刷する（PDF）</button>
          )}
          {o.status === 'issued' && o.open_lines > 0 && (
            <button type="button" className="btn" disabled={act.isPending}
              onClick={() => act.mutate({ action: 'close', reason: '残りは来ないため締めた' })}>
              残りを締めて完了にする
            </button>
          )}
          {canCancel && (
            <button type="button" className="btn btn-danger" onClick={() => setShowCancel(true)}>取り消す</button>
          )}
          {canEdit && (
            <button type="button" className="btn btn-danger" disabled={del.isPending}
              onClick={() => del.mutate()}>消す</button>
          )}
        </div>

        {showCancel && (
          <div className="card">
            <TextField label="取り消す理由" required value={reason} onChange={setReason}
              error={fieldError(actionError, 'reason')} />
            <p className="text-sm text-weak">
              検収済みの入荷がある発注は取り消せません。その場合は、先に入荷の検収を取り消してください。
            </p>
            <div className="form-actions">
              <button type="button" className="btn btn-danger" disabled={act.isPending}
                onClick={() => act.mutate({ action: 'cancel', reason })}>取り消す</button>
              <button type="button" className="btn" onClick={() => setShowCancel(false)}>やめる</button>
            </div>
          </div>
        )}
      </div>

      {/* 発注書（印刷するとこの部分だけが出ます） */}
      <div className="card">
        <h2>発注書</h2>
        {o.status !== 'issued' && (
          <p className="text-sm text-weak no-print">
            まだ出していません。「発注書を出す」を押してから印刷してください。
          </p>
        )}
        <PrintMeta />
        <div className="two-col">
          <table className="kv">
            <tbody>
              <tr>
                <th>宛先</th>
                <td>
                  <div>{o.supplier_name} 御中</div>
                  {o.supplier_info && (
                    <>
                      {o.supplier_info.postal_code && <div className="text-sm">〒{o.supplier_info.postal_code}</div>}
                      <div className="text-sm">{[o.supplier_info.address1, o.supplier_info.address2].filter(Boolean).join(' ')}</div>
                      {o.supplier_info.contact_department && <div className="text-sm">{o.supplier_info.contact_department} ご担当者様</div>}
                    </>
                  )}
                </td>
              </tr>
              <tr><th>発注番号</th><td>{o.order_no}</td></tr>
              <tr><th>発注日</th><td>{formatDate(o.ordered_on)}</td></tr>
              <tr><th>希望納期</th><td>{o.due_on ? formatDate(o.due_on) : '—'}</td></tr>
              {o.ship_to && <tr><th>届け先</th><td>{o.ship_to}</td></tr>}
            </tbody>
          </table>
          <table className="kv">
            <tbody>
              <tr>
                <th>発注者</th>
                <td>
                  <div>{o.issuer?.name}</div>
                  {o.issuer?.postal_code && <div className="text-sm">〒{o.issuer.postal_code}</div>}
                  {o.issuer?.address && <div className="text-sm">{o.issuer.address}</div>}
                  {o.issuer?.phone && <div className="text-sm">TEL {o.issuer.phone}</div>}
                </td>
              </tr>
              <tr><th>登録番号</th><td>{o.issuer?.reg_no || <span className="text-weak">（未設定）</span>}</td></tr>
              <tr><th>自社の担当者</th><td>{o.staff_name || '—'}</td></tr>
            </tbody>
          </table>
        </div>

        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th className="col-no">No.</th><th>品名・仕様</th><th className="num">数量</th><th>単位</th>
                <th className="num">単価</th><th>税率</th><th className="num">金額</th>
                {hasProject && <><th className="no-print">案件</th><th className="no-print">原価の区分</th></>}
                <th className="no-print">検収済み</th><th className="no-print">未入荷残</th>
              </tr>
            </thead>
            <tbody>
              {(o.lines ?? []).map((l) => (
                <tr key={l.id}>
                  <td className="col-no">{l.line_no}</td>
                  <td>
                    <div>{l.item_name}</div>
                    {(l.spec || l.note) && <div className="text-sm text-weak">{[l.spec, l.note].filter(Boolean).join('　')}</div>}
                    {!l.item_id && <div className="text-sm text-weak no-print">（在庫を動かしません）</div>}
                  </td>
                  <td className="num">{milli(l.quantity_milli)}</td>
                  <td>{l.unit}</td>
                  <td className="num">{formatYen(l.unit_price)}</td>
                  <td>{l.tax_rate}%</td>
                  <td className="num">{formatYen(l.amount)}</td>
                  {hasProject && (
                    <>
                      <td className="no-print">
                        {l.project_id
                          ? <Link to={`/projects/${l.project_id}`}>{l.project_name}</Link>
                          : <span className="text-weak">—</span>}
                      </td>
                      <td className="no-print">
                        {costCategoryLabel(l.cost_category) || <span className="text-weak">—</span>}
                      </td>
                    </>
                  )}
                  <td className="num no-print">{milli(l.accepted_milli)}</td>
                  <td className="num no-print">
                    {l.remaining_milli > 0
                      ? <Badge tone="orange">{milli(l.remaining_milli)}</Badge>
                      : <span className="text-weak">—</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>

        <div className="doc-summary">
          <p className="text-sm text-weak" style={{ flex: 1 }}>
            上記のとおり発注いたします。ご手配のほどよろしくお願いいたします。
          </p>
          <div className="totals-box">
            <table>
              <tbody>
                <tr><th>小計</th><td>{formatYen(o.subtotal)}</td></tr>
                <tr><th>消費税</th><td>{formatYen(o.tax_total)}</td></tr>
                <tr className="grand"><th>合計</th><td>{formatYen(o.total)}</td></tr>
              </tbody>
            </table>
          </div>
        </div>
        {o.note && <p className="text-sm" style={{ whiteSpace: 'pre-wrap' }}>備考：{o.note}</p>}
      </div>

      {(o.receipts ?? []).length > 0 && (
        <div className="card no-print">
          <h2>入荷・検収</h2>
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>入荷番号</th><th>入荷日</th><th>状態</th><th className="num">明細</th></tr></thead>
              <tbody>
                {(o.receipts ?? []).map((r) => (
                  <tr key={r.id}>
                    <td className="nowrap"><Link to={`/goods-receipts/${r.id}`}>{r.receipt_no}</Link></td>
                    <td className="nowrap">{formatDate(r.received_on)}</td>
                    <td><StatusBadge status={r.status === 'confirmed' ? 'green' : r.status === 'cancelled' ? 'red' : 'gray'} label={r.status_label} /></td>
                    <td className="num">{r.line_count}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {(o.purchases ?? []).length > 0 && (
        <div className="card no-print">
          <h2>この発注から起こした仕入</h2>
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>仕入番号</th><th>計上日</th><th>種類</th><th>状態</th><th className="num">金額</th></tr></thead>
              <tbody>
                {(o.purchases ?? []).map((p) => (
                  <tr key={p.id}>
                    <td className="nowrap"><Link to={`/purchases/${p.id}`}>{p.purchase_no}</Link></td>
                    <td className="nowrap">{formatDate(p.purchased_on)}</td>
                    <td>{p.kind === 'return' ? '仕入返品' : '仕入'}</td>
                    <td><StatusBadge status={p.status === 'confirmed' ? 'green' : p.status === 'cancelled' ? 'red' : 'gray'} label={p.status_label} /></td>
                    <td className="num">{formatYen(p.total)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {(o.log ?? []).length > 0 && (
        <div className="card no-print">
          <h2>これまでの記録</h2>
          <ul className="list">
            {(o.log ?? []).map((g, i) => (
              <li key={i}>
                {formatDateTime(g.acted_at)}　{g.action_name}
                {g.acted_by && <span className="text-sm text-weak">（{g.acted_by}）</span>}
                {g.reason && <span className="text-sm">　{g.reason}</span>}
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  )
}
