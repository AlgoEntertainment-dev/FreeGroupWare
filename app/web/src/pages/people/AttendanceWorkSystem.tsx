/**
 * 勤怠: 労働時間制（フレックスタイム制・1か月単位／1年単位の変形労働時間制）の設定と、清算期間・対象期間。
 *
 *   - 勤務の型の中身に、労働時間制ごとの設定（清算期間・標準となる1日の労働時間・コアタイムなど）を足します
 *   - 清算期間・対象期間は勤怠の月に合わせます。変形労働時間制は、期間が始まる前に勤務日・勤務時間を確定します
 *   - 確定したあとに変えるには、権限（確定した対象期間を変える）と理由が要ります（履歴に残ります）
 *   - 労使協定・就業規則・労働基準監督署への届出は、会社で行う手続です（このシステムは代わりに行いません）
 */
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type {
  FlexParams, PatternsView, PeriodEvent, PeriodPlanRow, SystemPeriod, SystemPeriodView, VariableParams, WorkPattern,
} from '../../api/people'
import { hoursText } from '../../api/people'
import {
  Badge, EmptyState, ErrorBox, Field, Loading, Notice, SelectField, TextField, fieldError, formatDate, formatDateTime,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'

export const WORK_SYSTEM_FLEX = 'flex'
export const WORK_SYSTEM_VARIABLE_MONTH = 'variable_month'
export const WORK_SYSTEM_VARIABLE_YEAR = 'variable_year'

export function emptyFlex(): FlexParams {
  return {
    settlement_months: 1, start_period: '', standard_day_minutes: 480, core_start: '', core_end: '',
    flex_start: '', flex_end: '', full_flex: true, agreement_expires_on: '',
  }
}

export function emptyVariable(system: string): VariableParams {
  return { months: system === WORK_SYSTEM_VARIABLE_YEAR ? 12 : 1, start_period: '', special_from: '', special_to: '', agreement_expires_on: '' }
}

/** needsPeriod は、清算期間・対象期間を使う労働時間制か。 */
export function needsPeriod(system: string): boolean {
  return system === WORK_SYSTEM_FLEX || system === WORK_SYSTEM_VARIABLE_MONTH || system === WORK_SYSTEM_VARIABLE_YEAR
}

/** monthLabel は「2026-10」の形の月。input[type=month] の値としてそのまま使える。 */
function monthOfToday(today: string): string { return today.slice(0, 7) }

/* --------------------------------------------- 勤務の型の中身（労働時間制の欄） */

export function WorkSystemFields({ system, flex, variable, today, err, onFlex, onVariable }: {
  system: string
  flex: FlexParams
  variable: VariableParams
  today: string
  err: (name: string) => string | undefined
  onFlex: (patch: Partial<FlexParams>) => void
  onVariable: (patch: Partial<VariableParams>) => void
}) {
  if (system === WORK_SYSTEM_FLEX) {
    return (
      <>
        <div className="form-grid">
          <SelectField label="清算期間の長さ" value={String(flex.settlement_months)}
            onChange={(v) => onFlex({ settlement_months: Number(v) })} error={err('system.settlement_months')}
            hint="労働基準法 第32条の3第1項で「3箇月以内」と定められています。"
            options={[{ value: '1', label: '1か月' }, { value: '2', label: '2か月' }, { value: '3', label: '3か月' }]} />
          <Field label="清算期間の開始（最初の清算期間の月）" error={err('system.start_period')}
            hint="開始日は、その月の勤怠の期間の初日（締日の翌日）です。以後、この長さで区切ります。">
            {(id) => (
              <input id={id} type="month" value={flex.start_period || monthOfToday(today)}
                onChange={(ev) => onFlex({ start_period: ev.target.value })} />
            )}
          </Field>
          <TextField label="標準となる1日の労働時間（分）" type="number" value={String(flex.standard_day_minutes)}
            onChange={(v) => onFlex({ standard_day_minutes: Number(v) || 0 })} error={err('system.standard_day_minutes')}
            hint="労働基準法施行規則 第12条の3第1項第1号。休暇を取った日は、この時間を働いたものとして過不足を数えます。" />
          {flex.settlement_months > 1 && (
            <TextField label="労使協定の有効期間の終わり" type="date" value={flex.agreement_expires_on}
              onChange={(v) => onFlex({ agreement_expires_on: v })} error={err('system.agreement_expires_on')}
              hint="清算期間が1か月を超えるときに必要です（労働基準法施行規則 第12条の3第1項第4号）。届出も必要です。" />
          )}
          <Field label="コアタイム">
            {(id) => (
              <label className="check mb-0" htmlFor={id}>
                <input id={id} type="checkbox" checked={flex.full_flex}
                  onChange={(ev) => onFlex({ full_flex: ev.target.checked, core_start: '', core_end: '' })} />
                完全フレックス（コアタイムを設けない）
              </label>
            )}
          </Field>
          {!flex.full_flex && (
            <>
              <Field label="コアタイム（はじめ）" error={err('system.core_start')}>
                {(id) => <input id={id} type="time" value={flex.core_start} onChange={(ev) => onFlex({ core_start: ev.target.value })} />}
              </Field>
              <Field label="コアタイム（おわり）">
                {(id) => <input id={id} type="time" value={flex.core_end} onChange={(ev) => onFlex({ core_end: ev.target.value })} />}
              </Field>
            </>
          )}
          <Field label="フレキシブルタイム（はじめ）" error={err('system.flex_start')}>
            {(id) => <input id={id} type="time" value={flex.flex_start} onChange={(ev) => onFlex({ flex_start: ev.target.value })} />}
          </Field>
          <Field label="フレキシブルタイム（おわり）">
            {(id) => <input id={id} type="time" value={flex.flex_end} onChange={(ev) => onFlex({ flex_end: ev.target.value })} />}
          </Field>
        </div>
        <Notice tone="warn" title="フレックスタイム制で対応していないこと">
          <ul className="compact-list mb-0">
            <li>44時間の特例（特例措置対象事業場）には対応していません。週40時間の総枠で数えます。</li>
            <li>完全週休2日制の特例（労働日数×8時間を総枠とする計算）には対応していません。</li>
            <li>不足時間を次の清算期間へ繰り越すことはできません（不足時間として示します）。超過時間も繰り越しません。</li>
            <li>コアタイムを決めた型では、コアタイムの遅刻・早退を数えます。完全フレックスでは数えません。</li>
          </ul>
        </Notice>
      </>
    )
  }
  if (system !== WORK_SYSTEM_VARIABLE_MONTH && system !== WORK_SYSTEM_VARIABLE_YEAR) return null
  const year = system === WORK_SYSTEM_VARIABLE_YEAR
  return (
    <>
      <div className="form-grid">
        {year && (
          <TextField label="対象期間の長さ（か月）" type="number" value={String(variable.months)}
            onChange={(v) => onVariable({ months: Number(v) || 0 })} error={err('system.months')}
            hint="1か月を超え1年以内（2〜12か月。労働基準法 第32条の4第1項）。3か月を超えると、労働日数280日・週48時間などの限度が加わります。" />
        )}
        <Field label="対象期間の起算（最初の対象期間の月）" error={err('system.start_period')}
          hint="起算日は、その月の勤怠の期間の初日（締日の翌日）です（労働基準法施行規則 第12条の2第1項）。">
          {(id) => (
            <input id={id} type="month" value={variable.start_period || monthOfToday(today)}
              onChange={(ev) => onVariable({ start_period: ev.target.value })} />
          )}
        </Field>
        {year && (
          <>
            <TextField label="労使協定の有効期間の終わり" type="date" value={variable.agreement_expires_on}
              onChange={(v) => onVariable({ agreement_expires_on: v })} error={err('system.agreement_expires_on')}
              hint="様式第4号で所轄の労働基準監督署長へ届け出ます（労働基準法施行規則 第12条の4第6項）。" />
            <TextField label="特定期間（はじめ・任意）" type="date" value={variable.special_from}
              onChange={(v) => onVariable({ special_from: v })} error={err('system.special_from')}
              hint="特定期間では、連続して労働させる日数の限度が「1週間に1日の休日が確保できる日数」になります（同 第12条の4第5項）。" />
            <TextField label="特定期間（おわり・任意）" type="date" value={variable.special_to}
              onChange={(v) => onVariable({ special_to: v })} />
          </>
        )}
      </div>
      <Notice tone="warn" title="変形労働時間制で気をつけること">
        <ul className="compact-list mb-0">
          <li>対象期間の勤務日・勤務時間を、期間が始まる前に「清算期間・対象期間」の画面で確定してください。確定するまで、対象期間の時間外は計算しません。</li>
          <li>時間外は 日 → 週 → 対象期間 の三段階で数えます。この順序は行政解釈によるもので、一次資料の本文は未確認です。</li>
          <li>44時間の特例（特例措置対象事業場）には対応していません。週40時間の総枠で数えます。</li>
          <li>労使協定・就業規則・届出は、会社で行う手続です。このシステムが代わりに行うものではありません。</li>
        </ul>
      </Notice>
    </>
  )
}

/* --------------------------------------------- 清算期間・対象期間の画面 */

export function PeriodSection({ view, onSaved }: { view: PatternsView; onSaved: (m: string) => void }) {
  const systems = view.patterns.filter((p) => {
    const v = p.versions[p.versions.length - 1]
    return v && needsPeriod(v.work_system)
  })
  const [patternID, setPatternID] = useState<number>(systems[0]?.id ?? 0)
  if (!view.company_wide) {
    return <Notice tone="info" title="この画面は全社の範囲の人だけが使えます"><p className="mb-0">管理者に依頼してください。</p></Notice>
  }
  const first = systems[0]
  if (!first) {
    return (
      <EmptyState title="フレックス・変形労働時間制の勤務の型がありません"
        hint="「勤務の型」で労働時間制を選んだ型を作ると、ここで清算期間・対象期間を決められます。" />
    )
  }
  return (
    <>
      <SelectField label="勤務の型" value={String(patternID || first.id)} onChange={(v) => setPatternID(Number(v))}
        options={systems.map((p: WorkPattern) => ({ value: String(p.id), label: p.name }))} />
      <PeriodList patternID={patternID || first.id} onSaved={onSaved} />
    </>
  )
}

function PeriodList({ patternID, onSaved }: { patternID: number; onSaved: (m: string) => void }) {
  const queryClient = useQueryClient()
  const [openID, setOpenID] = useState<number>(0)
  const { data, isLoading, error } = useQuery({
    queryKey: ['work-system-periods', patternID],
    queryFn: () => api.get<{ view: SystemPeriodView }>(`/api/attendance/work-system/periods${query({ pattern_id: patternID })}`),
  })
  const refresh = async (message: string) => {
    await queryClient.invalidateQueries({ queryKey: ['work-system-periods'] })
    await queryClient.invalidateQueries({ queryKey: ['attendance-month'] })
    onSaved(message)
  }
  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  const v = data?.view
  if (!v) return null

  return (
    <>
      <div className="card">
        <h2>{v.system_label}</h2>
        <p className="text-sm">{v.system_summary}</p>
        {v.notices.length > 0 && (
          <Notice tone="info" title="この労働時間制について">
            <ul className="compact-list mb-0">{v.notices.map((n) => <li key={n}>{n}</li>)}</ul>
          </Notice>
        )}
      </div>

      <div className="card">
        <h2>期間</h2>
        {v.periods.length === 0 && <p className="text-sm text-weak">まだ期間を作っていません。下の「これから使う期間」から作ってください。</p>}
        {v.periods.length > 0 && (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>期間</th><th>状態</th><th className="num">総労働時間</th><th>確定</th><th><span className="sr-only">操作</span></th></tr>
              </thead>
              <tbody>
                {v.periods.map((p) => (
                  <tr key={p.id}>
                    <td className="nowrap">{formatDate(p.start_date)} 〜 {formatDate(p.end_date)}</td>
                    <td>
                      <Badge tone={p.status === 'fixed' ? 'green' : 'orange'}>{p.status_label}</Badge>
                      {p.fixed_late && <div className="text-sm text-weak">期間の開始後に確定</div>}
                    </td>
                    <td className="num">{p.planned_minutes ? hoursText(p.planned_minutes) : '—'}</td>
                    <td className="text-sm">{p.fixed_at ? `${p.fixed_by} ${formatDateTime(p.fixed_at)}` : '—'}</td>
                    <td className="nowrap">
                      <button type="button" className="btn btn-sm" onClick={() => setOpenID(openID === p.id ? 0 : p.id)}>
                        {openID === p.id ? '閉じる' : '中身を見る'}
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {openID > 0 && <PeriodDetail view={v} period={v.periods.find((p) => p.id === openID)!} onSaved={refresh} />}
      </div>

      {v.upcoming.length > 0 && (
        <div className="card">
          <h2>これから使う期間</h2>
          <p className="text-sm text-weak">
            勤務の型の設定（開始の月・期間の長さ）から割り出した期間です。使う期間を作ってください。
          </p>
          <ul className="compact-list">
            {v.upcoming.map((r) => (
              <li key={r.from}>
                {formatDate(r.from)} 〜 {formatDate(r.to)}（{r.label}）
                <NewPeriodButton patternID={patternID} index={r.index} flex={v.work_system === WORK_SYSTEM_FLEX} onSaved={refresh} />
              </li>
            ))}
          </ul>
        </div>
      )}
    </>
  )
}

function NewPeriodButton({ patternID, index, flex, onSaved }: {
  patternID: number; index: number; flex: boolean; onSaved: (m: string) => Promise<void>
}) {
  const [planned, setPlanned] = useState('')
  const create = useMutation({
    mutationFn: () => api.post<{ message: string }>('/api/attendance/work-system/periods', {
      pattern_id: patternID, index, planned_minutes: Number(planned) || 0,
    }),
    onSuccess: (res) => onSaved(res.message),
  })
  return (
    <span className="inline-actions">
      {flex && (
        <input type="number" value={planned} onChange={(ev) => setPlanned(ev.target.value)}
          placeholder="総労働時間（分）" aria-label="清算期間における総労働時間（分）" style={{ width: '10rem' }} />
      )}
      <SaveButton type="button" busy={create.isPending} onClick={() => create.mutate()}>この期間を作る</SaveButton>
      <ErrorBox error={create.error} />
    </span>
  )
}

function PeriodDetail({ view, period, onSaved }: {
  view: SystemPeriodView; period: SystemPeriod; onSaved: (m: string) => Promise<void>
}) {
  const [reason, setReason] = useState('')
  const check = useQuery({
    queryKey: ['work-system-period-check', period.id],
    queryFn: () => api.get<{ rows: PeriodPlanRow[]; events: PeriodEvent[]; interpretation: string }>(
      `/api/attendance/work-system/periods/${period.id}/check`),
  })
  const fix = useMutation({
    mutationFn: () => api.post<{ message: string }>(`/api/attendance/work-system/periods/${period.id}/fix`, { reason }),
    onSuccess: (res) => onSaved(res.message),
  })
  const cancel = useMutation({
    mutationFn: () => api.post<{ message: string }>(`/api/attendance/work-system/periods/${period.id}/cancel`, { reason }),
    onSuccess: (res) => onSaved(res.message),
  })
  if (check.isLoading) return <Loading />
  const rows = check.data?.rows ?? []
  const events = check.data?.events ?? []
  const bad = rows.some((r) => r.check.violations.length > 0)

  return (
    <div className="sub-card">
      <h3>{formatDate(period.start_date)} 〜 {formatDate(period.end_date)} の勤務日・勤務時間</h3>
      {view.needs_fix && (
        <p className="text-sm">
          {period.status === 'fixed'
            ? '確定しています。変えるには「確定した対象期間を変える」権限と理由が要ります（履歴に残ります）。'
            : '確定するまで、対象期間の時間外は計算しません。期間が始まる前に確定してください。'}
        </p>
      )}
      {rows.length === 0 && <p className="text-sm text-weak">この期間にこの勤務の型を使う社員がいません。先に「割り当て」で当ててください。</p>}
      {rows.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr><th>社員</th><th className="num">勤務日</th><th className="num">所定の合計</th><th className="num">法定の総枠</th><th>確かめ</th></tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.employee.id}>
                  <td>{r.employee.name}</td>
                  <td className="num">{r.check.work_days}日</td>
                  <td className="num">{hoursText(r.check.planned_minutes)}</td>
                  <td className="num">{hoursText(r.check.frame_minutes)}</td>
                  <td>
                    {r.check.violations.length === 0
                      ? <Badge tone="green">法令上の限度の中</Badge>
                      : <ul className="compact-list mb-0">{r.check.violations.map((x) => <li key={x} className="text-danger">{x}</li>)}</ul>}
                    {r.check.notices.map((x) => <div key={x} className="text-sm text-weak">{x}</div>)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {view.needs_fix && (
        <>
          <TextField label="理由（期間の開始後の確定・確定後の変更に必要）" value={reason} onChange={setReason}
            error={fieldError(fix.error, 'reason') || fieldError(cancel.error, 'reason')}
            hint="入れた理由は記録に残ります。" />
          <div className="inline-actions">
            <SaveButton type="button" busy={fix.isPending} disabled={bad || rows.length === 0} onClick={() => fix.mutate()}>
              {period.status === 'fixed' ? '確定した内容を変える' : 'この期間を確定する'}
            </SaveButton>
            {period.status === 'fixed' && view.can_change && (
              <button type="button" className="btn" disabled={cancel.isPending} onClick={() => cancel.mutate()}>確定を取り消す</button>
            )}
          </div>
          <ErrorBox error={fix.error} />
          <ErrorBox error={cancel.error} />
        </>
      )}
      {events.length > 0 && (
        <details>
          <summary>この期間の記録（{events.length} 件）</summary>
          <ul className="compact-list">
            {events.map((ev) => (
              <li key={ev.id}>
                {formatDateTime(ev.created_at)}　{ev.kind_label}
                {ev.late && '（期間の開始後）'}
                {ev.actor && `　${ev.actor}`}
                {ev.reason && <div className="text-sm text-weak">理由：{ev.reason}</div>}
              </li>
            ))}
          </ul>
        </details>
      )}
      {check.data?.interpretation && <p className="text-sm text-weak mb-0">{check.data.interpretation}</p>}
    </div>
  )
}

/* --------------------------------------------- 打刻の位置（GPS 打刻） */

export function PunchLocationsCard({ employeeID, period }: { employeeID: number; period: string }) {
  const saved = useSaveFeedback()
  const { data, isLoading, error } = useQuery({
    queryKey: ['punch-locations', employeeID, period],
    queryFn: () => api.get<{ view: import('../../api/people').PunchLocationView }>(
      `/api/attendance/locations${query({ employee_id: employeeID, period })}`),
  })
  if (isLoading) return <Loading />
  if (error) return <ErrorBox error={error} />
  const v = data?.view
  if (!v) return null
  return (
    <div className="card">
      <h2>打刻の位置（GPS打刻）</h2>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      {!v.enabled && <p className="text-sm text-weak">いまはGPS打刻を使わない設定です（記録が残っている打刻だけ出します）。</p>}
      {v.rows.length === 0 && <p className="text-sm text-weak">この月の打刻はありません。</p>}
      {v.rows.length > 0 && (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr><th>日付</th><th>打刻</th><th>位置</th><th className="num">精度</th><th>端末が取った時刻</th></tr>
            </thead>
            <tbody>
              {v.rows.map((r) => (
                <tr key={r.punch_id}>
                  <td className="nowrap">{formatDate(r.work_date)}</td>
                  <td className="nowrap">{r.kind_label}</td>
                  <td>
                    {r.lat !== null && r.lng !== null
                      ? <a href={r.map_url} target="_blank" rel="noreferrer">{r.lat.toFixed(6)}, {r.lng.toFixed(6)}</a>
                      : <span className="text-weak">{r.purged ? '保存の期間を過ぎたため消しました' : r.status_label}</span>}
                  </td>
                  <td className="num">{r.accuracy !== null ? `約${Math.round(r.accuracy)}m` : '—'}</td>
                  <td className="text-sm">{r.at ? formatDateTime(r.at) : '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="text-sm text-weak">{v.notice}　位置情報は {v.retention_days} 日で自動的に消します。</p>
      <p className="text-sm text-weak mb-0">{v.spoof_note}</p>
    </div>
  )
}
