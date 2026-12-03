import { describe, expect, it } from 'vitest'
import type { ReactElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { ConfirmPopupProvider } from './ConfirmPopup'
import { PickerResults, UserPicker, enterPick, pickerListView } from './UserPicker'
import type { PickerPerson } from './pickPeople'

// 人を選ぶ欄（社内メールの宛先）の見え方（部品を HTML にして確かめる。親機への要求はしない）。
//
// - 何も探していないときは候補を出さない（人が増えても欄が縦に伸びない）。探したときだけ出す
// - 名前が分からないときのために「一覧から選ぶ」を置く（押すとポップアップが開く。上の決まりは変えない）
// - 選んだ人は、探していても探していなくても、いつも出す（いつでも外せる）
// - 「全員を選択」の働きは変えない

const html = (el: ReactElement) => renderToStaticMarkup(<ConfirmPopupProvider>{el}</ConfirmPopupProvider>)
const noop = () => {}
const search = async (): Promise<PickerPerson[]> => []

const p = (id: number, name: string): PickerPerson => ({ id, name, department: '営業部', login_id: `u${id}` })

/** 何も探していないときに出す案内 */
const guide = '名前・部署・ログイン ID を入れて探してください。'

describe('宛先の欄に何を出すか', () => {
  it('何も探していないときは、候補を出さない（探しかけでも、前の結果が残っていても）', () => {
    expect(pickerListView('', false, 5)).toBe('idle')
    expect(pickerListView('', true, 0)).toBe('idle')
    expect(pickerListView('   ', false, 3)).toBe('idle')
  })

  it('探している最中で、まだ 1 人も出せないときは「探しています…」', () => {
    expect(pickerListView('やま', true, 0)).toBe('loading')
  })

  it('探して、当てはまる人がいなければ「いません」。いれば候補を出す', () => {
    expect(pickerListView('やま', false, 0)).toBe('empty')
    expect(pickerListView('やま', false, 2)).toBe('people')
    expect(pickerListView('やま', true, 2)).toBe('people')
  })
})

describe('宛先の欄の見え方', () => {
  it('何も探していないときは、候補の一覧を出さず、探し方の案内を出す', () => {
    const out = html(<UserPicker label="宛先" value={[]} onChange={noop} search={search} />)
    expect(out).toContain(guide)
    expect(out).not.toContain('picker-results')
    expect(out).not.toContain('宛先の候補')
  })

  it('選んだ人は、探していなくても、いつも出す（外すボタンも出す）', () => {
    const out = html(
      <UserPicker label="宛先" value={[p(2, '山田 太郎'), p(3, '鈴木 花子')]} onChange={noop} search={search} invalidIds={[3]} />,
    )
    expect(out).toContain('山田 太郎')
    expect(out).toContain('鈴木 花子')
    expect(out).toContain('山田 太郎を外す')
    expect(out).toContain('送れない宛先')
    // 選んだ人は出しても、候補の一覧は出さない
    expect(out).toContain(guide)
    expect(out).not.toContain('picker-results')
  })

  it('「全員を選択」は、全員宛ての権限がある人にだけ出す', () => {
    const allowed = html(<UserPicker label="宛先" value={[]} onChange={noop} search={search} allowAll countAll={async () => 12} onToAllChange={noop} />)
    const notAllowed = html(<UserPicker label="宛先" value={[]} onChange={noop} search={search} />)
    expect(allowed).toContain('全員を選択')
    expect(notAllowed).not.toContain('全員を選択')
  })

  it('全員宛てにしているあいだは、探す欄も候補も出さず、やめるボタンを出す', () => {
    const out = html(<UserPicker label="宛先" value={[]} onChange={noop} search={search} allowAll toAll onToAllChange={noop} />)
    expect(out).toContain('全員宛てをやめる')
    expect(out).not.toContain(guide)
    expect(out).not.toContain('名前・部署・ログイン ID で探す')
    expect(out).not.toContain('一覧から選ぶ')
  })

  it('「一覧から選ぶ」は、探していなくても出す（押すまではポップアップも候補も出さない）', () => {
    const out = html(<UserPicker label="宛先" value={[]} onChange={noop} search={search} />)
    expect(out).toContain('一覧から選ぶ')
    expect(out).toContain('aria-haspopup="dialog"')
    expect(out).toContain('aria-expanded="false"')
    // 押すまではポップアップを出さず、候補も出さない（いまの決まりは変わらない）
    expect(out).toContain(guide)
    expect(out).not.toContain('role="dialog"')
    expect(out).not.toContain('picker-results')
  })

  it('宛先に入れた部署は、人と同じように札で出す（外せる）', () => {
    const out = html(
      <UserPicker
        label="宛先" value={[]} onChange={noop} search={search}
        departments={[{ id: 7, name: '営業部', count: 4 }]} onDepartmentsChange={noop}
      />,
    )
    expect(out).toContain('選んだ部署')
    expect(out).toContain('営業部')
    expect(out).toContain('部署・4 人')
    expect(out).toContain('営業部を外す')
  })
})

describe('候補の一覧', () => {
  const candidates = [p(2, '山田 太郎'), p(3, '鈴木 花子')]

  it('探した結果は、そのまま候補として出す', () => {
    const out = html(<PickerResults view="people" label="宛先" candidates={candidates} onAdd={noop} />)
    expect(out).toContain('宛先の候補')
    expect(out).toContain('山田 太郎')
    expect(out).toContain('営業部・u3')
    expect(out).toContain('＋ 追加')
  })

  it('探しているあいだ・いないときは、その旨を出す', () => {
    expect(html(<PickerResults view="loading" label="宛先" candidates={[]} onAdd={noop} />)).toContain('探しています…')
    expect(html(<PickerResults view="empty" label="宛先" candidates={[]} onAdd={noop} />)).toContain('当てはまる人がいません。')
  })

  it('探していないときは、一覧そのものを出さない（案内だけ）', () => {
    const out = html(<PickerResults view="idle" label="宛先" candidates={candidates} onAdd={noop} />)
    expect(out).toContain(guide)
    expect(out).not.toContain('山田 太郎')
    expect(out).not.toContain('picker-results')
  })
})

// 探す欄の Enter で、書いている途中のメールを送らない（誤送信を防ぐ）。
// 誰にするかが 1 人に決まっているときだけ、その人を宛先に入れる
describe('探す欄で Enter を押したとき', () => {
  it('候補が 1 人なら、その人を宛先に入れる', () => {
    expect(enterPick([p(1, '山田')])?.id).toBe(1)
  })

  it('候補が何人もいるときは、勝手に決めない', () => {
    expect(enterPick([p(1, '山田'), p(2, '山本')])).toBeUndefined()
  })

  it('候補がいないときは、何もしない', () => {
    expect(enterPick([])).toBeUndefined()
  })
})
