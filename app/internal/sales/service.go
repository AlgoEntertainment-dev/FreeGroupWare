package sales

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

func init() {
	// 復元時に「発行済みの番号」を業務データから拾い直すための登録
	numbering.RegisterNumberedColumn(numbering.CodeQuote, "quote", "quote_no")
	numbering.RegisterNumberedColumn(numbering.CodeOrder, "sales_order", "order_no")
	numbering.RegisterNumberedColumn(numbering.CodeDelivery, "delivery", "delivery_no")
	numbering.RegisterNumberedColumn(numbering.CodeInvoice, "invoice", "invoice_no")
	numbering.RegisterNumberedColumn(numbering.CodeCreditNote, "credit_note", "credit_no")
	numbering.RegisterNumberedColumn(numbering.CodeOrderAck, "order_ack", "ack_no")
	numbering.RegisterNumberedColumn(numbering.CodeReceipt, "receipt", "receipt_no")
	numbering.RegisterNumberedColumn(numbering.CodeCustomer, "customer", "code")
}

// 承認対象の種別（approval_target_type.code）。
const (
	TargetQuoteConfirm = "quote_confirm"
	TargetInvoiceIssue = "invoice_issue"
	// TargetInvoiceCancel は発行済みの請求書の取消
	TargetInvoiceCancel = "invoice_cancel"
	// TargetCreditNoteIssue は返還請求書（返品・値引き）の発行
	TargetCreditNoteIssue = "credit_note_issue"
)

// Service は販売業務の窓口。
//
// 画面・API はここを通して業務データを変更する。権限の確認は呼び出し側（HTTP 層）で行い、
// ここでは「業務として許される操作か」（状態・数量・金額）を必ず確認する。
type Service struct {
	db       *store.DB
	approval *approval.Engine
}

// NewService を作る。承認の結果を業務データへ反映する受け口も登録する。
func NewService(db *store.DB, engine *approval.Engine) *Service {
	s := &Service{db: db, approval: engine}
	registerApprovalHooks()
	return s
}

// Actor は操作した人。監査ログと作成者の記録に使う。
type Actor struct {
	UserID    int64
	LoginID   string
	IP        string
	UserAgent string
	RequestID string
	// Guard は、登録・変更のときに確かめる範囲（HTTP 層が権限から作る）。ゼロ値は何も許さない。
	Guard Guard
}

// Guard は、登録・変更のときに確かめる「扱ってよい範囲」（部署ごとの権限の範囲）。
//
// 対象の伝票そのものを扱えるかは HTTP 層で確かめる。ここでは、入力で指定された
// ほかの記録（お客様・元の伝票）と、新しく付ける担当部署を、同じトランザクションの中で確かめる。
type Guard struct {
	// Assign は担当部署に選べる範囲（その操作の権限の範囲）
	Assign salesscope.Access
	// Customer は選べるお客様（お客様を見る権限の範囲）
	Customer salesscope.Access
	// Refs は元にする伝票を見る権限の範囲
	// （見積の改訂・受注への変換なら見積、納品なら受注、請求書なら納品、入金なら請求書）
	Refs salesscope.Access
}

// FullGuard は範囲を限らない Guard を返す（業務の内部処理とテスト用）。
func FullGuard() Guard {
	return Guard{Assign: salesscope.Full(), Customer: salesscope.Full(), Refs: salesscope.Full()}
}

// checkAssign は、担当部署を dept（nil は全社共通）にしてよいかを確かめる。
func (g Guard) checkAssign(dept *int64) error {
	if g.Assign.AllowsAssign(dept) {
		return nil
	}
	return invalid(map[string]string{"department_id": "この担当部署は選べません（役割の権限の範囲の外です）。自分が扱える部署か「全社共通」を選んでください。"})
}

// checkDerived は、元の伝票の担当部署 dept のまま新しい伝票（what）を作ってよいかを確かめる。
func (g Guard) checkDerived(dept *int64, what string) error {
	if g.Assign.AllowsAssign(dept) {
		return nil
	}
	return stateError(CodeOutOfScope, "元の伝票の担当部署では、"+what+"を作る権限がありません。",
		"役割の権限の範囲を管理者に確かめてもらうか、範囲に入る方に操作してもらってください。")
}

// visibleCustomer は、選んだお客様が見られる範囲にあるかを確かめる。範囲の外は「見つからない」と同じ扱いにする。
func visibleCustomer(ctx context.Context, q store.Queryer, a salesscope.Access, id int64) error {
	ok, err := salesscope.CanSee(ctx, q, salesscope.Customer, id, a)
	if err != nil {
		return err
	}
	if !ok {
		return invalid(map[string]string{"customer_id": "お客様が見つかりません。一覧から選び直してください。"})
	}
	return nil
}

// departmentOfEmployee は社員の部署を返す（社員・部署が無ければ nil）。
func departmentOfEmployee(ctx context.Context, q store.Queryer, employeeID *int64) *int64 {
	if employeeID == nil || *employeeID == 0 {
		return nil
	}
	var d sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT department_id FROM employee WHERE id = ? AND deleted_at IS NULL`, *employeeID).Scan(&d); err != nil || !d.Valid {
		return nil
	}
	v := d.Int64
	return &v
}

// departmentOfUser は利用者（にひも付く社員）の部署を返す。
func departmentOfUser(ctx context.Context, q store.Queryer, userID int64) *int64 {
	var d sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT e.department_id FROM app_user u JOIN employee e ON e.id = u.employee_id
        WHERE u.id = ? AND e.deleted_at IS NULL`, userID).Scan(&d); err != nil || !d.Valid {
		return nil
	}
	v := d.Int64
	return &v
}

// resolveDepartment は、新しく付ける担当部署を決める。
//
// 指定が無ければ（set が false）担当者の部署 → 操作した人の部署 → 全社共通の順で、選べるものにする。
// 指定があれば、その部署があること・選べる範囲にあることを確かめる（nil・0 は全社共通）。
func resolveDepartment(ctx context.Context, q store.Queryer, g Guard, set bool, dept, staff *int64, userID int64) (*int64, error) {
	if !set {
		for _, d := range []*int64{departmentOfEmployee(ctx, q, staff), departmentOfUser(ctx, q, userID)} {
			if d != nil && g.Assign.AllowsAssign(d) {
				return d, nil
			}
		}
		if g.Assign.AllowsAssign(nil) {
			return nil, nil
		}
		return nil, g.checkAssign(nil)
	}
	if dept != nil && *dept == 0 {
		dept = nil
	}
	if dept != nil {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM department WHERE id = ? AND deleted_at IS NULL`, *dept).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, invalid(map[string]string{"department_id": "担当部署が見つかりません。選び直してください。"})
		}
	}
	return dept, g.checkAssign(dept)
}

// nullDept は担当部署を SQL に渡す値にする（全社共通は NULL）。
func nullDept(d *int64) any {
	if d == nil {
		return nil
	}
	return *d
}

func (a Actor) entry(action, targetType string, targetID int64, summary string, detail any) audit.Entry {
	uid, tid := a.UserID, targetID
	return audit.Entry{
		ActorUserID: &uid, ActorLoginID: a.LoginID,
		Action: action, TargetType: targetType, TargetID: &tid,
		Summary: summary, Detail: detail,
		IP: a.IP, UserAgent: a.UserAgent, RequestID: a.RequestID,
	}
}

// ---------------------------------------------------------------------------
// エラー
// ---------------------------------------------------------------------------

// ValidationError は入力内容の誤り（項目ごとのメッセージつき）。業務パッケージ共通の型。
type ValidationError = biz.ValidationError

func invalid(fields map[string]string) error { return biz.Invalid(fields) }

// StateError は「いまの状態ではできない操作」。原因と対処を持つ。業務パッケージ共通の型。
type StateError = biz.StateError

func stateError(code, message, remedy string) *StateError { return biz.State(code, message, remedy) }

// StateError の種類。画面とテストが区別に使う。
const (
	CodeApprovalRequired = "approval_required"
	CodeApprovalNotUsed  = "approval_not_used"
	CodeInvalidState     = "invalid_state"
	CodeOverDelivery     = "over_delivery"
	CodeDoubleBilling    = "double_billing"
	CodeOverAllocation   = "over_allocation"
	CodeAlreadyConverted = "already_converted"
	CodeSuperseded       = "superseded"
	CodeHasDeliveries    = "has_deliveries"
	CodeHasInvoice       = "has_invoice"
	CodeHasPayments      = "has_payments"
	CodeLocked           = "locked"
	CodeAlreadyCancelled = "already_cancelled"
	CodeOutOfScope       = "out_of_scope"
)

// IsStateCode は err が指定の種類の StateError かを返す。
func IsStateCode(err error, code string) bool { return biz.IsCode(err, code) }

// translateDBError は DB の歯止め（トリガ・一意制約）によるエラーを分かる言葉に直す。
//
// アプリ側の検査をすり抜けた場合でも、利用者に原因が伝わるようにする。
func translateDBError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "over_delivery"):
		return stateError(CodeOverDelivery,
			"受注の数量を超えて納品することはできません。",
			"残りの数量を確認して入力し直してください。")
	case strings.Contains(msg, "double_billing"):
		return stateError(CodeDoubleBilling,
			"この納品はすでに別の請求書に含まれています。二重に請求しないよう止めました。",
			"請求書の一覧で確認してください。")
	case strings.Contains(msg, "over_allocation"):
		return stateError(CodeOverAllocation,
			"請求額を超える入金は充当できません。",
			"入金額と請求の残高を確認してください。")
	case strings.Contains(msg, "sales_order.source_quote_id"):
		return stateError(CodeAlreadyConverted,
			"この見積からはすでに受注を作成しています。",
			"受注の一覧で確認してください。")
	case strings.Contains(msg, "over_credit"):
		return stateError(CodeOverCredit,
			"請求書の明細の金額を超えて、返品・値引きを返還することはできません。",
			"返還できる残りの金額・数量を確かめてください。")
	case strings.Contains(msg, "issued_document_retained"):
		return stateError(CodeRetained,
			"発行した帳票（確定した見積・納品・発行した請求書・返還請求書）とその明細は、消せません（お客様に渡した内容の記録を、法律で決まった期間残すため）。",
			"直すときは、取消・訂正版・返還請求書を使ってください。")
	case strings.Contains(msg, "issued_document_snapshot_is_immutable"), strings.Contains(msg, "issued_document_link_is_immutable"):
		return stateError(CodeRetained,
			"発行した時点の帳票の内容と、帳票どうしの関連の記録は、変えることも消すこともできません。",
			"直すときは、取消・訂正版・返還請求書を使ってください。")
	}
	return err
}

// ---------------------------------------------------------------------------
// 会社設定
// ---------------------------------------------------------------------------

// Company は帳票と計算に使う会社情報。
type Company struct {
	Name           string
	PostalCode     string
	Address        string
	Phone          string
	Fax            string
	Email          string
	Representative string
	RegNo          string
	BankAccount    string
	FiscalStart    int
	Rounding       string
}

// LoadCompany は会社情報を読む。未登録でも既定値で返す。
func LoadCompany(ctx context.Context, q store.Queryer) Company {
	c := Company{FiscalStart: 4, Rounding: RoundFloor}
	var a1, a2 string
	_ = q.QueryRowContext(ctx, `
        SELECT name, postal_code, address1, address2, phone, fax, email, representative,
               invoice_registration_number, bank_account, fiscal_year_start_month, tax_rounding
        FROM company WHERE id = 1`).
		Scan(&c.Name, &c.PostalCode, &a1, &a2, &c.Phone, &c.Fax, &c.Email, &c.Representative,
			&c.RegNo, &c.BankAccount, &c.FiscalStart, &c.Rounding)
	c.Address = strings.TrimSpace(a1 + " " + a2)
	if c.FiscalStart < 1 || c.FiscalStart > 12 {
		c.FiscalStart = 4
	}
	switch c.Rounding {
	case RoundFloor, RoundCeil, RoundHalf:
	default:
		c.Rounding = RoundFloor
	}
	return c
}

// ---------------------------------------------------------------------------
// 再送（二重送信）の検出
// ---------------------------------------------------------------------------

// lookupRequestKey は、同じキーで既に登録済みかを調べる（決まりは biz.LookupRequestKey）。
//
// 画面は登録ごとに一意のキーを送る。二重クリックや通信の再試行で同じキーが
// 再び届いた場合は、新しく作らずに最初の結果を返す。これで納品・入金などの
// 二重計上を防ぐ。キーが空なら検査しない。ほかの人のキーは断る。
func lookupRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, actor int64) (int64, bool, error) {
	return biz.LookupRequestKey(ctx, tx, key, resourceType, actor)
}

func saveRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, id, actor int64) error {
	return biz.SaveRequestKey(ctx, tx, key, resourceType, id, actor)
}

// ---------------------------------------------------------------------------
// 承認
// ---------------------------------------------------------------------------

// ApprovalSummary は伝票の画面に出す承認の状況。
type ApprovalSummary struct {
	RequestID     int64    `json:"request_id"`
	Status        string   `json:"status"`
	StatusLabel   string   `json:"status_label"`
	StepName      string   `json:"step_name"`
	Assignees     []string `json:"assignees"`
	RequesterName string   `json:"requester_name"`
	RequestedAt   string   `json:"requested_at"`
	LastComment   string   `json:"last_comment"`
}

func (s *Service) approvalRequired(ctx context.Context, targetType string) bool {
	if s.approval == nil {
		return false
	}
	required, err := s.approval.IsRequired(ctx, targetType)
	return err == nil && required
}

func (s *Service) approvalSummary(ctx context.Context, targetType string, targetID int64) *ApprovalSummary {
	if s.approval == nil {
		return nil
	}
	req, err := s.approval.Current(ctx, targetType, targetID)
	if err != nil || req == nil {
		return nil
	}
	sum := &ApprovalSummary{
		RequestID: req.ID, Status: req.Status, StatusLabel: req.StatusLabel,
		RequesterName: req.RequesterName, RequestedAt: req.RequestedAt, Assignees: []string{},
	}
	for _, st := range req.Steps {
		if st.StepNo == req.CurrentStepNo {
			sum.StepName = st.Name
			if st.AssigneeNames != nil {
				sum.Assignees = st.AssigneeNames
			}
		}
	}
	for i := len(req.Actions) - 1; i >= 0; i-- {
		if c := strings.TrimSpace(req.Actions[i].Comment); c != "" {
			sum.LastComment = req.Actions[i].ActorName + "：" + c
			break
		}
	}
	return sum
}

// registerApprovalHooks は承認の結果を業務データへ反映する受け口を登録する。
//
// 承認操作と同じトランザクションで呼ばれる。ここでエラーを返すと承認操作ごと
// 取り消されるため、「承認されたのに見積が確定していない」状態にならない。
func registerApprovalHooks() {
	quoteBack := func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
		return transitionQuote(ctx, tx, req.TargetID, QuotePending, QuoteDraft)
	}
	approval.RegisterHook(TargetQuoteConfirm, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return transitionQuote(ctx, tx, req.TargetID, QuoteDraft, QuotePending)
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			if err := transitionQuote(ctx, tx, req.TargetID, QuotePending, QuoteConfirmed); err != nil {
				return err
			}
			// 確定した時点の見積書の内容を固定する（承認の操作と同じトランザクション）
			if _, err := freezeIssued(ctx, tx, DocQuote, req.TargetID, req.RequesterUserID, false); err != nil {
				return err
			}
			uid, tid := req.RequesterUserID, req.TargetID
			return audit.Write(ctx, tx, audit.Entry{
				ActorUserID: &uid, Action: audit.ActionUpdate, TargetType: "quote", TargetID: &tid,
				Summary: "承認が完了したため見積を確定しました（" + req.Title + "）",
			})
		},
		OnReturned:  quoteBack,
		OnRejected:  quoteBack,
		OnWithdrawn: quoteBack,
	})

	invoiceBack := func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
		return transitionInvoice(ctx, tx, req.TargetID, InvoicePending, InvoiceDraft)
	}
	approval.RegisterHook(TargetInvoiceIssue, approval.Hook{
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return transitionInvoice(ctx, tx, req.TargetID, InvoiceDraft, InvoicePending)
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return issueInvoiceTx(ctx, tx, req.TargetID, InvoicePending, req.RequesterUserID, "承認が完了したため発行")
		},
		OnReturned:  invoiceBack,
		OnRejected:  invoiceBack,
		OnWithdrawn: invoiceBack,
	})

	// 返還請求書の発行（承認されるまで発行せず、売上も在庫も動かさない）
	registerCreditApprovalHook()

	approval.RegisterHook(TargetInvoiceCancel, approval.Hook{
		// 申請の時点でも「入金が無いこと」を確かめる（承認待ちのあいだに入金されることがある）
		OnSubmitted: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			return checkInvoiceCancellable(ctx, tx, req.TargetID)
		},
		OnApproved: func(ctx context.Context, tx *sql.Tx, req *approval.Request) error {
			reason := ""
			if len(req.Actions) > 0 {
				reason = req.Actions[0].Comment
			}
			return cancelInvoiceTx(ctx, tx, req.TargetID, reason, req.RequesterUserID)
		},
	})
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

func parseDocDate(s string) (time.Time, error) {
	return timeutil.ParseDate(s, timeutil.JST)
}

func isDate(s string) bool {
	if s == "" {
		return false
	}
	_, err := time.Parse(timeutil.DateLayout, s)
	return err == nil
}

func today() string { return timeutil.Today(timeutil.JST) }

// addDays は YYYY-MM-DD に日数を足す。
func addDays(date string, days int) string {
	t, err := parseDocDate(date)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, days).Format(timeutil.DateLayout)
}

// customerName は顧客名を返す。存在しなければ入力の誤りとして扱う。
func customerName(ctx context.Context, q store.Queryer, id int64) (string, error) {
	var name string
	err := q.QueryRowContext(ctx,
		`SELECT name FROM customer WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", invalid(map[string]string{"customer_id": "お客様が見つかりません。一覧から選び直してください。"})
	}
	return name, err
}

// ensureContact は担当者がその顧客のものかを確かめる。
func ensureContact(ctx context.Context, q store.Queryer, customerID int64, contactID *int64) error {
	if contactID == nil || *contactID == 0 {
		return nil
	}
	var n int
	if err := q.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM customer_contact
        WHERE id = ? AND customer_id = ? AND deleted_at IS NULL`, *contactID, customerID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return invalid(map[string]string{"contact_id": "先方の担当者が、このお客様のものではありません。選び直してください。"})
	}
	return nil
}

func normalizeContact(id *int64) any {
	if id == nil || *id == 0 {
		return nil
	}
	return *id
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func pct(part, whole int64) int {
	if whole <= 0 {
		return 0
	}
	p := int(part * 100 / whole)
	if p > 100 {
		p = 100
	}
	return p
}

func formatDateJP(s string) string {
	if len(s) == 10 {
		return s[0:4] + "/" + s[5:7] + "/" + s[8:10]
	}
	return s
}

func errorf(format string, args ...any) error { return fmt.Errorf(format, args...) }
