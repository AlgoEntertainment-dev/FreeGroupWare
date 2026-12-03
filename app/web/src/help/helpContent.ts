/**
 * ヘルプの中身（まとまりと項目）と、見る人に合わせて選ぶ処理。
 *
 * - 手順は、実際の画面の名前・ボタンの文字のとおりに書く（画面を変えたら、ここも直す。リンクの行き先は試験で確かめる）
 * - 見る人が使えない機能（会社で使っていない・権限が無い）の手順は、本人向けの手順に並べない
 * - 管理者だけが開ける設定の画面へのリンクは、開けない人には出さず、「管理者に依頼してください」と案内する
 * - 「何ができるか」（purpose）・「事前に要ること」（prereq）・「手順」（steps）・「入力する項目」（fields）・「ほかへの影響」（effects）・
 *   「間違えたとき」（fixes）・「できないとき」（cannot）・「次にどこを開くか」（next）を平易な日本語で書く
 * - 項目はまとまりごとに help/topics/*.ts に書き、ここでまとめる（何人かで同時に書いても重ならないように）
 * - 画面の出し分けにだけ使う。アクセス制御はサーバーで行う
 */
import { decideAccess, needForPath } from '../components/navMenu'
import type { HelpContext, HelpField, HelpLink, HelpNeed, HelpSection, HelpSectionKey, HelpStep, HelpTopic } from './helpTypes'
import { START_TOPICS } from './topics/start'
import { ADMIN_TOPICS } from './topics/admin'
import { WORK_TOPICS } from './topics/work'
import { FLOW_TOPICS } from './topics/flows'
import { TROUBLE_TOPICS } from './topics/trouble'
import { INSTALL_TOPICS } from './topics/install'
import { REMOTE_TOPICS } from './topics/remote'
import { MOBILE_TOPICS } from './topics/mobile'
import { SEARCH_TOPICS } from './topics/search'
import { DELETION_TOPICS } from './topics/deletion'

export type { HelpContext, HelpField, HelpLink, HelpNeed, HelpSection, HelpSectionKey, HelpStep, HelpTopic } from './helpTypes'

export const HELP_SECTIONS: HelpSection[] = [
  {
    key: 'start', title: '使い始めの手引き',
    lead: 'はじめて使う方は、上から順に読んでください。ログインから、ふだんの確かめ方までを短くまとめています。',
    emptyNote: '',
  },
  {
    key: 'admin', title: '管理者の初期設定',
    lead: '会社で使い始めるときに、管理者が一度行う設定です。上から順に進めると、社員が使い始められます。',
    emptyNote: '会社の設定（会社情報・使う機能・ユーザー・承認する人など）は、管理者が行います。設定を変えたいときは、管理者に依頼してください。',
  },
  {
    key: 'work', title: '全機能の操作方法',
    lead: '機能ごとの、ふだんの操作の手順です。あなたが使える機能だけを出しています。',
    emptyNote: 'いま使える機能の手順はありません。使いたい機能があるときは、管理者に依頼してください。',
  },
  {
    key: 'flows', title: '複数の機能をまたぐ業務の流れ',
    lead: '見積から入金まで、打刻から月の締めまでのように、いくつかの画面をまたぐ流れを順に説明します。',
    emptyNote: 'いま使える機能をまたぐ流れはありません。',
  },
  {
    key: 'trouble', title: '困ったとき',
    lead: 'うまくいかないときの確かめ方です。',
    emptyNote: '',
  },
  {
    key: 'install', title: 'インストール・更新・親機の移行・バックアップと復元',
    lead: '親機にアプリを入れる・新しい版にする・親機を入れ替える・データを戻すときの手順です。多くは管理者が行います。',
    emptyNote: 'インストール・更新・復元は、管理者が行います。',
  },
  {
    key: 'remote', title: '社外・別拠点から使う',
    lead: '会社の VPN を通して、社外・別の事務所から親機を使うときの、管理者の準備と社員の使い方です。',
    emptyNote: '社外・別拠点から使うのは、会社が VPN を用意したときだけです。',
  },
  {
    key: 'mobile', title: 'スマートフォンから使う',
    lead: 'スマートフォン・タブレットのブラウザから使うときの、つなぎ方と安全のための注意です。',
    emptyNote: '',
  },
]

// 横断検索の項目（SEARCH_TOPICS）は、まとまりごとに、そのまとまりの最後に並ぶ（使い始めの手引き・困ったとき）
export const HELP_TOPICS: HelpTopic[] = [
  ...START_TOPICS, ...ADMIN_TOPICS, ...WORK_TOPICS, ...FLOW_TOPICS, ...TROUBLE_TOPICS, ...INSTALL_TOPICS,
  ...REMOTE_TOPICS, ...MOBILE_TOPICS, ...SEARCH_TOPICS, ...DELETION_TOPICS,
]

// ---------------------------------------------------------------------------
// 見る人に合わせて選ぶ
// ---------------------------------------------------------------------------

function allowed(ctx: HelpContext, n: HelpNeed | undefined): boolean {
  if (!n) return true
  const list = Array.isArray(n) ? n : [n]
  return list.some((x) => decideAccess(ctx.access, x) === 'ok')
}

export function topicById(id: string): HelpTopic | undefined {
  return HELP_TOPICS.find((t) => t.id === id)
}

/** 見る人に、この項目を出すか（会社で使っていない・権限が無い機能の手順は出さない）。 */
export function topicVisible(ctx: HelpContext, t: HelpTopic): boolean {
  return allowed(ctx, t.need)
}

/** まとまりの中の、見る人に出す項目（並び順のまま）。 */
export function sectionTopics(ctx: HelpContext, section: HelpSectionKey): HelpTopic[] {
  return HELP_TOPICS.filter((t) => t.section === section && topicVisible(ctx, t))
}

/** 見る人に出す手順だけ（使えない機能の手順は出さない）。 */
export function stepsFor(ctx: HelpContext, steps: HelpStep[]): HelpStep[] {
  return steps.filter((s) => allowed(ctx, s.need))
}

/** 見る人に出す入力の項目だけ。 */
export function fieldsFor(ctx: HelpContext, fields: HelpField[]): HelpField[] {
  return fields.filter((f) => allowed(ctx, f.need))
}

/** 同じまとまりの、前と次の項目（見る人に出すものの中で）。 */
export function topicNeighbors(ctx: HelpContext, t: HelpTopic): { prev?: HelpTopic; next?: HelpTopic } {
  const list = sectionTopics(ctx, t.section)
  const i = list.findIndex((x) => x.id === t.id)
  return { prev: i > 0 ? list[i - 1] : undefined, next: i >= 0 && i < list.length - 1 ? list[i + 1] : undefined }
}

export type HelpLinkView =
  | { kind: 'link'; to: string; label: string }
  | { kind: 'text'; text: string }
  | { kind: 'none' }

/**
 * リンクの出し方。本人が開ける画面ならリンクにし、開けない画面（管理者だけの設定など）ならリンクを出さずに、
 * 用意された文（「管理者に依頼してください」など）だけを出す。
 */
export function helpLinkView(ctx: HelpContext, link: HelpLink): HelpLinkView {
  const hidden = (): HelpLinkView => (link.otherwise ? { kind: 'text', text: link.otherwise } : { kind: 'none' })
  if (link.to === '/help' || link.to.startsWith('/help/')) {
    const id = link.to.slice('/help/'.length).split(/[?#]/)[0] ?? ''
    const t = topicById(id)
    if (t && !topicVisible(ctx, t)) return hidden()
    return { kind: 'link', to: link.to, label: link.label }
  }
  if (decideAccess(ctx.access, link.need ?? needForPath(link.to)) !== 'ok') return hidden()
  return { kind: 'link', to: link.to, label: link.label }
}
