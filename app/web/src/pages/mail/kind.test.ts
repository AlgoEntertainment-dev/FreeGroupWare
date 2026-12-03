import { describe, expect, it } from 'vitest'
import { mailComposeTitle, mailKindLabel, mailKindTag } from './kind'
import { recipientHint } from './MailPages'

describe('社内メールの種類の出し分け', () => {
  it('詳細・監査の画面では、種類をそのまま言葉にする', () => {
    expect(mailKindLabel('new')).toBe('新しいメール')
    expect(mailKindLabel('reply')).toBe('返信')
    expect(mailKindLabel('reply_all')).toBe('全員に返信')
    expect(mailKindLabel('forward')).toBe('転送')
  })

  it('一覧では、新しいメールのときだけ何も出さない', () => {
    expect(mailKindTag('new')).toBe('')
    expect(mailKindTag('reply')).toBe('返信')
    expect(mailKindTag('reply_all')).toBe('全員に返信')
    expect(mailKindTag('forward')).toBe('転送')
  })

  it('下書きの見出しは、返信・全員に返信・転送で変わる', () => {
    expect(mailComposeTitle(undefined)).toBe('社内メールを書く')
    expect(mailComposeTitle('new')).toBe('社内メールを書く')
    expect(mailComposeTitle('reply')).toBe('返信を書く')
    expect(mailComposeTitle('reply_all')).toBe('全員に返信を書く')
    expect(mailComposeTitle('forward')).toBe('転送を書く')
  })

  it('知らない種類が来ても、画面は「新しいメール」として出す', () => {
    expect(mailKindLabel('whatever')).toBe('新しいメール')
    expect(mailKindTag('whatever')).toBe('')
    expect(mailComposeTitle('whatever')).toBe('社内メールを書く')
  })
})

// 宛先の欄の下に出す案内（「○／100 人」）。2026-09-17・持ち主の指示。
describe('recipientHint', () => {
  it('実人数が分かれば「○／100 人」を出す', () => {
    expect(recipientHint(100, 42, false)).toBe('いまの宛先：42／100 人（部署は展開して重複を除いた実人数で数えます）')
  })

  it('全員宛て送信の権限がある人には、上限を出さない（上限が効かないため）', () => {
    expect(recipientHint(100, 42, true)).toBe('いまの宛先：42 人')
  })

  it('まだ数えていないときは、上限の案内だけを出す', () => {
    expect(recipientHint(100, undefined, false)).toBe('宛先は 100 人までです（部署を入れたときは、展開して重複を除いた実人数で数えます）。')
  })

  it('上限も人数も分からなければ、何も出さない', () => {
    expect(recipientHint(undefined, undefined, false)).toBeUndefined()
  })

  it('人数だけ分かって上限が分からないときは、人数だけを出す', () => {
    expect(recipientHint(undefined, 7, false)).toBe('いまの宛先：7 人')
  })
})
