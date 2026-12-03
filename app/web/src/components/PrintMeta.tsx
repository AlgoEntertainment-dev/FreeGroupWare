/**
 * 印刷したときだけ出る「印刷した日時」（画面には出さない）。
 *
 * 「印刷する」ボタンでも、ブラウザの印刷（Ctrl+P）でも、印刷の直前（beforeprint）に日時を入れ直す。
 * 印刷の直前は React の描き直しを待てないため、この 1 行だけは要素の文字を直接書き換える。
 */
import { useEffect, useRef } from 'react'
import { formatDateTime } from './ui'

export function PrintMeta() {
  const ref = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    const stamp = () => {
      if (ref.current) ref.current.textContent = `印刷した日時：${formatDateTime(new Date().toISOString())}`
    }
    stamp()
    window.addEventListener('beforeprint', stamp)
    return () => window.removeEventListener('beforeprint', stamp)
  }, [])
  return <p ref={ref} className="print-meta" aria-hidden="true" />
}

/** いま表示している画面を印刷する（メニューなどを閉じて描き直してから印刷の画面を開く）。 */
export function printCurrentPage() {
  window.setTimeout(() => window.print(), 120)
}
