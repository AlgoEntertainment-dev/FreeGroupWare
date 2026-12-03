import { describe, expect, it } from 'vitest'
import type { ShortcutsView } from '../api/shortcuts'
import { groupScreens, moveKey, selectionRows, toggleKey } from './shortcutList'

const view: ShortcutsView = {
  items: [
    { key: 'quotes', label: '見積', path: '/quotes', icon: '📄', group: '販売', available: true },
    { key: 'claims', label: 'クレーム', path: '/claims', icon: '📣', group: 'ものづくり・管理', available: false, reason: '開く権限がないため、いまは開けません。' },
  ],
  catalog: [
    { key: 'customers', label: 'お客様', path: '/customers', icon: '🤝', group: '販売', pinned: false },
    { key: 'quotes', label: '見積', path: '/quotes', icon: '📄', group: '販売', pinned: true },
    { key: 'leave', label: '休暇', path: '/leave', icon: '🌴', group: '勤怠・休暇', pinned: false },
    { key: 'orders', label: '受注', path: '/orders', icon: '📦', group: '販売', pinned: false },
  ],
  max: 12,
}

describe('ホームに置く画面の並べ替え', () => {
  it('上へ・下へで入れ替える。端では動かさない', () => {
    expect(moveKey(['a', 'b', 'c'], 1, -1)).toEqual(['b', 'a', 'c'])
    expect(moveKey(['a', 'b', 'c'], 1, 1)).toEqual(['a', 'c', 'b'])
    expect(moveKey(['a', 'b', 'c'], 0, -1)).toEqual(['a', 'b', 'c'])
    expect(moveKey(['a', 'b', 'c'], 2, 1)).toEqual(['a', 'b', 'c'])
    expect(moveKey([], 0, 1)).toEqual([])
  })

  it('置くと最後に並び、外すと並びから消える。上限を超えては置けない', () => {
    expect(toggleKey(['a'], 'b', 12)).toEqual({ keys: ['a', 'b'], full: false })
    expect(toggleKey(['a', 'b'], 'a', 12)).toEqual({ keys: ['b'], full: false })
    expect(toggleKey(['a', 'b'], 'c', 2)).toEqual({ keys: ['a', 'b'], full: true })
    // 上限でも外すことはできる
    expect(toggleKey(['a', 'b'], 'b', 2)).toEqual({ keys: ['a'], full: false })
  })

  it('置ける画面は分類ごとに、渡した順のまままとめる', () => {
    const groups = groupScreens(view.catalog)
    expect(groups.map((g) => g.group)).toEqual(['販売', '勤怠・休暇'])
    expect(groups[0]?.items.map((i) => i.key)).toEqual(['customers', 'quotes', 'orders'])
  })

  it('選んでいる画面は並び順どおりに出し、いまは開けない画面も理由つきで残す', () => {
    const rows = selectionRows(['claims', 'orders', 'quotes', 'unknown'], view)
    expect(rows.map((r) => r.key)).toEqual(['claims', 'orders', 'quotes'])
    expect(rows[0]).toMatchObject({ available: false, reason: '開く権限がないため、いまは開けません。' })
    expect(rows[1]).toMatchObject({ label: '受注', available: true })
  })
})
