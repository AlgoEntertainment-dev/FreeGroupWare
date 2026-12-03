import { describe, expect, it } from 'vitest'
import {
  applyNavOrder, canHaveCount, countText, dropIndex, moveKey, decideAccess, findCurrent, groupItems, menuLabelForPath, NAV_CATEGORIES, needForPath, panelKeyTarget,
  panelShift, SETTINGS_GROUP_COMPANY, SETTINGS_GROUP_SELF, splitOverflow, topKeyAction, visibleNav,
} from './navMenu'
import type { NavAccess, NavCategory } from './navMenu'

/** 権限（権限 → 範囲）と、会社で使う機能から、問い合わせ口を作る。 */
function accessOf(perms: Record<string, string>, modules: string[]): NavAccess {
  const on = new Set(modules)
  return {
    can: (p) => p in perms,
    hasModule: (m) => on.has(m),
    scopeOf: (p) => perms[p],
  }
}

const ALL_MODULES = [
  'customer', 'quote', 'order', 'delivery', 'invoice', 'sales', 'attendance', 'leave', 'schedule', 'room', 'board',
  'project', 'process', 'cost', 'inventory', 'expense', 'equipment', 'vehicle', 'claim', 'deadline', 'employee',
  // 2026-09-25 に足した機能（仕入先・購買管理）。大分類「購買」が出る
  'supplier', 'purchase',
]

const labels = (cats: ReturnType<typeof visibleNav>) => cats.map((c) => c.label)

describe('visibleNav', () => {
  it('営業の人には、使える画面だけを販売の下に出し、使える画面の無い大分類は出さない', () => {
    const access = accessOf({
      'approval.request:read': 'self', 'notification.item:read': 'self',
      'sales.customer:read': 'all', 'sales.quote:read': 'all', 'sales.order:read': 'all',
      'schedule.event:read': 'all', 'attendance.record:read': 'self', 'leave.request:read': 'self',
    }, ALL_MODULES)
    const cats = visibleNav(access)
    expect(labels(cats)).toEqual(['ホーム', '申請・承認', 'お知らせ', '販売', '勤怠・休暇', '予定・掲示板', '設定', 'ヘルプ'])
    const sales = cats.find((c) => c.key === 'sales')
    expect(sales?.items.map((i) => i.label)).toEqual(['お客様', '見積', '受注'])
    // 範囲が自分のみなら「勤怠の一覧」は出さない
    const people = cats.find((c) => c.key === 'people')
    expect(people?.items.map((i) => i.label)).toEqual(['勤怠（打刻）', '休暇'])
  })

  it('会社で使っていない機能の画面は、権限があっても出さない', () => {
    const access = accessOf({ 'sales.quote:read': 'all', 'sales.customer:read': 'all' }, ['customer'])
    const sales = visibleNav(access).find((c) => c.key === 'sales')
    expect(sales?.items.map((i) => i.label)).toEqual(['お客様'])
  })

  it('権限の無い単独の画面（申請・承認・お知らせ）は出さず、ホーム・設定（自分の設定）・ヘルプはいつも出す', () => {
    const cats = visibleNav(accessOf({}, ALL_MODULES))
    expect(labels(cats)).toEqual(['ホーム', '設定', 'ヘルプ'])
    expect(cats.find((c) => c.key === 'settings')?.items.map((i) => i.to)).toEqual(['/password', '/sessions'])
  })

  it('案内の入口は「ヘルプ」だけ（「初めての方へ」などの別のメニューは無い）', () => {
    const names = NAV_CATEGORIES.flatMap((c) => [c.label, ...c.items.map((i) => i.label)])
    expect(names.filter((n) => n.includes('ヘルプ'))).toEqual(['ヘルプ'])
    expect(names.some((n) => n.includes('初めて'))).toBe(false)
  })

  it('大分類の順番は、利用者によって変わらない', () => {
    const access = accessOf(Object.fromEntries(
      NAV_CATEGORIES.flatMap((c) => [c.permission, ...c.items.map((i) => i.permission)])
        .filter((p): p is string => typeof p === 'string')
        .map((p) => [p, 'all']),
    ), ALL_MODULES)
    expect(labels(visibleNav(access))).toEqual([
      'ホーム', '申請・承認', 'お知らせ', '販売', '購買', '勤怠・休暇', '予定・掲示板', 'ものづくり・管理', '組織', '管理', '設定', 'ヘルプ',
    ])
  })

  it('ローカル版で取り除いた画面（クラウド連携・移行・AI・自社の台帳）は、メニューにも行き先の決まりにも無い', () => {
    const all = NAV_CATEGORIES.flatMap((c) => (c.to ? [c.to] : c.items.map((i) => i.to)))
    for (const to of ['/settings/cloud', '/settings/migration', '/ai', '/ai/billing', '/ledgers']) {
      expect(all.some((x) => x === to || x.startsWith(`${to}/`)), to).toBe(false)
      expect(needForPath(to), to).toBeUndefined()
    }
    expect(NAV_CATEGORIES.some((c) => c.key === 'ledgers')).toBe(false)
  })
})

describe('休暇の管理のメニュー', () => {
  const peopleItems = (perms: Record<string, string>) =>
    visibleNav(accessOf(perms, ALL_MODULES)).find((c) => c.key === 'people')?.items.map((i) => i.label) ?? []

  it('付与する人と、休暇を見られる範囲が広い承認者に出し、範囲が自分のみの人には出さない', () => {
    expect(peopleItems({ 'leave.grant:manage': 'all', 'leave.request:read': 'all' })).toContain('休暇の管理')
    // 付与の権限の無い部門長（見るだけの表示）
    expect(peopleItems({ 'leave.request:read': 'department' })).toContain('休暇の管理')
    // 一般社員（自分の休暇だけ）
    expect(peopleItems({ 'leave.request:read': 'self' })).not.toContain('休暇の管理')
    // 画面へのリンクも同じ決まり
    expect(decideAccess(accessOf({ 'leave.request:read': 'self' }, ALL_MODULES), needForPath('/leave/admin'))).toBe('permission')
    expect(decideAccess(accessOf({ 'leave.request:read': 'department' }, ALL_MODULES), needForPath('/leave/admin'))).toBe('ok')
  })
})

describe('管理の画面へのリンク', () => {
  it('管理の画面を開けない人には、リンクにしない（開けば断られる画面へ誘わない）', () => {
    const staff = accessOf({ 'approval.request:read': 'self' }, ALL_MODULES)
    for (const to of ['/settings/users', '/settings/roles', '/settings/approval', '/settings/backup', '/settings/audit']) {
      expect(decideAccess(staff, needForPath(to)), to).toBe('permission')
    }
    expect(decideAccess(accessOf({ 'core.user:read': 'all' }, []), needForPath('/settings/users'))).toBe('ok')
  })
})

describe('menuLabelForPath', () => {
  it('行き先から、上のメニューでの名前を引く', () => {
    expect(menuLabelForPath('/deadlines')).toBe('期限通知')
    expect(menuLabelForPath('/quotes/12?tab=x')).toBe('見積')
    expect(menuLabelForPath('/attendance/team')).toBe('勤怠の一覧')
    expect(menuLabelForPath('/settings/notifications')).toBe('お知らせの宛先')
    expect(menuLabelForPath('/password')).toBe('パスワード変更')
    expect(menuLabelForPath('/search')).toBeUndefined()
  })
})

describe('findCurrent', () => {
  const all = visibleNav(accessOf(Object.fromEntries(
    NAV_CATEGORIES.flatMap((c) => [c.permission, ...c.items.map((i) => i.permission)])
      .filter((p): p is string => typeof p === 'string')
      .map((p) => [p, 'all']),
  ), ALL_MODULES))

  it.each([
    ['/', 'home', '/'],
    ['/quotes/12/edit', 'sales', '/quotes'],
    ['/attendance/team', 'people', '/attendance/team'],
    ['/attendance/corrections/3', 'people', '/attendance'],
    ['/leave/requests/9', 'people', '/leave'],
    ['/approvals/5', 'approvals', '/approvals'],
    ['/settings/users', 'admin', '/settings/users'],
    ['/settings/company', 'settings', '/settings/company'],
    ['/settings/backup/restore', 'settings', '/settings/backup'],
    ['/password', 'settings', '/password'],
    ['/schedule/delegations', 'settings', '/schedule/delegations'],
    ['/schedule', 'schedule', '/schedule'],
    ['/attendance/settings', 'people', '/attendance/settings'],
    ['/help', 'help', '/help'],
    ['/help/leave-request', 'help', '/help'],
  ])('%s は %s の %s', (path, category, to) => {
    expect(findCurrent(all, path)).toEqual({ category, to })
  })

  it('メニューに無い画面（全データからの検索）は、どの大分類でもない', () => {
    expect(findCurrent(all, '/search')).toBeNull()
  })

  it('/quotes2 のような名前の似た画面を、見積と取り違えない', () => {
    expect(findCurrent(all, '/quotesx')).toBeNull()
  })
})

describe('decideAccess', () => {
  const access = accessOf({ 'sales.quote:read': 'all', 'attendance.record:read': 'self' }, ['quote', 'attendance'])

  it('会社で使っていない機能は、権限より先に「使っていない」と判断する', () => {
    expect(decideAccess(access, { permission: 'sales.order:read', module: 'order' })).toBe('module')
  })
  it('権限が無ければ permission', () => {
    expect(decideAccess(access, { permission: 'sales.quote:create', module: 'quote' })).toBe('permission')
  })
  it('どれか 1 つの権限があればよい', () => {
    expect(decideAccess(access, { permission: ['sales.quote:create', 'sales.quote:read'] })).toBe('ok')
  })
  it('範囲が自分のみの人は、部署・全社の一覧を開けない', () => {
    expect(decideAccess(access, { permission: 'attendance.record:read', module: 'attendance', wideScope: true })).toBe('permission')
  })
  it('要るものが無ければ開ける', () => {
    expect(decideAccess(access, undefined)).toBe('ok')
  })
  it('allOf は、すべての権限が要る', () => {
    expect(decideAccess(access, { allOf: ['sales.quote:read', 'attendance.record:read'] })).toBe('ok')
    expect(decideAccess(access, { allOf: ['sales.quote:read', 'core.role:read'] })).toBe('permission')
  })
})

describe('needForPath', () => {
  it('行き先の画面を見るのに要る権限と機能（問い合わせの部分は見ない）', () => {
    expect(needForPath('/customers/12')).toEqual({ permission: 'sales.customer:read', module: 'customer' })
    expect(needForPath('/projects/3?tab=cost')).toEqual({ permission: 'project.project:read', module: 'project' })
    expect(needForPath('/inventory/items/9')).toEqual({ permission: 'inventory.item:read', module: 'inventory' })
    expect(needForPath('/password')).toBeUndefined()
  })
  it('見積を見られない人には、受注から見積へのリンクを出さない', () => {
    const access = accessOf({ 'sales.order:read': 'all' }, ['order', 'quote'])
    expect(decideAccess(access, needForPath('/quotes/5'))).toBe('permission')
    expect(decideAccess(access, needForPath('/orders/5'))).toBe('ok')
  })
})

describe('panelShift', () => {
  it('はみ出さなければ、ずらさない', () => {
    expect(panelShift(100, 240, 1366)).toBe(0)
  })
  it('右端からはみ出す分だけ左へずらす（右に 8px の余白）', () => {
    expect(panelShift(1250, 240, 1366)).toBe(-(1250 + 240 - (1366 - 8)))
  })
  it('画面より広い一覧は、左端をそろえる', () => {
    expect(panelShift(300, 2000, 1024)).toBe(8 - 300)
  })
})

// 2026-09-17・持ち主の指摘で直したところ。並びと置き場所そのものを、そのまま確かめる。
describe('上の横のメニューの並び（2026-09-17 の決め）', () => {
  const everything: NavAccess = {
    can: () => true,
    hasModule: () => true,
    scopeOf: () => 'all',
  }

  it('メールは「予定・掲示板」の中ではなく、お知らせの隣に独立して出す', () => {
    const cats = visibleNav(everything)
    const names = labels(cats)
    expect(names).toContain('メール')
    expect(names.indexOf('メール')).toBe(names.indexOf('お知らせ') + 1)
    // 「予定・掲示板」の中にはもう入れない
    const schedule = cats.find((c) => c.key === 'schedule')
    expect(schedule?.items.map((i) => i.to)).not.toContain('/mail')
  })

  it('リンクは資料の中ではなく、いちばん右のヘルプの左に独立して出す', () => {
    const names = labels(visibleNav(everything))
    expect(names[names.length - 1]).toBe('ヘルプ')
    expect(names[names.length - 2]).toBe('リンク')
  })

  it('資料に入れるのは、共有資料と電子取引データだけ（リンク・給与・会計は入れない）', () => {
    const cats = visibleNav(everything)
    const library = cats.find((c) => c.key === 'library')
    expect(library?.label).toBe('資料')
    expect(library?.items.map((i) => i.to)).toEqual(['/documents', '/etrans'])
  })

  it('給与ソフト・会計ソフトへ渡す画面は、どの大分類にも出さない（いまは提供を止めている）', () => {
    const cats = visibleNav(everything)
    const all = cats.flatMap((c) => c.items.map((i) => i.to))
    expect(all).not.toContain('/integrations/payroll')
    expect(all).not.toContain('/integrations/accounting')
  })
})

// ---------------------------------------------------------------------------
// 2026-09-28: 「設定」を設け、設定にあたる画面を移した
// ---------------------------------------------------------------------------

/** 移す前（2026-09-27 まで）の、上のメニューの画面（大分類の鍵・行き先・名前）。ローカル版で取り除いた画面は除く */
const BEFORE_2026_09_28: [string, string, string][] = [
  ['home', '/', 'ホーム'], ['approvals', '/approvals', '申請・承認'], ['notifications', '/notifications', 'お知らせ'], ['mail', '/mail', 'メール'],
  ['sales', '/customers', 'お客様'], ['sales', '/quotes', '見積'], ['sales', '/orders', '受注'], ['sales', '/deliveries', '納品'],
  ['sales', '/invoices', '請求書'], ['sales', '/payments', '入金'], ['sales', '/sales/report', '売上集計'], ['sales', '/sales-reports', '営業日報'],
  ['sales', '/recurring-invoices', '定期請求'], ['sales', '/outbound', '帳票の社外送信'],
  ['purchase', '/suppliers', '仕入先'], ['purchase', '/purchase-orders', '発注'], ['purchase', '/goods-receipts', '入荷・検収'],
  ['purchase', '/purchases', '仕入'], ['purchase', '/payables', '買掛・支払予定'], ['purchase', '/cashflow', '資金繰り'],
  ['purchase', '/supplier-payments', '支払の記録'],
  ['people', '/attendance', '勤怠（打刻）'], ['people', '/leave', '休暇'], ['people', '/attendance/team', '勤怠の一覧'],
  ['people', '/attendance/close', '月の締め'], ['people', '/attendance/unconfirmed', '未確認の日'], ['people', '/leave/admin', '休暇の管理'],
  ['people', '/attendance/patterns', '勤務の型'], ['people', '/attendance/settings', '勤怠の設定'],
  ['schedule', '/schedule', '予定'], ['schedule', '/rooms', '会議室'], ['schedule', '/board', '掲示板'],
  ['ops', '/projects', '案件'], ['ops', '/process', '作業工程表'], ['ops', '/work-logs', '作業時間の記録'], ['ops', '/inventory', '在庫'],
  ['ops', '/cost', '原価・粗利'], ['ops', '/expenses', '経費'], ['ops', '/equipment', '備品'], ['ops', '/vehicles', '車両'],
  ['ops', '/claims', 'クレーム'], ['ops', '/deadlines', '期限通知'],
  ['library', '/documents', '共有資料'], ['library', '/etrans', '電子取引データ'],
  ['org', '/employees', '社員名簿'], ['org', '/departments', '部署'],
  ['admin', '/settings/company', '会社情報'], ['admin', '/settings/users', 'ユーザー'], ['admin', '/settings/security', 'ログインの安全'],
  ['admin', '/settings/roles', '役割と権限'], ['admin', '/settings/approval', '承認設定'], ['admin', '/settings/bizlinks', '業務のつながり'],
  ['admin', '/settings/notifications', 'お知らせの宛先'], ['admin', '/settings/schedule-delegations', '予定の代理の一覧'],
  ['admin', '/settings/modules', '使う機能の選択'], ['admin', '/settings/network', '接続設定'],
  ['admin', '/settings/backup', '保存・バックアップ設定'], ['admin', '/settings/audit', '操作履歴'], ['admin', '/settings/mail', '社内メールの設定'],
  ['admin', '/settings/outbound', '社外送信の設定'], ['admin', '/settings/mail-audit', '社内メールの監査'], ['admin', '/settings/search', '検索の索引'],
  ['admin', '/settings/trash', 'ごみ箱'], ['admin', '/settings/erase', '会社のデータの全消去'],
  ['links', '/links', 'リンク'], ['help', '/help', 'ヘルプ'],
]

/** 「管理」から「設定」の「会社の設定」へ移した画面（行き先 → 開くのに要る権限。前と同じ） */
const MOVED_TO_SETTINGS: Record<string, unknown> = {
  '/settings/company': 'core.company:update',
  '/settings/modules': 'core.module:read',
  '/settings/bizlinks': 'core.setting:read',
  '/settings/roles': 'core.role:read',
  '/settings/approval': 'approval.route:read',
  '/settings/notifications': 'notification.rule:manage',
  '/settings/mail': ['mail.admin:manage', 'mail.admin:retention', 'mail.admin:stats'],
  '/settings/outbound': ['outbound.mail:manage', 'outbound.notice:manage'],
  '/settings/backup': 'backup.archive:read',
  '/settings/network': 'core.network:read',
}

/** 大分類の中の画面を、行き先から引く（どの大分類にあるかも返す。大分類そのものの行き先なら item は null） */
function locate(to: string): { key: string; item: NavCategory['items'][number] | null } | null {
  for (const c of NAV_CATEGORIES) {
    if (c.to === to) return { key: c.key, item: null }
    const item = c.items.find((i) => i.to === to)
    if (item) return { key: c.key, item }
  }
  return null
}

describe('2026-09-28 の移動（設定を設けた）', () => {
  it('前からの画面は、どれも同じ行き先（URL）・同じ名前でメニューに残っている', () => {
    for (const [, to, label] of BEFORE_2026_09_28) {
      const found = locate(to)
      expect(found, to).not.toBeNull()
      const name = found?.item ? found.item.label : NAV_CATEGORIES.find((c) => c.key === found?.key)?.label
      expect(name, to).toBe(label)
    }
  })

  it('設定にあたる画面は「設定」の「会社の設定」へ移り、開ける人（権限）は前と同じ。移していない画面は前の大分類のまま', () => {
    for (const [before, to] of BEFORE_2026_09_28) {
      const found = locate(to)
      if (to in MOVED_TO_SETTINGS) {
        expect(found?.key, to).toBe('settings')
        expect(found?.item?.group, to).toBe(SETTINGS_GROUP_COMPANY)
        expect(found?.item?.permission, to).toEqual(MOVED_TO_SETTINGS[to])
      } else {
        expect(found?.key, to).toBe(before)
      }
    }
    // 1 つの画面は、1 つの場所にだけ出す
    const all = NAV_CATEGORIES.flatMap((c) => (c.to ? [c.to] : c.items.map((i) => i.to)))
    expect(new Set(all).size).toBe(all.length)
  })

  it('日々の業務の画面は動かさない（勤怠の設定・勤務の型は「勤怠・休暇」、帳票の社外送信は「販売」のまま）', () => {
    expect(locate('/attendance/settings')?.key).toBe('people')
    expect(locate('/attendance/patterns')?.key).toBe('people')
    expect(locate('/outbound')?.key).toBe('sales')
    expect(NAV_CATEGORIES.find((c) => c.key === 'admin')?.items.map((i) => i.label)).toEqual([
      'ユーザー', 'ログインの安全', '予定の代理の一覧',
      '操作履歴', '社内メールの監査', '検索の索引', 'ごみ箱', '会社のデータの全消去',
    ])
  })

  it('「設定」は、管理とリンクのあいだ（ヘルプの 2 つ前）に置き、「自分の設定」を先に並べる', () => {
    const keys = NAV_CATEGORIES.map((c) => c.key)
    expect(keys.indexOf('settings')).toBe(keys.indexOf('admin') + 1)
    expect(keys.slice(-3)).toEqual(['settings', 'links', 'help'])
    const settings = NAV_CATEGORIES.find((c) => c.key === 'settings')
    expect(groupItems(settings?.items ?? []).map((g) => g.label)).toEqual([SETTINGS_GROUP_SELF, SETTINGS_GROUP_COMPANY])
    expect(settings?.items.filter((i) => i.group === SETTINGS_GROUP_SELF).map((i) => i.to)).toEqual([
      '/password', '/sessions', '/schedule/delegations',
    ])
  })
})

describe('設定の見え方（管理者と一般社員）', () => {
  const settingsOf = (access: NavAccess) => visibleNav(access).find((c) => c.key === 'settings')

  it('一般社員には「自分の設定」だけを出し、会社の設定・管理は出さない', () => {
    const staff = accessOf({
      'core.dashboard:read': 'self', 'approval.request:read': 'self', 'notification.item:read': 'self',
      'core.company:read': 'all', 'core.department:read': 'all', 'schedule.event:read': 'department',
    }, [...ALL_MODULES, 'schedule'])
    const cats = visibleNav(staff)
    const settings = settingsOf(staff)
    expect(groupItems(settings?.items ?? []).map((g) => g.label)).toEqual([SETTINGS_GROUP_SELF])
    expect(settings?.items.map((i) => i.label)).toEqual(['パスワード変更', 'ログイン中の端末', '予定の代理'])
    expect(labels(cats)).not.toContain('管理')
    // 会社情報は見られる（帳票に使う）が、変える人ではないので、メニューには出さない
    expect(settings?.items.some((i) => i.to === '/settings/company')).toBe(false)
  })

  it('予定を使っていない会社・予定を見られない人には、「予定の代理」を出さない', () => {
    expect(settingsOf(accessOf({ 'schedule.event:read': 'self' }, []))?.items.map((i) => i.to)).toEqual(['/password', '/sessions'])
    expect(settingsOf(accessOf({}, ['schedule']))?.items.map((i) => i.to)).toEqual(['/password', '/sessions'])
  })

  it('管理者には「自分の設定」と「会社の設定」を出し、「管理」には移していない画面だけが出る', () => {
    const everyone: NavAccess = { can: () => true, hasModule: () => true, scopeOf: () => 'all' }
    const settings = settingsOf(everyone)
    expect(groupItems(settings?.items ?? []).map((g) => g.label)).toEqual([SETTINGS_GROUP_SELF, SETTINGS_GROUP_COMPANY])
    expect(settings?.items.filter((i) => i.group === SETTINGS_GROUP_COMPANY).map((i) => i.label)).toEqual([
      '会社情報', '使う機能の選択', '業務のつながり', '役割と権限', '承認設定', 'お知らせの宛先',
      '社内メールの設定', '社外送信の設定', '保存・バックアップ設定', '接続設定',
    ])
    const admin = visibleNav(everyone).find((c) => c.key === 'admin')
    for (const to of Object.keys(MOVED_TO_SETTINGS)) expect(admin?.items.some((i) => i.to === to), to).toBe(false)
  })

  it('一部だけを任された人には、開ける設定の画面だけを出す（承認設定だけ）', () => {
    const settings = settingsOf(accessOf({ 'approval.route:read': 'all' }, ALL_MODULES))
    expect(settings?.items.filter((i) => i.group === SETTINGS_GROUP_COMPANY).map((i) => i.to)).toEqual(['/settings/approval'])
  })
})

describe('groupItems', () => {
  it('続けて並んだ同じ見出しを 1 つにまとめ、並び順は変えない', () => {
    const g = groupItems([
      { to: '/a', label: 'A', icon: '', group: 'x' }, { to: '/b', label: 'B', icon: '', group: 'x' },
      { to: '/c', label: 'C', icon: '' }, { to: '/d', label: 'D', icon: '', group: 'y' },
    ])
    expect(g.map((x) => [x.label, x.items.map((i) => i.to)])).toEqual([['x', ['/a', '/b']], [null, ['/c']], ['y', ['/d']]])
    expect(groupItems([])).toEqual([])
  })
})

describe('件数の印（並びが横に動かない）', () => {
  it('件数を出しうる大分類は、申請・承認・お知らせ・メールだけ', () => {
    const everyone: NavAccess = { can: () => true, hasModule: () => true, scopeOf: () => 'all' }
    expect(visibleNav(everyone).filter(canHaveCount).map((c) => c.key)).toEqual(['approvals', 'notifications', 'mail'])
  })
  it('100 以上は「99+」にして、決まった幅に収める', () => {
    expect(countText(1)).toBe('1')
    expect(countText(99)).toBe('99')
    expect(countText(100)).toBe('99+')
    expect(countText(12345)).toBe('99+')
  })
})

describe('splitOverflow（入りきらない大分類を「その他」へ）', () => {
  const base = { gap: 4, moreWidth: 90, moreWidthWithCount: 140 }
  const widths = [70, 150, 130, 120, 70, 70, 120, 135, 170, 70]
  const hasCount = [false, true, true, true, false, false, false, false, false, false]
  const total = widths.reduce((a, b) => a + b, 0) + (widths.length - 1) * 4

  it('すべて入るなら、すべて並べる（「その他」を出さない）', () => {
    expect(splitOverflow({ ...base, widths, hasCount, available: total + 1 })).toBe(widths.length)
  })
  it('入らなければ、「その他」の幅を取ったうえで、前から入るだけ並べる', () => {
    const k = splitOverflow({ ...base, widths, hasCount, available: 800 })
    const used = widths.slice(0, k).reduce((a, b) => a + b, 0) + k * 4 + base.moreWidth
    expect(used).toBeLessThanOrEqual(799)
    // 1 つ多く並べると入らない
    const more = widths.slice(0, k + 1).reduce((a, b) => a + b, 0) + (k + 1) * 4 + base.moreWidth
    expect(more).toBeGreaterThan(799)
  })
  it('件数を出しうる大分類を「その他」へ移すときは、「その他」にも件数の印の場所を取る', () => {
    // 2 つ目までと、件数の印のある「その他」がちょうど入る幅
    const k = splitOverflow({ ...base, widths, hasCount, available: 70 + 150 + 4 + 4 + 140 + 10 })
    expect(k).toBe(2)
    expect(hasCount.slice(k).some(Boolean)).toBe(true)
  })
  it('同じ幅なら、いつも同じ数を返す（件数・いまの画面では変わらない）', () => {
    const a = splitOverflow({ ...base, widths, hasCount, available: 1000 })
    const b = splitOverflow({ ...base, widths, hasCount, available: 1000 })
    expect(a).toBe(b)
  })
  it('とても狭くても、はみ出す数を返さない（0 なら、すべて「その他」）', () => {
    expect(splitOverflow({ ...base, widths, hasCount, available: 100 })).toBe(0)
  })
  it('同じ幅にそろえるときは、いちばん広い幅 × 数で入るかを見る', () => {
    const widestAll = Math.max(...widths)
    const allEqual = widths.length * widestAll + (widths.length - 1) * 4
    expect(splitOverflow({ ...base, widths, hasCount, available: allEqual + 1, equal: true })).toBe(widths.length)
    // 中身の合計なら入る幅でも、同じ幅にそろえると入らない
    expect(splitOverflow({ ...base, widths, hasCount, available: total + 1, equal: true })).toBeLessThan(widths.length)
    const k = splitOverflow({ ...base, widths, hasCount, available: 800, equal: true })
    const w = (n: number) => Math.max(base.moreWidthWithCount, ...widths.slice(0, n))
    expect((k + 1) * w(k) + k * 4).toBeLessThanOrEqual(799)
    expect((k + 2) * w(k + 1) + (k + 1) * 4).toBeGreaterThan(799)
  })
})

describe('キーボード', () => {
  it('大分類の上: ← → で隣へ（端では反対の端へ）、Home・End、↓ ↑ で一覧を開く、Esc で閉じる', () => {
    expect(topKeyAction('ArrowRight', 2, 5, true, false)).toEqual({ kind: 'move', index: 3 })
    expect(topKeyAction('ArrowRight', 4, 5, true, false)).toEqual({ kind: 'move', index: 0 })
    expect(topKeyAction('ArrowLeft', 0, 5, true, false)).toEqual({ kind: 'move', index: 4 })
    expect(topKeyAction('Home', 3, 5, false, false)).toEqual({ kind: 'move', index: 0 })
    expect(topKeyAction('End', 1, 5, false, false)).toEqual({ kind: 'move', index: 4 })
    expect(topKeyAction('ArrowDown', 1, 5, true, false)).toEqual({ kind: 'open', focus: 'first' })
    expect(topKeyAction('ArrowUp', 1, 5, true, false)).toEqual({ kind: 'open', focus: 'last' })
    // 一覧の無い大分類（ホーム・ヘルプ）では開かない
    expect(topKeyAction('ArrowDown', 0, 5, false, false)).toBeNull()
    expect(topKeyAction('Escape', 1, 5, true, true)).toEqual({ kind: 'close' })
    expect(topKeyAction('Escape', 1, 5, true, false)).toBeNull()
    // Enter・Space・Tab はボタン・リンクそのものの働きに任せる
    expect(topKeyAction('Enter', 1, 5, true, false)).toBeNull()
    expect(topKeyAction(' ', 1, 5, true, false)).toBeNull()
    expect(topKeyAction('Tab', 1, 5, true, true)).toBeNull()
  })
  it('一覧の中: ↓ ↑ で次・前（端では反対の端へ）、Home・End、Esc で閉じる、Tab はそのまま', () => {
    expect(panelKeyTarget('ArrowDown', -1, 4)).toBe(0)
    expect(panelKeyTarget('ArrowDown', 3, 4)).toBe(0)
    expect(panelKeyTarget('ArrowUp', -1, 4)).toBe(3)
    expect(panelKeyTarget('ArrowUp', 0, 4)).toBe(3)
    expect(panelKeyTarget('Home', 2, 4)).toBe(0)
    expect(panelKeyTarget('End', 0, 4)).toBe(3)
    expect(panelKeyTarget('Escape', 1, 4)).toBe('close')
    expect(panelKeyTarget('Tab', 1, 4)).toBeNull()
    expect(panelKeyTarget('ArrowDown', -1, 0)).toBeNull()
  })
})

describe('大分類の並び（長押しの並べ替え）', () => {
  const cat = (key: string) => ({ key, label: key, to: `/${key}`, items: [] })
  const cats = ['home', 'approvals', 'sales', 'ops', 'help'].map(cat)
  const keys = (list: { key: string }[]) => list.map((c) => c.key)

  it('決めた並びの順に並べ、並びに無い大分類は決まった順のまま後ろに置く', () => {
    expect(keys(applyNavOrder(cats, ['sales', 'home']))).toEqual(['sales', 'home', 'approvals', 'ops', 'help'])
  })

  it('並びにあっても見られない大分類は出さない。並びが空なら決まった順', () => {
    expect(keys(applyNavOrder(cats, ['admin', 'help', 'home']))).toEqual(['help', 'home', 'approvals', 'sales', 'ops'])
    expect(applyNavOrder(cats, [])).toBe(cats)
  })

  it('1 つを別の位置へ動かす（範囲の外は端へ）', () => {
    expect(moveKey(['a', 'b', 'c', 'd'], 'a', 2)).toEqual(['b', 'c', 'a', 'd'])
    expect(moveKey(['a', 'b', 'c', 'd'], 'd', 0)).toEqual(['d', 'a', 'b', 'c'])
    expect(moveKey(['a', 'b', 'c'], 'b', 99)).toEqual(['a', 'c', 'b'])
    expect(moveKey(['a', 'b', 'c'], 'x', 0)).toEqual(['a', 'b', 'c'])
  })

  it('指の位置から、入れる位置を決める（中心より手前の最初の項目の位置）', () => {
    expect(dropIndex([50, 150, 250], 10)).toBe(0)
    expect(dropIndex([50, 150, 250], 100)).toBe(1)
    expect(dropIndex([50, 150, 250], 260)).toBe(2)
  })
})
