/**
 * 営業日報（2026-09-25 の持ち主の指示）。
 *
 * その日にだれと何をして、どうなって、次に何をするか。
 *
 * **二重入力にしない。**顧客を選んだ明細は、顧客の「対応履歴」そのものとして残る。
 * 顧客の画面から入れた活動は、日報の「その日の活動を取り込む」から引き込める。
 *
 * ここでは営業パイプライン・売上予測・見込客の育成は扱わない（持ち主の指示）。
 */
import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ACTION_LABELS, ACTIVITY_KINDS, REPORT_STATUSES, emptyEntry, salesReportApi,
} from '../../api/salesReport'
import type { EntryInput } from '../../api/salesReport'
import { todayISO } from '../../api/sales'
import { ActivityDocs } from '../../components/ActivityDocs'
import {
  Badge, EmptyState, ErrorBox, Loading, Notice, SelectField, StatusBadge, TextAreaField, TextField,
  formatDate, formatDateTime,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'
import { CustomerSelect } from '../../components/sales'
import { useSession } from '../../app/SessionContext'

const STATUS_TONE: Record<string, string> = {
  draft: 'gray', submitted: 'blue', reviewed: 'green', returned: 'orange',
}

/* ------------------------------------------------------------ 一覧 */

export function SalesDailyReportsPage() {
  const session = useSession()
  // 社員として登録されていない利用者は、日報を書けない（見ることはできる）
  const canWrite = Boolean(session.user?.employee_id)
  const [params, setParams] = useSearchParams()
  const from = params.get('from') ?? ''
  const to = params.get('to') ?? ''
  const status = params.get('status') ?? ''
  const keyword = params.get('keyword') ?? ''
  const customerId = Number(params.get('customer_id') ?? 0)

  const setParam = (key: string, value: string) => {
    const next = new URLSearchParams(params)
    if (value) next.set(key, value)
    else next.delete(key)
    setParams(next, { replace: true })
  }

  const { data, isLoading, error } = useQuery({
    queryKey: ['sales-reports', { from, to, status, keyword, customerId }],
    queryFn: () => salesReportApi.list({
      from: from || undefined, to: to || undefined, status: status || undefined,
      keyword: keyword || undefined, customer_id: customerId || undefined, limit: 100,
    }),
  })

  return (
    <div className="page">
      <header className="page-head">
        <h1>営業日報</h1>
        {canWrite && <Link className="btn btn-primary" to="/sales-reports/new">日報を書く</Link>}
      </header>

      {!canWrite && (
        <Notice tone="info" title="この利用者では日報を書けません">
          <p className="mb-0">
            日報は社員ごとに残すため、社員として登録されている利用者だけが書けます（見ることはできます）。
            書けるようにするには、管理者にこの利用者と社員を結び付けてもらってください。
          </p>
        </Notice>
      )}

      <div className="filters">
        <TextField label="いつから" type="date" value={from} onChange={(v) => setParam('from', v)} />
        <TextField label="いつまで" type="date" value={to} onChange={(v) => setParam('to', v)} />
        <SelectField
          label="状態" value={status} onChange={(v) => setParam('status', v)}
          options={[{ value: '', label: 'すべて' }, ...REPORT_STATUSES]}
        />
        <TextField
          label="言葉で探す" value={keyword} onChange={(v) => setParam('keyword', v)}
          placeholder="活動の内容・結果・次の対応"
        />
      </div>

      <ErrorBox error={error} />
      {isLoading && <Loading />}

      {data && data.items.length === 0 && (
        <EmptyState
          title="日報がありません"
          hint={data.can_read_all ? '条件を変えるか、日報を書いてください。' : 'まだ日報を書いていません。'}
          action={<Link className="btn btn-primary" to="/sales-reports/new">日報を書く</Link>}
        />
      )}

      {data && data.items.length > 0 && (
        <table className="table">
          <thead>
            <tr>
              <th>日付</th><th>担当者</th><th>活動</th><th>状態</th><th>上長の確認</th>
            </tr>
          </thead>
          <tbody>
            {data.items.map((r) => (
              <tr key={r.id}>
                <td><Link to={`/sales-reports/${r.id}`}>{formatDate(r.report_date)}</Link></td>
                <td>{r.employee_name}{r.department_name && <span className="text-weak">（{r.department_name}）</span>}</td>
                <td className="text-weak">{r.summary || '—'}</td>
                <td><StatusBadge status={STATUS_TONE[r.status] ?? 'gray'} label={r.status_label} /></td>
                <td>
                  {r.reviewed_at
                    ? <>{r.reviewer_name}<span className="text-weak">（{formatDateTime(r.reviewed_at)}）</span></>
                    : <span className="text-weak">—</span>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {data && <p className="text-weak">{data.total} 件</p>}
    </div>
  )
}

/* ------------------------------------------------------------ 作る・直す */

export function SalesDailyReportEditPage() {
  const { id } = useParams<{ id: string }>()
  const reportId = Number(id ?? 0)
  const isNew = !reportId
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const feedback = useSaveFeedback()
  const session = useSession()

  const [reportDate, setReportDate] = useState(todayISO)
  const [summary, setSummary] = useState('')
  const [entries, setEntries] = useState<EntryInput[]>([emptyEntry()])
  const [reason, setReason] = useState('')
  const [loaded, setLoaded] = useState(false)

  const { data, isLoading, error } = useQuery({
    queryKey: ['sales-report', reportId],
    queryFn: () => salesReportApi.get(reportId),
    enabled: !isNew,
  })

  useEffect(() => {
    if (!data?.report || loaded) return
    const r = data.report
    setReportDate(r.report_date)
    setSummary(r.summary)
    setEntries((r.entries ?? []).map((e) => ({
      customer_id: e.customer_id, contact_id: e.contact_id, contact_name: e.contact_name,
      kind: e.kind, content: e.content, result: e.result,
      next_action: e.next_action, next_action_on: e.next_action_on,
      customer_activity_id: e.customer_activity_id,
    })))
    setLoaded(true)
  }, [data, loaded])

  // その日の、まだ日報に取り込んでいない活動記録
  const { data: open } = useQuery({
    queryKey: ['sales-report-open', reportDate],
    queryFn: () => salesReportApi.openActivities(reportDate),
    enabled: !!reportDate,
  })

  const needReason = !isNew && data?.report.status === 'submitted'

  const save = useMutation({
    mutationFn: () => {
      const input = { report_date: reportDate, summary, entries, reason }
      return isNew ? salesReportApi.create(input) : salesReportApi.update(reportId, input)
    },
    onSuccess: (res) => {
      queryClient.invalidateQueries({ queryKey: ['sales-reports'] })
      queryClient.invalidateQueries({ queryKey: ['sales-report'] })
      feedback.succeed('保存しました')
      navigate(`/sales-reports/${res.report.id}`)
    },
  })

  const update = (i: number, patch: Partial<EntryInput>) =>
    setEntries((list) => list.map((e, n) => (n === i ? { ...e, ...patch } : e)))

  const takeIn = (a: { id: number; customer_id: number; kind: string; summary: string; detail: string }) => {
    setEntries((list) => [...list.filter((e) => e.content || e.customer_id), {
      ...emptyEntry(),
      customer_id: a.customer_id, kind: a.kind, content: a.summary,
      customer_activity_id: a.id,
    }])
  }

  if (!isNew && isLoading) return <Loading />

  // **社員として登録されていない利用者は、日報を書けない。**日報は社員に紐づくため。
  // 管理者だけの利用者など、社員と結び付けていない利用者がある（2026-09-25 に実機で見つけた）
  if (!session.user?.employee_id) {
    return (
      <div className="page">
        <header className="page-head"><h1>日報を書く</h1></header>
        <Notice tone="warn" title="この利用者では日報を書けません">
          <p className="mb-0">
            日報は社員ごとに残すため、社員として登録されている利用者だけが書けます。
            管理者に、この利用者と社員を結び付けてもらってください（設定 →「ユーザー」→ その人の「社員」）。
          </p>
        </Notice>
        <Link className="btn" to="/sales-reports">日報の一覧へ</Link>
      </div>
    )
  }

  return (
    <div className="page">
      <header className="page-head">
        <h1>{isNew ? '日報を書く' : `${formatDate(reportDate)} の日報`}</h1>
      </header>
      <ErrorBox error={error} />
      <ErrorBox error={save.error} />
      <SavedBanner message={feedback.message} onClose={feedback.clear} />

      {needReason && (
        <Notice tone="warn" title="提出したあとの日報です">
          直すと、<strong>直す前の内容が記録に残ります</strong>。理由を書いてください。
        </Notice>
      )}

      <section className="card">
        <TextField
          label="日付" type="date" required value={reportDate}
          onChange={setReportDate} error={fieldErr(save.error, 'report_date')}
          hint="1 人 1 日に 1 つです"
        />
        <TextAreaField label="その日のまとめ" value={summary} onChange={setSummary} rows={2} />
      </section>

      {open && open.items.length > 0 && (
        <section className="card">
          <h2>その日の活動を取り込む</h2>
          <p className="text-weak">
            顧客の画面から入れた活動です。取り込むと、<strong>同じものが日報にも出ます</strong>（二重に入力しません）。
          </p>
          <ul className="list">
            {open.items.map((a) => (
              <li key={a.id}>
                {a.customer_name}：{a.summary}
                <button type="button" className="btn btn-sm" onClick={() => takeIn(a)}>取り込む</button>
              </li>
            ))}
          </ul>
        </section>
      )}

      <section className="card">
        <h2>活動</h2>
        {entries.map((e, i) => (
          <div className="entry" key={i}>
            <div className="row">
              <CustomerSelect
                value={e.customer_id ?? 0}
                onChange={(v) => update(i, { customer_id: v || null })}
                hint="社内の作業などは、お客様を選ばずに相手の名前を書いてください"
              />
              {!e.customer_id && (
                <TextField label="相手" value={e.contact_name}
                  onChange={(v) => update(i, { contact_name: v })} placeholder="例）社内・展示会" />
              )}
              <SelectField
                label="種類" value={e.kind} onChange={(v) => update(i, { kind: v })}
                options={ACTIVITY_KINDS}
              />
            </div>
            <TextAreaField
              label="活動の内容（必須）" value={e.content}
              onChange={(v) => update(i, { content: v })} rows={2}
              error={fieldErr(save.error, `entries[${i}].content`)}
            />
            <TextAreaField label="結果" value={e.result} onChange={(v) => update(i, { result: v })} rows={2} />
            <div className="row">
              <TextField label="次の対応" value={e.next_action}
                onChange={(v) => update(i, { next_action: v })} />
              <TextField label="次の対応の予定日" type="date" value={e.next_action_on ?? ''}
                onChange={(v) => update(i, { next_action_on: v || null })} />
            </div>
            {e.customer_activity_id && (
              <p className="text-weak">この活動は、お客様の対応履歴と同じものです。</p>
            )}
            {entries.length > 1 && (
              <button type="button" className="btn btn-sm btn-danger"
                onClick={() => setEntries((l) => l.filter((_, n) => n !== i))}>
                この活動を消す
              </button>
            )}
          </div>
        ))}
        <button type="button" className="btn" onClick={() => setEntries((l) => [...l, emptyEntry()])}>
          活動を足す
        </button>
      </section>

      {needReason && (
        <section className="card">
          <TextAreaField
            label="直す理由（必須）" value={reason} onChange={setReason} rows={2}
            error={fieldErr(save.error, 'reason')}
            hint="提出したあとの書き換えは、理由と、直す前の内容が記録に残ります"
          />
        </section>
      )}

      <div className="actions">
        <SaveButton type="button" onClick={() => save.mutate()} busy={save.isPending}>保存する</SaveButton>
        <Link className="btn" to={isNew ? '/sales-reports' : `/sales-reports/${reportId}`}>やめる</Link>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------ 詳細 */

export function SalesDailyReportDetailPage() {
  const { id } = useParams<{ id: string }>()
  const reportId = Number(id)
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const feedback = useSaveFeedback()
  const [comment, setComment] = useState('')

  const { data, isLoading, error } = useQuery({
    queryKey: ['sales-report', reportId],
    queryFn: () => salesReportApi.get(reportId),
  })
  const report = data?.report

  const refresh = () => {
    queryClient.invalidateQueries({ queryKey: ['sales-report', reportId] })
    queryClient.invalidateQueries({ queryKey: ['sales-reports'] })
  }

  const submit = useMutation({
    mutationFn: () => salesReportApi.submit(reportId),
    onSuccess: () => { feedback.succeed('提出しました'); refresh() },
  })
  const review = useMutation({
    mutationFn: () => salesReportApi.review(reportId, comment),
    onSuccess: () => { feedback.succeed('確認しました'); setComment(''); refresh() },
  })
  const sendBack = useMutation({
    mutationFn: () => salesReportApi.sendBack(reportId, comment),
    onSuccess: () => { feedback.succeed('差し戻しました'); setComment(''); refresh() },
  })
  const remove = useMutation({
    mutationFn: () => salesReportApi.remove(reportId),
    onSuccess: () => { refresh(); navigate('/sales-reports') },
  })

  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  if (!report) return null

  const entries = report.entries ?? []

  return (
    <div className="page">
      <header className="page-head">
        <h1>{formatDate(report.report_date)} の日報</h1>
        <StatusBadge status={STATUS_TONE[report.status] ?? 'gray'} label={report.status_label} />
      </header>
      <SavedBanner message={feedback.message} onClose={feedback.clear} />
      <ErrorBox error={submit.error ?? review.error ?? sendBack.error ?? remove.error} />

      <section className="card">
        <dl className="detail">
          <dt>担当者</dt>
          <dd>{report.employee_name}{report.department_name && `（${report.department_name}）`}</dd>
          {report.submitted_at && (<><dt>提出</dt><dd>{formatDateTime(report.submitted_at)}</dd></>)}
          {report.reviewed_at && (
            <><dt>上長の確認</dt>
              <dd>{report.reviewer_name}（{formatDateTime(report.reviewed_at)}）
                {report.review_comment && <p>{report.review_comment}</p>}
              </dd></>
          )}
        </dl>
        {report.summary && <p>{report.summary}</p>}
      </section>

      <section className="card">
        <h2>活動（{entries.length} 件）</h2>
        {entries.map((e) => (
          <div className="entry" key={e.id}>
            <p>
              <Badge>{e.kind_label}</Badge>{' '}
              {e.customer_id
                ? <Link to={`/customers/${e.customer_id}`}>{e.customer_name}</Link>
                : <span>{e.contact_name || '（相手なし）'}</span>}
            </p>
            <p>{e.content}</p>
            {e.result && <p className="text-weak">結果：{e.result}</p>}
            {e.next_action && (
              <p className="text-weak">
                次の対応：{e.next_action}
                {e.next_action_on && `（${formatDate(e.next_action_on)}）`}
              </p>
            )}
            {e.customer_activity_id && (
              <p className="text-weak">お客様の対応履歴にも、同じものが出ています。</p>
            )}
            {/* 見積・受注との結び（連携。使わない会社では、この欄ごと出ません） */}
            {e.customer_activity_id && (
              <ActivityDocs activityID={e.customer_activity_id} canEdit={report.can_edit} />
            )}
          </div>
        ))}
      </section>

      <div className="actions">
        {report.can_edit && (
          <Link className="btn" to={`/sales-reports/${report.id}/edit`}>直す</Link>
        )}
        {report.can_edit && (report.status === 'draft' || report.status === 'returned') && (
          <button type="button" className="btn btn-primary"
            onClick={() => submit.mutate()} disabled={submit.isPending}>
            提出する
          </button>
        )}
        {report.can_edit && report.status === 'draft' && (
          <button type="button" className="btn btn-danger"
            onClick={() => remove.mutate()} disabled={remove.isPending}>
            消す
          </button>
        )}
      </div>

      {report.can_review && (
        <section className="card">
          <h2>上長の確認</h2>
          <TextAreaField label="コメント" value={comment} onChange={setComment} rows={2}
            hint="差し戻すときは、理由を必ず書いてください" />
          <div className="actions">
            <button type="button" className="btn btn-primary"
              onClick={() => review.mutate()} disabled={review.isPending}>
              確認しました
            </button>
            <button type="button" className="btn"
              onClick={() => sendBack.mutate()} disabled={sendBack.isPending || !comment.trim()}>
              差し戻す
            </button>
          </div>
        </section>
      )}

      <HistoryList items={data?.history ?? []} />
    </div>
  )
}

function HistoryList({ items }: { items: { id: number; action: string; reason: string; acted_at: string; actor_name: string; has_before: boolean }[] }) {
  if (items.length === 0) return null
  return (
    <section className="card">
      <h2>記録</h2>
      <ul className="list">
        {items.map((h) => (
          <li key={h.id}>
            {formatDateTime(h.acted_at)}　{h.actor_name}　{ACTION_LABELS[h.action] ?? h.action}
            {h.reason && <span className="text-weak">（{h.reason}）</span>}
            {h.has_before && <span className="text-weak">　直す前の内容を残しています</span>}
          </li>
        ))}
      </ul>
    </section>
  )
}

function fieldErr(error: unknown, name: string): string | undefined {
  const e = error as { fields?: Record<string, string> } | null
  return e?.fields?.[name]
}
