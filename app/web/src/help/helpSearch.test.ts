import { describe, expect, it } from 'vitest'
import { normalizeForSearch, searchHelp } from './helpSearch'
import type { HelpContext, HelpTopic } from './helpContent'

const everything: HelpContext = { access: { can: () => true, hasModule: () => true, scopeOf: () => 'all' } }
const nobody: HelpContext = { access: { can: () => false, hasModule: () => false, scopeOf: () => undefined } }

const topic = (id: string, over: Partial<HelpTopic>): HelpTopic => ({
  id, section: 'work', title: '（見出し）', purpose: '試験のための項目です（中身は試験ごとに決める）。',
  steps: [{ text: '手順その 1' }, { text: '手順その 2' }], next: [{ text: '次に開く画面' }], ...over,
})

describe('ヘルプの中を探す', () => {
  it('全角と半角・カタカナとひらがな・大文字と小文字・長音と空白の違いは気にしない', () => {
    expect(normalizeForSearch('タイムカード')).toBe(normalizeForSearch('たいむかーど'))
    expect(normalizeForSearch('ＰＤＦ　出力')).toBe('pdf出力')
    expect(normalizeForSearch('Excel で 保存')).toBe('excelで保存')
  })

  it('見出し・よく使う言葉・手順から探し、見出しに当たったものを上に並べる', () => {
    const inTitle = topic('a', { title: '見積を作る' })
    const inStep = topic('b', { title: '受注を登録する', steps: [{ text: '見積から写します。' }, { text: '保存します。' }] })
    const inKeyword = topic('c', { title: 'お客様', keywords: ['見積の宛先'] })
    const hits = searchHelp(everything, '見積', [inStep, inKeyword, inTitle])
    expect(hits.map((h) => h.topic.id)).toEqual(['a', 'c', 'b'])
    expect(hits[0]?.where).toBe('見出し')
    expect(hits[2]?.where).toBe('手順')
  })

  it('ふだんの言い方（よく使う言葉）でも見つかる', () => {
    const t = topic('att', { title: '打刻と勤怠の修正の申請', keywords: ['タイムカード', '出勤', '退勤'] })
    expect(searchHelp(everything, 'たいむかーど', [t]).map((h) => h.topic.id)).toEqual(['att'])
  })

  it('空白で区切った言葉は、すべてを含む項目だけを出す', () => {
    const a = topic('a', { title: '休暇を申請する', steps: [{ text: '半日も選べます。' }, { text: '申請します。' }] })
    const b = topic('b', { title: '休暇の種類を決める' })
    expect(searchHelp(everything, '休暇 半日', [a, b]).map((h) => h.topic.id)).toEqual(['a'])
    expect(searchHelp(everything, '休暇　半日', [a, b]).map((h) => h.topic.id)).toEqual(['a'])
  })

  it('見る人が使えない機能の項目と手順は、探しても出さない', () => {
    const t = topic('q', { title: '見積を作る', need: { module: 'quote', permission: 'sales.quote:create' } })
    expect(searchHelp(nobody, '見積', [t])).toEqual([])
    expect(searchHelp(everything, '見積', [t])).toHaveLength(1)
    const onlyStep = topic('s', {
      title: '承認の画面', steps: [{ text: '請求書を発行します。', need: { module: 'invoice', permission: 'sales.invoice:issue' } }, { text: '確かめます。' }],
    })
    expect(searchHelp(nobody, '請求書', [onlyStep])).toEqual([])
  })

  it('空の言葉では何も出さない', () => {
    expect(searchHelp(everything, '   ')).toEqual([])
  })

  it('いまのヘルプで、よく探される言葉が目当ての項目に当たる', () => {
    expect(searchHelp(everything, '打刻')[0]?.topic.id).toBe('work-attendance')
    const pw = searchHelp(everything, 'パスワード').map((h) => h.topic.id)
    expect(pw).toContain('login')
    expect(pw).toContain('trouble-password')
    expect(searchHelp(everything, 'バックアップ')[0]?.topic.id).toBe('admin-backup')
    expect(searchHelp(everything, '見積')[0]?.topic.id).toBe('work-sales-quote')
  })
})
