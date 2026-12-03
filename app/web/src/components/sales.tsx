/**
 * 販売の画面で共通に使う部品。
 *
 *   - 取引の流れ（見積 → 受注 → 納品 → 請求 → 入金）と「次にやること」を示す
 *   - 明細の入力（金額と消費税はサーバーで計算した結果を表示する）
 *   - 一覧の条件を URL に残し、詳細から戻ったときに同じ条件で表示する
 *   - 担当部署（自社）を選ぶ・一覧を担当部署で絞り込む
 */
import { useEffect, useId, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { Link, useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { api, query } from '../api/client'
import type { ListResponse } from '../api/types'
import type {
  ApprovalSummary, CalcResult, Customer, DepartmentOptions, DocAction, DocLine, FlowStage, FrozenDocument, PrintLine,
  StaffOption, TaxRow,
} from '../api/sales'
import { TAX_RATES, normalizeNumberInput, statusTone, taxRateLabel } from '../api/sales'
import { Badge, ConfirmDialog, ErrorBox, Notice, SelectField, formatDateTime, formatYen } from './ui'
import { useSubmitKey } from '../api/submit'
import { SearchSelect } from './form'
import type { SearchOption } from './form'
import { applyListPatch } from './listSort'
import { DEMO_MODE, demoNotAvailable } from '../demo/demoMode'

/* ------------------------------------------------------- 状態と取引の流れ */

export function DocStatusBadge({ status, label }: { status: string; label: string }) {
  return <Badge tone={statusTone(status)}>{label}</Badge>
}

const FLOW_STATE_LABEL: Record<FlowStage['state'], string> = {
  done: '済み', current: 'いまここ', todo: 'これから', stopped: '中止', skipped: 'なし',
  hidden: '見る権限がないため表示しません',
}

const FLOW_MARK: Record<FlowStage['state'], string> = {
  done: '✓', current: '●', todo: '', stopped: '✕', skipped: '－', hidden: '…',
}

/** 取引の流れ。いまどこにいて、次に何があるかを左から順に示す（色だけでなく文字でも示す）。 */
export function FlowStepper({ stages }: { stages: FlowStage[] | null | undefined }) {
  if (!stages || stages.length === 0) return null
  return (
    <ol className="flow" aria-label="取引の流れ">
      {stages.map((s, i) => (
        <li
          key={s.key}
          className={`flow-step ${s.state}`}
          aria-current={s.state === 'current' ? 'step' : undefined}
        >
          <span className="flow-mark" aria-hidden="true">{FLOW_MARK[s.state] || i + 1}</span>
          <span className="flow-body">
            <span className="flow-label">
              {s.label}
              <span className="flow-state">（{FLOW_STATE_LABEL[s.state]}）</span>
            </span>
            {s.detail && (s.link
              ? <Link to={s.link} className="flow-detail">{s.detail}</Link>
              : <span className="flow-detail">{s.detail}</span>)}
          </span>
        </li>
      ))}
    </ol>
  )
}

function actionClass(a: DocAction): string {
  if (a.primary) {
    switch (a.variant) {
      case 'danger': return 'btn-danger'
      case 'submit': return 'btn-submit'
      case 'approve': return 'btn-approve'
      default: return 'btn-save'
    }
  }
  return a.variant === 'danger' ? 'btn-outline-danger' : ''
}

/**
 * 次にできる操作のボタン。
 *
 * どの操作を出すかはサーバーが決める（状態と権限に合わせて）。
 * 押せない操作は、押せない理由を下に書く。
 */
export function ActionBar({ actions, onAction, busy }: {
  actions: DocAction[] | null | undefined
  onAction: (a: DocAction) => void
  busy?: boolean
}) {
  const navigate = useNavigate()
  const list = actions ?? []
  if (list.length === 0) return null

  const ordered = [...list.filter((a) => a.primary), ...list.filter((a) => !a.primary)]
  const primaryHint = ordered.find((a) => a.primary && !a.disabled && a.hint)?.hint
  const blocked = ordered.filter((a) => a.disabled && a.hint)

  return (
    <div className="action-bar">
      <div className="btn-row">
        {ordered.map((a) => (
          <button
            key={a.key}
            type="button"
            className={`btn ${actionClass(a)}`.trim()}
            disabled={a.disabled || busy}
            title={a.hint || undefined}
            onClick={() => (a.link ? navigate(a.link) : onAction(a))}
          >
            {a.label}
          </button>
        ))}
      </div>
      {primaryHint && <p className="action-hint text-sm text-weak">{primaryHint}</p>}
      {blocked.map((a) => (
        <p key={a.key} className="action-blocked text-sm">
          「{a.label}」はいまは使えません：{a.hint}
        </p>
      ))}
    </div>
  )
}

/** 承認の状況のお知らせ。 */
export function ApprovalNotice({ approval, what }: { approval: ApprovalSummary | null | undefined; what: string }) {
  if (!approval) return null
  if (approval.status === 'pending') {
    return (
      <Notice tone="info" title={`${what}の承認を待っています`}>
        <p className="mb-0">
          いまは「{approval.step_name || '承認'}」の段階です
          （承認する人：{approval.assignees.join('、') || '未確定'}）。
          承認が終わると自動で次へ進みます。
        </p>
      </Notice>
    )
  }
  if (approval.status === 'returned' || approval.status === 'rejected') {
    return (
      <Notice tone="warn" title={`${what}の申請は「${approval.status_label}」になりました`}>
        {approval.last_comment
          ? <p className="mb-0">コメント：{approval.last_comment}</p>
          : <p className="mb-0">内容を見直して、もう一度申請してください。</p>}
      </Notice>
    )
  }
  return null
}

/* ------------------------------------------------------------ 帳票 */

/** PDF を新しいタブで開く（ブラウザの PDF 表示から印刷できる）。 */
export function openDocument(url: string) {
  if (DEMO_MODE) return demoNotAvailable('帳票（PDF）を開くこと')
  const w = window.open(url, '_blank')
  if (!w) window.location.href = url
}

/** Excel などをダウンロードする。 */
export function downloadFile(url: string) {
  if (DEMO_MODE) return demoNotAvailable('ファイルの取り出し')
  window.location.href = url
}

/* ------------------------------------------------------------ 明細 */

/** 明細の入力欄の 1 行。数量・単価は入力のまま文字列で持ち、サーバーで解釈する。 */
export interface LineInput {
  key: string
  id: number
  item_name: string
  spec: string
  quantity: string
  unit: string
  unit_price: string
  tax_rate: number
  note: string
}

let lineSeq = 0

export function emptyLine(): LineInput {
  lineSeq += 1
  return {
    key: `new-${lineSeq}`, id: 0, item_name: '', spec: '', quantity: '1', unit: '式',
    unit_price: '', tax_rate: 10, note: '',
  }
}

export function lineFromDoc(l: DocLine): LineInput {
  lineSeq += 1
  return {
    key: `doc-${l.id}-${lineSeq}`, id: l.id, item_name: l.item_name, spec: l.spec,
    quantity: l.quantity_text, unit: l.unit, unit_price: String(l.unit_price), tax_rate: l.tax_rate, note: l.note,
  }
}

function isBlankLine(l: LineInput): boolean {
  return l.id === 0 && !l.item_name.trim() && !l.unit_price.trim() && !l.spec.trim()
}

/** 送信用の明細（空の行は送らない）と、送った順の行の key を返す。 */
export function linesToRequest(lines: LineInput[]): { body: Record<string, unknown>[]; keys: string[] } {
  const body: Record<string, unknown>[] = []
  const keys: string[] = []
  for (const l of lines) {
    if (isBlankLine(l)) continue
    keys.push(l.key)
    body.push({
      id: l.id, item_name: l.item_name, spec: l.spec,
      quantity: normalizeNumberInput(l.quantity), unit: l.unit,
      unit_price: normalizeNumberInput(l.unit_price), tax_rate: l.tax_rate, note: l.note,
    })
  }
  return { body, keys }
}

/** サーバーの項目エラー（lines[2] など）を、画面の行へ対応づける。 */
export function lineErrors(fields: Record<string, string> | undefined, keys: string[]): Record<string, string> {
  const out: Record<string, string> = {}
  if (!fields) return out
  for (const [name, message] of Object.entries(fields)) {
    const m = /^lines\[(\d+)\]$/.exec(name)
    if (!m) continue
    const key = keys[Number(m[1])]
    if (key) out[key] = message.replace(/^\d+ 行目: /, '')
  }
  return out
}

/**
 * 入力途中の明細の金額と消費税を、サーバーで計算して返す（保存はしない）。
 * 画面で計算を二重に持たないため。
 */
export function useCalc(lines: LineInput[], discount: string): CalcResult | null {
  const [result, setResult] = useState<CalcResult | null>(null)
  const payload = useMemo(() => JSON.stringify({
    discount: normalizeNumberInput(discount),
    lines: lines.map((l) => ({
      id: 0, item_name: l.item_name, spec: '', quantity: normalizeNumberInput(l.quantity),
      unit: l.unit, unit_price: normalizeNumberInput(l.unit_price), tax_rate: l.tax_rate, note: '',
    })),
  }), [lines, discount])

  useEffect(() => {
    let cancelled = false
    const timer = window.setTimeout(() => {
      api.post<CalcResult>('/api/sales/calc', JSON.parse(payload) as unknown)
        .then((r) => { if (!cancelled) setResult(r) })
        .catch(() => { /* 表示の補助なので、失敗しても保存時にサーバーが計算する */ })
    }, 250)
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [payload])

  return result
}

export function LineEditor({ lines, onChange, calc, errors, lockedIds }: {
  lines: LineInput[]
  onChange: (lines: LineInput[]) => void
  calc: CalcResult | null
  errors: Record<string, string>
  /** 削除できない明細（納品に使われた受注明細など）の ID。 */
  lockedIds?: Set<number>
}) {
  const update = (key: string, patch: Partial<LineInput>) =>
    onChange(lines.map((l) => (l.key === key ? { ...l, ...patch } : l)))

  const remove = (key: string) => {
    const next = lines.filter((l) => l.key !== key)
    onChange(next.length > 0 ? next : [emptyLine()])
  }

  const move = (index: number, delta: number) => {
    const j = index + delta
    const a = lines[index]
    const b = lines[j]
    if (!a || !b) return
    const next = [...lines]
    next[index] = b
    next[j] = a
    onChange(next)
  }

  return (
    <div>
      <div className="table-wrap">
        <table className="data line-editor">
          <thead>
            <tr>
              <th className="col-no">No.</th>
              <th>品名・仕様</th>
              <th className="col-qty">数量</th>
              <th className="col-unit">単位</th>
              <th className="col-price">単価（税抜）</th>
              <th className="col-tax">税率</th>
              <th className="col-amount">金額</th>
              <th className="col-ops"><span className="sr-only">並べ替え・削除</span></th>
            </tr>
          </thead>
          <tbody>
            {lines.map((l, i) => {
              const c = calc?.lines[i]
              const err = errors[l.key]
              const locked = l.id !== 0 && Boolean(lockedIds?.has(l.id))
              const n = i + 1
              return (
                <tr key={l.key} className={err ? 'row-error' : undefined}>
                  <td className="col-no">{n}</td>
                  <td>
                    <input
                      type="text" aria-label={`${n} 行目の品名`} value={l.item_name}
                      placeholder="品名（例: 内装工事一式）"
                      onChange={(e) => update(l.key, { item_name: e.target.value })}
                    />
                    <input
                      type="text" className="spec" aria-label={`${n} 行目の仕様`} value={l.spec}
                      placeholder="仕様・型番など（任意）"
                      onChange={(e) => update(l.key, { spec: e.target.value })}
                    />
                    {err && <div className="line-error" role="alert">{err}</div>}
                  </td>
                  <td className="col-qty">
                    <input
                      type="text" inputMode="decimal" aria-label={`${n} 行目の数量`} value={l.quantity}
                      onChange={(e) => update(l.key, { quantity: e.target.value })}
                    />
                  </td>
                  <td className="col-unit">
                    <input
                      type="text" aria-label={`${n} 行目の単位`} value={l.unit}
                      onChange={(e) => update(l.key, { unit: e.target.value })}
                    />
                  </td>
                  <td className="col-price">
                    <input
                      type="text" inputMode="numeric" aria-label={`${n} 行目の単価`} value={l.unit_price}
                      placeholder="0"
                      onChange={(e) => update(l.key, { unit_price: e.target.value })}
                    />
                  </td>
                  <td className="col-tax">
                    <select
                      aria-label={`${n} 行目の税率`} value={String(l.tax_rate)}
                      onChange={(e) => update(l.key, { tax_rate: Number(e.target.value) })}
                    >
                      {TAX_RATES.map((t) => <option key={t.value} value={t.value}>{t.label}</option>)}
                    </select>
                  </td>
                  <td className="col-amount">{c?.valid ? formatYen(c.amount) : '—'}</td>
                  <td className="col-ops">
                    <button
                      type="button" className="btn btn-sm" onClick={() => move(i, -1)} disabled={i === 0}
                      aria-label={`${n} 行目を上へ`}
                    >
                      ↑
                    </button>
                    <button
                      type="button" className="btn btn-sm" onClick={() => move(i, 1)}
                      disabled={i === lines.length - 1} aria-label={`${n} 行目を下へ`}
                    >
                      ↓
                    </button>
                    <button
                      type="button" className="btn btn-sm btn-outline-danger" onClick={() => remove(l.key)}
                      disabled={locked}
                      title={locked ? '納品に使われた明細は削除できません' : undefined}
                      aria-label={`${n} 行目を削除`}
                    >
                      削除
                    </button>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
      <div className="btn-row" style={{ marginTop: 8 }}>
        <button type="button" className="btn" onClick={() => onChange([...lines, emptyLine()])}>
          ＋ 行を追加する
        </button>
        <span className="text-sm text-weak">
          金額は「数量 × 単価」で自動計算します。消費税は税率ごとにまとめて計算します。値引きは単価をマイナスにした行でも入力できます。
        </span>
      </div>
    </div>
  )
}

/** 合計欄（税率ごとの内訳つき）。 */
export function TotalsBox({ subtotal, discount, taxRows, taxTotal, total, caption }: {
  subtotal: number
  discount: number
  taxRows: TaxRow[] | null | undefined
  taxTotal: number
  total: number
  caption?: string
}) {
  return (
    <div className="totals-box">
      <table>
        <tbody>
          <tr><th>小計（税抜）</th><td>{formatYen(subtotal)}</td></tr>
          {discount > 0 && <tr><th>値引き</th><td>−{formatYen(discount)}</td></tr>}
          {(taxRows ?? []).map((t) => (
            <tr key={t.tax_rate} className="sub">
              <th>{taxRateLabel(t.tax_rate)} の対象 {formatYen(t.taxable_amount)}</th>
              <td>{t.tax_rate > 0 ? `消費税 ${formatYen(t.tax_amount)}` : '消費税なし'}</td>
            </tr>
          ))}
          <tr><th>消費税</th><td>{formatYen(taxTotal)}</td></tr>
          <tr className="grand"><th>合計（税込）</th><td>{formatYen(total)}</td></tr>
        </tbody>
      </table>
      {caption && <p className="totals-caption text-sm text-weak">{caption}</p>}
    </div>
  )
}

/** 明細の表示（読み取り専用）。 */
export function LinesTable({ lines, extra }: {
  lines: DocLine[] | null | undefined
  extra?: { header: string; cell: (l: DocLine) => ReactNode }[]
}) {
  const list = lines ?? []
  return (
    <div className="table-wrap">
      <table className="data">
        <thead>
          <tr>
            <th className="col-no">No.</th>
            <th>品名・仕様</th>
            <th className="num">数量</th>
            <th>単位</th>
            <th className="num">単価</th>
            <th>税率</th>
            <th className="num">金額</th>
            {extra?.map((x) => <th key={x.header}>{x.header}</th>)}
          </tr>
        </thead>
        <tbody>
          {list.map((l, i) => (
            <tr key={l.id || i}>
              <td className="col-no">{i + 1}</td>
              <td>
                <div>{l.item_name}</div>
                {(l.spec || l.note) && (
                  <div className="text-sm text-weak">{[l.spec, l.note].filter(Boolean).join('　')}</div>
                )}
              </td>
              <td className="num">{l.quantity_text}</td>
              <td>{l.unit}</td>
              <td className="num">{formatYen(l.unit_price)}</td>
              <td>{taxRateLabel(l.tax_rate)}</td>
              <td className="num">{formatYen(l.amount)}</td>
              {extra?.map((x) => <td key={x.header}>{x.cell(l)}</td>)}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

/* ------------------------------------------------------------ 選択 */

/** お客様を名前・コード・電話番号で探して選ぶ。 */
export function CustomerSelect({ value, onChange, error, required, hint }: {
  value: number
  onChange: (id: number) => void
  error?: string
  required?: boolean
  hint?: string
}) {
  const { data, isLoading } = useQuery({
    queryKey: ['customer-options'],
    queryFn: () => api.get<ListResponse<Customer>>('/api/customers?per_page=500&all=1'),
    staleTime: 30_000,
  })
  const options: SearchOption[] = (data?.items ?? []).map((c) => ({
    value: String(c.id),
    label: c.name,
    hint: [c.code, c.phone, c.is_active ? '' : '取引停止'].filter(Boolean).join('　'),
    disabledReason: !c.is_active && c.id !== value ? '取引をやめたお客様です' : undefined,
  }))
  return (
    <SearchSelect
      label="お客様" value={value ? String(value) : ''}
      onChange={(v) => onChange(v ? Number(v) : 0)}
      options={options} required={required} error={error}
      hint={isLoading ? '読み込んでいます…' : hint}
      placeholder="会社名・コード・電話番号で探す"
    />
  )
}

/** 自社の担当者（社員）を選ぶ。 */
export function StaffSelect({ value, onChange, label = '自社の担当者', hint }: {
  value: number | null
  onChange: (id: number | null) => void
  label?: string
  hint?: string
}) {
  const { data } = useQuery({
    queryKey: ['staff-options'],
    queryFn: () => api.get<{ items: StaffOption[] }>('/api/sales/staff-options'),
    staleTime: 60_000,
  })
  const options: SearchOption[] = (data?.items ?? []).map((s) => ({
    value: String(s.id), label: s.name, hint: s.department,
  }))
  return (
    <SearchSelect
      label={label} value={value ? String(value) : ''}
      onChange={(v) => onChange(v ? Number(v) : null)}
      options={options} emptyLabel="（指定しない）" hint={hint}
    />
  )
}

/* ------------------------------------------------------------ 担当部署（自社） */

/**
 * 担当部署の値。部署の番号、null は全社共通（どの部署の人も見られる）、
 * undefined はまだ選んでいない（送らずにサーバーに決めてもらう）。
 */
export type DepartmentValue = number | null | undefined

const SHARED_LABEL = '全社共通（どの部署の人も見られます）'

/** 担当部署の名前（空のときは全社共通）。 */
export function deptText(name: string | null | undefined): string {
  return name || '全社共通'
}

/** 選択肢の値（'shared' は全社共通、'auto'・'' は選んでいない、ほかは部署の番号）を担当部署の値にする。 */
export function parseDepartmentChoice(v: string): DepartmentValue {
  if (v === 'shared') return null
  const n = Number(v)
  return Number.isInteger(n) && n > 0 ? n : undefined
}

/** 担当部署の値を選択肢の値にする。 */
export function departmentChoiceValue(value: DepartmentValue, hasAuto: boolean): string {
  if (value === undefined) return hasAuto ? 'auto' : ''
  return value === null ? 'shared' : String(value)
}

/**
 * 担当部署の選択肢。「自動」→ 全社共通 → 部署 の順に並べる。
 * 直す伝票のいまの担当部署が、選べる部署に無いとき（権限の範囲の外など）も、いまの値として残す。
 */
export function departmentChoices(
  opts: DepartmentOptions | undefined,
  value: DepartmentValue,
  { autoLabel, currentName, placeholder = '選んでください' }: { autoLabel?: string; currentName?: string; placeholder?: string } = {},
): { value: string; label: string }[] {
  const items = opts?.items ?? []
  const list: { value: string; label: string }[] = []
  if (autoLabel) list.push({ value: 'auto', label: autoLabel })
  else if (value === undefined) list.push({ value: '', label: placeholder })
  if (opts?.allow_shared || value === null) list.push({ value: 'shared', label: SHARED_LABEL })
  for (const d of items) list.push({ value: String(d.id), label: d.name })
  if (typeof value === 'number' && !items.some((d) => d.id === value)) {
    list.push({
      value: String(value),
      label: opts && currentName ? `${currentName}（いまの担当部署）` : currentName || 'いまの担当部署',
    })
  }
  return list
}

/** 一覧の絞り込みの選択肢（'' はすべて、'shared' は全社共通だけ、ほかは部署の番号）。 */
export function departmentFilterChoices(opts: DepartmentOptions | undefined, value: string): { value: string; label: string }[] {
  const list = [
    { value: '', label: '担当部署：すべて' },
    { value: 'shared', label: '担当部署：全社共通だけ' },
    ...(opts?.items ?? []).map((d) => ({ value: String(d.id), label: `担当部署：${d.name}` })),
  ]
  // 選べる部署に無い部署で絞り込み中（古い URL など）でも、いまの条件が分かるようにする
  if (value && !list.some((o) => o.value === value)) list.push({ value, label: '担当部署：指定した部署' })
  return list
}

/**
 * 送る内容に担当部署を加える。
 *
 * 選んでいないとき（自動）は送らない（新しく作るときはサーバーが決める）。
 * 直すときは、直す前と同じなら送らない（いまのままになる。権限の範囲の外の部署でも、変えなければ直せるように）。
 */
export function withDepartment<T extends object>(
  body: T, value: DepartmentValue, current?: DepartmentValue,
): T | (T & { department_id: number | null }) {
  if (value === undefined || value === current) return body
  return { ...body, department_id: value }
}

/** 文をつなぐ（「。」で終わっていない文のあとには「。」を補う）。 */
function joinSentences(parts: string[]): string {
  return parts.filter(Boolean).reduce((acc, p) => (acc && !acc.endsWith('。') ? `${acc}。${p}` : acc + p), '')
}

/** 担当部署の選択肢を読む（権限ごと）。 */
function useDepartmentOptions(perm: string) {
  return useQuery({
    queryKey: ['sales-dept-options', perm],
    queryFn: () => api.get<DepartmentOptions>(`/api/sales/department-options${query({ perm })}`),
    staleTime: 60_000,
  })
}

/**
 * 担当部署（自社）を選ぶ。
 *
 * 選んだ部署の人と、全社を見られる人だけが、その伝票を見られる（全社共通はだれでも見られる）。
 * 選べる部署は、perm の権限の範囲でサーバーが返す。
 * autoLabel を指定しないときは、まだ選んでいなければ、はじめにその人の部署を選んでおく。
 */
export function DepartmentSelect({ perm, value, onChange, error, autoLabel, hint, currentName }: {
  /** 選べる範囲を決める権限（sales.quote:create など）。 */
  perm: string
  value: DepartmentValue
  onChange: (value: DepartmentValue) => void
  error?: string
  /** 指定すると、先頭に「送らずにサーバーに決めてもらう」選択肢を出す。 */
  autoLabel?: string
  hint?: string
  /** 直す伝票のいまの担当部署の名前（選べる部署に無いときの表示に使う）。 */
  currentName?: string
}) {
  const { data, isError } = useDepartmentOptions(perm)

  // 新しく作るときは、はじめにその人の部署を選んでおく（1 回だけ）
  const defaulted = useRef(false)
  useEffect(() => {
    if (defaulted.current || autoLabel || value !== undefined || !data) return
    defaulted.current = true
    onChange(data.default_id ?? null)
  }, [autoLabel, value, data, onChange])

  const placeholder = isError ? '（自動で決めます）' : data ? '選んでください' : '読み込んでいます…'
  return (
    <SelectField
      label="担当部署（自社）"
      value={departmentChoiceValue(value, Boolean(autoLabel))}
      onChange={(v) => onChange(parseDepartmentChoice(v))}
      options={departmentChoices(data, value, { autoLabel, currentName, placeholder })}
      disabled={!data}
      hint={joinSentences([
        'この部署の人と、全社を見られる人だけが見られます。',
        data ? `あなたが選べる範囲：${data.scope_label}` : isError ? '選択肢を読み込めませんでした。このままでも保存できます。' : '',
        hint ?? '',
      ])}
      error={error}
    />
  )
}

/**
 * 一覧を担当部署で絞り込む（値は ''＝すべて、'shared'＝全社共通だけ、部署の番号）。
 *
 * 絞り込める部署が無い人（権限が無い・部署が 1 つも無い）には出さない。
 * ただし、URL の条件で絞り込み中のときは、解除できるように出す。
 */
export function DepartmentFilter({ perm, value, onChange }: {
  /** 一覧を見る権限（sales.quote:read など）。 */
  perm: string
  value: string
  onChange: (value: string) => void
}) {
  const { data } = useDepartmentOptions(perm)
  if ((data?.items.length ?? 0) === 0 && !value) return null
  return (
    <select aria-label="担当部署で絞り込む" value={value} onChange={(e) => onChange(e.target.value)}>
      {departmentFilterChoices(data, value).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
    </select>
  )
}

/* ------------------------------------------------------------ ダイアログ */

/** 理由の入力を求める確認ダイアログ（取消・失注など）。 */
export function ReasonDialog({
  title, message, label = '理由', placeholder, confirmLabel, variant = 'danger',
  busy, error, required = true, onConfirm, onCancel, children,
}: {
  title: string
  message: ReactNode
  label?: string
  placeholder?: string
  confirmLabel: string
  variant?: 'danger' | 'save' | 'submit' | 'approve'
  busy?: boolean
  error?: unknown
  required?: boolean
  onConfirm: (reason: string) => void
  onCancel: () => void
  children?: ReactNode
}) {
  const id = useId()
  const [reason, setReason] = useState('')

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !busy) onCancel()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onCancel, busy])

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={() => { if (!busy) onCancel() }}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        <div>{message}</div>
        {children}
        <div className="field">
          <label htmlFor={id}>
            {label}
            {required && <span className="required">必須</span>}
          </label>
          <textarea
            id={id} rows={3} value={reason} placeholder={placeholder} autoFocus
            onChange={(e) => setReason(e.target.value)}
          />
        </div>
        <ErrorBox error={error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onCancel} disabled={busy}>キャンセル</button>
          <button
            type="button" className={`btn btn-${variant}`}
            disabled={busy || (required && !reason.trim())}
            onClick={() => onConfirm(reason.trim())}
          >
            {busy ? '処理しています…' : confirmLabel}
          </button>
        </div>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------ 一覧 */

/** ページ送り。 */
export function Pager({ page, perPage, total, onPage }: {
  page: number
  perPage: number
  total: number
  onPage: (page: number) => void
}) {
  if (total === 0) return null
  const pages = Math.max(1, Math.ceil(total / perPage))
  if (pages === 1) {
    return <div className="pagination"><span className="info">全 {total} 件</span></div>
  }
  const from = (page - 1) * perPage + 1
  const to = Math.min(total, page * perPage)
  return (
    <div className="pagination">
      <button type="button" className="btn btn-sm" disabled={page <= 1} onClick={() => onPage(page - 1)}>
        ← 前へ
      </button>
      <span className="info">全 {total} 件中 {from}〜{to} 件（{page} / {pages} ページ）</span>
      <button type="button" className="btn btn-sm" disabled={page >= pages} onClick={() => onPage(page + 1)}>
        次へ →
      </button>
    </div>
  )
}

/**
 * 一覧の条件（検索語・絞り込み・並べ替え・ページ）を URL に持つ。
 * 詳細を開いて「戻る」を押したときに、同じ条件・同じ並び順・同じページで表示するため。
 * 条件や並べ替えを変えたら 1 ページ目に戻す（applyListPatch）。
 */
export function useListParams() {
  const [params, setParams] = useSearchParams()
  const get = (key: string, def = '') => params.get(key) ?? def
  const page = Math.max(1, Number(params.get('page') ?? '1') || 1)
  const set = (patch: Record<string, string | number | boolean | undefined>) => {
    setParams(applyListPatch(params, patch), { replace: true })
  }
  return { get, page, set }
}

/** 検索欄（Enter または「探す」で検索）。 */
export function SearchBox({ value, onSearch, placeholder }: {
  value: string
  onSearch: (value: string) => void
  placeholder: string
}) {
  const [text, setText] = useState(value)
  useEffect(() => setText(value), [value])
  return (
    <form
      className="search-row" role="search"
      onSubmit={(e) => {
        e.preventDefault()
        onSearch(text.trim())
      }}
    >
      <input
        type="text" value={text} placeholder={placeholder} aria-label={placeholder}
        onChange={(e) => setText(e.target.value)}
      />
      <button type="submit" className="btn">探す</button>
      {value && (
        <button type="button" className="btn" onClick={() => { setText(''); onSearch('') }}>
          条件を消す
        </button>
      )}
    </form>
  )
}

/* ------------------------------------------------------------ 画面の移動 */

/**
 * 保存が終わってから画面を移動する。
 *
 * 未保存の確認（useUnsavedGuard）が「保存した直後の移動」を止めないよう、
 * 移動先を覚えて、再描画のあとに移動する。
 */
export function useNavigateAfterSave() {
  const navigate = useNavigate()
  const [target, setTarget] = useState<{ to: string; state?: unknown } | null>(null)
  useEffect(() => {
    if (target) navigate(target.to, { state: target.state })
  }, [target, navigate])
  return {
    leaving: target !== null,
    go: (to: string, state?: unknown) => setTarget({ to, state }),
  }
}

/** 前の画面から渡された「保存しました」を表示する（再読み込みで二度出さない）。 */
export function useFlash(feedback: { succeed: (message: string) => void }) {
  const location = useLocation()
  const navigate = useNavigate()
  const message = (location.state as { saved?: string } | null)?.saved
  useEffect(() => {
    if (!message) return
    feedback.succeed(message)
    navigate(location.pathname + location.search, { replace: true, state: null })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [message])
}

/* ------------------------------------------------- 発行した帳票の内容（固定） */

/**
 * 発行した時点で固定した帳票の内容（画面・PDF・Excel・再ダウンロードで同じ中身）。
 *
 * この仕組みの前に発行した帳票（state が legacy）は、いまの登録内容で組み立てて表示していることを示し、
 * 管理者には「いまの情報で固定する（発行時点ではない）」を出す。
 */
export function IssuedDocument({ frozen, onFreeze, freezeBusy }: {
  frozen: FrozenDocument | null | undefined
  onFreeze?: () => void
  freezeBusy?: boolean
}) {
  if (!frozen) return null
  const p = frozen.print
  const addr = [p.recipient.postal_code ? `〒${p.recipient.postal_code}` : '', p.recipient.address].filter(Boolean).join(' ')
  const issuerAddr = [p.issuer.postal_code ? `〒${p.issuer.postal_code}` : '', p.issuer.address].filter(Boolean).join(' ')
  const canFreeze = frozen.state === 'legacy' && frozen.can_freeze && Boolean(onFreeze)
  return (
    <div className="card">
      <h2>お客様へ出した帳票の内容（{frozen.label}）</h2>
      {frozen.state === 'issue' ? (
        <p className="text-sm text-weak">
          {formatDateTime(frozen.fixed_at)} の内容で固定しています。
          このあとお客様・会社の情報を変えても、この画面・PDF・Excel・再ダウンロードの内容は変わりません。
        </p>
      ) : (
        <Notice tone={frozen.state === 'legacy' ? 'warn' : 'info'} title={frozen.label}>
          <p className={canFreeze ? '' : 'mb-0'}>{frozen.notice}</p>
          {canFreeze && (
            <button type="button" className="btn" disabled={freezeBusy} onClick={onFreeze}>
              いまの情報で固定する（発行時点ではありません）
            </button>
          )}
        </Notice>
      )}
      {p.stamp && (
        <p>
          <Badge tone="red">{p.stamp}</Badge>
          {p.stamp_note && <span className="text-sm text-weak">　{p.stamp_note}</span>}
        </p>
      )}
      <div className="two-col">
        <table className="kv">
          <tbody>
            <tr>
              <th>宛先</th>
              <td>
                <div>{[p.recipient.name, p.recipient.honorific].filter(Boolean).join('　')}</div>
                {addr && <div className="text-sm">{addr}</div>}
                {p.recipient.contact && <div className="text-sm">{p.recipient.contact}</div>}
              </td>
            </tr>
            {(p.fields ?? []).map((f) => <tr key={f.label}><th>{f.label}</th><td>{f.value}</td></tr>)}
            {p.subject && <tr><th>件名</th><td>{p.subject}</td></tr>}
          </tbody>
        </table>
        <table className="kv">
          <tbody>
            <tr>
              <th>発行者</th>
              <td>
                <div>{p.issuer.name}</div>
                {issuerAddr && <div className="text-sm">{issuerAddr}</div>}
                {p.issuer.phone && <div className="text-sm">TEL {p.issuer.phone}</div>}
              </td>
            </tr>
            <tr>
              <th>登録番号</th>
              <td>{p.issuer.reg_no || <span className="text-weak">（適格請求書発行事業者の登録番号は未設定）</span>}</td>
            </tr>
            {p.issuer.staff && <tr><th>自社の担当者</th><td>{p.issuer.staff}</td></tr>}
            <tr>
              <th>金額の区分</th>
              <td>{frozen.price_basis_label}　消費税の端数処理：{frozen.rounding_label}（税率ごとに 1 回）</td>
            </tr>
            {(p.extra ?? []).map((x) => (
              <tr key={x.label}><th>{x.label}</th><td style={{ whiteSpace: 'pre-wrap' }}>{x.value}</td></tr>
            ))}
          </tbody>
        </table>
      </div>
      <PrintLinesTable lines={p.lines ?? []} showDate={p.show_date} />
      <div className="doc-summary">
        <p className="text-sm text-weak" style={{ flex: 1 }}>{p.lead}</p>
        <div className="totals-box">
          <table>
            <tbody>
              {(p.totals ?? []).map((t, i) => (
                <tr key={`${t.label}-${i}`} className={t.strong ? 'grand' : ''}>
                  <th>{t.label}</th>
                  <td>{formatYen(t.value)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
      {p.notes && (
        <p className="text-sm" style={{ whiteSpace: 'pre-wrap' }}>備考：{p.notes}</p>
      )}
      {p.footer && <p className="text-sm text-weak" style={{ whiteSpace: 'pre-wrap' }}>{p.footer}</p>}
    </div>
  )
}

/** 固定した帳票の明細（PDF・Excel と同じ並び・同じ値）。 */
function PrintLinesTable({ lines, showDate }: { lines: PrintLine[]; showDate: boolean }) {
  return (
    <div className="table-wrap">
      <table className="data">
        <thead>
          <tr>
            <th className="col-no">No.</th>
            {showDate && <th>日付</th>}
            <th>品名・仕様</th>
            <th className="num">数量</th>
            <th>単位</th>
            <th className="num">単価</th>
            <th>税率</th>
            <th className="num">金額</th>
          </tr>
        </thead>
        <tbody>
          {(lines ?? []).map((l, i) => (
            <tr key={`${l.item}-${i}`}>
              <td className="col-no">{i + 1}</td>
              {showDate && <td className="nowrap">{l.date}</td>}
              <td>
                <div>{l.item}</div>
                {(l.spec || l.note) && <div className="text-sm text-weak">{[l.spec, l.note].filter(Boolean).join('　')}</div>}
              </td>
              <td className="num">{l.quantity}</td>
              <td>{l.unit}</td>
              <td className="num">{formatYen(l.unit_price)}</td>
              <td>{taxRateLabel(l.tax_rate)}</td>
              <td className="num">{formatYen(l.amount)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

/**
 * この仕組みの前に発行した帳票を、いまのお客様・会社の情報で固定する確認。
 *
 * 固定するのは「いまの登録内容」で、発行した時点の内容ではないことをはっきり示す（操作履歴にも残る）。
 */
export function FreezeLegacyDialog({ kind, id, docLabel, open, onCancel, onDone }: {
  kind: 'quotes' | 'deliveries' | 'invoices'
  id: number
  docLabel: string
  open: boolean
  onCancel: () => void
  onDone: (message: string) => void
}) {
  const submit = useSubmitKey()
  const freeze = useMutation({
    mutationFn: () => submit.run((request_key) => api.post(`/api/${kind}/${id}/freeze`, {
      request_key, confirm_not_issue_time: true,
    })),
    onSuccess: () => onDone('いまのお客様・会社の情報で固定しました（発行した時点の情報ではありません）。'),
  })
  if (!open) return null
  return (
    <ConfirmDialog
      title="いまの情報で固定しますか？"
      message={(
        <>
          <p>
            {docLabel}は、発行した時点の内容を保存する仕組みの前に発行したものです。
            いま固定すると、これより後にお客様・会社の情報を変えても、この帳票（画面・PDF・Excel）は変わらなくなります。
          </p>
          <p>
            <strong>固定するのは「いまの登録内容」で、発行した時点の内容ではありません。</strong>
            発行したときと違う場合があります。固定したことは操作履歴に残り、画面と PDF にも
            「移行時点の情報で固定（発行時点ではない）」と出ます。
          </p>
          <p className="mb-0">この操作は取り消せません。</p>
        </>
      )}
      confirmLabel="いまの情報で固定する"
      busy={freeze.isPending}
      error={freeze.error}
      onCancel={onCancel}
      onConfirm={() => freeze.mutate()}
    />
  )
}
