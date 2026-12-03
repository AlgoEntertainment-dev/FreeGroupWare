import { describe, expect, it } from 'vitest'
// 画面の行き先の一覧（App.tsx の Route）を、ソースのまま読む（リンクの行き先が実際にある画面かを確かめる）
import appSource from '../App.tsx?raw'
import { HELP_SECTIONS, HELP_TOPICS, helpLinkView, sectionTopics, stepsFor, topicVisible } from './helpContent'
import type { HelpContext, HelpStep } from './helpContent'

/** 権限（権限 → 範囲）と、会社で使う機能から、見る人を作る。 */
function ctxOf(perms: Record<string, string>, modules: string[]): HelpContext {
  const on = new Set(modules)
  return {
    access: { can: (p) => p in perms, hasModule: (m) => on.has(m), scopeOf: (p) => perms[p] },
  }
}

/** だれでも持っている基本の権限 */
const BASIC = {
  'core.dashboard:read': 'self', 'notification.item:read': 'self', 'approval.request:read': 'self',
  'approval.request:submit': 'self', 'approval.request:withdraw': 'self', 'core.company:read': 'all', 'core.department:read': 'all',
}

const everything: HelpContext = { access: { can: () => true, hasModule: () => true, scopeOf: () => 'all' } }

const allSteps = (t: (typeof HELP_TOPICS)[number]): HelpStep[] => [
  ...t.steps, ...t.next, ...(t.notes ?? []), ...(t.prereq ?? []), ...(t.effects ?? []), ...(t.fixes ?? []), ...(t.cannot ?? []),
]

describe('ヘルプの中身', () => {
  it('まとまりが、決まった名前と順番で並ぶ', () => {
    expect(HELP_SECTIONS.map((s) => s.title)).toEqual([
      '使い始めの手引き', '管理者の初期設定', '全機能の操作方法', '複数の機能をまたぐ業務の流れ', '困ったとき',
      'インストール・更新・親機の移行・バックアップと復元', '社外・別拠点から使う',
      'スマートフォンから使う',
    ])
    for (const s of HELP_SECTIONS) {
      expect(HELP_TOPICS.some((t) => t.section === s.key)).toBe(true)
    }
  })

  it('項目は重ならず、どれも「何のための操作か」「手順」「次に開く画面」を持つ（短い手順に分ける）', () => {
    const ids = HELP_TOPICS.map((t) => t.id)
    expect(new Set(ids).size).toBe(ids.length)
    for (const t of HELP_TOPICS) {
      expect(t.purpose.length, t.id).toBeGreaterThan(10)
      expect(t.steps.length, t.id).toBeGreaterThanOrEqual(2)
      expect(t.steps.length, t.id).toBeLessThanOrEqual(8)
      expect(t.next.length, t.id).toBeGreaterThanOrEqual(1)
      for (const s of allSteps(t)) expect(s.text.length, `${t.id}: ${s.text}`).toBeLessThanOrEqual(200)
    }
  })

  it('リンクの行き先は、実際にある画面かヘルプの項目', () => {
    const routes = [...appSource.matchAll(/path="([^"]+)"/g)].map((m) => m[1] ?? '').filter((p) => p !== '*')
    const isRoute = (to: string) => {
      const path = to.split(/[?#]/)[0] ?? to
      return routes.some((p) => new RegExp(`^${p.replace(/:[A-Za-z]+/g, '[^/]+')}$`).test(path))
    }
    const helpIds = new Set<string>([...HELP_TOPICS.map((t) => t.id), ...HELP_SECTIONS.map((s) => s.key)])
    for (const t of HELP_TOPICS) {
      for (const s of allSteps(t)) {
        if (!s.link) continue
        if (s.link.to.startsWith('/help/')) {
          expect(helpIds.has(s.link.to.slice('/help/'.length)), `${t.id}: ${s.link.to}`).toBe(true)
        } else {
          expect(isRoute(s.link.to), `${t.id}: ${s.link.to}`).toBe(true)
        }
      }
    }
    expect(isRoute('/help')).toBe(true)
    expect(isRoute('/help/start')).toBe(true)
  })

  it('設定の画面へのリンクには、開くのに要る権限を必ず書く（書き忘れると、だれにでもリンクが出てしまう）', () => {
    for (const t of HELP_TOPICS) {
      for (const s of allSteps(t)) {
        if (s.link?.to.startsWith('/settings')) expect(s.link.need, `${t.id}: ${s.link.to}`).toBeDefined()
      }
    }
  })

  it('一般社員には、管理者の初期設定の項目と、設定の画面へのリンクを出さず、管理者への依頼を案内する', () => {
    const staff = ctxOf({
      ...BASIC, 'attendance.record:read': 'self', 'attendance.punch:create': 'self', 'attendance.correction:create': 'self',
      'leave.request:create': 'self', 'leave.request:read': 'self',
    }, ['attendance', 'leave'])
    expect(sectionTopics(staff, 'admin')).toEqual([])
    for (const t of HELP_TOPICS.filter((x) => topicVisible(staff, x))) {
      for (const s of stepsFor(staff, allSteps(t))) {
        if (s.link?.to.startsWith('/settings')) expect(helpLinkView(staff, s.link).kind, `${t.id}: ${s.link.to}`).not.toBe('link')
      }
    }
    const approver = HELP_TOPICS.find((t) => t.id === 'trouble-approver')
    const views = stepsFor(staff, approver?.steps ?? []).filter((s) => s.link).map((s) => helpLinkView(staff, s.link!))
    expect(views.some((v) => v.kind === 'text' && v.text.includes('管理者に'))).toBe(true)
    // 本人が使う業務（勤怠・休暇）の手順は出て、それ以外の業務の手順は出ない（項目の ID は業務ごとの頭で始める）
    const staffWork = sectionTopics(staff, 'work').map((t) => t.id)
    expect(staffWork).toEqual(expect.arrayContaining(['work-attendance', 'work-leave']))
    expect(staffWork.every((id) => /^work-(attendance|leave)(-|$)/.test(id)), staffWork.join(',')).toBe(true)
  })

  it('会社で使っていない機能・本人が使えない機能の手順は、本人向けの手順に並べない', () => {
    const noLeaveModule = ctxOf({ ...BASIC, 'leave.request:create': 'self', 'leave.request:read': 'self' }, [])
    expect(sectionTopics(noLeaveModule, 'work').map((t) => t.id)).not.toContain('work-leave')

    const quoteOnly = ctxOf({ ...BASIC, 'sales.quote:read': 'all', 'sales.quote:create': 'all', 'sales.customer:read': 'all' }, ['quote', 'customer'])
    const sales = HELP_TOPICS.find((t) => t.id === 'work-sales')
    const texts = stepsFor(quoteOnly, sales?.steps ?? []).map((s) => s.text)
    expect(texts.some((x) => x.startsWith('見積：'))).toBe(true)
    expect(texts.some((x) => x.startsWith('請求：') || x.startsWith('入金：') || x.startsWith('お客様：'))).toBe(false)
  })

  it('管理者には初期設定の手順とリンクを出す', () => {
    expect(sectionTopics(everything, 'admin').map((t) => t.id)).toEqual([
      'admin-company', 'admin-modules', 'admin-people', 'admin-access', 'admin-approval', 'admin-attendance', 'admin-backup', 'admin-network',
    ])
    const company = HELP_TOPICS.find((t) => t.id === 'admin-company')
    expect(helpLinkView(everything, company!.steps[0]!.link!).kind).toBe('link')
  })

  it('案内の名前に「初めての方へ」を使わない（入口は「ヘルプ」だけ）', () => {
    for (const s of HELP_SECTIONS) expect(s.title).not.toContain('初めての方へ')
    for (const t of HELP_TOPICS) expect(t.title).not.toContain('初めての方へ')
  })
})
