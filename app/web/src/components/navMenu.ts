/**
 * 上の横のメニュー（大分類と、その下の画面）の定義と、利用者が使える分だけを選ぶ処理。
 *
 * - 画面の出し分けにだけ使う。アクセス制御はサーバーで行う（URL を直接開いても、API で断る）
 * - 使える画面が 1 つも無い大分類は出さない
 * - ホームの「よく使う画面」の候補（サーバーの shortcut.Catalog）と、行き先・権限をそろえる
 */

/** 権限と、会社で使う機能を問い合わせる口（SessionContext の値をそのまま渡せる）。 */
export interface NavAccess {
  can: (permission: string) => boolean
  hasModule: (moduleId: string) => boolean
  /** 権限の範囲（self / department / department_tree / all）。持っていなければ undefined。 */
  scopeOf: (permission: string) => string | undefined
}

/** 画面を開くのに要るもの。 */
export interface AccessNeed {
  /** この権限を持っていること（配列なら、どれか 1 つ） */
  permission?: string | string[]
  /** これらの権限をすべて持っていること */
  allOf?: string[]
  /** 会社でこの機能を使っていること */
  module?: string
  /** 範囲が「自分のみ」より広いこと（部署・全社の一覧など） */
  wideScope?: boolean
}

/** 件数の印の種類（申請・承認の「承認待ち」、お知らせの「未読」、社内メールの「未読」。お知らせと社内メールは別に数える） */
export type NavBadge = 'approvals' | 'notifications' | 'mail'

export interface NavItem extends AccessNeed {
  to: string
  label: string
  icon: string
  /** 件数の印（社内メールの未読。大分類のボタンにも合計を出す） */
  badge?: NavBadge
  /**
   * 一覧の中の見出し（「設定」の「自分の設定」「会社の設定」など）。同じ見出しの画面は続けて並べる。
   * 見られる画面が 1 つも無い見出しは出さない
   */
  group?: string
}

export interface NavCategory extends AccessNeed {
  key: string
  label: string
  /** 大分類そのものが 1 つの画面（ホーム・申請・承認・お知らせ）なら、その行き先。下の画面は持たない */
  to?: string
  icon?: string
  /** 件数の印（申請・承認の「承認待ち」、お知らせの「未読」） */
  badge?: NavBadge
  items: NavItem[]
}

/** 「設定」の見出し: 本人の分だけの設定（だれでも） */
export const SETTINGS_GROUP_SELF = '自分の設定'
/** 「設定」の見出し: 会社の設定（それぞれの画面を開ける人だけ） */
export const SETTINGS_GROUP_COMPANY = '会社の設定'

/** 大分類。ここに無い並びでは出さない（利用者によって大分類の順番が変わらないように）。 */
export const NAV_CATEGORIES: NavCategory[] = [
  { key: 'home', label: 'ホーム', to: '/', icon: '🏠', items: [] },
  {
    key: 'approvals', label: '申請・承認', to: '/approvals', icon: '📝',
    permission: 'approval.request:read', badge: 'approvals', items: [],
  },
  {
    key: 'notifications', label: 'お知らせ', to: '/notifications', icon: '🔔',
    permission: 'notification.item:read', badge: 'notifications', items: [],
  },
  // 社内メール。登録した利用者どうしの連絡（外部のメール・SMTP は使わない）。
  // 「予定・掲示板」の中に入れていたため見つけられなかった（持ち主の指摘。2026-09-17）。
  // お知らせの隣に、独立した項目として出す。未読の数は、お知らせの数とは別に数える
  {
    key: 'mail', label: 'メール', to: '/mail', icon: '✉️',
    permission: 'mail.message:read', module: 'mail', badge: 'mail', items: [],
  },
  {
    key: 'sales',
    label: '販売',
    items: [
      { to: '/customers', label: 'お客様', icon: '🤝', permission: 'sales.customer:read', module: 'customer' },
      { to: '/quotes', label: '見積', icon: '📄', permission: 'sales.quote:read', module: 'quote' },
      { to: '/orders', label: '受注', icon: '📦', permission: 'sales.order:read', module: 'order' },
      { to: '/deliveries', label: '納品', icon: '🚚', permission: 'sales.delivery:read', module: 'delivery' },
      { to: '/invoices', label: '請求書', icon: '🧾', permission: 'sales.invoice:read', module: 'invoice' },
      { to: '/payments', label: '入金', icon: '💴', permission: 'sales.payment:read', module: 'invoice' },
      { to: '/sales/report', label: '売上集計', icon: '📊', permission: 'sales.report:read', module: 'sales' },
      { to: '/sales-reports', label: '営業日報', icon: '📝', permission: 'sales.dailyreport:read', module: 'sales_report' },
      { to: '/recurring-invoices', label: '定期請求', icon: '🔁', permission: 'sales.recurring:read', module: 'recurring_invoice' },
      // 確定した帳票を取引先へ送る（社内メールとは別の仕組み）
      { to: '/outbound', label: '帳票の社外送信', icon: '📤', permission: 'outbound.mail:send' },
    ],
  },
  // 買う側（2026-09-25 の持ち主の指示）。売る側の「販売」とは分けて出す。
  // **支払は記録だけ**（振込も口座引落しもしない）
  {
    key: 'purchase',
    label: '購買',
    items: [
      { to: '/suppliers', label: '仕入先', icon: '🏭', permission: 'purchase.supplier:read', module: 'supplier' },
      { to: '/purchase-orders', label: '発注', icon: '📋', permission: 'purchase.order:read', module: 'purchase' },
      { to: '/goods-receipts', label: '入荷・検収', icon: '📥', permission: 'purchase.receipt:read', module: 'purchase' },
      { to: '/purchases', label: '仕入', icon: '🧮', permission: 'purchase.purchase:read', module: 'purchase' },
      { to: '/payables', label: '買掛・支払予定', icon: '💳', permission: 'purchase.payable:read', module: 'purchase' },
      // 資金繰り（売る側と買う側をまとめて見る。見られる側だけ出す）
      { to: '/cashflow', label: '資金繰り', icon: '📈', permission: ['sales.invoice:read', 'purchase.payable:read'], module: 'purchase' },
      { to: '/supplier-payments', label: '支払の記録', icon: '🧾', permission: 'purchase.payable:read', module: 'purchase' },
    ],
  },
  {
    key: 'people',
    label: '勤怠・休暇',
    items: [
      { to: '/attendance', label: '勤怠（打刻）', icon: '🕘', permission: 'attendance.record:read', module: 'attendance' },
      { to: '/leave', label: '休暇', icon: '🌴', permission: 'leave.request:read', module: 'leave' },
      {
        to: '/attendance/team', label: '勤怠の一覧', icon: '📋',
        permission: 'attendance.record:read', module: 'attendance', wideScope: true,
      },
      { to: '/attendance/close', label: '月の締め', icon: '🗓️', permission: 'attendance.month:close', module: 'attendance' },
      { to: '/attendance/unconfirmed', label: '未確認の日', icon: '❓', permission: 'attendance.record:update', module: 'attendance' },
      // 休暇の管理は、付与する人と、休暇を見られる範囲が自分より広い承認者（部門長など。見るだけの表示）に出す（App.tsx の Route と同じ）
      {
        to: '/leave/admin', label: '休暇の管理', icon: '🗂️',
        permission: ['leave.grant:manage', 'leave.request:read'], module: 'leave', wideScope: true,
      },
      { to: '/attendance/patterns', label: '勤務の型', icon: '🕘', permission: 'attendance.setting:update', module: 'attendance' },
      { to: '/attendance/settings', label: '勤怠の設定', icon: '⚙️', permission: 'attendance.setting:update', module: 'attendance' },
    ],
  },
  {
    key: 'schedule',
    label: '予定・掲示板',
    items: [
      { to: '/schedule', label: '予定', icon: '📅', permission: 'schedule.event:read', module: 'schedule' },
      { to: '/rooms', label: '会議室', icon: '🚪', permission: 'schedule.event:read', module: 'room' },
      { to: '/board', label: '掲示板', icon: '📌', permission: 'board.post:read', module: 'board' },
    ],
  },
  {
    key: 'ops',
    label: 'ものづくり・管理',
    items: [
      { to: '/projects', label: '案件', icon: '🏗️', permission: 'project.project:read', module: 'project' },
      { to: '/process', label: '作業工程表', icon: '📐', permission: 'process.task:read', module: 'process' },
      { to: '/work-logs', label: '作業時間の記録', icon: '⏱️', permission: 'cost.worklog:create', module: 'cost' },
      { to: '/inventory', label: '在庫', icon: '📦', permission: 'inventory.item:read', module: 'inventory' },
      { to: '/cost', label: '原価・粗利', icon: '💹', permission: 'cost.report:read', module: 'cost' },
      { to: '/expenses', label: '経費', icon: '🧾', permission: 'expense.claim:read', module: 'expense' },
      { to: '/equipment', label: '備品', icon: '🧰', permission: 'equipment.item:read', module: 'equipment' },
      { to: '/vehicles', label: '車両', icon: '🚗', permission: 'vehicle.vehicle:read', module: 'vehicle' },
      { to: '/claims', label: 'クレーム', icon: '📣', permission: 'claim.claim:read', module: 'claim' },
      { to: '/deadlines', label: '期限通知', icon: '⏰', permission: 'deadline.item:read', module: 'deadline' },
    ],
  },
  {
    key: 'library',
    label: '資料',
    // リンクはここに入れない（会社・得意先のホームページなど、社外の Web を開くためのもので、
    // 社内の資料とは別物。上の横のメニューの右端「ヘルプ」の左に、独立した項目として出す）。
    // 給与ソフト・会計ソフトへ渡す機能は、いまは廃止した（型と表は残してある）
    items: [
      { to: '/documents', label: '共有資料', icon: '📚', permission: 'documents.file:read', module: 'documents' },
      // 電子取引データの保存（電子帳簿保存法 7 条）
      { to: '/etrans', label: '電子取引データ', icon: '🧾', permission: 'etrans.record:read', module: 'etrans' },
    ],
  },
  {
    key: 'org',
    label: '組織',
    items: [
      { to: '/employees', label: '社員名簿', icon: '👥', permission: 'core.employee:read', module: 'employee' },
      // 部署の名前はだれでも見られる（担当・範囲を選ぶため）。メニューには、社員名簿を見る人・部署を管理する人にだけ出す
      {
        to: '/departments', label: '部署', icon: '🏢',
        permission: ['core.employee:read', 'core.department:create', 'core.department:update', 'core.department:delete'],
      },
    ],
  },
  // 管理（日々の業務ではない、会社の管理の作業）。設定にあたる画面は、2026-09-28 に「設定」へ移した
  // （URL は変えていない）。ここに残すのは、人の管理・記録の確かめ・データの片付けなど
  {
    key: 'admin',
    label: '管理',
    items: [
      { to: '/settings/users', label: 'ユーザー', icon: '🔑', permission: 'core.user:read' },
      // ログインの失敗の記録と、任せた「ユーザーの管理」の範囲の確かめ
      { to: '/settings/security', label: 'ログインの安全', icon: '🔒', permission: 'core.user:read' },
      // 全員の予定の代理の一覧と取り消し（本人の「予定の代理」は「設定」の「自分の設定」と、予定の画面から開く）
      { to: '/settings/schedule-delegations', label: '予定の代理の一覧', icon: '🗓️', permission: 'schedule.delegation:manage', module: 'schedule' },
      { to: '/settings/audit', label: '操作履歴', icon: '📜', permission: 'audit.log:read' },
      { to: '/settings/mail-audit', label: '社内メールの監査', icon: '🔎', permission: 'mail.admin:audit', module: 'mail' },
      { to: '/settings/search', label: '検索の索引', icon: '🔎', permission: 'search.index:manage' },
      // 削除したものを戻す・完全に消す。全消去は強い操作の権限の人だけ（初期ではだれにも無い）
      { to: '/settings/trash', label: 'ごみ箱', icon: '🗑️', permission: 'trash.item:read' },
      { to: '/settings/erase', label: '会社のデータの全消去', icon: '⚠️', permission: 'company.data:erase' },
    ],
  },
  // 設定（2026-09-28）。
  // 「自分の設定」はだれでも（本人の分だけ）。「会社の設定」は、それぞれの画面を開ける人にだけ出す（権限の判定は前と同じ）。
  // 日々の業務の画面は入れない（勤怠の設定・勤務の型は、勤怠の担当が勤怠の画面と行き来して使うので「勤怠・休暇」に残す）。
  // 採番・表示の設定の画面は無いので、出していない
  {
    key: 'settings',
    label: '設定',
    items: [
      { to: '/password', label: 'パスワード変更', icon: '🔐', group: SETTINGS_GROUP_SELF },
      // ログイン中の端末（なくした端末・共有の端末を解除する）
      { to: '/sessions', label: 'ログイン中の端末', icon: '📱', group: SETTINGS_GROUP_SELF },
      // 自分の予定をほかの人に任せる（予定の画面からも開ける）
      { to: '/schedule/delegations', label: '予定の代理', icon: '📆', permission: 'schedule.event:read', module: 'schedule', group: SETTINGS_GROUP_SELF },
      // 会社情報はだれでも見られる（帳票に使うため）。メニューには、変える人にだけ出す
      { to: '/settings/company', label: '会社情報', icon: '🏛️', permission: 'core.company:update', group: SETTINGS_GROUP_COMPANY },
      { to: '/settings/modules', label: '使う機能の選択', icon: '🧩', permission: 'core.module:read', group: SETTINGS_GROUP_COMPANY },
      // 業務のつながり（連携）。使う連携だけを選ぶ（2026-09-25）
      { to: '/settings/bizlinks', label: '業務のつながり', icon: '🔗', permission: 'core.setting:read', group: SETTINGS_GROUP_COMPANY },
      { to: '/settings/roles', label: '役割と権限', icon: '🛡️', permission: 'core.role:read', group: SETTINGS_GROUP_COMPANY },
      { to: '/settings/approval', label: '承認設定', icon: '✅', permission: 'approval.route:read', group: SETTINGS_GROUP_COMPANY },
      { to: '/settings/notifications', label: 'お知らせの宛先', icon: '📮', permission: 'notification.rule:manage', group: SETTINGS_GROUP_COMPANY },
      // 社内メールの設定（上限・保持・統計）。どれかの権限がある人にだけ出す
      {
        to: '/settings/mail', label: '社内メールの設定', icon: '📨',
        permission: ['mail.admin:manage', 'mail.admin:retention', 'mail.admin:stats'], module: 'mail', group: SETTINGS_GROUP_COMPANY,
      },
      // 社外送信の設定（送り方・送らない宛先・社外通知）。どれかの権限がある人にだけ出す
      {
        to: '/settings/outbound', label: '社外送信の設定', icon: '📤',
        permission: ['outbound.mail:manage', 'outbound.notice:manage'], group: SETTINGS_GROUP_COMPANY,
      },
      { to: '/settings/backup', label: '保存・バックアップ設定', icon: '💾', permission: 'backup.archive:read', group: SETTINGS_GROUP_COMPANY },
      { to: '/settings/network', label: '接続設定', icon: '🌐', permission: 'core.network:read', group: SETTINGS_GROUP_COMPANY },
    ],
  },
  // 使い方の案内（使い始めの手引き・管理者の初期設定・業務別の操作方法・困ったとき）。だれでも開ける。
  // 案内の入口はここだけ（「初めての方へ」などの別のメニューは作らない）
  // リンク（会社のホームページ・得意先のホームページ・ほかの Web サービスなど、社外の行き先をまとめる）。
  // 社内の資料（共有資料）とは別物なので、大分類の中には入れず、**ヘルプの左に独立した項目**として置く
  { key: 'links', label: 'リンク', to: '/links', icon: '🔗', permission: 'links.link:read', module: 'links', items: [] },
  { key: 'help', label: 'ヘルプ', to: '/help', icon: '❔', items: [] },
]

/** 画面を開けるか。開けなければ、その理由（会社で使っていない／権限が無い）。 */
export type AccessDecision = 'ok' | 'module' | 'permission'

export function decideAccess(access: NavAccess, need: AccessNeed | undefined): AccessDecision {
  if (!need) return 'ok'
  if (need.module && !access.hasModule(need.module)) return 'module'
  const perms = need.permission === undefined ? [] : Array.isArray(need.permission) ? need.permission : [need.permission]
  if (perms.length > 0) {
    const held = perms.filter((p) => access.can(p))
    if (held.length === 0) return 'permission'
    // 「部署・全社の一覧」は、範囲が自分のみの人には出さない
    if (need.wideScope && held.every((p) => access.scopeOf(p) === 'self')) return 'permission'
  }
  if (need.allOf && !need.allOf.every((p) => access.can(p))) return 'permission'
  return 'ok'
}

/** 画面の行き先ごとに、見るのに要る権限・機能（ほかの機能の画面へのリンクを出すかの判断に使う。長く一致するものを優先）。 */
const PATH_NEEDS: [string, AccessNeed][] = [
  ['/customers', { permission: 'sales.customer:read', module: 'customer' }],
  ['/quotes', { permission: 'sales.quote:read', module: 'quote' }],
  ['/orders', { permission: 'sales.order:read', module: 'order' }],
  ['/deliveries', { permission: 'sales.delivery:read', module: 'delivery' }],
  ['/invoices', { permission: 'sales.invoice:read', module: 'invoice' }],
  ['/payments', { permission: 'sales.payment:read', module: 'invoice' }],
  ['/credit-notes', { permission: 'sales.invoice:read', module: 'invoice' }],
  ['/sales/report', { permission: 'sales.report:read', module: 'sales' }],
  ['/sales-reports', { permission: 'sales.dailyreport:read', module: 'sales_report' }],
  ['/recurring-invoices', { permission: 'sales.recurring:read', module: 'recurring_invoice' }],
  ['/suppliers', { permission: 'purchase.supplier:read', module: 'supplier' }],
  ['/purchase-orders', { permission: 'purchase.order:read', module: 'purchase' }],
  ['/goods-receipts', { permission: 'purchase.receipt:read', module: 'purchase' }],
  ['/purchases', { permission: 'purchase.purchase:read', module: 'purchase' }],
  ['/payables', { permission: 'purchase.payable:read', module: 'purchase' }],
  ['/cashflow', { permission: ['sales.invoice:read', 'purchase.payable:read'], module: 'purchase' }],
  ['/supplier-payments', { permission: 'purchase.payable:read', module: 'purchase' }],
  ['/attendance', { permission: 'attendance.record:read', module: 'attendance' }],
  ['/attendance/team', { permission: 'attendance.record:read', module: 'attendance', wideScope: true }],
  ['/attendance/close', { permission: 'attendance.month:close', module: 'attendance' }],
  ['/attendance/unconfirmed', { permission: 'attendance.record:update', module: 'attendance' }],
  ['/attendance/settings', { permission: 'attendance.setting:update', module: 'attendance' }],
  ['/attendance/patterns', { permission: 'attendance.setting:update', module: 'attendance' }],
  ['/leave', { permission: 'leave.request:read', module: 'leave' }],
  ['/leave/admin', { permission: ['leave.grant:manage', 'leave.request:read'], module: 'leave', wideScope: true }],
  ['/schedule', { permission: 'schedule.event:read', module: 'schedule' }],
  ['/schedule/delegations', { permission: 'schedule.event:read', module: 'schedule' }],
  ['/rooms', { permission: 'schedule.event:read', module: 'room' }],
  ['/board', { permission: 'board.post:read', module: 'board' }],
  ['/projects', { permission: 'project.project:read', module: 'project' }],
  ['/process', { permission: 'process.task:read', module: 'process' }],
  ['/work-logs', { permission: 'cost.worklog:create', module: 'cost' }],
  ['/inventory', { permission: 'inventory.item:read', module: 'inventory' }],
  ['/cost', { permission: 'cost.report:read', module: 'cost' }],
  ['/expenses', { permission: 'expense.claim:read', module: 'expense' }],
  ['/equipment', { permission: 'equipment.item:read', module: 'equipment' }],
  ['/vehicles', { permission: 'vehicle.vehicle:read', module: 'vehicle' }],
  ['/claims', { permission: 'claim.claim:read', module: 'claim' }],
  ['/deadlines', { permission: 'deadline.item:read', module: 'deadline' }],
  ['/employees', { permission: 'core.employee:read', module: 'employee' }],
  ['/documents', { permission: 'documents.file:read', module: 'documents' }],
  ['/links', { permission: 'links.link:read', module: 'links' }],
  ['/mail', { permission: 'mail.message:read', module: 'mail' }],
  ['/mail/compose', { permission: 'mail.message:create', module: 'mail' }],
  ['/mail/drafts', { permission: 'mail.message:create', module: 'mail' }],
  ['/approvals', { permission: 'approval.request:read' }],
  // 管理の画面（App.tsx の Route と同じ権限。開けない人に、管理の画面へのリンクを出さない）
  ['/settings/company', { permission: 'core.company:read' }],
  ['/settings/users', { permission: 'core.user:read' }],
  ['/settings/security', { permission: 'core.user:read' }],
  ['/settings/roles', { permission: 'core.role:read' }],
  ['/settings/approval', { permission: 'approval.route:read' }],
  ['/settings/bizlinks', { permission: 'core.setting:read' }],
  ['/settings/notifications', { permission: 'notification.rule:manage' }],
  ['/settings/schedule-delegations', { permission: 'schedule.delegation:manage', module: 'schedule' }],
  ['/settings/modules', { permission: 'core.module:read' }],
  ['/settings/network', { permission: 'core.network:read' }],
  ['/settings/backup', { permission: 'backup.archive:read' }],
  ['/settings/audit', { permission: 'audit.log:read' }],
  ['/settings/mail', { permission: ['mail.admin:manage', 'mail.admin:retention', 'mail.admin:stats'], module: 'mail' }],
  ['/settings/mail-audit', { permission: 'mail.admin:audit', module: 'mail' }],
  ['/settings/search', { permission: 'search.index:manage' }],
  ['/settings/trash', { permission: 'trash.item:read' }],
  ['/settings/erase', { permission: 'company.data:erase' }],
]

/** 画面の行き先から、上のメニューでの名前を引く（「期限通知」など。メニューに無い画面は undefined）。 */
export function menuLabelForPath(to: string): string | undefined {
  const path = to.split(/[?#]/)[0] ?? to
  let best: { to: string; label: string } | undefined
  for (const c of NAV_CATEGORIES) {
    const entries = c.to ? [{ to: c.to, label: c.label }] : c.items
    for (const e of entries) {
      if (pathWithin(e.to, path) && (!best || e.to.length > best.to.length)) best = e
    }
  }
  return best?.label
}

/** 行き先の画面を見るのに要るもの（知らない行き先は、要るもの無し）。 */
export function needForPath(to: string): AccessNeed | undefined {
  const path = to.split(/[?#]/)[0] ?? to
  let best: [string, AccessNeed] | undefined
  for (const entry of PATH_NEEDS) {
    if (pathWithin(entry[0], path) && (!best || entry[0].length > best[0].length)) best = entry
  }
  return best?.[1]
}

/** 利用者が使える大分類と画面だけを残す。使える画面が無い大分類は出さない。 */
export function visibleNav(access: NavAccess): NavCategory[] {
  const out: NavCategory[] = []
  for (const c of NAV_CATEGORIES) {
    if (c.to) {
      if (decideAccess(access, c) === 'ok') out.push({ ...c, items: [] })
      continue
    }
    const items = c.items.filter((item) => decideAccess(access, item) === 'ok')
    if (items.length > 0) out.push({ ...c, items })
  }
  return out
}

/** 行き先 to の画面、またはその下の階層の画面か（ホームは、ホームそのものだけ）。 */
export function pathWithin(to: string, pathname: string): boolean {
  if (to === '/') return pathname === '/'
  return pathname === to || pathname.startsWith(`${to}/`)
}

/**
 * いまの画面が属する大分類と、選択中の画面。
 * いちばん詳しく一致する行き先を選ぶ（例: /attendance/team は「勤怠の一覧」、/attendance/corrections/3 は「勤怠（打刻）」）。
 */
export function findCurrent(categories: NavCategory[], pathname: string): { category: string; to: string } | null {
  let best: { category: string; to: string } | null = null
  const consider = (category: string, to: string) => {
    if (!pathWithin(to, pathname)) return
    if (!best || to.length > best.to.length) best = { category, to }
  }
  for (const c of categories) {
    if (c.to) consider(c.key, c.to)
    for (const item of c.items) consider(c.key, item.to)
  }
  return best
}

/**
 * 開いた一覧（下に出す画面の並び）を、画面の右端からはみ出さないように左へずらす量（px。0 以下）。
 * 左端からもはみ出さないようにする（一覧が画面より広いときは、左端をそろえる）。
 */
export function panelShift(anchorLeft: number, panelWidth: number, viewportWidth: number, margin = 8): number {
  const overflow = anchorLeft + panelWidth - (viewportWidth - margin)
  if (overflow <= 0) return 0
  const minShift = margin - anchorLeft
  return Math.min(0, Math.max(-overflow, minShift))
}

/* ------------------------------------------------------------------ 一覧の中の見出し */

/** 一覧の中の、見出しごとのまとまり（見出しの無い画面は、見出しの無いまとまり）。 */
export interface NavGroup {
  label: string | null
  items: NavItem[]
}

/** 画面の並びを、見出しごとのまとまりに分ける（並び順は変えない。続けて並んだ同じ見出しを 1 つにする）。 */
export function groupItems(items: NavItem[]): NavGroup[] {
  const out: NavGroup[] = []
  for (const item of items) {
    const label = item.group ?? null
    const last = out[out.length - 1]
    if (last && last.label === label) last.items.push(item)
    else out.push({ label, items: [item] })
  }
  return out
}

/* ------------------------------------------------------------------ 件数の印 */

/**
 * 件数の印を出しうる大分類か。出しうる大分類は、件数が 0 のときも印の場所（決まった幅）を取っておく
 * （件数が出る・消える・桁が増えるたびに、ほかの大分類が横へ動かないように。2026-09-28）。
 */
export function canHaveCount(c: NavCategory): boolean {
  return Boolean(c.badge) || c.items.some((i) => i.badge)
}

/** 件数の印に出す文字（100 以上は「99+」。読み上げには正しい数を使う）。印の幅を決まった幅に収めるため。 */
export function countText(n: number): string {
  return n > 99 ? '99+' : String(n)
}

/* ------------------------------------------------------------------ 入りきらない大分類（その他） */

export interface OverflowInput {
  /** 大分類それぞれの幅（px。並びの順） */
  widths: number[]
  /** 件数の印を出しうる大分類か（並びの順） */
  hasCount: boolean[]
  /** 並べられる幅（px） */
  available: number
  /** 隣どうしの間（px） */
  gap: number
  /** 「その他」の幅（件数の印の場所なし） */
  moreWidth: number
  /** 「その他」の幅（件数の印の場所あり。「その他」へ移した大分類に件数の印があるとき） */
  moreWidthWithCount: number
  /** 並べる大分類（と「その他」）を、どれも同じ幅（いちばん広いものの幅）にそろえるか */
  equal?: boolean
}

/**
 * 横に 1 列で並べられる大分類の数（前から数える。残りは右端の「その他」へ移す）。
 *
 * - すべて入るなら、すべて並べる（「その他」は出さない）
 * - 入らなければ、「その他」の幅を取ったうえで、前から入るだけ並べる
 * - 文字を小さくしたり、はみ出した部分を隠したりはしない（「その他」から、すべての画面へたどり着ける）
 * - 幅は画面の幅（表示の倍率）でだけ変わり、画面の切り替え・件数・開け閉めでは変わらない（並びが横に動かない）
 * - equal なら、どれも同じ幅（並べるものの中でいちばん広い幅）で数える
 */
export function splitOverflow(input: OverflowInput): number {
  const { widths, hasCount, available, gap, moreWidth, moreWidthWithCount, equal = false } = input
  const n = widths.length
  const sum = (k: number) => widths.slice(0, k).reduce((a, b) => a + b, 0) + Math.max(0, k - 1) * gap
  // 同じ幅にそろえるときは、並べるものの中でいちばん広い幅を、どれにも取る（「その他」も同じ幅）
  const widest = (k: number, more: number) => Math.max(more, ...widths.slice(0, k))
  // 小数の丸めで 1px はみ出して折り返さないよう、少しだけ余らせる
  const room = available - 1
  if ((equal ? n * widest(n, 0) + Math.max(0, n - 1) * gap : sum(n)) <= room) return n
  const fits = (k: number, more: number) => (equal
    ? (k + 1) * widest(k, more) + k * gap
    : sum(k) + (k > 0 ? gap : 0) + more) <= room
  let k = n - 1
  while (k > 0 && !fits(k, moreWidth)) k--
  // 「その他」へ移す大分類に件数の印があれば、「その他」にも印の場所を取る
  if (hasCount.slice(k).some(Boolean)) {
    while (k > 0 && !fits(k, moreWidthWithCount)) k--
  }
  return k
}

/* ------------------------------------------------------------------ キーボード */

/** 大分類の上で押したキーの働き。 */
export type TopKeyAction =
  | { kind: 'move'; index: number }
  | { kind: 'open'; focus: 'first' | 'last' }
  | { kind: 'close' }
  | null

/**
 * 大分類の上で押したキーの働き（Enter・Space はボタン・リンクそのものの働き〈開く・移る〉に任せる）。
 * ← → で隣の大分類（端では反対の端へ）、Home・End で最初・最後、↓ ↑ で一覧を開いて先頭・末尾へ、Esc で閉じる。
 */
export function topKeyAction(key: string, index: number, count: number, hasPanel: boolean, anyOpen: boolean): TopKeyAction {
  if (count <= 0) return null
  const wrap = (i: number) => ((i % count) + count) % count
  switch (key) {
    case 'ArrowRight': return { kind: 'move', index: wrap(index + 1) }
    case 'ArrowLeft': return { kind: 'move', index: wrap(index - 1) }
    case 'Home': return { kind: 'move', index: 0 }
    case 'End': return { kind: 'move', index: count - 1 }
    case 'ArrowDown': return hasPanel ? { kind: 'open', focus: 'first' } : null
    case 'ArrowUp': return hasPanel ? { kind: 'open', focus: 'last' } : null
    case 'Escape': return anyOpen ? { kind: 'close' } : null
  }
  return null
}

/**
 * 開いた一覧の中で押したキーの働き（移る先の位置・閉じる・何もしない）。
 * ↓ ↑ で次・前（端では反対の端へ）、Home・End で先頭・末尾、Esc で閉じて大分類へ戻る。Tab はそのまま（次の項目へ進む）。
 */
export function panelKeyTarget(key: string, index: number, count: number): number | 'close' | null {
  if (key === 'Escape') return 'close'
  if (count <= 0) return null
  const wrap = (i: number) => ((i % count) + count) % count
  switch (key) {
    case 'ArrowDown': return index < 0 ? 0 : wrap(index + 1)
    case 'ArrowUp': return index < 0 ? count - 1 : wrap(index - 1)
    case 'Home': return 0
    case 'End': return count - 1
  }
  return null
}

/* ------------------------------------------------------------ 大分類の並び（本人が長押しで並べ替えた順） */

/**
 * 大分類を、本人が決めた並び（大分類の鍵の順）に並べ直す。
 * 並びに無い大分類（あとから見られるようになったものなど）は、決まった順のまま後ろに置く。
 * 並びにあっても見られない大分類は、もともと categories に無いので出ない。
 */
export function applyNavOrder(categories: NavCategory[], order: readonly string[]): NavCategory[] {
  if (order.length === 0) return categories
  const rank = new Map(order.map((k, i) => [k, i]))
  return categories
    .map((c, i) => ({ c, i, r: rank.get(c.key) }))
    .sort((a, b) => {
      if (a.r !== undefined && b.r !== undefined) return a.r - b.r
      if (a.r !== undefined) return -1
      if (b.r !== undefined) return 1
      return a.i - b.i
    })
    .map((x) => x.c)
}

/** 並びの中の 1 つを、別の位置へ動かす（範囲の外は端に寄せる）。 */
export function moveKey(keys: readonly string[], key: string, to: number): string[] {
  const from = keys.indexOf(key)
  if (from < 0) return [...keys]
  const next = keys.filter((k) => k !== key)
  next.splice(Math.max(0, Math.min(to, next.length)), 0, key)
  return next
}

/**
 * 並べ替えの途中で、指（カーソル）の位置から、動かしている大分類を入れる位置を決める。
 * centers は、ほかの大分類も含めた並びの各項目の中心（横の並びなら x、縦の並びなら y）。
 * 指が中心より手前にある最初の項目の位置に入れる（どれより後ろなら末尾）。
 */
export function dropIndex(centers: readonly number[], pointer: number): number {
  const i = centers.findIndex((c) => pointer < c)
  return i < 0 ? centers.length - 1 : i
}
