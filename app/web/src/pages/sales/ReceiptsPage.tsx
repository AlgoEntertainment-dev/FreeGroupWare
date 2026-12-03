/**
 * 領収書。
 *
 * 代金を受け取った記録（入金）1 件につき 1 通を出す。分割の入金は、その回ごとに出す。
 * 金額は入金の額そのもので、画面から書き換えられない。同じ入金に 2 通目は出せない
 * （出し直すときは、いまの領収書を取り消してから作り直す）。
 */
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { DocAction, Payment, Receipt, ReceiptSummary } from '../../api/sales'
import { todayISO } from '../../api/sales'
import { useSubmitKey } from '../../api/submit'
import {
  Badge, ErrorBox, Loading, Notice, TextAreaField, TextField, formatDate, formatDateTime, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'
import {
  ActionBar, DocStatusBadge, IssuedDocument, ReasonDialog, deptText, downloadFile, openDocument, useFlash,
  useNavigateAfterSave,
} from '../../components/sales'

type PaymentReceipts = {
  receipts: ReceiptSummary[] | null
  stamp_notice: string
  stamp_from: number
  not_invoice_notice: string
}

/* ------------------------------------------------------------ 発行 */

export function ReceiptNewPage() {
  const { id } = useParams<{ id: string }>()
  const paymentId = Number(id)
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const after = useNavigateAfterSave()
  const issueKey = useSubmitKey()

  const [issuedOn, setIssuedOn] = useState(todayISO)
  const [addressedTo, setAddressedTo] = useState('')
  const [purpose, setPurpose] = useState('')
  const [note, setNote] = useState('')

  const { data, isLoading, error } = useQuery({
    queryKey: ['payment-receipts', paymentId],
    queryFn: () => api.get<PaymentReceipts>(`/api/payments/${paymentId}/receipts`),
  })
  // 入金の内容（金額・日付・お客様）は、入金の一覧から取る
  const { data: payments } = useQuery({
    queryKey: ['payments', { id: paymentId }],
    queryFn: () => api.get<{ items: Payment[] | null }>('/api/payments?limit=200&include_cancelled=1'),
  })
  const payment = (payments?.items ?? []).find((p) => p.id === paymentId)

  const issue = useMutation({
    mutationFn: () => issueKey.run((request_key) => api.post<{ id: number }>(`/api/payments/${paymentId}/receipts`, {
      request_key, issued_on: issuedOn, addressed_to: addressedTo, purpose, note,
    })),
    onSuccess: async (res) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['payment-receipts', paymentId] }),
        queryClient.invalidateQueries({ queryKey: ['payments'] }),
      ])
      after.go(`/receipts/${res.id}`, { saved: '領収書を発行しました。PDF を印刷するか、お客様へお渡しください。' })
    },
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />

  const live = (data?.receipts ?? []).find((r) => r.status === 'issued')
  const needStamp = payment ? payment.amount >= (data?.stamp_from ?? 50000) : false

  return (
    <>
      <div className="page-header">
        <div>
          <h1>領収書を発行する</h1>
          <p className="page-description">
            {payment
              ? <>{payment.customer_name}　{formatDate(payment.paid_on)} の入金 {formatYen(payment.amount)}（{payment.method_label}）</>
              : <>入金 #{paymentId}</>}
          </p>
        </div>
      </div>

      {live && (
        <Notice tone="warn" title="この入金には、すでに領収書を発行しています">
          <p className="mb-0">
            領収書 <Link to={`/receipts/${live.id}`} className="mono">{live.receipt_no}</Link>（{formatYen(live.amount)}）を
            {formatDate(live.issued_on)} に発行しています。
            同じ入金に 2 通目は出せません。出し直すときは、いまの領収書を取り消してから発行してください（取り消した記録は残ります）。
          </p>
        </Notice>
      )}

      <div className="card">
        <h2>1. 書く内容</h2>
        <div className="form-row">
          <TextField label="発行日" type="date" value={issuedOn} onChange={setIssuedOn} required />
          <TextField
            label="宛名" value={addressedTo} onChange={setAddressedTo}
            placeholder={payment ? `空なら「${payment.customer_name}」` : '空ならお客様の名前'}
            hint="お客様の正式な名前を書きます（「上様」は、相手先が分からなくなるため勧めません）。"
          />
        </div>
        <TextField
          label="但し書き" value={purpose} onChange={setPurpose}
          placeholder="空なら「請求書 … の代金として」"
          hint="「〜代として」の形で、何の代金かを書きます。"
        />
        <TextAreaField label="備考（帳票に印字）" value={note} onChange={setNote} rows={2} />
      </div>

      <div className="card">
        <h2>2. 確かめて発行する</h2>
        <p className="text-sm text-weak">
          領収金額は、この入金の額（{payment ? formatYen(payment.amount) : '—'}・税込）です。画面から変えられません。
          {data?.not_invoice_notice}
        </p>
        {needStamp && (
          <Notice tone="info" title="収入印紙について">
            <p className="mb-0">{data?.stamp_notice}</p>
          </Notice>
        )}
        <ErrorBox error={issue.error} />
        <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
          <button type="button" className="btn" onClick={() => navigate('/payments')}>やめる</button>
          <SaveButton
            type="button" busy={issue.isPending} disabled={Boolean(live)} busyLabel="発行しています…"
            onClick={() => issue.mutate()}
          >
            この内容で領収書を発行する
          </SaveButton>
        </div>
      </div>
    </>
  )
}

/* ------------------------------------------------------------ 詳細 */

export function ReceiptDetailPage() {
  const { id } = useParams<{ id: string }>()
  const receiptID = Number(id)
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  useFlash(saved)
  const [cancelling, setCancelling] = useState(false)

  const { data: rc, isLoading, error } = useQuery({
    queryKey: ['receipt', receiptID],
    queryFn: () => api.get<Receipt>(`/api/receipts/${receiptID}`),
  })

  const cancelKey = useSubmitKey()
  const cancel = useMutation({
    mutationFn: (reason: string) => cancelKey.run((request_key) => api.post(`/api/receipts/${receiptID}/cancel`, {
      reason, version: rc?.version ?? 0, request_key,
    })),
    onSuccess: async () => {
      setCancelling(false)
      saved.succeed('領収書を取り消しました。記録と、発行した時点の内容は残ります。同じ入金で出し直せます。')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['receipt', receiptID] }),
        queryClient.invalidateQueries({ queryKey: ['payments'] }),
      ])
    },
  })

  const onAction = (a: DocAction) => {
    switch (a.key) {
      case 'pdf':
        openDocument(`/api/receipts/${receiptID}/pdf`)
        break
      case 'excel':
        downloadFile(`/api/receipts/${receiptID}/xlsx`)
        break
      case 'cancel':
        setCancelling(true)
        break
    }
  }

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!rc) return null

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            領収書 <span className="mono">{rc.receipt_no}</span>{' '}
            <DocStatusBadge status={rc.status === 'issued' ? 'issued' : 'cancelled'} label={rc.status_label} />
            {rc.reissue_of_no && <> <Badge tone="blue">再発行</Badge></>}
          </h1>
          <p className="page-description">{rc.customer_name}　{formatDate(rc.paid_on)} の入金（{rc.method_label}）</p>
        </div>
        <div className="spacer" />
        <div className="doc-amount">{formatYen(rc.amount)}<span className="text-sm text-weak">（税込）</span></div>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      {rc.status === 'cancelled' && (
        <Notice tone="warn" title="この領収書は取り消されています">
          <p className="mb-0">
            {formatDateTime(rc.cancelled_at)}　理由：{rc.cancel_reason || '（記録なし）'}。
            お客様にお渡しした分は、回収するか破棄をお願いしてください。同じ入金で出し直せます。
          </p>
        </Notice>
      )}
      {rc.stamp_notice && rc.status === 'issued' && (
        <Notice tone="info" title="収入印紙について">
          <p className="mb-0">{rc.stamp_notice}</p>
        </Notice>
      )}

      <div className="card">
        <h2>次にできること</h2>
        <ActionBar actions={rc.actions} onAction={onAction} busy={cancel.isPending} />
        <ErrorBox error={cancel.error} />
      </div>

      <div className="two-col">
        <div className="card">
          <h2>この領収書のこと</h2>
          <table className="kv">
            <tbody>
              <tr><th>お客様</th><td><Link to={`/customers/${rc.customer_id}`}>{rc.customer_name}</Link></td></tr>
              <tr><th>宛名</th><td>{rc.addressed_to || rc.customer_name}</td></tr>
              <tr><th>但し書き</th><td>{rc.purpose || '—'}</td></tr>
              <tr><th>発行日</th><td>{formatDate(rc.issued_on)}</td></tr>
              <tr><th>受領日</th><td>{formatDate(rc.paid_on)}（{rc.method_label}）</td></tr>
              {rc.reissue_of_no && (
                <tr>
                  <th>再発行</th>
                  <td>
                    {rc.reissue_of_id
                      ? <Link to={`/receipts/${rc.reissue_of_id}`} className="mono">{rc.reissue_of_no}</Link>
                      : <span className="mono">{rc.reissue_of_no}</span>}
                    {' '}（取消）に代わるものです
                  </td>
                </tr>
              )}
              <tr><th>担当部署（自社）</th><td>{deptText(rc.department_name)}</td></tr>
              {rc.issued_at && <tr><th>発行</th><td>{formatDateTime(rc.issued_at)}</td></tr>}
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>この入金を充てた請求書</h2>
          {(rc.allocations ?? []).length === 0 ? (
            <p className="text-weak mb-0">どの請求書にも充てていない入金です（前受金など）。</p>
          ) : (
            <table className="data">
              <thead><tr><th>請求書</th><th className="num">充てた額</th></tr></thead>
              <tbody>
                {(rc.allocations ?? []).map((a) => (
                  <tr key={a.invoice_id}>
                    <td><Link to={`/invoices/${a.invoice_id}`} className="mono">{a.invoice_no}</Link></td>
                    <td className="num">{formatYen(a.amount)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <p className="text-sm text-weak mb-0">
            領収書は、代金を受け取ったことの証明です。消費税の仕入税額控除にお使いの書類は、請求書（適格請求書）をご覧ください。
          </p>
        </div>
      </div>

      {/* 発行した時点で固定した内容（PDF・Excel と同じ） */}
      <IssuedDocument frozen={rc.frozen} />

      {cancelling && (
        <ReasonDialog
          title="この領収書を取り消しますか？"
          message={(
            <p>
              領収書 {rc.receipt_no}（{formatYen(rc.amount)}）を取り消します。
              記録と、発行した時点の内容は残ります。取り消すと、同じ入金でもう一度発行できます。
            </p>
          )}
          label="取り消す理由"
          placeholder="例）宛名の誤りのため"
          confirmLabel="領収書を取り消す"
          busy={cancel.isPending}
          error={cancel.error}
          onCancel={() => setCancelling(false)}
          onConfirm={(reason) => cancel.mutate(reason)}
        />
      )}
    </>
  )
}
