/** ホームに置く「よく使う画面」（ショートカット）の API の型。GET/PUT /api/me/shortcuts */

export interface ShortcutScreen {
  key: string
  label: string
  /** 開く画面の場所（/quotes など） */
  path: string
  icon: string
  /** 分類（販売・勤怠・休暇 など） */
  group: string
}

/** ホームに置いてある画面。いまは開けない画面（機能を止めた・権限が外れた）は available が false。 */
export interface PinnedShortcut extends ShortcutScreen {
  available: boolean
  /** 開けない理由 */
  reason?: string
}

/** いま開けるので、ホームに置ける画面。 */
export interface ShortcutChoice extends ShortcutScreen {
  pinned: boolean
}

export interface ShortcutsView {
  /** 置いてあるが、いまは開けないため出していない画面の数（名前はサーバーから送られない。開けるようになると、また出る） */
  hidden?: number
  /** 置いてある画面（置いた順） */
  items: PinnedShortcut[]
  /** いま置ける画面（分類ごとの順） */
  catalog: ShortcutChoice[]
  /** 置ける数の上限 */
  max: number
}
