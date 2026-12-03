import { describe, expect, it } from 'vitest'
import {
  applyListPatch, ariaSort, describeSort, nextSort, readSort, sortActionText, sortMark, sortParams, sortUrlParams,
} from './listSort'
import type { SortDefs } from './listSort'

const defs: SortDefs = {
  quote_no: { label: '見積番号', kind: 'code' },
  quoted_on: { label: '見積日', kind: 'date' },
  customer: { label: 'お客様', kind: 'text' },
  total: { label: '合計（税込）', kind: 'number' },
  severity: { label: '重さ', kind: 'text', words: { asc: '軽い順', desc: '重い順' } },
}

describe('一覧の並べ替え（見出し）', () => {
  it('URL の sort・order を読む。並べ替えられない項目は「指定なし」にする（送らない）', () => {
    expect(readSort('quoted_on', 'desc', defs)).toEqual({ key: 'quoted_on', dir: 'desc' })
    expect(readSort('quoted_on', '', defs)).toEqual({ key: 'quoted_on', dir: 'asc' })
    expect(readSort('quoted_on', 'up', defs)).toEqual({ key: 'quoted_on', dir: 'asc' })
    expect(readSort('', 'desc', defs)).toBeNull()
    expect(readSort('password_hash', 'asc', defs)).toBeNull()
    expect(readSort('toString', 'asc', defs)).toBeNull()
  })

  it('同じ見出しを押すと向きが逆に、別の見出しを押すと小さい順（昇順）から', () => {
    expect(nextSort(null, 'total')).toEqual({ key: 'total', dir: 'asc' })
    expect(nextSort({ key: 'total', dir: 'asc' }, 'total')).toEqual({ key: 'total', dir: 'desc' })
    expect(nextSort({ key: 'total', dir: 'desc' }, 'total')).toEqual({ key: 'total', dir: 'asc' })
    expect(nextSort({ key: 'total', dir: 'desc' }, 'quoted_on')).toEqual({ key: 'quoted_on', dir: 'asc' })
  })

  it('aria-sort と印（▲▼）は並べ替えている見出しだけ', () => {
    const s = { key: 'quoted_on', dir: 'desc' as const }
    expect(ariaSort(s, 'quoted_on')).toBe('descending')
    expect(ariaSort({ key: 'quoted_on', dir: 'asc' }, 'quoted_on')).toBe('ascending')
    expect(ariaSort(s, 'total')).toBe('none')
    expect(ariaSort(null, 'total')).toBe('none')
    expect(sortMark(s, 'quoted_on')).toBe('▼')
    expect(sortMark({ key: 'total', dir: 'asc' }, 'total')).toBe('▲')
    expect(sortMark(s, 'total')).toBe('')
  })

  it('並び順を言葉でも示す（項目の種類ごとの言葉・決まった順の項目は専用の言葉）', () => {
    expect(describeSort({ key: 'quoted_on', dir: 'desc' }, defs)).toBe('「見積日」の遅い順に並べています。')
    expect(describeSort({ key: 'total', dir: 'asc' }, defs)).toBe('「合計（税込）」の小さい順に並べています。')
    expect(describeSort({ key: 'quote_no', dir: 'desc' }, defs)).toBe('「見積番号」の番号の大きい順に並べています。')
    expect(describeSort({ key: 'customer', dir: 'asc' }, defs)).toBe('「お客様」のあいうえお順に並べています。')
    expect(describeSort({ key: 'severity', dir: 'desc' }, defs)).toBe('「重さ」の重い順に並べています。')
    expect(describeSort(null, defs)).toBe('')
    expect(sortActionText(null, 'quoted_on', defs)).toBe('押すと「見積日」の早い順に並べ替えます')
    expect(sortActionText({ key: 'quoted_on', dir: 'asc' }, 'quoted_on', defs)).toBe('押すと「見積日」の遅い順に並べ替えます')
  })

  it('URL・API に付ける値（指定なしなら URL から消す）', () => {
    expect(sortParams({ key: 'total', dir: 'desc' })).toEqual({ sort: 'total', order: 'desc' })
    expect(sortParams(null)).toEqual({ sort: undefined, order: undefined })
  })

  it('1 つの画面に並べ替えられる表が複数あるときは、URL の名前に前置きを付けて分ける', () => {
    expect(sortUrlParams('m_', { key: 'quantity', dir: 'desc' })).toEqual({ m_sort: 'quantity', m_order: 'desc' })
    expect(sortUrlParams('', { key: 'total', dir: 'asc' })).toEqual({ sort: 'total', order: 'asc' })
    expect(sortUrlParams('m_', null)).toEqual({ m_sort: undefined, m_order: undefined })
    // ほかの表の並べ替え（sort）・タブはそのまま
    const next = applyListPatch(new URLSearchParams('tab=materials&sort=item'), sortUrlParams('m_', { key: 'quantity', dir: 'asc' }))
    expect(next.toString()).toBe('tab=materials&sort=item&m_sort=quantity&m_order=asc')
    expect(applyListPatch(next, sortUrlParams('m_', null)).toString()).toBe('tab=materials&sort=item')
  })
})

describe('一覧の条件（URL）', () => {
  it('並べ替えを変えると、ほかの条件はそのままで 1 ページ目に戻る', () => {
    const cur = new URLSearchParams('q=%E5%B1%B1%E7%94%B0&status=draft&page=3')
    const next = applyListPatch(cur, sortParams(nextSort(null, 'quoted_on')))
    expect(next.get('sort')).toBe('quoted_on')
    expect(next.get('order')).toBe('asc')
    expect(next.get('q')).toBe('山田')
    expect(next.get('status')).toBe('draft')
    expect(next.has('page')).toBe(false)
    // 元の条件は変えない
    expect(cur.get('page')).toBe('3')
  })

  it('並び順を元に戻すと sort・order が URL から消える', () => {
    const next = applyListPatch(new URLSearchParams('sort=total&order=desc&q=A'), sortParams(null))
    expect(next.toString()).toBe('q=A')
  })

  it('ページ送りでは並べ替えと条件を残す。1 ページ目は URL に書かない', () => {
    const cur = new URLSearchParams('sort=total&order=desc&q=A')
    expect(applyListPatch(cur, { page: 2 }).toString()).toBe('sort=total&order=desc&q=A&page=2')
    expect(applyListPatch(new URLSearchParams('sort=total&page=2'), { page: 1 }).toString()).toBe('sort=total')
  })

  it('空の値・false は条件から消す', () => {
    const next = applyListPatch(new URLSearchParams('q=A&all=1'), { q: '', all: false, status: 'open' })
    expect(next.toString()).toBe('status=open')
  })
})
