/**
 * クレームの画面に出す「返品・返還請求」の欄（2026-09-25 の持ち主の指示 §4-⑥）。
 *
 * **返還請求書の中身は変えません。**ここでするのは、
 *   - そのお客様の請求書を選んで、返還請求書の画面へ渡すこと
 *   - このクレームから出した返還請求書を、ここに並べること
 * だけです。金額・消費税・在庫の戻しは、これまでどおり返還請求書の側の決まりです。
 *
 * **連携を使わない会社・請求書を見る権限の無い人には、この欄ごと出ません。**
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { docLinkApi } from '../api/bizlink'
import { Badge, Notice, formatYen } from './ui'
import { jpDate } from '../api/people'

export function ClaimCredits({ claimID }: { claimID: number }) {
  const [picking, setPicking] = useState(false)
  const { data } = useQuery({
    queryKey: ['claim-credits', claimID],
    queryFn: () => docLinkApi.claimCredits(claimID),
    staleTime: 30_000,
  })
  if (!data?.available) return null

  const notes = data.credit_notes ?? []
  const invoices = data.invoices ?? []

  return (
    <div className="card">
      <h2>返品・返還請求</h2>
      <p className="text-sm text-weak">
        返還請求書を出しただけでは、<strong>在庫は動きません</strong>。
        返品された品物を在庫へ戻すか、使えないので捨てるかは、返還請求書の画面で決めます。
        決めていない行があるときは、下の「返品の品物」に出ます。
      </p>

      {notes.length === 0 ? (
        <p className="text-weak">
          このクレームから返還請求書を出していません。返品や値引きでお金を返すときは、
          下から元の請求書を選びます。
        </p>
      ) : (
        <>
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>番号</th><th>種類</th><th>元の請求書</th><th>返した日</th>
                  <th className="num">金額（税込）</th><th>状態</th><th>返品の品物</th>
                </tr>
              </thead>
              <tbody>
                {notes.map((n) => (
                  <tr key={n.id}>
                    <td className="mono nowrap"><Link to={`/credit-notes/${n.id}`}>{n.credit_no}</Link></td>
                    <td>{n.kind_label}</td>
                    <td className="mono nowrap">
                      <Link to={`/invoices/${n.invoice_id}`}>{n.invoice_no}</Link>
                    </td>
                    <td className="nowrap">{jpDate(n.credited_on)}</td>
                    <td className="num">{formatYen(n.total)}</td>
                    <td>
                      {n.status === 'cancelled'
                        ? <Badge tone="red">{n.status_label}</Badge>
                        : <Badge tone="green">{n.status_label}</Badge>}
                    </td>
                    <td>
                      {n.kind !== 'return' || n.status === 'cancelled' ? (
                        <span className="text-weak">—</span>
                      ) : n.stock_pending > 0 ? (
                        <>
                          <Badge tone="orange">扱いを決めていません（{n.stock_pending} 行）</Badge>{' '}
                          <Link className="btn btn-sm" to={`/credit-notes/${n.id}`}>在庫へ戻す</Link>
                        </>
                      ) : (
                        <Badge tone="green">扱いを決めました</Badge>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="text-sm text-weak">
            このクレームで返した合計：<strong>{formatYen(data.returned)}</strong>
            （取り消したものは数えていません）
          </p>
        </>
      )}

      {invoices.length > 0 && !picking && (
        <button type="button" className="btn" onClick={() => setPicking(true)}>
          返品・値引きで返す（返還請求書を出す）
        </button>
      )}

      {picking && (
        <div className="card">
          <Notice tone="info">
            返す元の請求書を選びます。次の画面で、返す明細・数量・金額を入れて発行します。
            <strong>発行するまで、金額は動きません。</strong>
          </Notice>
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>請求書</th><th>請求日</th><th className="num">請求額（税込）</th>
                  <th className="num">返した額</th><th></th>
                </tr>
              </thead>
              <tbody>
                {invoices.map((i) => (
                  <tr key={i.id}>
                    <td className="mono nowrap"><Link to={`/invoices/${i.id}`}>{i.invoice_no}</Link></td>
                    <td className="nowrap">{jpDate(i.issued_on)}</td>
                    <td className="num">{formatYen(i.total)}</td>
                    <td className="num">
                      {i.credited > 0 ? formatYen(i.credited) : <span className="text-weak">—</span>}
                    </td>
                    <td>
                      <Link className="btn btn-sm" to={`/invoices/${i.id}/credit-notes/new?claim=${claimID}`}>
                        この請求書から返す
                      </Link>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => setPicking(false)}>閉じる</button>
        </div>
      )}

      {invoices.length === 0 && data.customer_id === 0 && (
        <p className="text-sm text-weak">
          このクレームにはお客様が結び付いていないため、返す元の請求書を選べません。
          「直す」からお客様を選ぶと、ここに請求書が並びます。
        </p>
      )}
    </div>
  )
}
