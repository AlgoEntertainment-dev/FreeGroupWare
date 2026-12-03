// Package rbac は権限（ロール）と部署スコープによるアクセス制御を担う。
//
// 原則
//   - 権限の判定は必ずサーバー側で行う。画面の出し分けは利便性のためだけであり、
//     アクセス制御の根拠にしない
//   - 部署スコープは SQL の WHERE 句に必ず反映する。取得後にフィルタしない
package rbac

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/store"
)

// ErrForbidden は権限不足を表す。HTTP 層はこれを 403 に対応づける。
var ErrForbidden = errors.New("この操作を行う権限がありません")

// ---------------------------------------------------------------------------
// スコープ
// ---------------------------------------------------------------------------

// Scope は「どの範囲のデータを扱えるか」を表す。
type Scope string

const (
	// ScopeSelf は自分自身に関するデータのみ。
	ScopeSelf Scope = "self"
	// ScopeDepartment は自分の所属部署のみ。
	ScopeDepartment Scope = "department"
	// ScopeDepartmentTree は自分の所属部署とその配下すべて。
	ScopeDepartmentTree Scope = "department_tree"
	// ScopeAll は全社。
	ScopeAll Scope = "all"
)

// rank は広さの順序。大きいほど広い。
func (s Scope) rank() int {
	switch s {
	case ScopeSelf:
		return 1
	case ScopeDepartment:
		return 2
	case ScopeDepartmentTree:
		return 3
	case ScopeAll:
		return 4
	default:
		return 0
	}
}

// Valid はスコープが既知の値かを返す。
func (s Scope) Valid() bool { return s.rank() > 0 }

// Covers は、この範囲が o の範囲をすべて含むか（同じか、より広いか）を返す。
func (s Scope) Covers(o Scope) bool { return o.Valid() && s.rank() >= o.rank() }

// Label は日本語の表示名を返す。
func (s Scope) Label() string {
	switch s {
	case ScopeSelf:
		return "自分のみ"
	case ScopeDepartment:
		return "自部署"
	case ScopeDepartmentTree:
		return "自部署と配下"
	case ScopeAll:
		return "全社"
	default:
		return string(s)
	}
}

// ---------------------------------------------------------------------------
// 権限の定義
//
// 文字列を各所に散らすと綴り違いに気づけないため、必ずここの定数を使う。
// 起動時に、ルートが要求する権限がこの一覧に含まれるかを検証する。
// ---------------------------------------------------------------------------

const (
	PermDashboardRead = "core.dashboard:read"

	PermCompanyRead   = "core.company:read"
	PermCompanyUpdate = "core.company:update"

	PermDepartmentRead   = "core.department:read"
	PermDepartmentCreate = "core.department:create"
	PermDepartmentUpdate = "core.department:update"
	PermDepartmentDelete = "core.department:delete"

	PermEmployeeRead         = "core.employee:read"
	PermEmployeeCreate       = "core.employee:create"
	PermEmployeeUpdate       = "core.employee:update"
	PermEmployeeDelete       = "core.employee:delete"
	PermEmployeeConfidential = "core.employee.confidential:read"

	PermUserRead          = "core.user:read"
	PermUserCreate        = "core.user:create"
	PermUserUpdate        = "core.user:update"
	PermUserDelete        = "core.user:delete"
	PermUserResetPassword = "core.user:reset_password"

	PermRoleRead   = "core.role:read"
	PermRoleCreate = "core.role:create"
	PermRoleUpdate = "core.role:update"
	PermRoleDelete = "core.role:delete"

	PermSettingRead   = "core.setting:read"
	PermSettingUpdate = "core.setting:update"

	PermModuleRead   = "core.module:read"
	PermModuleUpdate = "core.module:update"

	PermNetworkRead   = "core.network:read"
	PermNetworkUpdate = "core.network:update"

	PermAuditRead = "audit.log:read"

	PermApprovalRead       = "approval.request:read"
	PermApprovalSubmit     = "approval.request:submit"
	PermApprovalApprove    = "approval.request:approve"
	PermApprovalWithdraw   = "approval.request:withdraw"
	PermApprovalRouteRead  = "approval.route:read"
	PermApprovalRouteWrite = "approval.route:update"
	PermDelegationRead     = "approval.delegation:read"
	PermDelegationWrite    = "approval.delegation:update"

	PermNotificationRead       = "notification.item:read"
	PermNotificationRuleManage = "notification.rule:manage"

	PermAttachmentRead   = "attachment.file:read"
	PermAttachmentCreate = "attachment.file:create"
	PermAttachmentDelete = "attachment.file:delete"

	PermBackupRead    = "backup.archive:read"
	PermBackupCreate  = "backup.archive:create"
	PermBackupRestore = "backup.archive:restore"

	// PermExportAll は全データの一括持ち出し。影響が大きいため管理者のみ。
	PermExportAll = "core.export:all"
	// PermDemoManage はお試し用データの投入・削除。
	PermDemoManage = "core.demo:manage"

	// --- Phase 2: 販売 ---
	PermCustomerRead   = "sales.customer:read"
	PermCustomerCreate = "sales.customer:create"
	PermCustomerUpdate = "sales.customer:update"
	PermCustomerDelete = "sales.customer:delete"

	PermQuoteRead   = "sales.quote:read"
	PermQuoteCreate = "sales.quote:create"
	PermQuoteUpdate = "sales.quote:update"
	PermQuoteDelete = "sales.quote:delete"

	PermOrderRead   = "sales.order:read"
	PermOrderCreate = "sales.order:create"
	PermOrderUpdate = "sales.order:update"
	PermOrderCancel = "sales.order:cancel"

	PermDeliveryRead   = "sales.delivery:read"
	PermDeliveryCreate = "sales.delivery:create"
	PermDeliveryCancel = "sales.delivery:cancel"

	PermInvoiceRead   = "sales.invoice:read"
	PermInvoiceCreate = "sales.invoice:create"
	PermInvoiceIssue  = "sales.invoice:issue"
	PermInvoiceCancel = "sales.invoice:cancel"

	PermPaymentRead   = "sales.payment:read"
	PermPaymentCreate = "sales.payment:create"
	PermPaymentDelete = "sales.payment:delete"

	PermSalesReport = "sales.report:read"

	// --- 営業日報 ---
	PermSalesDailyReportRead  = "sales.dailyreport:read"
	PermSalesDailyReportWrite = "sales.dailyreport:write"
	// 他人の日報を見る（上長・管理者）
	PermSalesDailyReportReadAll = "sales.dailyreport:read_all"
	// 上長として確認・差し戻しをする
	PermSalesDailyReportReview = "sales.dailyreport:review"

	// --- 定期請求 ---
	PermRecurringRead  = "sales.recurring:read"
	PermRecurringWrite = "sales.recurring:write"
	// 一時停止・再開・終了と、手での生成
	PermRecurringRun = "sales.recurring:run"

	// --- Phase 2: 購買 ---
	PermSupplierRead   = "purchase.supplier:read"
	PermSupplierCreate = "purchase.supplier:create"
	PermSupplierUpdate = "purchase.supplier:update"
	PermSupplierDelete = "purchase.supplier:delete"

	PermPurchaseOrderRead   = "purchase.order:read"
	PermPurchaseOrderCreate = "purchase.order:create"
	PermPurchaseOrderIssue  = "purchase.order:issue"
	PermPurchaseOrderCancel = "purchase.order:cancel"

	PermGoodsReceiptRead   = "purchase.receipt:read"
	PermGoodsReceiptCreate = "purchase.receipt:create"
	PermGoodsReceiptCancel = "purchase.receipt:cancel"

	PermPurchaseRead    = "purchase.purchase:read"
	PermPurchaseCreate  = "purchase.purchase:create"
	PermPurchaseConfirm = "purchase.purchase:confirm"
	PermPurchaseCancel  = "purchase.purchase:cancel"

	PermPayableRead        = "purchase.payable:read"
	PermSupplierPaymentAdd = "purchase.payment:create"
	PermSupplierPaymentDel = "purchase.payment:cancel"

	// --- Phase 3: 人と予定 ---
	PermAttendancePunch   = "attendance.punch:create"
	PermAttendanceRead    = "attendance.record:read"
	PermAttendanceEdit    = "attendance.record:update"
	PermAttendanceCorrect = "attendance.correction:create"
	PermAttendanceClose   = "attendance.month:close"
	PermAttendanceSetting = "attendance.setting:update"
	// PermAttendanceReclose は、締めた月の締めを解除して締め直す（給与計算へ渡したあとの直しに関わるため、
	// 締めとは別に選ぶ強い操作）
	PermAttendanceReclose = "attendance.month:reclose"
	// PermAttendanceWorkSystem は、確定した変形労働時間制の対象期間（勤務日・勤務時間）を変える
	// （実績に合わせて基準をあとから変えられないようにするため、理由と履歴が要る強い操作）
	PermAttendanceWorkSystem = "attendance.worksystem:change"
	// PermAttendanceLocation は、打刻したときの位置情報（GPS 打刻）を見る
	PermAttendanceLocation = "attendance.location:read"

	PermLeaveRequest = "leave.request:create"
	PermLeaveRead    = "leave.request:read"
	PermLeaveManage  = "leave.grant:manage"

	PermScheduleRead   = "schedule.event:read"
	PermScheduleCreate = "schedule.event:create"
	PermScheduleManage = "schedule.event:manage"
	// PermScheduleDelegationManage は、全員の予定の代理を見て取り消す（管理者。付けるのは持ち主だけ）
	PermScheduleDelegationManage = "schedule.delegation:manage"
	PermRoomReserve              = "room.reservation:create"
	PermRoomManage               = "room.master:manage"

	PermBoardRead   = "board.post:read"
	PermBoardCreate = "board.post:create"
	PermBoardManage = "board.post:manage"

	// --- Phase 4: ものづくりと管理 ---
	PermProjectRead   = "project.project:read"
	PermProjectCreate = "project.project:create"
	PermProjectUpdate = "project.project:update"
	PermProjectDelete = "project.project:delete"
	PermTaskRead      = "process.task:read"
	PermTaskUpdate    = "process.task:update"

	PermItemRead    = "inventory.item:read"
	PermItemManage  = "inventory.item:manage"
	PermStockMove   = "inventory.stock:move"
	PermStockAdjust = "inventory.stock:adjust"

	PermCostRead  = "cost.report:read"
	PermCostEntry = "cost.entry:create"
	PermWorkLog   = "cost.worklog:create"
	PermLaborRate = "cost.rate:manage"

	PermExpenseCreate = "expense.claim:create"
	PermExpenseRead   = "expense.claim:read"
	PermExpenseSettle = "expense.claim:settle"

	PermEquipmentRead   = "equipment.item:read"
	PermEquipmentManage = "equipment.item:manage"
	PermEquipmentLoan   = "equipment.loan:create"

	PermVehicleRead   = "vehicle.vehicle:read"
	PermVehicleManage = "vehicle.vehicle:manage"
	PermVehicleUse    = "vehicle.use:create"

	PermClaimRead   = "claim.claim:read"
	PermClaimCreate = "claim.claim:create"
	PermClaimUpdate = "claim.claim:update"
	// PermClaimDelete はクレームの削除（対応の記録＝変更とは別に選ぶ強い操作）。
	PermClaimDelete = "claim.claim:delete"

	PermDeadlineRead   = "deadline.item:read"
	PermDeadlineManage = "deadline.rule:manage"

	// --- 資料・リンク。見られる資料・リンクは、対象部署と閲覧の範囲で決まる ---
	PermDocumentRead          = "documents.file:read"
	PermDocumentCreate        = "documents.file:create"
	PermDocumentUpdate        = "documents.file:update"
	PermDocumentVersionCreate = "documents.version:create"
	PermDocumentFolderManage  = "documents.folder:manage"
	PermDocumentDelete        = "documents.file:delete"
	PermDocumentRestore       = "documents.version:restore"
	// PermDocumentManageAll は、対象部署にかかわらず、すべての部署の資料を見て管理する（管理者向け）
	PermDocumentManageAll = "documents.all:manage"
	PermLinkRead          = "links.link:read"
	PermLinkManage        = "links.link:manage"

	// --- 社内メール。見られるのは自分の箱のメールだけ。他人のメールは、監査の権限を持つ人が
	// 監査の画面で理由を入れたときだけ（管理・統計の権限では、件名・本文・宛先・既読の状況を見られない） ---
	PermMailRead   = "mail.message:read"
	PermMailCreate = "mail.message:create"
	// PermMailSendAll は全員宛て送信（強い操作）
	PermMailSendAll = "mail.message:send_all"
	// PermMailManage は会社の社内メールの設定（添付・宛先の上限）
	PermMailManage = "mail.admin:manage"
	// PermMailPurge は会社全体からの完全削除（再認証が要る。初期ではだれにも付けない）
	PermMailPurge = "mail.admin:purge"
	// PermMailRetention は保持の期間（ごみ箱の日数・最低の保持の日数）の設定
	PermMailRetention = "mail.admin:retention"
	// PermMailStats は会社全体の統計（件数と容量だけ）
	PermMailStats = "mail.admin:stats"
	// PermMailAudit は社内メールの監査（他人のメールを読む。理由を入れ、見るたびに操作履歴に残る。初期ではだれにも付けない）
	PermMailAudit = "mail.admin:audit"

	// PermSearchIndexManage は、横断検索の索引の状況を見て、作り直す（管理者向け）。
	// 検索そのものは、ログインしていればだれでも使える（種類ごとに、その種類を見る権限で絞る）
	PermSearchIndexManage = "search.index:manage"
	// --- 削除の決まり。完全削除と会社のデータの全消去は強い操作（初期では、管理者の役割にも入れない） ---
	PermTrashRead    = "trash.item:read"
	PermTrashRestore = "trash.item:restore"
	PermTrashPurge   = "trash.item:purge"
	PermTrashSetting = "trash.setting:manage"
	PermCompanyErase = "company.data:erase"

	// --- 電子取引データの保存（電子帳簿保存法 7 条）。
	// 見られる範囲は、記録の担当部署と役割の範囲で決まる（範囲の外は「見つかりません」） ---
	PermEtransRead    = "etrans.record:read"
	PermEtransCreate  = "etrans.record:create"
	PermEtransCorrect = "etrans.record:correct"
	PermEtransDelete  = "etrans.record:delete"
	// PermEtransExport は、税務調査用の一括出力（索引の CSV と元ファイルをまとめて取り出す。強い操作）
	PermEtransExport = "etrans.audit:export"
	// PermEtransSetting は、保存期間などの会社の設定
	PermEtransSetting = "etrans.setting:manage"

	// --- 給与・会計ソフトとの連携。
	// 給与の書き出しは、勤怠を見られる範囲で絞る。会計は会社全体を扱うため「全社」の人だけ ---
	PermIntegrationPayrollExport = "integration.payroll:export"
	PermIntegrationJournalRead   = "integration.journal:read"
	PermIntegrationJournalBuild  = "integration.journal:build"
	// PermIntegrationJournalApprove は、仕訳の候補の内容を確かめて承認する
	PermIntegrationJournalApprove = "integration.journal:approve"
	PermIntegrationJournalExport  = "integration.journal:export"
	// PermIntegrationTemplateManage は、書き出しのひな型と会計の対応表の設定
	PermIntegrationTemplateManage = "integration.template:manage"
	// PermIntegrationConnectionManage は、相手のサービスとの連携の設定・認可・解除（管理者だけ）
	PermIntegrationConnectionManage = "integration.connection:manage"
	// PermIntegrationSend は、相手のサービスへ送る
	PermIntegrationSend = "integration.send:execute"

	// --- 帳票の社外送信と社外通知。社内メールとは別の権限。
	// 送れるのは、その帳票を見られる範囲の人だけ（範囲は送信の口でも確かめる。R-25） ---
	PermOutboundSend = "outbound.mail:send"
	// PermOutboundHistory は、社外へ送った記録を見る（見られる帳票の分だけ）
	PermOutboundHistory = "outbound.mail:history"
	// PermOutboundManage は、社外送信の設定（送り方・上限・送らない宛先・送信の停止）
	PermOutboundManage = "outbound.mail:manage"
	// PermOutboundNotice は、社外通知の設定（有効化・宛先の確かめ・試験送信・停止。会社管理者だけ）
	PermOutboundNotice = "outbound.notice:manage"
)

// AllPermissions は Phase 1 で定義されるすべての権限。
// 説明は管理画面のロール編集で表示する。
var AllPermissions = []PermissionDef{
	{PermDashboardRead, "ホーム画面を見る"},

	{PermCompanyRead, "会社情報を見る"},
	{PermCompanyUpdate, "会社情報を変更する"},

	{PermDepartmentRead, "部署を見る"},
	{PermDepartmentCreate, "部署を追加する"},
	{PermDepartmentUpdate, "部署を変更する"},
	{PermDepartmentDelete, "部署を削除する"},

	{PermEmployeeRead, "社員を見る"},
	{PermEmployeeCreate, "社員を登録する"},
	{PermEmployeeUpdate, "社員を変更する"},
	{PermEmployeeDelete, "社員を削除する"},
	{PermEmployeeConfidential, "社員の管理者限定項目（生年月日・緊急連絡先など）を見る"},

	{PermUserRead, "ユーザーを見る"},
	{PermUserCreate, "ユーザーを追加する"},
	{PermUserUpdate, "ユーザーを変更する"},
	{PermUserDelete, "ユーザーを削除する"},
	{PermUserResetPassword, "ユーザーのパスワードを再設定する"},

	{PermRoleRead, "役割（ロール）を見る"},
	{PermRoleCreate, "役割を追加する"},
	{PermRoleUpdate, "役割と権限を変更する"},
	{PermRoleDelete, "役割を削除する"},

	{PermSettingRead, "基本設定を見る"},
	{PermSettingUpdate, "基本設定を変更する"},

	{PermModuleRead, "モジュールの有効・無効を見る"},
	{PermModuleUpdate, "モジュールの有効・無効を切り替える"},

	{PermNetworkRead, "接続設定を見る"},
	{PermNetworkUpdate, "接続設定（社内LAN公開）を変更する"},

	{PermAuditRead, "操作履歴（監査ログ）を見る"},

	{PermApprovalRead, "申請を見る"},
	{PermApprovalSubmit, "申請する"},
	{PermApprovalApprove, "承認・差戻し・却下する"},
	{PermApprovalWithdraw, "自分の申請を取り下げる"},
	{PermApprovalRouteRead, "承認ルートを見る"},
	{PermApprovalRouteWrite, "承認ルートを設定する"},
	{PermDelegationRead, "代理承認の設定を見る"},
	{PermDelegationWrite, "代理承認を設定する"},

	{PermNotificationRead, "通知を見る"},
	{PermNotificationRuleManage, "お知らせの宛先（だれに届けるか）を設定する"},

	{PermAttachmentRead, "添付ファイルを見る"},
	{PermAttachmentCreate, "添付ファイルを追加する"},
	{PermAttachmentDelete, "添付ファイルを削除する"},

	{PermBackupRead, "バックアップの一覧を見る"},
	{PermBackupCreate, "バックアップを作成する"},
	{PermBackupRestore, "バックアップから復元する"},

	{PermExportAll, "すべてのデータをまとめて取り出す"},
	{PermDemoManage, "お試し用データを入れる・消す"},

	{PermSalesDailyReportRead, "自分の営業日報を見る"},
	{PermSalesDailyReportWrite, "営業日報を書く・提出する"},
	{PermSalesDailyReportReadAll, "ほかの人の営業日報を見る"},
	{PermSalesDailyReportReview, "営業日報を確認する・差し戻す"},

	{PermRecurringRead, "定期請求を見る"},
	{PermRecurringWrite, "定期請求を作る・変える"},
	{PermRecurringRun, "定期請求を止める・再開する・いま作る"},

	{PermSupplierRead, "仕入先を見る"},
	{PermSupplierCreate, "仕入先を登録する"},
	{PermSupplierUpdate, "仕入先を変更する"},
	{PermSupplierDelete, "仕入先を削除する"},

	{PermPurchaseOrderRead, "発注を見る"},
	{PermPurchaseOrderCreate, "発注を作る"},
	{PermPurchaseOrderIssue, "発注書を出す（確定）"},
	{PermPurchaseOrderCancel, "発注を取り消す"},

	{PermGoodsReceiptRead, "入荷・検収を見る"},
	{PermGoodsReceiptCreate, "入荷・検収を登録する"},
	{PermGoodsReceiptCancel, "入荷・検収を取り消す"},

	{PermPurchaseRead, "仕入を見る"},
	{PermPurchaseCreate, "仕入を作る（下書き）"},
	{PermPurchaseConfirm, "仕入を計上する（確定）"},
	{PermPurchaseCancel, "仕入を取り消す"},

	{PermPayableRead, "買掛・支払予定を見る"},
	{PermSupplierPaymentAdd, "支払を記録する"},
	{PermSupplierPaymentDel, "支払の記録を取り消す"},

	{PermCustomerRead, "顧客を見る"},
	{PermCustomerCreate, "顧客を登録する"},
	{PermCustomerUpdate, "顧客を変更する"},
	{PermCustomerDelete, "顧客を削除する"},

	{PermQuoteRead, "見積を見る"},
	{PermQuoteCreate, "見積を作る"},
	{PermQuoteUpdate, "見積を変更する"},
	{PermQuoteDelete, "見積を削除する"},

	{PermOrderRead, "受注を見る"},
	{PermOrderCreate, "受注を登録する"},
	{PermOrderUpdate, "受注を変更する"},
	{PermOrderCancel, "受注を取り消す"},

	{PermDeliveryRead, "納品を見る"},
	{PermDeliveryCreate, "納品を登録する"},
	{PermDeliveryCancel, "納品を取り消す"},

	{PermInvoiceRead, "請求を見る"},
	{PermInvoiceCreate, "請求書を作る"},
	{PermInvoiceIssue, "請求書を発行する"},
	{PermInvoiceCancel, "請求書を取り消す"},

	{PermPaymentRead, "入金を見る"},
	{PermPaymentCreate, "入金を登録する"},
	{PermPaymentDelete, "入金を取り消す"},

	{PermSalesReport, "売上の集計を見る"},

	{PermAttendancePunch, "打刻する（出勤・退勤・休憩）"},
	{PermAttendanceRead, "勤怠を見る"},
	{PermAttendanceEdit, "勤怠を直接修正する"},
	{PermAttendanceCorrect, "勤怠の修正を申請する"},
	{PermAttendanceClose, "勤怠の月次の締めをする"},
	{PermAttendanceReclose, "勤怠の締めの解除・締め直しをする"},
	{PermAttendanceSetting, "勤怠の会社設定・勤務の型・会社カレンダーを変更する"},
	{PermAttendanceWorkSystem, "確定した変形労働時間制の対象期間を変更する"},
	{PermAttendanceLocation, "打刻の位置情報（GPS打刻）を見る"},

	{PermLeaveRequest, "休暇を申請する"},
	{PermLeaveRead, "休暇の申請と残日数を見る"},
	{PermLeaveManage, "休暇を付与する・休暇の種類を管理する"},

	{PermScheduleRead, "予定を見る"},
	{PermScheduleCreate, "予定を登録する"},
	{PermScheduleManage, "ほかの人の予定（非公開の予定を除く）・全社の予定を管理する"},
	{PermScheduleDelegationManage, "全員の予定の代理を見る・取り消す"},
	{PermRoomReserve, "会議室・応接室を予約する"},
	{PermRoomManage, "会議室・応接室を登録・変更する"},

	{PermBoardRead, "掲示板を見る"},
	{PermBoardCreate, "掲示板に投稿する"},
	{PermBoardManage, "掲示板の投稿を管理する（ほかの人の投稿の変更・削除・固定）"},

	{PermProjectRead, "案件を見る"},
	{PermProjectCreate, "案件を登録する（受注から作る）"},
	{PermProjectUpdate, "案件を変更する"},
	{PermProjectDelete, "案件を削除する"},
	{PermTaskRead, "作業工程を見る"},
	{PermTaskUpdate, "作業工程を登録・変更する（進み具合・実績）"},

	{PermItemRead, "在庫を見る"},
	{PermItemManage, "品目を登録・変更する"},
	{PermStockMove, "在庫を出し入れする（入庫・出庫・案件での使用・引当）"},
	{PermStockAdjust, "棚卸の差の調整を申請する"},

	{PermCostRead, "案件の原価と粗利を見る"},
	{PermCostEntry, "外注費などの直接費を登録する"},
	{PermWorkLog, "作業の記録（案件ごとの作業時間）を登録する"},
	{PermLaborRate, "労務費の単価を管理する（給与に関わる情報）"},

	{PermExpenseCreate, "経費を申請する"},
	{PermExpenseRead, "経費の申請を見る"},
	{PermExpenseSettle, "経費を精算済みにする"},

	{PermEquipmentRead, "備品を見る"},
	{PermEquipmentManage, "備品を登録・変更する（点検の記録を含む）"},
	{PermEquipmentLoan, "備品を持ち出す・返す"},

	{PermVehicleRead, "車両を見る"},
	{PermVehicleManage, "車両を登録・変更する"},
	{PermVehicleUse, "車両を予約する・運転の記録をつける"},

	{PermClaimRead, "クレームの記録を見る"},
	{PermClaimCreate, "クレームを受け付ける"},
	{PermClaimUpdate, "クレームの対応を記録する"},
	{PermClaimDelete, "クレームを削除する"},

	{PermDeadlineRead, "期限の一覧を見る"},
	{PermDeadlineManage, "期限通知の設定を変更する"},

	{PermDocumentRead, "共有資料を見る・ダウンロードする（対象部署の資料）"},
	{PermDocumentCreate, "共有資料を追加する"},
	{PermDocumentUpdate, "共有資料の情報（名前・説明・種類・部署・タグ・フォルダ）を変える"},
	{PermDocumentVersionCreate, "共有資料を新しい版に差し替える"},
	{PermDocumentFolderManage, "共有資料のフォルダ・資料の種類を作る・変える"},
	{PermDocumentDelete, "共有資料を削除する"},
	{PermDocumentRestore, "共有資料を過去の版に戻す"},
	{PermDocumentManageAll, "すべての部署の共有資料を見る・管理する"},
	{PermLinkRead, "リンクを見る（対象部署のリンク）"},
	{PermLinkManage, "リンクを登録・変更・削除する"},

	{PermMailRead, "社内メールを見る（自分の受信・送信済み・ごみ箱・添付）"},
	{PermMailCreate, "社内メールを書く・送る・返信する（添付を含む）"},
	{PermMailSendAll, "社内メールを全員宛てに送る"},
	{PermMailManage, "社内メールの設定（添付・宛先の上限）を変える"},
	{PermMailPurge, "社内メールを会社全体から完全に消す（再認証が要る）"},
	{PermMailRetention, "社内メールの保持の期間（ごみ箱の日数・最低の保持の日数）を変える"},
	{PermMailStats, "社内メールの会社全体の統計を見る（件数と容量だけ）"},
	{PermMailAudit, "社内メールを監査する（他人のメールを読む。理由を入れ、見るたびに操作履歴に残る）"},

	{PermSearchIndexManage, "検索の索引の状況を見て、作り直す"},
	{PermTrashRead, "ごみ箱を見る（見られる種類の分だけ）"},
	{PermTrashRestore, "ごみ箱から戻す"},
	{PermTrashPurge, "ごみ箱から完全に削除する（元に戻せない。再認証と会社名の入力が要る）"},
	{PermTrashSetting, "ごみ箱から戻せる期間を変える"},
	{PermCompanyErase, "会社のデータをすべて消す（元に戻せない）"},

	{PermEtransRead, "電子取引データを見る・元ファイルを開く"},
	{PermEtransCreate, "電子取引データを登録する"},
	{PermEtransCorrect, "電子取引データを訂正する・元ファイルを差し替える（理由が要る）"},
	{PermEtransDelete, "電子取引データを削除する（ごみ箱へ。理由が要る）"},
	{PermEtransExport, "電子取引データを税務調査用にまとめて出力する"},
	{PermEtransSetting, "電子取引データの保存期間などの設定を変える"},

	{PermIntegrationPayrollExport, "締めた勤怠を給与ソフト向けに書き出す"},
	{PermIntegrationJournalRead, "会計の仕訳の候補と対応表を見る"},
	{PermIntegrationJournalBuild, "売上・入金・経費から会計の仕訳の候補を作る"},
	{PermIntegrationJournalApprove, "会計の仕訳の候補を承認する"},
	{PermIntegrationJournalExport, "承認した仕訳を会計ソフト向けに書き出す"},
	{PermIntegrationTemplateManage, "書き出しのひな型と会計の対応表を設定する"},
	{PermIntegrationConnectionManage, "給与・会計ソフトとの連携を設定する・つなぐ・解除する"},
	{PermIntegrationSend, "給与・会計ソフトへ API で送る"},

	{PermOutboundSend, "確定した帳票を取引先へメールで送る（見られる帳票だけ）"},
	{PermOutboundHistory, "帳票の社外送信の履歴を見る"},
	{PermOutboundManage, "社外送信の設定（送り方・上限・送らない宛先・送信の停止）を変える"},
	{PermOutboundNotice, "社外通知（承認待ち・36 協定など）を有効にする・宛先を確かめる・止める"},
}

// PermissionDef は権限とその説明。
type PermissionDef struct {
	Key         string `json:"key"`
	Description string `json:"description"`
}

// IsKnownPermission は権限が定義済みかを返す。
func IsKnownPermission(perm string) bool {
	for _, p := range AllPermissions {
		if p.Key == perm {
			return true
		}
	}
	return false
}

// RoleCodeAdmin は管理者ロールのコード。
const RoleCodeAdmin = "admin"

// ---------------------------------------------------------------------------
// Principal
// ---------------------------------------------------------------------------

// Principal はログイン中の利用者と、その持つ権限。
type Principal struct {
	UserID       int64
	LoginID      string
	DisplayName  string
	EmployeeID   *int64
	DepartmentID *int64
	Roles        []string

	// permission -> 最も広いスコープ
	perms map[string]Scope
}

// LoadPrincipal はユーザーの権限を読み込む。
func LoadPrincipal(ctx context.Context, q store.Queryer, userID int64) (*Principal, error) {
	p := &Principal{UserID: userID, perms: map[string]Scope{}}

	var (
		employeeID   sql.NullInt64
		departmentID sql.NullInt64
	)
	err := q.QueryRowContext(ctx, `
        SELECT u.login_id, u.display_name, u.employee_id, e.department_id
        FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE u.id = ? AND u.deleted_at IS NULL`, userID).
		Scan(&p.LoginID, &p.DisplayName, &employeeID, &departmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("利用者情報を読み込めません: %w", err)
	}
	if employeeID.Valid {
		v := employeeID.Int64
		p.EmployeeID = &v
	}
	if departmentID.Valid {
		v := departmentID.Int64
		p.DepartmentID = &v
	}

	// ロール
	rows, err := q.QueryContext(ctx, `
        SELECT r.code FROM user_role ur
        JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
        WHERE ur.user_id = ?
        ORDER BY r.sort_order, r.code`, userID)
	if err != nil {
		return nil, fmt.Errorf("役割を読み込めません: %w", err)
	}
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			_ = rows.Close()
			return nil, err
		}
		p.Roles = append(p.Roles, code)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 権限。役割の設定を引き継ぐ人は役割から、この人だけ個別に設定した人は個別の設定から（v_user_permission にまとめてある）。
	// 複数ロールを持つ場合は最も広いスコープを採用する
	prows, err := q.QueryContext(ctx, `SELECT permission, scope FROM v_user_permission WHERE user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("権限を読み込めません: %w", err)
	}
	defer func() { _ = prows.Close() }()

	for prows.Next() {
		var perm string
		var scope Scope
		if err := prows.Scan(&perm, &scope); err != nil {
			return nil, err
		}
		if cur, ok := p.perms[perm]; !ok || scope.rank() > cur.rank() {
			p.perms[perm] = scope
		}
	}
	return p, prows.Err()
}

// IsAdmin は管理者ロールを持つかを返す。
func (p *Principal) IsAdmin() bool {
	for _, r := range p.Roles {
		if r == RoleCodeAdmin {
			return true
		}
	}
	return false
}

// Can は権限を持つかと、そのスコープを返す。
func (p *Principal) Can(permission string) (Scope, bool) {
	s, ok := p.perms[permission]
	return s, ok
}

// Has は権限を持つかだけを返す。
func (p *Principal) Has(permission string) bool {
	_, ok := p.perms[permission]
	return ok
}

// Require は権限が無ければ ErrForbidden を返す。
func (p *Principal) Require(permission string) (Scope, error) {
	s, ok := p.perms[permission]
	if !ok {
		return "", fmt.Errorf("%w（必要な権限: %s）", ErrForbidden, permission)
	}
	return s, nil
}

// Permissions は保持する権限の一覧を返す（画面の出し分け用）。
func (p *Principal) Permissions() map[string]Scope {
	out := make(map[string]Scope, len(p.perms))
	for k, v := range p.perms {
		out[k] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// 部署スコープの解決
// ---------------------------------------------------------------------------

// Visibility はスコープを実際の絞り込み条件へ落とし込んだもの。
type Visibility struct {
	// All が true なら絞り込み不要（全社）。
	All bool
	// SelfOnly が true なら本人のデータだけ。
	SelfOnly bool
	// DepartmentIDs は見てよい部署。All / SelfOnly が false のときに使う。
	// 空スライスは「見える部署が無い」を意味し、結果は 0 件になる。
	DepartmentIDs []int64
	// UserID / EmployeeID は SelfOnly のときの対象。
	UserID     int64
	EmployeeID *int64
}

// Resolve はスコープを Visibility へ変換する。
func (p *Principal) Resolve(ctx context.Context, q store.Queryer, scope Scope) (Visibility, error) {
	v := Visibility{UserID: p.UserID, EmployeeID: p.EmployeeID}

	switch scope {
	case ScopeAll:
		v.All = true
		return v, nil

	case ScopeSelf:
		v.SelfOnly = true
		return v, nil

	case ScopeDepartment:
		if p.DepartmentID == nil {
			// 部署が未設定のユーザーは、部署スコープでは何も見えない。
			// 自分自身のデータだけは扱えるようにする。
			v.SelfOnly = true
			return v, nil
		}
		v.DepartmentIDs = []int64{*p.DepartmentID}
		return v, nil

	case ScopeDepartmentTree:
		if p.DepartmentID == nil {
			v.SelfOnly = true
			return v, nil
		}
		ids, err := DescendantDepartmentIDs(ctx, q, *p.DepartmentID)
		if err != nil {
			return v, err
		}
		v.DepartmentIDs = ids
		return v, nil

	default:
		return v, fmt.Errorf("不正なスコープです: %q", scope)
	}
}

// DescendantDepartmentIDs は指定部署とその配下すべての ID を返す。
//
// 再帰 CTE を使い、階層の深さに依存しないようにしている。
// 循環参照があっても無限ループしないよう、深さの上限を設けている。
func DescendantDepartmentIDs(ctx context.Context, q store.Queryer, rootID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `
        WITH RECURSIVE tree(id, depth) AS (
            SELECT id, 0 FROM department WHERE id = ? AND deleted_at IS NULL
            UNION
            SELECT d.id, tree.depth + 1
            FROM department d
            JOIN tree ON d.parent_id = tree.id
            WHERE d.deleted_at IS NULL AND tree.depth < 32
        )
        SELECT id FROM tree`, rootID)
	if err != nil {
		return nil, fmt.Errorf("部署の階層を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

// AncestorDepartmentIDs は指定部署と、その上の部署すべての ID を返す（資料・リンクの対象部署が、配下の人にも届くかの判定に使う）。
// 循環参照があっても無限ループしないよう、深さの上限を設けている。
func AncestorDepartmentIDs(ctx context.Context, q store.Queryer, id int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `
        WITH RECURSIVE up(id, parent_id, depth) AS (
            SELECT id, parent_id, 0 FROM department WHERE id = ? AND deleted_at IS NULL
            UNION
            SELECT d.id, d.parent_id, up.depth + 1
            FROM department d
            JOIN up ON d.id = up.parent_id
            WHERE d.deleted_at IS NULL AND up.depth < 32
        )
        SELECT id FROM up`, id)
	if err != nil {
		return nil, fmt.Errorf("部署の階層を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		ids = append(ids, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

// TargetReach は、対象部署を持つ記録（共有資料・リンク）について、権限 perms の範囲（いちばん広いもの）から、
// 見られる範囲と選べる部署を求める。
//   - all: 全社の範囲（対象部署にかかわらず見られる・どの部署も選べる）
//   - reach: 対象部署として届く部署。自分の部署と、その上の部署（上の部署あての記録は、配下の人にも届く）。
//     範囲が「自部署と配下」なら、配下の部署あての記録も見る
//   - own: 記録の対象部署に選べる部署（自分の部署。範囲が「自部署と配下」なら配下も）
//
// 部署が決まっていない人は、全社の範囲でなければ、全社向けの記録だけを見られる（reach・own は空）。
func (p *Principal) TargetReach(ctx context.Context, q store.Queryer, perms ...string) (all bool, reach, own []int64, err error) {
	var best Scope
	for _, perm := range perms {
		if s, ok := p.perms[perm]; ok && s.rank() > best.rank() {
			best = s
		}
	}
	if best == ScopeAll {
		return true, nil, nil, nil
	}
	if p.DepartmentID == nil || best == "" {
		return false, nil, nil, nil
	}
	up, err := AncestorDepartmentIDs(ctx, q, *p.DepartmentID)
	if err != nil {
		return false, nil, nil, err
	}
	reach, own = up, []int64{*p.DepartmentID}
	if best == ScopeDepartmentTree {
		down, err := DescendantDepartmentIDs(ctx, q, *p.DepartmentID)
		if err != nil {
			return false, nil, nil, err
		}
		seen := map[int64]bool{}
		reach = nil
		for _, id := range append(append([]int64{}, up...), down...) {
			if !seen[id] {
				seen[id] = true
				reach = append(reach, id)
			}
		}
		sort.Slice(reach, func(i, j int) bool { return reach[i] < reach[j] })
		own = down
	}
	return false, reach, own, nil
}

// DepartmentFilter は部署カラムに対する WHERE 条件を組み立てる。
//
// deptColumn / selfColumn は呼び出し側がリテラルで渡すこと（外部入力を渡さない）。
// selfColumn は SelfOnly のときに突き合わせる社員 ID のカラム名。
//
// 戻り値は "(...)" 形式の条件式とバインド引数。常に非空の条件を返すため、
// 呼び出し側は無条件に AND で連結できる。
func (v Visibility) DepartmentFilter(deptColumn, selfColumn string) (string, []any) {
	if v.All {
		return "1=1", nil
	}

	if v.SelfOnly {
		if selfColumn == "" || v.EmployeeID == nil {
			// 社員に紐づいていないユーザーは、自分のデータを特定できない
			return "1=0", nil
		}
		return selfColumn + " = ?", []any{*v.EmployeeID}
	}

	if len(v.DepartmentIDs) == 0 {
		return "1=0", nil
	}

	placeholders := make([]string, len(v.DepartmentIDs))
	args := make([]any, len(v.DepartmentIDs))
	for i, id := range v.DepartmentIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	return deptColumn + " IN (" + strings.Join(placeholders, ",") + ")", args
}

// AllowsDepartment は指定部署が可視範囲に含まれるかを返す。
func (v Visibility) AllowsDepartment(deptID *int64) bool {
	if v.All {
		return true
	}
	if v.SelfOnly {
		return false
	}
	if deptID == nil {
		return false
	}
	for _, id := range v.DepartmentIDs {
		if id == *deptID {
			return true
		}
	}
	return false
}

// AllowsEmployee は指定社員が可視範囲に含まれるかを返す。
func (v Visibility) AllowsEmployee(employeeID int64, deptID *int64) bool {
	if v.All {
		return true
	}
	if v.SelfOnly {
		return v.EmployeeID != nil && *v.EmployeeID == employeeID
	}
	return v.AllowsDepartment(deptID)
}
