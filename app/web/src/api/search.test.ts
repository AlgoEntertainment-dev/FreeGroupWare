import { describe, expect, it } from 'vitest'
// 画面のソースをそのまま読み、強調に HTML の差し込みを使っていないこと・探す言葉を URL に載せないことを確かめる
import pageSource from '../pages/search/SearchPage.tsx?raw'
import headerSource from '../components/HeaderSearch.tsx?raw'
import {
  EMPTY_FORM, TRASH_PAGE, activeFilterCount, availableFacets, buildRequest, canIncludeDeleted, checkQuery, countLabel, formFromState,
  formProblems, ignoredNotice, includeDeletedLabel, indexNotice, pageCount, parseAmount, readyToSearch, resultLink, safeResultLink,
  secondsText, segmentsOf, splitTerms, statusChoices, toggleKind, unreadLabel,
} from './search'
import type { SearchMeta } from './search'

const meta: SearchMeta = {
  kinds: [
    {
      kind: 'quote', label: '見積', statuses: [{ code: 'draft', label: '下書き' }],
      facets: ['department', 'staff', 'date', 'status', 'amount', 'number', 'attachment', 'creator'], soft_delete: true, unread: false,
    },
    { kind: 'notification', label: 'お知らせ', statuses: null, facets: ['date'], soft_delete: false, unread: true },
    { kind: 'room', label: '会議室', statuses: null, facets: null, soft_delete: true, unread: false },
  ],
  index: { state: 'ready', percent: 100 }, can_include_deleted: false, max_query_length: 200, max_terms: 8, min_term_length: 2,
}

describe('結果のリンク', () => {
  it('削除済みは、ごみ箱の画面へのリンクだけを使う（ほかのリンクが来ても使わない）', () => {
    expect(resultLink({ deleted: false, link: '/quotes/1' })).toBe('/quotes/1')
    expect(resultLink({ deleted: true, link: TRASH_PAGE })).toBe('/settings/trash')
    expect(resultLink({ deleted: true, link: '/quotes/1' })).toBeNull()
    expect(resultLink({ deleted: true, link: '' })).toBeNull()
    expect(resultLink({ deleted: false, link: '//evil.example/x' })).toBeNull()
  })
})

describe('探す言葉の決まり', () => {
  it('空・長すぎる・多すぎる・1 文字だけは、送る前に知らせる', () => {
    expect(checkQuery('   ')).toContain('入れてください')
    expect(checkQuery('あ'.repeat(201))).toContain('200 文字')
    expect(checkQuery('あ'.repeat(200))).toBeNull()
    expect(checkQuery('aa bb cc dd ee ff gg hh ii')).toContain('8 個')
    expect(checkQuery('aa bb cc dd ee ff gg hh')).toBeNull()
    expect(checkQuery('a の')).toContain('2 文字以上')
    expect(checkQuery('見積 の')).toBeNull()
  })

  it('全角の空白でも区切り、サロゲートペアの文字は 1 文字と数える', () => {
    expect(splitTerms('アルミ　部品  ねじ ')).toEqual(['アルミ', '部品', 'ねじ'])
    expect(checkQuery('𠮷'.repeat(200))).toBeNull()
    expect(checkQuery('𠮷'.repeat(201))).toContain('200 文字')
    expect(checkQuery('𠮷')).toContain('2 文字以上')
  })
})

describe('送る内容', () => {
  it('空の条件は送らず、金額はカンマ・全角・「円」付きでも数にする', () => {
    const req = buildRequest({ ...EMPTY_FORM, q: ' アルミ ', amountMin: '１２，０００', dateFrom: '2026-09-01', number: ' Q-9 ' }, 7)
    expect(req).toEqual({ q: 'アルミ', filters: { amount_min: 12000, date_from: '2026-09-01', number: 'Q-9' } })
    expect(buildRequest({ ...EMPTY_FORM, q: 'ねじ' }, 7)).toEqual({ q: 'ねじ' })
  })

  it('種類・ページ・部署・担当者・自分が作成したもの', () => {
    const form = { ...EMPTY_FORM, q: 'ねじ', kinds: ['quote'], mine: true, departmentId: '3', staffId: 5, hasAttachment: true, unread: true }
    expect(buildRequest(form, 7, { page: 2, perPage: 20 })).toEqual({
      q: 'ねじ', kinds: ['quote'], page: 2, per_page: 20,
      filters: { creator_user_id: 7, department_id: 3, staff_employee_id: 5, has_attachment: true, unread: true },
    })
    // ログインしている人が分からなければ「自分が作成した」は送らない
    expect(buildRequest(form, null).filters?.creator_user_id).toBeUndefined()
  })

  it('種類ごとのページ送りは、その種類だけを送る（1 ページ目は page を送らない）', () => {
    const form = { ...EMPTY_FORM, q: 'ねじ', kinds: ['quote', 'room'] }
    expect(buildRequest(form, null, { kinds: ['room'], page: 3, perPage: 5 })).toEqual({ q: 'ねじ', kinds: ['room'], page: 3, per_page: 5 })
    expect(buildRequest(form, null, { kinds: ['room'], page: 1 }).page).toBeUndefined()
  })

  it('読めない金額・逆の範囲は、送る前に知らせる', () => {
    expect(parseAmount('')).toBeUndefined()
    expect(parseAmount('12,000円')).toBe(12000)
    expect(parseAmount('¥500')).toBe(500)
    expect(parseAmount('abc')).toBeNull()
    expect(parseAmount('-5')).toBeNull()
    expect(formProblems({ ...EMPTY_FORM, amountMin: 'x' }).amountMin).toBeTruthy()
    expect(formProblems({ ...EMPTY_FORM, amountMin: '500', amountMax: '100' }).amountMax).toBeTruthy()
    expect(formProblems({ ...EMPTY_FORM, dateFrom: '2026-09-10', dateTo: '2026-09-01' }).dateTo).toBeTruthy()
    expect(formProblems({ ...EMPTY_FORM, dateFrom: '2026-09-01', dateTo: '2026-09-01' })).toEqual({})
    expect(readyToSearch({ ...EMPTY_FORM, q: 'ねじ', amountMin: 'x' })).toBe(false)
    expect(readyToSearch({ ...EMPTY_FORM, q: 'ねじ' })).toBe(true)
  })

  it('入れている絞り込みを数え、種類の選択を入れ替える', () => {
    expect(activeFilterCount(EMPTY_FORM)).toBe(0)
    expect(activeFilterCount({ ...EMPTY_FORM, kinds: ['quote'], mine: true, amountMax: '10' })).toBe(3)
    expect(toggleKind(['quote'], 'room')).toEqual(['quote', 'room'])
    expect(toggleKind(['quote', 'room'], 'quote')).toEqual(['room'])
  })
})

describe('画面の state からの入力', () => {
  it('ヘッダーの検索欄からの言葉・戻ったときの条件を受け取り、知らない形は捨てる', () => {
    expect(formFromState({ q: 'アルミ', at: 1 })).toEqual({ ...EMPTY_FORM, q: 'アルミ' })
    const form = { ...EMPTY_FORM, q: 'ねじ', kinds: ['quote', 3], staffId: 4, mine: 'yes' }
    expect(formFromState({ form })).toEqual({ ...EMPTY_FORM, q: 'ねじ', kinds: ['quote'], staffId: 4 })
    expect(formFromState(null)).toEqual(EMPTY_FORM)
    expect(formFromState('x')).toEqual(EMPTY_FORM)
  })
})

describe('件数とページ', () => {
  it('上限に届いた種類は「2万件以上」', () => {
    expect(countLabel({ total: 20000, capped: true })).toBe('2万件以上')
    expect(countLabel({ total: 20000, capped: false })).toBe('20,000件')
    expect(countLabel({ total: 3, capped: false })).toBe('3件')
  })

  it('ページの数（1000 ページまで）', () => {
    expect(pageCount(0, 5)).toBe(1)
    expect(pageCount(11, 5)).toBe(3)
    expect(pageCount(20000, 5)).toBe(1000)
  })
})

describe('絞り込みの出し分け', () => {
  it('選んだ種類で使える絞り込みだけを出す（選んでいなければ、すべての種類から）', () => {
    expect(availableFacets(meta, ['room']).size).toBe(0)
    expect([...availableFacets(meta, ['notification'])].sort()).toEqual(['date', 'unread'])
    expect(availableFacets(meta, []).has('amount')).toBe(true)
    expect(availableFacets(undefined, []).size).toBe(0)
  })

  it('状態は、種類を 1 つだけ選んだときだけ', () => {
    expect(statusChoices(meta, ['quote'])).toEqual([{ code: 'draft', label: '下書き' }])
    expect(statusChoices(meta, ['quote', 'room'])).toEqual([])
    expect(statusChoices(meta, [])).toEqual([])
  })

  it('「削除済みを含む」は、ごみ箱の中身を見られる人で、削除のある種類を探すときだけ', () => {
    expect(canIncludeDeleted(meta, [])).toBe(false)
    const can = { ...meta, can_include_deleted: true }
    expect(canIncludeDeleted(can, [])).toBe(true)
    expect(canIncludeDeleted(can, ['notification'])).toBe(false)
    expect(canIncludeDeleted(can, ['room'])).toBe(true)
  })

  it('社内メールは本人のごみ箱なので、ごみ箱の中身を見る権限が無くても「削除済みを含む」を出す', () => {
    const mail = {
      kind: 'mail_message', label: '社内メール', statuses: null, facets: ['date', 'unread'], soft_delete: false, own_trash: true, unread: true,
    }
    const withMail: SearchMeta = { ...meta, kinds: [...meta.kinds, mail] }
    expect(canIncludeDeleted(withMail, [])).toBe(true)
    expect(canIncludeDeleted(withMail, ['mail_message'])).toBe(true)
    expect(canIncludeDeleted(withMail, ['room'])).toBe(false)
    expect(includeDeletedLabel(withMail, ['mail_message'])).toBe('削除済みを含む（社内メールは自分のごみ箱の分だけ）')
    expect(includeDeletedLabel({ ...withMail, can_include_deleted: true }, ['room'])).toBe('削除済みを含む')
    expect(unreadLabel(withMail, [])).toBe('未読だけ（お知らせ・社内メール）')
    expect(unreadLabel(withMail, ['mail_message'])).toBe('未読だけ（社内メール）')
    expect(unreadLabel(undefined, [])).toBe('未読だけ')
  })
})

describe('結果の見せ方', () => {
  it('行き先は、アプリの中の画面だけ', () => {
    expect(safeResultLink('/quotes/3')).toBe('/quotes/3')
    expect(safeResultLink('//evil.example/x')).toBeNull()
    expect(safeResultLink('https://evil.example/')).toBeNull()
    expect(safeResultLink('javascript:alert(1)')).toBeNull()
    expect(safeResultLink('/a\\b')).toBeNull()
    expect(safeResultLink('/a\nb')).toBeNull()
    expect(safeResultLink('')).toBeNull()
    expect(safeResultLink(null)).toBeNull()
  })

  it('強調の区切りは、そのまま文字として並べる（HTML を解釈しない）', () => {
    expect(segmentsOf([{ text: '<b>' }, { text: 'アルミ', hit: true }, { text: '' }], '件名')).toEqual([
      { text: '<b>' }, { text: 'アルミ', hit: true },
    ])
    expect(segmentsOf(null, '件名')).toEqual([{ text: '件名' }])
    expect(segmentsOf([], '')).toEqual([])
  })

  it('索引の作り直し中と、使わなかった 1 文字の言葉を知らせる', () => {
    expect(indexNotice({ state: 'ready', percent: 100 })).toBeNull()
    expect(indexNotice({ state: 'rebuilding', percent: 40 })).toContain('40%')
    expect(indexNotice({ state: 'unavailable', percent: 0 })).toContain('使えません')
    expect(ignoredNotice(['の', 'a'])).toBe('「の」「a」は 1 文字のため、探す言葉に使っていません。')
    expect(ignoredNotice(null)).toBeNull()
  })

  it('かかった時間', () => {
    expect(secondsText(5)).toBe('5 秒')
    expect(secondsText(120)).toBe('2 分')
    expect(secondsText(125)).toBe('2 分 5 秒')
  })
})

describe('画面のつくり', () => {
  it('強調に HTML の差し込みを使わず、入力の候補を出さず、探す言葉を URL に載せない', () => {
    for (const src of [pageSource, headerSource]) {
      expect(src).not.toContain('dangerouslySetInnerHTML')
      expect(src).not.toContain('innerHTML')
      expect(src).toContain('autoComplete="off"')
      expect(src).not.toMatch(/[?&]q=/)
      expect(src).not.toContain('useSearchParams')
    }
  })
})
