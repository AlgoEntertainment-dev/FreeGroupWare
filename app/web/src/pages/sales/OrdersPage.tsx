/** 受注と納品（分納）の一覧・登録・詳細。 */
import { useEffect, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, api, query } from '../../api/client'
import type { ListResponse } from '../../api/types'
import type { CustomerDetail, Delivery, DocAction, Order } from '../../api/sales'
import { formatQty, normalizeNumberInput, todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { purchaseApi } from '../../api/purchase'
import { useSession } from '../../app/SessionContext'
import {
  EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDate, formatYen,
} from '../../components/ui'
import {
  MoreDetails, SaveButton, SavedBanner, UnsavedDialog, useSaveFeedback, useUnsavedGuard,
} from '../../components/form'
import { AttachmentPanel } from '../../components/AttachmentPanel'
import { DocActivities } from '../../components/ActivityDocs'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { ExportButtons } from '../../components/ExportButtons'
import {
  ActionBar, CustomerSelect, DepartmentFilter, DepartmentSelect, DocStatusBadge, FlowStepper, FreezeLegacyDialog,
  IssuedDocument, LineEditor, LinesTable, Pager, ReasonDialog, SearchBox, StaffSelect, TotalsBox, deptText,
  downloadFile, emptyLine, lineErrors, lineFromDoc, linesToRequest, openDocument, useCalc, useFlash, useListParams,
  useNavigateAfterSave, withDepartment,
} from '../../components/sales'
import type { DepartmentValue, LineInput } from '../../components/sales'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import { DEPARTMENT_SORT_WORDS } from '../../components/listSort'
import type { SortDefs } from '../../components/listSort'

const ORDER_STATUSES = [
  { value: '', label: 'すべての状態' },
  { value: 'open', label: '受注済み（未納品）' },
  { value: 'delivering', label: '一部納品済み' },
  { value: 'delivered', label: '納品完了' },
  { value: 'closed', label: '完了' },
  { value: 'cancelled', label: '取消' },
]

/* ------------------------------------------------------------ 受注の一覧 */

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const ORDER_SORTS = {
  order_no: { label: '受注番号', kind: 'code' },
  ordered_on: { label: '受注日', kind: 'date' },
  customer: { label: 'お客様', kind: 'text' },
  subject: { label: '件名', kind: 'text' },
  total: { label: '合計（税込）', kind: 'number' },
  due_on: { label: '納期', kind: 'date' },
  department: { label: '担当部署', kind: 'text', words: DEPARTMENT_SORT_WORDS },
} satisfies SortDefs

const DELIVERY_SORTS = {
  delivery_no: { label: '納品番号', kind: 'code' },
  delivered_on: { label: '納品日', kind: 'date' },
  customer: { label: 'お客様', kind: 'text' },
  order_no: { label: '受注番号', kind: 'code' },
  subject: { label: '件名', kind: 'text' },
  total: { label: '合計（税込）', kind: 'number' },
  department: { label: '担当部署', kind: 'text', words: DEPARTMENT_SORT_WORDS },
} satisfies SortDefs

export function OrdersPage() {
  const session = useSession()
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)

  const q = list.get('q')
  const status = list.get('status')
  const open = list.get('open') === '1'
  const customerId = Number(list.get('customer_id') || 0)
  const dept = list.get('department_id')
  const page = list.page
  const perPage = 50
  // 並び順も一覧の条件として URL に持ち、一覧と「保存・印刷」で同じ並び順にする
  const sorter = listSorter(list, ORDER_SORTS)
  const filters = {
    q, status, open: open ? '1' : undefined, customer_id: customerId || undefined, department_id: dept, ...sorter.params,
  }

  const { data, isLoading, error } = useQuery({
    queryKey: ['orders', q, status, open, customerId, dept, sorter.params.sort, sorter.params.order, page],
    queryFn: () => api.get<ListResponse<Order>>(`/api/orders${query({ ...filters, page, per_page: perPage })}`),
  })
  const items = data?.items ?? []
  const filtered = Boolean(q || status || open || customerId || dept)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>受注</h1>
          <p className="page-description">
            受注ごとに、納品（分けて納める分納も）と請求の進み具合を確認できます。受注はふつう、確定した見積から作ります。
          </p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/orders/export${query(filters)}`} label="受注の一覧" />
        {session.can('sales.order:create') && (
          <Link to="/orders/new" className="btn">＋ 見積なしで受注を登録する</Link>
        )}
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />

      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="受注番号・件名・お客様で探す" />
          <select aria-label="状態で絞り込む" value={status} onChange={(e) => list.set({ status: e.target.value })}>
            {ORDER_STATUSES.map((s) => <option key={s.value} value={s.value}>{s.label}</option>)}
          </select>
          <DepartmentFilter perm="sales.order:read" value={dept} onChange={(v) => list.set({ department_id: v })} />
          <div className="checkbox-row mb-0">
            <input
              type="checkbox" id="orders-open" checked={open}
              onChange={(e) => list.set({ open: e.target.checked ? '1' : '' })}
            />
            <label htmlFor="orders-open" style={{ fontWeight: 400, marginBottom: 0 }}>納品がまだのものだけ</label>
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
          filtered ? (
            <EmptyState icon="🔍" title="条件に合う受注はありません" hint="条件を変えるか、消してください。" />
          ) : (
            <EmptyState
              icon="🤝"
              title="受注はまだありません"
              hint="見積を確定したあと、見積の画面の「受注にする」で作れます。明細を入力し直す必要はありません。"
              action={session.can('sales.quote:read') ? <Link to="/quotes" className="btn btn-save">見積の一覧へ</Link> : undefined}
            />
          )
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="order_no" />
                  <SortTh sorter={sorter} k="ordered_on" />
                  <SortTh sorter={sorter} k="customer" />
                  <SortTh sorter={sorter} k="subject" />
                  <SortTh sorter={sorter} k="total" className="num" />
                  <th>納品</th>
                  <th>状態</th>
                  <SortTh sorter={sorter} k="due_on" />
                  <SortTh sorter={sorter} k="department" />
                </tr>
              </thead>
              <tbody>
                {items.map((o) => (
                  <tr key={o.id}>
                    <td className="mono nowrap"><Link to={`/orders/${o.id}`}>{o.order_no}</Link></td>
                    <td className="nowrap">{formatDate(o.ordered_on)}</td>
                    <td>{o.customer_name}</td>
                    <td>{o.subject}</td>
                    <td className="num">{formatYen(o.total)}</td>
                    <td className="nowrap">
                      {o.delivery_hidden
                        ? <span className="text-sm text-weak" title="納品を見る権限がないため表示しません">—</span>
                        : <Progress percent={o.delivered_percent} />}
                    </td>
                    <td><DocStatusBadge status={o.status} label={o.status_label} /></td>
                    <td className="nowrap">{o.due_on ? formatDate(o.due_on) : '—'}</td>
                    <td className="text-sm nowrap">{deptText(o.department_name)}</td>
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

function Progress({ percent }: { percent: number }) {
  const p = Math.max(0, Math.min(100, percent))
  return (
    <span className="progress-wrap">
      <span className="progress" role="img" aria-label={`納品 ${p}%`}>
        <span style={{ width: `${p}%` }} />
      </span>
      <span className="text-sm">{p}%</span>
    </span>
  )
}

/* ------------------------------------------------------------ 受注の詳細 */

export function OrderDetailPage() {
  const { id } = useParams<{ id: string }>()
  const orderId = Number(id)
  const session = useSession()
  const queryClient = useQueryClient()
  const after = useNavigateAfterSave()
  const saved = useSaveFeedback()
  useFlash(saved)
  const [dialog, setDialog] = useState<'' | 'delivery' | 'cancel'>('')

  const { data: o, isLoading, error } = useQuery({
    queryKey: ['order', orderId],
    queryFn: () => api.get<Order>(`/api/orders/${orderId}`),
  })

  // この受注から起こした発注（購買を使っていない会社・見る権限の無い人には空で返ります）
  const purchases = useQuery({
    queryKey: ['order-purchase-orders', orderId],
    queryFn: () => purchaseApi.linkedPurchaseOrders(orderId),
    staleTime: 30_000,
  })

  const refresh = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['order', orderId] }),
    queryClient.invalidateQueries({ queryKey: ['orders'] }),
    queryClient.invalidateQueries({ queryKey: ['deliveries'] }),
    queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
  ])

  // 取消の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const cancelKey = useSubmitKey()
  const cancel = useMutation({
    mutationFn: (reason: string) => cancelKey.run((key) =>
      api.post(`/api/orders/${orderId}/cancel`, { reason, version: o?.version ?? 0, request_key: key })),
    onSuccess: async () => {
      setDialog('')
      saved.succeed('受注を取り消しました。')
      await refresh()
    },
  })

  const onAction = (a: DocAction) => {
    switch (a.key) {
      case 'add_delivery':
        setDialog('delivery')
        break
      case 'edit':
        after.go(`/orders/${orderId}/edit`)
        break
      case 'issue_ack':
        after.go(`/orders/${orderId}/acknowledgements/new`)
        break
      case 'cancel':
        setDialog('cancel')
        break
    }
  }

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!o) return null

  const deliveries = o.deliveries ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            受注 <span className="mono">{o.order_no}</span> <DocStatusBadge status={o.status} label={o.status_label} />
          </h1>
          <p className="page-description">{o.customer_name}　{o.subject}</p>
        </div>
        <div className="spacer" />
        <div className="doc-amount">{formatYen(o.total)}<span className="text-sm text-weak">（税込）</span></div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <FlowStepper stages={o.flow} />
      {o.status === 'cancelled' && (
        <Notice tone="warn" title="この受注は取り消されています">
          <p className="mb-0">理由：{o.cancel_reason || '（記録なし）'}</p>
        </Notice>
      )}

      <div className="card">
        <h2>次にできること</h2>
        <ActionBar actions={o.actions} onAction={onAction} busy={cancel.isPending} />
        {(o.actions ?? []).length === 0 && <p className="text-weak mb-0">この受注でできる操作はありません。</p>}
      </div>

      <div className="two-col">
        <div className="card">
          <h2>受注の内容</h2>
          <table className="kv">
            <tbody>
              <tr>
                <th>お客様</th>
                <td>
                  <GuardedLink to={`/customers/${o.customer_id}`}>{o.customer_name}</GuardedLink>
                  {o.contact_name && `　${o.contact_name} 様`}
                </td>
              </tr>
              <tr><th>件名</th><td>{o.subject}</td></tr>
              <tr><th>受注日</th><td>{formatDate(o.ordered_on)}</td></tr>
              <tr><th>納期</th><td>{o.due_on ? formatDate(o.due_on) : '—'}</td></tr>
              <tr>
                <th>元の見積</th>
                <td>
                  {o.source_quote_id
                    ? <GuardedLink to={`/quotes/${o.source_quote_id}`}>{o.source_quote_no}</GuardedLink>
                    : o.source_quote_hidden ? <span className="text-weak">見積から作成（見積を見る権限がないため、番号は表示しません）</span> : '見積なし'}
                </td>
              </tr>
              <tr><th>自社の担当者</th><td>{o.staff_name || '—'}</td></tr>
              <tr><th>担当部署（自社）</th><td>{deptText(o.department_name)}</td></tr>
              <tr>
                <th>納品の進み具合</th>
                <td>
                  {o.delivery_hidden
                    ? <span className="text-weak">納品を見る権限がないため表示しません</span>
                    : <><Progress percent={o.delivered_percent} />　納品済み {formatYen(o.delivered_amount)}（税抜）</>}
                </td>
              </tr>
              <tr>
                <th>請求済み</th>
                <td>{o.invoice_hidden ? <span className="text-weak">請求書を見る権限がないため表示しません</span> : <>{formatYen(o.invoiced_amount)}（税抜）</>}</td>
              </tr>
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>金額</h2>
          <TotalsBox
            subtotal={o.subtotal} discount={o.discount} taxRows={o.tax_rows}
            taxTotal={o.tax_total} total={o.total}
          />
        </div>
      </div>

      <div className="card">
        <h2>明細と納品の状況</h2>
        <LinesTable
          lines={o.lines}
          extra={[
            {
              header: '納品済み',
              cell: (l) => `${formatQty(l.delivered_milli ?? 0)} ${l.unit}`,
            },
            {
              header: '残り',
              cell: (l) => {
                const rest = l.quantity_milli - (l.delivered_milli ?? 0)
                return rest > 0 ? <strong>{formatQty(rest)} {l.unit}</strong> : <span className="text-weak">なし</span>
              },
            },
          ]}
        />
      </div>

      {purchases.data?.available && (
        <div className="card">
          <h2>仕入先への発注</h2>
          {(purchases.data.items ?? []).length === 0 ? (
            <p className="text-weak">
              この受注から発注を作っていません。仕入先へ頼むものがあれば、下のボタンから下書きを作れます。
            </p>
          ) : (
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr><th>発注番号</th><th>発注日</th><th>仕入先</th><th className="num">金額（税込）</th><th>状態</th></tr>
                </thead>
                <tbody>
                  {(purchases.data.items ?? []).map((po) => (
                    <tr key={po.order_id}>
                      <td className="mono nowrap">
                        <GuardedLink to={`/purchase-orders/${po.order_id}`}>{po.order_no}</GuardedLink>
                      </td>
                      <td className="nowrap">{formatDate(po.ordered_on)}</td>
                      <td>{po.supplier_name}</td>
                      <td className="num">{formatYen(po.total)}</td>
                      <td><DocStatusBadge status={po.status} label={po.status_label} /></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {o.status !== 'cancelled' && purchases.data.can_create && (
            <Link className="btn" to={`/orders/${orderId}/purchase`}>この受注から発注を作る</Link>
          )}
          {!purchases.data.can_create && (
            <p className="text-sm text-weak mb-0">
              「受注から発注の下書きを作る」の連携は、いま使わない設定です。
              すでに作った発注はそのまま残り、発注の画面から直せます。
            </p>
          )}
        </div>
      )}

      <div className="card">
        <h2>納品</h2>
        {o.delivery_hidden ? (
          <p className="text-weak mb-0">納品を見る権限がないため、納品の一覧は表示しません。</p>
        ) : deliveries.length === 0 ? (
          <p className="text-weak mb-0">まだ納品していません。「納品を登録する」から、今回納める数量を入力します。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>納品番号</th><th>納品日</th><th className="num">合計（税込）</th><th>状態</th><th>請求</th></tr>
              </thead>
              <tbody>
                {deliveries.map((d) => (
                  <tr key={d.id}>
                    <td className="mono nowrap"><GuardedLink to={`/deliveries/${d.id}`}>{d.delivery_no}</GuardedLink></td>
                    <td className="nowrap">{formatDate(d.delivered_on)}</td>
                    <td className="num">{formatYen(d.total)}</td>
                    <td><DocStatusBadge status={d.status} label={d.status_label} /></td>
                    <td>{d.status === 'cancelled' ? '—' : d.invoiced ? '請求済み' : '未請求'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card">
        <h2>受注書・注文請書</h2>
        {(o.acks ?? []).length === 0 ? (
          <p className="text-weak mb-0">
            まだ発行していません。「受注書・注文請書を発行する」から、決まった内容をお客様に渡せる帳票にできます。
          </p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>番号</th><th>種類</th><th>版</th><th>発行日</th><th className="num">合計（税込）</th><th>状態</th></tr>
              </thead>
              <tbody>
                {(o.acks ?? []).map((a) => (
                  <tr key={a.id}>
                    <td className="mono nowrap"><Link to={`/order-acks/${a.id}`}>{a.ack_no}</Link></td>
                    <td className="nowrap">{a.kind_label}</td>
                    <td className="nowrap">第{a.revision}版</td>
                    <td className="nowrap">{formatDate(a.issued_on)}</td>
                    <td className="num">{formatYen(a.total)}</td>
                    <td><DocStatusBadge status={a.status === 'issued' ? 'issued' : 'cancelled'} label={a.status_label} /></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {o.note && (
        <div className="card">
          <h2>備考</h2>
          <p className="mb-0" style={{ whiteSpace: 'pre-wrap' }}>{o.note}</p>
        </div>
      )}

      <div className="card">
        <AttachmentPanel ownerType="sales_order" ownerId={o.id} canEdit={session.can('sales.order:update')} />
        {/* 元になった営業の記録（連携。使わない会社では出ません） */}
        <DocActivities docType="order" docID={o.id} />
      </div>


      {dialog === 'delivery' && (
        <DeliveryDialog
          order={o}
          onClose={() => setDialog('')}
          onDone={async (deliveryId) => {
            setDialog('')
            await refresh()
            after.go(`/deliveries/${deliveryId}`, { saved: '納品を登録しました。納品書を印刷できます。' })
          }}
        />
      )}

      {dialog === 'cancel' && (
        <ReasonDialog
          title="この受注を取り消しますか？"
          message={<p>受注 {o.order_no} を取り消します。記録は残ります。取り消すと、この受注から納品・請求はできなくなります。</p>}
          label="取り消す理由"
          placeholder="例）お客様の都合でキャンセルになった"
          confirmLabel="受注を取り消す"
          busy={cancel.isPending}
          error={cancel.error}
          onCancel={() => setDialog('')}
          onConfirm={(reason) => cancel.mutate(reason)}
        />
      )}
    </>
  )
}

/** 今回納める数量を入力して納品を登録する（分納できる）。 */
function DeliveryDialog({ order, onClose, onDone }: {
  order: Order
  onClose: () => void
  onDone: (deliveryId: number) => void
}) {
  // 納品の登録の送信の識別子（api/submit.ts の決まり。押し直しても納品は 1 件だけ）
  const createKey = useSubmitKey()
  const lines = (order.lines ?? []).filter((l) => l.quantity_milli - (l.delivered_milli ?? 0) > 0)
  const remainOf = (l: { quantity_milli: number; delivered_milli?: number }) => l.quantity_milli - (l.delivered_milli ?? 0)
  const [qty, setQty] = useState<Record<number, string>>(
    () => Object.fromEntries(lines.map((l) => [l.id, formatQty(remainOf(l))])),
  )
  const [deliveredOn, setDeliveredOn] = useState(todayISO)
  const [note, setNote] = useState('')

  const create = useMutation({
    mutationFn: () => createKey.run((key) => api.post<{ id: number }>('/api/deliveries', {
      request_key: key, order_id: order.id, delivered_on: deliveredOn, note,
      lines: lines.map((l) => ({ order_line_id: l.id, quantity: normalizeNumberInput(qty[l.id] ?? '') })),
    })),
    onSuccess: (res) => onDone(res.id),
  })

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!create.isPending) onClose() }}>
      <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
        <h2>納品を登録する</h2>
        <p>
          今回お客様へ納める数量を入力してください。残りの数量より多くは納品できません。
          一部だけ納めて、残りはあとで納品する（分納）こともできます。
        </p>
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>品名</th>
                <th className="num">受注数量</th>
                <th className="num">納品済み</th>
                <th className="num">残り</th>
                <th style={{ width: 160 }}>今回納める数量</th>
              </tr>
            </thead>
            <tbody>
              {lines.map((l) => (
                <tr key={l.id}>
                  <td>{l.item_name}{l.spec && <div className="text-sm text-weak">{l.spec}</div>}</td>
                  <td className="num nowrap">{l.quantity_text} {l.unit}</td>
                  <td className="num nowrap">{formatQty(l.delivered_milli ?? 0)} {l.unit}</td>
                  <td className="num nowrap">{formatQty(remainOf(l))} {l.unit}</td>
                  <td>
                    <input
                      type="text" inputMode="decimal" aria-label={`${l.item_name} の今回納める数量`}
                      value={qty[l.id] ?? ''} onChange={(e) => setQty({ ...qty, [l.id]: e.target.value })}
                    />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <div className="btn-row" style={{ margin: '8px 0 16px' }}>
          <button
            type="button" className="btn btn-sm"
            onClick={() => setQty(Object.fromEntries(lines.map((l) => [l.id, formatQty(remainOf(l))])))}
          >
            残りをすべて入れる
          </button>
          <button type="button" className="btn btn-sm" onClick={() => setQty(Object.fromEntries(lines.map((l) => [l.id, '0'])))}>
            すべて 0 にする
          </button>
        </div>
        <div className="form-grid">
          <TextField
            label="納品日" type="date" required value={deliveredOn} onChange={setDeliveredOn}
            error={fieldError(create.error, 'delivered_on')}
          />
        </div>
        <TextAreaField label="納品書の備考（任意）" value={note} onChange={setNote} rows={2} />
        <ErrorBox error={create.error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={create.isPending}>キャンセル</button>
          <SaveButton type="button" busy={create.isPending} busyLabel="登録しています…" onClick={() => create.mutate()}>
            この数量で納品を登録する
          </SaveButton>
        </div>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------ 受注の登録・変更（見積なし） */

interface OrderForm {
  customer_id: number
  contact_id: number | null
  subject: string
  ordered_on: string
  due_on: string
  staff_employee_id: number | null
  /** 担当部署（自社）。undefined は、まだ選んでいない（新しく登録するとき） */
  department_id: DepartmentValue
  discount: string
  note: string
  lines: LineInput[]
  version: number
}

function orderSnapshot(f: OrderForm): string {
  return JSON.stringify([
    f.customer_id, f.contact_id, f.subject, f.ordered_on, f.due_on, f.staff_employee_id, f.discount, f.note,
    f.department_id === undefined ? 'auto' : f.department_id,
    f.lines.map((l) => [l.id, l.item_name, l.spec, l.quantity, l.unit, l.unit_price, l.tax_rate, l.note]),
  ])
}

export function OrderEditPage() {
  const { id } = useParams<{ id: string }>()
  return <OrderEditForm key={id ?? 'new'} />
}

function OrderEditForm() {
  const { id } = useParams<{ id: string }>()
  const isNew = !id
  const orderId = Number(id ?? 0)
  const session = useSession()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()
  const after = useNavigateAfterSave()
  // 登録の送信の識別子（api/submit.ts の決まり。通信が切れて押し直しても受注は 1 件だけ）
  const createKey = useSubmitKey()
  const [sentKeys, setSentKeys] = useState<string[]>([])
  const confirm = useConfirmPopup()

  const existing = useQuery({
    queryKey: ['order', orderId],
    queryFn: () => api.get<Order>(`/api/orders/${orderId}`),
    enabled: !isNew,
  })

  const [form, setForm] = useState<OrderForm | null>(null)
  const [baseline, setBaseline] = useState('')
  useEffect(() => {
    if (form) return
    if (isNew) {
      const f: OrderForm = {
        customer_id: Number(searchParams.get('customer_id') || 0), contact_id: null, subject: '',
        ordered_on: todayISO(), due_on: '', staff_employee_id: session.user?.employee_id ?? null,
        department_id: undefined, discount: '', note: '', lines: [emptyLine()], version: 0,
      }
      setForm(f)
      setBaseline(orderSnapshot(f))
    } else if (existing.data) {
      const o = existing.data
      const lines = (o.lines ?? []).map(lineFromDoc)
      const f: OrderForm = {
        customer_id: o.customer_id, contact_id: o.contact_id, subject: o.subject, ordered_on: o.ordered_on,
        due_on: o.due_on, staff_employee_id: o.staff_employee_id, department_id: o.department_id,
        discount: o.discount ? String(o.discount) : '', note: o.note, lines: lines.length > 0 ? lines : [emptyLine()],
        version: o.version,
      }
      setForm(f)
      setBaseline(orderSnapshot(f))
    }
  }, [isNew, existing.data, form, searchParams, session.user])

  const customerId = form?.customer_id ?? 0
  const customer = useQuery({
    queryKey: ['customer', customerId],
    queryFn: () => api.get<CustomerDetail>(`/api/customers/${customerId}`),
    enabled: customerId > 0,
  })
  const calc = useCalc(form?.lines ?? [], form?.discount ?? '')
  const dirty = form !== null && orderSnapshot(form) !== baseline
  const blocker = useUnsavedGuard(dirty && !after.leaving)

  const save = useMutation({
    mutationFn: (f: OrderForm) => {
      const { body, keys } = linesToRequest(f.lines)
      setSentKeys(keys)
      const payload = withDepartment({
        request_key: '', customer_id: f.customer_id, contact_id: f.contact_id,
        subject: f.subject, ordered_on: f.ordered_on, due_on: f.due_on, staff_employee_id: f.staff_employee_id,
        discount: normalizeNumberInput(f.discount), note: f.note, lines: body, version: f.version,
      }, f.department_id, existing.data?.department_id)
      return isNew
        ? createKey.run((key) => api.post<{ id: number }>('/api/orders', { ...payload, request_key: key }))
        : api.put<Order>(`/api/orders/${orderId}`, payload).then((o) => ({ id: o.id }))
    },
    onSuccess: async ({ id: savedId }) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['orders'] }),
        queryClient.invalidateQueries({ queryKey: ['order', savedId] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
      after.go(`/orders/${savedId}`, { saved: isNew ? '受注を登録しました。' : '受注の内容を更新しました。' })
    },
  })
  const rowErrors = lineErrors(save.error instanceof ApiError ? save.error.fields : undefined, sentKeys)

  if (!isNew && existing.isLoading) return <Loading />
  if (!isNew && existing.error) return <ErrorBox error={existing.error} />
  if (!form) return <Loading />
  if (!isNew && existing.data && ['cancelled', 'closed'].includes(existing.data.status)) {
    return (
      <Notice tone="warn" title="この受注は直せません">
        <p>取り消した受注・完了した受注は変更できません（現在: {existing.data.status_label}）。</p>
        <p className="mb-0"><Link to={`/orders/${orderId}`}>受注の画面に戻る</Link></p>
      </Notice>
    )
  }

  const set = (patch: Partial<OrderForm>) => setForm({ ...form, ...patch })
  // 新しく登録するとき、はじめに自動で選ぶ担当部署は「入力した内容」に数えない（何も入力していないのに未保存の確認が出ないように）
  const setDepartment = (v: DepartmentValue) => {
    const next = { ...form, department_id: v }
    if (form.department_id === undefined && orderSnapshot(form) === baseline) setBaseline(orderSnapshot(next))
    setForm(next)
  }
  const contacts = customer.data?.contacts ?? []
  const lockedIds = new Set((existing.data?.lines ?? []).filter((l) => (l.delivered_milli ?? 0) > 0).map((l) => l.id))
  const totals = calc?.totals
  const linesError = fieldError(save.error, 'lines')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>{isNew ? '受注を登録する（見積なし）' : `受注 ${existing.data?.order_no ?? ''} を直す`}</h1>
          <p className="page-description">
            {isNew
              ? '見積を作らずに受けた注文を登録します。見積がある場合は、見積の画面の「受注にする」を使うと入力が不要です。'
              : '納品済みの明細は、納品済みの数量より少なくできません。'}
          </p>
        </div>
      </div>

      <ErrorBox error={save.error} />

      <form
        onSubmit={(e) => {
          e.preventDefault()
          void (async () => {
            // 登録済みの受注を直すときは、保存の前に確かめる（新しく登録するときは、そのまま保存する）
            if (!isNew && !(await confirm({
              title: 'この内容で受注を更新しますか？',
              message: <p>受注 {existing.data?.order_no} を、入力した内容に更新します。納品の状況（未納品・一部納品済み・納品完了）は、明細の数量に合わせて決め直します。</p>,
              confirmLabel: 'この内容に更新する', variant: 'save',
            }))) return
            save.mutate(form)
          })()
        }}
      >
        <div className="card">
          <h2>宛先と件名</h2>
          <div className="form-grid">
            <CustomerSelect
              value={form.customer_id} required onChange={(v) => set({ customer_id: v, contact_id: null })}
              error={fieldError(save.error, 'customer_id')}
            />
            <SelectField
              label="先方の担当者" value={form.contact_id ? String(form.contact_id) : ''}
              onChange={(v) => set({ contact_id: v ? Number(v) : null })}
              options={[
                { value: '', label: contacts.length > 0 ? '（指定しない）' : '（担当者は登録されていません）' },
                ...contacts.map((c) => ({ value: String(c.id), label: [c.department, c.name].filter(Boolean).join('　') })),
              ]}
            />
            <TextField
              label="件名" required value={form.subject} onChange={(v) => set({ subject: v })}
              error={fieldError(save.error, 'subject')}
            />
            <TextField
              label="受注日" type="date" required value={form.ordered_on} onChange={(v) => set({ ordered_on: v })}
              error={fieldError(save.error, 'ordered_on')}
            />
            <TextField
              label="納期" type="date" value={form.due_on} onChange={(v) => set({ due_on: v })}
              error={fieldError(save.error, 'due_on')}
            />
            <DepartmentSelect
              perm={isNew ? 'sales.order:create' : 'sales.order:update'}
              value={form.department_id} onChange={setDepartment}
              currentName={existing.data?.department_name}
              error={fieldError(save.error, 'department_id')}
            />
          </div>
        </div>

        <div className="card">
          <h2>明細</h2>
          {linesError && <div className="field-error" role="alert">{linesError}</div>}
          <LineEditor lines={form.lines} onChange={(lines) => set({ lines })} calc={calc} errors={rowErrors} lockedIds={lockedIds} />
          <div className="doc-summary">
            <p className="text-sm text-weak" style={{ flex: 1, minWidth: 260 }}>
              値引きは、品名を「値引き」にして単価をマイナスにした行（例: 単価 -10000）で入力します。
              納品書・請求書にもそのまま引き継がれるので、売上の集計が食い違いません。
            </p>
            {totals && (
              <TotalsBox
                subtotal={totals.subtotal} discount={totals.discount} taxRows={totals.tax_rows}
                taxTotal={totals.tax_total} total={totals.total}
                caption="保存するときにサーバーでもう一度計算します。"
              />
            )}
          </div>
        </div>

        <div className="card">
          <h2>備考</h2>
          <TextAreaField label="備考" value={form.note} onChange={(v) => set({ note: v })} />
          <MoreDetails label="自社の担当者">
            <StaffSelect value={form.staff_employee_id} onChange={(v) => set({ staff_employee_id: v })} />
          </MoreDetails>
        </div>

        <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
          <Link to={isNew ? '/orders' : `/orders/${orderId}`} className="btn">やめる</Link>
          <SaveButton busy={save.isPending}>{isNew ? 'この内容で受注を登録する' : 'この内容に更新する'}</SaveButton>
        </div>
      </form>

      <UnsavedDialog blocker={blocker} />
    </>
  )
}

/* ------------------------------------------------------------ 納品の一覧 */

export function DeliveriesPage() {
  const session = useSession()
  const queryClient = useQueryClient()
  const after = useNavigateAfterSave()
  const list = useListParams()
  const q = list.get('q')
  const status = list.get('status')
  const customerId = Number(list.get('customer_id') || 0)
  const dept = list.get('department_id')
  const page = list.page
  const perPage = 50
  // 並び順も一覧の条件として URL に持ち、一覧と「保存・印刷」で同じ並び順にする
  const sorter = listSorter(list, DELIVERY_SORTS)
  const filters = { q, status, customer_id: customerId || undefined, department_id: dept, ...sorter.params }

  const { data, isLoading, error } = useQuery({
    queryKey: ['deliveries', q, status, customerId, dept, sorter.params.sort, sorter.params.order, page],
    queryFn: () => api.get<ListResponse<Delivery>>(`/api/deliveries${query({ ...filters, page, per_page: perPage })}`),
  })
  const items = data?.items ?? []
  const [adding, setAdding] = useState(false)
  // この一覧からも納品を登録できる（納品する受注を選ぶため、受注を見る権限も要る）
  const canAdd = session.can('sales.delivery:create') && session.can('sales.order:read')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>納品</h1>
          <p className="page-description">
            {canAdd
              ? '納品書の一覧です。「＋ 納品を登録する」で受注を選ぶか、受注の画面の「納品を登録する」から、今回納める数量を入れて登録します。'
              : '納品書の一覧です。納品は受注の画面の「納品を登録する」から行います。'}
          </p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/deliveries/export${query(filters)}`} label="納品の一覧" />
        {canAdd && <button type="button" className="btn btn-save" onClick={() => setAdding(true)}>＋ 納品を登録する</button>}
      </div>
      <ErrorBox error={error} />
      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="納品番号・受注番号・お客様で探す" />
          <select aria-label="状態で絞り込む" value={status} onChange={(e) => list.set({ status: e.target.value })}>
            <option value="">すべての状態</option>
            <option value="issued">納品済み</option>
            <option value="cancelled">取消</option>
          </select>
          <DepartmentFilter perm="sales.delivery:read" value={dept} onChange={(v) => list.set({ department_id: v })} />
        </div>
        <SortNote sorter={sorter} />
        {isLoading ? (
          <Loading />
        ) : items.length === 0 ? (
          <EmptyState
            icon="🚚" title={q || status || dept ? '条件に合う納品はありません' : '納品はまだありません'}
            hint={canAdd
              ? '「＋ 納品を登録する」で受注を選ぶと、今回納める数量を入れて登録できます。登録した納品書がここに並びます。'
              : '受注の画面で「納品を登録する」を押すと、ここに納品書が並びます。'}
          />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="delivery_no" /><SortTh sorter={sorter} k="delivered_on" />
                  <SortTh sorter={sorter} k="customer" /><SortTh sorter={sorter} k="order_no" /><SortTh sorter={sorter} k="subject" />
                  <SortTh sorter={sorter} k="total" className="num" /><th>請求</th><th>状態</th><SortTh sorter={sorter} k="department" />
                </tr>
              </thead>
              <tbody>
                {items.map((d) => (
                  <tr key={d.id}>
                    <td className="mono nowrap"><GuardedLink to={`/deliveries/${d.id}`}>{d.delivery_no}</GuardedLink></td>
                    <td className="nowrap">{formatDate(d.delivered_on)}</td>
                    <td>{d.customer_name}</td>
                    <td className="mono nowrap">{d.order_id ? <GuardedLink to={`/orders/${d.order_id}`}>{d.order_no}</GuardedLink> : '—'}</td>
                    <td>{d.subject}</td>
                    <td className="num">{formatYen(d.total)}</td>
                    <td>{d.status === 'cancelled' ? '—' : d.invoiced ? '請求済み' : '未請求'}</td>
                    <td><DocStatusBadge status={d.status} label={d.status_label} /></td>
                    <td className="text-sm nowrap">{deptText(d.department_name)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Pager page={page} perPage={perPage} total={data?.total ?? 0} onPage={(p) => list.set({ page: p })} />
      </div>
      {adding && (
        <DeliveryAddFlow
          onClose={() => setAdding(false)}
          onDone={async (deliveryId) => {
            setAdding(false)
            await Promise.all([
              queryClient.invalidateQueries({ queryKey: ['deliveries'] }),
              queryClient.invalidateQueries({ queryKey: ['orders'] }),
              queryClient.invalidateQueries({ queryKey: ['order'] }),
              queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
            ])
            after.go(`/deliveries/${deliveryId}`, { saved: '納品を登録しました。納品書を印刷できます。' })
          }}
        />
      )}
    </>
  )
}

/**
 * 納品の一覧から納品を登録する: 納品がまだの受注（一部だけ納めたものを含む）を選び、受注の画面と同じ「納品を登録する」を開く。
 * 選べる受注は、受注を見る権限の範囲（サーバーが決める）。
 */
function DeliveryAddFlow({ onClose, onDone }: { onClose: () => void; onDone: (deliveryId: number) => void }) {
  const [q, setQ] = useState('')
  const [orderId, setOrderId] = useState(0)
  const orders = useQuery({
    queryKey: ['orders', 'delivery-targets', q],
    queryFn: () => api.get<ListResponse<Order>>(`/api/orders${query({ q, open: '1', per_page: 50 })}`),
    enabled: orderId === 0,
  })
  const order = useQuery({
    queryKey: ['order', orderId],
    queryFn: () => api.get<Order>(`/api/orders/${orderId}`),
    enabled: orderId > 0,
  })
  if (orderId > 0 && order.data) {
    return <DeliveryDialog order={order.data} onClose={onClose} onDone={onDone} />
  }
  const items = orders.data?.items ?? []
  const total = orders.data?.total ?? 0
  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label="納品する受注を選ぶ" onClick={onClose}>
      <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
        <h2>納品する受注を選ぶ</h2>
        {orderId > 0 ? (order.error ? <ErrorBox error={order.error} /> : <Loading />) : (
          <>
            <p>納品がまだの受注（一部だけ納めたものを含む）です。選ぶと、今回納める数量を入れる画面になります。</p>
            <div className="toolbar">
              <SearchBox value={q} onSearch={setQ} placeholder="受注番号・件名・お客様で探す" />
            </div>
            <ErrorBox error={orders.error} />
            {orders.isLoading ? <Loading /> : items.length === 0 ? (
              <EmptyState
                icon="🤝" title={q ? '条件に合う受注はありません' : '納品がまだの受注はありません'}
                hint={q ? '条件を変えるか、消してください。' : '受注が入ると、ここから選べます。'}
              />
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead><tr><th>受注番号</th><th>お客様</th><th>件名</th><th>納期</th><th>納品</th><th></th></tr></thead>
                  <tbody>
                    {items.map((o) => (
                      <tr key={o.id}>
                        <td className="mono nowrap">{o.order_no}</td>
                        <td>{o.customer_name}</td>
                        <td>{o.subject}</td>
                        <td className="nowrap">{o.due_on ? formatDate(o.due_on) : '—'}</td>
                        <td className="nowrap">{o.delivery_hidden ? '—' : <Progress percent={o.delivered_percent} />}</td>
                        <td className="actions">
                          <button type="button" className="btn btn-sm btn-save" onClick={() => setOrderId(o.id)}>この受注を納品する</button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
            {total > items.length && (
              <p className="text-sm text-weak mb-0">ほかにも {total - items.length} 件あります。受注番号・お客様で探してください。</p>
            )}
          </>
        )}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>キャンセル</button>
        </div>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------ 納品の詳細 */

export function DeliveryDetailPage() {
  const { id } = useParams<{ id: string }>()
  const deliveryId = Number(id)
  const session = useSession()
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  useFlash(saved)
  const [cancelling, setCancelling] = useState(false)
  // この仕組みの前に登録した納品書を、いまの情報で固定する確認（管理者だけ）
  const [freezeOpen, setFreezeOpen] = useState(false)

  const { data: d, isLoading, error } = useQuery({
    queryKey: ['delivery', deliveryId],
    queryFn: () => api.get<Delivery>(`/api/deliveries/${deliveryId}`),
  })

  // 取消の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const cancelKey = useSubmitKey()
  const cancel = useMutation({
    mutationFn: (reason: string) => cancelKey.run((key) =>
      api.post(`/api/deliveries/${deliveryId}/cancel`, { reason, version: d?.version ?? 0, request_key: key })),
    onSuccess: async () => {
      setCancelling(false)
      saved.succeed('納品を取り消しました。受注の残り数量が元に戻りました。')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['delivery', deliveryId] }),
        queryClient.invalidateQueries({ queryKey: ['deliveries'] }),
        queryClient.invalidateQueries({ queryKey: ['orders'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
        d?.order_id ? queryClient.invalidateQueries({ queryKey: ['order', d.order_id] }) : Promise.resolve(),
      ])
    },
  })

  const onAction = (a: DocAction) => {
    switch (a.key) {
      case 'pdf':
        openDocument(`/api/deliveries/${deliveryId}/pdf`)
        break
      case 'excel':
        downloadFile(`/api/deliveries/${deliveryId}/xlsx`)
        break
      case 'cancel':
        setCancelling(true)
        break
    }
  }

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!d) return null

  const invoiceIds = d.invoice_ids ?? []
  const invoiceNos = d.invoice_nos ?? []

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            納品 <span className="mono">{d.delivery_no}</span> <DocStatusBadge status={d.status} label={d.status_label} />
          </h1>
          <p className="page-description">{d.customer_name}　{d.subject}</p>
        </div>
        <div className="spacer" />
        <div className="doc-amount">{formatYen(d.total)}<span className="text-sm text-weak">（税込）</span></div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      {d.status === 'cancelled' && (
        <Notice tone="warn" title="この納品は取り消されています">
          <p className="mb-0">理由：{d.cancel_reason || '（記録なし）'}</p>
        </Notice>
      )}

      <div className="card">
        <h2>次にできること</h2>
        <ActionBar actions={d.actions} onAction={onAction} busy={cancel.isPending} />
      </div>

      <div className="two-col">
        <div className="card">
          <h2>納品の内容</h2>
          <table className="kv">
            <tbody>
              <tr><th>お客様</th><td><GuardedLink to={`/customers/${d.customer_id}`}>{d.customer_name}</GuardedLink></td></tr>
              <tr>
                <th>受注</th>
                <td>{d.order_id ? <GuardedLink to={`/orders/${d.order_id}`}>{d.order_no}</GuardedLink> : '—'}</td>
              </tr>
              <tr><th>納品日</th><td>{formatDate(d.delivered_on)}</td></tr>
              <tr><th>担当部署（自社）</th><td>{deptText(d.department_name)}</td></tr>
              <tr>
                <th>請求</th>
                <td>
                  {invoiceIds.length === 0
                    ? (d.status === 'cancelled' ? '—' : 'まだ請求していません')
                    : invoiceIds.map((iid, i) => (
                      <span key={iid}>{i > 0 && '、'}<GuardedLink to={`/invoices/${iid}`}>{invoiceNos[i] ?? iid}</GuardedLink></span>
                    ))}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>金額</h2>
          <TotalsBox subtotal={d.subtotal} discount={0} taxRows={d.tax_rows} taxTotal={d.tax_total} total={d.total} />
        </div>
      </div>

      {/* 納品書は登録した時点で発行済み。登録の時点で固定した内容（PDF・Excel と同じ）を出す */}
      <IssuedDocument frozen={d.frozen} onFreeze={() => setFreezeOpen(true)} />

      <div className="card">
        <h2>納品した明細</h2>
        <LinesTable lines={d.lines} />
      </div>

      <div className="card">
        <AttachmentPanel ownerType="delivery" ownerId={d.id} canEdit={session.can('sales.delivery:create')} />
      </div>

      <FreezeLegacyDialog
        kind="deliveries" id={d.id} docLabel="この納品書" open={freezeOpen}
        onCancel={() => setFreezeOpen(false)}
        onDone={async (message) => {
          setFreezeOpen(false)
          saved.succeed(message)
          await queryClient.invalidateQueries({ queryKey: ['delivery', deliveryId] })
        }}
      />


      {cancelling && (
        <ReasonDialog
          title="この納品を取り消しますか？"
          message={<p>納品 {d.delivery_no} を取り消します。記録は残り、受注の残り数量が元に戻ります。</p>}
          label="取り消す理由"
          placeholder="例）数量を間違えて登録した"
          confirmLabel="納品を取り消す"
          busy={cancel.isPending}
          error={cancel.error}
          onCancel={() => setCancelling(false)}
          onConfirm={(reason) => cancel.mutate(reason)}
        />
      )}
    </>
  )
}
