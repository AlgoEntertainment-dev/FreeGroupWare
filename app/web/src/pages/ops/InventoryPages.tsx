/** 在庫: 品目の一覧・品目の詳細（増減の記録・引当・棚卸の調整）・棚卸の調整の一覧。 */
import { useState } from 'react'
import { STOCK_PURCHASE, useBizLink } from '../../api/bizlink'
import { Link, useParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { Item, ItemDetail, StockAdjustment, StockCan, StockMove } from '../../api/ops'
import { MOVE_KINDS, parseQtyMilli, parseYen } from '../../api/ops'
import { formatQty, todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import { jpDate } from '../../api/people'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, StatusBadge, TextAreaField, TextField, fieldError, formatDateTime,
  formatYen,
} from '../../components/ui'
import { SavedBanner, SearchSelect, useSaveFeedback } from '../../components/form'
import { useSession } from '../../app/SessionContext'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { ReasonDialog, SearchBox, useFlash, useListParams } from '../../components/sales'
import { ExportButtons } from '../../components/ExportButtons'
import { ApprovalRouteNotice } from '../../components/ApprovalRouteNotice'
import { Dialog, PeriodExportDialog, ProjectPick } from './common'
import { SortNote, SortTh, listSorter } from '../../components/SortHeader'
import type { ListSorter } from '../../components/SortHeader'
import type { SortDefs } from '../../components/listSort'

function useStockRefresh() {
  const queryClient = useQueryClient()
  return () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['items'] }),
    queryClient.invalidateQueries({ queryKey: ['item'] }),
    queryClient.invalidateQueries({ queryKey: ['stock-moves'] }),
    queryClient.invalidateQueries({ queryKey: ['stock-allocations'] }),
    queryClient.invalidateQueries({ queryKey: ['stock-adjustments'] }),
    queryClient.invalidateQueries({ queryKey: ['project-cost'] }),
  ])
}

/* ------------------------------------------------------------------ 一覧 */

/** 見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const ITEM_SORTS = {
  code: { label: '品目コード', kind: 'code' },
  name: { label: '品名', kind: 'text' },
  location: { label: '置き場所', kind: 'text' },
  on_hand: { label: '手元', kind: 'number' },
  allocated: { label: '引当済み', kind: 'number' },
  available: { label: '使える数量', kind: 'number' },
  unit_cost: { label: '単価', kind: 'number' },
  stock_value: { label: '在庫金額', kind: 'number' },
} satisfies SortDefs

export function InventoryPage() {
  const list = useListParams()
  const saved = useSaveFeedback()
  useFlash(saved)
  const refresh = useStockRefresh()
  const q = list.get('q')
  const below = list.get('below') === '1'
  const all = list.get('all') === '1'
  // 一覧と「保存・印刷」で同じ条件・同じ並び順を使う
  const sorter = listSorter(list, ITEM_SORTS)
  const params = query({ q, below: below ? 1 : undefined, all: all ? 1 : undefined, ...sorter.params })
  const { data, isLoading, error } = useQuery({
    queryKey: ['items', params],
    queryFn: () => api.get<{ items: Item[]; can: StockCan }>(`/api/items${params}`),
  })
  const [dialog, setDialog] = useState<{ kind: 'item' } | { kind: 'move'; item: Item } | { kind: 'export-moves' } | null>(null)
  const done = async (message: string) => {
    setDialog(null)
    saved.succeed(message)
    await refresh()
  }
  const items = data?.items ?? []
  const can = data?.can
  const totalValue = items.reduce((s, i) => s + i.stock_value, 0)

  return (
    <>
      <div className="page-header">
        <div>
          <h1>在庫</h1>
          <p className="page-description">品目ごとの手元の数量です。増減はすべて記録に残り、取消も逆の記録を足して残します。</p>
        </div>
        <div className="spacer" />
        <Link to="/inventory/adjustments" className="btn">棚卸の調整の一覧</Link>
        {/* 発注につなぐ連携を使う会社にだけ出す（使わない会社には、この選択肢を出さない） */}
        {useBizLink(STOCK_PURCHASE) && (
          <Link to="/purchase-orders/from-stock" className="btn">在庫の不足から発注を作る</Link>
        )}
        <ExportButtons
          path={`/api/items/export${params}`} label="品目の一覧"
          more={[{ label: '入出庫の記録を保存する', hint: '期間を選んで、入庫・出庫・案件での使用の記録を保存します', onSelect: () => setDialog({ kind: 'export-moves' }) }]}
        />
        {can?.manage && <button type="button" className="btn btn-save" onClick={() => setDialog({ kind: 'item' })}>＋ 品目を登録する</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <div className="toolbar">
          <SearchBox value={q} onSearch={(v) => list.set({ q: v })} placeholder="品名・品目コードで探す" />
          <label className="checkbox-inline">
            <input type="checkbox" checked={below} onChange={(e) => list.set({ below: e.target.checked ? '1' : undefined })} />
            発注点を下回っているものだけ
          </label>
          {can?.manage && (
            <label className="checkbox-inline">
              <input type="checkbox" checked={all} onChange={(e) => list.set({ all: e.target.checked ? '1' : undefined })} />
              使わない品目も出す
            </label>
          )}
        </div>
        <SortNote sorter={sorter} />
        <ErrorBox error={error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState icon="📦" title={below ? '発注点を下回っている品目はありません' : '品目はまだありません'}
            hint={can?.manage && !below ? '「品目を登録する」から、材料や部品を登録します。' : undefined} />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <SortTh sorter={sorter} k="code" /><SortTh sorter={sorter} k="name" /><SortTh sorter={sorter} k="location" />
                  <SortTh sorter={sorter} k="on_hand" className="num" /><SortTh sorter={sorter} k="allocated" className="num" />
                  <SortTh sorter={sorter} k="available" className="num" /><SortTh sorter={sorter} k="unit_cost" className="num" />
                  <SortTh sorter={sorter} k="stock_value" className="num" /><th></th>
                </tr>
              </thead>
              <tbody>
                {items.map((i) => (
                  <tr key={i.id} className={i.is_active ? undefined : 'row-muted'}>
                    <td className="mono nowrap">{i.code}</td>
                    <td>
                      <Link to={`/inventory/items/${i.id}`}>{i.name}</Link>
                      {i.below_reorder && <> <Badge tone="orange">発注点を下回っています</Badge></>}
                      {!i.is_active && <> <Badge tone="gray">使わない</Badge></>}
                    </td>
                    <td>{i.location || <span className="text-weak">—</span>}</td>
                    <td className="num">{formatQty(i.on_hand_milli)} {i.unit}</td>
                    <td className="num">{i.allocated_milli ? `${formatQty(i.allocated_milli)} ${i.unit}` : <span className="text-weak">—</span>}</td>
                    <td className="num"><strong>{formatQty(i.available_milli)} {i.unit}</strong></td>
                    <td className="num">{formatYen(i.unit_cost)}</td>
                    <td className="num">{formatYen(i.stock_value)}</td>
                    <td className="actions">
                      {can?.move && i.is_active && <button type="button" className="btn btn-sm" onClick={() => setDialog({ kind: 'move', item: i })}>入庫・出庫</button>}
                    </td>
                  </tr>
                ))}
              </tbody>
              <tfoot>
                <tr className="row-total"><th colSpan={7}>在庫金額の合計（単価 × 手元）</th><td className="num">{formatYen(totalValue)}</td><td /></tr>
              </tfoot>
            </table>
          </div>
        )}
      </div>
      {dialog?.kind === 'item' && <ItemDialog item={null} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog?.kind === 'move' && <MoveDialog item={dialog.item} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog?.kind === 'export-moves' && (
        <PeriodExportDialog
          title="入出庫の記録を保存する" path="/api/stock/moves/export" onClose={() => setDialog(null)}
          description={<p className="text-sm">すべての品目の入庫・出庫・案件での使用・棚卸の調整・取消の記録を、日付の新しい順に保存します。</p>}
        />
      )}
    </>
  )
}

/* ------------------------------------------------------------------ 品目の登録 */

function ItemDialog({ item, onClose, onDone }: { item: Item | null; onClose: () => void; onDone: (message: string) => void }) {
  const [code, setCode] = useState(item?.code ?? '')
  const [name, setName] = useState(item?.name ?? '')
  const [unit, setUnit] = useState(item?.unit ?? '個')
  const [unitCost, setUnitCost] = useState(item ? String(item.unit_cost) : '')
  const [reorder, setReorder] = useState(item && item.reorder_point_milli ? formatQty(item.reorder_point_milli) : '')
  const [location, setLocation] = useState(item?.location ?? '')
  const [supplierID, setSupplierID] = useState(item?.default_supplier_id ? String(item.default_supplier_id) : '')
  const [lot, setLot] = useState(item && item.order_lot_milli ? formatQty(item.order_lot_milli) : '')
  const [note, setNote] = useState(item?.note ?? '')
  const [active, setActive] = useState(item?.is_active ?? true)
  const confirm = useConfirmPopup()
  const cost = unitCost.trim() === '' ? 0 : parseYen(unitCost)
  const reorderMilli = reorder.trim() === '' ? 0 : parseQtyMilli(reorder)
  const lotMilli = lot.trim() === '' ? 0 : parseQtyMilli(lot)
  // 発注につなぐ連携を使う会社にだけ、仕入先と発注の単位を出す
  const stockPurchase = useBizLink(STOCK_PURCHASE)
  const suppliers = useQuery({
    queryKey: ['suppliers', 'choices'],
    queryFn: () => api.get<{ items: { id: number; name: string }[] | null }>('/api/suppliers?active=1'),
    enabled: stockPurchase, staleTime: 30_000,
  })
  // 登録の送信の識別子（api/submit.ts の決まり。品目コードが空でも、押し直しで品目を二重に作らない）
  const createKey = useSubmitKey()
  const save = useMutation({
    mutationFn: () => {
      const body = {
        code, name, unit, unit_cost: cost ?? 0, reorder_point_milli: reorderMilli ?? 0, location, note, is_active: active,
        default_supplier_id: supplierID ? Number(supplierID) : null,
        order_lot_milli: lotMilli ?? 0,
        version: item?.version ?? 0,
      }
      return item
        ? api.put<{ message: string }>(`/api/items/${item.id}`, body)
        : createKey.run((key) => api.post<{ message: string }>('/api/items', { ...body, request_key: key }))
    },
    onSuccess: (res) => onDone(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title={item ? '品目を変更する' : '品目を登録する'} onClose={onClose} busy={save.isPending} wide
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button
            type="button" className="btn btn-save" disabled={save.isPending || !name.trim() || cost === null || reorderMilli === null}
            onClick={async () => {
              // 登録済みの品目を変えるときは、保存の前に確かめる（新しく登録するときは、そのまま保存する）
              if (item) {
                const ok = await confirm({
                  title: `「${item.name}」を変更しますか？`,
                  message: item.is_active && !active
                    ? <p>「使う品目」を外したため、品目の一覧に出なくなります（増減の記録は残ります）。</p>
                    : <p>品目「{name}」の内容を保存します。標準の単価を変えると、これから使った分の材料費の計算に使われます。</p>,
                  confirmLabel: '保存する', variant: 'save',
                })
                if (!ok) return
              }
              save.mutate()
            }}
          >
            {save.isPending ? '保存しています…' : '保存する'}
          </button>
        </>
      )}
    >
      <div className="form-grid">
        <TextField label="品名" required value={name} onChange={setName} placeholder="例）鋼板 1.6mm" error={fe('name')} />
        <TextField label="品目コード" value={code} onChange={setCode} placeholder={item ? '' : '空なら自動で付けます'} error={fe('code')} />
        <TextField label="単位" value={unit} onChange={setUnit} placeholder="例）枚・本・kg" error={fe('unit')} />
      </div>
      <div className="form-grid">
        <TextField label="標準の単価（円・税抜）" value={unitCost} onChange={setUnitCost} placeholder="例）1500"
          hint="案件で使ったときの材料費の計算に使います。入庫のときに変えられます。"
          error={cost === null ? '金額は数字で入力してください。' : fe('unit_cost')} />
        <TextField label="発注点（任意）" value={reorder} onChange={setReorder} placeholder="例）10"
          hint="使える数量がこれを下回ると、一覧とホーム画面で知らせます。"
          error={reorderMilli === null ? '数量は数字で入力してください。' : fe('reorder_point_milli')} />
        <TextField label="置き場所（任意）" value={location} onChange={setLocation} placeholder="例）第2倉庫 棚A" />
      </div>
      {stockPurchase && (
        <div className="form-grid">
          <SelectField
            label="いつもの仕入先（任意）" value={supplierID} onChange={setSupplierID}
            hint="在庫の不足から発注を作るとき、この仕入先でまとめます。"
            options={[{ value: '', label: '（決めない）' },
              ...(suppliers.data?.items ?? []).map((sp) => ({ value: String(sp.id), label: sp.name }))]}
          />
          <TextField label="発注の単位（任意）" value={lot} onChange={setLot} placeholder="例）10"
            hint="10 個単位でしか買えない品物のときに入れます。不足分をこの単位に切り上げます。"
            error={lotMilli === null ? '数量は数字で入力してください。' : fe('order_lot_milli')} />
        </div>
      )}
      <TextAreaField label="メモ（任意）" value={note} onChange={setNote} rows={2} />
      {item && (
        <div className="checkbox-row">
          <input type="checkbox" id="item-active" checked={active} onChange={(e) => setActive(e.target.checked)} />
          <label htmlFor="item-active">使う品目（使わなくなったら外すと、一覧に出なくなります。記録は残ります）</label>
        </div>
      )}
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

/* ------------------------------------------------------------------ 入庫・出庫 */

function MoveDialog({ item, onClose, onDone }: { item: Item; onClose: () => void; onDone: (message: string) => void }) {
  const [kind, setKind] = useState<'receive' | 'issue' | 'use'>('receive')
  const [qty, setQty] = useState('')
  const [date, setDate] = useState(todayISO())
  const [unitCost, setUnitCost] = useState(String(item.unit_cost))
  const [projectId, setProjectId] = useState<number | null>(null)
  const [note, setNote] = useState('')
  // 入出庫の送信の識別子（api/submit.ts の決まり。押し直しても在庫は 1 回だけ動く）
  const moveKey = useSubmitKey()
  const qtyMilli = parseQtyMilli(qty)
  const cost = parseYen(unitCost)
  const save = useMutation({
    mutationFn: () => moveKey.run((key) => api.post<{ message: string }>('/api/stock/moves', {
      item_id: item.id, kind, quantity_milli: qtyMilli ?? 0, moved_on: date,
      unit_cost: kind === 'receive' && cost !== null ? cost : null, project_id: kind === 'use' ? projectId : null,
      note, request_key: key,
    })),
    onSuccess: (res) => onDone(res.message),
  })
  const fe = (n: string) => fieldError(save.error, n)
  const ready = qtyMilli !== null && qtyMilli > 0 && date !== '' && (kind !== 'use' || projectId !== null) && (kind !== 'receive' || cost !== null)
  return (
    <Dialog
      title={`「${item.name}」の入庫・出庫`} onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-save" disabled={save.isPending || !ready} onClick={() => save.mutate()}>
            {save.isPending ? '記録しています…' : '記録する'}
          </button>
        </>
      )}
    >
      <p className="text-sm">手元 <strong>{formatQty(item.on_hand_milli)}{item.unit}</strong>・引当済み {formatQty(item.allocated_milli)}{item.unit}・使える <strong>{formatQty(item.available_milli)}{item.unit}</strong></p>
      <SelectField label="何をしますか" value={kind} onChange={(v) => setKind(v as 'receive' | 'issue' | 'use')} options={MOVE_KINDS} />
      <div className="form-grid">
        <TextField label={`数量（${item.unit}）`} required value={qty} onChange={setQty} placeholder="例）10"
          hint={kind === 'receive' ? undefined : `出せるのは ${formatQty(item.available_milli)}${item.unit} までです（引当の分は、案件の画面の「使う」から）。`}
          error={qty && qtyMilli === null ? '数量は数字で入力してください（小数は 3 桁まで）。' : fe('quantity')} />
        <TextField label="日付" type="date" required value={date} onChange={setDate} error={fe('moved_on')} />
        {kind === 'receive' && (
          <TextField label="単価（円・税抜）" value={unitCost} onChange={setUnitCost}
            error={cost === null ? '金額は数字で入力してください。' : fe('unit_cost')} />
        )}
      </div>
      {kind === 'use' && <ProjectPick value={projectId} onChange={setProjectId} required error={fe('project_id')} hint="使った分は、この案件の材料費に入ります。" />}
      <TextField label="メモ（任意）" value={note} onChange={setNote} placeholder={kind === 'receive' ? '例）〇〇商店から仕入れ' : '例）お客様へ出荷'} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

/* ------------------------------------------------------------------ 棚卸の調整 */

function AdjustDialog({ item, onClose, onDone }: { item: Item; onClose: () => void; onDone: (message: string) => void }) {
  const [counted, setCounted] = useState(formatQty(item.on_hand_milli))
  const [date, setDate] = useState(todayISO())
  const [reason, setReason] = useState('')
  // 調整の申請の送信の識別子（api/submit.ts の決まり。押し直しても申請は 1 件だけ）
  const adjustKey = useSubmitKey()
  const countedMilli = parseQtyMilli(counted)
  const save = useMutation({
    mutationFn: () => adjustKey.run((key) => api.post<{ message: string }>('/api/stock/adjustments', {
      item_id: item.id, counted_milli: countedMilli ?? 0, counted_on: date, reason, request_key: key,
    })),
    onSuccess: (res) => onDone(res.message),
  })
  const diff = countedMilli === null ? null : countedMilli - item.on_hand_milli
  const fe = (n: string) => fieldError(save.error, n)
  return (
    <Dialog
      title={`「${item.name}」の棚卸の調整`} onClose={onClose} busy={save.isPending}
      actions={(
        <>
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <button type="button" className="btn btn-submit" disabled={save.isPending || countedMilli === null || diff === 0 || !reason.trim()} onClick={() => save.mutate()}>
            {save.isPending ? '申請しています…' : '調整を申請する'}
          </button>
        </>
      )}
    >
      <ApprovalRouteNotice target="stock_adjustment" />
      <p>帳簿の数量（いま）: <strong>{formatQty(item.on_hand_milli)}{item.unit}</strong></p>
      <div className="form-grid">
        <TextField label={`数えた数量（${item.unit}）`} required value={counted} onChange={setCounted}
          error={counted && countedMilli === null ? '数量は数字で入力してください（小数は 3 桁まで）。' : fe('counted')} />
        <TextField label="数えた日" type="date" required value={date} onChange={setDate} error={fe('counted_on')} />
      </div>
      {diff !== null && diff !== 0 && (
        <Notice tone={diff < 0 ? 'warn' : 'info'}>
          帳簿との差は <strong>{diff > 0 ? '+' : ''}{formatQty(diff)}{item.unit}</strong> です。承認されると、この差だけを在庫に反映します（数えた後の入出庫はそのまま生かします）。
        </Notice>
      )}
      <TextAreaField label="差が出た理由（必須）" value={reason} onChange={setReason} rows={2} error={fe('reason')} />
      <ErrorBox error={save.error} />
    </Dialog>
  )
}

/* ------------------------------------------------------------------ 品目の詳細 */

export function ItemDetailPage() {
  const { id = '' } = useParams()
  const saved = useSaveFeedback()
  const refresh = useStockRefresh()
  const confirm = useConfirmPopup()
  const detail = useQuery({ queryKey: ['item', id], queryFn: () => api.get<ItemDetail>(`/api/items/${id}`) })
  const [dialog, setDialog] = useState<'edit' | 'move' | 'adjust' | null>(null)
  const [cancelling, setCancelling] = useState<StockMove | null>(null)
  const done = async (message: string) => {
    setDialog(null)
    setCancelling(null)
    saved.succeed(message)
    await refresh()
  }
  // 取消・解除の送信の識別子（api/submit.ts の決まり。押し直しても 1 回だけ行われ、成功として返る）
  const cancelKey = useSubmitKey()
  const releaseKey = useSubmitKey()
  const cancel = useMutation({
    mutationFn: ({ m, reason }: { m: StockMove; reason: string }) =>
      cancelKey.run((key) => api.post<{ message: string }>(`/api/stock/moves/${m.id}/cancel`, { reason, request_key: key }), m.id),
    onSuccess: (res) => void done(res.message),
  })
  const release = useMutation({
    mutationFn: (allocId: number) =>
      releaseKey.run((key) => api.post<{ message: string }>(`/api/stock/allocations/${allocId}/release`, { request_key: key }), allocId),
    onSuccess: (res) => void done(res.message),
  })

  if (detail.isLoading) return <Loading />
  if (detail.error || !detail.data) return <ErrorBox error={detail.error} />
  const { item: it, moves, moves_total: movesTotal, allocations, adjustments, can } = detail.data

  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to="/inventory">← 在庫の一覧へ</Link></p>
          <h1>{it.name} <span className="text-sm text-weak mono">{it.code}</span></h1>
          <p className="page-description">{it.location ? `置き場所: ${it.location}` : ''}{!it.is_active && '（使わない品目）'}</p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/stock/moves/export?item_id=${it.id}`} label={`「${it.name}」の入出庫の記録`} />
        {can.move && it.is_active && <button type="button" className="btn btn-save" onClick={() => setDialog('move')}>入庫・出庫</button>}
        {can.adjust && <button type="button" className="btn" onClick={() => setDialog('adjust')}>棚卸の調整</button>}
        {can.manage && <button type="button" className="btn" onClick={() => setDialog('edit')}>品目を変更</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <div className="stat-grid">
          <div className="stat stat-strong"><div className="stat-label">手元</div><div className="stat-value">{formatQty(it.on_hand_milli)} {it.unit}</div></div>
          <div className="stat"><div className="stat-label">引当済み</div><div className="stat-value">{formatQty(it.allocated_milli)} {it.unit}</div></div>
          <div className={`stat stat-strong${it.below_reorder ? ' stat-alert' : ''}`}>
            <div className="stat-label">使える数量</div><div className="stat-value">{formatQty(it.available_milli)} {it.unit}</div>
            {it.reorder_point_milli > 0 && <div className="text-sm">発注点 {formatQty(it.reorder_point_milli)}{it.unit}</div>}
          </div>
          <div className="stat"><div className="stat-label">単価・在庫金額</div><div className="stat-value">{formatYen(it.stock_value)}</div><div className="text-sm">単価 {formatYen(it.unit_cost)}</div></div>
        </div>
        {it.below_reorder && <Notice tone="warn" title="発注点を下回っています">使える数量が発注点を下回っています。仕入れを検討してください。</Notice>}
      </div>

      <div className="card">
        <h2>増減の記録（新しい順・{movesTotal} 件）</h2>
        <ErrorBox error={cancel.error} />
        {moves.length === 0 ? <p className="text-weak mb-0">まだ記録はありません。</p> : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>日付</th><th>種類</th><th className="num">数量</th><th className="num">単価</th><th>案件</th><th>メモ</th><th>記録した人</th><th></th></tr></thead>
              <tbody>
                {moves.map((m) => (
                  <tr key={m.id} className={m.cancelled ? 'row-muted' : undefined}>
                    <td className="nowrap">{jpDate(m.moved_on)}<div className="text-sm text-weak">{formatDateTime(m.created_at)}</div></td>
                    <td>{m.kind_label}{m.cancelled && <> <Badge tone="gray">取り消し済み</Badge></>}</td>
                    <td className="num" style={{ color: m.quantity_milli < 0 ? 'var(--danger)' : undefined }}>{m.quantity_milli > 0 ? '+' : ''}{formatQty(m.quantity_milli)} {m.unit}</td>
                    <td className="num">{formatYen(m.unit_cost)}</td>
                    <td>
                      {m.project_id ? <GuardedLink to={`/projects/${m.project_id}`}>{m.project_no}</GuardedLink>
                        : m.project_hidden ? <span className="text-sm text-weak">案件で使用（見る権限の範囲の外のため、番号は表示しません）</span>
                          : <span className="text-weak">—</span>}
                    </td>
                    <td>{m.note}</td>
                    <td>{m.created_by}</td>
                    <td className="actions">
                      {can.move && !m.cancelled && m.kind !== 'cancel' && m.kind !== 'adjust' && (
                        <button type="button" className="btn btn-sm btn-outline-danger" onClick={() => setCancelling(m)}>取り消す</button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {movesTotal > moves.length && <p className="text-sm text-weak mb-0">新しい {moves.length} 件を表示しています。</p>}
      </div>

      <div className="card">
        <h2>引当</h2>
        <ErrorBox error={release.error} />
        {allocations.length === 0 ? (
          <p className="text-weak mb-0">引当はありません。引当は、案件の画面の「材料（在庫）」で「＋ 在庫を引当てる」を押して行います。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>案件・受注</th><th className="num">引当</th><th className="num">使った</th><th className="num">残り</th><th>状態</th><th></th></tr></thead>
              <tbody>
                {allocations.map((a) => (
                  <tr key={a.id}>
                    <td>
                      {a.project_id ? <GuardedLink to={`/projects/${a.project_id}`}>{a.project_no} {a.project_name}</GuardedLink> : null}
                      {a.project_hidden && <div className="text-sm text-weak">案件（見る権限の範囲の外のため、番号は表示しません）</div>}
                      {a.order_no && <div className="text-sm text-weak">受注 {a.order_no}「{a.order_line_name}」</div>}
                      {a.order_hidden && a.order_line_name && <div className="text-sm text-weak">受注の明細「{a.order_line_name}」</div>}
                    </td>
                    <td className="num">{formatQty(a.quantity_milli)} {a.unit}</td>
                    <td className="num">{formatQty(a.used_milli)} {a.unit}</td>
                    <td className="num">{formatQty(a.remaining_milli)} {a.unit}</td>
                    <td><Badge tone={a.status === 'active' ? 'blue' : a.status === 'done' ? 'green' : 'gray'}>{a.status_label}</Badge></td>
                    <td className="actions">
                      {can.move && a.status === 'active' && (
                        <button
                          type="button" className="btn btn-sm" disabled={release.isPending}
                          onClick={async () => {
                            const ok = await confirm({
                              title: 'この引当を解除しますか？',
                              message: <p>{a.project_no} {a.project_name} に取っておいた {formatQty(a.remaining_milli)}{a.unit} の引当を解除し、ほかの出庫に使えるようにします。</p>,
                              confirmLabel: '解除する',
                            })
                            if (ok) release.mutate(a.id)
                          }}
                        >
                          解除
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="card">
        <h2>棚卸の調整</h2>
        {adjustments.length === 0 ? <p className="text-weak mb-0">調整はありません。</p> : <AdjustmentTable items={adjustments} />}
      </div>

      {dialog === 'edit' && <ItemDialog item={it} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog === 'move' && <MoveDialog item={it} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {dialog === 'adjust' && <AdjustDialog item={it} onClose={() => setDialog(null)} onDone={(m) => void done(m)} />}
      {cancelling && (
        <ReasonDialog
          title="この記録を取り消しますか？" confirmLabel="取り消す" busy={cancel.isPending} error={cancel.error}
          message={<p>{jpDate(cancelling.moved_on)} の{cancelling.kind_label}（{formatQty(Math.abs(cancelling.quantity_milli))}{cancelling.unit}）を取り消します。逆の記録を足して、元の記録も残します。</p>}
          placeholder="例）数え間違い" onConfirm={(reason) => cancel.mutate({ m: cancelling, reason })} onCancel={() => setCancelling(null)}
        />
      )}
    </>
  )
}

/** 棚卸の調整の一覧で、見出しを押して並べ替えられる項目（サーバーの許可リストと同じ鍵）。 */
const ADJUSTMENT_SORTS = {
  counted_on: { label: '数えた日', kind: 'date' },
  item: { label: '品目', kind: 'text' },
  system: { label: '帳簿', kind: 'number' },
  counted: { label: '数えた数', kind: 'number' },
  diff: { label: '差', kind: 'number' },
  requested_by: { label: '申請した人', kind: 'text' },
  status: { label: '状態', kind: 'text', words: { asc: '状態の順（承認待ち → 差戻し → 反映済み）', desc: '状態の逆の順' } },
} satisfies SortDefs

type AdjustmentSortKey = Extract<keyof typeof ADJUSTMENT_SORTS, string>

/** 棚卸の調整の表。sorter を渡すと見出しを押して並べ替えられる（品目の詳細の中の表は、新しい順のまま）。 */
function AdjustmentTable({ items, focus, sorter }: { items: StockAdjustment[]; focus?: number; sorter?: ListSorter<AdjustmentSortKey> }) {
  const th = (k: AdjustmentSortKey, className?: string) => (sorter
    ? <SortTh sorter={sorter} k={k} className={className} />
    : <th className={className}>{ADJUSTMENT_SORTS[k].label}</th>)
  return (
    <div className="table-wrap">
      <table className="data">
        <thead>
          <tr>
            {th('counted_on')}{th('item')}{th('system', 'num')}{th('counted', 'num')}{th('diff', 'num')}<th>理由</th>
            {th('requested_by')}{th('status')}
          </tr>
        </thead>
        <tbody>
          {items.map((a) => {
            const diff = a.counted_milli - a.system_milli
            return (
              <tr key={a.id} className={focus === a.id ? 'row-focus' : undefined}>
                <td className="nowrap">{jpDate(a.counted_on)}</td>
                <td><Link to={`/inventory/items/${a.item_id}`}>{a.item_name}</Link></td>
                <td className="num">{formatQty(a.system_milli)} {a.unit}</td>
                <td className="num">{formatQty(a.counted_milli)} {a.unit}</td>
                <td className="num">{diff > 0 ? '+' : ''}{formatQty(diff)} {a.unit}</td>
                <td>{a.reason}</td>
                <td>{a.requested_by}</td>
                <td><StatusBadge status={a.status === 'applied' ? 'approved' : a.status} label={a.status_label} /></td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

export function AdjustmentsPage() {
  const session = useSession()
  const list = useListParams()
  const saved = useSaveFeedback()
  const refresh = useStockRefresh()
  const focus = Number(list.get('focus')) || undefined
  // 並び順は URL に持つ（sort・order）。指定が無ければ新しい順
  const sorter = listSorter(list, ADJUSTMENT_SORTS)
  const params = query({ ...sorter.params })
  const { data, isLoading, error } = useQuery({
    queryKey: ['stock-adjustments', params],
    queryFn: () => api.get<{ items: StockAdjustment[] }>(`/api/stock/adjustments${params}`),
  })
  const items = data?.items ?? []
  const [adding, setAdding] = useState(false)
  // 棚卸の調整を申請できる人は、この一覧からも品目を選んで申請できる（品目の画面の「棚卸の調整」と同じ）
  const canAdjust = session.can('inventory.stock:adjust')
  const done = async (message: string) => {
    setAdding(false)
    saved.succeed(message)
    await refresh()
  }
  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to="/inventory">← 在庫の一覧へ</Link></p>
          <h1>棚卸の調整</h1>
          <p className="page-description">
            数えた数量と帳簿の差を直す申請の一覧です。承認されると、差だけを在庫に反映します。承認は「申請・承認」の画面で行います。
            {canAdjust && '申請は「＋ 棚卸の調整を申請する」で品目を選ぶか、品目の画面の「棚卸の調整」から行います。'}
          </p>
        </div>
        <div className="spacer" />
        {canAdjust && <button type="button" className="btn btn-save" onClick={() => setAdding(true)}>＋ 棚卸の調整を申請する</button>}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <div className="card">
        <SortNote sorter={sorter} />
        <ErrorBox error={error} />
        {isLoading ? <Loading /> : error ? null : items.length === 0 ? (
          <EmptyState
            icon="📋" title="棚卸の調整はまだありません"
            hint={canAdjust ? '「＋ 棚卸の調整を申請する」で品目を選び、数えた数量を入れて申請します。' : '品目の画面の「棚卸の調整」から申請されると、ここに並びます。'}
          />
        ) : <AdjustmentTable items={items} focus={focus} sorter={sorter} />}
      </div>
      {adding && <AdjustAddFlow onClose={() => setAdding(false)} onDone={(m) => void done(m)} />}
    </>
  )
}

/** 棚卸の調整の一覧から申請する: 品目を選んで、品目の画面の「棚卸の調整」と同じ内容を入れる。 */
function AdjustAddFlow({ onClose, onDone }: { onClose: () => void; onDone: (message: string) => void }) {
  const [itemId, setItemId] = useState(0)
  const items = useQuery({ queryKey: ['items', 'adjust-targets'], queryFn: () => api.get<{ items: Item[] }>('/api/items') })
  const choices = (items.data?.items ?? []).filter((i) => i.is_active)
  const item = choices.find((i) => i.id === itemId)
  if (item) return <AdjustDialog item={item} onClose={onClose} onDone={onDone} />
  return (
    <Dialog title="棚卸の調整をする品目を選ぶ" onClose={onClose} actions={<button type="button" className="btn" onClick={onClose}>キャンセル</button>}>
      <ErrorBox error={items.error} />
      {items.isLoading ? <Loading /> : choices.length === 0 ? <p className="mb-0">品目がありません。先に在庫の画面で品目を登録してください。</p> : (
        <SearchSelect
          label="品目" required value="" onChange={(v) => setItemId(Number(v) || 0)}
          options={choices.map((i) => ({ value: String(i.id), label: `${i.code} ${i.name}`, hint: `帳簿 ${formatQty(i.on_hand_milli)}${i.unit}` }))}
          placeholder="品名・品目コードで探す" hint="選ぶと、数えた数量を入れる画面になります。"
        />
      )}
    </Dialog>
  )
}
