import { describe, expect, it } from 'vitest'
import { deadlineInputs } from './deadlineInputs'

describe('期限の日付を入れる画面の案内', () => {
  it('見る人が見られる種類だけを、知らせ方の設定と同じ順に出す', () => {
    const got = deadlineInputs({ process_end: '工程の終了予定', vehicle_inspection: '車両の車検', order_due: '受注の納期' })
    expect(got.map((g) => g.code)).toEqual(['vehicle_inspection', 'order_due', 'process_end'])
    expect(got[0]).toEqual({ code: 'vehicle_inspection', to: '/vehicles', text: '車両の「車検の期限」' })
    expect(got[2]).toEqual({ code: 'process_end', to: '/process', text: '工程の「予定の終了日」' })
  })

  it('ここに無い種類は表示名だけ（リンクにしない）。見られる種類が無ければ何も出さない', () => {
    expect(deadlineInputs({ custom_x: 'ほかの機能の通知', order_due: '受注の納期' })).toEqual([
      { code: 'order_due', to: '/orders', text: '受注の「納期」' },
      { code: 'custom_x', to: '', text: 'ほかの機能の通知' },
    ])
    expect(deadlineInputs({})).toEqual([])
    expect(deadlineInputs(undefined)).toEqual([])
  })
})
