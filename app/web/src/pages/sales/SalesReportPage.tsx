/** 売上集計（受注日・納品日・入金日の 3 基準）。 */
import { useQuery } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { ComparisonResponse, SalesReport } from '../../api/sales'
import { ErrorBox, Loading, Notice, formatDate, formatYen } from '../../components/ui'
import { ExportButtons } from '../../components/ExportButtons'
import { useListParams } from '../../components/sales'

const BASES = [
  { value: 'order', label: '受注日ベース', desc: '注文を受けた日で数えます。営業の成果の目安になります。' },
  { value: 'delivery', label: '納品日ベース', desc: '品物・作業を納めた日で数えます。会計の売上に近い考え方です。' },
  { value: 'payment', label: '入金日ベース', desc: 'お金が入った日で数えます。資金繰りの確認に使います。' },
]

const GROUPS = [
  { value: 'month', label: '月別' },
  { value: 'day', label: '日別' },
  { value: 'year', label: '年別' },
  { value: 'customer', label: 'お客様別' },
  { value: 'staff', label: '担当者別' },
  { value: 'department', label: '部署別' },
  { value: 'item', label: '品目別' },
]

function rowLabel(groupBy: string, label: string): string {
  if (groupBy === 'month' && /^\d{4}-\d{2}$/.test(label)) return `${label.slice(0, 4)}年${Number(label.slice(5, 7))}月`
  if (groupBy === 'year' && /^\d{4}$/.test(label)) return `${label}年`
  if (groupBy === 'day') return formatDate(label)
  return label
}

export function SalesReportPage() {
  const list = useListParams()
  const basis = list.get('basis', 'order')
  const rawGroupBy = list.get('group_by', 'month')
  // 入金日ベースは品目別に分けられない（入金は請求書ごと。サーバーも断る）。古いリンクなどで両方が指定されていたら月別で集計する
  const groupBy = basis === 'payment' && rawGroupBy === 'item' ? 'month' : rawGroupBy
  const from = list.get('from')
  const to = list.get('to')
  const params = { basis, group_by: groupBy, from, to }

  const report = useQuery({
    queryKey: ['sales-report', basis, groupBy, from, to],
    queryFn: () => api.get<SalesReport>(`/api/sales/report${query(params)}`),
  })
  const comparison = useQuery({
    queryKey: ['sales-comparison', from, to],
    queryFn: () => api.get<ComparisonResponse>(`/api/sales/comparison${query({ from, to })}`),
  })

  const rep = report.data
  const rows = rep?.rows ?? []
  const maxAmount = Math.max(1, ...rows.map((r) => r.amount))
  const basisInfo = BASES.find((b) => b.value === basis) ?? BASES[0]
  const isPayment = basis === 'payment'
  // 当初売上・値引き・返品・取消・純売上を混ぜない
  const b = rep?.breakdown ?? {
    gross_excluding: 0, doc_discount: 0, taxable_excluding: 0, tax: 0, gross_including: 0,
    return_excluding: 0, return_tax: 0, return_including: 0,
    credit_discount_excluding: 0, credit_discount_tax: 0, credit_discount_including: 0,
    net_excluding: 0, net_tax: 0, net_including: 0,
    cancelled_including: 0, cancelled_count: 0, rates: [], credit_note_count: 0, credit_timing: '',
  }
  const ar = rep?.receivable
  // 表の合計は、行をそのまま足す（品目別は税抜、ほかは税込。内訳の欄は、いつも税込・税抜を分けて出す）
  const sum = rows.reduce(
    (a, r) => ({
      returns: a.returns + r.returns, discounts: a.discounts + r.discounts,
      net: a.net + r.net_amount, cancelled: a.cancelled + r.cancelled,
    }),
    { returns: 0, discounts: 0, net: 0, cancelled: 0 },
  )

  return (
    <>
      <div className="page-header">
        <div>
          <h1>売上集計</h1>
          <p className="page-description">
            同じ取引でも「いつの売上とみなすか」で数字が変わります。目的に合わせて基準を選んでください。
          </p>
        </div>
        <div className="spacer" />
        <ExportButtons path={`/api/sales/report/export${query(params)}`} label={`売上集計（${basisInfo?.label ?? ''}）`} />
      </div>

      <div className="card">
        <h2>集計の条件</h2>
        <div className="seg" role="radiogroup" aria-label="集計の基準">
          {BASES.map((b) => (
            <button
              key={b.value} type="button" role="radio" aria-checked={basis === b.value}
              className={`seg-item${basis === b.value ? ' active' : ''}`}
              onClick={() => list.set({
                basis: b.value === 'order' ? '' : b.value,
                ...(b.value === 'payment' && groupBy === 'item' ? { group_by: '' } : {}),
              })}
            >
              <strong>{b.label}</strong>
              <span className="text-sm">{b.desc}</span>
            </button>
          ))}
        </div>
        <div className="toolbar" style={{ marginTop: 16 }}>
          <label className="inline-field">
            期間
            <input
              type="date" value={from || rep?.from || ''} aria-label="期間のはじめ"
              onChange={(e) => list.set({ from: e.target.value })}
            />
          </label>
          <span>〜</span>
          <input
            type="date" value={to || rep?.to || ''} aria-label="期間のおわり"
            onChange={(e) => list.set({ to: e.target.value })}
          />
          <label className="inline-field">
            集計の単位
            <select value={groupBy} onChange={(e) => list.set({ group_by: e.target.value === 'month' ? '' : e.target.value })}>
              {GROUPS.filter((g) => basis !== 'payment' || g.value !== 'item').map((g) => <option key={g.value} value={g.value}>{g.label}</option>)}
            </select>
          </label>
          {basis === 'payment' && <span className="text-sm text-weak">入金日ベースでは、品目別には分けられません（入金は請求書ごとのため）。</span>}
          {(from || to) && (
            <button type="button" className="btn btn-sm" onClick={() => list.set({ from: '', to: '' })}>
              今年度に戻す
            </button>
          )}
        </div>
      </div>

      <ErrorBox error={report.error} />

      <div className="card">
        <h2>
          {rep ? `${rep.basis_label}・${rep.group_label}（${formatDate(rep.from)} 〜 ${formatDate(rep.to)}）` : '集計結果'}
        </h2>
        {report.isLoading ? (
          <Loading />
        ) : !rep ? null : rows.length === 0 ? (
          <p className="text-weak">この条件の売上はありません。売上は、受注・納品・入金の記録から集計します（この画面では入力しません）。</p>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>{rep.group_label.replace('別', '')}</th>
                  <th className="num">{isPayment ? '入金額' : '当初売上'}（{rep.amount_label.replace('金額', '')}）</th>
                  <th aria-hidden="true" style={{ width: '20%' }}></th>
                  <th className="num">返品</th>
                  <th className="num">値引き</th>
                  <th className="num">{isPayment ? '入金額（純）' : '純売上'}</th>
                  <th className="num">取消</th>
                  <th className="num">件数</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((r) => (
                  <tr key={r.key || r.label}>
                    <td>{rowLabel(rep.group_by, r.label)}</td>
                    <td className="num">{formatYen(r.amount)}</td>
                    <td aria-hidden="true">
                      <span className="bar" style={{ width: `${Math.round((Math.max(r.amount, 0) / maxAmount) * 100)}%` }} />
                    </td>
                    <td className="num">{r.returns > 0 ? `-${formatYen(r.returns)}` : '—'}</td>
                    <td className="num">{r.discounts > 0 ? `-${formatYen(r.discounts)}` : '—'}</td>
                    <td className="num">{formatYen(r.net_amount)}</td>
                    <td className="num">{r.cancelled > 0 ? formatYen(r.cancelled) : '—'}</td>
                    <td className="num">{r.count}</td>
                  </tr>
                ))}
              </tbody>
              <tfoot>
                {/* 合計は、上の行をそのまま足したもの（品目別は税抜、ほかは税込。行と食い違わないように） */}
                <tr className="total-row">
                  <th>合計</th>
                  <td className="num">{formatYen(rep.total)}</td>
                  <td></td>
                  <td className="num">{sum.returns > 0 ? `-${formatYen(sum.returns)}` : '—'}</td>
                  <td className="num">{sum.discounts > 0 ? `-${formatYen(sum.discounts)}` : '—'}</td>
                  <td className="num">{formatYen(sum.net)}</td>
                  <td className="num">{sum.cancelled > 0 ? formatYen(sum.cancelled) : '—'}</td>
                  <td className="num">{rep.count}</td>
                </tr>
              </tfoot>
            </table>
          </div>
        )}
        {rep && rep.notes.length > 0 && (
          <Notice tone="info" title="この数字の見かた">
            <ul>{rep.notes.map((n) => <li key={n}>{n}</li>)}</ul>
          </Notice>
        )}
      </div>

      {rep && (
        <div className="card">
          <h2>内訳（当初売上・値引き・返品・取消・純売上）</h2>
          <p className="text-sm text-weak">{b.credit_timing}</p>
          <div className="two-col">
            <div className="totals-box">
              <table>
                <tbody>
                  {isPayment ? (
                    <>
                      <tr><th>入金額（税込）</th><td>{formatYen(b.gross_including)}</td></tr>
                      <tr className="sub"><th>返品（返還請求書。入金からは引きません）</th><td>-{formatYen(b.return_including)}</td></tr>
                      <tr className="sub"><th>値引き・割戻し（返還請求書。同上）</th><td>-{formatYen(b.credit_discount_including)}</td></tr>
                      <tr className="grand"><th>受け取ったお金（税込）</th><td>{formatYen(b.net_including)}</td></tr>
                    </>
                  ) : (
                    <>
                      <tr><th>当初売上（税抜）</th><td>{formatYen(b.gross_excluding)}</td></tr>
                      {b.doc_discount > 0 && <tr className="sub"><th>伝票の値引き（税抜）</th><td>-{formatYen(b.doc_discount)}</td></tr>}
                      <tr className="sub"><th>対価の額（税抜）</th><td>{formatYen(b.taxable_excluding)}</td></tr>
                      <tr className="sub"><th>消費税</th><td>{formatYen(b.tax)}</td></tr>
                      <tr><th>当初売上（税込）</th><td>{formatYen(b.gross_including)}</td></tr>
                      <tr className="sub"><th>返品（税込）</th><td>-{formatYen(b.return_including)}</td></tr>
                      <tr className="sub"><th>値引き・割戻し（税込）</th><td>-{formatYen(b.credit_discount_including)}</td></tr>
                      <tr className="grand"><th>純売上（税込）</th><td>{formatYen(b.net_including)}</td></tr>
                      <tr className="sub"><th>純売上（税抜）</th><td>{formatYen(b.net_excluding)}</td></tr>
                    </>
                  )}
                  <tr className="sub">
                    <th>取消（当初売上に入れていません）</th>
                    <td>{b.cancelled_including > 0 ? `${formatYen(b.cancelled_including)}（${b.cancelled_count}件）` : '—'}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div>
              <h3>税率ごとの金額</h3>
              {(b.rates ?? []).length === 0 ? (
                <p className="text-weak">この基準では、税率ごとの内訳を出しません（入金は税率に分けられないため）。</p>
              ) : (
                <table className="data">
                  <thead>
                    <tr><th>税率</th><th className="num">対価の額（税抜）</th><th className="num">消費税</th><th className="num">返還等（税抜）</th><th className="num">差引（税抜）</th></tr>
                  </thead>
                  <tbody>
                    {(b.rates ?? []).map((r) => (
                      <tr key={r.tax_rate}>
                        <td>{r.tax_rate === 8 ? '8%（軽減税率）' : r.tax_rate === 0 ? '非課税・不課税' : `${r.tax_rate}%`}</td>
                        <td className="num">{formatYen(r.taxable)}</td>
                        <td className="num">{formatYen(r.tax)}</td>
                        <td className="num">{r.credit_taxable > 0 ? `-${formatYen(r.credit_taxable)}` : '—'}</td>
                        <td className="num">{formatYen(r.net_taxable)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
              <p className="text-sm text-weak mb-0">
                返品・値引き（返還請求書）は {b.credit_note_count} 件です。
              </p>
            </div>
          </div>
        </div>
      )}

      {ar && (
        <div className="card">
          <h2>売掛残高（{formatDate(ar.as_of)} 時点・税込）</h2>
          <div className="totals-box">
            <table>
              <tbody>
                <tr><th>請求済み（発行した請求書 {ar.invoice_count} 件）</th><td>{formatYen(ar.invoiced)}</td></tr>
                <tr className="sub"><th>返還済み（返品・値引き）</th><td>-{formatYen(ar.credited)}</td></tr>
                <tr className="sub"><th>入金済み</th><td>-{formatYen(ar.paid)}</td></tr>
                <tr className="grand"><th>未入金（売掛残高）</th><td>{formatYen(ar.outstanding)}</td></tr>
                <tr className="sub">
                  <th>うち支払期限を過ぎているもの</th>
                  <td>{ar.overdue > 0 ? `${formatYen(ar.overdue)}（${ar.overdue_count}件）` : '—'}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <p className="text-sm text-weak mb-0">
            発行した請求書（取り消したものを除く）のうち、この日までのものを数えています。
            入金・返還も、この日までのものだけを引いています。
          </p>
        </div>
      )}

      <div className="card">
        <h2>3 つの基準を並べて見る（月別・税込）</h2>
        <ErrorBox error={comparison.error} />
        {comparison.data?.limited && (
          <Notice tone="info">
            <p className="mb-0">見る権限の範囲（担当部署）の伝票だけを集計しています。ほかの部署の金額は含みません。</p>
          </Notice>
        )}
        {comparison.isLoading ? (
          <Loading />
        ) : !comparison.data || comparison.data.rows.length === 0 ? (
          <p className="text-weak mb-0">この期間の売上はありません。売上は、受注・納品・入金の記録から集計します（この画面では入力しません）。</p>
        ) : (
          <>
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr><th>月</th><th className="num">受注日ベース</th><th className="num">納品日ベース</th><th className="num">入金日ベース</th></tr>
                </thead>
                <tbody>
                  {comparison.data.rows.map((r) => (
                    <tr key={r.month}>
                      <td>{rowLabel('month', r.month)}</td>
                      <td className="num">{formatYen(r.order)}</td>
                      <td className="num">{formatYen(r.delivery)}</td>
                      <td className="num">{formatYen(r.payment)}</td>
                    </tr>
                  ))}
                </tbody>
                <tfoot>
                  <tr className="total-row">
                    <th>合計</th>
                    <td className="num">{formatYen(comparison.data.totals.order)}</td>
                    <td className="num">{formatYen(comparison.data.totals.delivery)}</td>
                    <td className="num">{formatYen(comparison.data.totals.payment)}</td>
                  </tr>
                </tfoot>
              </table>
            </div>
            <p className="text-sm text-weak mb-0">
              受注したのに納品がまだの分、納品したのに入金がまだの分があると、基準ごとの数字が違います。
              取り消した受注・納品・入金は含みません。1 つの取引を二重に数えることはありません。
            </p>
          </>
        )}
      </div>

    </>
  )
}
