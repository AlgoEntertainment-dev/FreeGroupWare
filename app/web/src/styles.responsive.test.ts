/**
 * 画面の幅の試験。
 *
 * 実物のブラウザは開けないため（この試験は DOM の無い node で動く）、styles.css を読み取って
 * 「狭い画面で横スクロールを起こす書き方」が入り込んでいないかを機械的に確かめる。
 * 実物の 360 / 375 / 390 / 430px とタブレットでの目視は、別に行う。
 *
 * 確かめること
 *   1. スマートフォン向けの決めごと（max-width: 767px）がある
 *   2. 360px より広い固定の幅（width / min-width）は、広い画面向けの決めごとの中か、
 *      囲いの中で横に動かせる部品（表・工程表・ボード）だけ
 *   3. 何列にも並べるます目（auto-fit の minmax）で、360px の画面に入らない幅のものは、
 *      狭い画面向けの決めごとで 1 列（または 2 列）に直している
 *   4. 押すところの大きさ（44px）と、入力の文字の大きさ（16px。iOS の拡大を防ぐ）
 *   5. body に overflow-x: hidden を付けて、はみ出しを隠していない
 */
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

// styles.css はファイルとして読む（?raw では中身が空になる。Vitest は CSS を読み込まないため）
const css = readFileSync(fileURLToPath(new URL('./styles.css', import.meta.url)), 'utf8')

/** いちばん狭い確認幅。 */
const NARROWEST = 360
/** スマートフォン向けの決めごとの境目。 */
const MOBILE_MAX = 767

/** コメントを外した CSS。 */
const bare = css.replace(/\/\*[\s\S]*?\*\//g, '')

interface Rule {
  selector: string
  body: string
  /** この決めごとを囲っている @media（無ければ空） */
  media: string
}

/** CSS を「@media の中か」を覚えたまま、決めごとの単位に分ける。 */
function parseRules(text: string): Rule[] {
  const out: Rule[] = []
  const walk = (src: string, media: string) => {
    let i = 0
    while (i < src.length) {
      const open = src.indexOf('{', i)
      if (open < 0) break
      const head = src.slice(i, open).trim()
      // 対応する閉じ括弧を探す
      let depth = 1
      let j = open + 1
      while (j < src.length && depth > 0) {
        if (src[j] === '{') depth++
        else if (src[j] === '}') depth--
        j++
      }
      const body = src.slice(open + 1, j - 1)
      if (head.startsWith('@media')) {
        walk(body, media ? `${media} and ${head}` : head)
      } else if (head.startsWith('@')) {
        // @keyframes・@page など。中の決めごとは幅に関係しない
      } else {
        out.push({ selector: head, body, media })
      }
      i = j
    }
  }
  walk(text, '')
  return out
}

const rules = parseRules(bare)

/** その @media が「この幅以上の画面だけ」に効くなら、その下限を返す。 */
function minWidthOf(media: string): number {
  let best = 0
  for (const m of media.matchAll(/min-width:\s*(\d+)px/g)) {
    best = Math.max(best, Number(m[1]))
  }
  return best
}

/** その @media が「この幅以下の画面だけ」に効くなら、その上限を返す（無ければ Infinity）。 */
function maxWidthOf(media: string): number {
  let best = Infinity
  for (const m of media.matchAll(/max-width:\s*(\d+)px/g)) {
    best = Math.min(best, Number(m[1]))
  }
  return best
}

/**
 * 囲いの中だけで横に動かす部品（画面そのものは動かない）。
 * ここに並べたものは、360px より広い幅を持ってよい。増やすときは、その囲いに
 * overflow-x: auto があることを必ず確かめること。
 */
const SCROLLS_INSIDE_ITS_BOX = [
  'table.data.week-grid', // .table-wrap（overflow-x: auto）の中
  'table.data.delegation-list.is-all', // 同上
  '.gantt-row', // .gantt（overflow-x: auto）の中
  '.dialog', // 画面いっぱいまでの上限（max-width）
  '.dialog.wide',
  '.centered-card',
  '.conn-notices', // width: min(760px, calc(100vw - 24px))
  '.topnav-panel', // max-width: min(360px, calc(100vw - 16px))
  '.totals-box', // max-width + width: 100%
  '.discount-field', // width + max-width: 100%
  '.search-row input[type="text"]', // width + max-width: 100%
  '.appbar-search', // flex の基準（flex-basis）
  '.search-form .search-main .field',
  '.picker-search input[type="text"]',
  '.people-picker .pp-tools input[type="text"]',
  '.conn-banner > span',
  '.help-topic-list',
  '.help-topic',
  '.help-search',
  '.help-pager',
  '.search-job .progress',
  '.access-menu-preview .cat',
  '.trash-reason',
  '.trash-blocked',
  'table.search-results .col-snippet',
  'table.data td.mail-who',
]

describe('styles.css（スマートフォン・タブレットの幅）', () => {
  it('スマートフォン向けの決めごと（max-width: 767px）がある', () => {
    expect(bare).toContain(`@media (max-width: ${MOBILE_MAX}px)`)
  })

  it('360px より広い固定の幅は、広い画面向けか、囲いの中で横に動かす部品だけ', () => {
    const bad: string[] = []
    for (const r of rules) {
      const floor = minWidthOf(r.media)
      for (const m of r.body.matchAll(/(?<![-\w])(min-width|width)\s*:\s*(\d+)px/g)) {
        const px = Number(m[2])
        if (px <= NARROWEST) continue
        // 広い画面だけに効く決めごとなら、その幅に収まっていればよい
        if (floor >= px) continue
        // max-width は上限なので、はみ出しの原因にならない（この正規表現は max-width を拾わない）
        if (SCROLLS_INSIDE_ITS_BOX.includes(r.selector.trim())) continue
        bad.push(`${r.media || '（画面の幅によらず）'} { ${r.selector} { ${m[1]}: ${px}px } }`)
      }
    }
    expect(bad, `360px の画面からはみ出す固定の幅です:\n${bad.join('\n')}`).toEqual([])
  })

  it('何列にも並べるます目は、狭い画面で 1 列（または 2 列）に直している', () => {
    // 360px の画面: 本文の左右の余白 12px ずつ ＋ カードの内側 14px ずつ = 308px まで
    const FITS = 308
    const needsOverride = new Set<string>()
    for (const r of rules) {
      if (minWidthOf(r.media) > 0) continue
      if (maxWidthOf(r.media) <= MOBILE_MAX) continue
      for (const m of r.body.matchAll(/minmax\(\s*(?:min\(\s*)?(\d+)px/g)) {
        if (Number(m[1]) > FITS) needsOverride.add(r.selector.trim())
      }
    }
    const fixedInMobile = new Set<string>()
    for (const r of rules) {
      if (maxWidthOf(r.media) > MOBILE_MAX) continue
      if (!/grid-template-columns/.test(r.body)) continue
      for (const sel of r.selector.split(',')) fixedInMobile.add(sel.trim())
    }
    const missing = [...needsOverride].filter(
      (sel) => !fixedInMobile.has(sel) && !SCROLLS_INSIDE_ITS_BOX.includes(sel),
    )
    expect(
      missing,
      `狭い画面で列が枠からはみ出します。max-width: ${MOBILE_MAX}px の決めごとで 1 列にしてください:\n${missing.join('\n')}`,
    ).toEqual([])
  })

  it('狭い画面では、押すところが 44px を下回らない', () => {
    const mobile = rules.filter((r) => maxWidthOf(r.media) <= MOBILE_MAX && minWidthOf(r.media) === 0)
    const btnSm = mobile.find((r) => r.selector.trim() === '.btn-sm')
    expect(btnSm, '狭い画面で .btn-sm の大きさを決めていません').toBeTruthy()
    const h = /min-height\s*:\s*(\d+)px/.exec(btnSm?.body ?? '')
    expect(Number(h?.[1] ?? 0)).toBeGreaterThanOrEqual(44)
  })

  it('狭い画面では、入力の文字が 16px を下回らない（iOS の勝手な拡大を防ぐ）', () => {
    const mobile = rules.filter((r) => maxWidthOf(r.media) <= MOBILE_MAX && minWidthOf(r.media) === 0)
    // 文字の大きさを決めている決めごとだけを見る（幅だけを直す決めごとは対象外）
    const inputs = mobile.filter(
      (r) =>
        /font-size/.test(r.body) &&
        /input\[type="password"\]|\.appbar-search input/.test(r.selector),
    )
    expect(inputs.length, '狭い画面で入力の文字の大きさを決めていません').toBeGreaterThanOrEqual(2)
    for (const r of inputs) {
      const size = /font-size\s*:\s*(\d+)px/.exec(r.body)
      expect(Number(size?.[1] ?? 0), `${r.selector} の文字が小さすぎます`).toBeGreaterThanOrEqual(16)
    }
  })

  it('はみ出しを overflow-x: hidden で隠していない（原因を隠さない）', () => {
    for (const r of rules) {
      if (!/^(html|body|#root|\.app-shell)$/.test(r.selector.trim())) continue
      expect(
        /overflow-x\s*:\s*hidden/.test(r.body),
        `${r.selector} に overflow-x: hidden があります。はみ出しは原因の方を直してください`,
      ).toBe(false)
    }
  })

  it('狭い画面で、広い表をカードに変える決めごとがある', () => {
    const mobile = rules.filter((r) => maxWidthOf(r.media) <= MOBILE_MAX)
    const hasCards = mobile.some((r) => r.selector.includes('table.data.cards'))
    expect(hasCards, 'table.data.cards をカードに変える決めごとがありません').toBe(true)
    const hasLabel = mobile.some(
      (r) => r.selector.includes('td[data-label]') && r.body.includes('attr(data-label)'),
    )
    expect(hasLabel, 'カードに項目名（data-label）を出す決めごとがありません').toBe(true)
  })
})
