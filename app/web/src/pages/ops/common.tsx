/** ものづくりと管理（案件・在庫・経費・備品・車両・クレーム・期限）の画面で共通に使う部品。 */
import { useState, type ReactNode } from 'react'
import { GuardedLink } from '../../components/GuardedLink'
import { useQuery } from '@tanstack/react-query'
import { api } from '../../api/client'
import type { GanttTask, PickCustomer, PickPerson, Project, Task } from '../../api/ops'
import { daysBetweenISO } from '../../api/ops'
import type { ListResponse } from '../../api/types'
import { addDaysISO, todayISO } from '../../api/sales'
import { WEEKDAYS, jpDate } from '../../api/people'
import { SearchSelect } from '../../components/form'
import { Badge, TextField } from '../../components/ui'
import { periodPresets, withFormat } from './exportPeriod'

/** 担当者などの社員を選ぶ（氏名と部署だけを読む）。 */
export function PersonSelect({ label, value, onChange, hint, error, required, emptyLabel = '（指定しない）' }: {
  label: string
  value: number | null
  onChange: (id: number | null) => void
  hint?: string
  error?: string
  required?: boolean
  emptyLabel?: string
}) {
  const { data, isLoading } = useQuery({
    queryKey: ['pick-employees'],
    queryFn: () => api.get<{ items: PickPerson[] }>('/api/pick/employees'),
    staleTime: 60_000,
  })
  return (
    <SearchSelect
      label={label} value={value ? String(value) : ''} onChange={(v) => onChange(v ? Number(v) : null)}
      options={(data?.items ?? []).map((p) => ({ value: String(p.id), label: p.name, hint: p.department }))}
      emptyLabel={required ? undefined : emptyLabel} required={required} error={error}
      hint={isLoading ? '読み込んでいます…' : hint} placeholder="名前・部署で探す"
    />
  )
}

/** お客様を選ぶ（コードと名前だけを読む）。 */
export function CustomerPick({ value, onChange, error, hint, label = 'お客様' }: {
  value: number | null
  onChange: (id: number | null, name: string) => void
  error?: string
  hint?: string
  label?: string
}) {
  const { data, isLoading } = useQuery({
    queryKey: ['pick-customers'],
    queryFn: () => api.get<{ items: PickCustomer[] }>('/api/pick/customers'),
    staleTime: 60_000,
  })
  const items = data?.items ?? []
  return (
    <SearchSelect
      label={label} value={value ? String(value) : ''}
      onChange={(v) => {
        const c = items.find((x) => String(x.id) === v)
        onChange(c ? c.id : null, c?.name ?? '')
      }}
      options={items.map((c) => ({ value: String(c.id), label: c.name, hint: c.code }))}
      emptyLabel="（選ばない）" error={error} hint={isLoading ? '読み込んでいます…' : hint} placeholder="会社名・コードで探す"
    />
  )
}

/** 案件を選ぶ（準備中・進行中・保留の案件）。 */
export function ProjectPick({ value, onChange, label = '案件', hint, error, required, emptyLabel = '（案件にひも付けない）' }: {
  value: number | null
  onChange: (id: number | null) => void
  label?: string
  hint?: string
  error?: string
  required?: boolean
  emptyLabel?: string
}) {
  const { data, isLoading } = useQuery({
    queryKey: ['pick-projects'],
    queryFn: () => api.get<ListResponse<Project>>('/api/projects?open=1&per_page=500'),
    staleTime: 30_000,
  })
  return (
    <SearchSelect
      label={label} value={value ? String(value) : ''} onChange={(v) => onChange(v ? Number(v) : null)}
      options={(data?.items ?? []).map((p) => ({ value: String(p.id), label: `${p.project_no} ${p.name}`, hint: p.customer_name }))}
      emptyLabel={required ? undefined : emptyLabel} required={required} error={error}
      hint={isLoading ? '読み込んでいます…' : hint} placeholder="案件番号・案件名で探す"
    />
  )
}

/** 期限の日付と、過ぎた・近いの目印。 */
export function DueText({ date, level }: { date: string; level: string }) {
  if (!date) return <span className="text-weak">—</span>
  return (
    <span className="nowrap">
      {jpDate(date)}
      {level === 'overdue' && <> <Badge tone="red">期限切れ</Badge></>}
      {level === 'soon' && <> <Badge tone="orange">もうすぐ</Badge></>}
    </span>
  )
}

/** 進み具合の棒。 */
export function Progress({ value }: { value: number }) {
  const v = Math.max(0, Math.min(100, value))
  return (
    <span className="progress-wrap">
      <span className="progress" aria-hidden="true"><span style={{ width: `${v}%` }} /></span>
      <span className="text-sm">{v}%</span>
    </span>
  )
}

/** 画面の中の切り替え（タブ）。 */
export function Tabs<T extends string>({ value, onChange, items }: {
  value: T
  onChange: (v: T) => void
  items: { value: T; label: string; hidden?: boolean }[]
}) {
  return (
    <div className="tabs" role="tablist">
      {items.filter((i) => !i.hidden).map((i) => (
        <button
          key={i.value} type="button" role="tab" aria-selected={i.value === value}
          className={`tab${i.value === value ? ' active' : ''}`} onClick={() => onChange(i.value)}
        >
          {i.label}
        </button>
      ))}
    </div>
  )
}

/** ダイアログの枠（外側を押すと閉じる。処理中は閉じない）。 */
export function Dialog({ title, onClose, busy, wide, children, actions }: {
  title: string
  onClose: () => void
  busy?: boolean
  wide?: boolean
  children: ReactNode
  actions: ReactNode
}) {
  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-label={title} onClick={() => { if (!busy) onClose() }}>
      <div className={`dialog${wide ? ' wide' : ''}`} onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        {children}
        <div className="dialog-actions">{actions}</div>
      </div>
    </div>
  )
}

/**
 * 期間を選んで、記録（入出庫・運転・貸出など）を Excel / CSV で保存するダイアログ。
 * 「今月」「先月」「今年」から選ぶか、日付を入れる。保存は「⬇ 保存する」と同じく、リンクからダウンロードする。
 */
export function PeriodExportDialog({ title, path, description, onClose }: {
  title: string
  /** 出力の URL（期間のほかの条件を含めてよい） */
  path: string
  description?: ReactNode
  onClose: () => void
}) {
  const today = todayISO()
  const presets = periodPresets(today)
  const [from, setFrom] = useState(presets[0]?.from ?? today)
  const [to, setTo] = useState(today)
  const valid = from !== '' && to !== '' && from <= to
  const url = (format: 'xlsx' | 'csv') => withFormat(`${path}${path.includes('?') ? '&' : '?'}from=${from}&to=${to}`, format)
  return (
    <Dialog title={title} onClose={onClose} actions={<button type="button" className="btn" onClick={onClose}>閉じる</button>}>
      {description}
      <div className="btn-row" role="group" aria-label="期間の早見" style={{ marginBottom: 12 }}>
        {presets.map((p) => {
          const on = from === p.from && to === p.to
          return (
            <button
              key={p.key} type="button" className={`btn btn-sm${on ? ' btn-save' : ''}`} aria-pressed={on}
              onClick={() => { setFrom(p.from); setTo(p.to) }}
            >
              {p.label}
            </button>
          )
        })}
      </div>
      <div className="form-grid">
        <TextField label="いつから" type="date" required value={from} onChange={setFrom} />
        <TextField
          label="いつまで" type="date" required value={to} onChange={setTo}
          error={from && to && from > to ? '「いつまで」は「いつから」と同じ日か、後の日にしてください。' : undefined}
        />
      </div>
      {valid ? (
        <div className="btn-row">
          <a className="btn btn-save" href={url('xlsx')} onClick={onClose}><span aria-hidden="true">📊</span> Excelで保存（おすすめ）</a>
          <a className="btn" href={url('csv')} onClick={onClose}><span aria-hidden="true">📄</span> CSVで保存</a>
        </div>
      ) : (
        <p className="text-sm text-weak mb-0">期間を選ぶと保存できます。</p>
      )}
    </Dialog>
  )
}

function mdLabel(date: string): string {
  const [, m, d] = date.split('-').map(Number)
  return `${m}/${d}`
}

function isMonday(date: string): boolean {
  const [y, m, d] = date.split('-').map(Number)
  return new Date(y ?? 1970, (m ?? 1) - 1, d ?? 1).getDay() === 1
}

/**
 * 作業工程表（ガント）。予定を太い棒、実績を細い棒で、きょうを縦の線で表す。
 * 色だけに頼らないよう、行の見出しに状態と進み具合を文字でも出す。
 */
export function Gantt({ tasks, from, to, today, showProject, onOpen }: {
  tasks: (Task | GanttTask)[]
  from: string
  to: string
  today: string
  showProject?: boolean
  onOpen?: (t: Task) => void
}) {
  const total = Math.max(1, daysBetweenISO(from, to) + 1)
  const pct = (d: string) => (Math.max(0, Math.min(total, daysBetweenISO(from, d))) / total) * 100
  const endPct = (d: string) => (Math.max(0, Math.min(total, daysBetweenISO(from, d) + 1)) / total) * 100
  const ticks: string[] = []
  for (let i = 0; i < total; i++) {
    const d = addDaysISO(from, i)
    if (i === 0 || isMonday(d)) ticks.push(d)
  }
  const todayIn = today >= from && today <= to
  let lastProject = ''
  return (
    <div className="gantt" role="table" aria-label="作業工程表">
      <div className="gantt-row gantt-head" role="row">
        <div className="gantt-label" role="columnheader">工程</div>
        <div className="gantt-track" role="columnheader">
          {ticks.map((d) => (
            <span key={d} className="gantt-tick" style={{ left: `${pct(d)}%` }}>{mdLabel(d)}（{WEEKDAYS[new Date(`${d}T00:00:00`).getDay()]}）</span>
          ))}
        </div>
      </div>
      {tasks.map((t) => {
        const g = t as GanttTask
        const header = showProject && g.project_no && g.project_no !== lastProject
        if (showProject && g.project_no) lastProject = g.project_no
        const s = pct(t.planned_start_on)
        const w = Math.max(endPct(t.planned_end_on) - s, 0.6)
        const as = t.actual_start_on ? pct(t.actual_start_on) : null
        const aw = as !== null ? Math.max(endPct(t.actual_end_on || today) - as, 0.6) : 0
        return (
          <div key={t.id}>
            {header && (
              <div className="gantt-project">
                <GuardedLink to={`/projects/${g.project_id}`}>{g.project_no} {g.project_name}</GuardedLink>
                {g.project_due_on && <span className="text-sm text-weak">（納期 {jpDate(g.project_due_on)}）</span>}
              </div>
            )}
            <div className="gantt-row" role="row">
              <div className="gantt-label" role="cell">
                {onOpen ? (
                  <button type="button" className="linklike" onClick={() => onOpen(t)}>{t.name}</button>
                ) : t.name}
                <div className="text-sm text-weak">
                  {t.assignee_name || '担当なし'}・{t.status_label} {t.progress}%
                  {t.late && <> <Badge tone="red">遅れ</Badge></>}
                </div>
              </div>
              <div className="gantt-track" role="cell">
                {todayIn && <span className="gantt-today" style={{ left: `${pct(today)}%` }} aria-hidden="true" />}
                <span
                  className={`gantt-bar${t.late ? ' late' : ''}${t.status === 'done' ? ' done' : ''}`}
                  style={{ left: `${s}%`, width: `${w}%` }}
                  title={`予定 ${jpDate(t.planned_start_on)}〜${jpDate(t.planned_end_on)}・進み具合 ${t.progress}%`}
                >
                  <span className="gantt-progress" style={{ width: `${t.progress}%` }} />
                </span>
                {as !== null && (
                  <span className="gantt-actual" style={{ left: `${as}%`, width: `${aw}%` }}
                    title={`実績 ${jpDate(t.actual_start_on)}〜${t.actual_end_on ? jpDate(t.actual_end_on) : '作業中'}`} />
                )}
              </div>
            </div>
          </div>
        )
      })}
      <div className="gantt-legend text-sm text-weak">
        <span><span className="legend-box planned" />予定（濃い部分が進み具合）</span>
        <span><span className="legend-box actual" />実績</span>
        <span><span className="legend-box late" />予定を過ぎて終わっていない</span>
        {todayIn && <span><span className="legend-line" />きょう</span>}
      </div>
    </div>
  )
}
