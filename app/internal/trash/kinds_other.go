package trash

// 取消・無効化の種類と、削除不可の種類。
//
// どちらもごみ箱には入れない。確かめの API（GET /api/trash/check）が、削除できない理由と代わりの手続きを返す。
// 確定・連携した業務データ（伝票・在庫・原価・請求・承認・勤怠・操作履歴）の整合を壊さないため、既存の取消・逆の処理・訂正版のままで扱う。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

func otherKinds() []*Kind {
	return []*Kind{
		// --- 販売 ---
		{
			Key: "quote", Label: "見積", Class: ClassCancel, Table: "quote", Module: modules.Quote, ReadPerm: rbac.PermQuoteRead,
			ListPath: "/quotes", RecordPath: "/quotes/%d",
			Note:      "見積は削除しません（見積の番号と、出した内容の記録を残すため）。",
			Finalized: quoteFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "sales_order", Label: "受注", Class: ClassCancel, Table: "sales_order", Module: modules.Order, ReadPerm: rbac.PermOrderRead,
			ListPath: "/orders", RecordPath: "/orders/%d",
			Note:      "受注は削除せず、「受注を取り消す」で取り消します（番号と記録は残ります）。",
			Finalized: orderFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "delivery", Label: "納品", Class: ClassCancel, Table: "delivery", Module: modules.Delivery, ReadPerm: rbac.PermDeliveryRead,
			ListPath: "/deliveries", RecordPath: "/deliveries/%d",
			Note:      "納品は削除せず、「納品を取り消す」で取り消します（受注の納品済みの数量が戻ります）。",
			Finalized: deliveryFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "invoice", Label: "請求書", Class: ClassCancel, Table: "invoice", Module: modules.Invoice, ReadPerm: rbac.PermInvoiceRead,
			ListPath: "/invoices", RecordPath: "/invoices/%d",
			Note:      "請求書は削除しません（請求番号と、発行した内容の記録を残すため）。",
			Finalized: invoiceFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "credit_note", Label: "返還請求書", Class: ClassCancel, Table: "credit_note", Module: modules.Invoice,
			ReadPerm: rbac.PermInvoiceRead, ListPath: "/invoices", RecordPath: "/credit-notes/%d",
			Note:      "返還請求書（返品・値引きの適格返還請求書）は削除しません（お客様に出した内容の記録を残すため）。間違えたときは取り消して作り直します。",
			Finalized: creditNoteFinalized,
			Doc:       Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "order_ack", Label: "受注書・注文請書", Class: ClassCancel, Table: "order_ack", Module: modules.Order,
			ReadPerm: rbac.PermOrderRead, ListPath: "/orders", RecordPath: "/order-acks/%d",
			Note: "受注書・注文請書は削除しません（お客様に渡した内容の記録を残すため）。" +
				"間違えたときは取り消すか、新しい版を発行して差し替えます。",
			Finalized: orderAckFinalized,
			Doc:       Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "receipt", Label: "領収書", Class: ClassCancel, Table: "receipt", Module: modules.Invoice,
			ReadPerm: rbac.PermPaymentRead, ListPath: "/payments", RecordPath: "/receipts/%d",
			Note: "領収書は削除しません（お客様に渡した内容の記録を残すため）。" +
				"間違えたときは取り消して、同じ入金で作り直します。",
			Finalized: receiptFinalized,
			Doc:       Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "payment", Label: "入金", Class: ClassCancel, Table: "payment", Module: modules.Invoice, ReadPerm: rbac.PermPaymentRead,
			ListPath:     "/payments",
			Note:         "入金は削除せず、「入金を取り消す」で取り消します（請求書への充当〔消し込み〕も戻ります）。",
			Alternatives: []Alternative{{Label: "入金を取り消す", Description: "入金の一覧で、取り消す入金を選びます。", Path: "/payments"}},
			Doc:          Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "sales_report", Label: "売上集計", Class: ClassKeep, Module: modules.Sales, ReadPerm: rbac.PermSalesReport,
			ListPath: "/sales/report",
			Note:     "売上集計は、受注・納品・入金の記録から、見るたびに計算します（消すものはありません）。元の伝票を取り消すと、集計も変わります。",
			Doc:      Doc{Search: "×", Restore: "×", Purge: "×"},
		},

		// --- 申請・承認・お知らせ・社内メール ---
		{
			Key: "approval_request", Label: "申請", Class: ClassCancel, Table: "approval_request", ReadPerm: rbac.PermApprovalRead,
			ListPath: "/approvals", RecordPath: "/approvals/%d",
			Note:      "申請は削除しません（承認の経過を残すため）。",
			Finalized: approvalFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "approval_action", Label: "承認の記録", Class: ClassKeep, Table: "approval_action", ReadPerm: rbac.PermApprovalRead,
			ListPath: "/approvals",
			Note:     "承認・差戻し・却下・取下げの記録は、だれがいつ判断したかの証拠のため、消せません（追記だけ）。",
			Doc:      Doc{Search: "△（申請の項目として）", Restore: "×", Purge: "×"},
		},
		{
			Key: "notification", Label: "お知らせ", Class: ClassKeep, Table: "notification", ReadPerm: rbac.PermNotificationRead,
			ListPath: "/notifications",
			Note:     "お知らせは消しません（「既読にする」で一覧から片付きます）。元の記録を完全に削除すると、その記録へのお知らせも消えます。",
			Doc:      Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "notification_rule_target", Label: "お知らせの宛先の設定", Class: ClassCancel, Table: "notification_rule_target",
			ReadPerm: rbac.PermNotificationRuleManage, ListPath: "/settings/notifications",
			Note:         "お知らせの宛先は、選び直して保存します（前の設定は、変えた記録として残ります）。",
			Alternatives: []Alternative{{Label: "宛先を選び直して保存する", Path: "/settings/notifications"}},
			Doc:          Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "mail_message", Label: "社内メール", Class: ClassCancel, ReadPerm: rbac.PermMailRead, ListPath: "/mail",
			Note: "社内メールは、この一覧のごみ箱ではなく、自分の箱のごみ箱で扱います（自分の箱から消しても、ほかの人の箱は変わりません）。" +
				"会社全体からの完全削除は、社内メールの管理の権限と再認証が要ります。",
			Alternatives: []Alternative{{Label: "社内メールのごみ箱へ入れる・戻す", Path: "/mail"}},
			Doc:          Doc{Search: "○", Restore: "×", Purge: "×"},
		},

		// --- 帳票の社外送信・社外通知。社内メールとは別。送った記録は消さない ---
		{
			Key: "outbound_message", Label: "帳票の社外送信", Class: ClassKeep, Table: "outbound_message",
			ReadPerm: rbac.PermOutboundHistory, ListPath: "/outbound",
			Note: "取引先へ送った記録（送った人・日時・宛先・送った版・結果）は、送ったことの証跡のため消せません。" +
				"送ったメールそのものも取り消せません（訂正は、正しい帳票を送り直して連絡します）。",
			Alternatives: []Alternative{{Label: "正しい宛先へ送り直す", Path: "/outbound"}},
			Doc:          Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "outbound_suppression", Label: "送らない宛先", Class: ClassCancel, Table: "outbound_suppression",
			ReadPerm: rbac.PermOutboundManage, ListPath: "/settings/outbound",
			Note:         "送らない宛先は削除しません（外すと、また送れるようになります。外した記録も残ります）。",
			Alternatives: []Alternative{{Label: "送らない宛先から外す", Path: "/settings/outbound"}},
			Doc:          Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "outbound_notice_recipient", Label: "社外通知の宛先", Class: ClassCancel, Table: "outbound_notice_recipient",
			ReadPerm: rbac.PermOutboundNotice, ListPath: "/settings/outbound",
			Note:         "社外通知の宛先は削除しません（「止める」と届かなくなります。確かめた記録も残ります）。",
			Alternatives: []Alternative{{Label: "社外通知の宛先を止める", Path: "/settings/outbound"}},
			Doc:          Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "outbound_notice_log", Label: "社外通知の記録", Class: ClassKeep, Table: "outbound_notice_log",
			ReadPerm: rbac.PermOutboundNotice, ListPath: "/settings/outbound",
			Note: "社外通知の記録は消せません（同じお知らせを二度送らないための印を兼ねています）。" +
				"記録に残すのは、種類・宛先・結果だけです（お知らせの中身は残しません）。",
			Doc: Doc{Search: "×", Restore: "×", Purge: "×"},
		},

		// --- 勤怠・休暇 ---
		{
			Key: "attendance_punch", Label: "打刻の記録", Class: ClassKeep, Table: "attendance_punch", Module: modules.Attendance,
			ReadPerm: rbac.PermAttendanceRead, ListPath: "/attendance",
			Note:         "打刻の記録は、法令で保存が要る記録のため削除できません（追記だけ。直すときは修正の申請で、元の打刻も残ります）。",
			Alternatives: []Alternative{{Label: "勤怠の修正を申請する", Path: "/attendance"}},
			Doc:          Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "attendance_day", Label: "勤怠の記録（日）", Class: ClassKeep, Table: "attendance_day", Module: modules.Attendance,
			ReadPerm: rbac.PermAttendanceRead, ListPath: "/attendance",
			Note:      "勤怠の記録は、法令で保存が要る記録のため削除できません（修正の申請・直接修正で直します）。",
			Finalized: attendanceDayFinalized,
			Doc:       Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "attendance_month", Label: "勤怠の月の締め", Class: ClassKeep, Table: "attendance_month", Module: modules.Attendance,
			ReadPerm: rbac.PermAttendanceRead, ListPath: "/attendance/close",
			Note:      "締めた月の勤怠は削除できません。",
			Finalized: attendanceMonthFinalized,
			Doc:       Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "attendance_correction", Label: "勤怠の修正の申請", Class: ClassCancel, Table: "attendance_correction", Module: modules.Attendance,
			ReadPerm: rbac.PermAttendanceRead, ListPath: "/attendance", RecordPath: "/attendance/corrections/%d",
			Note:      "勤怠の修正の申請は削除せず、取り下げます（反映したものは、もう一度修正の申請で直します）。",
			Finalized: correctionFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "leave_request", Label: "休暇の申請", Class: ClassCancel, Table: "leave_request", Module: modules.Leave,
			ReadPerm: rbac.PermLeaveRead, ListPath: "/leave", RecordPath: "/leave/requests/%d",
			Note:      "休暇の申請は削除せず、取り下げ・取消で扱います（残日数が戻ります）。",
			Finalized: leaveFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "leave_grant", Label: "休暇の付与", Class: ClassCancel, Table: "leave_grant", Module: modules.Leave,
			ReadPerm: rbac.PermLeaveRead, ListPath: "/leave/admin",
			Note:         "休暇の付与は削除せず、「付与を取り消す」で取り消します（取り消した記録は残ります）。",
			Alternatives: []Alternative{{Label: "付与を取り消す", Description: "休暇の管理の画面で行います。", Path: "/leave/admin"}},
			Doc:          Doc{Search: "×", Restore: "×", Purge: "×"},
		},

		// --- 在庫・原価・期限 ---
		{
			Key: "item", Label: "品目", Class: ClassCancel, Table: "item", Module: modules.Inventory, ReadPerm: rbac.PermItemRead,
			ListPath: "/inventory", RecordPath: "/inventory/items/%d",
			Note:         "品目は削除せず、「使わない」にします（在庫の出し入れの記録を残すため）。",
			Alternatives: []Alternative{{Label: "品目を「使わない」にする", Path: "/inventory/items/%d"}},
			Doc:          Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "stock_move", Label: "入庫・出庫（在庫の出し入れ）", Class: ClassCancel, Table: "stock_move", Module: modules.Inventory,
			ReadPerm: rbac.PermItemRead, ListPath: "/inventory",
			Note:      "在庫の出し入れの記録は消しません（追記だけ）。取り消すと、逆の記録を足します。",
			Finalized: stockMoveFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "stock_allocation", Label: "在庫の引当", Class: ClassCancel, Table: "stock_allocation", Module: modules.Inventory,
			ReadPerm: rbac.PermItemRead, ListPath: "/inventory",
			Note:         "引当は削除せず、「解除」します（解除した記録は残ります）。",
			Alternatives: []Alternative{{Label: "引当を解除する", Path: "/inventory"}},
			Doc:          Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "stock_adjustment", Label: "棚卸の調整", Class: ClassCancel, Table: "stock_adjustment", Module: modules.Inventory,
			ReadPerm: rbac.PermItemRead, ListPath: "/inventory/adjustments",
			Note:      "棚卸の調整は削除しません。",
			Finalized: adjustmentFinalized,
			Doc:       Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "cost_report", Label: "原価・粗利", Class: ClassKeep, Module: modules.Cost, ReadPerm: rbac.PermCostRead, ListPath: "/cost",
			Note: "原価・粗利は、在庫の使用・作業時間・経費・直接費の記録から、見るたびに計算します（消すものはありません）。元の記録を消す・取り消すと、集計も変わります。",
			Doc:  Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "deadline_item", Label: "期限通知", Class: ClassCancel, Table: "deadline_item", Module: modules.Deadline,
			ReadPerm: rbac.PermDeadlineRead, ListPath: "/deadlines",
			Note:         "期限の項目は削除せず、「完了にする」「延期する」で片付けます（元の記録を完全に削除すると、その期限の項目も消えます）。",
			Alternatives: []Alternative{{Label: "完了にする・延期する", Path: "/deadlines"}},
			Doc:          Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "equipment_inspection", Label: "点検記録", Class: ClassKeep, Table: "equipment_inspection", Module: modules.Equipment,
			ReadPerm: rbac.PermEquipmentRead, ListPath: "/equipment",
			Note:         "備品の点検の記録は、点検した証拠のため削除できません。間違えたときは、正しい内容で点検をもう一度記録します。",
			Alternatives: []Alternative{{Label: "正しい内容で点検を記録し直す", Path: "/equipment"}},
			Doc:          Doc{Search: "○", Restore: "×", Purge: "×"},
		},

		// --- 会社・資料・AI ---
		{
			Key: "company", Label: "会社情報", Class: ClassKeep, Table: "company", ReadPerm: rbac.PermCompanyRead, ListPath: "/settings/company",
			Note:         "会社情報は削除できません（帳票・請求書に使うため。変えるときは会社情報の画面で直します）。会社のデータをすべて消すのは、契約の終了のときの「会社のデータの全消去」です。",
			Alternatives: []Alternative{{Label: "会社情報を直す", Path: "/settings/company"}},
			Doc:          Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "document_version", Label: "共有資料の版", Class: ClassKeep, Table: "document_version", Module: modules.Documents,
			ReadPerm: rbac.PermDocumentRead, ListPath: "/documents",
			Note:         "共有資料の版は、1 つずつは削除できません（追記だけ。過去の版に戻すのも、新しい版として残します）。資料ごと、ごみ箱から完全に削除したときだけ、すべての版が消えます。",
			Alternatives: []Alternative{{Label: "資料ごと削除する（ごみ箱へ）", Path: "/documents"}},
			Doc:          Doc{Search: "△（共有資料の項目として）", Restore: "×", Purge: "×"},
		},

		// --- 記録・証跡（通常の画面から完全削除できないもの） ---
		{
			Key: "audit_log", Label: "操作履歴", Class: ClassKeep, Table: "audit_log", ReadPerm: rbac.PermAuditRead, ListPath: "/settings/audit",
			Note: "操作履歴は、だれが何をしたかの記録のため、消せません（追記だけ。DB でも変更・削除を断ります）。",
			Doc:  Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "invoice_issue_log", Label: "請求書の発行の記録", Class: ClassKeep, Table: "invoice_issue_log", Module: modules.Invoice,
			ReadPerm: rbac.PermInvoiceRead, ListPath: "/invoices",
			Note: "請求書の発行・取消・再発行の記録は、消せません（追記だけ）。",
			Doc:  Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "sales_document_snapshot", Label: "発行した帳票の内容の写し", Class: ClassKeep, Table: "sales_document_snapshot",
			Module: modules.Invoice, ReadPerm: rbac.PermInvoiceRead, ListPath: "/invoices",
			Note: "発行（見積の確定・納品の登録・請求書と返還請求書の発行）の時点で固定した帳票の内容は、変えることも消すこともできません" +
				"（DB でも断ります）。消費税法では、交付した適格請求書の写しを 7 年間保存することになっています。",
			Doc: Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "sales_document_link", Label: "帳票どうしの関連", Class: ClassKeep, Table: "sales_document_link",
			Module: modules.Invoice, ReadPerm: rbac.PermInvoiceRead, ListPath: "/invoices",
			Note: "どの帳票がどの帳票を訂正したか（訂正版・修正インボイス）の記録は、消せません（追記だけ）。",
			Doc:  Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "numbering", Label: "伝票番号の使用の記録", Class: ClassKeep, ReadPerm: rbac.PermSettingRead, ListPath: "/settings/backup",
			Note: "伝票番号の使用の記録（採番の控え）は、同じ番号を二度使わないためのものです。バックアップから戻しても、番号を使い回しません（消せません）。",
			Doc:  Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "login_attempt", Label: "ログインの記録", Class: ClassKeep, Table: "login_attempt", ReadPerm: rbac.PermAuditRead, ListPath: "/settings/audit",
			Note: "ログインの成功の記録は、なりすましを確かめるための記録のため、画面からは消せません（古いものは 30 日で片付けます）。",
			Doc:  Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "auth_failure", Label: "ログインの失敗の記録", Class: ClassKeep, Table: "auth_failure", ReadPerm: rbac.PermAuditRead, ListPath: "/settings/security",
			Note: "ログインの失敗の記録は、ロックと不正の調べのためのものです。画面からは 1 件ずつ消せません" +
				"（ロックの解除でそのログインIDの分が消え、古いものは 90 日で片付けます。接続元は丸めた形だけを残します）。",
			Doc: Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "auth_lock_state", Label: "ログインのロックの状態", Class: ClassKeep, Table: "auth_lock_state", ReadPerm: rbac.PermAuditRead, ListPath: "/settings/security",
			Note: "いまロックされているかどうかの状態です（連続失敗回数・最終失敗時刻・ロックの終わり）。" +
				"画面からは 1 件ずつ消せません（ロックの解除とログインの成功で消え、解けて 24 時間で片付けます）。",
			Doc: Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "auth_unlock", Label: "ロックの解除の記録", Class: ClassKeep, Table: "auth_unlock", ReadPerm: rbac.PermAuditRead, ListPath: "/settings/security",
			Note: "だれが・だれのロックを解いたかの記録は、消せません（追記だけ。古いものは 1 年で片付けます）。",
			Doc:  Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "file_scan", Label: "受け取ったファイルの検査の記録", Class: ClassKeep, Table: "file_scan", ReadPerm: rbac.PermAuditRead, ListPath: "/settings/audit",
			Note: "ウイルスの検査の記録は、消せません（追記だけ。ファイルを完全に削除しても、検査した記録は残ります）。",
			Doc:  Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "backup_archive", Label: "バックアップ記録", Class: ClassKeep, Table: "backup_archive", ReadPerm: rbac.PermBackupRead, ListPath: "/settings/backup",
			Note: "バックアップの記録（確かめ・試しの復元・書いた媒体）は、バックアップが本物かを確かめるためのもので、画面からは消せません。",
			Doc:  Doc{Search: "○", Restore: "×", Purge: "×"},
		},
		{
			Key: "backup", Label: "バックアップの世代", Class: ClassKeep, ReadPerm: rbac.PermBackupRead, ListPath: "/settings/backup",
			Note: "バックアップは、世代の数を超えると古いものから自動で消えます。ごみ箱から完全に削除しても、バックアップの世代の中には消す前のデータが残ります（世代の保持の期間まで）。",
			Doc:  Doc{Search: "×", Restore: "×", Purge: "×"},
		},
		{
			Key: "legal_rule", Label: "法令のルール", Class: ClassKeep, Table: "legal_rule_set", Module: modules.Attendance, ReadPerm: rbac.PermAttendanceRead,
			ListPath: "/attendance/settings",
			Note:     "法令のルール（労働時間・休暇の基準）は、過去の判定を変えないため、消せません（追記だけ）。",
			Doc:      Doc{Search: "×", Restore: "×", Purge: "×"},
		},
	}
}

// statusOf は、表の 1 行の状態と番号を読む（無ければ ok が false）。
func statusOf(ctx context.Context, q store.Queryer, query string, id int64, dest ...any) (bool, error) {
	err := q.QueryRowContext(ctx, query, id).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func quoteFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, no string
	if ok, err := statusOf(ctx, q, `SELECT status, quote_no FROM quote WHERE id = ?`, id, &status, &no); !ok {
		return nil, err
	}
	path := fmt.Sprintf("/quotes/%d", id)
	switch status {
	case "confirmed":
		return &Refusal{Reason: fmt.Sprintf("確定した見積（%s）は削除できません（見積の番号と、お客様に出した内容の記録を残すため）。", no),
			Alternatives: []Alternative{
				{Label: "改訂版を作る", Description: "内容を直すときは、改訂版として新しく作ります（元の見積は残ります）。", Path: path},
				{Label: "失注にする", Description: "受注にならなかったときは「失注」にします。", Path: path},
			}}, nil
	case "pending":
		return &Refusal{Reason: fmt.Sprintf("承認を待っている見積（%s）は削除できません。", no),
			Alternatives: []Alternative{{Label: "申請を取り下げる", Path: path}}}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("見積（%s）は削除しません（見積の番号の使用の記録を残すため）。", no),
		Alternatives: []Alternative{
			{Label: "失注にする", Description: "使わない見積は「失注」にします。記録は残ります。", Path: path},
			{Label: "改訂版を作る", Path: path},
		}}, nil
}

func orderFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, no string
	if ok, err := statusOf(ctx, q, `SELECT status, order_no FROM sales_order WHERE id = ?`, id, &status, &no); !ok {
		return nil, err
	}
	path := fmt.Sprintf("/orders/%d", id)
	switch status {
	case "delivering", "delivered":
		return &Refusal{Reason: fmt.Sprintf("納品した受注（%s）は削除できません。", no),
			Alternatives: []Alternative{{Label: "納品を取り消してから、受注を取り消す", Description: "納品を取り消すと、受注の納品済みの数量が戻ります。", Path: path}}}, nil
	case "closed":
		return &Refusal{Reason: fmt.Sprintf("完了した受注（%s）は削除できません（請求・入金の記録とつながっているため）。", no)}, nil
	case "cancelled":
		return &Refusal{Reason: fmt.Sprintf("取り消し済みの受注（%s）です。取り消した記録として残します。", no)}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("受注（%s）は削除せず、取り消します（番号と記録は残ります）。", no),
		Alternatives: []Alternative{{Label: "受注を取り消す", Description: "受注の取消の権限の人が行います。", Path: path}}}, nil
}

func deliveryFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, no string
	var invoiced int
	if ok, err := statusOf(ctx, q, `SELECT status, delivery_no,
        (SELECT COUNT(*) FROM delivery_line WHERE delivery_id = delivery.id AND invoiced = 1) FROM delivery WHERE id = ?`, id, &status, &no, &invoiced); !ok {
		return nil, err
	}
	path := fmt.Sprintf("/deliveries/%d", id)
	switch {
	case status == "cancelled":
		return &Refusal{Reason: fmt.Sprintf("取り消し済みの納品（%s）です。取り消した記録として残します。", no)}, nil
	case invoiced > 0:
		return &Refusal{Reason: fmt.Sprintf("請求済みの納品（%s）は削除できません。", no),
			Alternatives: []Alternative{{Label: "請求書を取り消してから、納品を取り消す", Path: path}}}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("納品（%s）は削除せず、取り消します（受注の納品済みの数量が戻ります）。", no),
		Alternatives: []Alternative{{Label: "納品を取り消す", Path: path}}}, nil
}

func orderAckFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, no string
	if ok, err := statusOf(ctx, q, `SELECT status, ack_no FROM order_ack WHERE id = ?`, id, &status, &no); !ok {
		return nil, err
	}
	path := fmt.Sprintf("/order-acks/%d", id)
	switch status {
	case "cancelled":
		return &Refusal{Reason: fmt.Sprintf("取り消し済みの受注書（%s）です。取り消した記録として残します。", no)}, nil
	case "superseded":
		return &Refusal{Reason: fmt.Sprintf("新しい版に差し替えた受注書（%s）です。前の版の記録として残します。", no)}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("発行した受注書・注文請書（%s）は削除できません（お客様に渡した内容の記録を残すため）。", no),
		Alternatives: []Alternative{{Label: "受注書・注文請書を取り消す",
			Description: "取り消した記録と、発行した時点の内容は残ります。出し直すときは、受注の画面からもう一度発行します。",
			Path:        path}}}, nil
}

func receiptFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, no string
	if ok, err := statusOf(ctx, q, `SELECT status, receipt_no FROM receipt WHERE id = ?`, id, &status, &no); !ok {
		return nil, err
	}
	if status == "cancelled" {
		return &Refusal{Reason: fmt.Sprintf("取り消し済みの領収書（%s）です。取り消した記録として残します。", no)}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("発行した領収書（%s）は削除できません（お客様に渡した内容の記録を残すため）。", no),
		Alternatives: []Alternative{{Label: "領収書を取り消す",
			Description: "取り消すと、同じ入金でもう一度発行できます（取り消した記録と、発行した時点の内容は残ります）。",
			Path:        fmt.Sprintf("/receipts/%d", id)}}}, nil
}

func creditNoteFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, no string
	if ok, err := statusOf(ctx, q, `SELECT status, credit_no FROM credit_note WHERE id = ?`, id, &status, &no); !ok {
		return nil, err
	}
	if status == "cancelled" {
		return &Refusal{Reason: fmt.Sprintf("取り消し済みの返還請求書（%s）です。取り消した記録として残します。", no)}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("発行した返還請求書（%s）は削除できません（お客様に出した適格返還請求書の写しを残すため。"+
		"消費税法では 7 年間の保存が必要です）。", no),
		Alternatives: []Alternative{{Label: "返還請求書を取り消す",
			Description: "取り消すと、請求書の残高が元に戻ります（取り消した記録と、発行した時点の内容は残ります）。",
			Path:        fmt.Sprintf("/credit-notes/%d", id)}}}, nil
}

func invoiceFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, no string
	if ok, err := statusOf(ctx, q, `SELECT status, invoice_no FROM invoice WHERE id = ?`, id, &status, &no); !ok {
		return nil, err
	}
	path := fmt.Sprintf("/invoices/%d", id)
	switch status {
	case "issued":
		return &Refusal{Reason: fmt.Sprintf("発行済みの請求書（%s）は削除できません（請求番号と、お客様に出した内容の記録を残すため。"+
			"消費税法では、交付した適格請求書の写しを 7 年間保存することになっています）。", no),
			Alternatives: []Alternative{
				{Label: "請求書を取り消す", Description: "取消は承認が要ることがあります。取り消したあと、正しい内容で作り直します。", Path: path},
			}}, nil
	case "pending":
		return &Refusal{Reason: fmt.Sprintf("承認を待っている請求書（%s）は削除できません。", no),
			Alternatives: []Alternative{{Label: "申請を取り下げてから、作るのをやめる", Path: path}}}, nil
	case "cancelled":
		return &Refusal{Reason: fmt.Sprintf("取り消した請求書（%s）は、取り消した記録として残します。", no)}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("下書きの請求書（%s）は、ごみ箱ではなく「作るのをやめる」で消します。", no),
		Alternatives: []Alternative{{Label: "作るのをやめる（下書きを破棄する）", Path: path}}}, nil
}

func approvalFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, title string
	if ok, err := statusOf(ctx, q, `SELECT status, title FROM approval_request WHERE id = ?`, id, &status, &title); !ok {
		return nil, err
	}
	path := fmt.Sprintf("/approvals/%d", id)
	switch status {
	case "approved":
		return &Refusal{Reason: fmt.Sprintf("承認済みの申請（%s）は削除できません（承認の経過を残すため）。", title),
			Alternatives: []Alternative{{Label: "元の手続きで取り消す", Description: "経費は精算の取消、請求書は取消の申請など、元の画面で取り消します。", Path: path}}}, nil
	case "pending", "returned", "draft":
		return &Refusal{Reason: fmt.Sprintf("申請（%s）は削除せず、取り下げます。", title),
			Alternatives: []Alternative{{Label: "申請を取り下げる", Path: path}}}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("終わった申請（%s）は、記録として残します（削除できません）。", title)}, nil
}

func attendanceDayFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var date string
	var closed int
	if ok, err := statusOf(ctx, q, `SELECT d.work_date, (SELECT COUNT(*) FROM attendance_month m
        WHERE m.employee_id = d.employee_id AND m.period = d.period AND m.status = 'closed') FROM attendance_day d WHERE d.id = ?`, id, &date, &closed); !ok {
		return nil, err
	}
	if closed > 0 {
		return &Refusal{Reason: fmt.Sprintf("%s の勤怠は、締めた月のため削除も修正もできません。", date),
			Alternatives: []Alternative{{Label: "締めを解除して、修正の申請・直接修正で直す", Description: "締めの解除は、月の締めの権限の人が行います。", Path: "/attendance/close"}}}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("%s の勤怠の記録は、法令で保存が要るため削除できません。", date),
		Alternatives: []Alternative{{Label: "勤怠の修正を申請する（直接修正する）", Path: "/attendance"}}}, nil
}

func attendanceMonthFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status, period string
	if ok, err := statusOf(ctx, q, `SELECT status, period FROM attendance_month WHERE id = ?`, id, &status, &period); !ok {
		return nil, err
	}
	if status == "closed" {
		return &Refusal{Reason: fmt.Sprintf("締めた月（%s）の勤怠は削除できません（給与の計算の元になる記録のため）。", period),
			Alternatives: []Alternative{{Label: "締めを解除して、勤怠を直してから締め直す", Description: "締めの解除は理由を入れて行い、記録に残ります。", Path: "/attendance/close"}}}, nil
	}
	return &Refusal{Reason: fmt.Sprintf("%s の締めは、締めを解除した記録として残します（削除できません）。", period),
		Alternatives: []Alternative{{Label: "もう一度締める", Path: "/attendance/close"}}}, nil
}

func correctionFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status string
	if ok, err := statusOf(ctx, q, `SELECT status FROM attendance_correction WHERE id = ?`, id, &status); !ok {
		return nil, err
	}
	path := fmt.Sprintf("/attendance/corrections/%d", id)
	if status == "applied" {
		return &Refusal{Reason: "反映した勤怠の修正は削除できません（修正の前の内容も記録として残します）。",
			Alternatives: []Alternative{{Label: "もう一度、修正を申請する", Path: "/attendance"}}}, nil
	}
	return &Refusal{Reason: "勤怠の修正の申請は削除せず、取り下げます。", Alternatives: []Alternative{{Label: "申請を取り下げる", Path: path}}}, nil
}

func leaveFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status string
	if ok, err := statusOf(ctx, q, `SELECT status FROM leave_request WHERE id = ?`, id, &status); !ok {
		return nil, err
	}
	path := fmt.Sprintf("/leave/requests/%d", id)
	switch status {
	case "approved":
		return &Refusal{Reason: "承認済みの休暇は削除できません（取得の記録を残すため）。",
			Alternatives: []Alternative{{Label: "休暇を取り消す", Description: "取り消すと、使った日数が残日数に戻ります。", Path: path}}}, nil
	case "pending", "returned", "draft":
		return &Refusal{Reason: "休暇の申請は削除せず、取り下げます。", Alternatives: []Alternative{{Label: "申請を取り下げる", Path: path}}}, nil
	}
	return &Refusal{Reason: "終わった休暇の申請は、記録として残します（削除できません）。"}, nil
}

func stockMoveFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var kind string
	var reversed int
	if ok, err := statusOf(ctx, q, `SELECT kind, (SELECT COUNT(*) FROM stock_move r WHERE r.reverses_id = stock_move.id) FROM stock_move WHERE id = ?`, id, &kind, &reversed); !ok {
		return nil, err
	}
	if reversed > 0 || kind == "cancel" {
		return &Refusal{Reason: "取り消し済みの在庫の出し入れです（取り消した記録として残します）。"}, nil
	}
	return &Refusal{Reason: "在庫の出し入れの記録は削除できません（在庫の数と原価の整合を守るため）。",
		Alternatives: []Alternative{{Label: "出し入れを取り消す", Description: "取り消すと、逆の記録を足して在庫を戻します。", Path: "/inventory"}}}, nil
}

func adjustmentFinalized(ctx context.Context, q store.Queryer, id int64) (*Refusal, error) {
	var status string
	if ok, err := statusOf(ctx, q, `SELECT status FROM stock_adjustment WHERE id = ?`, id, &status); !ok {
		return nil, err
	}
	switch status {
	case "applied":
		return &Refusal{Reason: "反映した棚卸の調整は削除できません（在庫の数を変えた記録のため）。",
			Alternatives: []Alternative{{Label: "もう一度、棚卸の調整を申請する（逆の調整）", Description: "数え直した数で申請すると、差を直す調整になります。", Path: "/inventory/adjustments"}}}, nil
	case "pending":
		return &Refusal{Reason: "申請中の棚卸の調整は削除できません。", Alternatives: []Alternative{{Label: "申請を取り下げる", Path: "/inventory/adjustments"}}}, nil
	}
	return &Refusal{Reason: "棚卸の調整は、記録として残します（削除できません）。"}, nil
}
