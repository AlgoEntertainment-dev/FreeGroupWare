/**
 * ヘルプの型と、項目のファイル（help/topics/*.ts）で使う小さな道具。
 * 項目はまとまりごとのファイルに分けて書き、helpContent.ts が 1 つにまとめる（何人かで同時に書いても重ならないように）。
 */
import type { AccessNeed, NavAccess } from '../components/navMenu'

export type HelpSectionKey = 'start' | 'admin' | 'work' | 'flows' | 'trouble' | 'install' | 'remote' | 'mobile'
/** 要るもの（配列なら、どれか 1 つを満たせばよい） */
export type HelpNeed = AccessNeed | AccessNeed[]

export interface HelpLink {
  to: string
  label: string
  /** 開くのに要るもの（省略すれば、行き先の画面から決める。設定の画面では必ず書く） */
  need?: AccessNeed
  /** 開けない人に出す文（省略すれば、何も出さない） */
  otherwise?: string
}

export interface HelpStep {
  text: string
  link?: HelpLink
  /** この手順を出すのに要るもの（使えない人には出さない） */
  need?: HelpNeed
}

/** 入力する項目の意味と例（画面の項目名のとおりに書く）。 */
export interface HelpField {
  name: string
  meaning: string
  example?: string
  need?: HelpNeed
}

export interface HelpTopic {
  id: string
  section: HelpSectionKey
  title: string
  /** 何ができるか（何のための操作か） */
  purpose: string
  /** この項目を出すのに要るもの（使えない人には、項目ごと出さない） */
  need?: HelpNeed
  /** 事前に必要な設定と権限 */
  prereq?: HelpStep[]
  /** 手順（どのメニューから開くか・何を入れるか・何を押すか・終わるとどうなるか） */
  steps: HelpStep[]
  /** 入力する項目の意味と具体例 */
  fields?: HelpField[]
  /** 関係する伝票・在庫・金額・お知らせなどへの影響 */
  effects?: HelpStep[]
  /** 間違えたときの直し方・取り消し方 */
  fixes?: HelpStep[]
  /** できないときの理由と対処 */
  cannot?: HelpStep[]
  /** 次にどこを開くか */
  next: HelpStep[]
  /** 補足 */
  notes?: HelpStep[]
  /** 探すときに使われそうな言葉（画面名・ボタン名のほか、「タイムカード」「有給」のような、ふだんの言い方） */
  keywords?: string[]
}

export interface HelpSection {
  key: HelpSectionKey
  title: string
  lead: string
  /** 項目を 1 つも見られない人に出す文 */
  emptyNote: string
}

export interface HelpContext {
  access: NavAccess
}

/** 開けない人への案内 */
export const ADMIN_ASK = '（管理者に依頼してください）'

/** 機能（モジュール）と権限の組み合わせ */
export const need = (module: string, permission: string): AccessNeed => ({ module, permission })
