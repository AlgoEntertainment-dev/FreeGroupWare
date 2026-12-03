/**
 * 一覧を Excel / CSV で書き出す・印刷するボタン。
 *
 * 「エクスポート」ではなく「Excelで保存」と書く。
 * どちらを選べばよいか分かるよう、用途を添える。
 * 印刷は、いま画面に表示している分（ページに分かれた一覧は表示中のページ）を印刷する。
 * 絞り込み・検索・メニューなどは印刷しない（styles.css の @media print）。
 */
import { useEffect, useState } from 'react'
import { printCurrentPage } from './PrintMeta'

/** メニューに足す、ほかの表を保存する項目（期間を選んでから保存するものなど）。 */
export interface ExportMore {
  /** メニューに出す文言（例: 入出庫の記録を保存する） */
  label: string
  /** 補足（例: 期間を選んで保存します） */
  hint?: string
  /** 選んだとき（メニューを閉じてから呼ぶ） */
  onSelect: () => void
}

interface Props {
  /** 出力用のURL（絞り込み条件・並べ替えを含めてよい）。 */
  path: string
  /** 何の一覧かを表す名前。ボタンの説明に使う。 */
  label: string
  /** ほかの表を保存する項目（任意）。 */
  more?: ExportMore[]
  /** 「印刷する」を出すか（既定は出す）。 */
  print?: boolean
}

export function ExportButtons({ path, label, more, print = true }: Props) {
  const [open, setOpen] = useState(false)

  // Esc でメニューを閉じる
  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [open])

  const href = (format: 'xlsx' | 'csv') => {
    const sep = path.includes('?') ? '&' : '?'
    return `${path}${sep}format=${format}`
  }

  return (
    <div style={{ position: 'relative' }}>
      <button
        type="button"
        className="btn"
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        <span aria-hidden="true">⬇</span> {print ? '保存・印刷' : '保存する'}
      </button>

      {open && (
        <>
          {/* 外側をクリックしたら閉じる */}
          <div
            style={{ position: 'fixed', inset: 0, zIndex: 25 }}
            onClick={() => setOpen(false)}
            aria-hidden="true"
          />
          <div
            role="menu"
            style={{
              position: 'absolute',
              top: 'calc(100% + 4px)',
              right: 0,
              zIndex: 26,
              background: 'var(--surface)',
              border: '1px solid var(--brand)',
              borderRadius: 'var(--radius)',
              boxShadow: '0 6px 20px rgba(0,0,0,0.15)',
              padding: 8,
              minWidth: 280,
            }}
          >
            <a
              role="menuitem"
              className="search-select-item"
              href={href('xlsx')}
              onClick={() => setOpen(false)}
            >
              <span aria-hidden="true">📊</span>
              <span>
                <strong>Excelで保存</strong>
                <span className="text-sm text-weak" style={{ display: 'block' }}>
                  そのまま Excel で開けます（おすすめ）
                </span>
              </span>
            </a>
            <a
              role="menuitem"
              className="search-select-item"
              href={href('csv')}
              onClick={() => setOpen(false)}
            >
              <span aria-hidden="true">📄</span>
              <span>
                <strong>CSVで保存</strong>
                <span className="text-sm text-weak" style={{ display: 'block' }}>
                  ほかのソフトへ取り込むとき
                </span>
              </span>
            </a>
            <p className="text-sm text-weak" style={{ margin: '8px 12px 4px' }}>
              いま画面に出ている条件で「{label}」を保存します。
            </p>
            {more && more.length > 0 && (
              <div style={{ borderTop: '1px solid var(--border)', marginTop: 8, paddingTop: 8 }}>
                {more.map((m) => (
                  <button
                    key={m.label}
                    type="button"
                    role="menuitem"
                    className="search-select-item"
                    onClick={() => {
                      setOpen(false)
                      m.onSelect()
                    }}
                  >
                    <span aria-hidden="true">🗓️</span>
                    <span>
                      <strong>{m.label}</strong>
                      {m.hint && (
                        <span className="text-sm text-weak" style={{ display: 'block' }}>
                          {m.hint}
                        </span>
                      )}
                    </span>
                  </button>
                ))}
              </div>
            )}
            {print && (
              <div style={{ borderTop: '1px solid var(--border)', marginTop: 8, paddingTop: 8 }}>
                <button
                  type="button"
                  role="menuitem"
                  className="search-select-item"
                  onClick={() => {
                    setOpen(false)
                    printCurrentPage()
                  }}
                >
                  <span aria-hidden="true">🖨️</span>
                  <span>
                    <strong>印刷する</strong>
                    <span className="text-sm text-weak" style={{ display: 'block' }}>
                      いま画面に表示している分を印刷します（ページに分かれた一覧は、表示中のページだけ）
                    </span>
                  </span>
                </button>
              </div>
            )}
          </div>
        </>
      )}
    </div>
  )
}
