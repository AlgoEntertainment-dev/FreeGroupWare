import { describe, expect, it } from 'vitest'
import type { EtransRecord, EtransSearch } from './etrans'
import {
  canPreview, emptyEtransInput, etransExportUrl, etransFileUrl, hasSearch,
  inputFromRecord, retentionText, searchProblem, searchQuery, toRequest, versionText,
} from './etrans'

const empty: EtransSearch = {
  date_from: '', date_to: '', amount_from: '', amount_to: '',
  counterparty: '', doc_type: '', direction: '', doc_no: '', title: '', include_deleted: false,
}

describe('電子取引データの検索の条件', () => {
  it('条件を入れていなければ、絞り込んでいないと分かる', () => {
    expect(hasSearch(empty)).toBe(false)
    expect(hasSearch({ ...empty, counterparty: 'ABC' })).toBe(true)
    expect(hasSearch({ ...empty, include_deleted: true })).toBe(true)
  })

  it('空の条件は送らない', () => {
    expect(searchQuery(empty)).toBe('')
    expect(searchQuery({ ...empty, date_from: '2026-04-01', counterparty: 'ABC商事' }))
      .toBe('?date_from=2026-04-01&counterparty=ABC%E5%95%86%E4%BA%8B')
  })

  it('範囲と組合せを、そのままクエリにする（法令が求める検索）', () => {
    const q = searchQuery({
      ...empty, date_from: '2026-04-01', date_to: '2027-03-31',
      amount_from: '10000', amount_to: '500000', counterparty: 'ABC', doc_type: 'invoice', direction: 'received',
    }, { page: 2, per_page: 50 })
    for (const part of ['date_from=2026-04-01', 'date_to=2027-03-31', 'amount_from=10000', 'amount_to=500000',
      'counterparty=ABC', 'doc_type=invoice', 'direction=received', 'page=2']) {
      expect(q, part).toContain(part)
    }
  })

  it('日付・金額の前後が逆なら、送る前に知らせる', () => {
    expect(searchProblem(empty)).toBe('')
    expect(searchProblem({ ...empty, date_from: '2027-03-31', date_to: '2026-04-01' })).toContain('取引年月日')
    expect(searchProblem({ ...empty, amount_from: '5000', amount_to: '1000' })).toContain('取引金額')
    expect(searchProblem({ ...empty, amount_from: '1000', amount_to: '5000' })).toBe('')
    // 片方だけなら、逆にはならない
    expect(searchProblem({ ...empty, amount_from: '5000' })).toBe('')
  })

  it('削除したものを出す指定は 1 で送る', () => {
    expect(searchQuery({ ...empty, include_deleted: true })).toBe('?include_deleted=1')
  })
})

describe('登録・訂正の入力', () => {
  it('前後の空白を取り、金額は数にし、選んでいない ID は null にする', () => {
    const body = toRequest({
      ...emptyEtransInput(), doc_type: 'invoice', direction: 'received',
      transacted_on: ' 2026-09-16 ', amount: ' 132,000 ', counterparty: '  株式会社ABC商事  ',
      title: ' 9月分 ', note: ' 備考 ', doc_no: ' INV-1 ', customer_id: '', department_id: '3',
    })
    expect(body).toEqual({
      doc_type: 'invoice', direction: 'received', transacted_on: '2026-09-16', amount: 132000,
      counterparty: '株式会社ABC商事', customer_id: null, title: '9月分', note: '備考',
      doc_no: 'INV-1', department_id: 3,
    })
  })

  it('マイナスの金額（返品・値引き）も送れる', () => {
    expect(toRequest({ ...emptyEtransInput(), amount: '-50000' }).amount).toBe(-50000)
  })

  it('数でない金額は 0 にする（サーバーでも確かめる）', () => {
    expect(toRequest({ ...emptyEtransInput(), amount: 'あああ' }).amount).toBe(0)
  })

  it('記録から、訂正の画面の初期値を作る', () => {
    const rec = {
      id: 1, doc_type: 'receipt', doc_type_label: '領収書', direction: 'issued', direction_label: '発行',
      transacted_on: '2026-09-16', amount: 1000, counterparty: 'ABC', customer_id: 7, department_id: 0,
      title: '', current_version: 1, retention_until: '2033-09-16', retention_expired: false,
      deleted: false, registered_at: '', version: 1,
    } as unknown as EtransRecord
    expect(inputFromRecord(rec)).toMatchObject({
      doc_type: 'receipt', direction: 'issued', amount: '1000', customer_id: '7', department_id: '',
    })
  })
})

describe('画面の表示', () => {
  it('版は「第 N 版」', () => {
    expect(versionText(1)).toBe('第 1 版')
    expect(versionText(0)).toBe('－')
  })

  it('保存期間は、過ぎているかが分かる形で出す', () => {
    expect(retentionText('2033-09-16', false)).toBe('2033-09-16 まで')
    expect(retentionText('2033-09-16', true)).toContain('保存期間が過ぎています')
    expect(retentionText('', false)).toBe('－')
  })

  it('画面の中で見られるのは PDF と画像だけ', () => {
    expect(canPreview('application/pdf')).toBe(true)
    expect(canPreview('image/png')).toBe(true)
    expect(canPreview('text/html')).toBe(false)
    expect(canPreview('application/vnd.openxmlformats-officedocument.spreadsheetml.sheet')).toBe(false)
  })

  it('元ファイルの場所は、版と画面表示の指定を付けられる', () => {
    expect(etransFileUrl(12)).toBe('/api/etrans/12/file')
    expect(etransFileUrl(12, 2)).toBe('/api/etrans/12/file?version=2')
    expect(etransFileUrl(12, 2, true)).toBe('/api/etrans/12/file?version=2&inline=1')
  })

  it('一括出力の場所は、条件と「すべての版」「元ファイルを入れる」を持つ', () => {
    const url = etransExportUrl({ ...empty, date_from: '2026-04-01' }, { allVersions: true, withFiles: true })
    expect(url).toContain('/api/etrans/export?')
    expect(url).toContain('date_from=2026-04-01')
    expect(url).toContain('all_versions=1')
    expect(url).not.toContain('files=0')
    const noFiles = etransExportUrl(empty, { allVersions: false, withFiles: false })
    expect(noFiles).toContain('files=0')
    expect(noFiles).not.toContain('all_versions')
  })
})
