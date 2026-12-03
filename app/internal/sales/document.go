package sales

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/store"
)

// DocLine は伝票の明細（見積・受注・納品・請求で共通の形）。
type DocLine struct {
	ID            int64  `json:"id"`
	LineNo        int    `json:"line_no"`
	ItemName      string `json:"item_name"`
	Spec          string `json:"spec"`
	QuantityMilli int64  `json:"quantity_milli"`
	Unit          string `json:"unit"`
	UnitPrice     int64  `json:"unit_price"`
	TaxRate       int    `json:"tax_rate"`
	Amount        int64  `json:"amount"`
	Note          string `json:"note"`

	// 変換のたどり先（画面で「どこから来たか」を示す）
	SourceQuoteLineID *int64 `json:"source_quote_line_id,omitempty"`
	OrderLineID       *int64 `json:"order_line_id,omitempty"`
	DeliveryLineID    *int64 `json:"delivery_line_id,omitempty"`

	// 受注明細でのみ使う: 納品済みの数量
	DeliveredMilli int64 `json:"delivered_milli,omitempty"`
	// 納品明細でのみ使う: 請求済みかどうか
	Invoiced bool `json:"invoiced,omitempty"`

	// 表示用（サーバーで整形して返す）
	QuantityText string `json:"quantity_text"`
	RemainText   string `json:"remain_text,omitempty"`
}

// NormalizeLines は明細の行番号を振り直し、金額を計算し直す。
//
// 金額を画面から受け取らないのは、改竄と計算違いを防ぐため。
// 単価と数量から必ずサーバーで計算する。
func NormalizeLines(lines []DocLine) []DocLine {
	out := make([]DocLine, 0, len(lines))
	for i := range lines {
		l := lines[i]
		l.LineNo = i + 1
		if l.Unit == "" {
			l.Unit = "式"
		}
		if !IsValidTaxRate(l.TaxRate) {
			l.TaxRate = 10
		}
		l.Amount = LineAmount(l.UnitPrice, l.QuantityMilli)
		l.QuantityText = FormatQuantity(l.QuantityMilli)
		out = append(out, l)
	}
	return out
}

// ValidateLines は明細を検証する。
func ValidateLines(lines []DocLine) map[string]string {
	errs := map[string]string{}

	if len(lines) == 0 {
		errs["lines"] = "明細を 1 行以上入力してください。"
		return errs
	}
	if len(lines) > 200 {
		errs["lines"] = "明細は 200 行までにしてください。"
		return errs
	}

	for i, l := range lines {
		key := fmt.Sprintf("lines[%d]", i)
		if l.ItemName == "" {
			errs[key] = fmt.Sprintf("%d 行目: 品名を入力してください。", i+1)
			continue
		}
		if l.QuantityMilli <= 0 {
			errs[key] = fmt.Sprintf("%d 行目: 数量は 0 より大きい値を入力してください。", i+1)
			continue
		}
		// 単価のマイナスは「値引き」の行として認める（納品・請求へそのまま引き継げるように）
		if !IsValidTaxRate(l.TaxRate) {
			errs[key] = fmt.Sprintf("%d 行目: 税率を選んでください。", i+1)
		}
	}
	if len(errs) == 0 {
		var subtotal int64
		for _, l := range NormalizeLines(lines) {
			subtotal += l.Amount
		}
		if subtotal < 0 {
			errs["lines"] = "明細の合計がマイナスになっています。値引きの行の金額を確かめてください。"
		}
	}
	return errs
}

// DiscountLines は伝票全体の値引きを、税率ごとの「値引き」の行に置き換える。
//
// 見積の値引きは伝票全体に掛かるが、受注から先（納品・請求）は明細の単位で動く。
// 値引きを行にしておけば、分納・合算請求でも値引きが一緒に引き継がれ、
// 受注・納品・請求の金額が食い違わない。割り振りは Compute と同じ規則で行うため、
// 置き換える前と後で税額・合計は変わらない。
func DiscountLines(lines []DocLine, discount int64, rounding, label string) []DocLine {
	if discount <= 0 {
		return nil
	}
	byRate := map[int]int64{}
	for _, l := range lines {
		byRate[l.TaxRate] += l.Amount
	}
	t := Compute(ToTaxLines(lines), discount, rounding)
	out := []DocLine{}
	for _, row := range t.Rows {
		alloc := byRate[row.TaxRate] - row.Taxable
		if alloc <= 0 {
			continue
		}
		spec := label
		if len(t.Rows) > 1 {
			rate := fmt.Sprintf("%d%%", row.TaxRate)
			if row.TaxRate == 8 {
				rate = "軽減税率8%"
			}
			spec = strings.TrimSpace(label + "（" + rate + "の対象分）")
		}
		out = append(out, DocLine{
			ItemName: "値引き", Spec: spec, QuantityMilli: QuantityScale, Unit: "式",
			UnitPrice: -alloc, TaxRate: row.TaxRate,
		})
	}
	return out
}

// ToTaxLines は税計算用の形へ変換する。
func ToTaxLines(lines []DocLine) []Line {
	out := make([]Line, 0, len(lines))
	for _, l := range lines {
		out = append(out, Line{TaxRate: l.TaxRate, Amount: l.Amount})
	}
	return out
}

// SaveTaxSummary は税率ごとの内訳を保存し直す。
//
// 発行済みの伝票について「発行時点の内訳」を残すために使う。
func SaveTaxSummary(ctx context.Context, tx *sql.Tx, docType string, docID int64, rows []TaxRow) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM document_tax_summary WHERE doc_type = ? AND doc_id = ?`, docType, docID); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO document_tax_summary (doc_type, doc_id, tax_rate, taxable_amount, tax_amount)
            VALUES (?, ?, ?, ?, ?)`, docType, docID, r.TaxRate, r.Taxable, r.Tax); err != nil {
			return err
		}
	}
	return nil
}

// LoadTaxSummary は税率ごとの内訳を読み出す。
func LoadTaxSummary(ctx context.Context, q store.Queryer, docType string, docID int64) ([]TaxRow, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT tax_rate, taxable_amount, tax_amount
        FROM document_tax_summary
        WHERE doc_type = ? AND doc_id = ?
        ORDER BY tax_rate DESC`, docType, docID)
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

// CompanyTaxRounding は会社設定の端数処理を返す。
func CompanyTaxRounding(ctx context.Context, q store.Queryer) (string, error) {
	var mode string
	err := q.QueryRowContext(ctx, `SELECT tax_rounding FROM company WHERE id = 1`).Scan(&mode)
	if err != nil {
		return RoundFloor, nil // 会社情報が無ければ切り捨て
	}
	switch mode {
	case RoundFloor, RoundCeil, RoundHalf:
		return mode, nil
	default:
		return RoundFloor, nil
	}
}

// ---------------------------------------------------------------------------
// 明細の保存（伝票種別ごとに列が違うため、種別で分ける）
// ---------------------------------------------------------------------------

// ReplaceQuoteLines は見積明細を保存し直す。
func ReplaceQuoteLines(ctx context.Context, tx *sql.Tx, quoteID int64, lines []DocLine) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM quote_line WHERE quote_id = ?`, quoteID); err != nil {
		return err
	}
	for _, l := range lines {
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO quote_line
                (quote_id, line_no, item_name, spec, quantity_milli, unit, unit_price, tax_rate, amount, note)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			quoteID, l.LineNo, l.ItemName, l.Spec, l.QuantityMilli, l.Unit,
			l.UnitPrice, l.TaxRate, l.Amount, l.Note); err != nil {
			return err
		}
	}
	return nil
}

// LoadQuoteLines は見積明細を読み出す。
func LoadQuoteLines(ctx context.Context, q store.Queryer, quoteID int64) ([]DocLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, line_no, item_name, spec, quantity_milli, unit, unit_price, tax_rate, amount, note
        FROM quote_line WHERE quote_id = ? ORDER BY line_no`, quoteID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []DocLine{}
	for rows.Next() {
		var l DocLine
		if err := rows.Scan(&l.ID, &l.LineNo, &l.ItemName, &l.Spec, &l.QuantityMilli,
			&l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount, &l.Note); err != nil {
			return nil, err
		}
		l.QuantityText = FormatQuantity(l.QuantityMilli)
		out = append(out, l)
	}
	return out, rows.Err()
}

// LoadOrderLines は受注明細を読み出す。残数の表示も付ける。
func LoadOrderLines(ctx context.Context, q store.Queryer, orderID int64) ([]DocLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, line_no, source_quote_line_id, item_name, spec,
               quantity_milli, unit, unit_price, tax_rate, amount, delivered_milli, note
        FROM order_line WHERE order_id = ? ORDER BY line_no`, orderID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []DocLine{}
	for rows.Next() {
		var l DocLine
		if err := rows.Scan(&l.ID, &l.LineNo, &l.SourceQuoteLineID, &l.ItemName, &l.Spec,
			&l.QuantityMilli, &l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount,
			&l.DeliveredMilli, &l.Note); err != nil {
			return nil, err
		}
		l.QuantityText = FormatQuantity(l.QuantityMilli)
		l.RemainText = FormatQuantity(l.QuantityMilli - l.DeliveredMilli)
		out = append(out, l)
	}
	return out, rows.Err()
}

// LoadDeliveryLines は納品明細を読み出す。
func LoadDeliveryLines(ctx context.Context, q store.Queryer, deliveryID int64) ([]DocLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, line_no, order_line_id, item_name, spec,
               quantity_milli, unit, unit_price, tax_rate, amount, invoiced, note
        FROM delivery_line WHERE delivery_id = ? ORDER BY line_no`, deliveryID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []DocLine{}
	for rows.Next() {
		var l DocLine
		var invoiced int
		if err := rows.Scan(&l.ID, &l.LineNo, &l.OrderLineID, &l.ItemName, &l.Spec,
			&l.QuantityMilli, &l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount,
			&invoiced, &l.Note); err != nil {
			return nil, err
		}
		l.Invoiced = invoiced == 1
		l.QuantityText = FormatQuantity(l.QuantityMilli)
		out = append(out, l)
	}
	return out, rows.Err()
}

// LoadInvoiceLines は請求明細を読み出す。
func LoadInvoiceLines(ctx context.Context, q store.Queryer, invoiceID int64) ([]DocLine, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, line_no, delivery_line_id, item_name, spec,
               quantity_milli, unit, unit_price, tax_rate, amount, note
        FROM invoice_line WHERE invoice_id = ? ORDER BY line_no`, invoiceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []DocLine{}
	for rows.Next() {
		var l DocLine
		if err := rows.Scan(&l.ID, &l.LineNo, &l.DeliveryLineID, &l.ItemName, &l.Spec,
			&l.QuantityMilli, &l.Unit, &l.UnitPrice, &l.TaxRate, &l.Amount, &l.Note); err != nil {
			return nil, err
		}
		l.QuantityText = FormatQuantity(l.QuantityMilli)
		out = append(out, l)
	}
	return out, rows.Err()
}
