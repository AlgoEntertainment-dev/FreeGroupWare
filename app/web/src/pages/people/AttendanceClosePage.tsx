/** 勤怠: 月の締め（締めた月の勤怠は変更できなくなる。直すときは締めを解除して締め直す）。 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { CloseOverview, CloseResult, CloseRow, FieldChange, RecloseDiffView } from '../../api/people'
import { changeText, daysText, hm, levelLabel, levelTone } from '../../api/people'
import { Badge, ConfirmDialog, EmptyState, ErrorBox, Loading, Notice, formatDateTime } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { ReasonDialog, useListParams } from '../../components/sales'
import { ReauthDialog } from '../../components/ReauthDialog'
import { isReauthRequired } from '../../api/reauth'
import { isComputed } from './attendanceCalc'

export function AttendanceClosePage() {
  const list = useListParams()
  const period = list.get('period')
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const [selected, setSelected] = useState<Set<number>>(new Set())
  const [confirming, setConfirming] = useState(false)
  const [result, setResult] = useState<CloseResult | null>(null)
  const [reopening, setReopening] = useState<CloseRow | null>(null)
  const [diffFor, setDiffFor] = useState<CloseRow | null>(null)
  // 締め直し・締めの解除は、直前の再認証（パスワードの確認）が要る。断られたら、確かめてからやり直す
  const [reauth, setReauth] = useState<null | (() => void)>(null)
  // 未対応の労働時間制の会社で「時間外などの集計が含まれない」ことを確かめた印（締めるときに送る）
  const [ack, setAck] = useState(false)

  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-close', period],
    queryFn: () => api.get<CloseOverview>(`/api/attendance/close${query({ period })}`),
  })
  const computed = isComputed(data?.calculation)

  const invalidate = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['attendance-close'] }),
    queryClient.invalidateQueries({ queryKey: ['attendance-team'] }),
    queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
    queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
  ])

  const close = useMutation({
    mutationFn: (body: { ids: number[]; reason: string; recloseReason: string }) => api.post<CloseResult>('/api/attendance/close', {
      period: data?.period.label ?? '', employee_ids: body.ids, acknowledge_unsupported: !computed && ack,
      override_reason: body.reason, reclose_reason: body.recloseReason,
    }),
    onSuccess: async (res) => {
      setConfirming(false)
      setResult(res)
      setSelected(new Set())
      if (res.closed.length > 0) saved.succeed(res.message)
      await invalidate()
    },
    onError: (err, body) => {
      // 締め直しは直前の再認証が要る（断られたら、確かめてからもう一度送る）
      if (isReauthRequired(err)) setReauth(() => () => close.mutate(body))
    },
  })
  const reopen = useMutation({
    mutationFn: ({ row, reason }: { row: CloseRow; reason: string }) =>
      api.post<{ message: string }>('/api/attendance/reopen', { period: data?.period.label ?? '', employee_id: row.employee.id, reason }),
    onSuccess: async (res) => {
      setReopening(null)
      saved.succeed(res.message)
      await invalidate()
    },
    onError: (err, body) => {
      if (isReauthRequired(err)) setReauth(() => () => reopen.mutate(body))
    },
  })
  const payroll = useMutation({
    mutationFn: ({ ids, target }: { ids: number[]; target: 'payroll' | 'accounting' }) =>
      api.post<{ message: string }>('/api/attendance/close/payroll', {
        period: data?.period.label ?? '', employee_ids: ids, target,
      }),
    onSuccess: async (res) => {
      setSelected(new Set())
      saved.succeed(res.message)
      await invalidate()
    },
  })

  const rows = data?.rows ?? []
  const closable = rows.filter((r) => r.closable)
  const selectedRows = rows.filter((r) => selected.has(r.employee.id))
  const needsReason = selectedRows.some((r) => r.needs_override)
  const needsReclose = selectedRows.some((r) => r.reclose)
  const closedSelected = selectedRows.filter((r) => r.status === 'closed')
  const handedOver = selectedRows.filter((r) => r.reclose && (r.payroll_exported_at || r.accounting_exported_at))
  const toggle = (id: number) => {
    const next = new Set(selected)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    setSelected(next)
  }

  return (
    <>
      <div className="page-header">
        <div>
          <h1>勤怠の月の締め</h1>
          <p className="page-description">
            月が終わったら、一人ずつ勤務表を確かめてから締めます。締めた月の勤怠は変更できなくなります
            （直すときは締めを解除し、直してから締め直します。前の締めとの差が出ます）。
          </p>
        </div>
        <div className="spacer" />
        <Link to="/attendance/team" className="btn">勤怠の一覧へ</Link>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />
      {isLoading && <Loading />}

      {data && (
        <>
          <Notice tone="info" title="この機能について">
            <p className="mb-0">{data.disclaimer}</p>
          </Notice>

          {!computed && (
            <Notice tone="danger" title={`時間外・休日・深夜などは計算していません（${data.calculation.system_label}）`}>
              <p>{data.calculation.message}</p>
              <p>
                締めると、出勤・退勤・労働時間の記録が確定します。時間外・休日労働・深夜・法定内残業・遅刻・早退の集計は含みません
                （締めた記録には 0 として残し、未対応の制度だったことを記録します）。
              </p>
              <div className="checkbox-row mb-0">
                <input type="checkbox" id="ack-unsupported" checked={ack} onChange={(e) => setAck(e.target.checked)} />
                <label htmlFor="ack-unsupported">時間外などの集計が含まれないことを確認しました（この確認をすると締められます）</label>
              </div>
            </Notice>
          )}

          <div className="month-nav">
            <button type="button" className="btn" onClick={() => { setResult(null); list.set({ period: data.prev }) }}>← 前の月</button>
            <h2 className="month-title">{data.title}</h2>
            <button type="button" className="btn" onClick={() => { setResult(null); list.set({ period: data.next }) }}>次の月 →</button>
          </div>

          {rows.some((r) => r.unconfirmed_days > 0) && (
            <Notice tone="warn" title="未確認の日があるため、締められない人がいます">
              <p>{data.unconfirmed_note}</p>
              <p className="mb-0">
                「<Link to={`/attendance/unconfirmed?period=${data.period.label}`}>未確認の日</Link>」の画面で、
                何人ものぶんをまとめて片づけられます。
              </p>
            </Notice>
          )}

          {!data.period_ended && (
            <Notice tone="warn" title="この月はまだ終わっていません">
              <p className="mb-0">{data.period.to} までの月です。月が終わってから締めてください。</p>
            </Notice>
          )}

          {result && (result.skipped.length > 0 || result.closed.length === 0 || result.resend_needed.length > 0) && (
            <Notice tone="warn" title={result.message}>
              <ul>
                {result.skipped.map((s) => (
                  <li key={s.name}><strong>{s.name}</strong>：{s.reasons.join(' ')}</li>
                ))}
                {result.resend_needed.map((n) => (
                  <li key={n}><strong>{n}</strong>：給与計算へ渡したあとに内容が変わりました。渡し直してください。</li>
                ))}
              </ul>
            </Notice>
          )}

          <div className="card">
            <div className="btn-row" style={{ marginBottom: 12 }}>
              <button
                type="button" className="btn"
                disabled={closable.length === 0}
                onClick={() => setSelected(new Set(closable.map((r) => r.employee.id)))}
              >
                締められる人をすべて選ぶ（{closable.length}人）
              </button>
              <button
                type="button" className="btn btn-approve" disabled={selected.size === 0 || close.isPending || (!computed && !ack)}
                onClick={() => setConfirming(true)}
              >
                選んだ {selected.size} 人を締める
              </button>
              <button
                type="button" className="btn" disabled={closedSelected.length === 0 || payroll.isPending}
                onClick={() => payroll.mutate({ ids: closedSelected.map((r) => r.employee.id), target: 'payroll' })}
              >
                給与計算へ渡した印を付ける（{closedSelected.length}人）
              </button>
              <button
                type="button" className="btn" disabled={closedSelected.length === 0 || payroll.isPending}
                onClick={() => payroll.mutate({ ids: closedSelected.map((r) => r.employee.id), target: 'accounting' })}
              >
                会計へ渡した印を付ける（{closedSelected.length}人）
              </button>
            </div>
            <ErrorBox error={close.error} />
            <ErrorBox error={payroll.error} />

            {rows.length === 0 ? (
              <EmptyState icon="🗓️" title="締める社員がいません" hint="締めるのは、見てよい範囲の在籍中の社員です。社員名簿に社員を登録すると、ここに並びます。" />
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th><span className="sr-only">選ぶ</span></th><th>社員</th>
                      <th className="num">労働時間</th>
                      {computed && <><th className="num">時間外</th><th className="num">休日労働</th></>}
                      <th className="num">休暇</th><th className="num">欠勤</th><th className="num">未確認</th>
                      <th>確認してほしいこと</th><th>給与・会計</th><th>状態・締められない理由</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((r) => (
                      <tr key={r.employee.id}>
                        <td>
                          <input
                            type="checkbox" aria-label={`${r.employee.name} さんを選ぶ`}
                            disabled={!r.closable && r.status !== 'closed'} checked={selected.has(r.employee.id)}
                            onChange={() => toggle(r.employee.id)}
                          />
                        </td>
                        <td className="nowrap">
                          <Link to={`/attendance?${new URLSearchParams({ employee_id: String(r.employee.id), period: data.period.label }).toString()}`}>
                            {r.employee.name}
                          </Link>
                          <div className="text-sm text-weak">{r.employee.department}</div>
                        </td>
                        <td className="num">{hm(r.summary.work_minutes)}</td>
                        {computed && (
                          <>
                            <td className="num">{hm(r.summary.overtime_minutes)}</td>
                            <td className="num">{hm(r.summary.holiday_minutes)}</td>
                          </>
                        )}
                        <td className="num">{daysText(r.summary.leave_days_milli)}</td>
                        <td className="num">{r.summary.absent_days}日</td>
                        <td className="num">
                          {r.unconfirmed_days > 0 ? <Badge tone="red">{r.unconfirmed_days}日</Badge> : '0日'}
                        </td>
                        <td>
                          {r.warning_level && r.warning_level !== 'info' && (
                            <Badge tone={levelTone(r.warning_level)}>{levelLabel(r.warning_level)}</Badge>
                          )}
                          {r.warnings?.map((w) => (
                            <div key={w.text} className={`text-sm${w.overridable ? ' tc-note' : ''}`}>
                              {w.overridable && <Badge tone="orange">理由が要ります</Badge>} {w.text}
                            </div>
                          ))}
                          {r.warning_titles.map((t) => <div key={t} className="text-sm">{t}</div>)}
                        </td>
                        <td className="nowrap text-sm">
                          <div>
                            給与：{r.payroll_exported_at
                              ? <>{formatDateTime(r.payroll_exported_at)}<span className="text-weak">（{r.payroll_exported_by}）</span></>
                              : <span className="text-weak">まだ</span>}
                            {r.payroll_resend_needed && <> <Badge tone="red">渡し直しが必要</Badge></>}
                          </div>
                          <div>
                            会計：{r.accounting_exported_at
                              ? <>{formatDateTime(r.accounting_exported_at)}<span className="text-weak">（{r.accounting_exported_by}）</span></>
                              : <span className="text-weak">まだ</span>}
                            {r.accounting_resend_needed && <> <Badge tone="red">渡し直しが必要</Badge></>}
                          </div>
                        </td>
                        <td>
                          {r.status === 'closed' ? (
                            <>
                              <Badge tone="green">締め済み{r.close_count > 1 ? `（${r.close_count}回目）` : ''}</Badge>
                              <div className="text-sm text-weak">{r.closed_by}・{formatDateTime(r.closed_at)}</div>
                              {r.override_reason && <div className="text-sm tc-note">反映しないまま締めた理由：{r.override_reason}</div>}
                              {data.can_reclose && r.reopenable && (
                                <button type="button" className="btn btn-sm" onClick={() => setReopening(r)}>締めを解除する</button>
                              )}
                              {!data.can_reclose && <div className="text-sm text-weak">締めの解除には「締めの解除・締め直し」の権限が要ります（管理者でも、権限が無いとできません）</div>}
                              {data.can_reclose && !r.reopenable && (
                                <div className="text-sm text-weak">後の月が締め済みのため、解除できません</div>
                              )}
                            </>
                          ) : (
                            <>
                              {r.status === 'reopened' && (
                                <>
                                  <Badge tone="orange">締めを解除</Badge>
                                  <div className="text-sm text-weak">理由：{r.reopen_reason}</div>
                                  <button type="button" className="btn btn-sm" onClick={() => setDiffFor(r)}>前の締めとの差を見る</button>
                                </>
                              )}
                              {r.closable && <Badge tone="blue">{r.reclose ? '締め直せます' : '締められます'}</Badge>}
                              {r.problems.map((p) => <div key={p} className="text-sm tc-note">{p}</div>)}
                            </>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </>
      )}

      {/* 締め直しになる人を含むときは、理由が必須（記録に残る）。再認証はサーバーが求める */}
      {confirming && data && needsReclose && (
        <ReasonDialog
          title={`${selected.size} 人の勤怠を締め直しますか？`}
          message={
            <>
              <p>{data.reclose_note}</p>
              {handedOver.length > 0 && (
                <p className="tc-note">
                  <strong>
                    {handedOver.map((r) => r.employee.name).join('・')} さんは、すでに給与計算・会計へ渡したあとです。
                    締め直して内容が変わると、給与明細・仕訳の作り直し（渡し直し）が必要になります。
                  </strong>
                </p>
              )}
              {needsReason && (
                <p>
                  設定の変更（勤務の型・シフト・会社カレンダーなど）が反映されていない日もあります。
                  先に「勤務の型」の画面で反映するか、この理由に書いてください。
                </p>
              )}
              {!computed && (
                <p><strong>時間外・休日・深夜などの集計は含みません（未対応の労働時間制のため計算していません）。</strong></p>
              )}
            </>
          }
          label="締め直す理由（必要）" placeholder="例）打刻の誤りが見つかり、9/7 の退勤を直したため"
          confirmLabel="この理由で締め直す" variant="approve"
          busy={close.isPending} error={close.error}
          onCancel={() => setConfirming(false)}
          onConfirm={(reason) => close.mutate({ ids: [...selected], reason, recloseReason: reason })}
        />
      )}
      {confirming && data && !needsReclose && !needsReason && (
        <ConfirmDialog
          title={`${selected.size} 人の勤怠を締めますか？`}
          message={
            <>
              <p>
                {data.title} の勤怠を締めます。締めた月の勤怠は、打刻・修正・休暇の申請で変更できなくなります。
                直す必要が出たときは「締めを解除する」で元に戻せます（権限・パスワードの確認・理由が要ります）。
              </p>
              {!computed && (
                <p><strong>時間外・休日・深夜などの集計は含みません（未対応の労働時間制のため計算していません）。</strong></p>
              )}
            </>
          }
          confirmLabel="締める" variant="approve" busy={close.isPending} error={close.error}
          onCancel={() => setConfirming(false)}
          onConfirm={() => close.mutate({ ids: [...selected], reason: '', recloseReason: '' })}
        />
      )}
      {confirming && data && !needsReclose && needsReason && (
        <ReasonDialog
          title={`${selected.size} 人の勤怠を締めますか？`}
          message={
            <p>
              設定の変更（勤務の型・シフト・会社カレンダーなど）が反映されていない日があります。
              先に「勤務の型」の画面で反映するか、反映しないまま締める理由を入れてください（記録に残ります）。
            </p>
          }
          label="反映しないまま締める理由" placeholder="例）9月分は前の所定のまま締める（新しい所定は10月から）"
          confirmLabel="この理由で締める" variant="approve"
          busy={close.isPending} error={close.error}
          onCancel={() => setConfirming(false)}
          onConfirm={(reason) => close.mutate({ ids: [...selected], reason, recloseReason: '' })}
        />
      )}
      {reopening && data && (
        <ReasonDialog
          title="締めを解除しますか？"
          message={
            <>
              <p>{reopening.employee.name} さんの {data.title} の締めを解除します。解除している間は、勤怠を直せます。</p>
              <p>{data.reclose_note}</p>
              {(reopening.payroll_exported_at || reopening.accounting_exported_at) && (
                <p className="tc-note">
                  <strong>
                    この月は{[reopening.payroll_exported_at && '給与計算', reopening.accounting_exported_at && '会計'].filter(Boolean).join('・')}
                    へ渡したあとです。直して締め直し、内容が変わったら渡し直してください。
                  </strong>
                </p>
              )}
            </>
          }
          label="解除する理由" placeholder="例）打刻の誤りが見つかったため"
          confirmLabel="締めを解除する" variant="submit"
          busy={reopen.isPending} error={reopen.error}
          onCancel={() => setReopening(null)}
          onConfirm={(reason) => reopen.mutate({ row: reopening, reason })}
        />
      )}
      {reauth && (
        <ReauthDialog
          title="パスワードをもう一度入れてください（締めの解除・締め直し）"
          description={
            <p>
              締めの解除・締め直しは、給与計算へ渡したあとの直しに関わる強い操作です。
              いまログインしている方のパスワードで本人であることを確かめます（確かめると 5 分のあいだ続けて操作できます）。
            </p>
          }
          onDone={() => { const retry = reauth; setReauth(null); retry() }}
          onCancel={() => setReauth(null)}
        />
      )}
      {diffFor && data && <RecloseDiffDialog row={diffFor} period={data.period.label} onClose={() => setDiffFor(null)} />}
    </>
  )
}

/** 締め直しの前に、前の締めといまの計算の差・締めの記録を見る。 */
function RecloseDiffDialog({ row, period, onClose }: { row: CloseRow; period: string; onClose: () => void }) {
  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-reclose-diff', row.employee.id, period],
    queryFn: () => api.get<{ view: RecloseDiffView; can_reclose: boolean }>(
      `/api/attendance/close/diff${query({ employee_id: String(row.employee.id), period })}`),
  })
  const v = data?.view

  const changeRow = (c: FieldChange) => (
    <tr key={c.key}>
      <td>{c.label}</td>
      <td className="num">{changeText(c, c.before, c.before_text)}</td>
      <td className="num"><strong>{changeText(c, c.after, c.after_text)}</strong></td>
    </tr>
  )

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={onClose}>
      <div className="dialog wide" onClick={(e) => e.stopPropagation()}>
        <h2>{row.employee.name} さんの前の締めとの差</h2>
        {isLoading && <Loading />}
        <ErrorBox error={error} />
        {v && (
          <>
            <p className="text-sm text-weak">
              {v.title}／{v.close_count} 回締めています。解除の理由：{v.reopen_reason || 'なし'}
            </p>
            <Notice tone="info" title="締め直しについて">
              <p className="mb-0">{v.reclose_note}</p>
            </Notice>
            {v.handoff_caution && (
              <Notice tone={v.resend_needed_if_closed || v.accounting_resend_if_closed ? 'danger' : 'warn'} title="給与計算・会計への受け渡し">
                <p>{v.handoff_caution}</p>
                <ul className="compact-list mb-0">
                  {v.payroll_exported_at && (
                    <li>
                      給与計算：{formatDateTime(v.payroll_exported_at)}・{v.payroll_exported_by} さん
                      {v.resend_needed_if_closed && <strong>（いま締め直すと渡し直しが必要）</strong>}
                    </li>
                  )}
                  {v.accounting_exported_at && (
                    <li>
                      会計：{formatDateTime(v.accounting_exported_at)}・{v.accounting_exported_by} さん
                      {v.accounting_resend_if_closed && <strong>（いま締め直すと渡し直しが必要）</strong>}
                    </li>
                  )}
                </ul>
              </Notice>
            )}
            {!v.diff || (v.diff.summary.length === 0 && v.diff.days.length === 0) ? (
              <p>前の締めとの差はありません。</p>
            ) : (
              <>
                <h3>月の集計の差</h3>
                {v.diff.summary.length === 0 ? <p className="text-weak">集計に差はありません。</p> : (
                  <div className="table-wrap">
                    <table className="data">
                      <thead><tr><th>項目</th><th className="num">前の締め</th><th className="num">いま</th></tr></thead>
                      <tbody>{v.diff.summary.map(changeRow)}</tbody>
                    </table>
                  </div>
                )}
                <h3>日ごとの差</h3>
                {!v.diff.days_known ? (
                  <p className="text-weak">この機能の前に締めた月のため、日ごとの写しがありません（集計の差だけを示しています）。</p>
                ) : v.diff.days.length === 0 ? (
                  <p className="text-weak">日ごとの差はありません。</p>
                ) : (
                  <div className="table-wrap">
                    <table className="data">
                      <thead><tr><th>日付</th><th>項目</th><th className="num">前の締め</th><th className="num">いま</th></tr></thead>
                      <tbody>
                        {v.diff.days.map((d) => d.changes.map((c, i) => (
                          <tr key={`${d.date}-${c.key}`}>
                            {i === 0 ? <td className="nowrap" rowSpan={d.changes.length}>{d.date_text}</td> : null}
                            <td>{c.label}</td>
                            <td className="num">{changeText(c, c.before, c.before_text)}</td>
                            <td className="num"><strong>{changeText(c, c.after, c.after_text)}</strong></td>
                          </tr>
                        )))}
                      </tbody>
                    </table>
                  </div>
                )}
              </>
            )}
            <h3>締めの記録</h3>
            <div className="table-wrap">
              <table className="data">
                <thead><tr><th>いつ</th><th>したこと</th><th>だれ</th><th>理由</th></tr></thead>
                <tbody>
                  {v.events.map((ev) => (
                    <tr key={ev.id}>
                      <td className="nowrap text-sm">{formatDateTime(ev.created_at)}</td>
                      <td className="nowrap">{ev.kind_label}{ev.seq > 0 && `（${ev.seq}回目）`}</td>
                      <td className="text-sm">{ev.actor_name}</td>
                      <td className="text-sm">
                        {ev.reason}
                        {ev.override_reason && <div className="tc-note">反映しないまま締めた理由：{ev.override_reason}</div>}
                        {ev.resend_needed && <div><Badge tone="red">給与へ渡し直しが必要</Badge></div>}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <p className="text-sm text-weak">
              直し終わったら、この画面を閉じて「選んだ人を締める」で締め直してください
              （締め直すときは、パスワードの確認と理由が要ります）。
            </p>
          </>
        )}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>閉じる</button>
        </div>
      </div>
    </div>
  )
}
