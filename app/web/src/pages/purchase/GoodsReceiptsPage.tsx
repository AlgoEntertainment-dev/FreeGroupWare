/**
 * 入荷・検収。2026-09-25 の持ち主の指示。
 *
 * **届いた量と、受け取ってよい量は別。**不良や員数違いを引いた「検収した量」だけが、
 * 在庫に入り、仕入に載ります。
 *
 * **検収すると在庫が動きます。**同じ検収で在庫が二重に増えることはありません
 * （入荷明細 1 行につき在庫の増減は 1 回だけ、と決めてあります）。
 * 取り消したときは「逆の記録」で戻します（元の記録は残ります）。
 */
import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { milli, purchaseApi, toMilli } from '../../api/purchase'
import type { ReceiptLineInput } from '../../api/purchase'
import { todayISO } from '../../api/sales'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, StatusBadge, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'

const TONE: Record<string, string> = { draft: 'gray', confirmed: 'green', cancelled: 'red' }

/* ------------------------------------------------------------ 一覧 */

export function GoodsReceiptsPage() {
  const [status, setStatus] = useState('')
  const [keyword, setKeyword] = useState('')
  const { data, isLoading, error } = useQuery({
    queryKey: ['goods-receipts', { status, keyword }],
    queryFn: () => purchaseApi.listReceipts({ status: status || undefined, q: keyword || undefined }),
  })
  const items = data?.items ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>入荷・検収</h1>
        <Link className="btn btn-primary" to="/purchase-orders?open=1">発注から入荷を登録する</Link>
      </header>

      <p className="text-sm text-weak">
        届いた品物を記録し、数を確かめて「検収する」を押すと在庫に入ります。
        傷や員数違いがあるときは、<strong>受け取る量を減らして</strong>登録してください。
      </p>

      <div className="filters">
        <SelectField label="状態" value={status} onChange={setStatus} options={[
          { value: '', label: 'すべて' }, { value: 'draft', label: '入力中' },
          { value: 'confirmed', label: '検収済み' }, { value: 'cancelled', label: '取消' },
        ]} />
        <TextField label="入荷番号・発注番号・仕入先でさがす" value={keyword} onChange={setKeyword} />
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}
      {!isLoading && items.length === 0 && (
        <EmptyState
          title="入荷がありません"
          hint="発注の画面から「入荷を登録する」を押すと、頼んだ品物の一覧から入荷を作れます。"
          action={<Link className="btn btn-primary" to="/purchase-orders?open=1">まだ届いていない発注を見る</Link>}
        />
      )}

      {items.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr><th>入荷番号</th><th>入荷日</th><th>仕入先</th><th>発注番号</th><th>状態</th><th>仕入</th></tr>
            </thead>
            <tbody>
              {items.map((g) => (
                <tr key={g.id}>
                  <td className="nowrap"><Link to={`/goods-receipts/${g.id}`}>{g.receipt_no}</Link></td>
                  <td className="nowrap">{formatDate(g.received_on)}</td>
                  <td>{g.supplier_name}</td>
                  <td className="nowrap"><Link to={`/purchase-orders/${g.purchase_order_id}`}>{g.order_no}</Link></td>
                  <td><StatusBadge status={TONE[g.status] ?? 'gray'} label={g.status_label} /></td>
                  <td>
                    {g.purchase_id > 0
                      ? <Link to={`/purchases/${g.purchase_id}`}>{g.purchase_no}</Link>
                      : <span className="text-weak">—</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ 登録・変更 */

type Row = ReceiptLineInput & {
  itemName: string
  spec: string
  unit: string
  orderedMilli: number
  alreadyMilli: number
}

export function GoodsReceiptEditPage() {
  const { id } = useParams()
  const receiptID = id && id !== 'new' ? Number(id) : 0
  const [params] = useSearchParams()
  const orderFromQuery = Number(params.get('order') ?? 0)
  const navigate = useNavigate()
  const qc = useQueryClient()
  const feedback = useSaveFeedback()

  const [orderID, setOrderID] = useState(orderFromQuery)
  const [receivedOn, setReceivedOn] = useState(todayISO)
  const [note, setNote] = useState('')
  const [rows, setRows] = useState<Row[]>([])
  const [version, setVersion] = useState(0)
  const [saveError, setSaveError] = useState<unknown>(null)

  // 新しく作るとき: 発注から「まだ届いていない量」を引いて行を並べる
  const order = useQuery({
    queryKey: ['purchase-order', orderID, 'for-receipt'],
    queryFn: () => purchaseApi.getOrder(orderID),
    enabled: receiptID === 0 && orderID > 0,
  })
  // 直すとき: 保存した入荷を読む
  const receipt = useQuery({
    queryKey: ['goods-receipt', receiptID, 'edit'],
    queryFn: () => purchaseApi.getReceipt(receiptID),
    enabled: receiptID > 0,
  })

  useEffect(() => {
    const o = order.data?.order
    if (receiptID !== 0 || !o) return
    setRows((o.lines ?? []).map((l) => ({
      purchase_order_line_id: l.id,
      received_milli: l.remaining_milli,
      accepted_milli: l.remaining_milli,
      reject_reason: '', note: '',
      itemName: l.item_name, spec: l.spec, unit: l.unit,
      orderedMilli: l.quantity_milli, alreadyMilli: l.accepted_milli,
    })).filter((r) => r.orderedMilli > r.alreadyMilli))
  }, [order.data, receiptID])

  useEffect(() => {
    const g = receipt.data?.receipt
    if (!g) return
    setOrderID(g.purchase_order_id)
    setReceivedOn(g.received_on)
    setNote(g.note)
    setVersion(g.version)
    setRows((g.lines ?? []).map((l) => ({
      purchase_order_line_id: l.purchase_order_line_id,
      received_milli: l.received_milli, accepted_milli: l.accepted_milli,
      reject_reason: l.reject_reason, note: l.note,
      itemName: l.item_name, spec: l.spec, unit: l.unit,
      orderedMilli: l.ordered_milli, alreadyMilli: l.already_milli,
    })))
  }, [receipt.data])

  const save = useMutation({
    mutationFn: () => {
      const body = {
        purchase_order_id: orderID, received_on: receivedOn, note, version,
        lines: rows.map((r) => ({
          purchase_order_line_id: r.purchase_order_line_id,
          received_milli: r.received_milli, accepted_milli: r.accepted_milli,
          reject_reason: r.reject_reason, note: r.note,
        })),
      }
      return receiptID > 0 ? purchaseApi.updateReceipt(receiptID, body) : purchaseApi.createReceipt(body)
    },
    onSuccess: (res) => {
      setSaveError(null)
      void qc.invalidateQueries({ queryKey: ['goods-receipts'] })
      void qc.invalidateQueries({ queryKey: ['purchase-order'] })
      feedback.succeed('保存しました。数を確かめてから「検収する」を押してください。')
      navigate(`/goods-receipts/${res.receipt.id}`)
    },
    onError: setSaveError,
  })

  const setRow = (i: number, patch: Partial<Row>) =>
    setRows((rs) => rs.map((r, j) => (i === j ? { ...r, ...patch } : r)))

  if (receiptID === 0 && orderID === 0) {
    return (
      <div className="page">
        <header className="page-head"><h1>入荷を登録する</h1></header>
        <Notice tone="warn" title="どの発注の入荷かを選んでください">
          <p className="mb-0">
            発注の一覧から、届いた品物の発注を開いて「入荷を登録する」を押してください。
            　<Link to="/purchase-orders?open=1">まだ届いていない発注を見る</Link>
          </p>
        </Notice>
      </div>
    )
  }
  if (order.isLoading || receipt.isLoading) return <Loading />

  const header = receipt.data?.receipt ?? order.data?.order
  const supplierName = receipt.data?.receipt?.supplier_name ?? order.data?.order?.supplier_name ?? ''
  const orderNo = receipt.data?.receipt?.order_no ?? order.data?.order?.order_no ?? ''

  return (
    <div className="page">
      <header className="page-head">
        <h1>{receiptID > 0 ? '入荷を直す' : '入荷を登録する'}</h1>
      </header>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={saveError} />
      {!header && <ErrorBox error={order.error ?? receipt.error} />}

      <Notice tone="info" title="届いた量と、受け取る量を分けて入れます">
        <p className="mb-0">
          傷んでいた・数が足りないときは、<strong>「受け取る量」を減らして</strong>理由を書いてください。
          在庫に入るのも、仕入に載るのも<strong>受け取る量</strong>です。残りは未入荷として発注に残ります。
        </p>
      </Notice>

      <form onSubmit={(e) => { e.preventDefault(); save.mutate() }}>
        <div className="card">
          <table className="kv">
            <tbody>
              <tr><th>発注</th><td><Link to={`/purchase-orders/${orderID}`}>{orderNo}</Link></td></tr>
              <tr><th>仕入先</th><td>{supplierName}</td></tr>
            </tbody>
          </table>
          <div className="form-grid">
            <TextField label="入荷日" required type="date" value={receivedOn} onChange={setReceivedOn}
              error={fieldError(saveError, 'received_on')} />
          </div>
        </div>

        <div className="card">
          <h2>届いた品物</h2>
          {fieldError(saveError, 'lines') && <p className="field-error">{fieldError(saveError, 'lines')}</p>}
          {rows.length === 0 && (
            <EmptyState title="まだ届いていない品物がありません" hint="この発注はすべて検収が終わっています。" />
          )}
          {rows.length > 0 && (
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th>品名・仕様</th><th className="num">頼んだ量</th><th className="num">検収済み</th>
                    <th className="num">残り</th><th className="num">届いた量</th><th className="num">受け取る量</th>
                    <th>受け取らない理由</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((r, i) => {
                    const remaining = r.orderedMilli - r.alreadyMilli
                    const over = r.accepted_milli > remaining
                    return (
                      <tr key={r.purchase_order_line_id}>
                        <td>
                          <div>{r.itemName}</div>
                          {r.spec && <div className="text-sm text-weak">{r.spec}</div>}
                        </td>
                        <td className="num">{milli(r.orderedMilli)} {r.unit}</td>
                        <td className="num">{milli(r.alreadyMilli)}</td>
                        <td className="num">{milli(remaining)}</td>
                        <td className="num">
                          <input type="number" step="0.001" className="num" style={{ width: '6rem' }}
                            aria-label={`${r.itemName}の届いた量`} value={r.received_milli / 1000}
                            onChange={(e) => setRow(i, { received_milli: toMilli(e.target.value) })} />
                        </td>
                        <td className="num">
                          <input type="number" step="0.001" className="num" style={{ width: '6rem' }}
                            aria-label={`${r.itemName}の受け取る量`} value={r.accepted_milli / 1000}
                            onChange={(e) => setRow(i, { accepted_milli: toMilli(e.target.value) })} />
                          {over && <div className="field-error">頼んだ残りを超えています</div>}
                        </td>
                        <td>
                          <input value={r.reject_reason} aria-label={`${r.itemName}の受け取らない理由`}
                            disabled={r.accepted_milli >= r.received_milli}
                            placeholder={r.accepted_milli < r.received_milli ? '例: 2 個が破損' : ''}
                            onChange={(e) => setRow(i, { reject_reason: e.target.value })} />
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )}
        </div>

        <div className="card">
          <TextAreaField label="メモ" value={note} onChange={setNote} rows={3} />
        </div>

        <div className="form-actions">
          <SaveButton busy={save.isPending} disabled={rows.length === 0}>保存する</SaveButton>
          <Link className="btn" to={receiptID > 0 ? `/goods-receipts/${receiptID}` : `/purchase-orders/${orderID}`}>
            やめる
          </Link>
        </div>
      </form>
    </div>
  )
}

/* ------------------------------------------------------------ 詳細 */

export function GoodsReceiptDetailPage() {
  const { id } = useParams()
  const receiptID = Number(id)
  const qc = useQueryClient()
  const feedback = useSaveFeedback()
  const [reason, setReason] = useState('')
  const [showCancel, setShowCancel] = useState(false)
  const [actionError, setActionError] = useState<unknown>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['goods-receipt', receiptID],
    queryFn: () => purchaseApi.getReceipt(receiptID),
    enabled: Number.isFinite(receiptID),
  })
  const act = useMutation({
    mutationFn: (body: { action: string; reason?: string }) => purchaseApi.receiptAction(receiptID, body),
    onSuccess: (_res, body) => {
      setActionError(null)
      setShowCancel(false)
      void qc.invalidateQueries({ queryKey: ['goods-receipt', receiptID] })
      void qc.invalidateQueries({ queryKey: ['goods-receipts'] })
      void qc.invalidateQueries({ queryKey: ['purchase-order'] })
      void qc.invalidateQueries({ queryKey: ['items'] })
      feedback.succeed(body.action === 'confirm'
        ? '検収しました。受け取った数だけ在庫に入りました。'
        : '検収を取り消しました。在庫は戻しました（記録は残っています）。')
    },
    onError: setActionError,
  })

  if (isLoading) return <Loading />
  if (error) return <div className="page"><ErrorBox error={error} /></div>
  const g = data?.receipt
  if (!g) return null

  return (
    <div className="page">
      <header className="page-head">
        <h1>入荷 {g.receipt_no}</h1>
        <div className="head-actions">
          {g.status === 'draft' && <Link className="btn" to={`/goods-receipts/${g.id}/edit`}>直す</Link>}
          {g.status === 'confirmed' && g.purchase_id === 0 && (
            <Link className="btn btn-primary" to={`/purchases/new?receipt=${g.id}`}>仕入を計上する</Link>
          )}
        </div>
      </header>

      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={actionError} />

      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>状態</th><td><StatusBadge status={TONE[g.status] ?? 'gray'} label={g.status_label} /></td></tr>
            <tr><th>発注</th><td><Link to={`/purchase-orders/${g.purchase_order_id}`}>{g.order_no}</Link></td></tr>
            <tr><th>仕入先</th><td><Link to={`/suppliers/${g.supplier_id}`}>{g.supplier_name}</Link></td></tr>
            <tr><th>入荷日</th><td>{formatDate(g.received_on)}</td></tr>
            {g.inspected_at && (
              <tr><th>検収した日時</th><td>{formatDateTime(g.inspected_at)}（{g.inspector_name}）</td></tr>
            )}
            {g.purchase_id > 0 && (
              <tr><th>仕入</th><td><Link to={`/purchases/${g.purchase_id}`}>{g.purchase_no}</Link></td></tr>
            )}
            {g.note && <tr><th>メモ</th><td style={{ whiteSpace: 'pre-wrap' }}>{g.note}</td></tr>}
          </tbody>
        </table>

        {g.status === 'cancelled' && (
          <Notice tone="warn" title="この入荷の検収は取り消されています">
            <p className="mb-0">理由：{g.cancel_reason}　在庫は戻しました（元の記録は残っています）。</p>
          </Notice>
        )}
        {g.status === 'draft' && (
          <Notice tone="info" title="まだ在庫に入っていません">
            <p className="mb-0">数を確かめてから「検収する」を押すと、受け取る量だけ在庫に入ります。</p>
          </Notice>
        )}

        <div className="form-actions">
          {g.status === 'draft' && (
            <button type="button" className="btn btn-primary" disabled={act.isPending}
              onClick={() => act.mutate({ action: 'confirm' })}>検収する（在庫に入れる）</button>
          )}
          {g.status === 'confirmed' && (
            <button type="button" className="btn btn-danger" onClick={() => setShowCancel(true)}>
              検収を取り消す
            </button>
          )}
        </div>

        {showCancel && (
          <div className="card">
            <TextField label="取り消す理由" required value={reason} onChange={setReason}
              error={fieldError(actionError, 'reason')} />
            <p className="text-sm text-weak">
              在庫は「逆の記録」で戻します。元の記録は残ります。
              仕入をすでに計上している入荷は、先に仕入を取り消してください。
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
        <h2>届いた品物</h2>
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>品名・仕様</th><th className="num">届いた量</th><th className="num">受け取った量</th>
                <th>受け取らなかった理由</th><th className="num">単価</th><th className="num">金額（目安）</th>
              </tr>
            </thead>
            <tbody>
              {(g.lines ?? []).map((l) => (
                <tr key={l.id}>
                  <td>
                    <div>{l.item_name}</div>
                    {l.spec && <div className="text-sm text-weak">{l.spec}</div>}
                    {!l.item_id && <div className="text-sm text-weak">（在庫を動かしません）</div>}
                  </td>
                  <td className="num">{milli(l.received_milli)} {l.unit}</td>
                  <td className="num">
                    {milli(l.accepted_milli)}
                    {l.accepted_milli < l.received_milli && <> <Badge tone="orange">減</Badge></>}
                  </td>
                  <td>{l.reject_reason || <span className="text-weak">—</span>}</td>
                  <td className="num">{formatYen(l.unit_price)}</td>
                  <td className="num">{formatYen(Math.round((l.unit_price * l.accepted_milli) / 1000))}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  )
}
