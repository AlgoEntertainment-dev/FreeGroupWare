/**
 * 資金繰り（入るお金と出るお金の予定）。2026-09-25 の持ち主の指示。
 *
 * **銀行とはつながっていません。**ここに出る残高は、記録した入出金から計算した
 * 見込みです。実際の銀行の残高ではありません。開始残高はご自身で入れてください。
 *
 * 新しい記録は作りません。すでにある請求書・入金・買掛・支払を読んで並べるだけです。
 */
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import { todayISO } from '../../api/sales'
import { Link } from 'react-router-dom'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, TextField, formatDate, formatYen,
} from '../../components/ui'

type CashRow = {
  period: string
  period_label: string
  in_planned: number
  out_planned: number
  in_actual: number
  out_actual: number
  in_forecast: number
  out_forecast: number
  balance: number
}

/** 内訳の 1 行（どの請求・どの買掛でそうなったか） */
type CashItem = {
  kind: 'in_plan' | 'out_plan' | 'in_actual' | 'out_actual'
  id: number
  no: string
  party: string
  on: string
  amount: number
  settled: number
  remaining: number
  overdue: boolean
  path: string
  note: string
}

type CashDetail = {
  from: string
  to: string
  items: CashItem[] | null
  balance_note: string
}

const KIND_LABEL: Record<string, string> = {
  in_plan: '入る予定', out_plan: '出る予定', in_actual: '入った', out_actual: '出した',
}

type CashReport = {
  unit: string
  from: string
  to: string
  opening: number
  rows: CashRow[] | null
  overdue: { in_count: number; in_amount: number; out_count: number; out_amount: number }
  can_see_in: boolean
  can_see_out: boolean
  forecast: boolean
  balance_note: string
}

/** 月のはじめの日（YYYY-MM-01）。 */
function firstOfMonth(date: string): string {
  return `${date.slice(0, 8)}01`
}

/** n か月後の月末。 */
function endOfMonthsAhead(first: string, n: number): string {
  const y = Number(first.slice(0, 4))
  const m = Number(first.slice(5, 7))
  const d = new Date(Date.UTC(y, m + n, 0))
  return d.toISOString().slice(0, 10)
}

export function CashflowPage() {
  const today = todayISO()
  const [from, setFrom] = useState(firstOfMonth(today))
  const [to, setTo] = useState(endOfMonthsAhead(firstOfMonth(today), 5))
  const [unit, setUnit] = useState('month')
  const [opening, setOpening] = useState('0')
  const [forecast, setForecast] = useState(false)
  // 内訳を開いている期間（期間の行を押すと開きます）
  const [openPeriod, setOpenPeriod] = useState<{ from: string; to: string; label: string } | null>(null)

  const params = query({
    from, to, unit, opening: Number(opening) || 0, forecast: forecast ? '1' : undefined,
  })
  const { data, isLoading, error } = useQuery({
    queryKey: ['cashflow', params],
    queryFn: () => api.get<CashReport>(`/api/cashflow${params}`),
  })

  const detail = useQuery({
    queryKey: ['cashflow-detail', openPeriod?.from, openPeriod?.to],
    queryFn: () => api.get<CashDetail>(
      `/api/cashflow/detail${query({ from: openPeriod?.from, to: openPeriod?.to })}`),
    enabled: Boolean(openPeriod),
  })

  /** その期間の内訳を開く（月なら月末まで、日ならその日だけ） */
  const openDetail = (period: string, label: string) => {
    if (openPeriod?.from === (unit === 'day' ? period : `${period}-01`)) {
      setOpenPeriod(null)
      return
    }
    if (unit === 'day') {
      setOpenPeriod({ from: period, to: period, label })
      return
    }
    const y = Number(period.slice(0, 4))
    const m = Number(period.slice(5, 7))
    const last = new Date(Date.UTC(y, m, 0)).toISOString().slice(0, 10)
    setOpenPeriod({ from: `${period}-01`, to: last, label })
  }

  const rows = data?.rows ?? []
  const seeIn = data?.can_see_in ?? false
  const seeOut = data?.can_see_out ?? false

  const total = rows.reduce(
    (a, r) => ({
      inP: a.inP + r.in_planned, outP: a.outP + r.out_planned,
      inA: a.inA + r.in_actual, outA: a.outA + r.out_actual,
      inF: a.inF + r.in_forecast, outF: a.outF + r.out_forecast,
    }),
    { inP: 0, outP: 0, inA: 0, outA: 0, inF: 0, outF: 0 },
  )

  return (
    <div className="page">
      <header className="page-head">
        <h1>資金繰り</h1>
      </header>

      <Notice tone="warn" title="銀行とはつながっていません">
        <p className="mb-0">
          ここに出る残高は、<strong>この仕組みに記録した入出金から計算した見込み</strong>です。
          実際の銀行の残高ではありません。開始残高はご自身で入れてください。
          記録していない入出金・手数料・税金などは入っていません。
        </p>
      </Notice>

      <div className="filters">
        <TextField label="いつから" type="date" value={from} onChange={setFrom} />
        <TextField label="いつまで" type="date" value={to} onChange={setTo} />
        <SelectField label="まとめ方" value={unit} onChange={setUnit}
          options={[{ value: 'month', label: '月ごと' }, { value: 'day', label: '日ごと' }]} />
        <TextField
          label="開始残高" type="number" value={opening} onChange={setOpening}
          hint="いま手元にあるお金を入れると、見込みの残高が出ます。空（0）のままでも使えます。"
        />
        <label className="check">
          <input type="checkbox" checked={forecast} onChange={(e) => setForecast(e.target.checked)} />
          まだ確定していない受注・発注も入れる（別の欄に出ます）
        </label>
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}

      {data && (data.overdue.in_count > 0 || data.overdue.out_count > 0) && (
        <Notice tone="warn" title="期日を過ぎたものがあります">
          <ul className="list mb-0">
            {seeIn && data.overdue.in_count > 0 && (
              <li>入金待ち：{data.overdue.in_count} 件・{formatYen(data.overdue.in_amount)}</li>
            )}
            {seeOut && data.overdue.out_count > 0 && (
              <li>支払い待ち：{data.overdue.out_count} 件・{formatYen(data.overdue.out_amount)}</li>
            )}
          </ul>
        </Notice>
      )}

      {!isLoading && rows.length === 0 && (
        <EmptyState
          title="この期間に、入るお金・出るお金の予定がありません"
          hint="請求書を発行するか、仕入を計上すると、ここに予定が出ます。"
        />
      )}

      {rows.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>期間</th>
                {seeIn && <th className="num">入る予定</th>}
                {seeIn && <th className="num">入った</th>}
                {seeOut && <th className="num">出る予定</th>}
                {seeOut && <th className="num">出した</th>}
                {forecast && seeIn && <th className="num">見込み（受注）</th>}
                {forecast && seeOut && <th className="num">見込み（発注）</th>}
                <th className="num">見込み残高</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.period}>
                  <td className="nowrap">
                    <button type="button" className="btn btn-sm"
                      aria-label={`${r.period_label} の内訳を見る`}
                      onClick={() => openDetail(r.period, r.period_label)}>
                      {r.period_label}
                    </button>
                  </td>
                  {seeIn && <td className="num">{formatYen(r.in_planned)}</td>}
                  {seeIn && <td className="num">{r.in_actual ? formatYen(r.in_actual) : <span className="text-weak">—</span>}</td>}
                  {seeOut && <td className="num">{formatYen(r.out_planned)}</td>}
                  {seeOut && <td className="num">{r.out_actual ? formatYen(r.out_actual) : <span className="text-weak">—</span>}</td>}
                  {forecast && seeIn && <td className="num text-weak">{formatYen(r.in_forecast)}</td>}
                  {forecast && seeOut && <td className="num text-weak">{formatYen(r.out_forecast)}</td>}
                  <td className="num">
                    {r.balance < 0
                      ? <Badge tone="red">{formatYen(r.balance)}</Badge>
                      : <strong>{formatYen(r.balance)}</strong>}
                  </td>
                </tr>
              ))}
              <tr className="grand">
                <th>合計</th>
                {seeIn && <td className="num">{formatYen(total.inP)}</td>}
                {seeIn && <td className="num">{formatYen(total.inA)}</td>}
                {seeOut && <td className="num">{formatYen(total.outP)}</td>}
                {seeOut && <td className="num">{formatYen(total.outA)}</td>}
                {forecast && seeIn && <td className="num text-weak">{formatYen(total.inF)}</td>}
                {forecast && seeOut && <td className="num text-weak">{formatYen(total.outF)}</td>}
                <td></td>
              </tr>
            </tbody>
          </table>
        </div>
      )}

      {openPeriod && (
        <div className="card">
          <h2>{openPeriod.label} の内訳</h2>
          <p className="text-sm text-weak">
            予定は<strong>残り</strong>（請求額から入金済み・返還済みを引いたもの）で数えています。
            取り消した請求書・仕入・支払は出しません。
          </p>
          <ErrorBox error={detail.error} />
          {detail.isLoading && <Loading />}
          {!detail.isLoading && (detail.data?.items ?? []).length === 0 && (
            <p className="text-weak">この期間の入出金はありません。</p>
          )}
          {(detail.data?.items ?? []).length > 0 && (
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th>種類</th><th>番号</th><th>相手</th><th>日付</th>
                    <th className="num">金額</th><th className="num">入った・払った</th>
                    <th className="num">残り</th><th></th>
                  </tr>
                </thead>
                <tbody>
                  {(detail.data?.items ?? []).map((x) => (
                    <tr key={`${x.kind}-${x.id}`}>
                      <td className="nowrap">{KIND_LABEL[x.kind]}</td>
                      <td className="mono nowrap"><Link to={x.path}>{x.no}</Link></td>
                      <td>{x.party || <span className="text-weak">—</span>}</td>
                      <td className="nowrap">
                        {formatDate(x.on)}
                        {x.overdue && <> <Badge tone="red">期日を過ぎています</Badge></>}
                      </td>
                      <td className="num">{formatYen(x.amount)}</td>
                      <td className="num">
                        {x.kind === 'in_plan' || x.kind === 'out_plan'
                          ? (x.settled > 0
                            ? <Badge tone="blue">{formatYen(x.settled)}</Badge>
                            : <span className="text-weak">—</span>)
                          : <span className="text-weak">—</span>}
                      </td>
                      <td className="num">
                        {x.kind === 'in_plan' || x.kind === 'out_plan'
                          ? <strong>{formatYen(x.remaining)}</strong>
                          : <span className="text-weak">—</span>}
                      </td>
                      <td className="text-sm text-weak">{x.note}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <button type="button" className="btn btn-sm" onClick={() => setOpenPeriod(null)}>閉じる</button>
        </div>
      )}

      {data && (
        <p className="text-sm text-weak">
          {data.balance_note}
          {!seeIn && '　※ 請求書を見る権限が無いため、入るお金は出していません。'}
          {!seeOut && '　※ 買掛を見る権限が無いため、出るお金は出していません。'}
        </p>
      )}
    </div>
  )
}
