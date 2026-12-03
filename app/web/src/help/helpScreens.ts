/**
 * 業務の画面から、その画面のヘルプの項目を決める（各画面の「この画面のヘルプ」の控えめなリンクに使う）。
 *
 * - 画面を足したら、ここにも足す（helpScreens.test.ts が、行き先の決まっていない画面を見つける）
 * - ヘルプの項目が無い画面は null（リンクを出さない）。ヘルプを足したら、ここも直す
 * - 見る人が使えない項目へのリンクは出さない（ScreenHelpLink が topicVisible で確かめる）
 */

type Rule = [RegExp, string | null]

const ID = '[^/]+'
const records = (base: string, topic: string): Rule[] => [[new RegExp(`^/${base}(/${ID}(/edit)?)?$`), topic]]

/** 上から順に確かめる（詳しい行き先を先に置く）。 */
const RULES: Rule[] = [
  [/^\/$/, 'shortcuts'],
  [/^\/approvals(\/[^/]+)?$/, 'notices'],
  [/^\/notifications$/, 'notices'],
  [/^\/password$/, 'login'],
  // ログイン中の端末（なくした端末・共有の端末の解除）
  [/^\/sessions$/, 'mobile-safety'],
  [/^\/help(\/[^/]+)?$/, null], // ヘルプそのものには出さない
  [/^\/search$/, 'search'],
  [/^\/employees$/, 'work-employee'],
  [/^\/departments$/, 'work-department'],
  ...records('customers', 'work-sales-customer'),
  ...records('quotes', 'work-sales-quote'),
  // 受注書・注文請書（受注より先に確かめる）
  [/^\/orders\/[^/]+\/acknowledgements\/new$/, 'work-sales-order-ack'],
  [/^\/order-acks\/[^/]+$/, 'work-sales-order-ack'],
  // 受注から発注の下書きを作る（連携。受注より先に確かめる）
  [/^\/orders\/[^/]+\/purchase$/, 'work-order-purchase'],
  ...records('orders', 'work-sales-order'),
  ...records('deliveries', 'work-sales-delivery'),
  // 返還請求書（適格返還請求書。返品・値引き）は、請求書より先に確かめる
  [/^\/invoices\/[^/]+\/credit-notes\/new$/, 'work-sales-credit-note'],
  [/^\/credit-notes\/[^/]+$/, 'work-sales-credit-note'],
  // 返還請求書の申請（承認が要る設定のとき）
  [/^\/credit-note-requests\/[^/]+$/, 'work-sales-credit-note'],
  ...records('invoices', 'work-sales-invoice'),
  // 領収書（入金より先に確かめる）
  [/^\/payments\/[^/]+\/receipts\/new$/, 'work-sales-receipt'],
  [/^\/receipts\/[^/]+$/, 'work-sales-receipt'],
  [/^\/payments(\/new)?$/, 'work-sales-payment'],
  [/^\/sales\/report$/, 'work-sales-report'],
  // 営業日報・定期請求（2026-09-25）
  ...records('sales-reports', 'work-sales-dailyreport'),
  [/^\/sales-reports\/new$/, 'work-sales-dailyreport'],
  ...records('recurring-invoices', 'work-sales-recurring'),
  [/^\/recurring-invoices\/new$/, 'work-sales-recurring'],
  // 購買（2026-09-25）。支払は記録だけで、振込も口座引落しもしない
  ...records('suppliers', 'work-purchase-supplier'),
  [/^\/suppliers\/new$/, 'work-purchase-supplier'],
  // 在庫の不足から発注の下書きを作る（連携。発注の詳細より先に確かめる）
  [/^\/purchase-orders\/from-stock$/, 'work-stock-purchase'],
  ...records('purchase-orders', 'work-purchase-order'),
  [/^\/purchase-orders\/new$/, 'work-purchase-order'],
  ...records('goods-receipts', 'work-purchase-receipt'),
  [/^\/goods-receipts\/new$/, 'work-purchase-receipt'],
  ...records('purchases', 'work-purchase-purchase'),
  [/^\/purchases\/new$/, 'work-purchase-purchase'],
  ...records('payables', 'work-purchase-payable'),
  ...records('supplier-payments', 'work-purchase-payable'),
  [/^\/supplier-payments\/new$/, 'work-purchase-payable'],
  [/^\/attendance\/settings$/, 'work-attendance-settings'],
  [/^\/attendance\/patterns$/, 'work-attendance-patterns'],
  [/^\/attendance\/team$/, 'work-attendance-team'],
  [/^\/attendance\/close$/, 'work-attendance-close'],
  [/^\/attendance\/unconfirmed$/, 'work-attendance-unconfirmed'],
  [/^\/attendance(\/corrections\/[^/]+)?$/, 'work-attendance'],
  [/^\/leave\/admin$/, 'work-leave-admin'],
  [/^\/leave(\/requests\/[^/]+)?$/, 'work-leave'],
  [/^\/schedule\/delegations$/, 'work-schedule-delegate'],
  [/^\/schedule$/, 'work-schedule'],
  [/^\/rooms$/, 'work-rooms'],
  ...records('board', 'work-board'),
  // 社内メール
  [/^\/mail(\/unread|\/sent|\/attachments|\/messages\/[^/]+)?$/, 'work-mail-read'],
  [/^\/mail\/(drafts|compose)$/, 'work-mail-send'],
  [/^\/mail\/trash$/, 'work-mail-delete'],
  [/^\/projects(\/[^/]+)?$/, 'work-project'],
  [/^\/process$/, 'work-process'],
  [/^\/cost\/attendance$/, 'work-attendance-cost'],
  [/^\/work-logs$/, 'work-worklog'],
  [/^\/cost$/, 'work-cost'],
  [/^\/inventory(\/adjustments|\/items\/[^/]+)?$/, 'work-inventory'],
  [/^\/expenses\/summary$/, 'work-expense'],
  ...records('expenses', 'work-expense'),
  ...records('equipment', 'work-equipment'),
  ...records('vehicles', 'work-vehicle'),
  ...records('claims', 'work-claim'),
  [/^\/deadlines$/, 'work-deadline'],
  [/^\/documents$/, 'work-document'],
  [/^\/links$/, 'work-link'],
  // 電子取引データ（電子帳簿保存法 7 条）。備え付ける書類・設定の画面は、同じ項目の中で説明する
  [/^\/etrans\/documents$/, 'work-etrans-documents'],
  [/^\/etrans(\/[^/]+)?$/, 'work-etrans'],
  // 給与・会計ソフト連携
  [/^\/integrations\/payroll\/templates$/, 'work-integration-payroll-template'],
  [/^\/integrations\/payroll$/, 'work-integration-payroll'],
  [/^\/integrations\/accounting$/, 'work-integration-accounting'],
  // 帳票の社外送信
  [/^\/outbound$/, 'work-outbound-send'],
  [/^\/settings\/company$/, 'admin-company'],
  [/^\/settings\/users\/[^/]+\/access$/, 'work-admin-access-individual'],
  [/^\/settings\/users$/, 'work-admin-users-add'],
  // ログインの失敗の記録・ロックの解除・任せた「ユーザーの管理」の範囲の確かめ
  [/^\/settings\/security$/, 'work-admin-login-safety'],
  [/^\/settings\/roles$/, 'work-admin-roles-edit'],
  [/^\/settings\/approval$/, 'work-admin-approval-route'],
  [/^\/settings\/bizlinks$/, 'work-admin-bizlink'],
  [/^\/cashflow$/, 'work-cashflow'],
  [/^\/settings\/notifications$/, 'work-admin-notify-targets'],
  [/^\/settings\/schedule-delegations$/, 'work-schedule-delegate-stop'],
  [/^\/settings\/modules$/, 'admin-modules'],
  [/^\/settings\/network$/, 'admin-network'],
  [/^\/settings\/backup\/restore$/, 'work-admin-backup-restore'],
  [/^\/settings\/backup$/, 'work-admin-backup-ops'],
  [/^\/settings\/audit$/, 'work-admin-audit-log'],
  [/^\/settings\/mail$/, 'work-mail-settings'],
  [/^\/settings\/mail-audit$/, 'work-mail-audit'],
  [/^\/settings\/integrations$/, 'work-integration-connection'],
  [/^\/settings\/outbound$/, 'work-outbound-settings'],
  [/^\/settings\/search$/, 'trouble-search'],
  [/^\/settings\/trash$/, 'work-trash-restore'],
  [/^\/settings\/erase$/, 'install-company-erase'],
]

/** その画面のヘルプの項目の ID。ヘルプの無い画面・知らない画面は null。 */
export function helpTopicForPath(pathname: string): string | null {
  const path = pathname.length > 1 ? pathname.replace(/\/+$/, '') : pathname
  for (const [re, topic] of RULES) {
    if (re.test(path)) return topic
  }
  return null
}

/** 行き先が決まっているか（試験用: null の画面も「決まっている」に数える）。 */
export function helpRuleExists(pathname: string): boolean {
  const path = pathname.length > 1 ? pathname.replace(/\/+$/, '') : pathname
  return RULES.some(([re]) => re.test(path))
}
