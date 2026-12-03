package server

// 帳票の PDF のまとめての書き出し。
//
// アプリをやめるときや、記録として保管するときに、作った帳票（見積書・注文請書・納品書・請求書・
// 返品・値引の書類・領収書）を、画面の「PDF」と同じ中身の PDF にして、1 つの zip にまとめる。
//   - 発行した帳票は、発行の時点で固定した内容から作る（画面の PDF と同じ）。下書き・取消などには、画面と同じ印が付く
//   - ごみ箱に入れたもの（削除したもの）は入れない
//   - 一覧（CSV）に、種類・番号・日付・宛先・合計・印・ファイル名を書く。作れなかったものも、理由と一緒に書く
//   - 全データの書き出しと同じく、権限は「すべてのデータをまとめて取り出す」で、見える範囲が全社の人だけ

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/export"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/timeutil"
)

// docExportKind は、まとめて書き出せる帳票の種類 1 つ分。
type docExportKind struct {
	key    string // 画面から受け取る名前
	folder string // zip の中のフォルダ名
	table  string
	no     string // 番号の列
	date   string // 日付の列
	build  func(s *Server, ctx context.Context, id int64) (*printdoc.Document, error)
}

var docExportKinds = []docExportKind{
	{"quote", "見積書", "quote", "quote_no", "quoted_on",
		func(s *Server, ctx context.Context, id int64) (*printdoc.Document, error) { return s.sales.QuoteDocument(ctx, id) }},
	{"order_ack", "注文請書", "order_ack", "ack_no", "issued_on",
		func(s *Server, ctx context.Context, id int64) (*printdoc.Document, error) { return s.sales.OrderAckDocument(ctx, id) }},
	{"delivery", "納品書", "delivery", "delivery_no", "delivered_on",
		func(s *Server, ctx context.Context, id int64) (*printdoc.Document, error) { return s.sales.DeliveryDocument(ctx, id) }},
	{"invoice", "請求書", "invoice", "invoice_no", "invoiced_on",
		func(s *Server, ctx context.Context, id int64) (*printdoc.Document, error) { return s.sales.InvoiceDocument(ctx, id) }},
	{"credit_note", "返品・値引の書類", "credit_note", "credit_no", "credited_on",
		func(s *Server, ctx context.Context, id int64) (*printdoc.Document, error) {
			return s.sales.CreditNoteDocument(ctx, id)
		}},
	{"receipt", "領収書", "receipt", "receipt_no", "issued_on",
		func(s *Server, ctx context.Context, id int64) (*printdoc.Document, error) { return s.sales.ReceiptDocument(ctx, id) }},
}

// docExportItem は、書き出す帳票 1 つ分（書き出す前）。
type docExportItem struct {
	kind *docExportKind
	id   int64
	no   string
	date string
}

// handleExportDocuments は、帳票を PDF にして zip でまとめて返す。
//
// 受け取るもの: kinds（種類をカンマ区切り。無ければ全部）・from / to（帳票の日付の範囲。どちらも無くてよい）。
func (s *Server) handleExportDocuments(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()

	kinds, err := pickDocExportKinds(q.Get("kinds"))
	if err != nil {
		return err
	}
	from, to := strings.TrimSpace(q.Get("from")), strings.TrimSpace(q.Get("to"))
	for _, d := range []struct{ field, v string }{{"from", from}, {"to", to}} {
		if d.v == "" {
			continue
		}
		if _, err := time.Parse("2006-01-02", d.v); err != nil {
			return httpx.UnprocessableEntity("日付の形が正しくありません。").WithField(d.field, "日付は 2026-04-01 の形で入れてください。")
		}
	}
	if from != "" && to != "" && from > to {
		return httpx.UnprocessableEntity("期間の始まりが、終わりより後になっています。").WithField("from", "始まりは、終わりより前の日にしてください。")
	}

	items, err := s.listDocExportItems(ctx, kinds, from, to)
	if err != nil {
		return err
	}

	// 書き出したことは、送る前に残す（受け取る側が途中で切っても、書き出したことは記録に残るように）
	counts := map[string]int{}
	for _, it := range items {
		counts[it.kind.key]++
	}
	e := auditEntryBase(r)
	e.Action = audit.ActionExport
	e.TargetType = "documents_pdf"
	e.Summary = fmt.Sprintf("帳票を PDF でまとめて書き出しました（%d 件%s）", len(items), periodNote(from, to))
	e.Detail = map[string]any{"counts": counts, "from": from, "to": to}
	audit.Record(ctx, s.db.Write(), e)

	// 帳票が多くても、遅い回線（VPN など）で途中で切らない（longresponse.go）
	allowLongResponse(w, exportAllWriteLimit)
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", contentDisposition(export.FileName("帳票PDF", ".zip")))

	zw := zip.NewWriter(w)
	index := export.Table{Headers: []string{"種類", "番号", "日付", "宛先", "件名", "合計（円）", "印", "ファイル", "作れなかった理由"}}
	used := map[string]bool{}
	made, failed := 0, 0
	for _, it := range items {
		if err := ctx.Err(); err != nil {
			return err // 受け取る側が切った
		}
		row := []string{it.kind.folder, it.no, it.date, "", "", "", "", "", ""}
		doc, err := it.kind.build(s, ctx, it.id)
		if err == nil {
			doc.Creator = s.cfg.Brand.DisplayName
			var pdf []byte
			pdf, err = printdoc.RenderPDF(doc)
			if err == nil {
				name := uniqueZipName(path.Join("帳票", it.kind.folder, docExportFileName(it.date, doc)), used)
				err = writeZipFile(zw, name, pdf)
				if err != nil {
					return err // zip が書けない（受け取る側が切った）
				}
				row[3], row[4] = csvText(doc.Recipient.Name), csvText(doc.Subject)
				row[5], row[6], row[7] = fmt.Sprint(doc.Total), doc.Stamp, name
				made++
			}
		}
		if err != nil {
			row[8] = err.Error()
			failed++
		}
		index.Rows = append(index.Rows, row)
	}

	var buf bytes.Buffer
	if err := export.WriteCSV(&buf, index); err != nil {
		return err
	}
	if err := writeZipFile(zw, "帳票の一覧.csv", buf.Bytes()); err != nil {
		return err
	}
	if err := writeZipFile(zw, "はじめにお読みください.txt", []byte(docExportReadme(s.cfg.Brand.DisplayName, made, failed, from, to))); err != nil {
		return err
	}
	return zw.Close()
}

// pickDocExportKinds は、画面から受け取った種類を確かめる（空なら全部）。
func pickDocExportKinds(raw string) ([]*docExportKind, error) {
	raw = strings.TrimSpace(raw)
	var out []*docExportKind
	for i := range docExportKinds {
		k := &docExportKinds[i]
		if raw == "" {
			out = append(out, k)
			continue
		}
		for _, v := range strings.Split(raw, ",") {
			if strings.TrimSpace(v) == k.key {
				out = append(out, k)
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, httpx.UnprocessableEntity("書き出す帳票の種類を選んでください。").WithField("kinds", "1 つ以上選んでください。")
	}
	return out, nil
}

// listDocExportItems は、書き出す帳票を、種類ごとに日付・番号の順に並べて返す（ごみ箱のものは入れない）。
func (s *Server) listDocExportItems(ctx context.Context, kinds []*docExportKind, from, to string) ([]docExportItem, error) {
	var items []docExportItem
	for _, k := range kinds {
		// 表と列の名前は、上の決まった一覧からだけ入れる（利用者の入力は入れない）
		query := fmt.Sprintf(`SELECT id, %s, %s FROM %s WHERE deleted_at IS NULL`, k.no, k.date, k.table)
		var args []any
		if from != "" {
			query += fmt.Sprintf(` AND %s >= ?`, k.date)
			args = append(args, from)
		}
		if to != "" {
			query += fmt.Sprintf(` AND %s <= ?`, k.date)
			args = append(args, to)
		}
		query += fmt.Sprintf(` ORDER BY %s, %s, id`, k.date, k.no)
		rows, err := s.db.Read().QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			it := docExportItem{kind: k}
			if err := rows.Scan(&it.id, &it.no, &it.date); err != nil {
				_ = rows.Close()
				return nil, err
			}
			items = append(items, it)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return items, nil
}

// docExportFileName は、zip の中のファイル名（日付_帳票の名前_番号[_印].pdf。日付の順に並ぶように）。
func docExportFileName(date string, doc *printdoc.Document) string {
	return strings.ReplaceAll(date, "/", "-") + "_" + doc.FileName(".pdf")
}

// uniqueZipName は、同じ名前が続いたときに「_2」などを付けて分ける。
func uniqueZipName(name string, used map[string]bool) string {
	if !used[name] {
		used[name] = true
		return name
	}
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 2; ; i++ {
		n := fmt.Sprintf("%s_%d%s", base, i, ext)
		if !used[n] {
			used[n] = true
			return n
		}
	}
}

func writeZipFile(zw *zip.Writer, name string, data []byte) error {
	f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: timeutil.Now().In(timeutil.JST)})
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return err
}

// csvText は、Excel で開いたときに式として動かないよう、式に見える文字で始まる値の前に「'」を付ける。
func csvText(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

func periodNote(from, to string) string {
	if from == "" && to == "" {
		return ""
	}
	return "・期間 " + from + "〜" + to
}

func docExportReadme(app string, made, failed int, from, to string) string {
	period := "すべての期間"
	if from != "" || to != "" {
		period = from + " 〜 " + to
	}
	lines := []string{
		app + " で作った帳票の PDF です。",
		"",
		"書き出した日時: " + timeutil.Now().In(timeutil.JST).Format("2006/01/02 15:04"),
		"帳票の日付の範囲: " + period,
		fmt.Sprintf("PDF にした帳票: %d 件", made),
	}
	if failed > 0 {
		lines = append(lines, fmt.Sprintf("作れなかった帳票: %d 件（「帳票の一覧.csv」の「作れなかった理由」を見てください）", failed))
	}
	lines = append(lines,
		"",
		"■ 中身",
		"  帳票\\<種類>\\ … 帳票の PDF です。アプリの画面の「PDF」と同じ中身です。",
		"                   ファイル名は「日付_帳票の名前_番号」です。下書き・取消などは、名前の最後と PDF の中に印があります。",
		"  帳票の一覧.csv … 書き出した帳票の一覧です（Excel で開けます）。",
		"",
		"■ 注意",
		"  ・取引先の名前や住所が入っています。保管する場所と、見せる相手に気をつけてください。",
		"  ・ごみ箱に入れた帳票は入っていません。",
		"  ・この PDF は書き換えられないものではありません。保管の記録として残すときは、書き込めない場所に置いてください。",
	)
	return strings.Join(lines, "\r\n") + "\r\n"
}
