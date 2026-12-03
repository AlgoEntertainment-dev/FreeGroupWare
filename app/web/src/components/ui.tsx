/** 画面共通の小さな部品。 */
import { useEffect, useId, useState } from 'react'
import type { ReactNode } from 'react'
import { ApiError } from '../api/client'

/* --------------------------------------------------------------- エラー表示 */

/**
 * エラーを「原因」と「対処」に分けて表示する。
 * HTTP のコード番号だけを見せない（要件 12）。
 */
export function ErrorBox({ error }: { error: unknown }) {
  if (!error) return null

  let cause = '処理中に問題が発生しました。'
  let remedy = 'しばらく待ってからもう一度お試しください。'
  let fields: Record<string, string> = {}
  let requestId = ''

  if (error instanceof ApiError) {
    cause = error.cause_
    remedy = error.remedy
    fields = error.fields
    requestId = error.requestId
  } else if (error instanceof Error) {
    cause = error.message
  }

  const fieldEntries = Object.entries(fields)

  return (
    <div className="error-box" role="alert">
      <p className="cause">{cause}</p>
      {remedy && <p className="remedy">{remedy}</p>}
      {fieldEntries.length > 0 && (
        <ul>
          {fieldEntries.map(([name, message]) => (
            <li key={name}>{message}</li>
          ))}
        </ul>
      )}
      {/* 問い合わせ番号: 管理者が操作履歴・親機の記録で、この送信が親機に届いたかを確かめるときに使う */}
      {requestId && (
        <p className="error-ref" title="管理者に伝えると、この送信が親機に届いたかを確かめられます。">
          問い合わせ番号: {requestId}
        </p>
      )}
    </div>
  )
}

/** 項目ごとのエラーを取り出す。 */
export function fieldError(error: unknown, name: string): string | undefined {
  if (error instanceof ApiError) return error.fields[name]
  return undefined
}

/* ------------------------------------------------------------------- 入力 */

interface FieldProps {
  label: string
  required?: boolean
  hint?: string
  error?: string
  children: (id: string) => ReactNode
}

export function Field({ label, required, hint, error, children }: FieldProps) {
  const id = useId()
  return (
    <div className={`field${error ? ' has-error' : ''}`}>
      <label htmlFor={id}>
        {label}
        {required && <span className="required">必須</span>}
      </label>
      {children(id)}
      {hint && <div className="hint">{hint}</div>}
      {error && <div className="field-error">{error}</div>}
    </div>
  )
}

interface TextFieldProps {
  label: string
  value: string
  onChange: (value: string) => void
  required?: boolean
  hint?: string
  error?: string
  type?: 'text' | 'password' | 'email' | 'tel' | 'date' | 'number'
  placeholder?: string
  autoComplete?: string
  disabled?: boolean
}

export function TextField({
  label, value, onChange, required, hint, error,
  type = 'text', placeholder, autoComplete, disabled,
}: TextFieldProps) {
  return (
    <Field label={label} required={required} hint={hint} error={error}>
      {(id) => (
        <input
          id={id}
          type={type}
          value={value}
          placeholder={placeholder}
          autoComplete={autoComplete}
          disabled={disabled}
          aria-required={required || undefined}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
    </Field>
  )
}

interface SelectFieldProps {
  label: string
  value: string
  onChange: (value: string) => void
  options: { value: string; label: string }[]
  required?: boolean
  hint?: string
  error?: string
  disabled?: boolean
}

export function SelectField({
  label, value, onChange, options, required, hint, error, disabled,
}: SelectFieldProps) {
  return (
    <Field label={label} required={required} hint={hint} error={error}>
      {(id) => (
        <select id={id} value={value} disabled={disabled} aria-required={required || undefined} onChange={(e) => onChange(e.target.value)}>
          {options.map((o) => (
            <option key={o.value} value={o.value}>
              {o.label}
            </option>
          ))}
        </select>
      )}
    </Field>
  )
}

export function TextAreaField({
  label, value, onChange, hint, error, rows = 4,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  hint?: string
  error?: string
  rows?: number
}) {
  return (
    <Field label={label} hint={hint} error={error}>
      {(id) => (
        <textarea id={id} rows={rows} value={value} onChange={(e) => onChange(e.target.value)} />
      )}
    </Field>
  )
}

/* --------------------------------------------------------- 確認ダイアログ */

interface ConfirmProps {
  title: string
  /** 何が起きるかの説明。取り消せない操作はその旨を明記する。 */
  message: ReactNode
  confirmLabel: string
  /** danger を指定すると赤いボタンになる。削除・取消で使う。 */
  variant?: 'danger' | 'save' | 'approve' | 'submit'
  onConfirm: () => void
  onCancel: () => void
  busy?: boolean
  /** 操作が断られたときの誤り（ダイアログの中に原因と対処を出す） */
  error?: unknown
}

/**
 * 危険な操作の前に必ず表示する確認ダイアログ。
 * 「はい／いいえ」ではなく、操作名をボタンに書いて誤操作を防ぐ。
 */
export function ConfirmDialog({
  title, message, confirmLabel, variant = 'danger', onConfirm, onCancel, busy, error,
}: ConfirmProps) {
  useEffect(() => {
    // 確認の画面は、ほかのダイアログ（修正の入力など）の上に重なることがある。
    // Esc はこの確認だけを閉じ、下のダイアログの Esc には渡さない（入れた内容が消えないように）
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.stopImmediatePropagation()
      onCancel()
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [onCancel])

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" onClick={onCancel}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        <div>{message}</div>
        {/* 断られたときの原因と対処は、ダイアログの中に出す（後ろの画面に隠れないように） */}
        {error ? <ErrorBox error={error} /> : null}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onCancel} disabled={busy}>
            キャンセル
          </button>
          <button type="button" className={`btn btn-${variant}`} onClick={onConfirm} disabled={busy}>
            {busy ? '処理中…' : confirmLabel}
          </button>
        </div>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------------ 表示 */

export function Loading({ label = '読み込んでいます…' }: { label?: string }) {
  return <div className="loading">{label}</div>
}

export function EmptyState({ title, hint, icon, action }: {
  title: string
  hint?: string
  icon?: string
  /** 「最初の○○を登録する」ボタンなど、次にやることを置く。 */
  action?: ReactNode
}) {
  return (
    <div className="empty-state">
      {icon && <span className="empty-icon" aria-hidden="true">{icon}</span>}
      <div className="big">{title}</div>
      {hint && <div className="text-sm">{hint}</div>}
      {action}
    </div>
  )
}

export function Badge({ children, tone = 'gray' }: {
  children: ReactNode
  tone?: 'gray' | 'blue' | 'green' | 'orange' | 'red'
}) {
  return <span className={`badge badge-${tone}`}>{children}</span>
}

/** 承認状態に応じた色分け。 */
export function StatusBadge({ status, label }: { status: string; label: string }) {
  const tone =
    status === 'approved' ? 'green'
    : status === 'pending' ? 'blue'
    : status === 'returned' ? 'orange'
    : status === 'rejected' ? 'red'
    : 'gray'
  return <Badge tone={tone}>{label}</Badge>
}

export function Notice({ tone, title, children }: {
  tone: 'info' | 'warn' | 'danger' | 'ok'
  title?: string
  children: ReactNode
}) {
  return (
    <div className={`notice notice-${tone}`}>
      {title && <h3>{title}</h3>}
      {children}
    </div>
  )
}

/* ------------------------------------------------------- 一覧の表（狭い画面） */

/**
 * 一覧の表の囲い。広い画面では今までどおりの表、狭い画面（768px 未満）では
 * 1 件ずつのカードに変わる。
 *
 * 使い方
 *   <DataCards><table className="data cards">…</table></DataCards>
 *   - 見出しの代わりに、td へ data-label="件名" を書く（カードでは「件名：…」と前に付く）
 *   - 要約になる欄は className="cell-main"（大きく出す。項目名は付けない）
 *   - カードでは畳んでおく欄は className="cell-more"（「すべての項目を表示」で開く）
 *   - 操作のボタンの欄は className="actions"
 *
 * 「すべての項目を表示」は、cell-more のある一覧にだけ出す（more）。印刷には出さない。
 */
export function DataCards({ children, more = false, className = '' }: {
  children: ReactNode
  /** cell-more の欄があり、「すべての項目を表示」の切り替えを出すか */
  more?: boolean
  className?: string
}) {
  const [showMore, setShowMore] = useState(false)
  const wrap = ['table-wrap', className, showMore ? 'show-more' : ''].filter(Boolean).join(' ')
  return (
    <>
      {more && (
        <button
          type="button"
          className="btn btn-sm cards-toggle no-print"
          aria-pressed={showMore}
          onClick={() => setShowMore((v) => !v)}
        >
          {showMore ? '主な項目だけ表示' : 'すべての項目を表示'}
        </button>
      )}
      <div className={wrap}>{children}</div>
    </>
  )
}

/* ------------------------------------------------------------------ 書式 */

/** 日時を日本形式で表示する（サーバーは UTC で返す）。 */
export function formatDateTime(value: string): string {
  if (!value) return ''
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return new Intl.DateTimeFormat('ja-JP', {
    year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit',
    timeZone: 'Asia/Tokyo',
  }).format(d)
}

/** 日付だけを日本形式で表示する。 */
export function formatDate(value: string): string {
  if (!value) return ''
  const [y, m, d] = value.split('-')
  if (!y || !m || !d) return value
  return `${y}/${m}/${d}`
}

/** 金額を円で表示する。 */
export function formatYen(value: number): string {
  return new Intl.NumberFormat('ja-JP', {
    style: 'currency', currency: 'JPY', maximumFractionDigits: 0,
  }).format(value)
}

/** ファイルの大きさを読みやすく表示する。 */
export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} バイト`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`
  return `${(bytes / 1024 / 1024 / 1024).toFixed(2)} GB`
}
