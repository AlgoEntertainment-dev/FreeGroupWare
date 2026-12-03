/**
 * 返還請求書（返品・値引き）の申請。
 *
 * 会社の設定で「返還請求書の発行に承認が要る」ときに使う。承認されるまで返還請求書は作らず、
 * 売上（請求書の残高・売上の集計）も在庫も動かない。承認されると、その時点の金額で発行する。
 */
import { Link, useParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { CreditRequest } from '../../api/sales'
import { Badge, ErrorBox, Loading, Notice, formatDate, formatDateTime, formatYen } from '../../components/ui'
import { deptText } from '../../components/sales'

const STATUS_TONE: Record<string, 'green' | 'blue' | 'gray' | 'red'> = {
  issued: 'green', pending: 'blue', draft: 'gray', returned: 'red', rejected: 'red', withdrawn: 'gray',
}

export function CreditRequestPage() {
  const { id } = useParams<{ id: string }>()
  const requestID = Number(id)

  const { data: req, isLoading, error } = useQuery({
    queryKey: ['credit-note-request', requestID],
    queryFn: () => api.get<CreditRequest>(`/api/credit-note-requests/${requestID}`),
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!req) return null

  return (
    <>
      <div className="page-header">
        <div>
          <h1>
            返品・値引きの申請{' '}
            <Badge tone={STATUS_TONE[req.status] ?? 'gray'}>{req.status_label}</Badge>{' '}
            <Badge tone="blue">{req.kind_label}</Badge>
          </h1>
          <p className="page-description">
            {req.customer_name}　請求書 <Link to={`/invoices/${req.invoice_id}`} className="mono">{req.invoice_no}</Link>
          </p>
        </div>
        <div className="spacer" />
        <div className="doc-amount">{formatYen(req.total)}<span className="text-sm text-weak">（税込）</span></div>
      </div>

      {req.status === 'pending' && (
        <Notice tone="info" title="承認されるまで、まだ何も動いていません">
          <p className="mb-0">
            承認されるまで返還請求書は作りません（番号も採りません）。
            請求書の残高・売上の集計・在庫も、そのままです。承認されると、その時点の金額で発行します。
          </p>
        </Notice>
      )}
      {req.status === 'issued' && req.credit_note_id && (
        <Notice tone="ok" title="承認されたので、返還請求書を発行しました">
          <p className="mb-0">
            返還請求書 <Link to={`/credit-notes/${req.credit_note_id}`} className="mono">{req.credit_no}</Link>
            （{formatYen(req.total)}）を {formatDateTime(req.issued_at)} に発行しました。
            返品の品物の扱いは、その画面で決めます。
          </p>
        </Notice>
      )}
      {(req.status === 'returned' || req.status === 'rejected') && (
        <Notice tone="warn" title={req.status === 'returned' ? '差し戻されました' : '却下されました'}>
          <p className="mb-0">返還請求書は発行していません。内容を直して、もう一度申請してください。</p>
        </Notice>
      )}

      <div className="two-col">
        <div className="card">
          <h2>申請の内容</h2>
          <table className="kv">
            <tbody>
              <tr><th>元の請求書</th><td><Link to={`/invoices/${req.invoice_id}`} className="mono">{req.invoice_no}</Link></td></tr>
              <tr><th>お客様</th><td><Link to={`/customers/${req.customer_id}`}>{req.customer_name}</Link></td></tr>
              <tr><th>種類</th><td>{req.kind_label}</td></tr>
              <tr><th>返品・値引きの日</th><td>{formatDate(req.credited_on)}</td></tr>
              <tr><th>理由</th><td>{req.reason || '—'}</td></tr>
              <tr><th>担当部署（自社）</th><td>{deptText(req.department_name)}</td></tr>
              <tr><th>申請</th><td>{formatDateTime(req.created_at)}</td></tr>
            </tbody>
          </table>
        </div>
        <div className="card">
          <h2>見込みの金額</h2>
          <div className="totals-box">
            <table>
              <tbody>
                <tr><th>返還額（税抜）</th><td>{formatYen(req.subtotal)}</td></tr>
                <tr><th>消費税</th><td>{formatYen(req.tax_total)}</td></tr>
                <tr className="grand"><th>返還額（税込）</th><td>{formatYen(req.total)}</td></tr>
              </tbody>
            </table>
          </div>
          <p className="text-sm text-weak mb-0">
            申請した時点の金額です。承認のときに、そのときの請求書の残りで計算し直します。
          </p>
        </div>
      </div>

      <div className="card">
        <h2>返品・値引きの明細</h2>
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr><th className="col-no">No.</th><th>品名</th><th className="num">返品の数量</th><th className="num">値引きの金額（税抜）</th><th>メモ</th></tr>
            </thead>
            <tbody>
              {(req.lines ?? []).map((l) => (
                <tr key={l.id}>
                  <td className="col-no">{l.line_no}</td>
                  <td>{l.item_name}</td>
                  <td className="num">{l.quantity_milli > 0 ? l.quantity_text : '—'}</td>
                  <td className="num">{l.amount > 0 ? formatYen(l.amount) : '—'}</td>
                  <td className="text-sm">{l.note || '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>

      {req.approval && (
        <div className="card">
          <h2>承認の状況</h2>
          <table className="kv">
            <tbody>
              <tr><th>状態</th><td>{req.approval.status_label}</td></tr>
              <tr><th>いまの段階</th><td>{req.approval.step_name || '—'}</td></tr>
              <tr><th>承認する人</th><td>{(req.approval.assignees ?? []).join('、') || '—'}</td></tr>
              <tr><th>申請した人</th><td>{req.approval.requester_name}</td></tr>
              {req.approval.last_comment && <tr><th>コメント</th><td>{req.approval.last_comment}</td></tr>}
            </tbody>
          </table>
          <Link to={`/approvals/${req.approval.request_id}`} className="btn">承認の画面を開く</Link>
        </div>
      )}
    </>
  )
}
