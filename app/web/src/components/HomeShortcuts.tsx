/**
 * ホームの「よく使う画面」（ショートカット）。
 *
 *   - 利用者ごとに、よく使う画面をホームに置ける（12 個まで。置いた順に並ぶ）
 *   - 「ショートカットを選ぶ」で、いま開ける画面から選ぶ。並び順は ↑↓ で変える（キーボードでも操作できる）
 *   - 機能を止めた・権限が外れたなどで開けなくなった画面は、ホームには出さない（消さない。戻れば、また出る）
 */
import { useEffect, useId, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import type { ShortcutsView } from '../api/shortcuts'
import { ErrorBox } from './ui'
import { SaveButton, SavedBanner, useSaveFeedback } from './form'
import { useConfirmPopup } from './ConfirmPopup'
import { groupScreens, moveKey, selectionRows, toggleKey } from './shortcutList'

const QUERY_KEY = ['home-shortcuts']

export function HomeShortcuts() {
  const saved = useSaveFeedback()
  const [editing, setEditing] = useState(false)
  const { data, error } = useQuery({
    queryKey: QUERY_KEY,
    queryFn: () => api.get<ShortcutsView>('/api/me/shortcuts'),
  })

  if (!data && !error) return null
  const visible = (data?.items ?? []).filter((s) => s.available)
  // いまは開けない画面は、サーバーが名前を送らない（数だけ）
  const hidden = data?.hidden ?? 0

  return (
    <div className="card home-shortcuts">
      <div className="card-head">
        <h2>よく使う画面</h2>
        {data && (
          <button type="button" className="btn btn-sm" onClick={() => setEditing(true)}>
            ショートカットを選ぶ
          </button>
        )}
      </div>
      <SavedBanner message={saved.message} onClose={saved.clear} />
      <ErrorBox error={error} />
      {data && visible.length === 0 && (
        <p className="text-weak mb-0">
          よく使う画面を、ここに {data.max} 個まで置けます。「ショートカットを選ぶ」から選んでください。
        </p>
      )}
      {visible.length > 0 && (
        <div className="action-grid shortcut-grid">
          {visible.map((s) => (
            <Link key={s.key} to={s.path} className="action-tile shortcut-tile">
              <span className="tile-icon" aria-hidden="true">{s.icon}</span>
              <span className="tile-title">{s.label}</span>
              <span className="tile-desc">{s.group}</span>
            </Link>
          ))}
        </div>
      )}
      {hidden > 0 && (
        <p className="text-sm text-weak mb-0" style={{ marginTop: 8 }}>
          いまは開けない画面が {hidden} 個あるため、表示していません（使えるようになると、また表示します）。
        </p>
      )}
      {editing && data && (
        <ShortcutDialog
          view={data}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false)
            saved.succeed('ホームに置く画面を保存しました。')
          }}
        />
      )}
    </div>
  )
}

function ShortcutDialog({ view, onClose, onSaved }: {
  view: ShortcutsView
  onClose: () => void
  onSaved: () => void
}) {
  const queryClient = useQueryClient()
  const titleId = useId()
  const boxRef = useRef<HTMLDivElement>(null)
  const [keys, setKeys] = useState<string[]>(() => view.items.map((i) => i.key))
  const [full, setFull] = useState(false)
  const confirm = useConfirmPopup()
  // 保存の確認を出している間は、Esc でこのダイアログを閉じない（Esc は確認のキャンセルに使う）
  const asking = useRef(false)

  const save = useMutation({
    mutationFn: () => api.put<ShortcutsView>('/api/me/shortcuts', { keys }),
    onSuccess: (next) => {
      queryClient.setQueryData(QUERY_KEY, next)
      onSaved()
    },
  })
  const busy = save.isPending

  // 開いたらダイアログへ移る（キーボード・読み上げで操作できるように）。Esc で閉じる
  useEffect(() => {
    boxRef.current?.focus()
  }, [])
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !busy && !asking.current) onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose, busy])

  const rows = selectionRows(keys, view)
  const groups = groupScreens(view.catalog)
  const toggle = (key: string) => {
    const r = toggleKey(keys, key, view.max)
    setKeys(r.keys)
    setFull(r.full)
  }

  return (
    <div className="dialog-backdrop" role="dialog" aria-modal="true" aria-labelledby={titleId} onClick={() => { if (!busy) onClose() }}>
      <div className="dialog wide shortcut-dialog" ref={boxRef} tabIndex={-1} onClick={(e) => e.stopPropagation()}>
        <h2 id={titleId}>ホームに置く画面を選ぶ</h2>
        <p className="text-sm">
          よく使う画面を {view.max} 個まで選べます。上から順にホームに並びます。選べるのは、いま開ける画面だけです。
        </p>

        <h3>ホームに置く画面（{keys.length} / {view.max} 個）</h3>
        {rows.length === 0 ? (
          <p className="text-weak">まだ選んでいません。下の「置ける画面」から選んでください。</p>
        ) : (
          <ol className="shortcut-order">
            {rows.map((row, i) => (
              <li key={row.key}>
                <div className="shortcut-row">
                <span className="shortcut-name">
                  <span aria-hidden="true">{row.icon}</span> {row.label}
                  {!row.available && <span className="text-sm text-weak">（{row.reason}ホームには出していません）</span>}
                </span>
                <span className="shortcut-ops">
                  <button
                    type="button" className="btn btn-sm" disabled={i === 0 || busy}
                    onClick={() => setKeys(moveKey(keys, i, -1))} aria-label={`${row.label}を上へ`}
                  >
                    ↑
                  </button>
                  <button
                    type="button" className="btn btn-sm" disabled={i === rows.length - 1 || busy}
                    onClick={() => setKeys(moveKey(keys, i, 1))} aria-label={`${row.label}を下へ`}
                  >
                    ↓
                  </button>
                  <button
                    type="button" className="btn btn-sm" disabled={busy}
                    onClick={() => { setKeys(keys.filter((k) => k !== row.key)); setFull(false) }}
                    aria-label={`${row.label}をホームから外す`}
                  >
                    外す
                  </button>
                </span>
                </div>
              </li>
            ))}
          </ol>
        )}

        <h3>置ける画面</h3>
        {full && (
          <p className="text-sm" role="status" style={{ color: 'var(--danger)', fontWeight: 700 }}>
            {view.max} 個まで置けます。ほかの画面を置くときは、先にどれかを外してください。
          </p>
        )}
        {groups.length === 0 ? (
          <p className="text-weak">いま置ける画面はありません。</p>
        ) : groups.map((g) => (
          <fieldset key={g.group} className="plain-fieldset shortcut-group">
            <legend>{g.group}</legend>
            <div className="shortcut-choices">
              {g.items.map((c) => {
                const checked = keys.includes(c.key)
                return (
                  <label key={c.key} className="checkbox-inline shortcut-choice">
                    <input
                      type="checkbox" checked={checked} disabled={busy || (!checked && keys.length >= view.max)}
                      onChange={() => toggle(c.key)}
                    />
                    <span aria-hidden="true">{c.icon}</span>
                    <span>{c.label}</span>
                  </label>
                )
              })}
            </div>
          </fieldset>
        ))}

        <ErrorBox error={save.error} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>やめる</button>
          <SaveButton
            type="button" busy={busy}
            onClick={async () => {
              asking.current = true
              const ok = await confirm({
                title: 'この内容でホームのショートカットを保存しますか？',
                message: keys.length === 0
                  ? <p>いまホームに置いている画面を、すべて外します。</p>
                  : <p>いまホームに置いている画面を、選んだ {keys.length} 個の画面（上から順）に置き換えます。</p>,
                confirmLabel: 'この内容でホームに置く', variant: 'save',
              })
              // 確認で押した Esc で、このダイアログまで閉じないよう、そのキー操作が済んでから戻す
              window.setTimeout(() => { asking.current = false }, 0)
              if (ok) save.mutate()
            }}
          >
            この内容でホームに置く
          </SaveButton>
        </div>
      </div>
    </div>
  )
}
