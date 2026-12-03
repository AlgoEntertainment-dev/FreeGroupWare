/**
 * 返還請求書（適格返還請求書）の作成と詳細。
 *
 * 発行済みの請求書に対する返品・値引き・割戻しを、税率ごとに 1 回の端数処理で計算して発行する。
 * 金額の計算はサーバーで行い、画面は受け取った値を表示するだけにする（端数のずれを防ぐため）。
 */
import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { GuardedLink } from '../../components/GuardedLink'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type {
  CreditNote, CreditPreview, CreditStockPlan, CreditStockPlanLine, CreditableInvoice, DocAction,
} from '../../api/sales'
import { CREDIT_KINDS, normalizeNumberInput, taxRateLabel, todayISO } from '../../api/sales'
import type { Item as InventoryItem } from '../../api/ops'
import { useSubmitKey } from '../../api/submit'
import { useSession } from '../../app/SessionContext'
import {
  Badge, ConfirmDialog, EmptyState, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  fieldError, formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, SearchSelect, useSaveFeedback } from '../../components/form'
import { Dialog } from '../ops/common'
import {
  ActionBar, DocStatusBadge, IssuedDocument, ReasonDialog, deptText, downloadFile, openDocument, useFlash,
  useNavigateAfterSave,
} from '../../components/sales'

/* ------------------------------------------------------------ 作成 */

export function CreditNoteNewPage() {
  const { id } = useParams<{ id: string }>()
  const invoiceId = Number(id)
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const after = useNavigateAfterSave()
  const createKey = useSubmitKey()
  // クレームの画面から来たとき、どのクレームから返すか（連携。使わない会社では口の側で落とします）
  const [params] = useSearchParams()
  const claimID = Number(params.get('claim') ?? 0) || null

  const [kind, setKind] = useState('return')
  const [creditedOn, setCreditedOn] = useState(todayISO)
  const [reason, setReason] = useState('')
  const [note, setNote] = useState('')
  // 選んだ請求書の明細ごとの入力（返品は数量、値引き・割戻しは金額〈税抜〉）
  const [picked, setPicked] = useState<Record<number, string>>({})

  const { data, isLoading, error } = useQuery({
    queryKey: ['creditable', invoiceId],
    queryFn: () => api.get<CreditableInvoice>(`/api/invoices/${invoiceId}/creditable`),
  })

  const lineBody = () => Object.entries(picked).map(([lineID, value]) => ({
    invoice_line_id: Number(lineID),
    quantity: kind === 'return' ? normalizeNumberInput(value) : '',
    amount: kind === 'return' ? '' : normalizeNumberInput(value),
  }))

  const preview = useMutation({
    mutationFn: () => api.post<CreditPreview>(`/api/invoices/${invoiceId}/credit-notes`, {
      preview: true, kind, credited_on: creditedOn, reason: reason.trim() || '（金額の確かめ）', lines: lineBody(),
    }),
  })
  const create = useMutation({
    mutationFn: () => createKey.run((request_key) => api.post<{ id: number }>(`/api/invoices/${invoiceId}/credit-notes`, {
      request_key, kind, credited_on: creditedOn, reason, note, lines: lineBody(), claim_id: claimID,
    })),
    onSuccess: async (res) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['invoice', invoiceId] }),
        queryClient.invalidateQueries({ queryKey: ['invoices'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
      after.go(`/credit-notes/${res.id}`, { saved: '返還請求書を発行しました。PDF を印刷するか、お客様へお渡しください。' })
    },
  })

  // 承認が要る設定のときは、発行ではなく申請する（承認されるまで発行しない）
  const submitKey = useSubmitKey()
  const submit = useMutation({
    mutationFn: () => submitKey.run((request_key) => api.post<{ id: number }>(`/api/invoices/${invoiceId}/credit-note-requests`, {
      request_key, kind, credited_on: creditedOn, reason, note, comment: reason, lines: lineBody(),
      claim_id: claimID,
    })),
    onSuccess: async (res) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['invoice', invoiceId] }),
        queryClient.invalidateQueries({ queryKey: ['approvals'] }),
      ])
      after.go(`/credit-note-requests/${res.id}`, {
        saved: '返品・値引きの承認を申請しました。承認されると、返還請求書を発行します（それまでは売上も在庫も動きません）。',
      })
    },
  })

  // 選び直すたびに、サーバーで金額（税率ごとの消費税）を計算し直す
  const chosen = JSON.stringify(picked)
  useEffect(() => {
    if (Object.keys(picked).length === 0) return
    const timer = setTimeout(() => preview.mutate(), 400)
    return () => clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [chosen, kind, creditedOn])

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!data) return null

  const toggle = (lineID: number, on: boolean, initial: string) => {
    setPicked((cur) => {
      const next = { ...cur }
      if (on) next[lineID] = initial
      else delete next[lineID]
      return next
    })
  }
  const totals = preview.data

  return (
    <>
      <div className="page-header">
        <div>
          <h1>返品・値引きの返還請求書を作る</h1>
          <p className="page-description">
            請求書 <Link to={`/invoices/${invoiceId}`} className="mono">{data.invoice_no}</Link>
            （{formatDate(data.invoiced_on)}）に対する、返品・値引き・割戻しなどの適格返還請求書を発行します。
          </p>
        </div>
      </div>

      <ErrorBox error={create.error} />

      <div className="card">
        <h2>1. 返還の内容</h2>
        <div className="form-grid">
          <SelectField
            label="種類" value={kind} onChange={(v) => { setKind(v); setPicked({}) }}
            options={CREDIT_KINDS.map((k) => ({ value: k.value, label: k.label }))}
            hint="返品は数量で、値引き・割戻しは金額（税抜）で指定します。"
          />
          <TextField
            label="返品・値引きの日" type="date" required value={creditedOn} onChange={setCreditedOn}
            hint="適格返還請求書に「返還等を行う年月日」として印字します。"
            error={fieldError(create.error, 'credited_on')}
          />
          <TextField
            label="理由" required value={reason} onChange={setReason} placeholder="例）数量違いのため 1 個を返品"
            error={fieldError(create.error, 'reason')}
          />
        </div>
        <TextAreaField label="備考（返還請求書に印字。任意）" value={note} onChange={setNote} rows={2} />
      </div>

      <div className="card">
        <h2>2. 返品・値引きする明細を選ぶ</h2>
        {data.lines.length === 0 ? (
          <EmptyState icon="✅" title="返品・値引きできる明細がありません"
            hint="この請求書は、すでに全額を返還しているか、値引きの行だけです。" />
        ) : (
          <>
            {fieldError(create.error, 'lines') && (
              <div className="field-error" role="alert">{fieldError(create.error, 'lines')}</div>
            )}
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th style={{ width: 44 }}>選ぶ</th>
                    <th>品名</th>
                    <th>取引の日</th>
                    <th className="num">請求した数量</th>
                    <th className="num">単価</th>
                    <th>税率</th>
                    <th className="num">返還できる残り（税抜）</th>
                    <th>{kind === 'return' ? '返品する数量' : '返還する金額（税抜）'}</th>
                  </tr>
                </thead>
                <tbody>
                  {data.lines.map((l) => {
                    const on = picked[l.invoice_line_id] !== undefined
                    const initial = kind === 'return' ? l.remaining_text : String(l.remaining_amount)
                    return (
                      <tr key={l.invoice_line_id}>
                        <td>
                          <input
                            type="checkbox" aria-label={`${l.item_name} を返す`} checked={on}
                            disabled={l.remaining_amount <= 0}
                            onChange={(e) => toggle(l.invoice_line_id, e.target.checked, initial)}
                          />
                        </td>
                        <td>
                          <div>{l.item_name}</div>
                          {l.spec && <div className="text-sm text-weak">{l.spec}</div>}
                        </td>
                        <td className="nowrap">{l.transaction_on ? formatDate(l.transaction_on) : '—'}</td>
                        <td className="num nowrap">
                          {l.quantity_text} {l.unit}
                          {l.returned_milli > 0 && <div className="text-sm text-weak">返品済み {l.remaining_text} 残り</div>}
                        </td>
                        <td className="num nowrap">{formatYen(l.unit_price)}</td>
                        <td>{taxRateLabel(l.tax_rate)}</td>
                        <td className="num nowrap">
                          {formatYen(l.remaining_amount)}
                          {l.credited_amount > 0 && <div className="text-sm text-weak">返還済み {formatYen(l.credited_amount)}</div>}
                        </td>
                        <td>
                          <input
                            type="text" inputMode="decimal" style={{ width: 120 }} disabled={!on}
                            aria-label={kind === 'return' ? `${l.item_name} の返品する数量` : `${l.item_name} の返還する金額`}
                            value={picked[l.invoice_line_id] ?? ''}
                            onChange={(e) => setPicked((cur) => ({ ...cur, [l.invoice_line_id]: e.target.value }))}
                          />
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
            <p className="text-sm text-weak">
              返還できる金額は、請求書の明細の金額から、すでに返した分を引いた額までです。
              請求書に値引きがあるときは、税率ごとに割り振ったあとの額（
              {data.limits.map((t) => `${taxRateLabel(t.tax_rate)} ${formatYen(t.taxable_amount)}`).join('・')}
              ）までにしてください。
            </p>
          </>
        )}
      </div>

      {Object.keys(picked).length > 0 && (
        <div className="card">
          <h2>3. 金額を確かめて発行する</h2>
          <ErrorBox error={preview.error} />
          {totals && (
            <div className="doc-summary">
              <p className="text-sm text-weak" style={{ flex: 1 }}>
                消費税は、この返還請求書の税率ごとに 1 回だけ端数処理します（{data.rounding_label}）。
                {totals.exempt_below_10000 && (
                  <>
                    <br />
                    税込 1 万円未満のため、適格返還請求書の交付の義務は免除されます（出してもかまいません）。
                  </>
                )}
              </p>
              <div className="totals-box">
                <table>
                  <tbody>
                    <tr><th>返還額（税抜）</th><td>{formatYen(totals.subtotal)}</td></tr>
                    {totals.tax_rows.map((t) => (
                      <tr key={t.tax_rate} className="sub">
                        <th>{taxRateLabel(t.tax_rate)} の対象 {formatYen(t.taxable_amount)}</th>
                        <td>{t.tax_rate > 0 ? `消費税 ${formatYen(t.tax_amount)}` : '消費税なし'}</td>
                      </tr>
                    ))}
                    <tr><th>消費税</th><td>{formatYen(totals.tax_total)}</td></tr>
                    <tr className="grand"><th>返還額（税込）</th><td>{formatYen(totals.total)}</td></tr>
                  </tbody>
                </table>
              </div>
            </div>
          )}
          <ErrorBox error={submit.error} />
          <div className="btn-row" style={{ justifyContent: 'flex-end', marginTop: 16 }}>
            <button type="button" className="btn" onClick={() => navigate(`/invoices/${invoiceId}`)}>やめる</button>
            {data.approval_required ? (
              <SaveButton
                type="button" busy={submit.isPending} disabled={reason.trim() === ''}
                onClick={() => submit.mutate()} busyLabel="申請しています…"
              >
                この内容で承認を申請する
              </SaveButton>
            ) : (
              <SaveButton
                type="button" busy={create.isPending} disabled={reason.trim() === ''}
                onClick={() => create.mutate()} busyLabel="発行しています…"
              >
                この内容で返還請求書を発行する
              </SaveButton>
            )}
          </div>
          {data.approval_required ? (
            <p className="text-sm text-weak mb-0">
              この会社では、返還請求書の発行に承認が要る設定です。
              <strong>承認されるまで発行せず、売上（請求書の残高）も在庫も動きません。</strong>
              承認されると、その時点の金額で発行します。
            </p>
          ) : (
            <p className="text-sm text-weak mb-0">
              発行すると、この内容で固定されます（あとから変えられません）。間違えたときは取り消して作り直します。
              請求書の残高は、返還した分だけ減ります。
            </p>
          )}
          {kind === 'return' && (
            <Notice tone="info" title="品物の扱いは、発行のあとで決めます">
              <p className="mb-0">{data.stock_notice}</p>
            </Notice>
          )}
        </div>
      )}
    </>
  )
}

/* ------------------------------------------- 返品の品物の扱い（在庫が動くのはここだけ） */

const DISPOSITIONS = [
  { value: 'to_stock', label: '良品として在庫に戻す（使える在庫が増えます）' },
  { value: 'to_defective', label: '不良品として別の置き場へ（使える在庫は増えません）' },
  { value: 'scrap', label: '廃棄する（使える在庫は増えません）' },
  { value: 'none', label: '在庫は動かさない' },
]

const NO_MOVE_REASONS = [
  { value: 'money_discount', label: '金額だけの値引き（品物の動きなし）' },
  { value: 'service_cancelled', label: '役務（サービス）の取消' },
  { value: 'refund_only', label: '返金だけ（品物の動きなし）' },
  { value: 'not_returned', label: '品物はまだ返ってきていない' },
  { value: 'other', label: 'その他' },
]

/** 返還請求書のあとの、品物の扱い。返還請求書だけでは在庫は動かない。 */
function CreditStockPanel({ creditNoteId }: { creditNoteId: number }) {
  const session = useSession()
  const queryClient = useQueryClient()
  const [openLine, setOpenLine] = useState<CreditStockPlanLine | null>(null)

  const { data: plan, isLoading, error } = useQuery({
    queryKey: ['credit-stock', creditNoteId],
    queryFn: () => api.get<CreditStockPlan>(`/api/credit-notes/${creditNoteId}/stock`),
  })

  if (isLoading) return null
  if (error) return <ErrorBox error={error} />
  if (!plan) return null
  const canMove = session.can('inventory.stock:move')
  const lines = plan.lines ?? []
  const records = plan.records ?? []

  return (
    <div className="card">
      <h2>返品の品物の扱い</h2>
      <p className="text-sm text-weak">{plan.notice}</p>
      {plan.needs_handling && (
        <Notice tone="warn" title="品物の扱いが、まだ決まっていません">
          <p className="mb-0">
            返品の明細ごとに「良品として在庫に戻す・不良品として別の置き場へ・廃棄する・在庫は動かさない」を決めてください。
            決めるまで、在庫は動きません。
          </p>
        </Notice>
      )}
      {lines.length === 0 ? (
        <p className="text-weak mb-0">明細がありません。</p>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr><th className="col-no">No.</th><th>品名</th><th className="num">数量</th><th>扱い</th><th>置き場・ロット</th><th></th></tr>
            </thead>
            <tbody>
              {lines.map((l) => (
                <tr key={l.credit_note_line_id}>
                  <td className="col-no">{l.line_no}</td>
                  <td>{l.item_name}{l.spec && <div className="text-sm text-weak">{l.spec}</div>}</td>
                  <td className="num">{l.quantity_text}{l.unit}</td>
                  <td>
                    {l.record
                      ? <>{l.record.disposition_label}{l.record.reason_label && <div className="text-sm text-weak">{l.record.reason_label}</div>}</>
                      : <span className="text-weak">未定</span>}
                  </td>
                  <td className="text-sm">
                    {l.record && (l.record.location || l.record.lot_no)
                      ? `${l.record.location}${l.record.lot_no ? `／ロット ${l.record.lot_no}` : ''}`
                      : '—'}
                  </td>
                  <td className="actions">
                    {!l.handled && canMove && plan.status === 'issued' && (
                      <button type="button" className="btn btn-sm" onClick={() => setOpenLine(l)}>扱いを決める</button>
                    )}
                    {l.record?.stock_move_id && <span className="text-sm text-weak">在庫に戻しました</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {records.some((r) => r.credit_note_line_id === null) && (
        <>
          <h3>明細に結びつかない扱い</h3>
          <ul>
            {records.filter((r) => r.credit_note_line_id === null).map((r) => (
              <li key={r.id}>
                {r.disposition_label}
                {r.reason_label && `（${r.reason_label}）`}
                {r.location && `　置き場: ${r.location}`}
                <span className="text-sm text-weak">　{formatDateTime(r.created_at)}　{r.created_by}</span>
              </li>
            ))}
          </ul>
        </>
      )}
      {!canMove && plan.needs_handling && (
        <p className="text-sm text-weak mb-0">在庫を出し入れする権限がないため、ここでは決められません（在庫の担当の方にお願いしてください）。</p>
      )}

      {openLine && (
        <CreditStockDialog
          creditNoteId={creditNoteId}
          line={openLine}
          onClose={() => setOpenLine(null)}
          onDone={async () => {
            setOpenLine(null)
            await Promise.all([
              queryClient.invalidateQueries({ queryKey: ['credit-stock', creditNoteId] }),
              queryClient.invalidateQueries({ queryKey: ['items'] }),
            ])
          }}
        />
      )}
    </div>
  )
}

function CreditStockDialog({ creditNoteId, line, onClose, onDone }: {
  creditNoteId: number
  line: CreditStockPlanLine
  onClose: () => void
  onDone: () => void
}) {
  const [disposition, setDisposition] = useState('to_stock')
  const [reasonKind, setReasonKind] = useState('money_discount')
  const [itemId, setItemId] = useState('')
  const [quantity, setQuantity] = useState(line.quantity_text)
  const [location, setLocation] = useState('')
  const [lotNo, setLotNo] = useState('')
  const [movedOn, setMovedOn] = useState(todayISO)
  const [note, setNote] = useState('')

  const items = useQuery({ queryKey: ['items', 'credit-stock'], queryFn: () => api.get<{ items: InventoryItem[] }>('/api/items') })
  const choices = (items.data?.items ?? []).filter((i) => i.is_active)

  const apply = useMutation({
    mutationFn: () => api.post(`/api/credit-notes/${creditNoteId}/stock`, {
      credit_note_line_id: line.credit_note_line_id, disposition, reason_kind: disposition === 'none' ? reasonKind : '',
      item_id: Number(itemId) || 0, quantity: disposition === 'none' ? '' : quantity,
      location, lot_no: lotNo, moved_on: movedOn, note, process_key: line.process_key,
    }),
    onSuccess: onDone,
  })

  return (
    <Dialog
      title={`「${line.item_name}」の品物をどうしますか？`}
      onClose={onClose}
      actions={
        <>
          <button type="button" className="btn" onClick={onClose}>やめる</button>
          <SaveButton type="button" busy={apply.isPending} busyLabel="記録しています…" onClick={() => apply.mutate()}>
            この扱いで記録する
          </SaveButton>
        </>
      }
    >
      <ErrorBox error={apply.error} />
      <SelectField label="扱い" value={disposition} onChange={setDisposition} options={DISPOSITIONS} required />
      {disposition === 'none' ? (
        <SelectField label="在庫を動かさない理由" value={reasonKind} onChange={setReasonKind} options={NO_MOVE_REASONS} required />
      ) : (
        <>
          <SearchSelect
            label="品目（在庫）" value={itemId} onChange={setItemId}
            options={choices.map((i) => ({ value: String(i.id), label: `${i.code} ${i.name}`, hint: `${i.unit}` }))}
            placeholder="品名・品目コードで探す"
            required={disposition === 'to_stock'}
            hint={disposition === 'to_stock' ? '在庫に戻す品目を選びます。' : '記録に残す品目です（使える在庫は増えません）。'}
            emptyLabel="選ばない"
          />
          <div className="form-row">
            <TextField label="数量" value={quantity} onChange={setQuantity} required />
            <TextField label="日付" type="date" value={movedOn} onChange={setMovedOn} required />
          </div>
          <div className="form-row">
            <TextField label="置き場" value={location} onChange={setLocation} required placeholder="例）A-1 棚／不良品置き場" />
            <TextField label="ロット番号" value={lotNo} onChange={setLotNo} placeholder="例）LOT-2026-09" />
          </div>
        </>
      )}
      <TextAreaField label="メモ" value={note} onChange={setNote} rows={2} />
      <p className="text-sm text-weak mb-0">
        同じ明細の扱いは 1 回だけ記録します（押し直しても、在庫が二重に増えることはありません）。
      </p>
    </Dialog>
  )
}

/* ------------------------------------------------------------ 詳細 */

export function CreditNoteDetailPage() {
  const { id } = useParams<{ id: string }>()
  const creditID = Number(id)
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  useFlash(saved)
  const [cancelling, setCancelling] = useState(false)
  const [freezeOpen, setFreezeOpen] = useState(false)

  const { data: cn, isLoading, error } = useQuery({
    queryKey: ['credit-note', creditID],
    queryFn: () => api.get<CreditNote>(`/api/credit-notes/${creditID}`),
  })

  const cancelKey = useSubmitKey()
  const cancel = useMutation({
    mutationFn: (reason: string) => cancelKey.run((request_key) => api.post(`/api/credit-notes/${creditID}/cancel`, {
      reason, version: cn?.version ?? 0, request_key,
    })),
    onSuccess: async () => {
      setCancelling(false)
      saved.succeed('返還請求書を取り消しました。請求書の残高が元に戻りました（記録は残ります）。')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['credit-note', creditID] }),
        queryClient.invalidateQueries({ queryKey: ['invoice', cn?.invoice_id] }),
        queryClient.invalidateQueries({ queryKey: ['invoices'] }),
      ])
    },
  })

  const onAction = (a: DocAction) => {
    switch (a.key) {
      case 'pdf':
        openDocument(`/api/credit-notes/${creditID}/pdf`)
        break
      case 'excel':
        downloadFile(`/api/credit-notes/${creditID}/xlsx`)
        break
      case 'cancel':
        setCancelling(true)
        break
    }
  }

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!cn) return null

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            返還請求書 <span className="mono">{cn.credit_no}</span>{' '}
            <DocStatusBadge status={cn.status === 'issued' ? 'issued' : 'cancelled'} label={cn.status_label} />{' '}
            <Badge tone="blue">{cn.kind_label}</Badge>
          </h1>
          <p className="page-description">{cn.customer_name}　請求書 {cn.invoice_no}</p>
        </div>
        <div className="spacer" />
        <div className="doc-amount">{formatYen(cn.total)}<span className="text-sm text-weak">（税込）</span></div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      {cn.status === 'cancelled' && (
        <Notice tone="warn" title="この返還請求書は取り消されています">
          <p className="mb-0">
            {formatDateTime(cn.cancelled_at)}　理由：{cn.cancel_reason || '（記録なし）'}。
            請求書の残高は元に戻っています。
          </p>
        </Notice>
      )}
      {cn.exempt_below_10000 && cn.status === 'issued' && (
        <Notice tone="info" title="税込 1 万円未満の返還です">
          <p className="mb-0">
            税込 1 万円未満の返品・値引きは、適格返還請求書の交付の義務が免除されています（出してもかまいません）。
          </p>
        </Notice>
      )}

      <div className="card">
        <h2>次にできること</h2>
        <ActionBar actions={cn.actions} onAction={onAction} busy={cancel.isPending} />
        <ErrorBox error={cancel.error} />
      </div>

      <div className="two-col">
        <div className="card">
          <h2>返還の内容</h2>
          <table className="kv">
            <tbody>
              <tr><th>元の請求書</th><td><Link to={`/invoices/${cn.invoice_id}`} className="mono">{cn.invoice_no}</Link></td></tr>
              {/* クレームから出したとき（連携）。結んであるだけで、中身は変わりません */}
              {cn.claim_id ? (
                <tr><th>元になったクレーム</th><td>
                  <GuardedLink to={`/claims/${cn.claim_id}`}>{cn.claim_no}</GuardedLink>　{cn.claim_title}
                </td></tr>
              ) : null}
              <tr><th>お客様</th><td><Link to={`/customers/${cn.customer_id}`}>{cn.customer_name}</Link></td></tr>
              <tr><th>種類</th><td>{cn.kind_label}</td></tr>
              <tr><th>返品・値引きの日</th><td>{formatDate(cn.credited_on)}</td></tr>
              <tr><th>理由</th><td>{cn.reason || '—'}</td></tr>
              <tr><th>担当部署（自社）</th><td>{deptText(cn.department_name)}</td></tr>
              {cn.issued_at && <tr><th>発行</th><td>{formatDateTime(cn.issued_at)}</td></tr>}
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>金額</h2>
          <div className="totals-box">
            <table>
              <tbody>
                <tr><th>返還額（税抜）</th><td>{formatYen(cn.subtotal)}</td></tr>
                {(cn.tax_rows ?? []).map((t) => (
                  <tr key={t.tax_rate} className="sub">
                    <th>{taxRateLabel(t.tax_rate)} の対象 {formatYen(t.taxable_amount)}</th>
                    <td>{t.tax_rate > 0 ? `消費税 ${formatYen(t.tax_amount)}` : '消費税なし'}</td>
                  </tr>
                ))}
                <tr><th>消費税</th><td>{formatYen(cn.tax_total)}</td></tr>
                <tr className="grand"><th>返還額（税込）</th><td>{formatYen(cn.total)}</td></tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      {/* 返品の品物をどうしたか（返還請求書だけでは在庫は動かない） */}
      <CreditStockPanel creditNoteId={creditID} />

      {/* 発行した時点で固定した内容（PDF・Excel と同じ） */}
      <IssuedDocument frozen={cn.frozen} onFreeze={() => setFreezeOpen(true)} freezeBusy={freezeOpen} />

      <div className="card">
        <h2>返品・値引きの明細</h2>
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th className="col-no">No.</th>
                <th>取引の日</th>
                <th>品名</th>
                <th className="num">数量</th>
                <th>単位</th>
                <th className="num">単価</th>
                <th>税率</th>
                <th className="num">返還額（税抜）</th>
              </tr>
            </thead>
            <tbody>
              {(cn.lines ?? []).map((l, i) => (
                <tr key={l.id}>
                  <td className="col-no">{i + 1}</td>
                  <td className="nowrap">{l.transaction_on ? formatDate(l.transaction_on) : '—'}</td>
                  <td>
                    <div>{l.item_name}</div>
                    {(l.spec || l.note) && <div className="text-sm text-weak">{[l.spec, l.note].filter(Boolean).join('　')}</div>}
                  </td>
                  <td className="num">{l.quantity_text}</td>
                  <td>{l.unit}</td>
                  <td className="num">{formatYen(l.unit_price)}</td>
                  <td>{taxRateLabel(l.tax_rate)}</td>
                  <td className="num">{formatYen(l.amount)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>

      {cn.note && (
        <div className="card">
          <h2>備考（返還請求書に印字）</h2>
          <p className="mb-0" style={{ whiteSpace: 'pre-wrap' }}>{cn.note}</p>
        </div>
      )}

      {cancelling && (
        <ReasonDialog
          title="この返還請求書を取り消しますか？"
          message={(
            <p>
              返還請求書 {cn.credit_no}（{formatYen(cn.total)}）を取り消します。
              記録と、発行した時点の内容は残ります。請求書の残高は元に戻ります。
            </p>
          )}
          label="取り消す理由"
          placeholder="例）返品の取りやめ"
          confirmLabel="返還請求書を取り消す"
          busy={cancel.isPending}
          error={cancel.error}
          onCancel={() => setCancelling(false)}
          onConfirm={(reason) => cancel.mutate(reason)}
        />
      )}

      {freezeOpen && (
        <ConfirmDialog
          title="固定は要りません"
          message={<p className="mb-0">返還請求書は、発行した時点の内容で必ず固定されています。</p>}
          confirmLabel="閉じる"
          onCancel={() => setFreezeOpen(false)}
          onConfirm={() => setFreezeOpen(false)}
        />
      )}
    </>
  )
}
