/**
 * 定期請求（保守契約・顧問料など、毎月同じ請求）。2026-09-25 の持ち主の指示。
 *
 * **作られるのは、いつもの請求書（下書き）**。発行・承認・取消は請求書の画面で行う。
 * 勝手にメールは送らないし、口座引落しもしない。
 *
 * **発行済みの請求書は、ひな型を直しても変わらない。**明細を直すと新しい「版」になり、
 * 「いつから使うか」の月から効く。
 */
import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  DAY_POLICIES, RECURRING_STATUSES, TAX_CATEGORIES, emptyRecurringLine, recurringApi,
} from '../../api/recurring'
import type { RecurringLineInput } from '../../api/recurring'
import { todayISO } from '../../api/sales'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, StatusBadge, TextAreaField, TextField,
  formatDate, formatYen,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'
import { CustomerSelect } from '../../components/sales'

const TONE: Record<string, string> = { active: 'green', paused: 'orange', ended: 'gray' }

/* ------------------------------------------------------------ 一覧 */

export function RecurringListPage() {
  const [status, setStatus] = useState('')
  const { data, isLoading, error } = useQuery({
    queryKey: ['recurring', { status }],
    queryFn: () => recurringApi.list({ status: status || undefined }),
  })
  const items = data?.items ?? []
  const due = data?.due ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>定期請求</h1>
        <Link className="btn btn-primary" to="/recurring-invoices/new">定期請求を作る</Link>
      </header>

      {due.length > 0 && (
        <Notice tone="warn" title={`まだ作っていない請求が ${due.length} 件あります`}>
          <p>
            親機が止まっていたぶんも含めて、ここに出ます。
            それぞれの定期請求を開いて「まとめて作る」を押すと、
            <strong>対象の期間を示したうえで</strong>作れます。
          </p>
          <ul className="list">
            {due.slice(0, 10).map((d) => (
              <li key={`${d.recurring_id}-${d.period_key}`}>
                <Link to={`/recurring-invoices/${d.recurring_id}`}>{d.title}</Link>
                　{d.period_key} ぶん（発行日 {formatDate(d.issue_on)}）
              </li>
            ))}
            {due.length > 10 && <li className="text-weak">ほか {due.length - 10} 件</li>}
          </ul>
        </Notice>
      )}

      <div className="filters">
        <SelectField
          label="状態" value={status} onChange={setStatus}
          options={[{ value: '', label: 'すべて' }, ...RECURRING_STATUSES]}
        />
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}

      {!isLoading && items.length === 0 && (
        <EmptyState
          title="定期請求がありません"
          hint="毎月同じ請求（保守契約・顧問料・家賃など）を登録すると、自動で請求書の下書きを作ります。"
          action={<Link className="btn btn-primary" to="/recurring-invoices/new">定期請求を作る</Link>}
        />
      )}

      {items.length > 0 && (
        <table className="table">
          <thead>
            <tr><th>名前</th><th>お客様</th><th>周期</th><th>次に作る日</th><th>状態</th></tr>
          </thead>
          <tbody>
            {items.map((r) => (
              <tr key={r.id}>
                <td><Link to={`/recurring-invoices/${r.id}`}>{r.title}</Link></td>
                <td>{r.customer_name}</td>
                <td>{r.interval_months === 1 ? '毎月' : `${r.interval_months} か月ごと`}
                  　{r.issue_day >= 31 ? '月末' : `${r.issue_day} 日`}</td>
                <td>{r.next_issue_on ? formatDate(r.next_issue_on) : <span className="text-weak">—</span>}</td>
                <td><StatusBadge status={TONE[r.status] ?? 'gray'} label={r.status_label} /></td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  )
}

/* ------------------------------------------------------------ 作る・直す */

export function RecurringEditPage() {
  const { id } = useParams<{ id: string }>()
  const recId = Number(id ?? 0)
  const isNew = !recId
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()

  const [title, setTitle] = useState('')
  const [customerId, setCustomerId] = useState(0)
  const [interval, setInterval] = useState(1)
  const [startOn, setStartOn] = useState(todayISO)
  const [endOn, setEndOn] = useState('')
  const [issueDay, setIssueDay] = useState(31)
  const [dayPolicy, setDayPolicy] = useState('last_day')
  const [dueMonthOffset, setDueMonthOffset] = useState(1)
  const [dueDay, setDueDay] = useState(31)
  const [note, setNote] = useState('')
  const [effectiveFrom, setEffectiveFrom] = useState('')
  const [lines, setLines] = useState<RecurringLineInput[]>([emptyRecurringLine()])
  const [loaded, setLoaded] = useState(false)

  const { data, isLoading } = useQuery({
    queryKey: ['recurring', recId],
    queryFn: () => recurringApi.get(recId),
    enabled: !isNew,
  })

  useEffect(() => {
    if (!data?.recurring || loaded) return
    const r = data.recurring
    setTitle(r.title); setCustomerId(r.customer_id); setInterval(r.interval_months)
    setStartOn(r.start_on); setEndOn(r.end_on ?? ''); setIssueDay(r.issue_day)
    setDayPolicy(r.day_policy); setDueMonthOffset(r.due_month_offset); setDueDay(r.due_day)
    setNote(r.note)
    setLines((r.lines ?? []).map((l) => ({
      item_name: l.item_name, spec: l.spec, quantity_milli: l.quantity_milli,
      unit: l.unit, unit_price: l.unit_price, tax_category: l.tax_category, note: l.note,
    })))
    setLoaded(true)
  }, [data, loaded])

  const save = useMutation({
    mutationFn: () => {
      const input = {
        title, customer_id: customerId, interval_months: interval, start_on: startOn, end_on: endOn,
        issue_day: issueDay, day_policy: dayPolicy, due_month_offset: dueMonthOffset, due_day: dueDay,
        note, lines, effective_from: effectiveFrom,
      }
      return isNew ? recurringApi.create(input) : recurringApi.update(recId, input)
    },
    onSuccess: (res) => {
      queryClient.invalidateQueries({ queryKey: ['recurring'] })
      feedback.succeed('保存しました')
      navigate(`/recurring-invoices/${res.recurring.id}`)
    },
  })

  const set = (i: number, patch: Partial<RecurringLineInput>) =>
    setLines((l) => l.map((x, n) => (n === i ? { ...x, ...patch } : x)))

  if (!isNew && isLoading) return <Loading />

  return (
    <div className="page">
      <header className="page-head"><h1>{isNew ? '定期請求を作る' : '定期請求を直す'}</h1></header>
      <ErrorBox error={save.error} />
      <SavedBanner message={feedback.message} onClose={feedback.clear} />

      {!isNew && (
        <Notice tone="info" title="発行済みの請求書は書き換わりません">
          明細を直すと<strong>新しい版</strong>になり、下の「いつから使うか」の月から効きます。
          すでに作った請求書はそのまま残ります。
        </Notice>
      )}

      <section className="card">
        <TextField label="名前（必須）" value={title} onChange={setTitle}
          placeholder="例）〇〇保守契約" error={fieldErr(save.error, 'title')} />
        <CustomerSelect value={customerId} onChange={setCustomerId} required
          error={fieldErr(save.error, 'customer_id')} />
        <div className="row">
          <TextField label="何か月ごと" type="number" value={String(interval)}
            onChange={(v) => setInterval(Number(v) || 1)} error={fieldErr(save.error, 'interval_months')} />
          <TextField label="開始日（必須）" type="date" value={startOn} onChange={setStartOn}
            error={fieldErr(save.error, 'start_on')} />
          <TextField label="終了日（空なら終わりなし）" type="date" value={endOn} onChange={setEndOn}
            error={fieldErr(save.error, 'end_on')} />
        </div>
        <div className="row">
          <TextField label="発行日（31 は月末）" type="number" value={String(issueDay)}
            onChange={(v) => setIssueDay(Number(v) || 1)} error={fieldErr(save.error, 'issue_day')} />
          <SelectField label="その日が無い月は" value={dayPolicy} onChange={setDayPolicy} options={DAY_POLICIES} />
        </div>
        <div className="row">
          <TextField label="支払期日（何か月後）" type="number" value={String(dueMonthOffset)}
            onChange={(v) => setDueMonthOffset(Number(v) || 0)} />
          <TextField label="支払期日（何日。31 は月末）" type="number" value={String(dueDay)}
            onChange={(v) => setDueDay(Number(v) || 1)} />
        </div>
        <TextAreaField label="請求書に載せる備考" value={note} onChange={setNote} rows={2} />
      </section>

      <section className="card">
        <h2>明細</h2>
        {lines.map((l, i) => (
          <div className="entry" key={i}>
            <div className="row">
              <TextField label="品名（必須）" value={l.item_name} onChange={(v) => set(i, { item_name: v })}
                error={fieldErr(save.error, `lines[${i}].item_name`)} />
              <TextField label="数量" type="number" value={String(l.quantity_milli / 1000)}
                onChange={(v) => set(i, { quantity_milli: Math.round((Number(v) || 0) * 1000) })} />
              <TextField label="単位" value={l.unit} onChange={(v) => set(i, { unit: v })} />
              <TextField label="単価" type="number" value={String(l.unit_price)}
                onChange={(v) => set(i, { unit_price: Number(v) || 0 })}
                error={fieldErr(save.error, `lines[${i}].unit_price`)} />
              <SelectField label="税区分" value={l.tax_category}
                onChange={(v) => set(i, { tax_category: v })} options={TAX_CATEGORIES} />
            </div>
            {lines.length > 1 && (
              <button type="button" className="btn btn-sm btn-danger"
                onClick={() => setLines((x) => x.filter((_, n) => n !== i))}>この行を消す</button>
            )}
          </div>
        ))}
        <button type="button" className="btn" onClick={() => setLines((l) => [...l, emptyRecurringLine()])}>
          行を足す
        </button>
      </section>

      {!isNew && (
        <section className="card">
          <TextField label="いつから使うか（年月）" value={effectiveFrom} onChange={setEffectiveFrom}
            placeholder="例）2026-10"
            hint="空なら最初から。将来の月を入れると、その月ぶんから新しい明細で作ります" />
        </section>
      )}

      <div className="actions">
        <SaveButton type="button" onClick={() => save.mutate()} busy={save.isPending}>保存する</SaveButton>
        <Link className="btn" to={isNew ? '/recurring-invoices' : `/recurring-invoices/${recId}`}>やめる</Link>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------ 詳細 */

export function RecurringDetailPage() {
  const { id } = useParams<{ id: string }>()
  const recId = Number(id)
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()

  const { data, isLoading, error } = useQuery({
    queryKey: ['recurring', recId],
    queryFn: () => recurringApi.get(recId),
  })
  const r = data?.recurring
  const refresh = () => queryClient.invalidateQueries({ queryKey: ['recurring'] })

  const setStatus = useMutation({
    mutationFn: (status: string) => recurringApi.setStatus(recId, status),
    onSuccess: () => { feedback.succeed('変えました'); refresh() },
  })
  const generate = useMutation({
    mutationFn: (body: { period_key?: string; all?: boolean }) => recurringApi.generate(recId, body),
    onSuccess: (res) => {
      const made = res.results.filter((x) => x.created).length
      feedback.succeed(made > 0 ? `請求書を ${made} 通 作りました（下書き）` : '作る対象がありませんでした')
      refresh()
    },
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!r) return null

  const runs = r.runs ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>{r.title}</h1>
        <StatusBadge status={TONE[r.status] ?? 'gray'} label={r.status_label} />
      </header>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={setStatus.error ?? generate.error} />

      <section className="card">
        <dl className="detail">
          <dt>お客様</dt><dd><Link to={`/customers/${r.customer_id}`}>{r.customer_name}</Link></dd>
          <dt>周期</dt>
          <dd>{r.interval_months === 1 ? '毎月' : `${r.interval_months} か月ごと`}
            　発行日 {r.issue_day >= 31 ? '月末' : `${r.issue_day} 日`}
            　（その日が無い月は{r.day_policy === 'skip' ? '作らない' : '末日にする'}）</dd>
          <dt>期間</dt>
          <dd>{formatDate(r.start_on)} 〜 {r.end_on ? formatDate(r.end_on) : '終わりなし'}</dd>
          <dt>次に作る日</dt>
          <dd>{r.next_issue_on ? formatDate(r.next_issue_on) : <span className="text-weak">—</span>}</dd>
        </dl>
      </section>

      {r.preview && (
        <section className="card">
          <h2>次に作る請求書</h2>
          {r.preview.skip_reason
            ? <Notice tone="warn" title="作れません">{r.preview.skip_reason}</Notice>
            : (
              <>
                <p>
                  {r.preview.period_key} ぶん／発行日 {formatDate(r.preview.issue_on)}／
                  支払期日 {formatDate(r.preview.due_on)}
                </p>
                <table className="table">
                  <thead><tr><th>品名</th><th>数量</th><th>単価</th><th>税率</th><th>金額</th></tr></thead>
                  <tbody>
                    {(r.preview.lines ?? []).map((l, i) => (
                      <tr key={i}>
                        <td>{l.item_name}</td><td>{l.quantity_text}</td>
                        <td>{formatYen(l.unit_price)}</td><td>{l.tax_rate}%</td>
                        <td>{formatYen(l.amount)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
                <p>小計 {formatYen(r.preview.subtotal)}／消費税 {formatYen(r.preview.tax_total)}／
                  <strong>合計 {formatYen(r.preview.total)}</strong></p>
              </>
            )}
        </section>
      )}

      <div className="actions">
        <Link className="btn" to={`/recurring-invoices/${r.id}/edit`}>直す</Link>
        {r.status === 'active' && (
          <>
            <button type="button" className="btn btn-primary" disabled={generate.isPending}
              onClick={() => generate.mutate({ all: true })}>
              まだ作っていないぶんを、まとめて作る
            </button>
            <button type="button" className="btn" disabled={setStatus.isPending}
              onClick={() => setStatus.mutate('paused')}>一時停止する</button>
          </>
        )}
        {r.status === 'paused' && (
          <button type="button" className="btn btn-primary" disabled={setStatus.isPending}
            onClick={() => setStatus.mutate('active')}>再開する</button>
        )}
        {r.status !== 'ended' && (
          <button type="button" className="btn btn-danger" disabled={setStatus.isPending}
            onClick={() => setStatus.mutate('ended')}>終了する</button>
        )}
      </div>

      <section className="card">
        <h2>作った記録</h2>
        {runs.length === 0 && <p className="text-weak">まだありません。</p>}
        {runs.length > 0 && (
          <table className="table">
            <thead><tr><th>期間</th><th>発行日</th><th>結果</th><th>請求書</th><th>金額</th></tr></thead>
            <tbody>
              {runs.map((n) => (
                <tr key={n.id}>
                  <td>{n.period_key}</td>
                  <td>{formatDate(n.issue_on)}</td>
                  <td>
                    {n.status === 'generated'
                      ? <Badge tone="green">作りました</Badge>
                      : <><Badge tone="gray">作りませんでした</Badge>{n.reason && ` ${n.reason}`}</>}
                  </td>
                  <td>{n.invoice_id ? <Link to={`/invoices/${n.invoice_id}`}>{n.invoice_no}</Link> : '—'}</td>
                  <td>{n.invoice_total != null ? formatYen(n.invoice_total) : '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    </div>
  )
}

function fieldErr(error: unknown, name: string): string | undefined {
  const e = error as { fields?: Record<string, string> } | null
  return e?.fields?.[name]
}
