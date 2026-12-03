/**
 * 受注から発注の下書きを作る（2026-09-25 の持ち主の指示 §4-③）。
 *
 * **作るのは下書きだけ。**承認や発注書は、これまでどおり画面から進めます。
 *
 * **売る値段は写しません。**買う値段は相手と決めるものなので、単価は入れ直してください。
 * 写すのは、品名・仕様・数量・単位だけです。
 *
 * **二重に頼みません。**明細ごとに、すでに発注した量を引いた残りまでしか作れません。
 */
import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { TAX_RATES, milli, purchaseApi, toMilli } from '../../api/purchase'
import { api } from '../../api/client'
import type { Item, Project } from '../../api/ops'
import { todayISO } from '../../api/sales'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, StatusBadge, TextField,
  fieldError, formatDate, formatYen,
} from '../../components/ui'
import { SaveButton } from '../../components/form'

type Row = {
  checked: boolean; quantityMilli: number; unitPrice: number; taxRate: number
  itemID: string; projectID: string
}

/** 手配の状態の色 */
const STATE_TONE: Record<string, 'gray' | 'blue' | 'green' | 'orange'> = {
  none: 'orange', draft: 'blue', ordered: 'green',
}

const TONE: Record<string, string> = {
  draft: 'gray', pending: 'orange', approved: 'blue', issued: 'green', closed: 'gray', cancelled: 'red',
}

export function PurchaseFromSalesOrderPage() {
  const { id } = useParams()
  const salesOrderID = Number(id)
  const navigate = useNavigate()
  const [supplierID, setSupplierID] = useState('')
  const [orderedOn, setOrderedOn] = useState(todayISO)
  const [dueOn, setDueOn] = useState('')
  const [shipTo, setShipTo] = useState('')
  const [rows, setRows] = useState<Record<number, Row>>({})
  const [saveError, setSaveError] = useState<unknown>(null)

  const src = useQuery({
    queryKey: ['sales-order-purchase', salesOrderID],
    queryFn: () => purchaseApi.salesOrderForPurchase(salesOrderID),
    enabled: Number.isFinite(salesOrderID),
  })
  const suppliers = useQuery({
    queryKey: ['suppliers', 'choices'],
    queryFn: () => purchaseApi.listSuppliers({ active: '1' }),
    staleTime: 30_000,
  })
  // 在庫の品目と案件（どちらも任意。選ぶと在庫の側でも「手配中」として数えます）
  const stockItems = useQuery({
    queryKey: ['items', 'purchase'],
    queryFn: () => api.get<{ items: Item[] }>('/api/items'),
    staleTime: 30_000,
  })
  const projects = useQuery({
    queryKey: ['projects', 'for-purchase'],
    queryFn: () => api.get<{ items: Project[] }>('/api/projects'),
    staleTime: 30_000,
  })

  // 納期は受注の納期をはじめの値にする（あとから直せます）
  useEffect(() => {
    if (src.data?.due_on) setDueOn(src.data.due_on)
  }, [src.data?.due_on])

  const lines = src.data?.lines ?? []
  const rowOf = (lineID: number): Row => {
    const found = rows[lineID]
    if (found) return found
    const l = lines.find((x) => x.order_line_id === lineID)
    return {
      checked: false, quantityMilli: l?.remain_milli ?? 0, unitPrice: 0, taxRate: 10,
      itemID: '', projectID: '',
    }
  }
  const setRow = (lineID: number, patch: Partial<Row>) =>
    setRows((r) => ({ ...r, [lineID]: { ...rowOf(lineID), ...patch } }))

  const chosen = lines.filter((l) => l.remain_milli > 0 && rowOf(l.order_line_id).checked)

  const create = useMutation({
    mutationFn: () => purchaseApi.createFromSalesOrder(salesOrderID, {
      supplier_id: Number(supplierID) || 0, ordered_on: orderedOn,
      due_on: dueOn || undefined, ship_to: shipTo,
      lines: chosen.map((l) => {
        const r = rowOf(l.order_line_id)
        return {
          order_line_id: l.order_line_id, quantity_milli: r.quantityMilli,
          unit_price: r.unitPrice, tax_rate: r.taxRate,
          item_id: r.itemID ? Number(r.itemID) : null,
          project_id: r.projectID ? Number(r.projectID) : null,
        }
      }),
    }),
    onSuccess: (res) => navigate(`/purchase-orders/${res.order_id}`),
    onError: setSaveError,
  })

  if (src.isLoading) return <Loading />
  if (src.error) return <div className="page"><ErrorBox error={src.error} /></div>
  const so = src.data
  if (!so) return null

  const already = so.orders ?? []
  const allOrdered = lines.length > 0 && lines.every((l) => l.remain_milli <= 0)

  return (
    <div className="page">
      <header className="page-head">
        <h1>受注から発注を作る</h1>
        <Link className="btn" to={`/orders/${salesOrderID}`}>受注へ戻る</Link>
      </header>

      <div className="card">
        <table className="kv">
          <tbody>
            <tr><th>受注</th><td><Link to={`/orders/${salesOrderID}`}>{so.sales_order_no}</Link>　{so.subject}</td></tr>
            <tr><th>得意先</th><td>{so.customer_name}</td></tr>
            <tr><th>納期</th><td>{so.due_on ? formatDate(so.due_on) : '—'}</td></tr>
          </tbody>
        </table>
      </div>

      {already.length > 0 && (
        <div className="card">
          <h2>この受注から作った発注</h2>
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>発注番号</th><th>発注日</th><th>仕入先</th><th className="num">金額</th><th>状態</th></tr>
              </thead>
              <tbody>
                {already.map((o) => (
                  <tr key={o.order_id}>
                    <td className="nowrap"><Link to={`/purchase-orders/${o.order_id}`}>{o.order_no}</Link></td>
                    <td className="nowrap">{formatDate(o.ordered_on)}</td>
                    <td>{o.supplier_name}</td>
                    <td className="num">{formatYen(o.total)}</td>
                    <td><StatusBadge status={TONE[o.status] ?? 'gray'} label={o.status_label} /></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {so.cancelled && (
        <Notice tone="warn">この受注は取り消されています。ここから発注は作れません。</Notice>
      )}

      {!so.cancelled && allOrdered && (
        <EmptyState
          title="すべて手配しました"
          hint={'この受注の明細は、下書きも含めて全部手配しています（上の一覧で状態を確かめられます）。'
            + '下書きを取り消すと、その量はまた手配できるようになります。'
            + '数量を増やしたいときは、発注の画面から新しく作ってください。'}
          action={<Link className="btn" to="/purchase-orders/new">発注を作る</Link>}
        />
      )}

      {!so.cancelled && !allOrdered && (
        <>
          <Notice tone="info">
            <strong>売る値段は写しません。</strong>買う値段は相手と決めるものなので、単価を入れてください。
            下書きで押さえているぶんも差し引いてあるので、同じものを二重に頼むことはありません。
            在庫の品目を選ぶと、<strong>在庫の不足の一覧でも「手配中」として数えます</strong>
            （在庫の側から同じものをもう一度頼むことがなくなります）。
          </Notice>

          <div className="card">
            <div className="form-grid">
              <SelectField label="仕入先" required value={supplierID} onChange={setSupplierID}
                error={fieldError(saveError, 'supplier_id')}
                options={[{ value: '', label: '（選んでください）' },
                  ...(suppliers.data?.items ?? []).map((sp) => ({ value: String(sp.id), label: sp.name }))]} />
              <TextField label="発注日" type="date" required value={orderedOn} onChange={setOrderedOn}
                error={fieldError(saveError, 'ordered_on')} />
              <TextField label="希望納期" type="date" value={dueOn} onChange={setDueOn}
                error={fieldError(saveError, 'due_on')} />
              <TextField label="届け先" value={shipTo} onChange={setShipTo}
                hint="仕入先から得意先へ直接送ってもらうときに入れます。空なら自社です。" />
            </div>
          </div>

          <ErrorBox error={saveError} />
          {fieldError(saveError, 'lines') && <p className="field-error">{fieldError(saveError, 'lines')}</p>}

          <div className="card">
            <h2>発注する明細</h2>
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th></th><th>品名・仕様</th><th className="num">受注の数量</th>
                    <th>手配の状態</th>
                    <th className="num">下書きで手配中</th><th className="num">発注済み</th>
                    <th className="num">頼む量</th>
                    <th className="num">仕入の単価</th><th>税率</th>
                    <th>在庫の品目（任意）</th><th>案件（任意）</th>
                  </tr>
                </thead>
                <tbody>
                  {lines.map((l) => {
                    const r = rowOf(l.order_line_id)
                    const done = l.remain_milli <= 0
                    return (
                      <tr key={l.order_line_id}>
                        <td>
                          <input type="checkbox" checked={r.checked} disabled={done}
                            aria-label={`${l.item_name} を発注する`}
                            onChange={(e) => setRow(l.order_line_id, { checked: e.target.checked })} />
                        </td>
                        <td>
                          <div>{l.item_name}</div>
                          {l.spec && <div className="text-sm text-weak">{l.spec}</div>}
                        </td>
                        <td className="num">{milli(l.quantity_milli)} {l.unit}</td>
                        <td><Badge tone={STATE_TONE[l.state] ?? 'gray'}>{l.state_label}</Badge></td>
                        <td className="num">
                          {l.draft_milli > 0
                            ? <Badge tone="blue">{milli(l.draft_milli)} {l.unit}</Badge>
                            : <span className="text-weak">—</span>}
                        </td>
                        <td className="num">
                          {l.ordered_milli > 0
                            ? <Badge tone="green">{milli(l.ordered_milli)} {l.unit}</Badge>
                            : <span className="text-weak">—</span>}
                        </td>
                        <td className="num">
                          <input type="number" step="0.001" className="num" style={{ width: '6rem' }}
                            aria-label={`${l.item_name} の頼む量`} disabled={done}
                            value={r.quantityMilli / 1000}
                            onChange={(e) => setRow(l.order_line_id, { quantityMilli: toMilli(e.target.value) })} />
                        </td>
                        <td className="num">
                          <input type="number" className="num" style={{ width: '7rem' }}
                            aria-label={`${l.item_name} の仕入の単価`} disabled={done} value={r.unitPrice}
                            onChange={(e) => setRow(l.order_line_id, { unitPrice: Number(e.target.value) || 0 })} />
                        </td>
                        <td>
                          <select value={String(r.taxRate)} aria-label={`${l.item_name} の税率`} disabled={done}
                            onChange={(e) => setRow(l.order_line_id, { taxRate: Number(e.target.value) })}>
                            {TAX_RATES.map((t) => <option key={t.value} value={t.value}>{t.label}</option>)}
                          </select>
                        </td>
                        <td>
                          <select value={r.itemID} aria-label={`${l.item_name} の在庫の品目`} disabled={done}
                            onChange={(e) => setRow(l.order_line_id, { itemID: e.target.value })}>
                            <option value="">（在庫を通さない）</option>
                            {(stockItems.data?.items ?? []).map((x) => (
                              <option key={x.id} value={x.id}>{x.name}</option>
                            ))}
                          </select>
                        </td>
                        <td>
                          <select value={r.projectID} aria-label={`${l.item_name} の案件`} disabled={done}
                            onChange={(e) => setRow(l.order_line_id, { projectID: e.target.value })}>
                            <option value="">（付けない）</option>
                            {(projects.data?.items ?? []).map((pj) => (
                              <option key={pj.id} value={pj.id}>{pj.project_no}　{pj.name}</option>
                            ))}
                          </select>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          </div>

          <div className="form-actions">
            <SaveButton busy={create.isPending} disabled={chosen.length === 0}
              onClick={() => create.mutate()}>発注の下書きを作る</SaveButton>
            <button type="button" className="btn" onClick={() => navigate(`/orders/${salesOrderID}`)}>やめる</button>
          </div>
          <p className="text-sm text-weak">
            できるのは<strong>下書き</strong>です。中身を確かめてから、いつもどおり承認・発注書へ進めてください。
          </p>
        </>
      )}
    </div>
  )
}
