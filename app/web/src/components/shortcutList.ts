/** ホームに置く画面を選ぶダイアログの決まり（並べ替え・置く／外す・分類ごとのまとめ）。 */
import type { ShortcutScreen, ShortcutsView } from '../api/shortcuts'

/** 並びの index 番目を delta（-1: 上へ・1: 下へ）動かす。端で動かせないときは、そのまま返す。 */
export function moveKey(keys: string[], index: number, delta: -1 | 1): string[] {
  const j = index + delta
  if (index < 0 || index >= keys.length || j < 0 || j >= keys.length) return keys
  const next = [...keys]
  const a = next[index] as string
  next[index] = next[j] as string
  next[j] = a
  return next
}

/** 置く（最後に足す）・外す。上限を超えて置こうとしたときは変えずに full を返す。 */
export function toggleKey(keys: string[], key: string, max: number): { keys: string[]; full: boolean } {
  if (keys.includes(key)) return { keys: keys.filter((k) => k !== key), full: false }
  if (keys.length >= max) return { keys, full: true }
  return { keys: [...keys, key], full: false }
}

/** 分類ごとにまとめる（分類の順・分類の中の順は、渡した順のまま）。 */
export function groupScreens<T extends ShortcutScreen>(list: T[]): { group: string; items: T[] }[] {
  const out: { group: string; items: T[] }[] = []
  for (const s of list) {
    let g = out.find((x) => x.group === s.group)
    if (!g) {
      g = { group: s.group, items: [] }
      out.push(g)
    }
    g.items.push(s)
  }
  return out
}

export interface SelectionRow extends ShortcutScreen {
  available: boolean
  reason?: string
}

/**
 * 選んでいる画面（並び順どおり）を表示用の行にする。
 * いまは開けない画面（置いてあったもの）は、理由つきで残す（外すかどうかは利用者が決める）。
 */
export function selectionRows(keys: string[], view: ShortcutsView): SelectionRow[] {
  const rows: SelectionRow[] = []
  for (const key of keys) {
    const pinned = view.items.find((i) => i.key === key)
    if (pinned) {
      rows.push(pinned)
      continue
    }
    const choice = view.catalog.find((c) => c.key === key)
    if (choice) rows.push({ key: choice.key, label: choice.label, path: choice.path, icon: choice.icon, group: choice.group, available: true })
  }
  return rows
}
