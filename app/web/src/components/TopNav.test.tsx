import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { TopNav } from './TopNav'
import { visibleNav } from './navMenu'
import type { NavAccess, NavBadge } from './navMenu'

// 上の横のメニューの見え方（部品を HTML にして確かめる。幅を測る・キーを押すのは、ブラウザでの確かめで行う）。
//
// - 幅を測る前は、すべての大分類を並べる（「その他」は出さない）
// - 入りきらない大分類は「その他」へ移し、「その他」の中から、すべての画面へたどり着ける（同じ画面を 2 か所に出さない）
// - 件数の印の場所は、件数が 0 でも取ってある（並びが横に動かない）。100 以上は「99+」、読み上げは正しい数
// - 一覧を開くボタンは、開いているかを aria-expanded で伝え、どの一覧かを aria-controls で示す

const everyone: NavAccess = { can: () => true, hasModule: () => true, scopeOf: () => 'all' }
const noCounts: Record<NavBadge, number> = { approvals: 0, notifications: 0, mail: 0 }

function render(path: string, opts: { access?: NavAccess; counts?: Record<NavBadge, number>; visible?: number } = {}): string {
  const cats = visibleNav(opts.access ?? everyone)
  return renderToStaticMarkup(
    <MemoryRouter initialEntries={[path]}>
      <TopNav categories={cats} counts={opts.counts ?? noCounts} initialVisibleCount={opts.visible} />
    </MemoryRouter>,
  )
}

/** 並びの中の、一覧を開くボタン（aria-controls の行き先） */
const controls = (html: string) => [...html.matchAll(/aria-controls="(topnav-panel-[^"]+)"/g)].map((m) => m[1])
/** 画面へのリンクの行き先 */
const hrefs = (html: string) => [...html.matchAll(/<a [^>]*href="([^"]+)"/g)].map((m) => m[1])

describe('上の横のメニューの見え方', () => {
  it('幅を測る前は、すべての大分類を並べ、「その他」は出さない', () => {
    const html = render('/')
    expect(html).not.toContain('topnav-panel-more')
    for (const c of visibleNav(everyone)) expect(html, c.label).toContain(`data-label="${c.label}"`)
  })

  it('入りきらない大分類は「その他」へ移し、その中からすべての画面へたどり着ける', () => {
    const cats = visibleNav(everyone)
    const html = render('/', { visible: 4 })
    // 並びには前の 4 つと「その他」だけ（移した大分類の一覧のボタンは無い）
    expect(controls(html)).toEqual([
      ...cats.slice(0, 4).filter((c) => !c.to).map((c) => `topnav-panel-${c.key}`),
      'topnav-panel-more',
    ])
    expect(html).toMatch(/<button[^>]*aria-expanded="false"[^>]*aria-controls="topnav-panel-more"/)
    // どの画面へも 1 か所からたどり着ける（隠して終わりにしない・同じ画面を 2 か所に出さない）
    const all = cats.flatMap((c) => (c.to ? [c.to] : c.items.map((i) => i.to)))
    const found = hrefs(html)
    for (const to of all) expect(found.filter((h) => h === to).length, to).toBe(1)
    // 「その他」の中では、大分類の名前を見出しにする（「設定」の中は「自分の設定」「会社の設定」）
    expect(html).toContain('<span class="topnav-group-head" id="topnav-more-settings">設定</span>')
    expect(html).toContain('自分の設定')
    expect(html).toContain('会社の設定')
  })

  it('いまの画面が「その他」の中にあれば、「その他」に印を付け、その画面を「いまの画面」にする', () => {
    const html = render('/settings/company', { visible: 4 })
    expect(html).toMatch(/<button[^>]*class="topnav-top is-current"[^>]*aria-expanded="false"[^>]*aria-controls="topnav-panel-more"[^>]*aria-current="true"/)
    expect(html).toContain('<a class="is-current" aria-current="page" href="/settings/company"')
    // 「その他」の中の「設定」の見出しにも、いまの大分類の印を付ける
    expect(html).toContain('<li class="topnav-group is-current"><span class="topnav-group-head" id="topnav-more-settings">設定</span>')
  })

  it('件数の印の場所は、件数が 0 でも取ってある。100 以上は「99+」と出し、読み上げは正しい数', () => {
    const zero = render('/')
    // 申請・承認・お知らせ・メールの 3 つ（と、幅を測る写しの 3 つと「その他」の 1 つ）
    expect(zero.match(/<span class="topnav-count"><\/span>/g)?.length).toBe(7)
    const many = render('/', { counts: { approvals: 3, notifications: 150, mail: 0 } })
    expect(many).toContain('<span aria-hidden="true">99+</span><span class="sr-only">未読 150 件</span>')
    expect(many).toContain('<span aria-hidden="true">3</span><span class="sr-only">承認待ち 3 件</span>')
    expect(many).not.toContain('>150<')
  })

  it('一覧を開くボタンは、開いているかを aria-expanded で伝え、閉じた一覧は hidden にする', () => {
    const html = render('/')
    const ids = controls(html)
    expect(ids.length).toBeGreaterThan(5)
    for (const id of ids) {
      expect(html, id).toMatch(new RegExp(`aria-expanded="false"[^>]*aria-controls="${id}"`))
      expect(html, id).toMatch(new RegExp(`<ul id="${id}"[^>]*hidden=""`))
    }
  })

  it('一般社員の「設定」には「自分の設定」だけを出す', () => {
    const staff: NavAccess = {
      can: (p) => ['core.dashboard:read', 'approval.request:read', 'notification.item:read', 'schedule.event:read'].includes(p),
      hasModule: (m) => m === 'schedule',
      scopeOf: () => 'self',
    }
    const html = render('/', { access: staff })
    expect(html).toContain('自分の設定')
    expect(html).not.toContain('会社の設定')
    expect(hrefs(html)).toEqual(expect.arrayContaining(['/password', '/sessions', '/schedule/delegations']))
    expect(hrefs(html)).not.toContain('/settings/company')
  })

  it('幅を測る写しは、読み上げず、押せない（リンク・ボタンを含まない）', () => {
    const html = render('/')
    const m = html.match(/<div class="topnav-measure" aria-hidden="true"><ul class="topnav-measure-row">(.*?)<\/ul><\/div>/)
    expect(m).not.toBeNull()
    expect(m?.[1]).not.toMatch(/<a |<button|tabindex/)
  })
})
