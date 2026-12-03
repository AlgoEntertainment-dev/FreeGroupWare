import { describe, expect, it } from 'vitest'
import { droppedFiles } from './MailPages'

// 社内メールを書く画面の添付：ドラッグして落としたものの受け取り方。
//
// - 落としたファイルは、そのまま「ファイルを選ぶ」と同じ道（addFiles → 親機へ 1 つずつ）を通す。
//   数・大きさ・形式の確かめとウイルスの検査は親機で行うので、ここでは 1 つも減らさない・足さない
// - フォルダや、ファイルでないもの（文字・リンク）を落としても、何も取り出さない（壊れない）

const file = (name: string, size = 100): File => ({ name, size, type: '' }) as unknown as File

/** ファイルを落としたとき */
const fileItem = (f: File) => ({ kind: 'file', getAsFile: () => f, webkitGetAsEntry: () => ({ isDirectory: false }) })
/** フォルダを落としたとき */
const folderItem = (name: string) => ({ kind: 'file', getAsFile: () => file(name, 0), webkitGetAsEntry: () => ({ isDirectory: true }) })
/** 画面の文字やリンクを落としたとき */
const textItem = () => ({ kind: 'string', getAsFile: () => null, webkitGetAsEntry: () => null })

describe('添付にドラッグして落とす', () => {
  it('落としたファイルを、落とした順にそのまま取り出す', () => {
    const a = file('見積書.pdf')
    const b = file('写真.jpg')
    const got = droppedFiles({ items: [fileItem(a), fileItem(b)] })
    expect(got).toEqual([a, b])
    // 中身を作り直さない（名前も大きさもそのまま親機へ渡す）
    expect(got[0]).toBe(a)
  })

  it('たくさん落としても、ここでは減らさない（数・大きさの上限は親機が見る）', () => {
    const many = Array.from({ length: 20 }, (_, i) => file(`資料${i}.pdf`, 9_999_999))
    const got = droppedFiles({ items: many.map(fileItem) })
    expect(got).toHaveLength(20)
    expect(got.map((f) => f.name)).toEqual(many.map((f) => f.name))
  })

  it('フォルダを落としても、何も取り出さない', () => {
    expect(droppedFiles({ items: [folderItem('去年の写真')] })).toEqual([])
  })

  it('ファイルでないもの（文字・リンク）を落としても、何も取り出さない', () => {
    expect(droppedFiles({ items: [textItem()] })).toEqual([])
  })

  it('ファイルとフォルダを一緒に落としたら、ファイルだけを取り出す', () => {
    const a = file('注文書.pdf')
    expect(droppedFiles({ items: [folderItem('フォルダ'), fileItem(a), textItem()] })).toEqual([a])
  })

  it('落としたものが何も無いときは、空（親機へは何も送らない）', () => {
    expect(droppedFiles(null)).toEqual([])
    expect(droppedFiles(undefined)).toEqual([])
    expect(droppedFiles({ items: [], files: [] })).toEqual([])
    expect(droppedFiles({})).toEqual([])
  })

  it('items を渡さないブラウザでは、files をそのまま使う', () => {
    const a = file('見積書.pdf')
    expect(droppedFiles({ items: [], files: [a] })).toEqual([a])
    expect(droppedFiles({ files: [a] })).toEqual([a])
  })
})
