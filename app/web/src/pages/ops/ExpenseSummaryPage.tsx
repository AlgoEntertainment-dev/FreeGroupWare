/**
 * 経費の月ごとの集計: 承認された経費を、区分（科目）・部署・社員ごとに、月ごとの合計（税込・税抜）で見る。Excel / CSV で保存できる。
 * 数えるのは承認済み（精算待ち）と精算済みの経費（精算した日で数えるときは精算済みだけ）。見られる範囲はサーバーが決める。
 */
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import { todayISO } from '../../api/sales'
import { ExportButtons } from '../../components/ExportButtons'
import { EmptyState, ErrorBox, Loading, Notice, formatYen } from '../../components/ui'
import { useListParams } from '../../components/sales'
import { Tabs } from './common'
import { addMonthsYM, monthLabel, monthOptions, monthsBetween } from './exportPeriod'

interface SummaryAmount {
  gross: number
  net: number
  tax: number
  count: number
}

interface SummaryRow {
  key: string
  label: string
  sub: string
  months: SummaryAmount[]
  total: SummaryAmount
}

interface ExpenseSummary {
  from: string
  to: string
  basis: 'spent' | 'paid'
  months: string[]
  by_category: SummaryRow[]
  by_department: SummaryRow[]
  by_employee: SummaryRow[]
  totals: SummaryRow
}

interface SummaryResponse {
  summary: ExpenseSummary
  scope_label: string
  max_months: number
}

type GroupBy = 'category' | 'department' | 'employee'

const GROUPS: { value: GroupBy; label: string; head: string }[] = [
  { value: 'category', label: '区分（科目）ごと', head: '区分' },
  { value: 'department', label: '部署ごと', head: '部署' },
  { value: 'employee', label: '社員ごと', head: '社員' },
]

const BASES = [
  { value: 'spent', label: '使った日で数える', desc: '明細の「使った日」の月に入れます。承認済み（精算待ち）と精算済みの経費を数えます。' },
  { value: 'paid', label: '精算した日で数える', desc: '経費を精算した日（支払った日）の月に入れます。精算済みの経費だけを数えます。' },
]

/** 一度に集計できる月の数（サーバーと同じ）。 */
const MAX_MONTHS = 24

export function ExpenseSummaryPage() {
  const list = useListParams()
  const today = todayISO()
  const to = list.get('to') || today.slice(0, 7)
  const from = list.get('from') || addMonthsYM(to, -5)
  const basis = list.get('basis') === 'paid' ? 'paid' : 'spent'
  const groupParam = list.get('group')
  const group: GroupBy = groupParam === 'department' || groupParam === 'employee' ? groupParam : 'category'
  const showNet = list.get('amount') === 'net'
  const months = monthsBetween(from, to)
  const valid = months >= 1 && months <= MAX_MONTHS
  const params = query({ from, to, basis: basis === 'paid' ? 'paid' : undefined })
  const { data, isLoading, error } = useQuery({
    queryKey: ['expense-summary', params],
    queryFn: () => api.get<SummaryResponse>(`/api/expenses/summary${params}`),
    enabled: valid,
  })
  const s = data?.summary
  const rows = !s ? [] : group === 'department' ? s.by_department : group === 'employee' ? s.by_employee : s.by_category
  const groupInfo = GROUPS.find((g) => g.value === group) ?? { value: 'category', label: '区分（科目）ごと', head: '区分' }
  const options = monthOptions(today, 36)
  const pick = (a: SummaryAmount) => (showNet ? a.net : a.gross)
  const exportPath = `/api/expenses/summary/export${query({ from, to, basis: basis === 'paid' ? 'paid' : undefined, group_by: group })}`

  return (
    <>
      <div className="page-header">
        <div>
          <p className="text-sm mb-0"><Link to="/expenses">← 経費の一覧へ</Link></p>
          <h1>経費の月ごとの集計</h1>
          <p className="page-description">承認された経費を、月ごとに区分（科目）・部署・社員でまとめます。会計ソフトへの入力や、毎月の確認に使えます。</p>
        </div>
        <div className="spacer" />
        {valid && <ExportButtons path={exportPath} label={`経費の月ごとの集計（${groupInfo.label}・税込と税抜）`} />}
      </div>

      <div className="card">
        <h2>集計の条件</h2>
        <div className="seg" role="radiogroup" aria-label="月の数え方">
          {BASES.map((b) => (
            <button
              key={b.value} type="button" role="radio" aria-checked={basis === b.value}
              className={`seg-item${basis === b.value ? ' active' : ''}`}
              onClick={() => list.set({ basis: b.value === 'spent' ? undefined : b.value })}
            >
              <strong>{b.label}</strong>
              <span className="text-sm">{b.desc}</span>
            </button>
          ))}
        </div>
        <div className="toolbar" style={{ marginTop: 16 }}>
          <label className="inline-field">
            いつから
            <select value={from} onChange={(e) => list.set({ from: e.target.value })}>
              {options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
            </select>
          </label>
          <span>〜</span>
          <label className="inline-field">
            いつまで
            <select value={to} onChange={(e) => list.set({ to: e.target.value })}>
              {options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
            </select>
          </label>
          <label className="inline-field">
            金額
            <select value={showNet ? 'net' : 'gross'} onChange={(e) => list.set({ amount: e.target.value === 'net' ? 'net' : undefined })}>
              <option value="gross">税込で見る</option>
              <option value="net">税抜で見る</option>
            </select>
          </label>
        </div>
        {!valid && (
          <Notice tone="warn" title="期間を選び直してください">
            「いつまで」は「いつから」と同じ月か、後の月にしてください（一度に {MAX_MONTHS} か月まで集計できます）。
          </Notice>
        )}
      </div>

      <Tabs value={group} onChange={(v) => list.set({ group: v === 'category' ? undefined : v })} items={GROUPS.map((g) => ({ value: g.value, label: g.label }))} />

      <div className="card">
        <ErrorBox error={error} />
        {!valid || error ? null : isLoading || !s ? <Loading /> : (
          <>
            <div className="stat-grid">
              <div className="stat stat-strong"><div className="stat-label">期間の合計（税込）</div><div className="stat-value">{formatYen(s.totals.total.gross)}</div></div>
              <div className="stat"><div className="stat-label">税抜</div><div className="stat-value">{formatYen(s.totals.total.net)}</div></div>
              <div className="stat"><div className="stat-label">消費税</div><div className="stat-value">{formatYen(s.totals.total.tax)}</div></div>
              <div className="stat"><div className="stat-label">明細の件数</div><div className="stat-value">{s.totals.total.count} 件</div></div>
            </div>
            <h2 style={{ marginTop: 16 }}>
              {groupInfo.label}・{showNet ? '税抜' : '税込'}（{monthLabel(s.from)}〜{monthLabel(s.to)}・{basis === 'paid' ? '精算した日で数える' : '使った日で数える'}）
            </h2>
            {rows.length === 0 ? (
              <EmptyState icon="🧾" title="この期間に数える経費はありません" hint="承認された経費だけを数えます。期間や数え方を変えてみてください。" />
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th>{groupInfo.head}</th>
                      {group === 'employee' && <th>部署</th>}
                      {s.months.map((m) => <th key={m} className="num nowrap">{monthLabel(m)}</th>)}
                      <th className="num">合計</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((r) => (
                      <tr key={r.key}>
                        <td className="nowrap">{r.label}</td>
                        {group === 'employee' && <td className="nowrap">{r.sub}</td>}
                        {r.months.map((a, i) => (
                          <td key={`${r.key}-${s.months[i] ?? i}`} className="num">
                            {a.count ? formatYen(pick(a)) : <span className="text-weak">—</span>}
                          </td>
                        ))}
                        <td className="num"><strong>{formatYen(pick(r.total))}</strong></td>
                      </tr>
                    ))}
                  </tbody>
                  <tfoot>
                    <tr className="row-total">
                      <th colSpan={group === 'employee' ? 2 : 1}>合計</th>
                      {s.totals.months.map((a, i) => <td key={`total-${s.months[i] ?? i}`} className="num">{formatYen(pick(a))}</td>)}
                      <td className="num">{formatYen(pick(s.totals.total))}</td>
                    </tr>
                  </tfoot>
                </table>
              </div>
            )}
          </>
        )}
      </div>

      <Notice tone="info" title="数え方について">
        <ul className="mb-0">
          <li>数えるのは、承認済み（精算待ち）と精算済みの経費です（「精算した日で数える」ときは精算済みだけ）。下書き・承認待ち・差戻し・却下・取下げの経費は数えません。</li>
          <li>税抜の金額は、明細ごとに税込の金額と税率（10%・8%・0%）から計算しています（1 円未満は四捨五入。案件の原価と同じ計算）。消費税は税込と税抜の差です。</li>
          <li>部署は、申請した人のいまの部署で数えます。</li>
          {data && <li>あなたが見られる範囲（{data.scope_label}）の経費だけを集計しています。</li>}
        </ul>
      </Notice>
    </>
  )
}
