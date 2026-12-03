// 帳票の PDF のまとめての書き出し（アプリをやめるとき・記録として保管するとき）。
// 種類と、帳票の日付の範囲を選んで、zip でダウンロードする（GET /api/export/documents）。
// 権限は「すべてのデータをまとめて取り出す」と同じ（呼ぶ側で確かめる）。

import { useState } from 'react'
import { Notice, TextField } from '../../components/ui'

export const documentExportKinds = [
  { key: 'quote', label: '見積書' },
  { key: 'order_ack', label: '注文請書' },
  { key: 'delivery', label: '納品書' },
  { key: 'invoice', label: '請求書' },
  { key: 'credit_note', label: '返品・値引の書類' },
  { key: 'receipt', label: '領収書' },
] as const

/** documentExportUrl は、選んだ条件のダウンロードの URL を返す（選び方に誤りがあれば、その理由）。 */
export function documentExportUrl(kinds: string[], from: string, to: string): { url?: string; problem?: string } {
  if (kinds.length === 0) return { problem: '書き出す帳票の種類を 1 つ以上選んでください。' }
  if (from && to && from > to) return { problem: '期間の始まりが、終わりより後になっています。' }
  const q = new URLSearchParams()
  if (kinds.length < documentExportKinds.length) q.set('kinds', kinds.join(','))
  if (from) q.set('from', from)
  if (to) q.set('to', to)
  const qs = q.toString()
  return { url: '/api/export/documents' + (qs ? '?' + qs : '') }
}

export function DocumentExportCard() {
  const [kinds, setKinds] = useState<string[]>(documentExportKinds.map((k) => k.key))
  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  const { url, problem } = documentExportUrl(kinds, from, to)

  const toggle = (key: string, on: boolean) =>
    setKinds((cur) => documentExportKinds.map((k) => k.key).filter((k) => (k === key ? on : cur.includes(k))))

  return (
    <div className="card">
      <h2>帳票を PDF でまとめて取り出す</h2>
      <p>
        見積書・請求書などを、画面の「PDF」と同じ形の PDF にして、1 つのファイル（zip）にまとめます。
        アプリをやめるときや、記録として保管するときにお使いください。一覧（Excel で開けます）も付きます。
      </p>
      <p className="text-sm text-weak">
        発行した帳票は、発行したときの内容のままです。下書き・取消などには、画面と同じ印が付きます。ごみ箱に入れた帳票は入りません。
      </p>

      <h3>種類</h3>
      {documentExportKinds.map((k) => (
        <div className="checkbox-row" key={k.key}>
          <input
            type="checkbox" id={`docexport-${k.key}`}
            checked={kinds.includes(k.key)}
            onChange={(e) => toggle(k.key, e.target.checked)}
          />
          <label htmlFor={`docexport-${k.key}`} style={{ fontWeight: 400, marginBottom: 0 }}>{k.label}</label>
        </div>
      ))}

      <h3>帳票の日付の範囲（空ならすべて）</h3>
      <div className="form-grid">
        <TextField label="この日から" type="date" value={from} onChange={setFrom} />
        <TextField label="この日まで" type="date" value={to} onChange={setTo} />
      </div>

      <Notice tone="warn">
        <p className="mb-0">
          取引先の名前や住所が入っています。保管する場所と、見せる相手に気をつけてください。
          帳票が多いと、できあがるまで時間がかかります。
        </p>
      </Notice>
      {problem && <div className="field-error" role="alert">{problem}</div>}
      <div className="btn-row">
        {url ? (
          <a className="btn" href={url}>
            <span aria-hidden="true">⬇</span> 帳票の PDF を保存する
          </a>
        ) : (
          <button type="button" className="btn" disabled>
            <span aria-hidden="true">⬇</span> 帳票の PDF を保存する
          </button>
        )}
      </div>
    </div>
  )
}
