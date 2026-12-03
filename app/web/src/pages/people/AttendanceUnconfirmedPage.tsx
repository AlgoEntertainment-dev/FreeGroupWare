/**
 * 勤怠: 未確認の日（打刻も休暇も欠勤の登録も無い出勤日）を、何人ものぶんまとめて片づける。
 *
 * 「打刻が無い＝欠勤」とは数えない。欠勤は、この画面で人が登録したときだけ数える。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type { MarkResult, UnconfirmedDay, UnconfirmedView } from '../../api/people'
import { WEEKDAYS, hm } from '../../api/people'
import { Badge, DataCards, EmptyState, ErrorBox, Loading, Notice, TextAreaField, fieldError, formatDateTime } from '../../components/ui'
import { SavedBanner, useSaveFeedback } from '../../components/form'
import { useListParams } from '../../components/sales'
import { useConfirmPopup } from '../../components/ConfirmPopup'

/** 1 件の鍵（社員 + 日付）。 */
const keyOf = (d: { employee: { id: number }; date: string }) => `${d.employee.id}/${d.date}`

export function AttendanceUnconfirmedPage() {
  const list = useListParams()
  const period = list.get('period')
  const queryClient = useQueryClient()
  const saved = useSaveFeedback()
  const confirm = useConfirmPopup()
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [kind, setKind] = useState('confirmed')
  const [reason, setReason] = useState('')
  const [result, setResult] = useState<MarkResult | null>(null)

  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-unconfirmed', period],
    queryFn: () => api.get<UnconfirmedView>(`/api/attendance/unconfirmed${query({ period })}`),
  })

  const invalidate = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['attendance-unconfirmed'] }),
    queryClient.invalidateQueries({ queryKey: ['attendance-close'] }),
    queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
    queryClient.invalidateQueries({ queryKey: ['attendance-team'] }),
  ])

  const mark = useMutation({
    mutationFn: (body: { kind: string; reason: string; days: { employee_id: number; date: string }[] }) =>
      api.post<MarkResult>('/api/attendance/unconfirmed/mark', body),
    onSuccess: async (res) => {
      setResult(res)
      setSelected(new Set())
      setReason('')
      saved.succeed(res.message)
      await invalidate()
    },
  })

  const days = data?.days ?? []
  const marked = data?.marked ?? []
  const kinds = data?.kinds ?? []
  const chosen = kinds.find((k) => k.kind === kind)
  const toggle = (k: string) => {
    const next = new Set(selected)
    if (next.has(k)) next.delete(k)
    else next.add(k)
    setSelected(next)
  }
  const selectedDays = days.filter((d) => selected.has(keyOf(d)))
  const submit = () =>
    mark.mutate({ kind, reason, days: selectedDays.map((d) => ({ employee_id: d.employee.id, date: d.date })) })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>未確認の日</h1>
          <p className="page-description">
            所定の出勤日なのに、打刻の記録も承認済みの休暇も無い日です。打刻が無いだけで欠勤とは数えません。
            欠勤・確認済み・代替記録のどれかを選んで片づけると、その月を締められます。
          </p>
        </div>
        <div className="spacer" />
        <Link to={`/attendance/close${query({ period: data?.period.label ?? '' })}`} className="btn">月の締めへ</Link>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />
      {isLoading && <Loading />}

      {data && (
        <>
          <Notice tone="info" title="この画面について">
            <p>{data.note}</p>
            <p className="mb-0">{data.disclaimer}</p>
          </Notice>

          <div className="month-nav">
            <button type="button" className="btn" onClick={() => { setResult(null); list.set({ period: data.prev }) }}>← 前の月</button>
            <h2 className="month-title">{data.title}</h2>
            <button type="button" className="btn" onClick={() => { setResult(null); list.set({ period: data.next }) }}>次の月 →</button>
          </div>

          {result && result.skipped.length > 0 && (
            <Notice tone="warn" title={result.message}>
              <ul className="mb-0">
                {result.skipped.map((s, i) => <li key={i}><strong>{s.name}</strong>：{s.reasons.join(' ')}</li>)}
              </ul>
            </Notice>
          )}

          <div className="card">
            <h2>片づけていない日（{data.count} 日・{data.employees} 人）</h2>
            {days.length === 0 ? (
              <EmptyState icon="✅" title="未確認の日はありません" hint="この月は、打刻・休暇・欠勤の登録がそろっています。月の締めへ進めます。" />
            ) : (
              <>
                <div className="btn-row" style={{ marginBottom: 12 }}>
                  <button type="button" className="btn" onClick={() => setSelected(new Set(days.map(keyOf)))}>
                    すべて選ぶ（{days.length}日）
                  </button>
                  <button type="button" className="btn" disabled={selected.size === 0} onClick={() => setSelected(new Set())}>
                    選び直す
                  </button>
                </div>
                <DataCards>
                  <table className="data cards">
                    <thead>
                      <tr>
                        <th><span className="sr-only">選ぶ</span></th>
                        <th>社員</th><th>日付</th><th>その日の所定</th><th className="num">所定労働時間</th>
                      </tr>
                    </thead>
                    <tbody>
                      {days.map((d: UnconfirmedDay) => (
                        <tr key={keyOf(d)}>
                          <td>
                            <input
                              type="checkbox" aria-label={`${d.employee.name} さんの ${d.date_text} を選ぶ`}
                              checked={selected.has(keyOf(d))} onChange={() => toggle(keyOf(d))}
                            />
                          </td>
                          <td className="nowrap" data-label="社員">
                            <Link to={`/attendance?${new URLSearchParams({ employee_id: String(d.employee.id), period: d.period }).toString()}`}>
                              {d.employee.name}
                            </Link>
                            <div className="text-sm text-weak">{d.employee.department}</div>
                          </td>
                          <td className="cell-main nowrap" data-label="日付">
                            {d.date_text}
                            {d.holiday_name && <span className="text-sm text-weak">（{d.holiday_name}）</span>}
                          </td>
                          <td data-label="その日の所定">
                            {d.schedule}
                            <div className="text-sm text-weak">{d.schedule_source}</div>
                          </td>
                          <td className="num" data-label="所定労働時間">{hm(d.scheduled_minutes)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </DataCards>

                <h3>選んだ {selected.size} 日をどうしますか</h3>
                <div className="seg" role="radiogroup" aria-label="片づけ方">
                  {kinds.map((k) => (
                    <label key={k.kind} className={`seg-item${kind === k.kind ? ' active' : ''}`}>
                      <input type="radio" name="mark-kind" className="sr-only" checked={kind === k.kind} onChange={() => setKind(k.kind)} />
                      <strong>{k.label}</strong>
                      <span className="text-sm text-weak">{k.hint}</span>
                    </label>
                  ))}
                </div>
                {kind === 'absent' && (
                  <Notice tone="warn" title="欠勤は給与に響きます">
                    <p className="mb-0">
                      欠勤として登録すると、その日の所定労働時間が「控除の候補」として給与ソフトへ渡す値に入ります。
                      働いていた日なら、欠勤ではなく勤務表の「修正」で時刻を入れてください。
                    </p>
                  </Notice>
                )}
                <TextAreaField
                  label="理由（必要）" value={reason} onChange={setReason} rows={2} error={fieldError(mark.error, 'reason')}
                  hint={`だれが・いつ・なぜこうしたかを記録に残します。${kind === 'alternative' ? '例）出張報告書で確認（直行直帰）' : '例）本人へ確認済み（打刻の押し忘れ）'}`}
                />
                <ErrorBox error={mark.error} />
                <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
                  <button
                    type="button" className="btn btn-save"
                    disabled={selected.size === 0 || !reason.trim() || mark.isPending}
                    onClick={async () => {
                      const ok = await confirm({
                        title: `選んだ ${selected.size} 日を「${chosen?.label ?? ''}」にしますか？`,
                        message: (
                          <>
                            <p>{chosen?.hint}</p>
                            <p className="mb-0">理由：{reason}</p>
                          </>
                        ),
                        confirmLabel: 'この内容にする', variant: 'save',
                      })
                      if (ok) submit()
                    }}
                  >
                    この内容にする
                  </button>
                </div>
              </>
            )}
          </div>

          {marked.length > 0 && (
            <div className="card">
              <h2>片づけた日（{marked.length} 日）</h2>
              <p className="text-sm text-weak">
                締めていない月なら、内容を選び直したり、印を消して未確認に戻したりできます（締めた月は変えられません）。
              </p>
              <DataCards>
                <table className="data cards">
                  <thead>
                    <tr><th>社員</th><th>日付</th><th>扱い</th><th>理由</th><th className="actions"><span className="sr-only">操作</span></th></tr>
                  </thead>
                  <tbody>
                    {marked.map((d) => (
                      <tr key={keyOf(d)}>
                        <td className="nowrap" data-label="社員">{d.employee.name}</td>
                        <td className="cell-main nowrap" data-label="日付">{d.date_text}</td>
                        <td data-label="扱い">
                          <Badge tone={d.mark.kind === 'absent' ? 'orange' : 'gray'}>{d.mark.kind_label}</Badge>
                          {d.closed && <Badge tone="green">締め済み</Badge>}
                        </td>
                        <td className="text-sm" data-label="理由">
                          {d.mark.reason}
                          <div className="text-weak">{d.mark.by}・{formatDateTime(d.mark.at)}</div>
                        </td>
                        <td className="actions">
                          {!d.closed && (
                            <button
                              type="button" className="btn btn-sm" disabled={mark.isPending}
                              onClick={async () => {
                                const ok = await confirm({
                                  title: `${d.employee.name} さんの ${d.date_text} の印を消しますか？`,
                                  message: <p>この日は「未確認」に戻ります。片づけるまで、この月は締められません。</p>,
                                  confirmLabel: '印を消す',
                                })
                                if (ok) {
                                  mark.mutate({ kind: '', reason: '片づけの内容を見直すため', days: [{ employee_id: d.employee.id, date: d.date }] })
                                }
                              }}
                            >
                              印を消す
                            </button>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </DataCards>
            </div>
          )}

          <p className="text-sm text-weak">
            曜日の並び：{WEEKDAYS.join('・')}。所定の休日・法定休日・会社の休日は、はじめから未確認になりません。
          </p>
        </>
      )}
    </>
  )
}
