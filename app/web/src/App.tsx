/** 画面のルーティング。 */
import type { ReactNode } from 'react'
import { Navigate, Route, Routes, useLocation } from 'react-router-dom'
import { useSession } from './app/SessionContext'
import { ConnectionNotices } from './components/ConnectionNotices'
import { Layout } from './components/Layout'
import { RequireAccess } from './components/RequireAccess'
import type { AccessNeed } from './components/navMenu'
import { Loading, Notice } from './components/ui'
import { SetupPage } from './pages/SetupPage'
import { LoginPage } from './pages/LoginPage'
import { JoinPage } from './pages/JoinPage'
import { DashboardPage } from './pages/DashboardPage'
import { ApprovalDetailPage, ApprovalsPage } from './pages/ApprovalsPage'
import { DepartmentsPage, EmployeesPage } from './pages/OrgPages'
import { CompanyPage, ModulesPage, NotFoundPage, RolesPage, UsersPage } from './pages/AdminPages'
import { UserAccessPage } from './pages/UserAccessPage'
import { SecurityPage } from './pages/SecurityPage'
import { FileScanPanel } from './pages/FileScanPanel'
import {
  ApprovalSettingsPage, AuditPage, BackupPage, ChangePasswordPage,
  NetworkPage, NotificationsPage,
} from './pages/SystemPages'
import { CustomerDetailPage, CustomerEditPage, CustomersPage } from './pages/sales/CustomersPage'
import { QuoteDetailPage, QuoteEditPage, QuotesPage } from './pages/sales/QuotesPage'
import {
  DeliveriesPage, DeliveryDetailPage, OrderDetailPage, OrderEditPage, OrdersPage,
} from './pages/sales/OrdersPage'
import { InvoiceDetailPage, InvoiceNewPage, InvoicesPage } from './pages/sales/InvoicesPage'
import { CreditNoteDetailPage, CreditNoteNewPage } from './pages/sales/CreditNotesPage'
import { CreditRequestPage } from './pages/sales/CreditRequestPage'
import { OrderAckDetailPage, OrderAckNewPage } from './pages/sales/OrderAcksPage'
import { ReceiptDetailPage, ReceiptNewPage } from './pages/sales/ReceiptsPage'
import { PaymentNewPage, PaymentsPage } from './pages/sales/PaymentsPage'
import { SalesReportPage } from './pages/sales/SalesReportPage'
import {
  SalesDailyReportDetailPage, SalesDailyReportEditPage, SalesDailyReportsPage,
} from './pages/sales/SalesDailyReportPage'
import {
  RecurringDetailPage, RecurringEditPage, RecurringListPage,
} from './pages/sales/RecurringPage'
// 購買（買う側）。**支払は記録だけ**（振込も口座引落しもしない）
import {
  SupplierDetailPage, SupplierEditPage, SuppliersPage,
} from './pages/purchase/SuppliersPage'
import {
  PurchaseOrderDetailPage, PurchaseOrderEditPage, PurchaseOrdersPage,
} from './pages/purchase/PurchaseOrdersPage'
import { PurchaseFromStockPage } from './pages/purchase/FromStockPage'
import { PurchaseFromSalesOrderPage } from './pages/purchase/FromSalesOrderPage'
import {
  GoodsReceiptDetailPage, GoodsReceiptEditPage, GoodsReceiptsPage,
} from './pages/purchase/GoodsReceiptsPage'
import {
  PurchaseDetailPage, PurchaseEditPage, PurchasesPage,
} from './pages/purchase/PurchasesPage'
import {
  PayableDetailPage, PayablesPage, SupplierPaymentDetailPage,
  SupplierPaymentEditPage, SupplierPaymentsPage,
} from './pages/purchase/PayablesPage'
import { AttendancePage } from './pages/people/AttendancePage'
import { AttendanceTeamPage } from './pages/people/AttendanceTeamPage'
import { AttendanceClosePage } from './pages/people/AttendanceClosePage'
import { AttendanceSettingsPage } from './pages/people/AttendanceSettingsPage'
import { AttendancePatternsPage } from './pages/people/AttendancePatternsPage'
import { AttendanceUnconfirmedPage } from './pages/people/AttendanceUnconfirmedPage'
import { CorrectionPage } from './pages/people/CorrectionPage'
import { LeavePage } from './pages/people/LeavePage'
import { LeaveAdminPage } from './pages/people/LeaveAdminPage'
import { LeaveRequestPage } from './pages/people/LeaveRequestPage'
import { SchedulePage } from './pages/people/SchedulePage'
import { ScheduleDelegationsAdminPage, ScheduleDelegationsPage } from './pages/people/ScheduleDelegationsPage'
import { RoomsPage } from './pages/people/RoomsPage'
import { BoardEditPage, BoardPage, BoardPostPage } from './pages/people/BoardPages'
import { GanttPage, ProjectDetailPage, ProjectsPage } from './pages/ops/ProjectPages'
import { AdjustmentsPage, InventoryPage, ItemDetailPage } from './pages/ops/InventoryPages'
import { WorkLogPage } from './pages/ops/WorkLogPage'
import { AttendanceCostPage } from './pages/ops/AttendanceCostPage'
import { CostPage } from './pages/ops/CostPage'
import { ExpenseDetailPage, ExpenseEditPage, ExpensesPage } from './pages/ops/ExpensePages'
import { ExpenseSummaryPage } from './pages/ops/ExpenseSummaryPage'
import { EquipmentDetailPage, EquipmentPage } from './pages/ops/EquipmentPages'
import { VehicleDetailPage, VehiclesPage } from './pages/ops/VehiclePages'
import { ClaimDetailPage, ClaimEditPage, ClaimsPage } from './pages/ops/ClaimPages'
import { DeadlinesPage } from './pages/ops/DeadlinesPage'
import { BizLinkPage } from './pages/settings/BizLinkPage'
import { CashflowPage } from './pages/finance/CashflowPage'
import { DocumentsPage } from './pages/library/DocumentsPage'
import { LinksPage } from './pages/library/LinksPage'
import { EtransPage } from './pages/etrans/EtransPage'
import { EtransDetailPage } from './pages/etrans/EtransDetailPage'
import { EtransDocsPage } from './pages/etrans/EtransDocsPage'
import { PayrollExportPage } from './pages/integrations/PayrollExportPage'
import { PayrollTemplatesPage } from './pages/integrations/PayrollTemplatesPage'
import { AccountingPage } from './pages/integrations/AccountingPage'
import { IntegrationConnectionsPage } from './pages/integrations/ConnectionsPage'
import { MailComposePage, MailDetailPage, MailListPage } from './pages/mail/MailPages'
import { MailSettingsPage } from './pages/mail/MailSettingsPage'
import { MailAuditPage } from './pages/mail/MailAuditPage'
import { OutboundSendPage } from './pages/outbound/OutboundSendPage'
import { OutboundSettingsPage } from './pages/outbound/OutboundSettingsPage'
import { NotificationRulesPage } from './pages/NotificationRulesPage'
import { HelpPage } from './pages/HelpPage'
import { SessionsPage } from './pages/SessionsPage'
import { SearchPage } from './pages/search/SearchPage'
import { SearchIndexPage } from './pages/search/SearchIndexPage'
import { TrashPage } from './pages/TrashPage'
import { EraseScheduledScreen, EraseWizardPage } from './pages/EraseWizardPage'
import { RestoreWizardPage } from './pages/backup/RestoreWizardPage'

/**
 * 画面を開くのに要る権限・会社で使う機能。無ければ中身を出さず（データも取りに行かず）に案内する。
 * URL を直接開いたとき・開いている間に権限を外されたときのため。アクセスの可否はサーバーでも必ず確かめる。
 */
const need = (n: AccessNeed, element: ReactNode) => <RequireAccess need={n}>{element}</RequireAccess>

const CUSTOMER = { module: 'customer' }
const QUOTE = { module: 'quote' }
const ORDER = { module: 'order' }
const DELIVERY = { module: 'delivery' }
const INVOICE = { module: 'invoice' }
const ATT = { module: 'attendance' }
// 購買（買う側）。仕入先は「仕入先」の機能、発注から支払までは「購買管理」の機能
const SUPPLIER = { module: 'supplier', permission: 'purchase.supplier:read' }
const PURCHASE = { module: 'purchase' }
const LEAVE = { module: 'leave' }
const EXPENSE = { module: 'expense' }
const CLAIM = { module: 'claim' }
const BOARD = { module: 'board' }
const MAIL_READ = { permission: 'mail.message:read', module: 'mail' }
const MAIL_CREATE = { permission: 'mail.message:create', module: 'mail' }
const ETRANS = { permission: 'etrans.record:read', module: 'etrans' }
// 給与・会計ソフト連携。会計は会社全体の数字を扱うため、範囲が「全社」の人だけ（親機でも確かめる）
const INTEG_PAYROLL = { permission: 'integration.payroll:export', module: 'integration' }
const INTEG_TEMPLATE = { permission: 'integration.template:manage', module: 'integration' }
const INTEG_ACCOUNTING = { permission: 'integration.journal:read', module: 'integration', wideScope: true }
const INTEG_CONNECTION = { permission: 'integration.connection:manage', module: 'integration' }

/**
 * 画面全体。親機とのつながり・ログインの期限・押し直しの知らせ（ConnectionNotices）は、どの画面でも上に重ねて出す。
 * 定期の読み直しが失敗しても画面を入れ替えない（入力中のフォームを消さない）。
 */
export function App() {
  return (
    <>
      <AppRoutes />
      <ConnectionNotices />
    </>
  )
}

/** ログインしていないときに開かれた画面は、ログインのあとにその画面へ戻す（?next=）。 */
function RedirectToLogin() {
  const location = useLocation()
  const next = location.pathname + location.search
  return <Navigate to={next && next !== '/' ? `/login?next=${encodeURIComponent(next)}` : '/login'} replace />
}

function AppRoutes() {
  const session = useSession()

  if (session.loading) {
    return <div className="centered-page"><Loading label="準備しています…" /></div>
  }

  // 親機に接続できない場合の案内（初めて開いたときだけ。開いたあとに切れても、画面はそのまま残す）
  if (!session.setupCompleted && !session.authenticated && session.version === '') {
    return (
      <div className="centered-page">
        <div className="centered-card">
          <Notice tone="danger" title="親機に接続できませんでした">
            <p>
              親機のアプリが起動しているか、ネットワーク（社外からは VPN）につながっているかをご確認ください。
            </p>
            <p>
              つながり直すのを待っています。つながると、自動で画面が開きます。
            </p>
            <p className="mb-0">
              <button type="button" className="btn" onClick={session.reconnect}>いますぐつなぐ</button>
            </p>
          </Notice>
        </div>
      </div>
    )
  }

  // 初期設定が終わっていなければ、設定画面へ誘導する
  if (!session.setupCompleted) {
    return (
      <Routes>
        <Route path="/setup" element={<SetupPage />} />
        <Route path="*" element={<Navigate to="/setup" replace />} />
      </Routes>
    )
  }

  if (!session.authenticated) {
    return (
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        {/* 招待のリンクを開いた人の参加（ログインなし。この会社のユーザーとして参加するだけで、新しい会社は作らない） */}
        <Route path="/join" element={<JoinPage />} />
        <Route path="*" element={<RedirectToLogin />} />
      </Routes>
    )
  }

  // パスワードの変更を求められている間は、パスワードの変更の画面だけを出す（サーバーも、ほかの操作を断る）
  if (session.user?.must_change_password) {
    return (
      <Routes>
        <Route
          path="/password"
          element={<div className="centered-page"><div style={{ width: '100%', maxWidth: 560 }}><ChangePasswordPage /></div></div>}
        />
        <Route path="*" element={<Navigate to="/password" replace />} />
      </Routes>
    )
  }

  // 会社のデータの全消去を予約しているあいだは、案内の画面だけを出す（親機も、ほかの操作を断る）
  if (session.eraseScheduled) {
    return <EraseScheduledScreen />
  }

  return (
    <Routes>
      <Route path="/login" element={<Navigate to="/" replace />} />
      <Route path="/setup" element={<Navigate to="/" replace />} />
      {/* ログインしたまま招待のリンクを開いたとき（ほかの人として参加しないよう、先にログアウトを求める） */}
      <Route path="/join" element={<JoinPage />} />

      <Route element={<Layout />}>
        <Route path="/" element={<DashboardPage />} />

        <Route path="/approvals" element={need({ permission: 'approval.request:read' }, <ApprovalsPage />)} />
        <Route path="/approvals/:id" element={need({ permission: 'approval.request:read' }, <ApprovalDetailPage />)} />
        <Route path="/notifications" element={need({ permission: 'notification.item:read' }, <NotificationsPage />)} />
        <Route path="/password" element={<ChangePasswordPage />} />
        {/* ログイン中の端末（本人はだれでも。?user=ID は管理者だけ。サーバーでも権限を確かめる） */}
        <Route path="/sessions" element={<SessionsPage />} />
        {/* ヘルプ（だれでも開ける。見る人が使える機能の手順だけを出す） */}
        <Route path="/help" element={<HelpPage />} />
        <Route path="/help/:id" element={<HelpPage />} />
        {/* 全データから検索（だれでも開ける。見る人が見られる記録だけが出る。探す言葉は URL に載せない） */}
        <Route path="/search" element={<SearchPage />} />

        <Route path="/employees" element={need({ permission: 'core.employee:read', module: 'employee' }, <EmployeesPage />)} />
        <Route path="/departments" element={need({ permission: 'core.department:read' }, <DepartmentsPage />)} />

        <Route path="/customers" element={need({ ...CUSTOMER, permission: 'sales.customer:read' }, <CustomersPage />)} />
        <Route path="/customers/new" element={need({ ...CUSTOMER, permission: 'sales.customer:create' }, <CustomerEditPage />)} />
        <Route path="/customers/:id" element={need({ ...CUSTOMER, permission: 'sales.customer:read' }, <CustomerDetailPage />)} />
        <Route path="/customers/:id/edit" element={need({ ...CUSTOMER, permission: 'sales.customer:update' }, <CustomerEditPage />)} />
        <Route path="/quotes" element={need({ ...QUOTE, permission: 'sales.quote:read' }, <QuotesPage />)} />
        <Route path="/quotes/new" element={need({ ...QUOTE, permission: 'sales.quote:create' }, <QuoteEditPage />)} />
        <Route path="/quotes/:id" element={need({ ...QUOTE, permission: 'sales.quote:read' }, <QuoteDetailPage />)} />
        <Route path="/quotes/:id/edit" element={need({ ...QUOTE, permission: 'sales.quote:update' }, <QuoteEditPage />)} />
        <Route path="/orders" element={need({ ...ORDER, permission: 'sales.order:read' }, <OrdersPage />)} />
        <Route path="/orders/new" element={need({ ...ORDER, permission: 'sales.order:create' }, <OrderEditPage />)} />
        <Route path="/orders/:id" element={need({ ...ORDER, permission: 'sales.order:read' }, <OrderDetailPage />)} />
        <Route path="/orders/:id/edit" element={need({ ...ORDER, permission: 'sales.order:update' }, <OrderEditPage />)} />
        {/* 受注書・注文請書。出すのは受注を直せる人 */}
        <Route path="/orders/:id/acknowledgements/new" element={need({ ...ORDER, permission: 'sales.order:update' }, <OrderAckNewPage />)} />
        <Route path="/order-acks/:id" element={need({ ...ORDER, permission: 'sales.order:read' }, <OrderAckDetailPage />)} />
        <Route path="/deliveries" element={need({ ...DELIVERY, permission: 'sales.delivery:read' }, <DeliveriesPage />)} />
        <Route path="/deliveries/:id" element={need({ ...DELIVERY, permission: 'sales.delivery:read' }, <DeliveryDetailPage />)} />
        <Route path="/invoices" element={need({ ...INVOICE, permission: 'sales.invoice:read' }, <InvoicesPage />)} />
        <Route path="/invoices/new" element={need({ ...INVOICE, permission: 'sales.invoice:create' }, <InvoiceNewPage />)} />
        <Route path="/invoices/:id" element={need({ ...INVOICE, permission: 'sales.invoice:read' }, <InvoiceDetailPage />)} />
        {/* 返還請求書（適格返還請求書。返品・値引き）。作るのは請求書を発行できる人 */}
        <Route path="/invoices/:id/credit-notes/new" element={need({ ...INVOICE, permission: 'sales.invoice:issue' }, <CreditNoteNewPage />)} />
        <Route path="/credit-notes/:id" element={need({ ...INVOICE, permission: 'sales.invoice:read' }, <CreditNoteDetailPage />)} />
        {/* 返還請求書の申請（承認が要る設定のとき。承認されるまで発行しない） */}
        <Route path="/credit-note-requests/:id" element={need({ ...INVOICE, permission: 'sales.invoice:read' }, <CreditRequestPage />)} />
        <Route path="/payments" element={need({ ...INVOICE, permission: 'sales.payment:read' }, <PaymentsPage />)} />
        <Route path="/payments/new" element={need({ ...INVOICE, permission: 'sales.payment:create' }, <PaymentNewPage />)} />
        {/* 領収書。出すのは入金を登録できる人 */}
        <Route path="/payments/:id/receipts/new" element={need({ ...INVOICE, permission: 'sales.payment:create' }, <ReceiptNewPage />)} />
        <Route path="/receipts/:id" element={need({ ...INVOICE, permission: 'sales.payment:read' }, <ReceiptDetailPage />)} />
        <Route path="/sales/report" element={need({ permission: 'sales.report:read', module: 'sales' }, <SalesReportPage />)} />
        {/* 営業日報（見える範囲は業務の側で絞る） */}
        <Route path="/sales-reports" element={need({ permission: 'sales.dailyreport:read', module: 'sales_report' }, <SalesDailyReportsPage />)} />
        <Route path="/sales-reports/new" element={need({ permission: 'sales.dailyreport:write', module: 'sales_report' }, <SalesDailyReportEditPage />)} />
        <Route path="/sales-reports/:id" element={need({ permission: 'sales.dailyreport:read', module: 'sales_report' }, <SalesDailyReportDetailPage />)} />
        <Route path="/sales-reports/:id/edit" element={need({ permission: 'sales.dailyreport:write', module: 'sales_report' }, <SalesDailyReportEditPage />)} />
        {/* 定期請求（作られるのは、いつもの請求書の下書き） */}
        <Route path="/recurring-invoices" element={need({ permission: 'sales.recurring:read', module: 'recurring_invoice' }, <RecurringListPage />)} />
        <Route path="/recurring-invoices/new" element={need({ permission: 'sales.recurring:write', module: 'recurring_invoice' }, <RecurringEditPage />)} />
        <Route path="/recurring-invoices/:id" element={need({ permission: 'sales.recurring:read', module: 'recurring_invoice' }, <RecurringDetailPage />)} />
        <Route path="/recurring-invoices/:id/edit" element={need({ permission: 'sales.recurring:write', module: 'recurring_invoice' }, <RecurringEditPage />)} />

        {/* --- 購買（買う側）。支払は記録だけで、振込も口座引落しもしない --- */}
        <Route path="/suppliers" element={need(SUPPLIER, <SuppliersPage />)} />
        <Route path="/suppliers/new" element={need({ ...SUPPLIER, permission: 'purchase.supplier:create' }, <SupplierEditPage />)} />
        <Route path="/suppliers/:id" element={need(SUPPLIER, <SupplierDetailPage />)} />
        <Route path="/suppliers/:id/edit" element={need({ ...SUPPLIER, permission: 'purchase.supplier:update' }, <SupplierEditPage />)} />

        <Route path="/purchase-orders" element={need({ ...PURCHASE, permission: 'purchase.order:read' }, <PurchaseOrdersPage />)} />
        <Route path="/purchase-orders/new" element={need({ ...PURCHASE, permission: 'purchase.order:create' }, <PurchaseOrderEditPage />)} />
        {/* 在庫の不足・受注から発注の下書きを作る（連携。使わない会社では口の側で断る） */}
        <Route path="/purchase-orders/from-stock" element={need({ ...PURCHASE, permission: 'purchase.order:create' }, <PurchaseFromStockPage />)} />
        <Route path="/orders/:id/purchase" element={need({ ...PURCHASE, permission: 'purchase.order:create' }, <PurchaseFromSalesOrderPage />)} />
        <Route path="/purchase-orders/:id" element={need({ ...PURCHASE, permission: 'purchase.order:read' }, <PurchaseOrderDetailPage />)} />
        <Route path="/purchase-orders/:id/edit" element={need({ ...PURCHASE, permission: 'purchase.order:create' }, <PurchaseOrderEditPage />)} />

        <Route path="/goods-receipts" element={need({ ...PURCHASE, permission: 'purchase.receipt:read' }, <GoodsReceiptsPage />)} />
        <Route path="/goods-receipts/new" element={need({ ...PURCHASE, permission: 'purchase.receipt:create' }, <GoodsReceiptEditPage />)} />
        <Route path="/goods-receipts/:id" element={need({ ...PURCHASE, permission: 'purchase.receipt:read' }, <GoodsReceiptDetailPage />)} />
        <Route path="/goods-receipts/:id/edit" element={need({ ...PURCHASE, permission: 'purchase.receipt:create' }, <GoodsReceiptEditPage />)} />

        <Route path="/purchases" element={need({ ...PURCHASE, permission: 'purchase.purchase:read' }, <PurchasesPage />)} />
        <Route path="/purchases/new" element={need({ ...PURCHASE, permission: 'purchase.purchase:create' }, <PurchaseEditPage />)} />
        <Route path="/purchases/:id" element={need({ ...PURCHASE, permission: 'purchase.purchase:read' }, <PurchaseDetailPage />)} />
        <Route path="/purchases/:id/edit" element={need({ ...PURCHASE, permission: 'purchase.purchase:create' }, <PurchaseEditPage />)} />

        <Route path="/payables" element={need({ ...PURCHASE, permission: 'purchase.payable:read' }, <PayablesPage />)} />
        <Route path="/payables/:id" element={need({ ...PURCHASE, permission: 'purchase.payable:read' }, <PayableDetailPage />)} />
        <Route path="/supplier-payments" element={need({ ...PURCHASE, permission: 'purchase.payable:read' }, <SupplierPaymentsPage />)} />
        <Route path="/supplier-payments/new" element={need({ ...PURCHASE, permission: 'purchase.payment:create' }, <SupplierPaymentEditPage />)} />
        <Route path="/supplier-payments/:id" element={need({ ...PURCHASE, permission: 'purchase.payable:read' }, <SupplierPaymentDetailPage />)} />
        <Route path="/supplier-payments/:id/edit" element={need({ ...PURCHASE, permission: 'purchase.payment:create' }, <SupplierPaymentEditPage />)} />

        <Route path="/attendance" element={need({ ...ATT, permission: 'attendance.record:read' }, <AttendancePage />)} />
        <Route path="/attendance/team" element={need({ ...ATT, permission: 'attendance.record:read', wideScope: true }, <AttendanceTeamPage />)} />
        <Route path="/attendance/close" element={need({ ...ATT, permission: 'attendance.month:close' }, <AttendanceClosePage />)} />
        <Route path="/attendance/unconfirmed" element={need({ ...ATT, permission: 'attendance.record:update' }, <AttendanceUnconfirmedPage />)} />
        <Route path="/attendance/settings" element={need({ ...ATT, permission: 'attendance.setting:update' }, <AttendanceSettingsPage />)} />
        <Route path="/attendance/patterns" element={need({ ...ATT, permission: 'attendance.setting:update' }, <AttendancePatternsPage />)} />
        <Route path="/attendance/corrections/:id" element={need({ ...ATT, permission: 'attendance.record:read' }, <CorrectionPage />)} />
        <Route path="/leave" element={need({ ...LEAVE, permission: 'leave.request:read' }, <LeavePage />)} />
        {/* 休暇の管理は、付与の権限の人と、休暇を見られる範囲が自分より広い承認者（見るだけの表示）が開く。欄ごとの権限は画面で確かめる */}
        <Route path="/leave/admin" element={need({ ...LEAVE, permission: ['leave.grant:manage', 'leave.request:read'], wideScope: true }, <LeaveAdminPage />)} />
        <Route path="/leave/requests/:id" element={need({ ...LEAVE, permission: 'leave.request:read' }, <LeaveRequestPage />)} />
        <Route path="/schedule" element={need({ permission: 'schedule.event:read', module: 'schedule' }, <SchedulePage />)} />
        {/* 予定の代理（自分の予定をほかの人に任せる）。任せる・取り消すのは持ち主（サーバーで確かめる） */}
        <Route path="/schedule/delegations" element={need({ permission: 'schedule.event:read', module: 'schedule' }, <ScheduleDelegationsPage />)} />
        <Route path="/rooms" element={need({ permission: 'schedule.event:read', module: 'room' }, <RoomsPage />)} />
        <Route path="/board" element={need({ ...BOARD, permission: 'board.post:read' }, <BoardPage />)} />
        <Route path="/board/new" element={need({ ...BOARD, permission: 'board.post:create' }, <BoardEditPage />)} />
        <Route path="/board/:id" element={need({ ...BOARD, permission: 'board.post:read' }, <BoardPostPage />)} />
        <Route path="/board/:id/edit" element={need({ ...BOARD, permission: 'board.post:create' }, <BoardEditPage />)} />
        {/* 社内メール。見られるのは自分の箱のメールと自分の下書きだけ。書くのは ?draft=ID で続きから */}
        <Route path="/mail" element={need(MAIL_READ, <MailListPage key="inbox" folder="inbox" />)} />
        <Route path="/mail/unread" element={need(MAIL_READ, <MailListPage key="unread" folder="unread" />)} />
        <Route path="/mail/sent" element={need(MAIL_READ, <MailListPage key="sent" folder="sent" />)} />
        <Route path="/mail/drafts" element={need(MAIL_CREATE, <MailListPage key="drafts" folder="drafts" />)} />
        <Route path="/mail/trash" element={need(MAIL_READ, <MailListPage key="trash" folder="trash" />)} />
        <Route path="/mail/attachments" element={need(MAIL_READ, <MailListPage key="attachments" folder="attachments" />)} />
        <Route path="/mail/compose" element={need(MAIL_CREATE, <MailComposePage />)} />
        <Route path="/mail/messages/:id" element={need(MAIL_READ, <MailDetailPage />)} />

        <Route path="/projects" element={need({ permission: 'project.project:read', module: 'project' }, <ProjectsPage />)} />
        <Route path="/projects/:id" element={need({ permission: 'project.project:read', module: 'project' }, <ProjectDetailPage />)} />
        <Route path="/process" element={need({ permission: 'process.task:read', module: 'process' }, <GanttPage />)} />
        <Route path="/work-logs" element={need({ permission: 'cost.worklog:create', module: 'cost' }, <WorkLogPage />)} />
        {/* 勤怠と作業時間の突き合わせ（連携。原価へは足さない） */}
        <Route path="/cost/attendance" element={need({ permission: 'cost.report:read', module: 'cost' }, <AttendanceCostPage />)} />
        <Route path="/inventory" element={need({ permission: 'inventory.item:read', module: 'inventory' }, <InventoryPage />)} />
        <Route path="/inventory/items/:id" element={need({ permission: 'inventory.item:read', module: 'inventory' }, <ItemDetailPage />)} />
        <Route path="/inventory/adjustments" element={need({ permission: 'inventory.item:read', module: 'inventory' }, <AdjustmentsPage />)} />
        <Route path="/cost" element={need({ permission: 'cost.report:read', module: 'cost' }, <CostPage />)} />
        <Route path="/expenses" element={need({ ...EXPENSE, permission: 'expense.claim:read' }, <ExpensesPage />)} />
        <Route path="/expenses/summary" element={need({ ...EXPENSE, permission: 'expense.claim:read' }, <ExpenseSummaryPage />)} />
        <Route path="/expenses/new" element={need({ ...EXPENSE, permission: 'expense.claim:create' }, <ExpenseEditPage />)} />
        <Route path="/expenses/:id" element={need({ ...EXPENSE, permission: 'expense.claim:read' }, <ExpenseDetailPage />)} />
        <Route path="/expenses/:id/edit" element={need({ ...EXPENSE, permission: 'expense.claim:create' }, <ExpenseEditPage />)} />
        <Route path="/equipment" element={need({ permission: 'equipment.item:read', module: 'equipment' }, <EquipmentPage />)} />
        <Route path="/equipment/:id" element={need({ permission: 'equipment.item:read', module: 'equipment' }, <EquipmentDetailPage />)} />
        <Route path="/vehicles" element={need({ permission: 'vehicle.vehicle:read', module: 'vehicle' }, <VehiclesPage />)} />
        <Route path="/vehicles/:id" element={need({ permission: 'vehicle.vehicle:read', module: 'vehicle' }, <VehicleDetailPage />)} />
        <Route path="/claims" element={need({ ...CLAIM, permission: 'claim.claim:read' }, <ClaimsPage />)} />
        <Route path="/claims/new" element={need({ ...CLAIM, permission: 'claim.claim:create' }, <ClaimEditPage />)} />
        <Route path="/claims/:id" element={need({ ...CLAIM, permission: 'claim.claim:read' }, <ClaimDetailPage />)} />
        <Route path="/claims/:id/edit" element={need({ ...CLAIM, permission: 'claim.claim:update' }, <ClaimEditPage />)} />
        <Route path="/deadlines" element={need({ permission: 'deadline.item:read', module: 'deadline' }, <DeadlinesPage />)} />

        <Route path="/documents" element={need({ permission: 'documents.file:read', module: 'documents' }, <DocumentsPage />)} />
        <Route path="/links" element={need({ permission: 'links.link:read', module: 'links' }, <LinksPage />)} />
        {/* 電子取引データの保存（電子帳簿保存法 7 条）。見られない記録は、開いてもサーバーが 404 で答える */}
        <Route path="/etrans" element={need(ETRANS, <EtransPage />)} />
        <Route path="/etrans/documents" element={need(ETRANS, <EtransDocsPage />)} />
        <Route path="/etrans/:id" element={need(ETRANS, <EtransDetailPage />)} />
        {/* 給与・会計ソフト連携。締めた勤怠と、承認した仕訳だけを渡す */}
        <Route path="/integrations/payroll" element={need(INTEG_PAYROLL, <PayrollExportPage />)} />
        <Route path="/integrations/payroll/templates" element={need(INTEG_TEMPLATE, <PayrollTemplatesPage />)} />
        <Route path="/integrations/accounting" element={need(INTEG_ACCOUNTING, <AccountingPage />)} />
        <Route path="/settings/integrations" element={need(INTEG_CONNECTION, <IntegrationConnectionsPage />)} />

        <Route path="/settings/company" element={need({ permission: 'core.company:read' }, <CompanyPage />)} />
        <Route path="/settings/users" element={need({ permission: 'core.user:read' }, <UsersPage />)} />
        <Route path="/settings/users/:id/access" element={need({ allOf: ['core.user:read', 'core.role:read'] }, <UserAccessPage />)} />
        {/* ログインの失敗の記録と、任せた「ユーザーの管理」の範囲の確かめ */}
        <Route path="/settings/security" element={need({ permission: 'core.user:read' }, <SecurityPage />)} />
        <Route path="/settings/roles" element={need({ permission: 'core.role:read' }, <RolesPage />)} />
        <Route path="/settings/approval" element={need({ permission: 'approval.route:read' }, <ApprovalSettingsPage />)} />
        <Route path="/settings/notifications" element={need({ permission: 'notification.rule:manage' }, <NotificationRulesPage />)} />
        {/* 全員の予定の代理の一覧と取り消し（管理者。付けることはできない） */}
        <Route path="/settings/schedule-delegations" element={need({ permission: 'schedule.delegation:manage', module: 'schedule' }, <ScheduleDelegationsAdminPage />)} />
        <Route path="/settings/modules" element={need({ permission: 'core.module:read' }, <ModulesPage />)} />
        {/* 業務のつながり（連携）。使う連携だけを選ぶ */}
        <Route path="/settings/bizlinks" element={need({ permission: 'core.setting:read' }, <BizLinkPage />)} />
        {/* 資金繰り。請求書か買掛のどちらかを見られる人（中身は権限のある側だけ出す） */}
        <Route path="/cashflow" element={need({ permission: ['sales.invoice:read', 'purchase.payable:read'] }, <CashflowPage />)} />
        <Route path="/settings/network" element={need({ permission: 'core.network:read' }, <NetworkPage />)} />
        <Route path="/settings/backup" element={need({ permission: 'backup.archive:read' }, <BackupPage />)} />
        {/* 同じ PC での復元の案内（10 の手順） */}
        <Route path="/settings/backup/restore" element={need({ permission: 'backup.archive:restore' }, <RestoreWizardPage />)} />
        {/* ごみ箱と、会社のデータの全消去 */}
        <Route path="/settings/trash" element={need({ permission: 'trash.item:read' }, <TrashPage />)} />
        <Route path="/settings/erase" element={need({ permission: 'company.data:erase' }, <EraseWizardPage />)} />
        {/* 操作履歴の下に、ウイルス検査の状態と受け付けなかったファイルを並べる */}
        <Route path="/settings/audit" element={need({ permission: 'audit.log:read' }, <><AuditPage /><FileScanPanel /></>)} />
        {/* 社内メールの設定（上限・保持・統計）と監査（理由を入れ、見るたびに記録） */}
        <Route
          path="/settings/mail"
          element={need({ permission: ['mail.admin:manage', 'mail.admin:retention', 'mail.admin:stats'], module: 'mail' }, <MailSettingsPage />)}
        />
        <Route path="/settings/mail-audit" element={need({ permission: 'mail.admin:audit', module: 'mail' }, <MailAuditPage />)} />
        {/* 帳票の社外送信と、その設定（社内メールとは別） */}
        <Route path="/outbound" element={need({ permission: 'outbound.mail:send' }, <OutboundSendPage />)} />
        <Route
          path="/settings/outbound"
          element={need({ permission: ['outbound.mail:manage', 'outbound.notice:manage'] }, <OutboundSettingsPage />)}
        />
        <Route path="/settings/search" element={need({ permission: 'search.index:manage' }, <SearchIndexPage />)} />

        <Route path="*" element={<NotFoundPage />} />
      </Route>
    </Routes>
  )
}
