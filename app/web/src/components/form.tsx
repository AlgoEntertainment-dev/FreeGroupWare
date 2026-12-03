/**
 * 入力と保存にまつわる共通部品。
 *
 * ねらい（ITに詳しくない方でも迷わないこと）
 *   - 「保存中」「保存しました」「失敗しました」がはっきり分かる
 *   - 二重送信させない
 *   - 失敗しても入力内容を消さない
 *   - 未保存のまま画面を離れるときは確認する
 *   - IDの手入力を求めず、検索して選べるようにする
 */
import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useBlocker } from 'react-router-dom'

/* --------------------------------------------------------- 保存ボタン */

interface SaveButtonProps {
  /** 実行する処理。完了するまでボタンは押せなくなる。 */
  onClick?: () => void
  type?: 'button' | 'submit'
  busy: boolean
  disabled?: boolean
  /** 用途に応じて色が変わる。 */
  variant?: 'save' | 'submit' | 'approve' | 'danger'
  children: ReactNode
  busyLabel?: string
}

/**
 * 押している間は無効になるボタン。
 * 二重送信（同じ申請が 2 件登録される等）を防ぐ。
 */
export function SaveButton({
  onClick, type = 'submit', busy, disabled, variant = 'save', children, busyLabel,
}: SaveButtonProps) {
  return (
    <button
      type={type}
      className={`btn btn-${variant}`}
      onClick={onClick}
      disabled={busy || disabled}
      aria-busy={busy}
    >
      {busy ? (
        <>
          <span className="spinner" aria-hidden="true" />
          {busyLabel ?? '保存しています…'}
        </>
      ) : (
        children
      )}
    </button>
  )
}

/* --------------------------------------------------------- 保存の結果表示 */

export interface SaveFeedback {
  /** 成功メッセージを表示する。数秒で消える。 */
  succeed: (message: string) => void
  /** 表示中のメッセージ。 */
  message: string
  clear: () => void
}

/** 保存完了メッセージの表示を扱う。 */
export function useSaveFeedback(): SaveFeedback {
  const [message, setMessage] = useState('')
  const timer = useRef<number | undefined>(undefined)

  const succeed = useCallback((m: string) => {
    setMessage(m)
    window.clearTimeout(timer.current)
    timer.current = window.setTimeout(() => setMessage(''), 6000)
  }, [])

  const clear = useCallback(() => {
    window.clearTimeout(timer.current)
    setMessage('')
  }, [])

  useEffect(() => () => window.clearTimeout(timer.current), [])

  return { succeed, message, clear }
}

/** 保存完了の帯。画面上部に出す。 */
export function SavedBanner({ message, onClose }: { message: string; onClose: () => void }) {
  if (!message) return null
  return (
    <div className="saved-banner" role="status" aria-live="polite">
      <span className="saved-icon" aria-hidden="true">✓</span>
      <span>{message}</span>
      <button type="button" className="saved-close" onClick={onClose} aria-label="閉じる">
        ×
      </button>
    </div>
  )
}

/* ------------------------------------------------- 未保存のまま離れる確認 */

/**
 * 入力途中で画面を離れようとしたら確認する。
 *
 * せっかく入力した内容が消えるのを防ぐ。
 */
export function useUnsavedGuard(dirty: boolean) {
  // 判定は描画のたびに更新する ref から読む。
  // 保存が終わった直後の移動（別の effect から navigate する）でも、
  // 最新の「未保存かどうか」で判断できるようにするため。
  const dirtyRef = useRef(dirty)
  dirtyRef.current = dirty
  const shouldBlock = useCallback(
    ({ currentLocation, nextLocation }: { currentLocation: { pathname: string }; nextLocation: { pathname: string } }) =>
      dirtyRef.current && currentLocation.pathname !== nextLocation.pathname,
    [],
  )
  const blocker = useBlocker(shouldBlock)

  // ブラウザの「閉じる」「再読み込み」にも対応する
  useEffect(() => {
    if (!dirty) return
    const handler = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', handler)
    return () => window.removeEventListener('beforeunload', handler)
  }, [dirty])

  return blocker
}

/** 未保存の確認ダイアログ。 */
export function UnsavedDialog({ blocker }: { blocker: ReturnType<typeof useUnsavedGuard> }) {
  if (blocker.state !== 'blocked') return null

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true">
      <div className="dialog">
        <h2>入力した内容が保存されていません</h2>
        <p>このまま移動すると、入力した内容は失われます。</p>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={() => blocker.reset?.()}>
            入力に戻る
          </button>
          <button type="button" className="btn btn-danger" onClick={() => blocker.proceed?.()}>
            保存せずに移動する
          </button>
        </div>
      </div>
    </div>
  )
}

/* --------------------------------------------------------- 検索して選ぶ */

export interface SearchOption {
  value: string
  label: string
  /** 一覧に併記する補足（部署名など）。 */
  hint?: string
  /** 選べない理由。指定すると選択肢が無効になる。 */
  disabledReason?: string
}

interface SearchSelectProps {
  label: string
  value: string
  onChange: (value: string) => void
  options: SearchOption[]
  required?: boolean
  hint?: string
  error?: string
  placeholder?: string
  /** 未選択を許す場合の表示。 */
  emptyLabel?: string
}

/**
 * 名前で絞り込んで選ぶ入力欄。
 *
 * 社員や顧客の「ID」を手入力させないための部品。
 * 候補が少ないときは普通の選択肢として、多いときは検索して選ぶ。
 */
export function SearchSelect({
  label, value, onChange, options, required, hint, error, placeholder, emptyLabel,
}: SearchSelectProps) {
  const id = useId()
  const listId = `${id}-list`
  const [keyword, setKeyword] = useState('')
  const [open, setOpen] = useState(false)
  const boxRef = useRef<HTMLDivElement>(null)

  const selected = options.find((o) => o.value === value)

  const filtered = useMemo(() => {
    const k = keyword.trim().toLowerCase()
    if (!k) return options.slice(0, 50)
    return options
      .filter((o) =>
        o.label.toLowerCase().includes(k) || (o.hint ?? '').toLowerCase().includes(k))
      .slice(0, 50)
  }, [keyword, options])

  // 外側をクリックしたら閉じる
  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (boxRef.current && !boxRef.current.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [open])

  const choose = (v: string) => {
    onChange(v)
    setOpen(false)
    setKeyword('')
  }

  return (
    <div className={`field${error ? ' has-error' : ''}`} ref={boxRef}>
      <label htmlFor={id}>
        {label}
        {required && <span className="required">必須</span>}
      </label>

      <div className="search-select">
        <button
          type="button"
          id={id}
          className="search-select-value"
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-controls={listId}
          onClick={() => setOpen((v) => !v)}
        >
          <span className={selected ? '' : 'text-weak'}>
            {selected ? selected.label : (emptyLabel ?? '選んでください')}
          </span>
          {selected?.hint && <span className="text-sm text-weak">（{selected.hint}）</span>}
          <span className="search-select-caret" aria-hidden="true">▼</span>
        </button>

        {open && (
          <div className="search-select-panel">
            <input
              type="text"
              autoFocus
              value={keyword}
              placeholder={placeholder ?? '名前で絞り込む'}
              onChange={(e) => setKeyword(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Escape') setOpen(false)
              }}
            />
            <ul className="search-select-list" id={listId} role="listbox">
              {emptyLabel && (
                <li>
                  <button type="button" className="search-select-item" onClick={() => choose('')}>
                    {emptyLabel}
                  </button>
                </li>
              )}
              {filtered.length === 0 ? (
                <li className="search-select-empty">該当する候補がありません</li>
              ) : (
                filtered.map((o) => (
                  <li key={o.value}>
                    <button
                      type="button"
                      role="option"
                      aria-selected={o.value === value}
                      className={`search-select-item${o.value === value ? ' selected' : ''}`}
                      disabled={Boolean(o.disabledReason)}
                      title={o.disabledReason}
                      onClick={() => choose(o.value)}
                    >
                      <span>{o.label}</span>
                      {o.hint && <span className="text-sm text-weak">{o.hint}</span>}
                      {o.disabledReason && (
                        <span className="text-sm" style={{ color: 'var(--danger)' }}>
                          {o.disabledReason}
                        </span>
                      )}
                    </button>
                  </li>
                ))
              )}
            </ul>
          </div>
        )}
      </div>

      {hint && <div className="hint">{hint}</div>}
      {error && <div className="field-error">{error}</div>}
    </div>
  )
}

/* --------------------------------------------------- 詳しい設定の開閉 */

/**
 * よく使う項目だけを最初に見せ、それ以外は畳んでおく。
 * 画面を情報で埋め尽くさないための部品。
 */
export function MoreDetails({
  label = 'くわしい設定を開く', children, defaultOpen = false,
}: {
  label?: string
  children: ReactNode
  defaultOpen?: boolean
}) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <div className="more-details">
      <button
        type="button"
        className="more-details-toggle"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        <span aria-hidden="true">{open ? '▼' : '▶'}</span>
        {open ? 'くわしい設定を閉じる' : label}
      </button>
      {open && <div className="more-details-body">{children}</div>}
    </div>
  )
}
