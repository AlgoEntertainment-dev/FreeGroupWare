/**
 * 受注書・注文請書。
 *
 * 受注の内容（何を・いくらで・いつまでに）が決まったことを、お客様に渡せる帳票にする。
 * 発行した時点の内容で固定し、あとから変えない。受注が変わったときは新しい版を出し、前の版は「差し替え済み」で残る。
 */
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { DocAction, Order, OrderAck } from '../../api/sales'
import { todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import {
  Badge, ErrorBox, Loading, Notice, SelectField, TextAreaField, TextField,
  formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'
import {
  ActionBar, DocStatusBadge, IssuedDocument, ReasonDialog, deptText, downloadFile, openDocument, useFlash,
  useNavigateAfterSave,
} from '../../components/sales'

const KINDS = [
  { value: 'confirmation', label: '受注書（ご注文を承ったことを、こちらから知らせる）' },
  { value: 'acceptance', label: '注文請書（お客様の注文書に対してお返しする請書）' },
]

/* ------------------------------------------------------------ 発行 */

export function OrderAckNewPage() {
  const { id } = useParams<{ id: string }>()
  const orderId = Number(id)
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const after = useNavigateAfterSave()
  const issueKey = useSubmitKey()

  const [kind, setKind] = useState('confirmation')
  const [issuedOn, setIssuedOn] = useState(todayISO)
  const [poNo, setPoNo] = useState('')
  const [poOn, setPoOn] = useState('')
  const [deliveryTerms, setDeliveryTerms] = useState('')
  const [paymentTerms, setPaymentTerms] = useState('')
  const [note, setNote] = useState('')

  const { data: order, isLoading, error } = useQuery({
    queryKey: ['order', orderId],
    queryFn: () => api.get<Order>(`/api/orders/${orderId}`),
  })

  const issue = useMutation({
    mutationFn: () => issueKey.run((request_key) => api.post<{ id: number }>(`/api/orders/${orderId}/acknowledgements`, {
      request_key, kind, issued_on: issuedOn, customer_po_no: poNo, customer_po_on: poOn,
      delivery_terms: deliveryTerms, payment_terms: paymentTerms, note,
    })),
    onSuccess: async (res) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['order', orderId] }),
        queryClient.invalidateQueries({ queryKey: ['orders'] }),
      ])
      after.go(`/order-acks/${res.id}`, { saved: '発行しました。PDF を印刷するか、お客様へお渡しください。' })
    },
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!order) return null

  const already = (order.acks ?? []).filter((a) => a.status === 'issued')

  return (
    <>
      <div className="page-header">
        <div>
          <h1>受注書・注文請書を発行する</h1>
          <p className="page-description">
            受注 <span className="mono">{order.order_no}</span>　{order.customer_name}　{order.subject}
          </p>
        </div>
      </div>

      {already.length > 0 && (
        <Notice tone="warn" title="この受注には、すでに発行した帳票があります">
          <p className="mb-0">
            {already.map((a) => `${a.kind_label} ${a.ack_no}（第${a.revision}版）`).join('、')} を発行しています。
            ここで発行すると新しい版になり、前の版は「差し替え済み」になります（前の版の記録と帳票は残ります）。
          </p>
        </Notice>
      )}

      <div className="card">
        <h2>1. 出す帳票を選ぶ</h2>
        <SelectField
          label="種類" value={kind} onChange={setKind}
          options={KINDS}
          hint="お客様から注文書をもらったときは「注文請書」、こちらから承りの連絡をするときは「受注書」を選びます。"
        />
        {kind === 'acceptance' && (
          <Notice tone="info" title="注文請書と収入印紙">
            <p className="mb-0">
              工事・製作などの請負の注文請書は課税文書（第2号文書）に当たることがあり、
              紙に印刷してお渡しする場合は収入印紙が必要になることがあります。
              PDF のまま電子でお渡しする場合は不要とされています。
              金額と貼る額は、国税庁の「印紙税額の一覧表」でお確かめください（このアプリは印紙税の額を判断しません）。
            </p>
          </Notice>
        )}
        <div className="form-row">
          <TextField label="発行日" type="date" value={issuedOn} onChange={setIssuedOn} required />
        </div>
      </div>

      <div className="card">
        <h2>2. 帳票に書き添えること（すべて任意）</h2>
        <div className="form-row">
          <TextField label="御注文書番号" value={poNo} onChange={setPoNo} placeholder="例）PO-2026-0007"
            hint="お客様からもらった注文書の番号があれば入れます。" />
          <TextField label="御注文日" type="date" value={poOn} onChange={setPoOn} />
        </div>
        <div className="form-row">
          <TextField label="納期" value={deliveryTerms} onChange={setDeliveryTerms}
            placeholder={order.due_on ? `空なら受注の納期（${formatDate(order.due_on)}）を書きます` : '例）ご注文から 2 週間'} />
          <TextField label="お支払い条件" value={paymentTerms} onChange={setPaymentTerms} placeholder="例）月末締め翌月末払い" />
        </div>
        <TextAreaField label="備考（帳票に印字）" value={note} onChange={setNote} rows={3} />
      </div>

      <div className="card">
        <h2>3. 内容を確かめて発行する</h2>
        <p className="text-sm text-weak">
          明細と金額は、いまの受注の内容（税込 {formatYen(order.total)}）をそのまま写します。
          発行すると、その時点の内容で固定されます（あとで受注を直しても、この帳票は変わりません）。
        </p>
        <ErrorBox error={issue.error} />
        <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
          <button type="button" className="btn" onClick={() => navigate(`/orders/${orderId}`)}>やめる</button>
          <SaveButton type="button" busy={issue.isPending} busyLabel="発行しています…" onClick={() => issue.mutate()}>
            この内容で発行する
          </SaveButton>
        </div>
      </div>
    </>
  )
}

/* ------------------------------------------------------------ 詳細 */

export function OrderAckDetailPage() {
  const { id } = useParams<{ id: string }>()
  const ackID = Number(id)
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  useFlash(saved)
  const [cancelling, setCancelling] = useState(false)
  const navigate = useNavigate()

  const { data: ack, isLoading, error } = useQuery({
    queryKey: ['order-ack', ackID],
    queryFn: () => api.get<OrderAck>(`/api/order-acks/${ackID}`),
  })

  const cancelKey = useSubmitKey()
  const cancel = useMutation({
    mutationFn: (reason: string) => cancelKey.run((request_key) => api.post(`/api/order-acks/${ackID}/cancel`, {
      reason, version: ack?.version ?? 0, request_key,
    })),
    onSuccess: async () => {
      setCancelling(false)
      saved.succeed('取り消しました。記録と、発行した時点の内容は残ります。')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['order-ack', ackID] }),
        queryClient.invalidateQueries({ queryKey: ['order', ack?.order_id] }),
      ])
    },
  })

  const onAction = (a: DocAction) => {
    switch (a.key) {
      case 'pdf':
        openDocument(`/api/order-acks/${ackID}/pdf`)
        break
      case 'excel':
        downloadFile(`/api/order-acks/${ackID}/xlsx`)
        break
      case 'cancel':
        setCancelling(true)
        break
      case 'open_order':
        navigate(`/orders/${ack?.order_id}`)
        break
    }
  }

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!ack) return null

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            {ack.kind_label} <span className="mono">{ack.ack_no}</span>{' '}
            <DocStatusBadge status={ack.status === 'issued' ? 'issued' : 'cancelled'} label={ack.status_label} />{' '}
            {ack.revision > 1 && <Badge tone="blue">第{ack.revision}版</Badge>}
          </h1>
          <p className="page-description">{ack.customer_name}　受注 {ack.order_no}</p>
        </div>
        <div className="spacer" />
        <div className="doc-amount">{formatYen(ack.total)}<span className="text-sm text-weak">（税込）</span></div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      {ack.status === 'cancelled' && (
        <Notice tone="warn" title="この帳票は取り消されています">
          <p className="mb-0">
            {formatDateTime(ack.cancelled_at)}　理由：{ack.cancel_reason || '（記録なし）'}。
            お客様にお渡しした分は、回収するか破棄をお願いしてください。
          </p>
        </Notice>
      )}
      {ack.status === 'superseded' && (
        <Notice tone="info" title="新しい版に差し替えました">
          <p className="mb-0">
            新しい版は{' '}
            {ack.superseded_by_id
              ? <Link to={`/order-acks/${ack.superseded_by_id}`} className="mono">{ack.superseded_by_no}</Link>
              : <span className="mono">{ack.superseded_by_no}</span>}
            {' '}です。この版の記録と帳票は、そのまま残ります。
          </p>
        </Notice>
      )}
      {ack.stamp_duty_notice && ack.status === 'issued' && (
        <Notice tone="info" title="収入印紙について">
          <p className="mb-0">{ack.stamp_duty_notice}</p>
        </Notice>
      )}

      <div className="card">
        <h2>次にできること</h2>
        <ActionBar actions={ack.actions} onAction={onAction} busy={cancel.isPending} />
        <ErrorBox error={cancel.error} />
      </div>

      <div className="two-col">
        <div className="card">
          <h2>この帳票のこと</h2>
          <table className="kv">
            <tbody>
              <tr><th>元の受注</th><td><Link to={`/orders/${ack.order_id}`} className="mono">{ack.order_no}</Link></td></tr>
              <tr><th>お客様</th><td><Link to={`/customers/${ack.customer_id}`}>{ack.customer_name}</Link></td></tr>
              <tr><th>種類</th><td>{ack.kind_label}</td></tr>
              <tr><th>発行日</th><td>{formatDate(ack.issued_on)}</td></tr>
              <tr><th>版</th><td>第{ack.revision}版{ack.supersedes_no && `（${ack.supersedes_no} を差し替え）`}</td></tr>
              {ack.customer_po_no && <tr><th>御注文書番号</th><td className="mono">{ack.customer_po_no}</td></tr>}
              {ack.delivery_terms && <tr><th>納期</th><td>{ack.delivery_terms}</td></tr>}
              {ack.payment_terms && <tr><th>お支払い条件</th><td>{ack.payment_terms}</td></tr>}
              <tr><th>担当部署（自社）</th><td>{deptText(ack.department_name)}</td></tr>
              {ack.issued_at && <tr><th>発行</th><td>{formatDateTime(ack.issued_at)}</td></tr>}
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>金額（発行した時点）</h2>
          <div className="totals-box">
            <table>
              <tbody>
                <tr><th>小計（税抜）</th><td>{formatYen(ack.subtotal)}</td></tr>
                {ack.discount > 0 && <tr><th>値引き（税抜）</th><td>-{formatYen(ack.discount)}</td></tr>}
                <tr><th>消費税</th><td>{formatYen(ack.tax_total)}</td></tr>
                <tr className="grand"><th>合計（税込）</th><td>{formatYen(ack.total)}</td></tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      {/* 発行した時点で固定した内容（PDF・Excel と同じ） */}
      <IssuedDocument frozen={ack.frozen} />

      {ack.note && (
        <div className="card">
          <h2>備考（帳票に印字）</h2>
          <p className="mb-0" style={{ whiteSpace: 'pre-wrap' }}>{ack.note}</p>
        </div>
      )}

      {cancelling && (
        <ReasonDialog
          title="この帳票を取り消しますか？"
          message={(
            <p>
              {ack.kind_label} {ack.ack_no}（{formatYen(ack.total)}）を取り消します。
              記録と、発行した時点の内容は残ります。出し直すときは、受注の画面からもう一度発行してください。
            </p>
          )}
          label="取り消す理由"
          placeholder="例）お客様のご都合で、内容をやり直すため"
          confirmLabel="取り消す"
          busy={cancel.isPending}
          error={cancel.error}
          onCancel={() => setCancelling(false)}
          onConfirm={(reason) => cancel.mutate(reason)}
        />
      )}
    </>
  )
}
