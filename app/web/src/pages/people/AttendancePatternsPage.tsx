/**
 * 勤怠: 社員ごとの勤務の型。
 *
 * 勤務の型（始業・終業・休憩・所定・出勤の曜日・法定休日・日をまたぐ勤務・遅刻早退の判定・丸め・勤務場所）を作り、
 * 会社・部署・雇用区分・社員の 4 段に、いつからいつまで使うかを決めて割り当てます。日ごとのシフトは型より優先します。
 * 設定を変えても、記録のある過去の日は黙って計算し直さず、「設定の変更を反映」で前と後を確かめてから反映します。
 */
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, query } from '../../api/client'
import type {
  BreakSlot, FlexParams, PatternAssignment, PatternResolveView, PatternVersion, PatternsView, PendingApplyResult,
  PendingView, Rounding, ShiftDay, ShiftMonthView, VariableParams, WorkPattern,
} from '../../api/people'
import { WEEKDAYS, hoursText } from '../../api/people'
import {
  Badge, ConfirmDialog, EmptyState, ErrorBox, Field, Loading, Notice, SelectField, TextField, fieldError, formatDate,
} from '../../components/ui'
import { SaveButton, SavedBanner, useSaveFeedback } from '../../components/form'
import { useConfirmPopup } from '../../components/ConfirmPopup'
import { PeriodSection, WorkSystemFields, emptyFlex, emptyVariable, needsPeriod } from './AttendanceWorkSystem'

type Tab = 'patterns' | 'assign' | 'shifts' | 'periods' | 'pending' | 'check'

const TABS: { key: Tab; label: string }[] = [
  { key: 'patterns', label: '勤務の型' },
  { key: 'assign', label: '割り当て' },
  { key: 'shifts', label: 'シフト' },
  { key: 'periods', label: '清算期間・対象期間' },
  { key: 'pending', label: '設定の変更を反映' },
  { key: 'check', label: '適用の確認' },
]

const LATE_EARLY = [
  { value: 'scheduled', label: '所定の始業・終業で判定する' },
  { value: 'none', label: '判定しない（遅刻・早退を数えない）' },
]

const ROUND_UNITS = [
  { value: '0', label: '丸めない' }, { value: '5', label: '5分' }, { value: '10', label: '10分' },
  { value: '15', label: '15分' }, { value: '30', label: '30分' },
]

export function AttendancePatternsPage() {
  const [tab, setTab] = useState<Tab>('patterns')
  const saved = useSaveFeedback()
  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-patterns'],
    queryFn: () => api.get<{ view: PatternsView }>('/api/attendance/patterns'),
  })

  return (
    <>
      <div className="page-header">
        <div>
          <h1>勤務の型（社員ごとの勤務の設定）</h1>
          <p className="page-description">
            始業・終業・休憩・出勤の曜日などを「型」として作り、会社・部署・雇用区分・社員ごとに、いつから使うかを決めます。
            遅刻・早退は、その人の型（シフトがあればシフト）の時刻で判定します。
          </p>
        </div>
        <div className="spacer" />
        <Link to="/attendance/settings" className="btn">勤怠の設定へ</Link>
      </div>

      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />
      {isLoading && <Loading />}

      {data && (
        <>
          <Notice tone="info" title="設定を変えても、過去の勤怠は黙って変わりません">
            <p className="mb-0">
              型・割り当て・シフト・会社カレンダーを変えても、記録のある過去の日は計算し直しません。
              変わる日は「設定の変更を反映」で、変わる前と後を見てから反映します。締めた月は変わりません。
            </p>
          </Notice>
          {!data.view.company_wide && (
            <Notice tone="warn" title="会社全体の設定は変えられません">
              <p className="mb-0">
                勤務の型の中身と、会社・雇用区分の割り当ては、勤怠の設定の権限を「全社」の範囲で持つ人だけが変えられます。
                部署・社員の割り当てとシフトは、見てよい範囲の中で変えられます。
              </p>
            </Notice>
          )}

          <div className="seg" role="tablist" aria-label="勤務の型の画面">
            {TABS.map((t) => (
              <label key={t.key} className={`seg-item${tab === t.key ? ' active' : ''}`}>
                <input type="radio" name="pattern-tab" className="sr-only" checked={tab === t.key} onChange={() => setTab(t.key)} />
                <strong>{t.label}</strong>
              </label>
            ))}
          </div>

          {tab === 'patterns' && <PatternsSection view={data.view} onSaved={saved.succeed} />}
          {tab === 'assign' && <AssignSection view={data.view} onSaved={saved.succeed} />}
          {tab === 'shifts' && <ShiftSection view={data.view} onSaved={saved.succeed} />}
          {tab === 'periods' && <PeriodSection view={data.view} onSaved={saved.succeed} />}
          {tab === 'pending' && <PendingSection onSaved={saved.succeed} />}
          {tab === 'check' && <CheckSection view={data.view} />}
        </>
      )}
    </>
  )
}

/* ------------------------------------------------------------- 勤務の型 */

interface PatternForm {
  name: string
  note: string
  effective_from: string
  work_system: string
  flex: FlexParams
  variable: VariableParams
  change_reason: string
  work_start: string
  work_end: string
  breaks: BreakSlot[]
  break_minutes: string
  auto_break: boolean
  scheduled_minutes: string
  work_weekdays: number[]
  legal_holiday_weekday: number
  use_company_calendar: boolean
  late_early_rule: string
  rounding: Rounding
  /** 打刻の要らない型（直行直帰が常の職種など）。この型の日は「未確認」にしない */
  no_punch: boolean
  rounding_reason: string
  rounding_acknowledged: boolean
  location: string
  version_note: string
  version: number
}

function emptyForm(today: string): PatternForm {
  return {
    name: '', note: '', effective_from: today, work_system: 'normal', flex: emptyFlex(),
    variable: emptyVariable('variable_month'), change_reason: '',
    work_start: '09:00', work_end: '18:00', breaks: [],
    break_minutes: '60', auto_break: true, scheduled_minutes: '', work_weekdays: [1, 2, 3, 4, 5],
    legal_holiday_weekday: 0, use_company_calendar: true, late_early_rule: 'scheduled',
    rounding: { in: {}, out: {}, display: { in: {}, out: {} } }, no_punch: false,
    rounding_reason: '', rounding_acknowledged: false,
    location: '', version_note: '', version: 0,
  }
}

/** paramsOf は、保存済みの版の労働時間制の設定（system_params）を form の形にする。 */
function paramsOf<T>(v: PatternVersion | undefined, fallback: T): T {
  if (!v || !v.system_params) return fallback
  return { ...fallback, ...(v.system_params as Partial<T>) }
}

function formOf(p: WorkPattern, v: PatternVersion | undefined, today: string): PatternForm {
  const base = emptyForm(today)
  if (!v) return { ...base, name: p.name, note: p.note, version: p.version }
  return {
    name: p.name, note: p.note, effective_from: today, work_system: v.work_system || 'normal',
    flex: paramsOf(v.work_system === 'flex' ? v : undefined, emptyFlex()),
    variable: paramsOf(v.work_system.startsWith('variable') ? v : undefined, emptyVariable(v.work_system)),
    change_reason: '',
    work_start: v.work_start, work_end: v.work_end,
    breaks: v.breaks ?? [], break_minutes: String(v.break_minutes), auto_break: v.auto_break,
    scheduled_minutes: '', work_weekdays: v.work_weekdays ?? [], legal_holiday_weekday: v.legal_holiday_weekday,
    use_company_calendar: v.use_company_calendar, late_early_rule: v.late_early_rule,
    rounding: { in: v.rounding?.in ?? {}, out: v.rounding?.out ?? {}, display: v.rounding?.display ?? { in: {}, out: {} } },
    no_punch: v.punch_required === false, rounding_reason: v.rounding_reason ?? '', rounding_acknowledged: false,
    location: v.location, version_note: '', version: p.version,
  }
}

function toBody(f: PatternForm) {
  return {
    name: f.name, note: f.note, effective_from: f.effective_from, work_system: f.work_system,
    flex: f.flex, variable: f.variable, change_reason: f.change_reason,
    work_start: f.work_start, work_end: f.work_end,
    breaks: f.breaks, break_minutes: Number(f.break_minutes) || 0, auto_break: f.auto_break,
    scheduled_minutes: Number(f.scheduled_minutes) || 0, work_weekdays: f.work_weekdays,
    legal_holiday_weekday: f.legal_holiday_weekday, use_company_calendar: f.use_company_calendar,
    late_early_rule: f.late_early_rule, rounding: f.rounding, no_punch: f.no_punch,
    rounding_reason: f.rounding_reason, rounding_acknowledged: f.rounding_acknowledged, location: f.location,
    version_note: f.version_note, version: f.version,
  }
}

function PatternsSection({ view, onSaved }: { view: PatternsView; onSaved: (m: string) => void }) {
  const [editing, setEditing] = useState<{ pattern?: WorkPattern; form: PatternForm } | null>(null)
  const canEdit = view.company_wide

  return (
    <>
      <div className="card">
        <h2>会社の標準</h2>
        {view.company_standard ? (
          <p>
            <strong>{view.company_standard.pattern_name}</strong>　{view.company_standard.summary}
          </p>
        ) : (
          <p className="text-weak">会社の標準の勤務の型がありません。</p>
        )}
        <p className="text-sm text-weak mb-0">
          始業・終業・休憩・休日は、この「会社の標準」の型で決めます（勤怠の設定の画面では変えられません）。
          部署・雇用区分・社員に別の型を割り当てると、その人はそちらの型になります。
        </p>
      </div>

      <div className="card">
        <div className="page-header">
          <h2>勤務の型</h2>
          <div className="spacer" />
          {canEdit && (
            <button type="button" className="btn btn-save" onClick={() => setEditing({ form: emptyForm(view.today) })}>
              勤務の型を作る
            </button>
          )}
        </div>
        {view.patterns.length === 0 ? (
          <EmptyState icon="🕘" title="勤務の型がありません" hint="「勤務の型を作る」で、パートや夜勤などの勤務の型を作れます。" />
        ) : (
          view.patterns.map((p) => {
            const cur = p.versions[p.versions.length - 1]
            return (
              <div key={p.id} className="card" style={{ marginBottom: 12 }}>
                <div className="page-header">
                  <div>
                    <h3 style={{ marginBottom: 4 }}>
                      {p.name}{' '}
                      {p.code === 'company' && <Badge tone="blue">会社の標準</Badge>}{' '}
                      {!p.is_active && <Badge tone="gray">使っていません</Badge>}
                    </h3>
                    <div className="text-sm">{cur?.summary ?? '中身がありません'}</div>
                    {cur?.system_summary && <div className="text-sm text-weak">{cur.system_summary}</div>}
                    {p.note && <div className="text-sm text-weak">{p.note}</div>}
                  </div>
                  <div className="spacer" />
                  {canEdit && (
                    <button type="button" className="btn btn-sm" onClick={() => setEditing({ pattern: p, form: formOf(p, cur, view.today) })}>
                      中身を変える（いつから）
                    </button>
                  )}
                </div>
                {cur?.warnings?.map((w) => (
                  <Notice key={w} tone="warn" title="丸めの設定について">
                    <p className="mb-0">{w}</p>
                  </Notice>
                ))}
                <details>
                  <summary>これまでの中身（{p.versions.length} 件）</summary>
                  <div className="table-wrap">
                    <table className="data">
                      <thead><tr><th>いつから</th><th>中身</th><th>入れた人</th></tr></thead>
                      <tbody>
                        {[...p.versions].reverse().map((v) => (
                          <tr key={v.id}>
                            <td className="nowrap">{v.effective_from <= '0001-01-01' ? 'はじめから' : formatDate(v.effective_from)}</td>
                            <td>{v.summary}{v.note && <div className="text-sm text-weak">{v.note}</div>}</td>
                            <td className="text-sm">{v.created_by}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </details>
              </div>
            )
          })
        )}
      </div>

      {editing && (
        <PatternDialog
          pattern={editing.pattern} form={editing.form} view={view}
          onClose={() => setEditing(null)} onSaved={(m) => { setEditing(null); onSaved(m) }}
        />
      )}
    </>
  )
}

function PatternDialog({ pattern, form: initial, view, onClose, onSaved }: {
  pattern?: WorkPattern
  form: PatternForm
  view: PatternsView
  onClose: () => void
  onSaved: (message: string) => void
}) {
  const caution = view.rounding_caution
  const queryClient = useQueryClient()
  const [f, setF] = useState<PatternForm>(initial)
  const set = (patch: Partial<PatternForm>) => setF((cur) => ({ ...cur, ...patch }))
  const save = useMutation({
    mutationFn: () => pattern
      ? api.post<{ message: string }>(`/api/attendance/patterns/${pattern.id}/versions`, toBody(f))
      : api.post<{ message: string }>('/api/attendance/patterns', toBody(f)),
    onSuccess: async (res) => {
      await queryClient.invalidateQueries({ queryKey: ['attendance-patterns'] })
      await queryClient.invalidateQueries({ queryKey: ['attendance-month'] })
      onSaved(res.message)
    },
  })
  const fe = (name: string) => fieldError(save.error, name)
  const active = (r: { unit?: number; dir?: string }) => (r.unit ?? 0) > 1 && (r.dir === 'up' || r.dir === 'down')
  const cuts = (active(f.rounding.in) && f.rounding.in.dir === 'up') || (active(f.rounding.out) && f.rounding.out.dir === 'down')
  const lengthens = (active(f.rounding.in) && f.rounding.in.dir === 'down') || (active(f.rounding.out) && f.rounding.out.dir === 'up')
  const oneSided = cuts && !lengthens
  const anyRound = active(f.rounding.in) || active(f.rounding.out) ||
    active(f.rounding.display.in) || active(f.rounding.display.out)

  const toggleDay = (d: number) => {
    const next = f.work_weekdays.includes(d) ? f.work_weekdays.filter((x) => x !== d) : [...f.work_weekdays, d].sort((a, b) => a - b)
    set({ work_weekdays: next, legal_holiday_weekday: next.includes(f.legal_holiday_weekday) ? -1 : f.legal_holiday_weekday })
  }

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!save.isPending) onClose() }}>
      <div className="dialog wide" onClick={(ev) => ev.stopPropagation()}>
        <h2>{pattern ? `「${pattern.name}」の中身を変える` : '勤務の型を作る'}</h2>
        {pattern && (
          <p className="text-sm text-weak">
            変えた内容は、選んだ日から使います。前の中身はそのまま残り、締めた月と、記録のある過去の日は変わりません。
          </p>
        )}
        <div className="form-grid">
          {!pattern && (
            <TextField label="名前" required value={f.name} onChange={(v) => set({ name: v })} error={fe('name')}
              placeholder="例）パート（午後）" />
          )}
          <TextField label="いつから使う" type="date" value={f.effective_from} onChange={(v) => set({ effective_from: v })}
            error={fe('effective_from')} hint={pattern ? 'この日から新しい中身を使います。' : '空なら、はじめから使います。'} />
          <SelectField label="労働時間制" value={f.work_system} error={fe('work_system')}
            onChange={(v) => set({ work_system: v, flex: emptyFlex(), variable: emptyVariable(v) })}
            hint={view.work_systems.find((w) => w.code === f.work_system)?.note}
            options={view.work_systems.filter((w) => w.supported).map((w) => ({ value: w.code, label: w.label }))} />
          <Field label="始業" error={fe('work_start')}>
            {(id) => <input id={id} type="time" value={f.work_start} onChange={(ev) => set({ work_start: ev.target.value })} />}
          </Field>
          <Field label="終業" error={fe('work_end')} hint="始業と同じか前の時刻にすると、日をまたぐ勤務（夜勤）になります。">
            {(id) => <input id={id} type="time" value={f.work_end} onChange={(ev) => set({ work_end: ev.target.value })} />}
          </Field>
        </div>

        <h3>休憩</h3>
        {f.breaks.length === 0 && (
          <TextField label="休憩（分）" type="number" value={f.break_minutes} onChange={(v) => set({ break_minutes: v })}
            error={fe('break_minutes')} hint="時間帯を決めないときの休憩。勤務が6時間を超える日に差し引きます。" />
        )}
        {f.breaks.map((b, i) => (
          <div key={i} className="form-grid">
            <Field label={`休憩${i + 1} はじめ`} error={fe('breaks')}>
              {(id) => (
                <input id={id} type="time" value={b.start}
                  onChange={(ev) => set({ breaks: f.breaks.map((x, j) => (i === j ? { ...x, start: ev.target.value } : x)) })} />
              )}
            </Field>
            <Field label={`休憩${i + 1} おわり`}>
              {(id) => (
                <input id={id} type="time" value={b.end}
                  onChange={(ev) => set({ breaks: f.breaks.map((x, j) => (i === j ? { ...x, end: ev.target.value } : x)) })} />
              )}
            </Field>
            <div className="field" style={{ alignSelf: 'end' }}>
              <button type="button" className="btn btn-sm btn-outline-danger"
                onClick={() => set({ breaks: f.breaks.filter((_, j) => j !== i) })}>
                この休憩を消す
              </button>
            </div>
          </div>
        ))}
        <div className="btn-row">
          <button type="button" className="btn btn-sm"
            onClick={() => set({ breaks: [...f.breaks, { start: '12:00', end: '13:00' }], break_minutes: '0' })}>
            休憩の時間帯を足す
          </button>
        </div>
        <div className="checkbox-row">
          <input type="checkbox" id="auto-break-p" checked={f.auto_break} onChange={(ev) => set({ auto_break: ev.target.checked })} />
          <label htmlFor="auto-break-p">
            休憩の打刻が無い日は、上の休憩を差し引く
            <span className="hint" style={{ display: 'block' }}>
              時間帯を決めたときは、勤務の中にすっぽり入る時間帯だけを引きます（途中で帰った日は引きません）。
            </span>
          </label>
        </div>

        <h3>出勤の曜日・休日</h3>
        <Field label="出勤の曜日" error={fe('work_weekdays')}
          hint="曜日を選ばないと「出勤日はシフトで決める」型になります（シフトの無い日は所定の休日）。">
          {() => (
            <div className="weekday-row">
              {WEEKDAYS.map((w, i) => (
                <label key={w} className="checkbox-inline">
                  <input type="checkbox" checked={f.work_weekdays.includes(i)} onChange={() => toggleDay(i)} /> {w}
                </label>
              ))}
            </div>
          )}
        </Field>
        <div className="form-grid">
          <SelectField label="法定休日" value={String(f.legal_holiday_weekday)} error={fe('legal_holiday_weekday')}
            onChange={(v) => set({ legal_holiday_weekday: Number(v) })}
            options={[
              { value: '-1', label: '曜日では決めていない（カレンダーで指定）' },
              ...WEEKDAYS.map((w, i) => ({ value: String(i), label: `${w}曜日` })).filter((o) => !f.work_weekdays.includes(Number(o.value))),
            ]}
            hint="法定休日に働いた時間は「休日労働」として別に数えます。" />
          <TextField label="所定労働時間（分・任意）" type="number" value={f.scheduled_minutes}
            onChange={(v) => set({ scheduled_minutes: v })} error={fe('scheduled_minutes')}
            hint="空なら、始業から終業までから休憩を引いた時間になります。" />
          <SelectField label="遅刻・早退の判定" value={f.late_early_rule} onChange={(v) => set({ late_early_rule: v })}
            options={LATE_EARLY} error={fe('late_early_rule')} />
          <TextField label="勤務場所（任意）" value={f.location} onChange={(v) => set({ location: v })} error={fe('location')}
            placeholder="例）本社・A現場" />
        </div>
        <div className="checkbox-row">
          <input type="checkbox" id="use-cal" checked={f.use_company_calendar} onChange={(ev) => set({ use_company_calendar: ev.target.checked })} />
          <label htmlFor="use-cal">会社カレンダー（祝日・会社の休日・振替の出勤日）に従う</label>
        </div>
        <div className="checkbox-row">
          <input type="checkbox" id="no-punch" checked={f.no_punch} onChange={(ev) => set({ no_punch: ev.target.checked })} />
          <label htmlFor="no-punch">
            この型の人は打刻をしない
            <span className="hint" style={{ display: 'block' }}>
              打刻のいらない働き方（日報や報告で確かめる職種など）の型です。この型の日は「未確認の日」に出さず、月の締めを止めません。
            </span>
          </label>
        </div>

        <h3>打刻の丸め（既定は丸めません）</h3>
        <p className="text-sm text-weak">{caution}</p>
        <p className="text-sm text-weak">{view.rounding_keep_punch}</p>
        <h4>給与計算に使う丸め</h4>
        <div className="form-grid">
          <SelectField label="出勤の丸め" value={String(f.rounding.in.unit ?? 0)}
            onChange={(v) => set({ rounding: { ...f.rounding, in: Number(v) > 0 ? { unit: Number(v), dir: f.rounding.in.dir || 'down' } : {} } })}
            options={ROUND_UNITS} />
          {(f.rounding.in.unit ?? 0) > 0 && (
            <SelectField label="出勤の丸めの向き" value={f.rounding.in.dir ?? 'down'}
              onChange={(v) => set({ rounding: { ...f.rounding, in: { ...f.rounding.in, dir: v } } })}
              options={[{ value: 'down', label: '切り捨て（早く出勤したままにする）' }, { value: 'up', label: '切り上げ（働いた時間が短くなります）' }]} />
          )}
          <SelectField label="退勤の丸め" value={String(f.rounding.out.unit ?? 0)}
            onChange={(v) => set({ rounding: { ...f.rounding, out: Number(v) > 0 ? { unit: Number(v), dir: f.rounding.out.dir || 'up' } : {} } })}
            options={ROUND_UNITS} />
          {(f.rounding.out.unit ?? 0) > 0 && (
            <SelectField label="退勤の丸めの向き" value={f.rounding.out.dir ?? 'up'}
              onChange={(v) => set({ rounding: { ...f.rounding, out: { ...f.rounding.out, dir: v } } })}
              options={[{ value: 'up', label: '切り上げ（遅く退勤したままにする）' }, { value: 'down', label: '切り捨て（働いた時間が短くなります）' }]} />
          )}
        </div>
        <h4>表示だけの丸め（計算には使いません）</h4>
        <p className="text-sm text-weak">
          勤務表や帳票の見た目だけを整えます。労働時間・時間外・給与の計算には使わず、打刻の時刻も書き換えません
          （勤務表には、丸めた時刻のうしろに打刻の時刻をかっこで出します）。
        </p>
        <div className="form-grid">
          <SelectField label="出勤の表示の丸め" value={String(f.rounding.display.in.unit ?? 0)}
            onChange={(v) => set({ rounding: { ...f.rounding, display: { ...f.rounding.display, in: Number(v) > 0 ? { unit: Number(v), dir: f.rounding.display.in.dir || 'down' } : {} } } })}
            options={ROUND_UNITS} />
          {(f.rounding.display.in.unit ?? 0) > 0 && (
            <SelectField label="出勤の表示の丸めの向き" value={f.rounding.display.in.dir ?? 'down'}
              onChange={(v) => set({ rounding: { ...f.rounding, display: { ...f.rounding.display, in: { ...f.rounding.display.in, dir: v } } } })}
              options={[{ value: 'down', label: '切り捨て' }, { value: 'up', label: '切り上げ' }]} />
          )}
          <SelectField label="退勤の表示の丸め" value={String(f.rounding.display.out.unit ?? 0)}
            onChange={(v) => set({ rounding: { ...f.rounding, display: { ...f.rounding.display, out: Number(v) > 0 ? { unit: Number(v), dir: f.rounding.display.out.dir || 'up' } : {} } } })}
            options={ROUND_UNITS} />
          {(f.rounding.display.out.unit ?? 0) > 0 && (
            <SelectField label="退勤の表示の丸めの向き" value={f.rounding.display.out.dir ?? 'up'}
              onChange={(v) => set({ rounding: { ...f.rounding, display: { ...f.rounding.display, out: { ...f.rounding.display.out, dir: v } } } })}
              options={[{ value: 'up', label: '切り上げ' }, { value: 'down', label: '切り捨て' }]} />
          )}
        </div>
        {anyRound && (
          <TextField label="丸めを使う理由（必要）" required value={f.rounding_reason}
            onChange={(v) => set({ rounding_reason: v })} error={fe('rounding_reason')}
            placeholder="例）就業規則第○条のとおり、15分単位で運用するため"
            hint="いつから・なぜ丸めるかを記録に残します（版は追記だけなので、そのまま丸めの履歴になります）。" />
        )}
        {fe('rounding') && <div className="field-error">{fe('rounding')}</div>}
        {cuts && (
          <Notice tone="danger" title="働いた時間を短く数える丸めです">
            <p>{caution}</p>
            {oneSided && (
              <>
                <p><strong>{view.rounding_one_sided}</strong></p>
                <div className="checkbox-row mb-0">
                  <input type="checkbox" id="round-ack" checked={f.rounding_acknowledged}
                    onChange={(ev) => set({ rounding_acknowledged: ev.target.checked })} />
                  <label htmlFor="round-ack">労働者に一方的に不利な丸めであることを確認しました</label>
                </div>
              </>
            )}
          </Notice>
        )}
        <p className="text-sm text-weak">{view.rounding_not_added}</p>
        <WorkSystemFields
          system={f.work_system} flex={f.flex} variable={f.variable} today={view.today} err={fe}
          onFlex={(patch) => set({ flex: { ...f.flex, ...patch } })}
          onVariable={(patch) => set({ variable: { ...f.variable, ...patch } })}
        />
        {needsPeriod(f.work_system) && (
          <p className="text-sm">
            保存したあと、「清算期間・対象期間」で期間を作ってください
            {f.work_system !== 'flex' && '（変形労働時間制は、期間が始まる前に勤務日・勤務時間を確定します）'}。
          </p>
        )}

        <TextField label="メモ（任意）" value={f.version_note} onChange={(v) => set({ version_note: v })}
          hint="この中身にした理由など（記録に残ります）。" />
        {pattern && (
          <TextField label="変える理由（確定した対象期間にかかるときに必要）" value={f.change_reason}
            onChange={(v) => set({ change_reason: v })} error={fe('change_reason')}
            hint="確定した変形労働時間制の対象期間にかかる日から変えるときは、権限と理由が要ります（記録に残ります）。" />
        )}

        <ErrorBox error={save.error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={save.isPending}>キャンセル</button>
          <SaveButton type="button" busy={save.isPending} disabled={!pattern && !f.name.trim()} onClick={() => save.mutate()}>
            {pattern ? 'この日から使う' : '勤務の型を作る'}
          </SaveButton>
        </div>
      </div>
    </div>
  )
}

/* --------------------------------------------------------------- 割り当て */

function AssignSection({ view, onSaved }: { view: PatternsView; onSaved: (m: string) => void }) {
  const queryClient = useQueryClient()
  const confirm = useConfirmPopup()
  const [level, setLevel] = useState<PatternAssignment['level']>('employee')
  const [departmentID, setDepartmentID] = useState('')
  const [employmentType, setEmploymentType] = useState('')
  const [employeeID, setEmployeeID] = useState('')
  const [patternID, setPatternID] = useState('')
  const [from, setFrom] = useState(view.today)
  const [to, setTo] = useState('')
  const [note, setNote] = useState('')

  const invalidate = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['attendance-patterns'] }),
    queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
    queryClient.invalidateQueries({ queryKey: ['attendance-pending'] }),
  ])

  const add = useMutation({
    mutationFn: () => api.post<{ message: string; changes: string[] }>('/api/attendance/pattern-assignments', {
      level, department_id: Number(departmentID) || 0, employment_type: employmentType,
      employee_id: Number(employeeID) || 0, pattern_id: Number(patternID) || 0,
      effective_from: from, effective_to: level === 'company' ? '' : to, note,
    }),
    onSuccess: async (res) => {
      await invalidate()
      onSaved([res.message, ...(res.changes ?? [])].join(' '))
      setNote('')
    },
  })
  const remove = useMutation({
    mutationFn: (id: number) => api.del<{ message: string }>(`/api/attendance/pattern-assignments/${id}`),
    onSuccess: async (res) => { await invalidate(); onSaved(res.message) },
  })
  const end = useMutation({
    mutationFn: ({ a, day }: { a: PatternAssignment; day: string }) =>
      api.patch<{ message: string }>(`/api/attendance/pattern-assignments/${a.id}`, { effective_to: day, version: a.version }),
    onSuccess: async (res) => { await invalidate(); onSaved(res.message) },
  })
  const fe = (name: string) => fieldError(add.error, name)
  const active = view.patterns.filter((p) => p.is_active)

  return (
    <>
      <div className="card">
        <h2>割り当てを足す</h2>
        <p className="text-sm text-weak">
          ある日にどの型を使うかは、<strong>社員個別 → 雇用区分の標準 → 部署の標準（上の部署へさかのぼる）→ 会社の標準</strong> の順に探します。
        </p>
        <div className="form-grid">
          <SelectField label="だれに" value={level} onChange={(v) => setLevel(v as PatternAssignment['level'])}
            options={[
              { value: 'employee', label: '社員個別' },
              { value: 'employment_type', label: '雇用区分の標準' },
              { value: 'department', label: '部署の標準' },
              { value: 'company', label: '会社の標準' },
            ]} error={fe('level')} />
          {level === 'employee' && (
            <SelectField label="社員" value={employeeID} onChange={setEmployeeID} error={fe('employee_id')}
              options={[{ value: '', label: '選んでください' },
                ...view.employees.map((e) => ({ value: String(e.id), label: `${e.name}（${e.department || '部署なし'}）` }))]} />
          )}
          {level === 'employment_type' && (
            <SelectField label="雇用区分" value={employmentType} onChange={setEmploymentType} error={fe('employment_type')}
              options={[{ value: '', label: '選んでください' }, ...view.employment_types.map((t) => ({ value: t.code, label: t.label }))]} />
          )}
          {level === 'department' && (
            <SelectField label="部署" value={departmentID} onChange={setDepartmentID} error={fe('department_id')}
              options={[{ value: '', label: '選んでください' },
                ...view.departments.filter((d) => d.in_scope).map((d) => ({ value: String(d.id), label: d.name }))]} />
          )}
          <SelectField label="勤務の型" value={patternID} onChange={setPatternID} error={fe('pattern_id')}
            options={[{ value: '', label: '選んでください' }, ...active.map((p) => ({ value: String(p.id), label: p.name }))]} />
          <TextField label="いつから" type="date" value={from} onChange={setFrom} error={fe('effective_from')} />
          {level !== 'company' && (
            <TextField label="いつまで（空なら終わりなし）" type="date" value={to} onChange={setTo} error={fe('effective_to')}
              hint="期間を決めると、その後は前の割り当て（または上の段）に戻ります。" />
          )}
          <TextField label="メモ（任意）" value={note} onChange={setNote} error={fe('note')} />
        </div>
        <ErrorBox error={add.error} />
        <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
          <SaveButton type="button" busy={add.isPending} disabled={!patternID} onClick={() => add.mutate()}>
            割り当てる
          </SaveButton>
        </div>
      </div>

      <div className="card">
        <h2>いまの割り当て</h2>
        {view.assignments.length === 0 ? (
          <EmptyState icon="🗂️" title="割り当てがありません" hint="会社の標準だけが使われます。" />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>だれに</th><th>相手</th><th>勤務の型</th><th>期間</th><th>メモ</th><th><span className="sr-only">操作</span></th></tr></thead>
              <tbody>
                {view.assignments.map((a) => (
                  <tr key={a.id}>
                    <td className="nowrap">{a.level_label}</td>
                    <td className="nowrap">{a.target_label}</td>
                    <td>{a.pattern_name}</td>
                    <td className="nowrap">
                      {a.effective_from <= '0001-01-01' ? 'はじめから' : formatDate(a.effective_from)}
                      {' 〜 '}
                      {a.effective_to ? formatDate(a.effective_to) : '（終わりなし）'}
                    </td>
                    <td className="text-sm">{a.note}</td>
                    <td className="actions">
                      {a.level !== 'company' && (
                        <button type="button" className="btn btn-sm" disabled={end.isPending}
                          onClick={async () => {
                            const day = window.prompt('いつまで使いますか？（YYYY-MM-DD。空なら終わりなし）', a.effective_to || '')
                            if (day === null) return
                            end.mutate({ a, day: day.trim() })
                          }}>
                          期間を変える
                        </button>
                      )}
                      <button type="button" className="btn btn-sm btn-outline-danger" disabled={remove.isPending}
                        onClick={async () => {
                          const ok = await confirm({
                            title: 'この割り当てを消しますか？',
                            message: (
                              <p>
                                {a.target_label} の「{a.pattern_name}」の割り当てを消します。
                                これからの日は、上の段（雇用区分・部署・会社の標準）の型に戻ります。
                                記録のある過去の日は、「設定の変更を反映」で確かめてから反映します（締めた月は変わりません）。
                              </p>
                            ),
                            confirmLabel: '消す',
                          })
                          if (ok) remove.mutate(a.id)
                        }}>
                        消す
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <ErrorBox error={remove.error} />
        <ErrorBox error={end.error} />
      </div>
    </>
  )
}

/* ----------------------------------------------------------------- シフト */

interface ShiftDraft {
  kind: string
  start: string
  end: string
  breakMinutes: string
  note: string
}

function draftOf(d: ShiftDay): ShiftDraft {
  if (!d.shift) return { kind: '', start: '', end: '', breakMinutes: '', note: '' }
  return {
    kind: d.shift.kind, start: d.shift.work_start, end: d.shift.work_end,
    breakMinutes: String(d.shift.break_minutes || ''), note: d.shift.note,
  }
}

function ShiftSection({ view, onSaved }: { view: PatternsView; onSaved: (m: string) => void }) {
  const queryClient = useQueryClient()
  const [employeeID, setEmployeeID] = useState(view.employees[0] ? String(view.employees[0].id) : '')
  const [period, setPeriod] = useState('')
  const [drafts, setDrafts] = useState<Record<string, ShiftDraft>>({})

  const shifts = useQuery({
    queryKey: ['attendance-shifts', employeeID, period],
    queryFn: () => api.get<{ view: ShiftMonthView }>(`/api/attendance/shifts${query({ employee_id: employeeID, period })}`),
    enabled: employeeID !== '',
  })
  const save = useMutation({
    mutationFn: () => {
      const v = shifts.data?.view
      const set: Record<string, unknown>[] = []
      const remove: string[] = []
      for (const d of v?.days ?? []) {
        const draft = drafts[d.date]
        if (!draft) continue
        if (draft.kind === '') {
          if (d.shift) remove.push(d.date)
          continue
        }
        set.push({
          date: d.date, kind: draft.kind, work_start: draft.start, work_end: draft.end,
          break_minutes: Number(draft.breakMinutes) || 0, note: draft.note,
        })
      }
      return api.put<{ message: string }>('/api/attendance/shifts', { employee_id: Number(employeeID), set, remove })
    },
    onSuccess: async (res) => {
      setDrafts({})
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['attendance-shifts'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-pending'] }),
      ])
      onSaved(res.message)
    },
  })

  const v = shifts.data?.view
  const setDraft = (date: string, patch: Partial<ShiftDraft>, base: ShiftDay) => {
    setDrafts((cur) => ({ ...cur, [date]: { ...(cur[date] ?? draftOf(base)), ...patch } }))
  }

  return (
    <div className="card">
      <h2>シフト（日ごとの勤務。勤務の型より優先します）</h2>
      <div className="form-grid">
        <SelectField label="社員" value={employeeID} onChange={(x) => { setEmployeeID(x); setDrafts({}) }}
          options={view.employees.map((e) => ({ value: String(e.id), label: `${e.name}（${e.department || '部署なし'}）` }))} />
      </div>
      {shifts.isLoading && <Loading />}
      <ErrorBox error={shifts.error} />
      {v && (
        <>
          <div className="month-nav">
            <button type="button" className="btn" onClick={() => { setPeriod(v.prev); setDrafts({}) }}>← 前の月</button>
            <h3 className="month-title">{v.title}</h3>
            <button type="button" className="btn" onClick={() => { setPeriod(v.next); setDrafts({}) }}>次の月 →</button>
          </div>
          {v.closed && (
            <Notice tone="ok" title="この月は締め済みです">
              <p className="mb-0">締めた月のシフトは変えられません。直すときは「月の締め」で締めを解除してください。</p>
            </Notice>
          )}
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>日付</th><th>型のとおり</th><th>シフト</th><th>始業</th><th>終業</th><th className="num">休憩(分)</th><th>メモ</th></tr>
              </thead>
              <tbody>
                {v.days.map((d) => {
                  const draft = drafts[d.date] ?? draftOf(d)
                  return (
                    <tr key={d.date} className={`tc-${d.plan_type}`}>
                      <td className="nowrap">{d.date_text}{d.has_record && <span className="text-sm text-weak">（記録あり）</span>}</td>
                      <td className="text-sm">{d.base}</td>
                      <td>
                        <select aria-label={`${d.date_text} のシフト`} value={draft.kind} disabled={v.closed}
                          onChange={(ev) => setDraft(d.date, { kind: ev.target.value }, d)}>
                          <option value="">（型のとおり）</option>
                          <option value="work">出勤</option>
                          <option value="off">休み（所定の休日）</option>
                          <option value="legal_off">休み（法定休日）</option>
                        </select>
                      </td>
                      <td>
                        {draft.kind === 'work' && (
                          <input type="time" aria-label={`${d.date_text} の始業`} value={draft.start} disabled={v.closed}
                            onChange={(ev) => setDraft(d.date, { start: ev.target.value }, d)} />
                        )}
                      </td>
                      <td>
                        {draft.kind === 'work' && (
                          <input type="time" aria-label={`${d.date_text} の終業`} value={draft.end} disabled={v.closed}
                            onChange={(ev) => setDraft(d.date, { end: ev.target.value }, d)} />
                        )}
                      </td>
                      <td className="num">
                        {draft.kind === 'work' && (
                          <input type="text" inputMode="numeric" style={{ width: 70 }} aria-label={`${d.date_text} の休憩（分）`}
                            value={draft.breakMinutes} disabled={v.closed}
                            onChange={(ev) => setDraft(d.date, { breakMinutes: ev.target.value }, d)} />
                        )}
                      </td>
                      <td>
                        {draft.kind !== '' && (
                          <input type="text" aria-label={`${d.date_text} のメモ`} value={draft.note} disabled={v.closed}
                            onChange={(ev) => setDraft(d.date, { note: ev.target.value }, d)} />
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
          <ErrorBox error={save.error} />
          <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
            <SaveButton type="button" busy={save.isPending} disabled={v.closed || Object.keys(drafts).length === 0}
              onClick={() => save.mutate()}>
              シフトを保存する
            </SaveButton>
          </div>
        </>
      )}
    </div>
  )
}

/* ------------------------------------------------- 設定の変更を反映 */

function PendingSection({ onSaved }: { onSaved: (m: string) => void }) {
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState(false)
  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-pending'],
    queryFn: () => api.get<PendingView>('/api/attendance/pending'),
  })
  const apply = useMutation({
    mutationFn: () => api.post<PendingApplyResult>('/api/attendance/pending/apply', {}),
    onSuccess: async (res) => {
      setConfirming(false)
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['attendance-pending'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-month'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-close'] }),
        queryClient.invalidateQueries({ queryKey: ['attendance-team'] }),
      ])
      onSaved(res.message)
    },
  })

  return (
    <div className="card">
      <h2>設定の変更が反映されていない日</h2>
      <p className="text-sm text-weak">
        勤務の型・シフト・会社カレンダー・勤怠の設定を変えても、記録のある過去の日は計算し直していません。
        反映すると、下の「後」の値になります（締めた月は変わりません）。
      </p>
      {isLoading && <Loading />}
      <ErrorBox error={error} />
      {data && (data.count === 0 ? (
        <EmptyState icon="✅" title="反映が必要な日はありません" hint="設定を変えたときに、ここに変わる日が並びます。" />
      ) : (
        <>
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr><th>社員</th><th>日付</th><th>変わること</th><th>前</th><th>後</th></tr>
              </thead>
              <tbody>
                {data.days.map((d) => (
                  <tr key={`${d.employee.id}-${d.date}`}>
                    <td className="nowrap">{d.employee.name}</td>
                    <td className="nowrap">{d.date_text}</td>
                    <td className="text-sm">{d.changes.map((c) => <div key={c}>{c}</div>)}</td>
                    <td className="text-sm">
                      <div>{d.before.day_type_label}・{d.before.schedule}</div>
                      <div>労働 {hoursText(d.before.work_minutes)}／時間外 {hoursText(d.before.overtime_minutes)}／遅刻 {d.before.late_minutes}分・早退 {d.before.early_minutes}分</div>
                    </td>
                    <td className="text-sm">
                      <div><strong>{d.after.day_type_label}・{d.after.schedule}</strong></div>
                      <div>労働 {hoursText(d.after.work_minutes)}／時間外 {hoursText(d.after.overtime_minutes)}／遅刻 {d.after.late_minutes}分・早退 {d.after.early_minutes}分</div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <ErrorBox error={apply.error} />
          <div className="btn-row" style={{ justifyContent: 'flex-end' }}>
            <button type="button" className="btn btn-save" onClick={() => setConfirming(true)}>
              {data.count} 日を反映する
            </button>
          </div>
          {confirming && (
            <ConfirmDialog
              title={`${data.count} 日を、いまの設定で計算し直しますか？`}
              message={
                <p>
                  {data.employees} 人・{data.count} 日の勤怠を、いまの勤務の型・シフト・会社カレンダーで計算し直します。
                  変えた日と、変わる前と後の値は操作履歴に残ります。締めた月は変わりません。
                </p>
              }
              confirmLabel="反映する" variant="save" busy={apply.isPending} error={apply.error}
              onCancel={() => setConfirming(false)} onConfirm={() => apply.mutate()}
            />
          )}
        </>
      ))}
    </div>
  )
}

/* ------------------------------------------------------------- 適用の確認 */

function CheckSection({ view }: { view: PatternsView }) {
  const [employeeID, setEmployeeID] = useState(view.employees[0] ? String(view.employees[0].id) : '')
  const [date, setDate] = useState(view.today)
  const { data, isLoading, error } = useQuery({
    queryKey: ['attendance-pattern-check', employeeID, date],
    queryFn: () => api.get<{ view: PatternResolveView }>(`/api/attendance/pattern${query({ employee_id: employeeID, date })}`),
    enabled: employeeID !== '' && date !== '',
  })
  const v = data?.view

  return (
    <div className="card">
      <h2>その日に使う勤務の型を確かめる</h2>
      <div className="form-grid">
        <SelectField label="社員" value={employeeID} onChange={setEmployeeID}
          options={view.employees.map((e) => ({ value: String(e.id), label: `${e.name}（${e.department || '部署なし'}）` }))} />
        <TextField label="日付" type="date" value={date} onChange={setDate} />
      </div>
      {isLoading && <Loading />}
      <ErrorBox error={error} />
      {v && (
        <>
          <p>
            <strong>{v.date_text}</strong>：{v.schedule}
            <br />
            出どころ：{v.source}
            {v.shift && <>　<Badge tone="blue">シフト（{v.shift.kind_label}）</Badge></>}
          </p>
          {v.version && <p className="text-sm text-weak">型の中身：{v.version.summary}</p>}
          <div className="table-wrap">
            <table className="data">
              <thead><tr><th>段</th><th>設定</th><th>期間</th><th>使ったもの</th></tr></thead>
              <tbody>
                {v.chain.map((c) => (
                  <tr key={c.level}>
                    <td className="nowrap">{c.label}</td>
                    <td>{c.found ? c.pattern_name : <span className="text-weak">設定なし</span>}</td>
                    <td className="nowrap text-sm">
                      {c.found
                        ? `${c.from <= '0001-01-01' ? 'はじめから' : formatDate(c.from)} 〜 ${c.to ? formatDate(c.to) : '（終わりなし）'}`
                        : ''}
                    </td>
                    <td>{c.applied && <Badge tone="green">この設定を使いました</Badge>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </div>
  )
}
