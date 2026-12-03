/**
 * 在庫の不足から発注の下書きを作る（2026-09-25 の持ち主の指示 §4-②。2026-09-26 に直した）。
 *
 * **作るのは下書きだけ。**承認や発注書は、これまでどおり画面から進めます。
 *
 * **下書きを「発注済み」とは書きません。**手配の状態を 4 つに分けています。
 *
 *   未手配         … どこにも手配していない
 *   下書きで手配中 … 発注の下書き・承認待ち（相手にはまだ出していません）
 *   発注済み       … 承認済み・発注書を出した（相手に頼んであります）
 *   入荷済み       … 検収まで終わった（在庫が足りています）
 *
 * **二重に頼みません。**下書きで押さえているぶんも足りない量から差し引きます。
 * 差し引いた行も一覧から消さず、どの発注で・いくつ押さえているかを出します。
 * 下書きを取り消す・数量を減らすと、必要な量がまた出てきます。
 */
import { useMemo, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { milli, purchaseApi, toMilli } from '../../api/purchase'
import type { PurchaseDraft, StockShortage } from '../../api/purchase'
import { todayISO } from '../../api/sales'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, TextField, fieldError, formatYen,
} from '../../components/ui'
import { SaveButton } from '../../components/form'

type Row = { checked: boolean; quantityMilli: number; supplierID: string }

/** 手配の状態の色 */
const STATE_TONE: Record<string, 'gray' | 'blue' | 'green' | 'orange'> = {
  none: 'orange', draft: 'blue', ordered: 'green', received: 'gray',
}

export function PurchaseFromStockPage() {
  const navigate = useNavigate()
  const [orderedOn, setOrderedOn] = useState(todayISO)
  const [dueOn, setDueOn] = useState('')
  const [showAll, setShowAll] = useState(false)
  const [rows, setRows] = useState<Record<number, Row>>({})
  const [made, setMade] = useState<PurchaseDraft[]>([])
  const [saveError, setSaveError] = useState<unknown>(null)

  const shortages = useQuery({
    queryKey: ['stock-shortages', showAll],
    queryFn: () => purchaseApi.stockShortages(showAll),
  })
  const suppliers = useQuery({
    queryKey: ['suppliers', 'choices'],
    queryFn: () => purchaseApi.listSuppliers({ active: '1' }),
    staleTime: 30_000,
  })
  const items = shortages.data?.items ?? []

  // 画面を開いたときの初期値（足りないぶんだけ・いつもの仕入先）。
  // **手配が足りている行は、はじめからチェックを入れません。**
  const rowOf = (it: StockShortage): Row => {
    const found = rows[it.item_id]
    if (found) return found
    return {
      checked: it.short_milli > 0 && Boolean(it.supplier_id),
      quantityMilli: it.suggest_milli,
      supplierID: it.supplier_id ? String(it.supplier_id) : '',
    }
  }
  const setRow = (itemID: number, patch: Partial<Row>) => {
    const it = items.find((x) => x.item_id === itemID)
    if (!it) return
    setRows((r) => ({ ...r, [itemID]: { ...rowOf(it), ...patch } }))
  }

  const chosen = useMemo(
    () => items.filter((it) => {
      const r = rowOf(it)
      return r.checked && r.supplierID && r.quantityMilli > 0
    }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [items, rows],
  )

  const create = useMutation({
    mutationFn: () => purchaseApi.createFromStock({
      ordered_on: orderedOn, due_on: dueOn || undefined,
      items: chosen.map((it) => {
        const r = rowOf(it)
        return {
          item_id: it.item_id, supplier_id: Number(r.supplierID),
          quantity_milli: r.quantityMilli,
        }
      }),
    }),
    onSuccess: (res) => {
      setSaveError(null)
      setMade(res.orders ?? [])
      setRows({})
      void shortages.refetch()
    },
    onError: setSaveError,
  })

  if (shortages.isLoading) return <Loading />

  const needAny = items.some((it) => it.short_milli > 0)

  return (
    <div className="page">
      <header className="page-head">
        <h1>在庫の不足から発注を作る</h1>
        <Link className="btn" to="/purchase-orders">発注の一覧へ</Link>
      </header>

      <ErrorBox error={shortages.error} />

      {made.length > 0 && (
        <div className="card">
          <h2>発注の下書きを作りました</h2>
          <Notice tone="info">
            まだ<strong>下書き</strong>です（相手にはまだ出していません）。
            中身を確かめて、いつもどおり承認・発注書へ進めてください。
          </Notice>
          <ul className="plain-list">
            {made.map((d) => (
              <li key={d.order_id}>
                <Link to={`/purchase-orders/${d.order_id}`}>{d.order_no}</Link>
                　{d.supplier_name}　{d.lines} 行　{formatYen(d.total)}
              </li>
            ))}
          </ul>
        </div>
      )}

      {items.length === 0 && (
        <EmptyState
          title="手配が足りないものはありません"
          hint="発注点を入れた品目のうち、使える量と手配中の量を足しても発注点に届かないものが、ここに出ます。"
          action={<Link className="btn" to="/inventory">在庫を見る</Link>}
        />
      )}

      {items.length > 0 && (
        <>
          <Notice tone="info">
            <strong>下書きで押さえているぶんも、足りない量から引いてあります。</strong>
            同じものを二重に頼むことはありません。どの発注で押さえているかは、右の「手配の状況」で分かります。
            下書きを取り消したり数量を減らしたりすると、必要な量がまた出てきます。
          </Notice>

          <div className="filters">
            <TextField label="発注日" type="date" required value={orderedOn} onChange={setOrderedOn}
              error={fieldError(saveError, 'ordered_on')} />
            <TextField label="希望納期" type="date" value={dueOn} onChange={setDueOn}
              error={fieldError(saveError, 'due_on')} />
            <label className="check">
              <input type="checkbox" checked={showAll} onChange={(e) => setShowAll(e.target.checked)} />
              足りているものも出す
            </label>
          </div>

          <ErrorBox error={saveError} />
          {fieldError(saveError, 'items') && <p className="field-error">{fieldError(saveError, 'items')}</p>}

          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th></th><th>品目</th><th>手配の状態</th>
                  <th className="num">使える量</th><th className="num">発注点</th>
                  <th className="num">下書きで手配中</th><th className="num">発注済み</th>
                  <th className="num">足りない量</th><th className="num">頼む量</th><th>仕入先</th>
                </tr>
              </thead>
              <tbody>
                {items.map((it) => {
                  const r = rowOf(it)
                  return (
                    <tr key={it.item_id}>
                      <td>
                        <input type="checkbox" checked={r.checked}
                          aria-label={`${it.name} を発注する`}
                          onChange={(e) => setRow(it.item_id, { checked: e.target.checked })} />
                      </td>
                      <td>
                        <div>{it.name}</div>
                        <div className="text-sm text-weak">{it.code}</div>
                        {it.reason && <div className="text-sm text-weak">{it.reason}</div>}
                      </td>
                      <td>
                        <Badge tone={STATE_TONE[it.state] ?? 'gray'}>{it.state_label}</Badge>
                        {(it.orders ?? []).length > 0 && (
                          <ul className="plain-list text-sm">
                            {(it.orders ?? []).map((o) => (
                              <li key={o.order_id}>
                                <Link to={`/purchase-orders/${o.order_id}`}>{o.order_no}</Link>
                                　{o.status_label}　{milli(o.remain_milli)} {it.unit}
                                {o.source_order_no && <>　（受注 {o.source_order_no} から）</>}
                              </li>
                            ))}
                          </ul>
                        )}
                      </td>
                      <td className="num">{milli(it.available_milli)} {it.unit}</td>
                      <td className="num">{milli(it.reorder_point_milli)} {it.unit}</td>
                      <td className="num">
                        {it.draft_milli > 0
                          ? <Badge tone="blue">{milli(it.draft_milli)} {it.unit}</Badge>
                          : <span className="text-weak">—</span>}
                      </td>
                      <td className="num">
                        {it.ordered_milli > 0
                          ? <Badge tone="green">{milli(it.ordered_milli)} {it.unit}</Badge>
                          : <span className="text-weak">—</span>}
                      </td>
                      <td className="num">
                        {it.short_milli > 0
                          ? <strong>{milli(it.short_milli)} {it.unit}</strong>
                          : <span className="text-weak">なし</span>}
                      </td>
                      <td className="num">
                        <input type="number" step="0.001" className="num" style={{ width: '6rem' }}
                          aria-label={`${it.name} の頼む量`} value={r.quantityMilli / 1000}
                          onChange={(e) => setRow(it.item_id, { quantityMilli: toMilli(e.target.value) })} />
                      </td>
                      <td>
                        <select value={r.supplierID} aria-label={`${it.name} の仕入先`}
                          onChange={(e) => setRow(it.item_id, { supplierID: e.target.value })}>
                          <option value="">（選んでください）</option>
                          {(suppliers.data?.items ?? []).map((sp) => (
                            <option key={sp.id} value={sp.id}>{sp.name}</option>
                          ))}
                        </select>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>

          {!needAny && (
            <Notice tone="ok">
              いま足りないものはありません。上に出ているのは、
              <strong>下書きや発注で押さえているもの</strong>です（どこで確保しているかを確かめられます）。
            </Notice>
          )}

          <div className="form-actions">
            <SaveButton busy={create.isPending} disabled={chosen.length === 0}
              onClick={() => create.mutate()}>
              {chosen.length > 0 ? `${chosen.length} 品目の発注の下書きを作る` : '発注の下書きを作る'}
            </SaveButton>
            <button type="button" className="btn" onClick={() => navigate('/inventory')}>やめる</button>
          </div>
          <p className="text-sm text-weak">
            仕入先ごとに 1 件ずつ、<strong>下書き</strong>ができます。中身を直してから承認へ進めてください。
          </p>
        </>
      )}
    </div>
  )
}
