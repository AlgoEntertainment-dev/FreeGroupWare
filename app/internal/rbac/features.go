package rbac

// 人ごとに使える機能（管理者が「この人だけ個別に設定する」ときの単位）。
//
//   - 機能は、既存の権限のまとまり。人ごとの設定も、役割と同じ権限の文字列で持つ（権限の仕組みを別に作らない）
//   - 段階は「利用不可・閲覧のみ・作成・変更可能」。承認・削除・確定・管理などの強い操作は、別の印で選ぶ
//     （作成・変更を選んでも、強い操作は付かない）
//   - 見える範囲（自分・部署・全社）は役割で決まる。個人の設定では広げない（DeriveScopes）
//   - 会社で使っていない機能は、個人の設定だけでは使えない（経路のモジュールの確認はそのまま）

import (
	"fmt"
	"sort"
)

// Level は機能ごとの段階。
type Level string

const (
	LevelNone  Level = "none"
	LevelRead  Level = "read"
	LevelWrite Level = "write"
)

// Valid は既知の段階かを返す。
func (l Level) Valid() bool { return l == LevelNone || l == LevelRead || l == LevelWrite }

// StrongKind は強い操作の種類（画面で分けて示す）。
type StrongKind string

const (
	StrongApprove StrongKind = "approve" // 承認
	StrongDelete  StrongKind = "delete"  // 削除・取消
	StrongConfirm StrongKind = "confirm" // 確定（発行・精算・締め・調整）
	StrongExport  StrongKind = "export"  // まとめての持ち出し
	StrongManage  StrongKind = "manage"  // 管理・設定
)

// StrongOp は、段階とは別に選ぶ強い操作。
type StrongOp struct {
	Perm  string     `json:"perm"`
	Label string     `json:"label"`
	Kind  StrongKind `json:"kind"`
}

// Feature は業務の機能 1 つ。
type Feature struct {
	Key    string `json:"key"`
	Group  string `json:"group"`
	Label  string `json:"label"`
	Module string `json:"module,omitempty"`
	// Read は「閲覧のみ」で付く権限。Write は「作成・変更可能」で、閲覧の分に加えて付く権限
	Read   []string   `json:"read,omitempty"`
	Write  []string   `json:"write,omitempty"`
	Strong []StrongOp `json:"strong,omitempty"`
	// 段階の説明（例: 勤怠の「作成・変更可能」は「打刻・修正の申請」）
	ReadLabel  string `json:"read_label,omitempty"`
	WriteLabel string `json:"write_label,omitempty"`
	// NeedsForWrite は、作成・変更するときに要る、ほかの機能の閲覧（例: 見積 → お客様の閲覧。お客様の変更は付けない）
	NeedsForWrite []string `json:"needs_for_write,omitempty"`
	// AlwaysRead は、閲覧がだれにでも付く基本の権限の機能（部署・会社情報）。閲覧を外せない
	AlwaysRead bool   `json:"always_read,omitempty"`
	Note       string `json:"note,omitempty"`
	// family は、見える範囲を決める役割の権限のまとまり（販売・勤怠・休暇・経費・社員）
	family string
}

// Levels は、この機能で選べる段階（利用不可・閲覧のみ・作成・変更可能のうち、意味のあるもの）。
func (f Feature) Levels() []Level {
	out := []Level{}
	if !f.AlwaysRead {
		out = append(out, LevelNone)
	}
	if len(f.Read) > 0 || f.AlwaysRead {
		out = append(out, LevelRead)
	}
	if len(f.Write) > 0 {
		out = append(out, LevelWrite)
	}
	return out
}

// Allows は、その段階を選べるかを返す。
func (f Feature) Allows(l Level) bool {
	for _, v := range f.Levels() {
		if v == l {
			return true
		}
	}
	return false
}

// permsFor は段階で付く権限（強い操作を除く）。
func (f Feature) permsFor(l Level) []string {
	switch l {
	case LevelRead:
		return append([]string{}, f.Read...)
	case LevelWrite:
		return append(append([]string{}, f.Read...), f.Write...)
	default:
		return nil
	}
}

// allPerms は、この機能に属する権限すべて（段階と強い操作）。
func (f Feature) allPerms() []string {
	out := append(append([]string{}, f.Read...), f.Write...)
	for _, s := range f.Strong {
		out = append(out, s.Perm)
	}
	return out
}

// StrongNeedsLevel は、強い操作を選ぶのに、閲覧以上が要るか（見られないものを消す・確定することはさせない）。
func (f Feature) StrongNeedsLevel() bool { return len(f.Read) > 0 || len(f.Write) > 0 }

// FeatureGroups は、画面に出す業務の区分の順番。
var FeatureGroups = []string{"申請・承認", "販売", "購買", "勤怠・休暇", "予定・掲示板", "ものづくり・管理", "資料・リンク", "組織", "管理"}

const (
	familySales      = "sales"
	familyAttendance = "attendance"
	familyLeave      = "leave"
	familyExpense    = "expense"
	familyEmployee   = "employee"
)

// Features は、人ごとに選べる機能の一覧（業務の区分の順）。
var Features = []Feature{
	// --- 申請・承認 ---
	{
		Key: "approve", Group: "申請・承認", Label: "申請の承認",
		Strong: []StrongOp{{PermApprovalApprove, "頼まれた申請を承認・差戻し・却下する", StrongApprove}},
		Note:   "承認ルートで承認する人に選ばれたときに使います。申請する・自分の申請を見る・取り下げるは、役割のまま使えます。",
	},

	// --- 販売 ---
	{
		Key: "customer", Group: "販売", Label: "お客様", Module: "customer", family: familySales,
		Read: []string{PermCustomerRead}, Write: []string{PermCustomerCreate, PermCustomerUpdate},
		Strong: []StrongOp{{PermCustomerDelete, "お客様を削除する", StrongDelete}},
	},
	{
		Key: "quote", Group: "販売", Label: "見積", Module: "quote", family: familySales,
		Read: []string{PermQuoteRead}, Write: []string{PermQuoteCreate, PermQuoteUpdate},
		NeedsForWrite: []string{"customer"},
	},
	{
		Key: "order", Group: "販売", Label: "受注", Module: "order", family: familySales,
		Read: []string{PermOrderRead}, Write: []string{PermOrderCreate, PermOrderUpdate},
		Strong:        []StrongOp{{PermOrderCancel, "受注を取り消す", StrongDelete}},
		NeedsForWrite: []string{"customer"},
	},
	{
		Key: "delivery", Group: "販売", Label: "納品", Module: "delivery", family: familySales,
		Read: []string{PermDeliveryRead}, Write: []string{PermDeliveryCreate},
		Strong:        []StrongOp{{PermDeliveryCancel, "納品を取り消す", StrongDelete}},
		NeedsForWrite: []string{"order"},
	},
	{
		Key: "invoice", Group: "販売", Label: "請求書", Module: "invoice", family: familySales,
		Read: []string{PermInvoiceRead}, Write: []string{PermInvoiceCreate},
		WriteLabel: "請求書を作る（下書き）",
		Strong: []StrongOp{
			{PermInvoiceIssue, "請求書を発行する（確定）", StrongConfirm},
			{PermInvoiceCancel, "請求書を取り消す", StrongDelete},
		},
		NeedsForWrite: []string{"customer"},
	},
	{
		Key: "payment", Group: "販売", Label: "入金", Module: "invoice", family: familySales,
		Read: []string{PermPaymentRead}, Write: []string{PermPaymentCreate},
		Strong: []StrongOp{{PermPaymentDelete, "入金を取り消す", StrongDelete}},
	},
	{
		Key: "report", Group: "販売", Label: "売上集計", Module: "sales", family: familySales,
		Read: []string{PermSalesReport},
	},
	{
		Key: "sales_report", Group: "販売", Label: "営業日報", Module: "sales_report", family: familySales,
		Read: []string{PermSalesDailyReportRead}, Write: []string{PermSalesDailyReportWrite},
		WriteLabel: "日報を書く・提出する",
		Strong: []StrongOp{
			{PermSalesDailyReportReadAll, "ほかの人の日報を見る", StrongManage},
			{PermSalesDailyReportReview, "日報を確認する・差し戻す", StrongConfirm},
		},
		NeedsForWrite: []string{"customer"},
	},
	{
		Key: "recurring", Group: "販売", Label: "定期請求", Module: "recurring_invoice", family: familySales,
		Read: []string{PermRecurringRead}, Write: []string{PermRecurringWrite},
		WriteLabel:    "定期請求を作る・変える",
		Strong:        []StrongOp{{PermRecurringRun, "止める・再開する・いま作る（確定）", StrongConfirm}},
		NeedsForWrite: []string{"invoice"},
	},

	// --- 購買 ---
	{
		Key: "supplier", Group: "購買", Label: "仕入先", Module: "supplier",
		Read: []string{PermSupplierRead}, Write: []string{PermSupplierCreate, PermSupplierUpdate},
		Strong: []StrongOp{{PermSupplierDelete, "仕入先を削除する", StrongDelete}},
	},
	{
		Key: "purchase_order", Group: "購買", Label: "発注", Module: "purchase",
		Read: []string{PermPurchaseOrderRead}, Write: []string{PermPurchaseOrderCreate},
		WriteLabel: "発注を作る（下書き）",
		Strong: []StrongOp{
			{PermPurchaseOrderIssue, "発注書を出す（確定）", StrongConfirm},
			{PermPurchaseOrderCancel, "発注を取り消す", StrongDelete},
		},
		NeedsForWrite: []string{"supplier"},
	},
	{
		Key: "goods_receipt", Group: "購買", Label: "入荷・検収", Module: "purchase",
		Read: []string{PermGoodsReceiptRead}, Write: []string{PermGoodsReceiptCreate},
		WriteLabel:    "入荷・検収を登録する",
		Strong:        []StrongOp{{PermGoodsReceiptCancel, "入荷・検収を取り消す（在庫も戻す）", StrongDelete}},
		NeedsForWrite: []string{"purchase_order"},
	},
	{
		Key: "purchase", Group: "購買", Label: "仕入", Module: "purchase",
		Read: []string{PermPurchaseRead}, Write: []string{PermPurchaseCreate},
		WriteLabel: "仕入を作る（下書き）",
		Strong: []StrongOp{
			{PermPurchaseConfirm, "仕入を計上する（確定。買掛が立つ）", StrongConfirm},
			{PermPurchaseCancel, "仕入を取り消す", StrongDelete},
		},
		NeedsForWrite: []string{"supplier"},
	},
	{
		Key: "payable", Group: "購買", Label: "買掛・支払", Module: "purchase",
		Read: []string{PermPayableRead}, Write: []string{PermSupplierPaymentAdd},
		WriteLabel:    "支払を記録する",
		Strong:        []StrongOp{{PermSupplierPaymentDel, "支払の記録を取り消す", StrongDelete}},
		NeedsForWrite: []string{"purchase"},
	},

	// --- 勤怠・休暇 ---
	{
		Key: "attendance", Group: "勤怠・休暇", Label: "勤怠", Module: "attendance", family: familyAttendance,
		Read: []string{PermAttendanceRead}, Write: []string{PermAttendancePunch, PermAttendanceCorrect},
		WriteLabel: "打刻・修正の申請",
		Strong: []StrongOp{
			{PermAttendanceEdit, "勤怠を直接修正する（ほかの人の分を含む）", StrongManage},
			{PermAttendanceClose, "月の締めをする", StrongConfirm},
			{PermAttendanceReclose, "締めの解除・締め直しをする（給与計算へ渡したあとの直し）", StrongConfirm},
			{PermAttendanceSetting, "勤怠の会社設定・勤務の型・会社カレンダーを変える", StrongManage},
			{PermAttendanceWorkSystem, "確定した変形労働時間制の対象期間（勤務日・勤務時間）を変える", StrongConfirm},
			{PermAttendanceLocation, "打刻の位置情報（GPS打刻）を見る", StrongManage},
		},
	},
	{
		Key: "leave", Group: "勤怠・休暇", Label: "休暇", Module: "leave", family: familyLeave,
		Read: []string{PermLeaveRead}, Write: []string{PermLeaveRequest},
		WriteLabel: "休暇の申請",
		Strong:     []StrongOp{{PermLeaveManage, "休暇を付与する・休暇の種類を管理する", StrongManage}},
	},

	// --- 予定・掲示板 ---
	{
		Key: "schedule", Group: "予定・掲示板", Label: "予定", Module: "schedule",
		Read: []string{PermScheduleRead}, Write: []string{PermScheduleCreate},
		Strong: []StrongOp{
			{PermScheduleManage, "ほかの人の予定（非公開の予定を除く）・全社の予定を管理する", StrongManage},
			{PermScheduleDelegationManage, "全員の予定の代理を見る・取り消す（付けるのは持ち主だけ）", StrongManage},
		},
	},
	{
		Key: "room", Group: "予定・掲示板", Label: "会議室", Module: "room",
		Read: []string{PermScheduleRead}, Write: []string{PermRoomReserve},
		WriteLabel: "予約する",
		Strong:     []StrongOp{{PermRoomManage, "会議室・応接室を登録・変更する", StrongManage}},
		Note:       "会議室の空きは「予定を見る」権限で見ます（会議室を閲覧にすると、予定も見られます）。",
	},
	{
		Key: "board", Group: "予定・掲示板", Label: "掲示板", Module: "board",
		Read: []string{PermBoardRead}, Write: []string{PermBoardCreate},
		WriteLabel: "投稿する",
		Strong:     []StrongOp{{PermBoardManage, "ほかの人の投稿を変更・削除・固定する", StrongManage}},
	},
	// 社内メール。管理・統計の権限でも、他人のメールの件名・本文・宛先・既読の状況は見られない
	{
		Key: "mail", Group: "予定・掲示板", Label: "社内メール", Module: "mail",
		Read: []string{PermMailRead}, ReadLabel: "見る（自分の受信・送信済み・ごみ箱）",
		Write: []string{PermMailCreate}, WriteLabel: "書く・送る・返信する",
		Strong: []StrongOp{
			{PermMailManage, "社内メールの設定（添付・宛先の上限）を変える", StrongManage},
			{PermMailSendAll, "全員宛てに送る", StrongManage},
			{PermMailRetention, "保持の期間（ごみ箱の日数・最低の保持の日数）を変える", StrongManage},
			{PermMailStats, "会社全体の統計を見る（件数と容量だけ）", StrongManage},
			{PermMailAudit, "監査する（他人のメールを読む。理由を入れ、見るたびに記録）", StrongManage},
			{PermMailPurge, "会社全体から完全に消す（再認証が要る）", StrongDelete},
		},
		Note: "他人のメールは、監査の権限を持つ人が「社内メールの監査」の画面で理由を入れたときだけ見られます（管理・統計の権限では見られません）。",
	},

	// --- ものづくり・管理 ---
	{
		Key: "project", Group: "ものづくり・管理", Label: "案件", Module: "project",
		Read: []string{PermProjectRead}, Write: []string{PermProjectCreate, PermProjectUpdate},
		Strong: []StrongOp{{PermProjectDelete, "案件を削除する", StrongDelete}},
	},
	{
		Key: "process", Group: "ものづくり・管理", Label: "作業工程", Module: "process",
		Read: []string{PermTaskRead}, Write: []string{PermTaskUpdate},
		WriteLabel: "工程を登録・変更する（進み具合・実績）",
	},
	{
		Key: "worklog", Group: "ものづくり・管理", Label: "作業時間の記録", Module: "cost",
		Write: []string{PermWorkLog}, WriteLabel: "自分の作業時間を記録する",
	},
	{
		Key: "inventory", Group: "ものづくり・管理", Label: "在庫", Module: "inventory",
		Read: []string{PermItemRead}, Write: []string{PermStockMove, PermItemManage},
		WriteLabel: "入庫・出庫・品目の登録",
		Strong:     []StrongOp{{PermStockAdjust, "棚卸の差の調整を申請する", StrongConfirm}},
	},
	{
		Key: "cost", Group: "ものづくり・管理", Label: "原価・粗利", Module: "cost",
		Read: []string{PermCostRead}, Write: []string{PermCostEntry},
		WriteLabel: "外注費などの直接費を登録する",
		Strong:     []StrongOp{{PermLaborRate, "労務費の単価を管理する（給与に関わる情報）", StrongManage}},
	},
	{
		Key: "expense", Group: "ものづくり・管理", Label: "経費", Module: "expense", family: familyExpense,
		Read: []string{PermExpenseRead}, Write: []string{PermExpenseCreate},
		WriteLabel: "経費を申請する",
		Strong:     []StrongOp{{PermExpenseSettle, "経費を精算済みにする（確定）", StrongConfirm}},
	},
	{
		Key: "equipment", Group: "ものづくり・管理", Label: "備品", Module: "equipment",
		Read: []string{PermEquipmentRead}, Write: []string{PermEquipmentLoan},
		WriteLabel: "持ち出す・返す",
		Strong:     []StrongOp{{PermEquipmentManage, "備品を登録・変更・削除する（点検の記録を含む）", StrongManage}},
	},
	{
		Key: "vehicle", Group: "ものづくり・管理", Label: "車両", Module: "vehicle",
		Read: []string{PermVehicleRead}, Write: []string{PermVehicleUse},
		WriteLabel: "予約する・運転の記録をつける",
		Strong:     []StrongOp{{PermVehicleManage, "車両を登録・変更・削除する", StrongManage}},
	},
	{
		Key: "claim", Group: "ものづくり・管理", Label: "クレーム", Module: "claim",
		Read: []string{PermClaimRead}, Write: []string{PermClaimCreate, PermClaimUpdate},
		WriteLabel: "受け付ける・対応を記録する",
		Strong:     []StrongOp{{PermClaimDelete, "クレームを削除する", StrongDelete}},
	},
	{
		Key: "deadline", Group: "ものづくり・管理", Label: "期限通知", Module: "deadline",
		Read:   []string{PermDeadlineRead},
		Strong: []StrongOp{{PermDeadlineManage, "期限通知の設定を変える", StrongManage}},
	},

	// --- 資料・リンク。見られる範囲は、資料・リンクの対象部署と役割の閲覧の範囲で決まる ---
	{
		Key: "documents", Group: "資料・リンク", Label: "共有資料", Module: "documents",
		Read: []string{PermDocumentRead}, ReadLabel: "閲覧・ダウンロード",
		Write: []string{PermDocumentCreate}, WriteLabel: "追加",
		Strong: []StrongOp{
			{PermDocumentUpdate, "資料の情報（名前・説明・種類・部署・タグ・フォルダ）を変える", StrongManage},
			{PermDocumentVersionCreate, "新しい版に差し替える", StrongConfirm},
			{PermDocumentFolderManage, "フォルダ・資料の種類を作る・変える", StrongManage},
			{PermDocumentDelete, "資料を削除する", StrongDelete},
			{PermDocumentRestore, "過去の版に戻す", StrongConfirm},
			{PermDocumentManageAll, "すべての部署の資料を見る・管理する", StrongManage},
		},
		Note: "見られる資料は、資料の対象部署と、役割の見える範囲で決まります（すべての部署の資料を管理する人を除く）。",
	},
	{
		Key: "links", Group: "資料・リンク", Label: "リンク", Module: "links",
		Read: []string{PermLinkRead}, ReadLabel: "見る",
		Write: []string{PermLinkManage}, WriteLabel: "登録・変更・削除（管理）",
		Note: "見られるリンクは、リンクの対象部署と、役割の見える範囲で決まります。",
	},
	// 電子取引データの保存（電子帳簿保存法 7 条）
	{
		Key: "etrans", Group: "資料・リンク", Label: "電子取引データ", Module: "etrans",
		Read: []string{PermEtransRead}, ReadLabel: "見る・元ファイルを開く",
		Write: []string{PermEtransCreate}, WriteLabel: "登録する",
		Strong: []StrongOp{
			{PermEtransCorrect, "訂正する・元ファイルを差し替える（理由が要る）", StrongManage},
			{PermEtransDelete, "削除する（ごみ箱へ。理由が要る）", StrongDelete},
			{PermEtransExport, "税務調査用にまとめて出力する", StrongExport},
			{PermEtransSetting, "保存期間などの設定を変える", StrongManage},
		},
		Note: "見られる記録は、記録の担当部署と、役割の見える範囲で決まります。登録したあとの元ファイルは、理由を入れて差し替えるときだけ新しい版になり、前の版は残ります。",
	},

	// 給与・会計ソフトとの連携
	{
		Key: "integration", Group: "資料・リンク", Label: "給与・会計ソフト連携", Module: "integration",
		Read: []string{PermIntegrationJournalRead}, ReadLabel: "仕訳の候補と対応表を見る",
		Write: []string{PermIntegrationJournalBuild}, WriteLabel: "仕訳の候補を作る",
		Strong: []StrongOp{
			{PermIntegrationPayrollExport, "締めた勤怠を給与ソフト向けに書き出す", StrongExport},
			{PermIntegrationJournalApprove, "仕訳の候補を承認する", StrongApprove},
			{PermIntegrationJournalExport, "承認した仕訳を会計ソフト向けに書き出す", StrongExport},
			{PermIntegrationTemplateManage, "書き出しのひな型と会計の対応表を設定する", StrongManage},
			{PermIntegrationConnectionManage, "相手のサービスとの連携を設定する・つなぐ・解除する", StrongManage},
			{PermIntegrationSend, "給与・会計ソフトへ API で送る", StrongConfirm},
		},
		Note: "給与ソフトへ渡せるのは、締めた月の勤怠だけです。会計の仕訳は、会社ごとの対応表で勘定科目と税区分を決めてから、" +
			"内容を確かめて承認したものだけを渡します。会計の画面は会社全体の数字を扱うため、その権限の見える範囲が「全社」の方だけが使えます。",
	},

	// 帳票の社外送信と社外通知。社内メールとは別（社内メールは社内専用のまま）
	{
		Key: "outbound", Group: "資料・リンク", Label: "帳票の社外送信",
		Read: []string{PermOutboundHistory}, ReadLabel: "送信の履歴を見る",
		Write: []string{PermOutboundSend}, WriteLabel: "確定した帳票を取引先へ送る",
		Strong: []StrongOp{
			{PermOutboundManage, "送り方・上限・送らない宛先を設定する（送信の停止を含む）", StrongManage},
			{PermOutboundNotice, "社外通知（承認待ち・36 協定など）を有効にする・止める", StrongManage},
		},
		Note: "送れるのは、発行（確定）した帳票を見られる範囲の人だけです。送るのは発行した時点の内容で、" +
			"1 通につき宛先は 1 件だけです（CC・BCC は使いません）。社内メールとは別の仕組みで、混ざりません。",
	},

	// --- 組織 ---
	{
		Key: "employee", Group: "組織", Label: "社員名簿", Module: "employee", family: familyEmployee,
		Read: []string{PermEmployeeRead}, Write: []string{PermEmployeeCreate, PermEmployeeUpdate},
		Strong: []StrongOp{
			{PermEmployeeDelete, "社員を削除する", StrongDelete},
			{PermEmployeeConfidential, "管理者限定の項目（生年月日・緊急連絡先など）を見る", StrongManage},
		},
	},
	{
		Key: "department", Group: "組織", Label: "部署", AlwaysRead: true,
		Write:  []string{PermDepartmentCreate, PermDepartmentUpdate},
		Strong: []StrongOp{{PermDepartmentDelete, "部署を削除する", StrongDelete}},
		Note:   "部署の名前は、だれでも見られます（担当や範囲を選ぶため）。",
	},

	// --- 管理（見るだけでも管理の情報のため、変更はすべて強い操作として選ぶ） ---
	{
		Key: "company", Group: "管理", Label: "会社情報", AlwaysRead: true,
		Strong: []StrongOp{{PermCompanyUpdate, "会社情報を変える", StrongManage}},
		Note:   "会社情報は、だれでも見られます（帳票に使うため）。",
	},
	{Key: "settings", Group: "管理", Label: "基本設定", Read: []string{PermSettingRead}, Strong: []StrongOp{{PermSettingUpdate, "基本設定を変える", StrongManage}}},
	{
		Key: "users", Group: "管理", Label: "ユーザー", Read: []string{PermUserRead},
		Strong: []StrongOp{
			{PermUserCreate, "ユーザーを追加する", StrongManage},
			{PermUserUpdate, "ユーザーを変更する（役割・有効・無効）", StrongManage},
			{PermUserResetPassword, "ユーザーのパスワードを再設定する", StrongManage},
			{PermUserDelete, "ユーザーを削除する", StrongDelete},
		},
	},
	{
		Key: "roles", Group: "管理", Label: "役割と権限", Read: []string{PermRoleRead},
		Strong: []StrongOp{{PermRoleUpdate, "役割の権限・人ごとの使える機能を変える", StrongManage}},
	},
	{Key: "approval_routes", Group: "管理", Label: "承認設定", Read: []string{PermApprovalRouteRead}, Strong: []StrongOp{{PermApprovalRouteWrite, "承認ルートを設定する", StrongManage}}},
	{Key: "notification_rules", Group: "管理", Label: "お知らせの宛先", Strong: []StrongOp{{PermNotificationRuleManage, "お知らせの宛先を設定する", StrongManage}}},
	{Key: "modules", Group: "管理", Label: "使う機能の選択", Read: []string{PermModuleRead}, Strong: []StrongOp{{PermModuleUpdate, "会社で使う機能を切り替える", StrongManage}}},
	{Key: "network", Group: "管理", Label: "接続設定", Read: []string{PermNetworkRead}, Strong: []StrongOp{{PermNetworkUpdate, "接続設定（社内LAN公開）を変える", StrongManage}}},
	{
		Key: "backup", Group: "管理", Label: "バックアップ", Read: []string{PermBackupRead},
		Strong: []StrongOp{
			{PermBackupCreate, "バックアップを作る", StrongManage},
			{PermBackupRestore, "バックアップから復元する", StrongManage},
		},
	},
	{Key: "audit", Group: "管理", Label: "操作履歴", Strong: []StrongOp{{PermAuditRead, "操作履歴を見る", StrongManage}}},
	// ごみ箱。見られるのは、その種類を見られる人の分だけ。完全削除は取り消せない強い操作（再認証と会社名の入力が要る）
	{
		Key: "trash", Group: "管理", Label: "ごみ箱", Read: []string{PermTrashRead}, ReadLabel: "ごみ箱を見る",
		Strong: []StrongOp{
			{PermTrashRestore, "ごみ箱から戻す", StrongManage},
			{PermTrashSetting, "ごみ箱から戻せる期間を変える", StrongManage},
			{PermTrashPurge, "ごみ箱から完全に削除する（元に戻せない）", StrongDelete},
		},
		Note: "自分で削除したものは、ごみ箱の権限が無くても、削除の権限があるあいだは戻せます。",
	},
	{
		Key: "company_erase", Group: "管理", Label: "会社のデータの全消去",
		Strong: []StrongOp{{PermCompanyErase, "会社のデータをすべて消す（元に戻せない）", StrongDelete}},
		Note:   "初期では、だれにも付いていません。付けるときは、必要な人だけに付けてください。",
	},
	{Key: "export_all", Group: "管理", Label: "データのまとめての持ち出し", Strong: []StrongOp{{PermExportAll, "すべてのデータをまとめて取り出す", StrongExport}}},
	{Key: "demo", Group: "管理", Label: "お試し用データ", Strong: []StrongOp{{PermDemoManage, "お試し用データを入れる・消す", StrongManage}}},
	{Key: "search_index", Group: "管理", Label: "検索の索引", Strong: []StrongOp{{PermSearchIndexManage, "検索の索引の状況を見て、作り直す", StrongManage}}},
}

// BasicPermissions は、だれにでも要る基本の権限。個別に設定した人も、役割のもの（範囲も役割のまま）を使う。
var BasicPermissions = []string{
	PermDashboardRead,
	PermNotificationRead,
	PermApprovalRead, PermApprovalSubmit, PermApprovalWithdraw,
	PermDelegationRead, PermDelegationWrite,
	PermAttachmentRead, PermAttachmentCreate, PermAttachmentDelete,
	PermCompanyRead, PermDepartmentRead,
}

// UnusedPermissions は、定義はあるが使う場面の無い権限（人ごとの設定では付けない）。
var UnusedPermissions = []string{PermQuoteDelete, PermRoleCreate, PermRoleDelete}

// IsBasicPermission は基本の権限かを返す。
func IsBasicPermission(perm string) bool {
	for _, p := range BasicPermissions {
		if p == perm {
			return true
		}
	}
	return false
}

// FeatureByKey は機能を探す。
func FeatureByKey(key string) (Feature, bool) {
	for _, f := range Features {
		if f.Key == key {
			return f, true
		}
	}
	return Feature{}, false
}

// FeaturesOfPermission は、権限が属する機能（予定を見る権限のように、2 つの機能に属するものがある）。
func FeaturesOfPermission(perm string) []Feature {
	var out []Feature
	for _, f := range Features {
		for _, p := range f.allPerms() {
			if p == perm {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// Source は、個別の設定の権限がどこから来たか。
type Source string

const (
	SourceChosen   Source = "chosen"   // 管理者が選んだ
	SourceRequired Source = "required" // 選んだ操作に要るため足した閲覧
	SourceBasic    Source = "basic"    // 役割から引き継ぐ基本の権限
)

// Choice は、個別に設定するときの選択（機能ごとの段階と、強い操作）。
type Choice struct {
	Levels map[string]Level `json:"features"`
	Strong []string         `json:"strong"`
}

// Addition は、選んだ操作に要るため足した閲覧（画面で知らせる）。
type Addition struct {
	Feature string `json:"feature"`
	Because string `json:"because"`
}

// ChoiceError は、選択の誤り（機能の鍵 → 説明）。
type ChoiceError struct {
	Fields map[string]string
}

func (e *ChoiceError) Error() string {
	return fmt.Sprintf("使える機能の指定に誤りがあります（%d 件）", len(e.Fields))
}

// ChoicePermissions は、選択を権限へ変える。
//
// 作成・変更に要るほかの機能の閲覧（見積 → お客様）は足し、足したものを返す。足すのは閲覧だけで、変更や強い操作は付けない。
// 強い操作は、その機能を閲覧以上にしているときだけ選べる（見られないものを消す・確定することはさせない）。
func ChoicePermissions(c Choice) (map[string]Source, []Addition, error) {
	verr := &ChoiceError{Fields: map[string]string{}}
	perms := map[string]Source{}
	levels := map[string]Level{}

	for key, level := range c.Levels {
		f, ok := FeatureByKey(key)
		if !ok {
			verr.Fields[key] = "この機能はありません。"
			continue
		}
		if !level.Valid() || !f.Allows(level) {
			verr.Fields[key] = fmt.Sprintf("「%s」では、この段階を選べません。", f.Label)
			continue
		}
		levels[key] = level
		for _, p := range f.permsFor(level) {
			perms[p] = SourceChosen
		}
	}

	for _, perm := range c.Strong {
		owners := FeaturesOfPermission(perm)
		var owner *Feature
		for i := range owners {
			for _, s := range owners[i].Strong {
				if s.Perm == perm {
					owner = &owners[i]
				}
			}
		}
		if owner == nil {
			verr.Fields[perm] = "この操作は、ここでは選べません。"
			continue
		}
		if owner.StrongNeedsLevel() && !owner.AlwaysRead {
			if l := levels[owner.Key]; l != LevelRead && l != LevelWrite {
				verr.Fields[perm] = fmt.Sprintf("「%s」を閲覧のみ以上にしてから選んでください。", owner.Label)
				continue
			}
		}
		perms[perm] = SourceChosen
	}
	if len(verr.Fields) > 0 {
		return nil, nil, verr
	}

	// 作成・変更に要る閲覧を足す（すでに閲覧以上なら足さない）
	var added []Addition
	keys := make([]string, 0, len(levels))
	for k := range levels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if levels[key] != LevelWrite {
			continue
		}
		f, _ := FeatureByKey(key)
		for _, need := range f.NeedsForWrite {
			nf, ok := FeatureByKey(need)
			if !ok {
				continue
			}
			missing := false
			for _, p := range nf.Read {
				if _, have := perms[p]; !have {
					missing = true
					perms[p] = SourceRequired
				}
			}
			if missing {
				added = append(added, Addition{Feature: need, Because: key})
			}
		}
	}
	return perms, added, nil
}

// DeriveScopes は、個別に設定した人の実際の権限（範囲つき）を作る。
//
//   - 基本の権限は、役割のもの（範囲も役割のまま）。役割に無ければ付けない
//   - 選んだ権限・要る閲覧の範囲は、役割から決める（個人の設定で部署の閲覧範囲を広げない）:
//     役割に同じ権限があればその範囲 → 同じ機能の権限があればそのいちばん広い範囲 →
//     同じまとまり（販売・勤怠・休暇・経費・社員）の権限があればそのいちばん広い範囲 → どれも無ければ自分のみ
func DeriveScopes(role map[string]Scope, chosen map[string]Source) map[string]Scope {
	out := map[string]Scope{}
	for _, p := range BasicPermissions {
		if s, ok := role[p]; ok {
			out[p] = s
		}
	}
	widest := func(perms []string) (Scope, bool) {
		var best Scope
		found := false
		for _, p := range perms {
			if s, ok := role[p]; ok && (!found || s.rank() > best.rank()) {
				best, found = s, true
			}
		}
		return best, found
	}
	for perm := range chosen {
		if s, ok := role[perm]; ok {
			out[perm] = s
			continue
		}
		features := FeaturesOfPermission(perm)
		var same []string
		family := ""
		for _, f := range features {
			same = append(same, f.allPerms()...)
			if f.family != "" {
				family = f.family
			}
		}
		if s, ok := widest(same); ok {
			out[perm] = s
			continue
		}
		if family != "" {
			var fam []string
			for _, f := range Features {
				if f.family == family {
					fam = append(fam, f.allPerms()...)
				}
			}
			if s, ok := widest(fam); ok {
				out[perm] = s
				continue
			}
		}
		out[perm] = ScopeSelf
	}
	return out
}

// FeatureState は、ある人の機能ごとの状態（画面の表示・保存の前の確認に使う）。
type FeatureState struct {
	Key        string   `json:"key"`
	Level      Level    `json:"level"`
	Strong     []string `json:"strong"`
	Scope      Scope    `json:"scope,omitempty"`
	ScopeLabel string   `json:"scope_label,omitempty"`
}

// StatesFromPermissions は、権限（範囲つき）から機能ごとの段階・強い操作・範囲を読み取る。
// 役割の設定を引き継ぐ人の表示と、「この人だけ個別に設定する」を選んだときのはじめの値に使う。
func StatesFromPermissions(perms map[string]Scope) []FeatureState {
	out := make([]FeatureState, 0, len(Features))
	for _, f := range Features {
		st := FeatureState{Key: f.Key, Level: LevelNone, Strong: []string{}}
		hasAny := func(list []string) bool {
			for _, p := range list {
				if _, ok := perms[p]; ok {
					return true
				}
			}
			return false
		}
		switch {
		case hasAny(f.Write):
			st.Level = LevelWrite
		case hasAny(f.Read) || f.AlwaysRead:
			st.Level = LevelRead
		}
		for _, s := range f.Strong {
			if _, ok := perms[s.Perm]; ok {
				st.Strong = append(st.Strong, s.Perm)
			}
		}
		var best Scope
		for _, p := range f.allPerms() {
			if s, ok := perms[p]; ok && s.rank() > best.rank() {
				best = s
			}
		}
		if best != "" && f.family != "" {
			st.Scope = best
			st.ScopeLabel = best.Label()
		}
		out = append(out, st)
	}
	return out
}

// ChoiceFromPermissions は、権限から「個別に設定する」の選択を作る（役割の設定を引き継いでいた人を切り替えるときのはじめの値）。
func ChoiceFromPermissions(perms map[string]Scope) Choice {
	c := Choice{Levels: map[string]Level{}, Strong: []string{}}
	for _, st := range StatesFromPermissions(perms) {
		f, _ := FeatureByKey(st.Key)
		// 閲覧がだれにでも付く機能（部署・会社情報）は、作成・変更のときだけ選択に入れる
		if st.Level == LevelWrite || (st.Level == LevelRead && !f.AlwaysRead) {
			c.Levels[st.Key] = st.Level
		}
		c.Strong = append(c.Strong, st.Strong...)
	}
	return c
}
