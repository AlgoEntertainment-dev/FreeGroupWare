import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { DocumentExportCard, documentExportKinds, documentExportUrl } from './DocumentExportCard'

const all = documentExportKinds.map((k) => k.key)

describe('帳票の PDF のまとめての書き出し', () => {
  it('選んだ条件を URL にする（全部なら種類を付けない）', () => {
    expect(documentExportUrl(all, '', '')).toEqual({ url: '/api/export/documents' })
    expect(documentExportUrl(['quote', 'invoice'], '2026-04-01', '2027-03-31').url)
      .toBe('/api/export/documents?kinds=quote%2Cinvoice&from=2026-04-01&to=2027-03-31')
    expect(documentExportUrl(['receipt'], '', '2027-03-31').url).toBe('/api/export/documents?kinds=receipt&to=2027-03-31')
  })

  it('選び方の誤りは、ダウンロードの前に理由を出す（ボタンを押させない）', () => {
    expect(documentExportUrl([], '', '')).toEqual({ problem: '書き出す帳票の種類を 1 つ以上選んでください。' })
    expect(documentExportUrl(all, '2026-10-01', '2026-09-01').problem).toContain('始まり')
    expect(documentExportUrl(all, '2026-09-01', '2026-09-01').url).toBeDefined()
  })

  it('はじめは全部の種類が選ばれ、すべての期間を保存できる', () => {
    const out = renderToStaticMarkup(<DocumentExportCard />)
    for (const k of documentExportKinds) expect(out).toContain(k.label)
    expect(out.match(/checked=""/g)).toHaveLength(documentExportKinds.length)
    expect(out).toContain('href="/api/export/documents"')
    expect(out).not.toContain('role="alert"')
  })
})
