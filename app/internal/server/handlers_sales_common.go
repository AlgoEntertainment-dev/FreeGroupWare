package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/export"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 販売の画面で共通に使う処理
// ---------------------------------------------------------------------------

// salesActor は操作した人の情報（作成者・監査ログ用）を組み立てる。
func salesActor(r *http.Request) sales.Actor {
	a := sales.Actor{
		IP:        netguard.RemoteIP(r),
		UserAgent: r.UserAgent(),
		RequestID: httpx.RequestIDFrom(r.Context()),
	}
	if p := principalFrom(r.Context()); p != nil {
		a.UserID, a.LoginID = p.UserID, p.LoginID
	}
	return a
}

type pageQuery struct{ page, perPage int }

func readPage(r *http.Request) pageQuery {
	page := queryInt(r, "page", 1)
	if page < 1 {
		page = 1
	}
	per := queryInt(r, "per_page", 50)
	if per < 1 || per > 500 {
		per = 50
	}
	return pageQuery{page: page, perPage: per}
}

func (p pageQuery) limit() int  { return p.perPage }
func (p pageQuery) offset() int { return (p.page - 1) * p.perPage }

func writePage(w http.ResponseWriter, items any, total int, p pageQuery) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": total, "page": p.page, "per_page": p.perPage,
	})
}

// queryID はクエリ文字列の数値 ID を返す（無い・不正なら 0）。
func queryID(r *http.Request, name string) int64 {
	v, err := strconv.ParseInt(r.URL.Query().Get(name), 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// dateParam は YYYY-MM-DD のときだけ値を返す。
func dateParam(r *http.Request, name string) string {
	v := strings.TrimSpace(r.URL.Query().Get(name))
	if len(v) == 10 && timeutil.IsValidDate(v) {
		return v
	}
	return ""
}

func requirePerm(r *http.Request, perms ...string) error {
	p := principalFrom(r.Context())
	if p == nil {
		return httpx.Unauthorized()
	}
	for _, perm := range perms {
		if !p.Has(perm) {
			return httpx.Forbidden("")
		}
	}
	return nil
}

func (s *Server) requireModule(ctx context.Context, id string) error {
	ok, err := modules.IsEnabled(ctx, s.db.Read(), id)
	if err != nil {
		return err
	}
	if !ok {
		return &httpx.APIError{
			Status: http.StatusNotFound, Code: "module_disabled",
			Message: fmt.Sprintf("「%s」は現在使用できません。", modules.Name(id)),
			Remedy:  "管理者に「使う機能の選択」から有効にしてもらってください。",
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 次にできる操作の絞り込み
// ---------------------------------------------------------------------------

// actionRule は「次にできる操作」を画面に出す条件。
type actionRule struct {
	perms  []string
	module string
}

func rule(module string, perms ...string) actionRule {
	return actionRule{perms: perms, module: module}
}

// filterActions は利用者の権限と有効なモジュールに合わせて操作を絞り込む。
//
//   - 権限の無い操作は出さない
//   - 規則に無い操作も出さない（出してはいけない操作を出すより、出し忘れのほうが安全）
//   - モジュールが無効な操作は、押せない状態で理由を添えて出す（「なぜできないか」が分かるように）
//
// 画面の出し分けは補助で、実際の拒否は各 API が行う。
func (s *Server) filterActions(ctx context.Context, actions []sales.Action, rules map[string]actionRule) []sales.Action {
	p := principalFrom(ctx)
	out := []sales.Action{}
	if p == nil {
		return out
	}
	enabled, _ := modules.EnabledSet(ctx, s.db.Read())
	for _, a := range actions {
		rl, ok := rules[a.Key]
		if !ok {
			continue
		}
		allowed := true
		for _, perm := range rl.perms {
			if !p.Has(perm) {
				allowed = false
				break
			}
		}
		if !allowed {
			continue
		}
		if rl.module != "" && enabled != nil && !enabled[rl.module] {
			a.Disabled = true
			a.Link = ""
			a.Hint = fmt.Sprintf("「%s」を使う設定になっていないため、この操作はできません。管理者に「使う機能の選択」から有効にしてもらってください。",
				modules.Name(rl.module))
		}
		out = append(out, a)
	}
	return out
}

// ---------------------------------------------------------------------------
// 明細の入力
// ---------------------------------------------------------------------------

// docLineReq は画面から届く明細。数量と単価は文字列で受け取り、サーバーで解釈する
// （「1,000」「１．５」などの入力に日本語で誤りを返すため）。金額は受け取らない。
type docLineReq struct {
	ID        int64  `json:"id"`
	ItemName  string `json:"item_name"`
	Spec      string `json:"spec"`
	Quantity  string `json:"quantity"`
	Unit      string `json:"unit"`
	UnitPrice string `json:"unit_price"`
	TaxRate   int    `json:"tax_rate"`
	Note      string `json:"note"`
	// PriceBasis は単価の税抜・税込の区分。このアプリの単価はすべて税抜で、税込の単価は受け付けない
	// （1 つの帳票に税込と税抜が混ざると、税率ごとの対価の額と消費税額が出せなくなるため。国税庁 Q&A 問 59）
	PriceBasis string `json:"price_basis"`
}

func parseDocLines(in []docLineReq) ([]sales.DocLine, map[string]string) {
	errs := map[string]string{}
	out := make([]sales.DocLine, 0, len(in))
	for i, l := range in {
		key := fmt.Sprintf("lines[%d]", i)
		if msg := checkPriceBasis(l.PriceBasis, i); msg != "" {
			errs[key] = msg
		}
		qty, err := sales.ParseQuantity(l.Quantity)
		if err != nil {
			errs[key] = fmt.Sprintf("%d 行目: 数量を数字で入力してください（例: 1、2.5）。", i+1)
		}
		price, perr := sales.ParseMoney(l.UnitPrice)
		if perr != nil {
			errs[key] = fmt.Sprintf("%d 行目: 単価を数字で入力してください（例: 12000）。", i+1)
		}
		out = append(out, sales.DocLine{
			ID: l.ID, ItemName: strings.TrimSpace(l.ItemName), Spec: strings.TrimSpace(l.Spec),
			QuantityMilli: qty, Unit: strings.TrimSpace(l.Unit), UnitPrice: price,
			TaxRate: l.TaxRate, Note: strings.TrimSpace(l.Note),
		})
	}
	return out, errs
}

// checkPriceBasis は、単価の税抜・税込の区分を確かめる（税込の単価と、税抜との混在は受け付けない）。
//
// 適格請求書は「税抜価額又は税込価額を税率ごとに区分して合計した金額」を出す必要があり、1 つの帳票の中で
// 税抜と税込が混ざっていると、どちらかにそろえないと税率ごとの消費税額を出せない（国税庁 Q&A 問 59）。
// このアプリは単価をすべて税抜で持つため、税込の単価は入り口で断る。
func checkPriceBasis(basis string, i int) string {
	switch strings.TrimSpace(basis) {
	case "", "tax_excluded", "税抜":
		return ""
	case "tax_included", "税込":
		return fmt.Sprintf("%d 行目: 単価は税抜で入力してください（税込の単価には対応していません。1 つの帳票に税込と税抜を混ぜられないため）。", i+1)
	default:
		return fmt.Sprintf("%d 行目: 単価の税抜・税込の区分が正しくありません（税抜だけに対応しています）。", i+1)
	}
}

func parseMoneyField(v, field, label string, errs map[string]string) int64 {
	n, err := sales.ParseMoney(v)
	if err != nil {
		errs[field] = label + "を数字で入力してください。"
		return 0
	}
	return n
}

func validation(errs map[string]string) error {
	if len(errs) == 0 {
		return nil
	}
	return &sales.ValidationError{Message: "入力内容を確認してください。", Fields: errs}
}

type calcReq struct {
	Lines    []docLineReq `json:"lines"`
	Discount string       `json:"discount"`
}

type calcLine struct {
	Amount       int64  `json:"amount"`
	QuantityText string `json:"quantity_text"`
	Valid        bool   `json:"valid"`
}

// handleSalesCalc は入力途中の明細の金額・消費税を計算して返す（保存はしない）。
//
// 画面で同じ計算を別に実装すると端数の扱いがずれるため、計算はサーバーだけで行う。
func (s *Server) handleSalesCalc(w http.ResponseWriter, r *http.Request) error {
	var req calcReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if len(req.Lines) > 200 {
		return httpx.UnprocessableEntity("明細は 200 行までにしてください。")
	}
	outs := make([]calcLine, len(req.Lines))
	var taxLines []sales.Line
	for i, l := range req.Lines {
		qty, err1 := sales.ParseQuantity(l.Quantity)
		price, err2 := sales.ParseMoney(l.UnitPrice)
		if err1 != nil || err2 != nil || !sales.IsValidTaxRate(l.TaxRate) {
			continue
		}
		amount := sales.LineAmount(price, qty)
		outs[i] = calcLine{Amount: amount, QuantityText: sales.FormatQuantity(qty), Valid: true}
		taxLines = append(taxLines, sales.Line{TaxRate: l.TaxRate, Amount: amount})
	}
	discount, err := sales.ParseMoney(req.Discount)
	if err != nil || discount < 0 {
		discount = 0
	}
	rounding, _ := sales.CompanyTaxRounding(r.Context(), s.db.Read())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"lines":  outs,
		"totals": sales.Compute(taxLines, discount, rounding),
	})
	return nil
}

// ---------------------------------------------------------------------------
// 帳票（PDF / Excel）
// ---------------------------------------------------------------------------

// writeDocument は帳票を PDF または Excel で返し、出力したことを記録する。
//
// 先にメモリ上で作ってから送る。作成に失敗したときに、壊れたファイルではなく
// 原因の説明を返せるようにするため。
func (s *Server) writeDocument(w http.ResponseWriter, r *http.Request, doc *printdoc.Document, format, targetType string, targetID int64) error {
	doc.Creator = s.cfg.Brand.DisplayName

	var (
		data  []byte
		ctype string
		ext   string
		label string
	)
	if format == "xlsx" {
		var buf bytes.Buffer
		if err := printdoc.WriteExcel(&buf, doc); err != nil {
			return err
		}
		data, ctype, ext, label = buf.Bytes(), export.ContentType("xlsx"), ".xlsx", "Excel"
	} else {
		pdf, err := printdoc.RenderPDF(doc)
		if err != nil {
			return err
		}
		data, ctype, ext, label = pdf, "application/pdf", ".pdf", "PDF"
	}

	// 出力の記録は送信の前に残す（受け取った側が途中で切断しても、出力したことは記録に残るように）
	e := auditEntryBase(r)
	e.Action = audit.ActionExport
	e.TargetType = targetType
	e.TargetID = &targetID
	e.Summary = fmt.Sprintf("%s %s を%sで出力しました", doc.Title, doc.Number, label)
	if doc.Stamp != "" {
		e.Summary += "（" + doc.Stamp + "）"
	}
	audit.Record(r.Context(), s.db.Write(), e)

	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	disposition := contentDisposition(doc.FileName(ext))
	if format != "xlsx" && r.URL.Query().Get("download") != "1" {
		// ブラウザの PDF 表示で開く（印刷はそこから行える）
		disposition = "inline" + strings.TrimPrefix(disposition, "attachment")
		// 共通の CSP（object-src 'none'）のままだとブラウザの PDF 表示が止まるため、この応答だけ差し替える
		h.Set("Content-Security-Policy", "default-src 'none'; object-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	}
	h.Set("Content-Disposition", disposition)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return nil
}

// ---------------------------------------------------------------------------
// 選択肢
// ---------------------------------------------------------------------------

type staffOption struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Department string `json:"department"`
}

// handleSalesStaffOptions は「自社の担当者」に選べる社員を返す（氏名と部署だけ）。
func (s *Server) handleSalesStaffOptions(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.db.Read().QueryContext(r.Context(), `
        SELECT e.id, e.last_name || ' ' || e.first_name, COALESCE(d.name, '')
        FROM employee e LEFT JOIN department d ON d.id = e.department_id
        WHERE e.deleted_at IS NULL AND e.status <> 'retired'
        ORDER BY e.last_name_kana, e.first_name_kana, e.id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	out := []staffOption{}
	for rows.Next() {
		var o staffOption
		if err := rows.Scan(&o.ID, &o.Name, &o.Department); err != nil {
			return err
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// ---------------------------------------------------------------------------
// 一覧の出力
// ---------------------------------------------------------------------------

// maxExportRows は一覧の出力の上限。これを超える場合は条件で絞ってもらう。
const maxExportRows = 20000

func yenCell(v int64) string { return strconv.FormatInt(v, 10) }
