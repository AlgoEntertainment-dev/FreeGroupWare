package sales

// 返還請求書（適格返還請求書。返品・値引き・割戻し）。
//
//   - 発行済みの請求書（取り消していないもの）に対して作り、作ると同時に発行する（帳票の内容は発行の時点で固定する）
//   - 返品は請求書の明細の数量で、値引き・割戻しなどは明細ごとの金額（税抜）で指定する
//   - 返還の合計（税抜・取り消していないもの）は、請求書の明細の金額を超えない（DB の trigger でも守る）。
//     税率ごとの合計は、請求書のその税率の対価の額（値引きを割り振ったあと）を超えない
//   - 消費税は、この返還請求書の税率ごとに 1 回の端数処理（会社の設定の方法）
//   - 請求書の残高は、合計 − 入金済み − 返還済み（invoice.credited_amount）
//   - あとから変えない。間違えたときは取り消して（記録は残る）作り直す

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 返還の種類（credit_note.kind）。
const (
	CreditReturn   = "return"
	CreditDiscount = "discount"
	CreditRebate   = "rebate"
	CreditOther    = "other"
)

// 返還請求書の状態。
const (
	CreditIssued    = "issued"
	CreditCancelled = "cancelled"
)

// 返還請求書の状態の誤りの種類。
const (
	// CodeOverCredit は、請求した金額を超えて返還しようとしたこと
	CodeOverCredit = "over_credit"
	// CodeHasCreditNotes は、返還請求書のある請求書を取り消そう・訂正しようとしたこと
	CodeHasCreditNotes = "has_credit_notes"
)

// CreditExemptBelow は、適格返還請求書の交付の義務が免除される税込の金額（この額未満。消法 57 条の 4 第 3 項・
// 消令 70 条の 9 第 3 項 2 号、国税庁 Q&A 問 28・問 60）。免除される額でも、交付してよい。
const CreditExemptBelow = 10000

// CreditKindLabel は返還の種類の表示名。
func CreditKindLabel(kind string) string {
	switch kind {
	case CreditReturn:
		return "返品"
	case CreditDiscount:
		return "値引き"
	case CreditRebate:
		return "割戻し（販売奨励金など）"
	case CreditOther:
		return "その他の対価の返還"
	}
	return kind
}

// CreditStatusLabel は返還請求書の状態の表示名。
func CreditStatusLabel(status string) string {
	switch status {
	case CreditIssued:
		return "発行済み"
	case CreditCancelled:
		return "取消"
	}
	return status
}

func creditTitle(kind string) string {
	switch kind {
	case CreditReturn:
		return "返品明細書"
	case CreditDiscount:
		return "値引明細書"
	case CreditRebate:
		return "割戻し明細書"
	default:
		return "返還明細書"
	}
}

// CreditNoteLineInput は、返還請求書の 1 行の入力（請求書の明細を 1 つ選ぶ）。
type CreditNoteLineInput struct {
	InvoiceLineID int64 `json:"invoice_line_id"`
	// QuantityMilli は返品する数量 × 1000（返品のとき）
	QuantityMilli int64 `json:"quantity_milli"`
	// Amount は値引き・割戻しなどの金額（税抜。返品のとき以外）
	Amount int64  `json:"amount"`
	Note   string `json:"note"`
}

// CreditNoteInput は返還請求書の作成（発行）の入力。
type CreditNoteInput struct {
	RequestKey string
	InvoiceID  int64
	Kind       string
	CreditedOn string
	Reason     string
	Note       string
	// ClaimID は、クレームの画面から出すときの元のクレーム（連携。たどれるようにするだけ）
	ClaimID *int64
	Lines   []CreditNoteLineInput
}

// CreditNoteLine は返還請求書の明細。
type CreditNoteLine struct {
	ID            int64  `json:"id"`
	LineNo        int    `json:"line_no"`
	InvoiceLineID *int64 `json:"invoice_line_id"`
	// TransactionOn は返還等の基になった取引の日（元の納品日）
	TransactionOn string `json:"transaction_on"`
	ItemName      string `json:"item_name"`
	Spec          string `json:"spec"`
	QuantityMilli int64  `json:"quantity_milli"`
	QuantityText  string `json:"quantity_text"`
	Unit          string `json:"unit"`
	UnitPrice     int64  `json:"unit_price"`
	TaxRate       int    `json:"tax_rate"`
	Amount        int64  `json:"amount"`
	Note          string `json:"note"`
}

// CreditNote は返還請求書。
type CreditNote struct {
	ID             int64  `json:"id"`
	CreditNo       string `json:"credit_no"`
	InvoiceID      int64  `json:"invoice_id"`
	InvoiceNo      string `json:"invoice_no"`
	CustomerID     int64  `json:"customer_id"`
	CustomerName   string `json:"customer_name"`
	DepartmentID   *int64 `json:"department_id"`
	DepartmentName string `json:"department_name"`
	Kind           string `json:"kind"`
	KindLabel      string `json:"kind_label"`
	CreditedOn     string `json:"credited_on"`
	Status         string `json:"status"`
	StatusLabel    string `json:"status_label"`
	Reason         string `json:"reason"`
	Note           string `json:"note"`
	Subtotal       int64  `json:"subtotal"`
	TaxTotal       int64  `json:"tax_total"`
	Total          int64  `json:"total"`
	IssuedAt       string `json:"issued_at"`
	CancelledAt    string `json:"cancelled_at"`
	CancelReason   string `json:"cancel_reason"`
	CreatedAt      string `json:"created_at"`
	// Claim* は、クレームから出したときの元のクレーム（連携）
	ClaimID    *int64           `json:"claim_id"`
	ClaimNo    string           `json:"claim_no"`
	ClaimTitle string           `json:"claim_title"`
	Version    int              `json:"version"`
	Lines      []CreditNoteLine `json:"lines"`
	TaxRows    []TaxRow         `json:"tax_rows"`
	// ExemptBelow10000 は、税込 1 万円未満で、適格返還請求書の交付の義務が免除される額か（交付してもよい）
	ExemptBelow10000 bool            `json:"exempt_below_10000"`
	Frozen           *FrozenDocument `json:"frozen"`
	Actions          []Action        `json:"actions"`
}

// CreditNoteSummary は、請求書の画面に並べる返還請求書。
type CreditNoteSummary struct {
	ID          int64  `json:"id"`
	CreditNo    string `json:"credit_no"`
	Kind        string `json:"kind"`
	KindLabel   string `json:"kind_label"`
	CreditedOn  string `json:"credited_on"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	Total       int64  `json:"total"`
}

// CreditPreview は、返還請求書を作る前の確かめ（保存しない）。
type CreditPreview struct {
	Lines            []CreditNoteLine `json:"lines"`
	Subtotal         int64            `json:"subtotal"`
	TaxTotal         int64            `json:"tax_total"`
	Total            int64            `json:"total"`
	TaxRows          []TaxRow         `json:"tax_rows"`
	Rounding         string           `json:"rounding"`
	RoundingLabel    string           `json:"rounding_label"`
	ExemptBelow10000 bool             `json:"exempt_below_10000"`
}

// CreditableLine は、請求書の明細のうち、返品・値引きできる残り（返還請求書を作る画面の候補）。
type CreditableLine struct {
	InvoiceLineID   int64  `json:"invoice_line_id"`
	LineNo          int    `json:"line_no"`
	TransactionOn   string `json:"transaction_on"`
	ItemName        string `json:"item_name"`
	Spec            string `json:"spec"`
	QuantityMilli   int64  `json:"quantity_milli"`
	QuantityText    string `json:"quantity_text"`
	ReturnedMilli   int64  `json:"returned_milli"`
	RemainingMilli  int64  `json:"remaining_milli"`
	RemainingText   string `json:"remaining_text"`
	Unit            string `json:"unit"`
	UnitPrice       int64  `json:"unit_price"`
	TaxRate         int    `json:"tax_rate"`
	Amount          int64  `json:"amount"`
	CreditedAmount  int64  `json:"credited_amount"`
	RemainingAmount int64  `json:"remaining_amount"`
}

// CreditableInvoice は、返還請求書を作る画面に出す請求書の情報。
type CreditableInvoice struct {
	InvoiceID  int64            `json:"invoice_id"`
	InvoiceNo  string           `json:"invoice_no"`
	InvoicedOn string           `json:"invoiced_on"`
	Status     string           `json:"status"`
	Lines      []CreditableLine `json:"lines"`
	// Limits は税率ごとの、まだ返還できる対価の額（税抜。請求書の値引きを割り振ったあと − 返還済み）
	Limits        []TaxRow `json:"limits"`
	Rounding      string   `json:"rounding"`
	RoundingLabel string   `json:"rounding_label"`
	// ApprovalRequired は、発行に承認が要る設定か（要るときは、発行ではなく申請になる）
	ApprovalRequired bool `json:"approval_required"`
	// StockNotice は、返品の品物の扱いについての説明（発行だけでは在庫が動かないこと）
	StockNotice string `json:"stock_notice"`
}

// ---------------------------------------------------------------------------
// 作る前の確かめ・候補
// ---------------------------------------------------------------------------

type creditPlan struct {
	invoiceNo, invoicedOn string
	customerID            int64
	departmentID          *int64
	lines                 []CreditNoteLine
	totals                Totals
	rounding              string
}

// CreditableLines は、請求書の明細ごとの、返品・値引きできる残りを返す。
func (s *Service) CreditableLines(ctx context.Context, invoiceID int64) (*CreditableInvoice, error) {
	q := s.db.Read()
	out := &CreditableInvoice{InvoiceID: invoiceID, Lines: []CreditableLine{}, Limits: []TaxRow{}}
	err := q.QueryRowContext(ctx, `SELECT invoice_no, invoiced_on, status FROM invoice WHERE id = ? AND deleted_at IS NULL`, invoiceID).
		Scan(&out.InvoiceNo, &out.InvoicedOn, &out.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	lines, err := LoadInvoiceLines(ctx, q, invoiceID)
	if err != nil {
		return nil, err
	}
	sources := invoiceLineSources(ctx, q, invoiceID)
	for _, l := range lines {
		if l.Amount <= 0 {
			continue // 値引きの行（マイナスの明細）は返還の対象にしない
		}
		credited, returned, err := creditedOnLine(ctx, q, l.ID)
		if err != nil {
			return nil, err
		}
		c := CreditableLine{
			InvoiceLineID: l.ID, LineNo: l.LineNo, ItemName: l.ItemName, Spec: l.Spec,
			QuantityMilli: l.QuantityMilli, QuantityText: FormatQuantity(l.QuantityMilli),
			ReturnedMilli: returned, RemainingMilli: l.QuantityMilli - returned, RemainingText: FormatQuantity(l.QuantityMilli - returned),
			Unit: l.Unit, UnitPrice: l.UnitPrice, TaxRate: l.TaxRate, Amount: l.Amount,
			CreditedAmount: credited, RemainingAmount: l.Amount - credited,
		}
		if src, ok := sources[l.ID]; ok {
			c.TransactionOn = src.deliveredOn
		}
		out.Lines = append(out.Lines, c)
	}
	limits, err := creditLimits(ctx, q, invoiceID)
	if err != nil {
		return nil, err
	}
	rates := make([]int, 0, len(limits))
	for r := range limits {
		rates = append(rates, r)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(rates)))
	for _, r := range rates {
		out.Limits = append(out.Limits, TaxRow{TaxRate: r, Taxable: limits[r]})
	}
	out.Rounding = LoadCompany(ctx, q).Rounding
	out.RoundingLabel = RoundingLabel(out.Rounding)
	out.ApprovalRequired = s.approvalRequired(ctx, TargetCreditNoteIssue)
	out.StockNotice = CreditStockNotice
	return out, nil
}

// creditedOnLine は、請求書の明細に対する返還（取り消していないもの）の金額の合計と、返品した数量の合計を返す。
func creditedOnLine(ctx context.Context, q store.Queryer, invoiceLineID int64) (amount, returnedMilli int64, err error) {
	err = q.QueryRowContext(ctx, `
        SELECT COALESCE(SUM(cl.amount), 0), COALESCE(SUM(CASE WHEN cn.kind = 'return' THEN cl.quantity_milli ELSE 0 END), 0)
        FROM credit_note_line cl JOIN credit_note cn ON cn.id = cl.credit_note_id
        WHERE cl.invoice_line_id = ? AND cn.status <> 'cancelled' AND cn.deleted_at IS NULL`, invoiceLineID).Scan(&amount, &returnedMilli)
	return amount, returnedMilli, err
}

// creditLimits は、税率ごとの、まだ返還できる対価の額（請求書の対価の額〈値引きを割り振ったあと〉− 返還済み）。
func creditLimits(ctx context.Context, q store.Queryer, invoiceID int64) (map[int]int64, error) {
	rows, err := LoadTaxSummary(ctx, q, "invoice", invoiceID)
	if err != nil {
		return nil, err
	}
	out := map[int]int64{}
	for _, r := range rows {
		out[r.TaxRate] = r.Taxable
	}
	crows, err := q.QueryContext(ctx, `
        SELECT cl.tax_rate, COALESCE(SUM(cl.amount), 0)
        FROM credit_note_line cl JOIN credit_note cn ON cn.id = cl.credit_note_id
        WHERE cn.invoice_id = ? AND cn.status <> 'cancelled' AND cn.deleted_at IS NULL
        GROUP BY cl.tax_rate`, invoiceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = crows.Close() }()
	for crows.Next() {
		var rate int
		var sum int64
		if err := crows.Scan(&rate, &sum); err != nil {
			return nil, err
		}
		out[rate] -= sum
	}
	return out, crows.Err()
}

// planCreditNote は、入力を確かめて、返還請求書の明細と金額を決める（保存しない）。
func planCreditNote(ctx context.Context, q store.Queryer, in CreditNoteInput) (*creditPlan, error) {
	errs := map[string]string{}
	switch in.Kind {
	case CreditReturn, CreditDiscount, CreditRebate, CreditOther:
	default:
		errs["kind"] = "返品・値引きなどの種類を選んでください。"
	}
	if !isDate(in.CreditedOn) {
		errs["credited_on"] = "返品・値引きの日（返還等を行う日）を入力してください。"
	}
	if strings.TrimSpace(in.Reason) == "" {
		errs["reason"] = "理由を入力してください（例: 数量違いのため 1 個を返品）。"
	}
	switch {
	case len(in.Lines) == 0:
		errs["lines"] = "返品・値引きする明細を 1 行以上選んでください。"
	case len(in.Lines) > 200:
		errs["lines"] = "明細は 200 行までにしてください。"
	}
	if len(errs) > 0 {
		return nil, invalid(errs)
	}

	p := &creditPlan{}
	var status string
	var dept sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT invoice_no, invoiced_on, customer_id, department_id, status
        FROM invoice WHERE id = ? AND deleted_at IS NULL`, in.InvoiceID).
		Scan(&p.invoiceNo, &p.invoicedOn, &p.customerID, &dept, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if dept.Valid {
		v := dept.Int64
		p.departmentID = &v
	}
	if status != InvoiceIssued {
		return nil, stateError(CodeInvalidState,
			"発行済みの請求書にだけ、返品・値引きの返還請求書を作れます（現在: "+InvoiceStatusLabel(status)+"）。",
			"発行していない請求書は、内容を直すか取りやめて作り直してください。")
	}
	if in.CreditedOn < p.invoicedOn {
		return nil, invalid(map[string]string{"credited_on": "返品・値引きの日は、請求日（" + formatDateJP(p.invoicedOn) + "）より前にできません。"})
	}

	sources := invoiceLineSources(ctx, q, in.InvoiceID)
	seen := map[int64]bool{}
	for i, li := range in.Lines {
		key := fmt.Sprintf("lines[%d]", i)
		if seen[li.InvoiceLineID] {
			return nil, invalid(map[string]string{key: fmt.Sprintf("%d 行目: 同じ明細が 2 回選ばれています。", i+1)})
		}
		seen[li.InvoiceLineID] = true
		var l DocLine
		err := q.QueryRowContext(ctx, `
            SELECT id, item_name, spec, quantity_milli, unit, unit_price, tax_rate, amount
            FROM invoice_line WHERE id = ? AND invoice_id = ?`, li.InvoiceLineID, in.InvoiceID).
			Scan(&l.ID, &l.ItemName, &l.Spec, &l.QuantityMilli, &l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, invalid(map[string]string{key: fmt.Sprintf("%d 行目: 請求書の明細が見つかりません。画面を読み込み直してください。", i+1)})
		}
		if err != nil {
			return nil, err
		}
		if l.Amount <= 0 {
			return nil, invalid(map[string]string{key: fmt.Sprintf("%d 行目: 値引きの行（マイナスの明細）は、返品・値引きの対象にできません。", i+1)})
		}
		credited, returned, err := creditedOnLine(ctx, q, l.ID)
		if err != nil {
			return nil, err
		}
		remaining := l.Amount - credited
		id := l.ID
		line := CreditNoteLine{InvoiceLineID: &id, ItemName: l.ItemName, Spec: l.Spec, Unit: l.Unit, TaxRate: l.TaxRate,
			Note: strings.TrimSpace(li.Note)}
		if src, ok := sources[l.ID]; ok {
			line.TransactionOn = src.deliveredOn
		}
		if in.Kind == CreditReturn {
			if li.QuantityMilli <= 0 {
				return nil, invalid(map[string]string{key: fmt.Sprintf("%d 行目: 返品する数量を入力してください。", i+1)})
			}
			if li.QuantityMilli > l.QuantityMilli-returned {
				return nil, stateError(CodeOverCredit,
					fmt.Sprintf("「%s」の返品できる数量は %s%s までです（請求 %s・返品済み %s）。", l.ItemName,
						FormatQuantity(l.QuantityMilli-returned), l.Unit, FormatQuantity(l.QuantityMilli), FormatQuantity(returned)),
					"数量を確かめてください。")
			}
			line.QuantityMilli, line.UnitPrice = li.QuantityMilli, l.UnitPrice
			line.Amount = LineAmount(l.UnitPrice, li.QuantityMilli)
		} else {
			if li.Amount <= 0 {
				return nil, invalid(map[string]string{key: fmt.Sprintf("%d 行目: 値引き・割戻しの金額（税抜）を入力してください。", i+1)})
			}
			line.QuantityMilli, line.Unit, line.UnitPrice, line.Amount = QuantityScale, "式", li.Amount, li.Amount
		}
		if line.Amount > remaining {
			return nil, stateError(CodeOverCredit,
				fmt.Sprintf("「%s」の返還できる金額（税抜）は、残り %s です（請求 %s・返還済み %s）。", l.ItemName,
					FormatYen(remaining), FormatYen(l.Amount), FormatYen(credited)),
				"金額・数量を確かめてください。")
		}
		line.LineNo = i + 1
		line.QuantityText = FormatQuantity(line.QuantityMilli)
		p.lines = append(p.lines, line)
	}

	// 税率ごとに、請求書の対価の額（値引きを割り振ったあと）− 返還済み を超えない
	limits, err := creditLimits(ctx, q, in.InvoiceID)
	if err != nil {
		return nil, err
	}
	byRate := map[int]int64{}
	for _, l := range p.lines {
		byRate[l.TaxRate] += l.Amount
	}
	rates := make([]int, 0, len(byRate))
	for r := range byRate {
		rates = append(rates, r)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(rates)))
	for _, r := range rates {
		if byRate[r] > limits[r] {
			return nil, stateError(CodeOverCredit,
				fmt.Sprintf("%s の返還の合計（税抜 %s）が、請求書のこの税率の対価の額のうち、まだ返還していない額（%s）を超えます。",
					TaxRateLabel(r), FormatYen(byRate[r]), FormatYen(limits[r])),
				"請求書に値引きがあるときは、値引きを税率ごとに割り振ったあとの額までにしてください。")
		}
	}

	p.rounding = LoadCompany(ctx, q).Rounding
	tl := make([]Line, 0, len(p.lines))
	for _, l := range p.lines {
		tl = append(tl, Line{TaxRate: l.TaxRate, Amount: l.Amount})
	}
	p.totals = Compute(tl, 0, p.rounding)
	return p, nil
}

// PreviewCreditNote は、返還請求書の明細と金額（税率ごとの消費税）を計算して返す（保存しない）。
func (s *Service) PreviewCreditNote(ctx context.Context, in CreditNoteInput) (*CreditPreview, error) {
	p, err := planCreditNote(ctx, s.db.Read(), in)
	if err != nil {
		return nil, err
	}
	return &CreditPreview{Lines: p.lines, Subtotal: p.totals.Subtotal, TaxTotal: p.totals.TaxTotal, Total: p.totals.Total,
		TaxRows: p.totals.Rows, Rounding: p.rounding, RoundingLabel: RoundingLabel(p.rounding),
		ExemptBelow10000: p.totals.Total < CreditExemptBelow}, nil
}

// ---------------------------------------------------------------------------
// 発行・取消
// ---------------------------------------------------------------------------

// CreateCreditNote は返還請求書を作って発行する（帳票の内容は発行の時点で固定する）。
//
// 会社の設定で「返還請求書の発行に承認が要る」ときは断る（SubmitCreditNoteRequest で申請する）。
func (s *Service) CreateCreditNote(ctx context.Context, in CreditNoteInput, actor Actor) (id int64, replay bool, err error) {
	if s.approvalRequired(ctx, TargetCreditNoteIssue) {
		return 0, false, stateError(CodeApprovalRequired,
			"返還請求書（返品・値引き）の発行には、承認が必要な設定です。",
			"「承認を申請する」から申請してください。承認されるまで発行せず、売上も在庫も動きません。")
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if existing, ok, err := lookupRequestKey(ctx, tx, in.RequestKey, "credit_note", actor.UserID); err != nil {
			return err
		} else if ok {
			id, replay = existing, true
			return nil
		}
		newID, err := issueCreditNoteTx(ctx, tx, in, actor.UserID)
		if err != nil {
			return err
		}
		id = newID
		return saveRequestKey(ctx, tx, in.RequestKey, "credit_note", id, actor.UserID)
	})
	return id, replay, err
}

// issueCreditNoteTx は、返還請求書を 1 通発行する（呼び出し側のトランザクションの中で行う）。
//
// ふだんの発行（CreateCreditNote）と、承認されたときの発行（承認の操作と同じトランザクション）で、同じ道を通る。
func issueCreditNoteTx(ctx context.Context, tx *sql.Tx, in CreditNoteInput, actorID int64) (int64, error) {
	var id int64
	actor := Actor{UserID: actorID}
	err := func() error {
		p, err := planCreditNote(ctx, tx, in)
		if err != nil {
			return err
		}
		comp := LoadCompany(ctx, tx)
		on, _ := parseDocDate(in.CreditedOn)
		no, err := numbering.NextWithRetry(ctx, tx, numbering.CodeCreditNote, on, comp.FiscalStart)
		if err != nil {
			return err
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `
            INSERT INTO credit_note
                (credit_no, invoice_id, customer_id, department_id, kind, credited_on, status, reason,
                 subtotal, tax_total, total, note, claim_id, issued_at, created_at, created_by, updated_at, updated_by)
            VALUES (?, ?, ?, ?, ?, ?, 'issued', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			no, in.InvoiceID, p.customerID, nullDept(p.departmentID), in.Kind, in.CreditedOn, strings.TrimSpace(in.Reason),
			p.totals.Subtotal, p.totals.TaxTotal, p.totals.Total, strings.TrimSpace(in.Note), in.ClaimID,
			now, now, actor.UserID, now, actor.UserID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		for _, l := range p.lines {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO credit_note_line
                    (credit_note_id, line_no, invoice_line_id, transaction_on, item_name, spec, quantity_milli, unit,
                     unit_price, tax_rate, amount, note)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, l.LineNo, l.InvoiceLineID, l.TransactionOn, l.ItemName, l.Spec, l.QuantityMilli, l.Unit,
				l.UnitPrice, l.TaxRate, l.Amount, l.Note); err != nil {
				return translateDBError(err)
			}
		}
		for _, r := range p.totals.Rows {
			if _, err := tx.ExecContext(ctx, `INSERT INTO credit_note_tax (credit_note_id, tax_rate, taxable_amount, tax_amount)
                VALUES (?, ?, ?, ?)`, id, r.TaxRate, r.Taxable, r.Tax); err != nil {
				return err
			}
		}
		if err := recomputeInvoiceCredited(ctx, tx, in.InvoiceID); err != nil {
			return err
		}
		// 発行した時点の返還請求書の内容を固定する（金額が明細から税率ごとに 1 回の端数処理で再現できなければ発行しない）
		if _, err := freezeIssued(ctx, tx, DocCreditNote, id, actor.UserID, true); err != nil {
			return err
		}
		detail := map[string]any{"invoice_id": in.InvoiceID, "invoice_no": p.invoiceNo, "kind": in.Kind, "reason": strings.TrimSpace(in.Reason),
			"subtotal": p.totals.Subtotal, "tax_total": p.totals.TaxTotal, "total": p.totals.Total}
		if err := audit.Write(ctx, tx, actor.entry(audit.ActionCreate, "credit_note", id,
			fmt.Sprintf("返還請求書 %s（%s）を発行しました（請求書 %s／税込 %s）", no, CreditKindLabel(in.Kind), p.invoiceNo, FormatYen(p.totals.Total)),
			detail)); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "invoice", in.InvoiceID,
			fmt.Sprintf("請求書 %s に、返還請求書 %s（%s・税込 %s）を発行しました", p.invoiceNo, no, CreditKindLabel(in.Kind), FormatYen(p.totals.Total)),
			map[string]any{"credit_note_id": id, "credit_no": no}))
	}()
	return id, err
}

// CancelCreditNote は返還請求書を取り消す（記録と、発行した時点の内容は残る）。請求書の返還済みの額が戻る。
func (s *Service) CancelCreditNote(ctx context.Context, id int64, reason string, version int, actor Actor) error {
	if strings.TrimSpace(reason) == "" {
		return invalid(map[string]string{"reason": "取り消す理由を入力してください。"})
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var status, no, invoiceNo string
		var invoiceID int64
		var v int
		err := tx.QueryRowContext(ctx, `SELECT cn.status, cn.credit_no, cn.invoice_id, i.invoice_no, cn.version
            FROM credit_note cn JOIN invoice i ON i.id = cn.invoice_id WHERE cn.id = ? AND cn.deleted_at IS NULL`, id).
			Scan(&status, &no, &invoiceID, &invoiceNo, &v)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == CreditCancelled {
			return stateError(CodeAlreadyCancelled, "この返還請求書はすでに取り消されています。", "")
		}
		if version != 0 && version != v {
			return store.ErrConflict
		}
		now := timeutil.NowString()
		res, err := tx.ExecContext(ctx, `UPDATE credit_note SET status = 'cancelled', cancelled_at = ?, cancel_reason = ?,
            updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ? AND status = 'issued'`,
			now, strings.TrimSpace(reason), now, actor.UserID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return stateError(CodeAlreadyCancelled, "この返還請求書はすでに取り消されています。", "")
		}
		if err := recomputeInvoiceCredited(ctx, tx, invoiceID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "credit_note", id,
			"返還請求書 "+no+" を取り消しました（請求書 "+invoiceNo+" の返還済みの額が戻りました）", map[string]any{"reason": reason})); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, "invoice", invoiceID,
			"請求書 "+invoiceNo+" の返還請求書 "+no+" を取り消しました", map[string]any{"credit_note_id": id, "reason": reason}))
	})
}

// recomputeInvoiceCredited は、請求書の返還済みの額を、発行済みの返還請求書（取り消していないもの）の合計から計算し直す。
func recomputeInvoiceCredited(ctx context.Context, tx *sql.Tx, invoiceID int64) error {
	_, err := tx.ExecContext(ctx, `
        UPDATE invoice SET credited_amount = (
            SELECT COALESCE(SUM(cn.total), 0) FROM credit_note cn
            WHERE cn.invoice_id = invoice.id AND cn.status = 'issued' AND cn.deleted_at IS NULL
        ), updated_at = ?
        WHERE id = ?`, timeutil.NowString(), invoiceID)
	return err
}

// ---------------------------------------------------------------------------
// 読む
// ---------------------------------------------------------------------------

// CreditNoteInvoiceID は、返還請求書の元の請求書の ID を返す（見てよいかを元の請求書で決めるため）。
func (s *Service) CreditNoteInvoiceID(ctx context.Context, id int64) (int64, error) {
	var invoiceID int64
	err := s.db.Read().QueryRowContext(ctx, `SELECT invoice_id FROM credit_note WHERE id = ? AND deleted_at IS NULL`, id).Scan(&invoiceID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, store.ErrNotFound
	}
	return invoiceID, err
}

// GetCreditNote は返還請求書を、明細・税率ごとの内訳・発行した時点の内容つきで返す。
func (s *Service) GetCreditNote(ctx context.Context, id int64) (*CreditNote, error) {
	q := s.db.Read()
	var cn CreditNote
	err := q.QueryRowContext(ctx, `
        SELECT cn.id, cn.credit_no, cn.invoice_id, i.invoice_no, cn.customer_id, c.name, cn.department_id, COALESCE(dp.name, ''),
               cn.kind, cn.credited_on, cn.status, cn.reason, cn.note, cn.subtotal, cn.tax_total, cn.total,
               COALESCE(cn.issued_at, ''), COALESCE(cn.cancelled_at, ''), cn.cancel_reason, cn.created_at, cn.version,
               cn.claim_id, COALESCE(cl.claim_no, ''), COALESCE(cl.title, '')
        FROM credit_note cn
        JOIN invoice i ON i.id = cn.invoice_id
        JOIN customer c ON c.id = cn.customer_id
        LEFT JOIN department dp ON dp.id = cn.department_id
        LEFT JOIN claim cl ON cl.id = cn.claim_id AND cl.deleted_at IS NULL
        WHERE cn.id = ? AND cn.deleted_at IS NULL`, id).
		Scan(&cn.ID, &cn.CreditNo, &cn.InvoiceID, &cn.InvoiceNo, &cn.CustomerID, &cn.CustomerName, &cn.DepartmentID, &cn.DepartmentName,
			&cn.Kind, &cn.CreditedOn, &cn.Status, &cn.Reason, &cn.Note, &cn.Subtotal, &cn.TaxTotal, &cn.Total,
			&cn.IssuedAt, &cn.CancelledAt, &cn.CancelReason, &cn.CreatedAt, &cn.Version,
			&cn.ClaimID, &cn.ClaimNo, &cn.ClaimTitle)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	cn.KindLabel = CreditKindLabel(cn.Kind)
	cn.StatusLabel = CreditStatusLabel(cn.Status)
	cn.ExemptBelow10000 = cn.Total < CreditExemptBelow
	if cn.Lines, err = loadCreditNoteLines(ctx, q, id); err != nil {
		return nil, err
	}
	if cn.TaxRows, err = loadCreditNoteTax(ctx, q, id); err != nil {
		return nil, err
	}
	cn.Actions = creditNoteActions(cn)
	if cn.Frozen, err = frozenView(ctx, q, DocCreditNote, id, cn.IssuedAt != ""); err != nil {
		return nil, err
	}
	if cn.Frozen != nil {
		cn.Frozen.Print = newPrintView(creditNoteDocument(&cn, cn.Frozen.Snapshot, cn.Frozen))
	}
	return &cn, nil
}

// CreditNoteDocument は返還請求書の帳票（PDF・Excel の元）を返す。発行した時点で固定した内容から作る。
func (s *Service) CreditNoteDocument(ctx context.Context, id int64) (*printdoc.Document, error) {
	cn, err := s.GetCreditNote(ctx, id)
	if err != nil {
		return nil, err
	}
	if cn.Frozen != nil && cn.Frozen.Print != nil {
		return cn.Frozen.Print.Document, nil
	}
	snap, err := buildCreditNoteSnapshot(ctx, s.db.Read(), id)
	if err != nil {
		return nil, err
	}
	return creditNoteDocument(cn, snap, nil), nil
}

func creditNoteDocument(cn *CreditNote, snap *Snapshot, frozen *FrozenDocument) *printdoc.Document {
	d := snap.PrintDocument()
	if cn.Status == CreditCancelled {
		d.Stamp = "取消"
		d.StampNote = strings.TrimSpace("取消日 " + jstDate(cn.CancelledAt) + "　理由: " + cn.CancelReason)
	}
	frozenFooter(d, frozen)
	return d
}

func creditNoteActions(cn CreditNote) []Action {
	a := []Action{{Key: "pdf", Label: "PDFで見る・印刷する", Primary: cn.Status == CreditIssued}, {Key: "excel", Label: "Excelで保存する"}}
	if cn.Status == CreditIssued {
		a = append(a, Action{Key: "cancel", Label: "返還請求書を取り消す", Variant: "danger",
			Hint: "取り消すと、請求書の残高が元に戻ります。取り消した記録と、発行した時点の内容は残ります。"})
	}
	return a
}

// CreditNotesOfInvoice は、請求書に対して作った返還請求書（取り消したものを含む）を返す。
func CreditNotesOfInvoice(ctx context.Context, q store.Queryer, invoiceID int64) ([]CreditNoteSummary, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, credit_no, kind, credited_on, status, total FROM credit_note
        WHERE invoice_id = ? AND deleted_at IS NULL ORDER BY credited_on, id`, invoiceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CreditNoteSummary{}
	for rows.Next() {
		var c CreditNoteSummary
		if err := rows.Scan(&c.ID, &c.CreditNo, &c.Kind, &c.CreditedOn, &c.Status, &c.Total); err != nil {
			return nil, err
		}
		c.KindLabel = CreditKindLabel(c.Kind)
		c.StatusLabel = CreditStatusLabel(c.Status)
		out = append(out, c)
	}
	return out, rows.Err()
}

func loadCreditNoteLines(ctx context.Context, q store.Queryer, id int64) ([]CreditNoteLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, line_no, invoice_line_id, transaction_on, item_name, spec, quantity_milli, unit, unit_price, tax_rate, amount, note
        FROM credit_note_line WHERE credit_note_id = ? ORDER BY line_no`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CreditNoteLine{}
	for rows.Next() {
		var l CreditNoteLine
		if err := rows.Scan(&l.ID, &l.LineNo, &l.InvoiceLineID, &l.TransactionOn, &l.ItemName, &l.Spec, &l.QuantityMilli,
			&l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount, &l.Note); err != nil {
			return nil, err
		}
		l.QuantityText = FormatQuantity(l.QuantityMilli)
		out = append(out, l)
	}
	return out, rows.Err()
}

func loadCreditNoteTax(ctx context.Context, q store.Queryer, id int64) ([]TaxRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT tax_rate, taxable_amount, tax_amount FROM credit_note_tax
        WHERE credit_note_id = ? ORDER BY tax_rate DESC`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []TaxRow{}
	for rows.Next() {
		var r TaxRow
		if err := rows.Scan(&r.TaxRate, &r.Taxable, &r.Tax); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 帳票（適格返還請求書の記載事項。国税庁 Q&A 問 60）
//
//	① 発行者の氏名又は名称・登録番号 … Issuer
//	② 返還等を行う年月日・その基になった取引の年月日 … 「返還等の日」・明細の日付と「元の取引の日」
//	③ 取引の内容（軽減税率の対象はその旨） … 明細の品名と「8%※」・注記
//	④ 返還等の税抜価額を税率ごとに区分して合計した金額 … 合計欄の「対象額（税抜）」
//	⑤ 返還等の金額に係る消費税額等（と適用税率） … 合計欄の「消費税（税率）」
// ---------------------------------------------------------------------------

func buildCreditNoteSnapshot(ctx context.Context, q store.Queryer, id int64) (*Snapshot, error) {
	var (
		no, kind, creditedOn, reason, note, invoiceNo, invoicedOn string
		invoiceID, customerID                                     int64
		t                                                         Totals
	)
	err := q.QueryRowContext(ctx, `
        SELECT cn.credit_no, cn.kind, cn.credited_on, cn.reason, cn.note, cn.invoice_id, cn.customer_id,
               cn.subtotal, cn.tax_total, cn.total, i.invoice_no, i.invoiced_on
        FROM credit_note cn JOIN invoice i ON i.id = cn.invoice_id
        WHERE cn.id = ? AND cn.deleted_at IS NULL`, id).
		Scan(&no, &kind, &creditedOn, &reason, &note, &invoiceID, &customerID, &t.Subtotal, &t.TaxTotal, &t.Total, &invoiceNo, &invoicedOn)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	lines, err := loadCreditNoteLines(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if t.Rows, err = loadCreditNoteTax(ctx, q, id); err != nil {
		return nil, err
	}
	comp := LoadCompany(ctx, q)
	recipient, err := snapshotRecipient(ctx, q, customerID, nil)
	if err != nil {
		return nil, err
	}
	title := creditTitle(kind)
	if strings.TrimSpace(comp.RegNo) != "" {
		title += "（適格返還請求書）"
	}
	snap := &Snapshot{
		DocType: DocCreditNote, DocID: id, Title: title, Number: no, Date: creditedOn,
		Subject:    "請求書 " + invoiceNo + " の" + CreditKindLabel(kind),
		Lead:       "下記のとおり、" + CreditKindLabel(kind) + "により、ご請求の金額を減額いたします。",
		TotalLabel: "返還額（税込）", ShowDate: true,
		Recipient: recipient, Issuer: snapshotIssuer(comp, ""), Notes: note,
		Related:    []SnapshotRef{{Type: RefInvoice, ID: invoiceID, No: invoiceNo, Date: invoicedOn}},
		CreditKind: kind, Reason: reason,
	}
	docLines := make([]DocLine, 0, len(lines))
	for _, l := range lines {
		docLines = append(docLines, DocLine{ID: l.ID, LineNo: l.LineNo, ItemName: l.ItemName, Spec: l.Spec, QuantityMilli: l.QuantityMilli,
			Unit: l.Unit, UnitPrice: l.UnitPrice, TaxRate: l.TaxRate, Amount: l.Amount, Note: l.Note})
	}
	fillAmounts(snap, docLines, nil, t, comp.Rounding)
	for i := range snap.Lines {
		snap.Lines[i].Date = lines[i].TransactionOn
		if d := lines[i].TransactionOn; d != "" {
			if snap.PeriodFrom == "" || d < snap.PeriodFrom {
				snap.PeriodFrom = d
			}
			if d > snap.PeriodTo {
				snap.PeriodTo = d
			}
		}
	}
	return snap, nil
}

func creditNoteFields(s *Snapshot) []printdoc.Field {
	f := []printdoc.Field{{Label: "返還番号", Value: s.Number}, {Label: "返還等の日", Value: printdoc.JapaneseDate(s.Date)}}
	if nos := s.relatedNos(RefInvoice); len(nos) > 0 {
		f = append(f, printdoc.Field{Label: "元の請求番号", Value: strings.Join(nos, "、")})
	}
	if s.PeriodFrom != "" {
		v := printdoc.ShortDate(s.PeriodFrom)
		if s.PeriodTo != "" && s.PeriodTo != s.PeriodFrom {
			v += "〜" + printdoc.ShortDate(s.PeriodTo)
		}
		f = append(f, printdoc.Field{Label: "元の取引の日", Value: v})
	}
	return f
}

func creditNoteExtra(s *Snapshot) []printdoc.Field {
	out := []printdoc.Field{{Label: "返還の種類", Value: CreditKindLabel(s.CreditKind)}}
	if r := strings.TrimSpace(s.Reason); r != "" {
		out = append(out, printdoc.Field{Label: "理由", Value: r})
	}
	return out
}
