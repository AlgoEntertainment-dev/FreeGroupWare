import { describe, expect, it } from 'vitest'
// 画面の行き先の一覧（App.tsx の Route）を、ソースのまま読む（どの画面にもヘルプの行き先の決まりがあるかを確かめる）
import appSource from '../App.tsx?raw'
import { helpRuleExists, helpTopicForPath } from './helpScreens'
import { HELP_TOPICS } from './helpContent'

/** ログインの前の画面（ログイン・初期設定・招待による参加）と、見つからない画面（ヘルプのリンクを出さない） */
const NO_LINK = new Set(['/login', '/setup', '/join', '*'])
const routes = [...new Set([...appSource.matchAll(/path="([^"]+)"/g)].map((m) => m[1] ?? ''))].filter((p) => !NO_LINK.has(p))
const sample = (route: string) => route.replace(/:[A-Za-z]+/g, '1')

describe('画面ごとの「この画面のヘルプ」', () => {
  it('ログインした後のすべての画面に、ヘルプの行き先の決まりがある', () => {
    expect(routes.length).toBeGreaterThan(80)
    for (const route of routes) expect(helpRuleExists(sample(route)), route).toBe(true)
  })

  it('行き先のヘルプの項目は、実際にある', () => {
    const ids = new Set(HELP_TOPICS.map((t) => t.id))
    for (const route of routes) {
      const id = helpTopicForPath(sample(route))
      if (id) expect(ids.has(id), `${route}: ${id}`).toBe(true)
    }
  })

  it('ログインした後のすべての画面に、ヘルプの項目がある（ヘルプそのものの画面を除く）', () => {
    const missing = routes.filter((r) => !r.startsWith('/help') && helpTopicForPath(sample(r)) === null)
    expect(missing).toEqual([])
  })

  it('画面の種類ごとに、決まった項目へ行く', () => {
    const cases: [string, string | null][] = [
      ['/', 'shortcuts'], ['/approvals/3', 'notices'], ['/password', 'login'], ['/help/work', null],
      ['/quotes/12/edit', 'work-sales-quote'], ['/payments/new', 'work-sales-payment'], ['/customers/3', 'work-sales-customer'],
      ['/deliveries/4', 'work-sales-delivery'], ['/sales/report', 'work-sales-report'], ['/attendance/settings', 'work-attendance-settings'],
      ['/attendance/team', 'work-attendance-team'], ['/attendance/corrections/5', 'work-attendance'], ['/leave/admin', 'work-leave-admin'],
      ['/leave/requests/4', 'work-leave'], ['/employees', 'work-employee'], ['/departments', 'work-department'],
      ['/inventory/items/9', 'work-inventory'], ['/expenses/summary', 'work-expense'], ['/claims/new', 'work-claim'], ['/rooms', 'work-rooms'], ['/board/3', 'work-board'],
      ['/equipment/2', 'work-equipment'], ['/vehicles', 'work-vehicle'], ['/deadlines', 'work-deadline'],
      ['/settings/users/2/access', 'work-admin-access-individual'], ['/settings/users', 'work-admin-users-add'], ['/projects/', 'work-project'],
      ['/settings/roles', 'work-admin-roles-edit'], ['/settings/approval', 'work-admin-approval-route'], ['/settings/backup', 'work-admin-backup-ops'],
      ['/settings/audit', 'work-admin-audit-log'], ['/settings/notifications', 'work-admin-notify-targets'], ['/settings/company', 'admin-company'],
    ]
    for (const [path, id] of cases) expect(helpTopicForPath(path), path).toBe(id)
    expect(helpRuleExists('/nothing-here')).toBe(false)
    // ローカル版で取り除いた画面（クラウド連携・移行・AI・自社の台帳）には、ヘルプの行き先の決まりも無い
    for (const path of ['/settings/cloud', '/settings/migration', '/ai', '/ai/billing', '/ledgers/abc']) {
      expect(helpRuleExists(path), path).toBe(false)
    }
  })
})
