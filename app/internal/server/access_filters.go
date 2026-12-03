package server

import (
	"context"
	"strings"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/attendance"
	"gyomu/app/internal/board"
	"gyomu/app/internal/claim"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/leave"
	"gyomu/app/internal/mail"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
)

// ---------------------------------------------------------------------------
// 申請・お知らせ・ほかの機能の伝票の番号を、見る人のいまの権限で絞る
//
// どれも「取得してから画面で隠す」のではなく、応答に入れない（SQL の条件で絞る）。
// 権限と会社で使う機能はリクエストごとに読み直すので、管理者が権限を外すと、ログイン中の人にも次の操作から効く。
// ---------------------------------------------------------------------------

// approvalTargetRead は、申請の種別ごとの、対象の業務を見る権限。
//
// 申請に関わっていない人が「申請を見る」権限の範囲で申請を見るには、対象の業務（見積・経費など）も見られる必要がある
// （その業務を使えない人に、申請の件名や金額から中身が分からないようにする）。ここに無い種別は、これまでどおり
// 「申請を見る」権限だけで見られる。申請した本人・承認を頼まれた人など、関わっている人はいつも見られる
// （承認者が申請の対象を限られた形で見る仕組みは、そのまま）。
var approvalTargetRead = map[string]string{
	leave.TargetLeave:           rbac.PermLeaveRead,
	attendance.TargetCorrection: rbac.PermAttendanceRead,
	sales.TargetQuoteConfirm:    rbac.PermQuoteRead,
	sales.TargetInvoiceIssue:    rbac.PermInvoiceRead,
	sales.TargetInvoiceCancel:   rbac.PermInvoiceRead,
	sales.TargetCreditNoteIssue: rbac.PermInvoiceRead,
	expense.TargetExpense:       rbac.PermExpenseRead,
	inventory.TargetAdjust:      rbac.PermItemRead,
	board.TargetPost:            rbac.PermBoardRead,
}

// approvalViewer は、申請の一覧・出力・詳しい画面・お知らせで使う「見る人」を、いまの権限と会社で使う機能から作る。
func (s *Server) approvalViewer(ctx context.Context, p *rbac.Principal) (approval.Viewer, error) {
	v := approval.Viewer{UserID: p.UserID}
	scope, ok := p.Can(rbac.PermApprovalRead)
	if !ok || scope == rbac.ScopeSelf {
		return v, nil // 関わっている申請だけ
	}
	q := s.db.Read()
	vis, err := p.Resolve(ctx, q, scope)
	if err != nil {
		return v, err
	}
	v.AllDepartments, v.DepartmentIDs = vis.All, vis.DepartmentIDs
	enabled, err := modules.EnabledSet(ctx, q)
	if err != nil {
		return v, err
	}
	rows, err := q.QueryContext(ctx, `SELECT code, module_id FROM approval_target_type ORDER BY code`)
	if err != nil {
		return v, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var code, module string
		if err := rows.Scan(&code, &module); err != nil {
			return v, err
		}
		if module != modules.Core && !enabled[module] {
			continue // 会社で使っていない機能の申請
		}
		if perm, ok := approvalTargetRead[code]; ok {
			// 対象の業務を、自分の分だけでなく見られること（自分のみの権限では、ほかの人の申請の中身を見られない）
			if sc, has := p.Can(perm); !has || sc == rbac.ScopeSelf {
				continue
			}
		}
		v.ReadableTargetTypes = append(v.ReadableTargetTypes, code)
	}
	return v, rows.Err()
}

func boolSQL(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// notificationFilter は、見る人 p に見せてよいお知らせの条件を、いまの権限と会社で使う機能から作る。
//
// お知らせの宛先は届けた時点の権限で決めている。あとで権限を外したり、機能を使わなくしたりしたときに、
// 対象の機能の情報（件名・金額など）が一覧・未読の件数・ホームに残らないよう、読むたびに元の記録を見られるかで絞る。
//   - 申請 … 申請の一覧・詳しい画面と同じ決まり（approvalViewer）
//   - 期限 … 期限通知を使えて、期限の一覧と同じ決まり（連携元の機能・権限と、伝票ごとの範囲）で見られるもの
//   - 掲示板 … 掲示板を使えて、掲示板の一覧と同じ決まりで見られる投稿
//   - 36 協定の知らせ … 勤怠を見られて、本人の分か、勤怠を見る権限の範囲に入る社員の分
//   - バックアップ … 見る権限
//
// お知らせそのものは消さないので、権限が戻れば、また見られる。
func (s *Server) notificationFilter(ctx context.Context, p *rbac.Principal) (notify.Filter, error) {
	var f notify.Filter
	q := s.db.Read()
	enabled, err := modules.EnabledSet(ctx, q)
	if err != nil {
		return f, err
	}
	var parts []string
	// add は「このお知らせ（source）なら、visible のときだけ見せる」という条件を足す
	add := func(source, visible string, args ...any) {
		parts = append(parts, "(NOT ("+source+") OR "+visible+")")
		f.Args = append(f.Args, args...)
	}

	v, err := s.approvalViewer(ctx, p)
	if err != nil {
		return f, err
	}
	sub, subArgs := s.approval.VisibleSQL(v)
	add("COALESCE(n.source_type, '') = 'approval_request'", "n.source_id IN ("+sub+")", subArgs...)

	deadlineOK, deadlineArgs := "0", []any(nil)
	if enabled[modules.Deadline] && p.Has(rbac.PermDeadlineRead) {
		dv, err := s.deadlineVisibleFor(ctx, p)
		if err != nil {
			return f, err
		}
		sub, args := dv.ItemsSQL()
		deadlineOK, deadlineArgs = "n.source_id IN ("+sub+")", args
	}
	add("COALESCE(n.source_type, '') = 'deadline_item'", deadlineOK, deadlineArgs...)

	boardOK, boardArgs := "0", []any(nil)
	if enabled[modules.Board] && p.Has(rbac.PermBoardRead) {
		bv := board.Viewer{UserID: p.UserID, DepartmentID: p.DepartmentID, Manager: p.Has(rbac.PermBoardManage)}
		sub, args, err := bv.VisibleSQL(ctx, q)
		if err != nil {
			return f, err
		}
		boardOK, boardArgs = "n.source_id IN ("+sub+")", args
	}
	add("COALESCE(n.source_type, '') = 'board_post'", boardOK, boardArgs...)

	overtimeOK, overtimeArgs := "0", []any(nil)
	if scope, ok := p.Can(rbac.PermAttendanceRead); ok && enabled[modules.Attendance] {
		vis, err := p.Resolve(ctx, q, scope)
		if err != nil {
			return f, err
		}
		dc, da := vis.DepartmentFilter("oe.department_id", "oe.id")
		self := int64(-1)
		if p.EmployeeID != nil {
			self = *p.EmployeeID
		}
		overtimeOK = "n.source_id IN (SELECT oa.id FROM attendance_overtime_alert oa JOIN employee oe ON oe.id = oa.employee_id " +
			"WHERE oa.employee_id = ? OR " + dc + ")"
		overtimeArgs = append([]any{self}, da...)
	}
	add("COALESCE(n.source_type, '') = 'attendance_overtime_alert'", overtimeOK, overtimeArgs...)

	add("n.kind IN ('"+notify.KindBackupSucceeded+"', '"+notify.KindBackupFailed+"', '"+notify.KindBackupDirProblem+"')"+
		" OR COALESCE(n.source_module, '') = 'backup'", boolSQL(enabled[modules.Backup] && p.Has(rbac.PermBackupRead)))
	// 予定（予定の変更・予定の代理のお知らせ）… 予定を使えて、予定を見られる人だけ（非公開の予定の件名は、もともとお知らせに書かない）
	add("COALESCE(n.source_module, '') = 'schedule'", boolSQL(enabled[modules.Schedule] && p.Has(rbac.PermScheduleRead)))

	// 社内メール: 機能を使っていて、社内メールを見る権限があり、そのメールの自分の箱の行（消していない）があるものだけ。
	// 権限を外すと一覧・未読の件数・既読にする操作から外れ、戻すとまた見える（お知らせもメールも消していないため）
	mailOK, mailArgs := "0", []any(nil)
	if enabled[modules.Mail] && p.Has(rbac.PermMailRead) {
		mailOK = "n.source_id IN (SELECT mb.message_id FROM mail_box mb WHERE mb.user_id = ? AND mb.purged_at IS NULL)"
		mailArgs = []any{p.UserID}
	}
	add("n.kind = '"+mail.NotificationKind+"' OR COALESCE(n.source_module, '') = '"+mail.SourceModule+"'", mailOK, mailArgs...)

	f.Clause = strings.Join(parts, " AND ")
	return f, nil
}

// visibleOrders は、ids の受注のうち、見る人（ctx のログイン中の人）が見てよいものを返す
// （受注の機能を会社で使っていて、受注を見る権限があり、その受注が権限の範囲（担当部署）に入るもの）。
func (s *Server) visibleOrders(ctx context.Context, ids []int64) (map[int64]bool, error) {
	if len(ids) == 0 {
		return map[int64]bool{}, nil
	}
	on, err := modules.IsEnabled(ctx, s.db.Read(), modules.Order)
	if err != nil || !on {
		return map[int64]bool{}, err
	}
	a, err := s.salesAccess(ctx, rbac.PermOrderRead)
	if err != nil {
		return nil, err
	}
	return salesscope.VisibleIDs(ctx, s.db.Read(), salesscope.Order, ids, a)
}

// hideClaimOrders は、見る人が見てよくない受注の番号・ID をクレームから外す（order_hidden。ひも付けそのものは残す）。
func (s *Server) hideClaimOrders(ctx context.Context, list []claim.Claim) error {
	var ids []int64
	for _, c := range list {
		if c.OrderID != nil {
			ids = append(ids, *c.OrderID)
		}
	}
	visible, err := s.visibleOrders(ctx, ids)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].OrderID != nil && !visible[*list[i].OrderID] {
			list[i].OrderID, list[i].OrderNo, list[i].OrderHidden = nil, "", true
		}
	}
	return nil
}

// hideAllocationOrders は、見る人が見てよくない受注の番号・ID を在庫の引当から外す（order_hidden）。
// 引当先の明細の品名（製造に要る情報）は残す。
func (s *Server) hideAllocationOrders(ctx context.Context, list []inventory.Allocation) error {
	var ids []int64
	for _, a := range list {
		if a.OrderID != nil {
			ids = append(ids, *a.OrderID)
		}
	}
	visible, err := s.visibleOrders(ctx, ids)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].OrderID != nil && !visible[*list[i].OrderID] {
			list[i].OrderID, list[i].OrderNo, list[i].OrderHidden = nil, "", true
		}
	}
	return nil
}
