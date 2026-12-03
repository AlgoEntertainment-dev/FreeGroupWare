package sales

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 取引の流れ（見積 → 受注 → 納品 → 請求 → 入金）と、次にできる操作
// ---------------------------------------------------------------------------

// FlowHidden は、見る人がその段階の伝票を見てよくないときの状態（中身の番号・金額・進み具合を返さない）。
const FlowHidden = "hidden"

// FlowStage は取引の流れの 1 段階。画面では左から順に並べ、今どこにいるかを示す。
type FlowStage struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	State  string `json:"state"` // done（済）/ current（進行中）/ todo（これから）/ stopped（止まった）/ skipped（なし）/ hidden（見てよくない）
	Detail string `json:"detail"`
	Link   string `json:"link,omitempty"`
	// Hidden は、見る人がこの段階の伝票を見てよくないため、中身（番号・金額・進み具合・リンク）を空にしたこと
	Hidden bool `json:"hidden"`
}

// stageOr は、見せてよい段階はそのまま返し、見せない段階は中身を空にして返す。
func stageOr(show bool, st FlowStage) FlowStage {
	if show {
		return st
	}
	return FlowStage{Key: st.Key, Label: st.Label, State: FlowHidden, Hidden: true}
}

// Action は「次にできる操作」。権限による絞り込みは HTTP 層で行う。
type Action struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Primary  bool   `json:"primary"`
	Variant  string `json:"variant"` // save / submit / approve / danger / 空（通常）
	Disabled bool   `json:"disabled"`
	Hint     string `json:"hint"`
	Link     string `json:"link,omitempty"`
}

func quoteOnlyFlow(q Quote) []FlowStage {
	state, detail := "current", q.QuoteNo+"　"+QuoteStatusLabel(q.Status)
	if q.Status == QuoteLost {
		state, detail = "stopped", q.QuoteNo+"　失注"
	}
	return []FlowStage{
		{Key: "quote", Label: "見積", State: state, Detail: detail, Link: fmt.Sprintf("/quotes/%d", q.ID)},
		{Key: "order", Label: "受注", State: "todo", Detail: "見積が確定したら受注にします"},
		{Key: "delivery", Label: "納品", State: "todo"},
		{Key: "invoice", Label: "請求", State: "todo"},
		{Key: "payment", Label: "入金", State: "todo"},
	}
}

// orderFlow は受注を中心に、取引の流れの状況をまとめる。
//
// v で出さない段階は中身（番号・金額・進み具合・リンク）を空にし、その段階の金額は読まない。
// 出す段階の状態も、出さない段階の情報では変えない（納品を見てよくない人には、完納かどうかで請求の状態を変えない）。
func (s *Service) orderFlow(ctx context.Context, orderID int64, v FlowView) []FlowStage {
	q := s.db.Read()
	var (
		orderNo, status, orderedOn, quoteNo string
		subtotal                            int64
		quoteID                             sql.NullInt64
	)
	if err := q.QueryRowContext(ctx, `
        SELECT so.order_no, so.status, so.ordered_on, so.subtotal, so.source_quote_id, COALESCE(qt.quote_no, '')
        FROM sales_order so LEFT JOIN quote qt ON qt.id = so.source_quote_id WHERE so.id = ?`, orderID).
		Scan(&orderNo, &status, &orderedOn, &subtotal, &quoteID, &quoteNo); err != nil {
		return nil
	}
	showPayment := v.Payment && v.Invoice

	var delivered, invoicedIssued, invoicedDraft int64
	if v.Delivery {
		_ = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(subtotal), 0) FROM delivery WHERE order_id = ? AND status = 'issued'
        AND deleted_at IS NULL`, orderID).Scan(&delivered)
	}
	if v.Invoice {
		_ = q.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(CASE WHEN i.status = 'issued' THEN il.amount ELSE 0 END), 0),
               COALESCE(SUM(CASE WHEN i.status IN ('draft','pending') THEN il.amount ELSE 0 END), 0)
        FROM invoice_line il JOIN invoice i ON i.id = il.invoice_id
        WHERE il.order_id = ? AND i.deleted_at IS NULL`, orderID).Scan(&invoicedIssued, &invoicedDraft)
	}

	var invTotal, invPaid int64
	if showPayment {
		_ = q.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(i.total - i.credited_amount), 0), COALESCE(SUM(i.paid_amount), 0) FROM invoice i
        WHERE i.status = 'issued' AND i.deleted_at IS NULL
          AND i.id IN (SELECT invoice_id FROM invoice_line WHERE order_id = ?)`, orderID).Scan(&invTotal, &invPaid)
	}

	stages := []FlowStage{}
	if quoteID.Valid {
		stages = append(stages, stageOr(v.Quote, FlowStage{Key: "quote", Label: "見積", State: "done", Detail: quoteNo + "　確定",
			Link: fmt.Sprintf("/quotes/%d", quoteID.Int64)}))
	} else {
		stages = append(stages, FlowStage{Key: "quote", Label: "見積", State: "skipped", Detail: "見積なしで受注"})
	}

	if status == OrderCancelled {
		stages = append(stages,
			stageOr(v.Order, FlowStage{Key: "order", Label: "受注", State: "stopped", Detail: orderNo + "　取消", Link: fmt.Sprintf("/orders/%d", orderID)}),
			stageOr(v.Delivery, FlowStage{Key: "delivery", Label: "納品", State: "stopped"}),
			stageOr(v.Invoice, FlowStage{Key: "invoice", Label: "請求", State: "stopped"}),
			stageOr(showPayment, FlowStage{Key: "payment", Label: "入金", State: "stopped"}))
		return stages
	}
	stages = append(stages, stageOr(v.Order, FlowStage{Key: "order", Label: "受注", State: "done",
		Detail: orderNo + "　" + formatDateJP(orderedOn), Link: fmt.Sprintf("/orders/%d", orderID)}))

	dStage := FlowStage{Key: "delivery", Label: "納品"}
	switch {
	case delivered <= 0:
		dStage.State, dStage.Detail = "current", "まだ納品していません"
	case delivered < subtotal:
		dStage.State, dStage.Detail = "current", fmt.Sprintf("一部納品（%d%%）", pct(delivered, subtotal))
	default:
		dStage.State, dStage.Detail = "done", "納品完了"
	}
	stages = append(stages, stageOr(v.Delivery, dStage))

	iStage := FlowStage{Key: "invoice", Label: "請求"}
	switch {
	case invoicedIssued <= 0 && invoicedDraft <= 0:
		iStage.State = "todo"
		if v.Delivery && delivered > 0 {
			iStage.State, iStage.Detail = "current", "納品済みの分をまだ請求していません"
		}
	case invoicedIssued <= 0:
		iStage.State, iStage.Detail = "current", "請求書を作成中"
	case invoicedIssued < subtotal || (v.Delivery && dStage.State != "done"):
		iStage.State, iStage.Detail = "current", fmt.Sprintf("一部請求（%s）", FormatYen(invoicedIssued))
	default:
		iStage.State, iStage.Detail = "done", "請求済み"
	}
	stages = append(stages, stageOr(v.Invoice, iStage))

	pStage := FlowStage{Key: "payment", Label: "入金"}
	switch {
	case invTotal <= 0:
		pStage.State = "todo"
	case invPaid <= 0:
		pStage.State, pStage.Detail = "current", "入金待ち（"+FormatYen(invTotal)+"）"
	case invPaid < invTotal || iStage.State != "done":
		pStage.State, pStage.Detail = "current", fmt.Sprintf("一部入金（%s／%s）", FormatYen(invPaid), FormatYen(invTotal))
	default:
		pStage.State, pStage.Detail = "done", "入金済み（"+FormatYen(invPaid)+"）"
	}
	stages = append(stages, stageOr(showPayment, pStage))
	return stages
}

func invoiceFlow(inv Invoice) []FlowStage {
	d := FlowStage{Key: "delivery", Label: "納品", State: "done", Detail: strings.Join(inv.DeliveryNos, "、")}
	i := FlowStage{Key: "invoice", Label: "請求", Detail: inv.InvoiceNo + "　" + InvoiceStatusLabel(inv.Status)}
	p := FlowStage{Key: "payment", Label: "入金"}
	switch inv.Status {
	case InvoiceCancelled:
		i.State, p.State = "stopped", "stopped"
	case InvoiceIssued:
		i.State = "done"
		switch {
		case inv.PaidAmount <= 0:
			p.State, p.Detail = "current", "入金待ち（"+FormatYen(inv.Total)+"）"
		case inv.PaidAmount < inv.Total:
			p.State, p.Detail = "current", fmt.Sprintf("一部入金（残り %s）", FormatYen(inv.Total-inv.PaidAmount))
		default:
			p.State, p.Detail = "done", "入金済み"
		}
	default:
		i.State, p.State = "current", "todo"
	}
	return []FlowStage{d, i, p}
}

func quoteActions(q Quote) []Action {
	var a []Action
	pdf := Action{Key: "pdf", Label: "PDFで見る・印刷する"}
	excel := Action{Key: "excel", Label: "Excelで保存する"}
	dup := Action{Key: "duplicate", Label: "複製して新しく作る"}

	switch {
	case q.OrderID != nil:
		a = append(a, Action{Key: "open_order", Label: "受注 " + q.OrderNo + " を見る", Primary: true,
			Link: fmt.Sprintf("/orders/%d", *q.OrderID)}, pdf, excel, dup)
	case q.Superseded && q.NewerQuoteID != nil:
		a = append(a, Action{Key: "open_newer", Label: "新しい版 " + q.NewerQuoteNo + " を見る", Primary: true,
			Link: fmt.Sprintf("/quotes/%d", *q.NewerQuoteID)}, pdf, dup)
	case q.Status == QuoteDraft:
		a = append(a, Action{Key: "edit", Label: "内容を直す"})
		if q.ApprovalRequired {
			a = append(a, Action{Key: "submit", Label: "承認を申請する", Primary: true, Variant: "submit",
				Hint: "承認が終わると、見積は自動で確定します。"})
		} else {
			a = append(a, Action{Key: "confirm", Label: "見積を確定する", Primary: true, Variant: "save",
				Hint: "確定すると内容は変更できなくなり、受注にできるようになります。"})
		}
		a = append(a, pdf, excel, dup, Action{Key: "lost", Label: "失注にする", Variant: "danger"})
	case q.Status == QuotePending:
		a = append(a, openApprovalAction(q.Approval,
			"承認待ちのあいだは内容を変更できません。直す場合は申請を取り下げてください。", QuoteApprovalAfter), pdf, excel)
	case q.Status == QuoteConfirmed:
		a = append(a,
			Action{Key: "convert", Label: "受注にする", Primary: true, Variant: "save",
				Hint: "見積の明細をそのまま引き継いで受注を作ります。入力し直す必要はありません。"},
			pdf, excel,
			Action{Key: "revise", Label: "改訂版を作る", Hint: "内容を変える場合は、新しい版を作ります。元の見積は記録として残ります。"},
			dup, Action{Key: "lost", Label: "失注にする", Variant: "danger"})
	default: // 失注・期限切れ
		a = append(a, Action{Key: "revise", Label: "改訂版を作る"}, dup, pdf)
	}
	return a
}

func orderActions(o Order) []Action {
	if o.Status == OrderCancelled {
		return []Action{}
	}
	var a []Action
	if o.HasRemaining {
		a = append(a, Action{Key: "add_delivery", Label: "納品を登録する", Primary: true, Variant: "save",
			Hint: "今回納める数量を入力します。分けて納める（分納）こともできます。"})
	}
	if o.UninvoicedDelivered {
		a = append(a, Action{Key: "create_invoice", Label: "請求書を作る", Primary: !o.HasRemaining, Variant: "save",
			Link: fmt.Sprintf("/invoices/new?customer_id=%d", o.CustomerID)})
	}
	// 受注書・注文請書（お客様に渡す形で、決まった内容を残す）
	ackLabel := "受注書・注文請書を発行する"
	ackHint := "受注の内容（品目・金額・納期）を、お客様に渡せる帳票にします。"
	if len(o.Acks) > 0 {
		ackLabel, ackHint = "受注書・注文請書を出し直す", "新しい版を発行し、前の版を「差し替え済み」にします。前の版の記録と帳票は残ります。"
	}
	a = append(a, Action{Key: "issue_ack", Label: ackLabel, Hint: ackHint})
	// 完了した受注は直せない（直す画面でも断る）。行き止まりのボタンを出さない
	if o.Status != OrderClosed {
		a = append(a, Action{Key: "edit", Label: "内容を直す"})
	}
	cancel := Action{Key: "cancel", Label: "受注を取り消す", Variant: "danger"}
	for _, d := range o.Deliveries {
		if d.Status == DeliveryIssued {
			cancel.Disabled = true
			cancel.Hint = "納品が登録されているため取り消せません。先に納品を取り消してください。"
			break
		}
	}
	a = append(a, cancel)
	return a
}

func deliveryActions(d Delivery) []Action {
	a := []Action{
		{Key: "pdf", Label: "納品書をPDFで見る・印刷する", Primary: d.Status == DeliveryIssued && d.Invoiced},
		{Key: "excel", Label: "Excelで保存する"},
	}
	if d.Status != DeliveryIssued {
		return a
	}
	if !d.Invoiced {
		a = append(a, Action{Key: "create_invoice", Label: "請求書を作る", Primary: true, Variant: "save",
			Link: fmt.Sprintf("/invoices/new?customer_id=%d", d.CustomerID)})
	}
	cancel := Action{Key: "cancel", Label: "納品を取り消す", Variant: "danger"}
	if d.Invoiced {
		cancel.Disabled = true
		cancel.Hint = "請求書に含まれているため取り消せません。先に請求書を取り消してください。"
	}
	return append(a, cancel)
}

func invoiceActions(inv Invoice) []Action {
	pdf := Action{Key: "pdf", Label: "PDFで見る・印刷する"}
	excel := Action{Key: "excel", Label: "Excelで保存する"}
	switch inv.Status {
	case InvoiceDraft:
		var a []Action
		if inv.IssueApprovalRequired {
			a = append(a, Action{Key: "submit_issue", Label: "発行の承認を申請する", Primary: true, Variant: "submit",
				Hint: "承認が終わると、請求書は自動で発行されます。"})
		} else {
			a = append(a, Action{Key: "issue", Label: "請求書を発行する", Primary: true, Variant: "save",
				Hint: "発行すると、お客様へ渡せる正式な請求書になります。"})
		}
		pdf.Label = "下書きをPDFで見る"
		return append(a, pdf, excel, Action{Key: "cancel", Label: "この請求書を取りやめる", Variant: "danger",
			Hint: "取りやめると、含めた納品は「未請求」に戻ります。"})
	case InvoicePending:
		return []Action{openApprovalAction(inv.IssueApproval, "", InvoiceApprovalAfter), pdf}
	case InvoiceIssued:
		var a []Action
		if inv.Outstanding > 0 {
			a = append(a, Action{Key: "add_payment", Label: "入金を登録する", Primary: true, Variant: "save",
				Link: fmt.Sprintf("/payments/new?customer_id=%d&invoice_id=%d", inv.CustomerID, inv.ID)})
		}
		a = append(a, pdf, excel, Action{Key: "reissue", Label: "再発行する", Hint: "紛失などで再度お渡しするとき。回数が記録されます。"})
		a = append(a, Action{Key: "credit_note", Label: "返品・値引きの返還請求書を作る",
			Link: fmt.Sprintf("/invoices/%d/credit-notes/new", inv.ID),
			Hint: "返品・値引き・割戻しのときに、適格返還請求書を発行します。請求書の残高が減ります。"})
		liveCredits := hasLiveCredit(inv.CreditNotes)
		correct := Action{Key: "correct", Label: "訂正版を作る（修正インボイス）",
			Hint: "この請求書を取り消し、正しい内容の請求書（訂正版）を作成中で作ります。訂正版には、どの請求書を訂正したかを記載します。"}
		switch {
		case inv.CancelApprovalRequired:
			correct.Disabled = true
			correct.Hint = "取消に承認が要る設定です。先に「取消の承認を申請する」で取り消し、取り消した請求書の画面で「訂正版を作る」を押してください。"
		case inv.PaidAmount > 0:
			correct.Disabled = true
			correct.Hint = "入金が登録されているため、訂正版を作れません。先に入金を取り消してください。"
		case liveCredits:
			correct.Disabled = true
			correct.Hint = "返還請求書（返品・値引き）があるため、訂正版を作れません。先に返還請求書を取り消してください。"
		}
		a = append(a, correct)
		cancel := Action{Key: "cancel", Label: "請求書を取り消す", Variant: "danger"}
		if inv.CancelApprovalRequired {
			cancel = Action{Key: "submit_cancel", Label: "取消の承認を申請する", Variant: "danger"}
		}
		switch {
		case inv.PaidAmount > 0:
			cancel.Disabled = true
			cancel.Hint = "入金が登録されているため取り消せません。先に入金を取り消してください。"
		case liveCredits:
			cancel.Disabled = true
			cancel.Hint = "返還請求書（返品・値引き）があるため取り消せません。先に返還請求書を取り消してください。"
		}
		if inv.CancelApproval != nil && inv.CancelApproval.Status == "pending" {
			cancel.Disabled = true
			cancel.Hint = "取消の承認待ちです。"
		}
		return append(a, cancel)
	default:
		pdf.Label = "取り消した請求書をPDFで見る"
		a := []Action{pdf}
		// 発行したあとに取り消した請求書は、訂正版（修正インボイス）を作れる（訂正版がまだ無いとき）
		if inv.IssuedAt != "" && !hasLiveCorrection(inv.CorrectedBy) {
			a = append([]Action{{Key: "correct", Label: "訂正版を作る（修正インボイス）", Primary: true,
				Hint: "取り消した請求書と同じ納品で、正しい内容の請求書（訂正版）を作成中で作ります。訂正版には、この請求書を訂正したことを記載します。"}}, a...)
		}
		return a
	}
}

// 承認が終わったあとに起きること（「承認の状況を見る」を押せないときの説明に添える）。
const (
	QuoteApprovalAfter   = "承認が終わると、見積は自動で確定します。"
	InvoiceApprovalAfter = "承認が終わると、請求書は自動で発行されます。"
)

// openApprovalAction は「承認の状況を見る」。申請が分からないときは、押しても何も起きないボタンにせず、
// 押せない理由を出す（行き止まりのボタンを出さない）。
func openApprovalAction(ap *ApprovalSummary, hint, after string) Action {
	if ap == nil || ap.RequestID == 0 {
		return approvalUnavailable(after)
	}
	return Action{Key: "open_approval", Label: "承認の状況を見る", Primary: true,
		Link: fmt.Sprintf("/approvals/%d", ap.RequestID), Hint: hint}
}

func approvalUnavailable(after string) Action {
	return Action{Key: "open_approval", Label: "承認の状況を見る", Primary: true, Disabled: true,
		Hint: "承認の経過は、申請した人と承認する人が「申請・承認」の画面で確かめられます。" + after}
}

// HideApprovalLink は、見る人が開けない申請への「承認の状況を見る」を、押せない理由つきのボタンに替える
// （開くと「見られません」と断られる画面へ誘わない）。見られるかどうかは、呼ぶ側が申請・承認の見られる範囲で決める。
func HideApprovalLink(actions []Action, after string) []Action {
	out := make([]Action, len(actions))
	for i, a := range actions {
		if a.Key == "open_approval" && a.Link != "" {
			a = approvalUnavailable(after)
		}
		out[i] = a
	}
	return out
}

// ---------------------------------------------------------------------------
// 売上集計（受注日・納品日・入金日の 3 基準）
// ---------------------------------------------------------------------------

// 集計の基準。
const (
	BasisOrder    = "order"
	BasisDelivery = "delivery"
	BasisPayment  = "payment"
)

// BasisLabel は基準の表示名を返す。
func BasisLabel(b string) string {
	switch b {
	case BasisOrder:
		return "受注日ベース"
	case BasisDelivery:
		return "納品日ベース"
	case BasisPayment:
		return "入金日ベース"
	default:
		return b
	}
}

// GroupLabel は集計単位の表示名を返す。
func GroupLabel(g string) string {
	return map[string]string{
		"day": "日別", "month": "月別", "year": "年別", "customer": "お客様別",
		"staff": "担当者別", "department": "部署別", "item": "品目別",
	}[g]
}

// ReportFilter は集計の条件。
type ReportFilter struct {
	Basis   string
	From    string
	To      string
	GroupBy string
	// Scope は数える伝票の範囲（見られない伝票の金額を集計に入れないため）。ゼロ値は何も数えない
	Scope ReportScope
}

// ReportScope は、基準ごとに数える伝票の範囲。並べた範囲のすべてに入る伝票だけを数える。
//
//   - Order    … 受注日ベースの受注
//   - Delivery … 納品日ベースの納品
//   - Payment  … 入金日ベースの充当先の請求書（入金の額は充当した請求書の担当部署のものとして数える）
type ReportScope struct {
	Order    []salesscope.Access
	Delivery []salesscope.Access
	Payment  []salesscope.Access
	// Limited は、範囲を絞っていること（集計の注記に出す）
	Limited bool
}

// FullReportScope は範囲を限らない集計の範囲（テスト用）。
func FullReportScope() ReportScope {
	all := []salesscope.Access{salesscope.Full()}
	return ReportScope{Order: all, Delivery: all, Payment: all}
}

// clauses は範囲の条件をすべて AND でつなぐ。範囲が 1 つも無ければ何も数えない。
func clauses(list []salesscope.Access, k salesscope.Kind, alias string) (string, []any) {
	if len(list) == 0 {
		return "1=0", nil
	}
	parts := make([]string, 0, len(list))
	var args []any
	for _, a := range list {
		c, ca := a.Clause(k, alias)
		parts = append(parts, c)
		args = append(args, ca...)
	}
	return strings.Join(parts, " AND "), args
}

// ReportRow は集計の 1 行。
//
// 混ぜない: Amount は「当初売上」（返品・値引きを引く前）、Returns・Discounts は
// 返還請求書で戻した分、NetAmount は純売上、Cancelled は取り消した伝票（当初売上に入れない）。
type ReportRow struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Amount int64  `json:"amount"` // 当初売上。税込（品目別は税抜）
	Net    int64  `json:"net"`    // 当初売上の税抜（入金日ベースでは 0）
	Count  int    `json:"count"`
	// Returns は返品（返還請求書 kind=return）、Discounts は値引き・割戻し・その他の対価の返還等。
	// Amount と同じ税の区分（品目別は税抜、ほかは税込）
	Returns   int64 `json:"returns"`
	Discounts int64 `json:"discounts"`
	// NetAmount は純売上 ＝ Amount − Returns − Discounts（入金日ベースでは Amount と同じ。下の注記を参照）
	NetAmount int64 `json:"net_amount"`
	// Cancelled は取り消した伝票の金額（当初売上には入れない。取り消した日ではなく、元の伝票の日で数える）
	Cancelled int64 `json:"cancelled"`
	// CancelledCount は取り消した伝票の件数
	CancelledCount int `json:"cancelled_count"`
}

// ReportRateRow は税率ごとの金額（適格請求書の区分と同じ分け方）。
type ReportRateRow struct {
	TaxRate int `json:"tax_rate"`
	// Taxable・Tax は当初売上の対価の額（税抜）と消費税額
	Taxable int64 `json:"taxable"`
	Tax     int64 `json:"tax"`
	// CreditTaxable・CreditTax は返還等（返品・値引き）の対価の額（税抜）と消費税額
	CreditTaxable int64 `json:"credit_taxable"`
	CreditTax     int64 `json:"credit_tax"`
	// NetTaxable・NetTax は差し引きの対価の額（税抜）と消費税額
	NetTaxable int64 `json:"net_taxable"`
	NetTax     int64 `json:"net_tax"`
}

// ReportBreakdown は、当初売上・値引き・返品・取消・純売上を、混ぜずに並べたもの。
type ReportBreakdown struct {
	// GrossExcluding は当初売上（税抜。伝票の値引きを引く前）
	GrossExcluding int64 `json:"gross_excluding"`
	// DocDiscount は伝票の値引き（税抜。受注・請求書の「値引き」の欄）
	DocDiscount int64 `json:"doc_discount"`
	// TaxableExcluding は対価の額（税抜。伝票の値引きを引いたあと）、Tax はその消費税
	TaxableExcluding int64 `json:"taxable_excluding"`
	Tax              int64 `json:"tax"`
	// GrossIncluding は当初売上（税込）
	GrossIncluding int64 `json:"gross_including"`
	// 返品（返還請求書 kind=return）
	ReturnExcluding int64 `json:"return_excluding"`
	ReturnTax       int64 `json:"return_tax"`
	ReturnIncluding int64 `json:"return_including"`
	// 値引き・割戻し・その他の対価の返還等（返還請求書 kind≠return）
	CreditDiscountExcluding int64 `json:"credit_discount_excluding"`
	CreditDiscountTax       int64 `json:"credit_discount_tax"`
	CreditDiscountIncluding int64 `json:"credit_discount_including"`
	// 純売上 ＝ 当初売上 − 返品 − 値引き（返還請求書）
	NetExcluding int64 `json:"net_excluding"`
	NetTax       int64 `json:"net_tax"`
	NetIncluding int64 `json:"net_including"`
	// 取消（取り消した伝票。当初売上にも純売上にも入れない）
	CancelledIncluding int64 `json:"cancelled_including"`
	CancelledCount     int   `json:"cancelled_count"`
	// Rates は税率ごとの金額（入金日ベースでは空）
	Rates []ReportRateRow `json:"rates"`
	// CreditNoteCount は数えた返還請求書の件数
	CreditNoteCount int `json:"credit_note_count"`
	// CreditTiming は、この基準で返品・値引きをいつ反映するかの説明
	CreditTiming string `json:"credit_timing"`
}

// Receivable は、期間の終わりの日の時点の売掛残高（請求済み・返還済み・入金済み・未入金）。
type Receivable struct {
	AsOf string `json:"as_of"`
	// Invoiced は発行した請求書の合計（税込。取り消したものを除く）
	Invoiced int64 `json:"invoiced"`
	// Credited は返還請求書で戻した額（税込）
	Credited int64 `json:"credited"`
	// Paid は入金で充当した額（税込）
	Paid int64 `json:"paid"`
	// Outstanding は売掛残高 ＝ 請求済み − 返還済み − 入金済み
	Outstanding int64 `json:"outstanding"`
	// Overdue は、そのうち支払期限を過ぎているもの
	Overdue      int64 `json:"overdue"`
	OverdueCount int   `json:"overdue_count"`
	InvoiceCount int   `json:"invoice_count"`
}

// Report は集計の結果。
type Report struct {
	Basis        string      `json:"basis"`
	BasisLabel   string      `json:"basis_label"`
	From         string      `json:"from"`
	To           string      `json:"to"`
	GroupBy      string      `json:"group_by"`
	GroupLabel   string      `json:"group_label"`
	Rows         []ReportRow `json:"rows"`
	Total        int64       `json:"total"`
	NetTotal     int64       `json:"net_total"`
	Count        int         `json:"count"`
	NetAvailable bool        `json:"net_available"`
	AmountLabel  string      `json:"amount_label"`
	Notes        []string    `json:"notes"`
	// Breakdown は、当初売上・値引き・返品・取消・純売上・税率ごとの金額（混ぜない）
	Breakdown ReportBreakdown `json:"breakdown"`
	// Receivable は期間の終わりの日の売掛残高（請求書を見る範囲で数える）
	Receivable Receivable `json:"receivable"`
}

// SalesReport は売上を 1 つの基準で集計する。
//
// 二重計上を防ぐため、基準ごとに集計元のテーブルを 1 つに固定している。
//   - 受注日ベース … 受注（sales_order）。取消を除く
//   - 納品日ベース … 納品（delivery）。取消を除く
//   - 入金日ベース … 入金の請求への充当（payment_allocation）。取り消した入金を除く
//
// 入金日ベースを「請求書単位」で数えると、分割入金のときに二重に数えてしまう。
// 充当（消込）の行を数えることで、1 円も二重にならない。
func (s *Service) SalesReport(ctx context.Context, f ReportFilter) (*Report, error) {
	if f.Basis == "" {
		f.Basis = BasisOrder
	}
	if f.GroupBy == "" {
		f.GroupBy = "month"
	}
	if f.From == "" || f.To == "" {
		from, to := s.defaultPeriod(ctx)
		if f.From == "" {
			f.From = from
		}
		if f.To == "" {
			f.To = to
		}
	}
	errs := map[string]string{}
	if !isDate(f.From) || !isDate(f.To) {
		errs["period"] = "期間の日付が正しくありません。"
	} else if f.From > f.To {
		errs["period"] = "期間の開始日は終了日より前にしてください。"
	}
	switch f.Basis {
	case BasisOrder, BasisDelivery, BasisPayment:
	default:
		errs["basis"] = "集計の基準を選んでください。"
	}
	if GroupLabel(f.GroupBy) == "" {
		errs["group_by"] = "集計の単位を選んでください。"
	}
	if f.Basis == BasisPayment && f.GroupBy == "item" {
		errs["group_by"] = "入金は品目に結びつかないため、入金日ベースでは品目別に集計できません。"
	}
	if len(errs) > 0 {
		return nil, invalid(errs)
	}

	rep := &Report{
		Basis: f.Basis, BasisLabel: BasisLabel(f.Basis), From: f.From, To: f.To,
		GroupBy: f.GroupBy, GroupLabel: GroupLabel(f.GroupBy), Rows: []ReportRow{},
		NetAvailable: f.Basis != BasisPayment, AmountLabel: "税込金額", Notes: []string{},
	}

	// 部署別は伝票の担当部署で分ける。見てよい範囲（担当部署）の条件も、同じ伝票に掛ける。
	// active は数える伝票の条件、cancelled は取り消した伝票の条件（当初売上には入れず、別に数える）
	var from, active, cancelled, dateCol, amount, net, count, scope string
	var scopeArgs []any
	switch {
	case f.GroupBy == "item" && f.Basis == BasisOrder:
		from = `FROM order_line x JOIN sales_order so ON so.id = x.order_id
                JOIN customer c ON c.id = so.customer_id
                LEFT JOIN employee e ON e.id = so.staff_employee_id
                LEFT JOIN department dp ON dp.id = so.department_id
                WHERE so.deleted_at IS NULL`
		active, cancelled = `so.status <> 'cancelled'`, `so.status = 'cancelled'`
		scope, scopeArgs = clauses(f.Scope.Order, salesscope.Order, "so")
		dateCol, amount, net, count = "so.ordered_on", "x.amount", "x.amount", "COUNT(*)"
		rep.AmountLabel = "税抜金額"
		rep.Notes = append(rep.Notes, "品目別は明細の税抜金額です。伝票全体の値引きは品目に割り振っていません。")
	case f.GroupBy == "item" && f.Basis == BasisDelivery:
		from = `FROM delivery_line x JOIN delivery d ON d.id = x.delivery_id
                JOIN customer c ON c.id = d.customer_id
                LEFT JOIN sales_order so ON so.id = d.order_id
                LEFT JOIN employee e ON e.id = so.staff_employee_id
                LEFT JOIN department dp ON dp.id = d.department_id
                WHERE d.deleted_at IS NULL`
		active, cancelled = `d.status = 'issued'`, `d.status = 'cancelled'`
		scope, scopeArgs = clauses(f.Scope.Delivery, salesscope.Delivery, "d")
		dateCol, amount, net, count = "d.delivered_on", "x.amount", "x.amount", "COUNT(*)"
		rep.AmountLabel = "税抜金額"
		rep.Notes = append(rep.Notes, "品目別は明細の税抜金額です。")
	case f.Basis == BasisOrder:
		from = `FROM sales_order so JOIN customer c ON c.id = so.customer_id
                LEFT JOIN employee e ON e.id = so.staff_employee_id
                LEFT JOIN department dp ON dp.id = so.department_id
                WHERE so.deleted_at IS NULL`
		active, cancelled = `so.status <> 'cancelled'`, `so.status = 'cancelled'`
		scope, scopeArgs = clauses(f.Scope.Order, salesscope.Order, "so")
		dateCol, amount, net, count = "so.ordered_on", "so.total", "so.subtotal - so.discount", "COUNT(*)"
		rep.Notes = append(rep.Notes, "当初売上には、取り消した受注を含みません（取消は別に数えます）。")
	case f.Basis == BasisDelivery:
		from = `FROM delivery d JOIN customer c ON c.id = d.customer_id
                LEFT JOIN sales_order so ON so.id = d.order_id
                LEFT JOIN employee e ON e.id = so.staff_employee_id
                LEFT JOIN department dp ON dp.id = d.department_id
                WHERE d.deleted_at IS NULL`
		active, cancelled = `d.status = 'issued'`, `d.status = 'cancelled'`
		scope, scopeArgs = clauses(f.Scope.Delivery, salesscope.Delivery, "d")
		dateCol, amount, net, count = "d.delivered_on", "d.total", "d.subtotal", "COUNT(*)"
		rep.Notes = append(rep.Notes, "当初売上には、取り消した納品を含みません（取消は別に数えます）。")
	default: // 入金日ベース
		from = `FROM payment_allocation pa JOIN payment p ON p.id = pa.payment_id
                JOIN invoice i ON i.id = pa.invoice_id
                JOIN customer c ON c.id = p.customer_id
                LEFT JOIN employee e ON e.id = c.staff_employee_id
                LEFT JOIN department dp ON dp.id = i.department_id
                WHERE p.deleted_at IS NULL`
		active, cancelled = `p.cancelled_at IS NULL`, `p.cancelled_at IS NOT NULL`
		scope, scopeArgs = clauses(f.Scope.Payment, salesscope.Invoice, "i")
		dateCol, amount, net, count = "p.paid_on", "pa.amount", "0", "COUNT(DISTINCT p.id)"
		rep.Notes = append(rep.Notes,
			"請求書に充当した入金額（税込）です。取り消した入金と、どの請求書にも充当していない入金は含みません。",
			"担当者別は、お客様に登録した「自社の担当者」で分けています。部署別は、充当した請求書の担当部署で分けています。")
	}
	if f.GroupBy == "department" && f.Basis != BasisPayment {
		rep.Notes = append(rep.Notes, "部署別は、伝票の担当部署で分けています。")
	}
	if f.Scope.Limited {
		rep.Notes = append(rep.Notes, "見る権限の範囲（担当部署）の伝票だけを数えています。ほかの部署の金額は含みません。")
	}

	var key, label, order string
	switch f.GroupBy {
	case "day":
		key, label, order = dateCol, dateCol, "k"
	case "month":
		key, label, order = "substr("+dateCol+", 1, 7)", "substr("+dateCol+", 1, 7)", "k"
	case "year":
		key, label, order = "substr("+dateCol+", 1, 4)", "substr("+dateCol+", 1, 4)", "k"
	case "customer":
		key, label, order = "CAST(c.id AS TEXT)", "c.name", "a DESC"
	case "staff":
		key, label, order = "COALESCE(CAST(e.id AS TEXT), '')",
			"COALESCE(e.last_name || ' ' || e.first_name, '（担当者なし）')", "a DESC"
	case "department":
		key, label, order = "COALESCE(CAST(dp.id AS TEXT), '')", "COALESCE(dp.name, '（全社共通）')", "a DESC"
	case "item":
		key, label, order = "x.item_name", "x.item_name", "a DESC"
	}

	// 1) 当初売上（列名・式は上で固定した値のみ。利用者の入力を SQL に埋め込まない）
	query := `SELECT ` + key + ` AS k, MIN(` + label + `), COALESCE(SUM(` + amount + `), 0) AS a,
                COALESCE(SUM(` + net + `), 0), ` + count + `
              ` + from + ` AND ` + active + ` AND ` + scope + ` AND ` + dateCol + ` >= ? AND ` + dateCol + ` <= ?
              GROUP BY k ORDER BY ` + order
	rows, err := s.db.Read().QueryContext(ctx, query, append(append([]any{}, scopeArgs...), f.From, f.To)...)
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	for rows.Next() {
		var r ReportRow
		if err := rows.Scan(&r.Key, &r.Label, &r.Amount, &r.Net, &r.Count); err != nil {
			_ = rows.Close()
			return nil, err
		}
		index[r.Key] = len(rep.Rows)
		rep.Rows = append(rep.Rows, r)
		rep.Total += r.Amount
		rep.NetTotal += r.Net
		rep.Count += r.Count
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 行を足す・見つける（返品・取消は、当初売上の無い区分にも出る）
	at := func(k, lbl string) *ReportRow {
		if i, ok := index[k]; ok {
			return &rep.Rows[i]
		}
		index[k] = len(rep.Rows)
		rep.Rows = append(rep.Rows, ReportRow{Key: k, Label: lbl})
		return &rep.Rows[len(rep.Rows)-1]
	}

	// 2) 取消（元の伝票の日で数える。当初売上には入れない）
	cancelQuery := `SELECT ` + key + ` AS k, MIN(` + label + `), COALESCE(SUM(` + amount + `), 0) AS a, ` + count + `
              ` + from + ` AND ` + cancelled + ` AND ` + scope + ` AND ` + dateCol + ` >= ? AND ` + dateCol + ` <= ?
              GROUP BY k ORDER BY ` + order
	crows, err := s.db.Read().QueryContext(ctx, cancelQuery, append(append([]any{}, scopeArgs...), f.From, f.To)...)
	if err != nil {
		return nil, err
	}
	for crows.Next() {
		var k, lbl string
		var amt int64
		var n int
		if err := crows.Scan(&k, &lbl, &amt, &n); err != nil {
			_ = crows.Close()
			return nil, err
		}
		row := at(k, lbl)
		row.Cancelled += amt
		row.CancelledCount += n
		rep.Breakdown.CancelledIncluding += amt
		rep.Breakdown.CancelledCount += n
	}
	_ = crows.Close()
	if err := crows.Err(); err != nil {
		return nil, err
	}

	// 3) 返品・値引き（返還請求書）。どの基準でも「返還等を行った日」で数える（消費税法 第38条）
	credits, err := s.creditRows(ctx, f)
	if err != nil {
		return nil, err
	}
	for _, c := range credits {
		row := at(c.key, c.label)
		row.Returns += c.returns
		row.Discounts += c.discounts
	}
	for i := range rep.Rows {
		r := &rep.Rows[i]
		r.NetAmount = r.Amount - r.Returns - r.Discounts
		if f.Basis == BasisPayment {
			// 入金日ベースは「受け取ったお金」を数える。返品・値引きは売掛の残高を減らすもので、入金は減らない
			r.NetAmount = r.Amount
		}
	}
	// 返品・取消だけの区分（当初売上の無い月・お客様）を足したため、並べ直す
	// （日付の単位は古い順、それ以外は当初売上の大きい順。もとの並びと同じ）
	switch f.GroupBy {
	case "day", "month", "year":
		sort.Slice(rep.Rows, func(i, j int) bool { return rep.Rows[i].Key < rep.Rows[j].Key })
	default:
		sort.Slice(rep.Rows, func(i, j int) bool {
			if rep.Rows[i].Amount != rep.Rows[j].Amount {
				return rep.Rows[i].Amount > rep.Rows[j].Amount
			}
			return rep.Rows[i].Key < rep.Rows[j].Key
		})
	}
	if err := s.fillBreakdown(ctx, f, rep, scopeArgs); err != nil {
		return nil, err
	}
	if rep.Receivable, err = s.receivable(ctx, f); err != nil {
		return nil, err
	}
	return rep, nil
}

// creditRow は、返還請求書の集計の 1 区分。
type creditRow struct {
	key, label         string
	returns, discounts int64
}

// fillBreakdown は、当初売上・値引き・返品・純売上と、税率ごとの金額を埋める（混ぜない）。
// scopeArgs は、この基準の範囲の条件（clauses）の引数。条件の文は、同じ別名で組み立て直す。
func (s *Service) fillBreakdown(ctx context.Context, f ReportFilter, rep *Report, scopeArgs []any) error {
	b := &rep.Breakdown
	q := s.db.Read()
	args := append(append([]any{}, scopeArgs...), f.From, f.To)

	// 1) 当初売上（税抜・伝票の値引き・消費税・税込）
	switch f.Basis {
	case BasisOrder:
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(so.subtotal), 0), COALESCE(SUM(so.discount), 0),
            COALESCE(SUM(so.tax_total), 0), COALESCE(SUM(so.total), 0)
            FROM sales_order so WHERE so.deleted_at IS NULL AND so.status <> 'cancelled' AND `+
			clauseOf(f.Scope.Order, salesscope.Order, "so")+` AND so.ordered_on >= ? AND so.ordered_on <= ?`,
			args...).Scan(&b.GrossExcluding, &b.DocDiscount, &b.Tax, &b.GrossIncluding); err != nil {
			return err
		}
		b.CreditTiming = "受注日ベースの当初売上は受注日で数え、返品・値引き（返還請求書）は返還等を行った日で数えます。" +
			"過去の月の当初売上は書き換えません（締めた月の数字が動かないようにするため）。"
	case BasisDelivery:
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(d.subtotal), 0), 0,
            COALESCE(SUM(d.tax_total), 0), COALESCE(SUM(d.total), 0)
            FROM delivery d WHERE d.deleted_at IS NULL AND d.status = 'issued' AND `+
			clauseOf(f.Scope.Delivery, salesscope.Delivery, "d")+` AND d.delivered_on >= ? AND d.delivered_on <= ?`,
			args...).Scan(&b.GrossExcluding, &b.DocDiscount, &b.Tax, &b.GrossIncluding); err != nil {
			return err
		}
		b.CreditTiming = "納品日ベースの当初売上は納品日で数え、返品・値引き（返還請求書）は返還等を行った日で数えます。" +
			"返品で品物が戻っても、元の納品書は取り消しません（返還請求書で戻します）。"
	default: // 入金日ベース
		b.GrossIncluding = rep.Total
		b.CreditTiming = "入金日ベースは、受け取ったお金（請求書に充当した入金額）を入金日で数えます。" +
			"返品・値引き（返還請求書）は、入金ではなく売掛の残高を減らすため、入金額からは引きません（下の「返品・値引き」と「売掛残高」でご覧ください）。"
	}
	b.TaxableExcluding = b.GrossExcluding - b.DocDiscount

	// 2) 返品・値引き（返還請求書。どの基準でも「返還等を行った日」で数える）
	creditScope, creditArgs := clauses(f.Scope.Payment, salesscope.Invoice, "i")
	cargs := append(append([]any{}, creditArgs...), f.From, f.To)
	if err := q.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(CASE WHEN cn.kind = 'return' THEN cn.subtotal ELSE 0 END), 0),
               COALESCE(SUM(CASE WHEN cn.kind = 'return' THEN cn.tax_total ELSE 0 END), 0),
               COALESCE(SUM(CASE WHEN cn.kind = 'return' THEN cn.total ELSE 0 END), 0),
               COALESCE(SUM(CASE WHEN cn.kind <> 'return' THEN cn.subtotal ELSE 0 END), 0),
               COALESCE(SUM(CASE WHEN cn.kind <> 'return' THEN cn.tax_total ELSE 0 END), 0),
               COALESCE(SUM(CASE WHEN cn.kind <> 'return' THEN cn.total ELSE 0 END), 0),
               COUNT(*)
        FROM credit_note cn JOIN invoice i ON i.id = cn.invoice_id
        WHERE cn.status = 'issued' AND cn.deleted_at IS NULL AND `+creditScope+`
          AND cn.credited_on >= ? AND cn.credited_on <= ?`, cargs...).
		Scan(&b.ReturnExcluding, &b.ReturnTax, &b.ReturnIncluding,
			&b.CreditDiscountExcluding, &b.CreditDiscountTax, &b.CreditDiscountIncluding, &b.CreditNoteCount); err != nil {
		return err
	}

	// 3) 純売上（入金日ベースは、受け取ったお金そのもの）
	if f.Basis == BasisPayment {
		b.NetIncluding = b.GrossIncluding
	} else {
		b.NetExcluding = b.TaxableExcluding - b.ReturnExcluding - b.CreditDiscountExcluding
		b.NetTax = b.Tax - b.ReturnTax - b.CreditDiscountTax
		b.NetIncluding = b.GrossIncluding - b.ReturnIncluding - b.CreditDiscountIncluding
	}

	// 4) 税率ごとの金額（当初売上と返還等を、税率で分けて並べる）
	rates := map[int]*ReportRateRow{}
	rateOf := func(rate int) *ReportRateRow {
		if r, ok := rates[rate]; ok {
			return r
		}
		r := &ReportRateRow{TaxRate: rate}
		rates[rate] = r
		return r
	}
	if f.Basis != BasisPayment {
		docType, table, alias, dateColumn := "order", "sales_order so", "so", "so.ordered_on"
		statusClause := "so.status <> 'cancelled'"
		kind, sc := salesscope.Order, f.Scope.Order
		if f.Basis == BasisDelivery {
			docType, table, alias, dateColumn = "delivery", "delivery d", "d", "d.delivered_on"
			statusClause = "d.status = 'issued'"
			kind, sc = salesscope.Delivery, f.Scope.Delivery
		}
		rateArgs := []any{docType}
		rateArgs = append(rateArgs, scopeArgs...)
		rateArgs = append(rateArgs, f.From, f.To)
		rows, err := q.QueryContext(ctx, `SELECT ts.tax_rate, COALESCE(SUM(ts.taxable_amount), 0), COALESCE(SUM(ts.tax_amount), 0)
            FROM document_tax_summary ts JOIN `+table+` ON `+alias+`.id = ts.doc_id
            WHERE ts.doc_type = ? AND `+alias+`.deleted_at IS NULL AND `+statusClause+` AND `+
			clauseOf(sc, kind, alias)+` AND `+dateColumn+` >= ? AND `+dateColumn+` <= ?
            GROUP BY ts.tax_rate ORDER BY ts.tax_rate DESC`, rateArgs...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var rate int
			var taxable, tax int64
			if err := rows.Scan(&rate, &taxable, &tax); err != nil {
				_ = rows.Close()
				return err
			}
			r := rateOf(rate)
			r.Taxable, r.Tax = taxable, tax
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	crows, err := q.QueryContext(ctx, `SELECT ct.tax_rate, COALESCE(SUM(ct.taxable_amount), 0), COALESCE(SUM(ct.tax_amount), 0)
        FROM credit_note_tax ct JOIN credit_note cn ON cn.id = ct.credit_note_id JOIN invoice i ON i.id = cn.invoice_id
        WHERE cn.status = 'issued' AND cn.deleted_at IS NULL AND `+creditScope+`
          AND cn.credited_on >= ? AND cn.credited_on <= ?
        GROUP BY ct.tax_rate ORDER BY ct.tax_rate DESC`, cargs...)
	if err != nil {
		return err
	}
	for crows.Next() {
		var rate int
		var taxable, tax int64
		if err := crows.Scan(&rate, &taxable, &tax); err != nil {
			_ = crows.Close()
			return err
		}
		r := rateOf(rate)
		r.CreditTaxable, r.CreditTax = taxable, tax
	}
	_ = crows.Close()
	if err := crows.Err(); err != nil {
		return err
	}
	list := make([]ReportRateRow, 0, len(rates))
	for _, r := range rates {
		r.NetTaxable, r.NetTax = r.Taxable-r.CreditTaxable, r.Tax-r.CreditTax
		list = append(list, *r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].TaxRate > list[j].TaxRate })
	b.Rates = list
	return nil
}

// receivable は、期間の終わりの日の時点の売掛残高（請求済み・返還済み・入金済み・未入金）を返す。
//
// 請求書を見てよい範囲（売上の集計と同じ範囲）で数える。
func (s *Service) receivable(ctx context.Context, f ReportFilter) (Receivable, error) {
	r := Receivable{AsOf: f.To}
	scope, scopeArgs := clauses(f.Scope.Payment, salesscope.Invoice, "i")
	// ? の並びは SQL に出てくる順（外側の CASE 2 つ → 返還済み → 入金済み → 請求日 → 範囲の条件）
	args := []any{f.To, f.To, f.To, f.To, f.To}
	args = append(args, scopeArgs...)
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*), COALESCE(SUM(i.total), 0), COALESCE(SUM(i.credited), 0), COALESCE(SUM(i.paid), 0),
               COALESCE(SUM(CASE WHEN i.payment_due_on IS NOT NULL AND i.payment_due_on < ?
                    AND i.total - i.credited - i.paid > 0 THEN i.total - i.credited - i.paid ELSE 0 END), 0),
               COALESCE(SUM(CASE WHEN i.payment_due_on IS NOT NULL AND i.payment_due_on < ?
                    AND i.total - i.credited - i.paid > 0 THEN 1 ELSE 0 END), 0)
        FROM (
            SELECT iv.*,
                (SELECT COALESCE(SUM(cn.total), 0) FROM credit_note cn
                  WHERE cn.invoice_id = iv.id AND cn.status = 'issued' AND cn.deleted_at IS NULL
                    AND cn.credited_on <= ?) AS credited,
                (SELECT COALESCE(SUM(pa.amount), 0) FROM payment_allocation pa JOIN payment p ON p.id = pa.payment_id
                  WHERE pa.invoice_id = iv.id AND p.cancelled_at IS NULL AND p.deleted_at IS NULL
                    AND p.paid_on <= ?) AS paid
            FROM invoice iv WHERE iv.status = 'issued' AND iv.deleted_at IS NULL AND iv.invoiced_on <= ?
        ) i WHERE `+scope, args...).
		Scan(&r.InvoiceCount, &r.Invoiced, &r.Credited, &r.Paid, &r.Overdue, &r.OverdueCount)
	if err != nil {
		return r, err
	}
	r.Outstanding = r.Invoiced - r.Credited - r.Paid
	return r, nil
}

// clauseOf は、範囲の条件の文だけを返す（引数は呼び出し側が clauses で作ったものを使う）。
func clauseOf(list []salesscope.Access, k salesscope.Kind, alias string) string {
	c, _ := clauses(list, k, alias)
	return c
}

// creditRows は、期間の返還請求書（取り消していないもの）を、集計の単位ごとに返す。
//
// どの基準でも「返還等を行った日（credited_on）」で数える。元の売上の月をさかのぼって書き換えないため、
// 締めた月の集計は変わらない（消費税法 第38条の「返還等をした日の属する課税期間」と同じ考え方）。
// 分け方は、元の請求書の担当部署・お客様・お客様に登録した自社の担当者（入金日ベースと同じ）。
func (s *Service) creditRows(ctx context.Context, f ReportFilter) ([]creditRow, error) {
	scope, scopeArgs := clauses(f.Scope.Payment, salesscope.Invoice, "i")
	taxExcluded := f.GroupBy == "item"
	from := `FROM credit_note cn JOIN invoice i ON i.id = cn.invoice_id
             JOIN customer c ON c.id = cn.customer_id
             LEFT JOIN employee e ON e.id = c.staff_employee_id
             LEFT JOIN department dp ON dp.id = cn.department_id`
	amount := "cn.total"
	if taxExcluded {
		from += ` JOIN credit_note_line cl ON cl.credit_note_id = cn.id`
		amount = "cl.amount"
	}
	var key, label string
	switch f.GroupBy {
	case "day":
		key, label = "cn.credited_on", "cn.credited_on"
	case "month":
		key, label = "substr(cn.credited_on, 1, 7)", "substr(cn.credited_on, 1, 7)"
	case "year":
		key, label = "substr(cn.credited_on, 1, 4)", "substr(cn.credited_on, 1, 4)"
	case "customer":
		key, label = "CAST(c.id AS TEXT)", "c.name"
	case "staff":
		key, label = "COALESCE(CAST(e.id AS TEXT), '')", "COALESCE(e.last_name || ' ' || e.first_name, '（担当者なし）')"
	case "department":
		key, label = "COALESCE(CAST(dp.id AS TEXT), '')", "COALESCE(dp.name, '（全社共通）')"
	case "item":
		key, label = "cl.item_name", "cl.item_name"
	default:
		return nil, nil
	}
	query := `SELECT ` + key + ` AS k, MIN(` + label + `),
                COALESCE(SUM(CASE WHEN cn.kind = 'return' THEN ` + amount + ` ELSE 0 END), 0),
                COALESCE(SUM(CASE WHEN cn.kind <> 'return' THEN ` + amount + ` ELSE 0 END), 0)
              ` + from + `
              WHERE cn.status = 'issued' AND cn.deleted_at IS NULL AND ` + scope + `
                AND cn.credited_on >= ? AND cn.credited_on <= ?
              GROUP BY k`
	rows, err := s.db.Read().QueryContext(ctx, query, append(append([]any{}, scopeArgs...), f.From, f.To)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []creditRow
	for rows.Next() {
		var c creditRow
		if err := rows.Scan(&c.key, &c.label, &c.returns, &c.discounts); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ComparisonRow は 3 基準を横に並べた 1 行（月別）。
type ComparisonRow struct {
	Month    string `json:"month"`
	Order    int64  `json:"order"`
	Delivery int64  `json:"delivery"`
	Payment  int64  `json:"payment"`
}

// SalesComparison は 3 つの基準の月別の売上を並べて返す（scope の範囲の伝票だけ）。
func (s *Service) SalesComparison(ctx context.Context, from, to string, scope ReportScope) ([]ComparisonRow, error) {
	byMonth := map[string]*ComparisonRow{}
	for _, basis := range []string{BasisOrder, BasisDelivery, BasisPayment} {
		rep, err := s.SalesReport(ctx, ReportFilter{Basis: basis, From: from, To: to, GroupBy: "month", Scope: scope})
		if err != nil {
			return nil, err
		}
		for _, r := range rep.Rows {
			row := byMonth[r.Key]
			if row == nil {
				row = &ComparisonRow{Month: r.Key}
				byMonth[r.Key] = row
			}
			switch basis {
			case BasisOrder:
				row.Order = r.Amount
			case BasisDelivery:
				row.Delivery = r.Amount
			case BasisPayment:
				row.Payment = r.Amount
			}
		}
	}
	out := make([]ComparisonRow, 0, len(byMonth))
	for _, r := range byMonth {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Month < out[j].Month })
	return out, nil
}

// defaultPeriod は「今年度の初めから今日まで」を返す。
func (s *Service) defaultPeriod(ctx context.Context) (string, string) {
	comp := LoadCompany(ctx, s.db.Read())
	now := timeutil.Now().In(timeutil.JST)
	year := now.Year()
	if int(now.Month()) < comp.FiscalStart {
		year--
	}
	return fmt.Sprintf("%04d-%02d-01", year, comp.FiscalStart), now.Format(timeutil.DateLayout)
}
