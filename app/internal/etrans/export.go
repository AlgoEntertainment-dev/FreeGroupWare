package etrans

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// 税務調査用の一括出力（電帳規 2 条 2 項一「整然とした形式かつ明瞭な状態で速やかに出力できる」ため）。
//
//   - 索引の CSV（index.csv）: 1 件 1 行で、保存の項目をすべて書き出す（取引年月日・取引金額・取引先・書類種別・
//     受領／発行・関連する帳票・登録者・登録日時・保存期間・訂正／削除の有無・ファイル名・SHA-256）
//   - 元ファイル: files/<記録の番号>-v<版>-<ファイル名> で、いまの版を入れる（過去の版も入れるか選べる）
//   - 訂正・削除の履歴（history.csv）
//   - 読み方（README.txt）
//
// 出せるのは、その人が見られる範囲の記録だけ（範囲の外の記録は入らない）。出したことは操作履歴と、
// 記録ごとの履歴に残す。

// ExportOptions は、一括出力の指定。
type ExportOptions struct {
	Filter SearchFilter
	// AllVersions は、過去の版の元ファイルも入れるか（既定はいまの版だけ）
	AllVersions bool
	// WithFiles は、元ファイルを入れるか（false なら索引の CSV だけ）
	WithFiles bool
}

// ExportResult は、出した中身の要約。
type ExportResult struct {
	Records int   `json:"records"`
	Files   int   `json:"files"`
	Bytes   int64 `json:"bytes"`
	// Missing は、記録はあるが置き場に実体が無かったファイル（README に書き出す）
	Missing []string `json:"missing,omitempty"`
}

// 一度に出せる件数の上限（大きすぎる出力で親機を止めないため。超えるときは、期間を分けて出す）。
const maxExportRecords = 20000

// Export は、条件に当たる記録を ZIP で書き出す。
func (s *Service) Export(ctx context.Context, a Access, actor biz.Actor, o ExportOptions, w io.Writer) (ExportResult, error) {
	var res ExportResult
	if !a.Granted || !a.CanExport {
		return res, rbac.ErrForbidden
	}
	f := o.Filter
	f.Normalize()
	if err := f.Validate(); err != nil {
		return res, err
	}
	f.Page, f.PerPage = 1, maxExportRecords
	f.Sort, f.Desc = "date", false
	list, total, err := s.List(ctx, a, f)
	if err != nil {
		return res, err
	}
	if total == 0 {
		return res, biz.State("etrans_export_empty", "その条件に当たる電子取引データがありません。",
			"期間や取引先などの条件を変えて、もう一度お試しください。")
	}
	if total > maxExportRecords {
		return res, biz.State("etrans_export_too_many",
			fmt.Sprintf("その条件では %d 件あり、一度に出せる %d 件を超えます。", total, maxExportRecords),
			"取引年月日の期間を分けて、何回かに分けて出してください。")
	}

	zw := zip.NewWriter(w)
	ids := make([]int64, 0, len(list))
	for _, r := range list {
		ids = append(ids, r.ID)
	}
	links, err := s.linksFor(ctx, ids)
	if err != nil {
		return res, err
	}
	files, err := s.filesFor(ctx, ids, o.AllVersions)
	if err != nil {
		return res, err
	}

	// 索引の CSV
	if err := s.writeIndexCSV(zw, list, links, files); err != nil {
		return res, err
	}
	// 訂正・削除の履歴
	if err := s.writeHistoryCSV(ctx, zw, ids); err != nil {
		return res, err
	}
	// 元ファイル
	if o.WithFiles {
		for _, id := range ids {
			for _, v := range files[id] {
				name := exportFileName(id, v)
				n, err := s.copyInto(ctx, zw, name, v)
				if err != nil {
					res.Missing = append(res.Missing, name+"（"+err.Error()+"）")
					continue
				}
				res.Files++
				res.Bytes += n
			}
		}
	}
	res.Records = len(list)
	if err := writeReadme(zw, o, res, f); err != nil {
		return res, err
	}
	if err := zw.Close(); err != nil {
		return res, err
	}

	// 出したことを残す（記録ごとの履歴は、件数が多いと膨らむため、操作履歴に条件と件数を書く）
	if err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		return audit.Write(ctx, tx, actor.Entry(audit.ActionEtransExport, TrashKind, 0,
			fmt.Sprintf("電子取引データを税務調査用に %d 件（ファイル %d 個）出力しました", res.Records, res.Files),
			map[string]any{
				"date_from": f.DateFrom, "date_to": f.DateTo, "counterparty": f.Counterparty,
				"doc_type": string(f.DocType), "direction": string(f.Direction),
				"records": res.Records, "files": res.Files, "all_versions": o.AllVersions,
			}))
	}); err != nil {
		return res, err
	}
	return res, nil
}

// exportFileName は、ZIP の中の元ファイルの名前。
func exportFileName(id int64, v FileVersion) string {
	base := CleanFileName(v.OriginalName)
	if base == "" {
		base = "file"
	}
	return fmt.Sprintf("files/%06d-v%d-%s", id, v.VersionNo, base)
}

// copyInto は、置き場のファイルを ZIP に入れ、入れながら SHA-256 を確かめる。
func (s *Service) copyInto(ctx context.Context, zw *zip.Writer, name string, v FileVersion) (int64, error) {
	rc, err := s.files.Open(ctx, v.storedName)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rc.Close() }()
	hw, err := zw.Create(name)
	if err != nil {
		return 0, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(hw, h), rc)
	if err != nil {
		return 0, err
	}
	if got := hex.EncodeToString(h.Sum(nil)); v.SHA256 != "" && got != v.SHA256 {
		return n, fmt.Errorf("保存したときのハッシュと一致しません（記録 %s・いま %s）", v.SHA256, got)
	}
	return n, nil
}

// linksFor は、記録ごとの関連する帳票。
func (s *Service) linksFor(ctx context.Context, ids []int64) (map[int64][]Link, error) {
	out := map[int64][]Link{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT etrans_id, doc_type, doc_id, doc_no FROM electronic_transaction_link
         WHERE etrans_id IN (`+placeholders(len(ids))+`) ORDER BY etrans_id, id`, toArgs(ids)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var l Link
		if err := rows.Scan(&id, &l.DocType, &l.DocID, &l.DocNo); err != nil {
			return nil, err
		}
		l.TypeLabel = LinkLabel(l.DocType)
		out[id] = append(out[id], l)
	}
	return out, rows.Err()
}

// filesFor は、記録ごとの元ファイルの版（allVersions が false なら、いまの版だけ）。
func (s *Service) filesFor(ctx context.Context, ids []int64, allVersions bool) (map[int64][]FileVersion, error) {
	out := map[int64][]FileVersion{}
	if len(ids) == 0 {
		return out, nil
	}
	q := `SELECT f.etrans_id, f.version_no, f.stored_name, f.original_name, f.content_type, f.size_bytes, f.sha256,
                 f.reason, f.created_at, COALESCE(u.display_name, ''), e.current_version
          FROM electronic_transaction_file f
          JOIN electronic_transaction e ON e.id = f.etrans_id
          LEFT JOIN app_user u ON u.id = f.created_by
          WHERE f.etrans_id IN (` + placeholders(len(ids)) + `)`
	if !allVersions {
		q += ` AND f.version_no = e.current_version`
	}
	q += ` ORDER BY f.etrans_id, f.version_no`
	rows, err := s.db.Read().QueryContext(ctx, q, toArgs(ids)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var current int
		var v FileVersion
		if err := rows.Scan(&id, &v.VersionNo, &v.storedName, &v.OriginalName, &v.ContentType, &v.SizeBytes,
			&v.SHA256, &v.Reason, &v.CreatedAt, &v.CreatedBy, &current); err != nil {
			return nil, err
		}
		v.Current = v.VersionNo == current
		out[id] = append(out[id], v)
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func toArgs(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// indexHeader は、索引の CSV の見出し（税務調査で見る人が、そのまま読める日本語）。
var indexHeader = []string{
	"番号", "取引年月日", "取引金額", "取引先", "書類の種類", "受領・発行", "件名",
	"取引先の書類番号", "関連する帳票", "担当部署", "登録者", "登録日時", "保存期間の満了日",
	"版", "訂正・差し替えの回数", "削除", "ファイル名", "ファイルの大きさ（バイト）", "SHA-256", "備考",
}

func (s *Service) writeIndexCSV(zw *zip.Writer, list []Record, links map[int64][]Link, files map[int64][]FileVersion) error {
	f, err := zw.Create("index.csv")
	if err != nil {
		return err
	}
	// Excel でそのまま開けるよう、BOM 付きの UTF-8 にする（ほかの出力と同じ）
	if _, err := f.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}
	cw := csv.NewWriter(f)
	if err := cw.Write(indexHeader); err != nil {
		return err
	}
	for _, r := range list {
		var cur FileVersion
		versions := files[r.ID]
		for _, v := range versions {
			if v.Current {
				cur = v
			}
		}
		names := make([]string, 0, len(links[r.ID]))
		for _, l := range links[r.ID] {
			names = append(names, l.TypeLabel+" "+firstNonEmpty(l.DocNo, strconv.FormatInt(l.DocID, 10)))
		}
		sort.Strings(names)
		deleted := ""
		if r.Deleted {
			deleted = "削除済み（" + r.DeletedAt + "）"
		}
		row := []string{
			strconv.FormatInt(r.ID, 10), r.TransactedOn, strconv.FormatInt(r.Amount, 10), r.Counterparty,
			r.DocTypeLabel, r.DirLabel, r.Title, r.DocNo, strings.Join(names, " / "),
			r.DeptName, r.RegisteredBy, r.RegisteredAt, r.RetentionTill,
			strconv.Itoa(r.CurrentVer), strconv.Itoa(maxInt(r.CurrentVer-1, 0)), deleted,
			cur.OriginalName, strconv.FormatInt(cur.SizeBytes, 10), cur.SHA256, r.Note,
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (s *Service) writeHistoryCSV(ctx context.Context, zw *zip.Writer, ids []int64) error {
	f, err := zw.Create("history.csv")
	if err != nil {
		return err
	}
	if _, err := f.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}
	cw := csv.NewWriter(f)
	if err := cw.Write([]string{"番号", "日時", "操作", "理由", "変えた内容", "行った人"}); err != nil {
		return err
	}
	if len(ids) > 0 {
		rows, err := s.db.Read().QueryContext(ctx, `
            SELECT h.etrans_id, h.created_at, h.action, h.reason, h.changes,
                   COALESCE(NULLIF(u.display_name, ''), h.created_by_login)
            FROM electronic_transaction_history h
            LEFT JOIN app_user u ON u.id = h.created_by
            WHERE h.etrans_id IN (`+placeholders(len(ids))+`) ORDER BY h.etrans_id, h.id`, toArgs(ids)...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id int64
			var at, action, reason, changes, by string
			if err := rows.Scan(&id, &at, &action, &reason, &changes, &by); err != nil {
				return err
			}
			if changes == "{}" {
				changes = ""
			}
			if err := cw.Write([]string{strconv.FormatInt(id, 10), at, HistoryLabel(action), reason, changes, by}); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func writeReadme(zw *zip.Writer, o ExportOptions, res ExportResult, f SearchFilter) error {
	w, err := zw.Create("README.txt")
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("電子取引データの一括出力\n")
	b.WriteString("========================\n\n")
	b.WriteString("出力日時: " + timeutil.NowString() + "\n")
	b.WriteString(fmt.Sprintf("件数: %d 件 / 元ファイル: %d 個（%d バイト）\n\n", res.Records, res.Files, res.Bytes))
	b.WriteString("絞り込んだ条件\n")
	b.WriteString("  取引年月日: " + orDash(f.DateFrom) + " 〜 " + orDash(f.DateTo) + "\n")
	b.WriteString("  取引金額:   " + amountRange(f) + "\n")
	b.WriteString("  取引先:     " + orDash(f.Counterparty) + "\n")
	b.WriteString("  書類の種類: " + orDash(labelOrEmpty(string(f.DocType), DocTypeLabel(f.DocType))) + "\n")
	b.WriteString("  受領・発行: " + orDash(labelOrEmpty(string(f.Direction), DirectionLabel(f.Direction))) + "\n")
	b.WriteString("  関連帳票番号: " + orDash(f.DocNo) + "\n\n")
	b.WriteString("入っているもの\n")
	b.WriteString("  index.csv    保存している項目の一覧（1 件 1 行。文字コードは UTF-8・BOM 付き）\n")
	b.WriteString("  history.csv  訂正・削除の履歴\n")
	if o.WithFiles {
		if o.AllVersions {
			b.WriteString("  files/       元ファイル（すべての版。名前は 番号-v版-元のファイル名）\n")
		} else {
			b.WriteString("  files/       元ファイル（いまの版だけ。名前は 番号-v版-元のファイル名）\n")
		}
	} else {
		b.WriteString("  （元ファイルは入れていません。索引だけの出力です）\n")
	}
	b.WriteString("\nファイルが本物かの確かめ方\n")
	b.WriteString("  index.csv の「SHA-256」の欄は、保存したときのファイルのハッシュです。\n")
	b.WriteString("  取り出したファイルのハッシュと見比べると、中身が変わっていないことを確かめられます。\n")
	b.WriteString("  （Windows の PowerShell では Get-FileHash <ファイル> -Algorithm SHA256）\n")
	if len(res.Missing) > 0 {
		b.WriteString("\n取り出せなかったファイル\n")
		for _, m := range res.Missing {
			b.WriteString("  " + m + "\n")
		}
		b.WriteString("  管理者にお知らせください（バックアップから戻せる場合があります）。\n")
	}
	b.WriteString("\nこの出力の範囲について\n")
	b.WriteString("  ・出力した人が見られる範囲の記録だけが入っています（部署・役割による閲覧の制限）。\n")
	b.WriteString("  ・この機能が扱うのは「電子取引データの保存」です。紙をスキャナで読み取って保存する（スキャナ保存）、\n")
	b.WriteString("    国税関係帳簿の電子化、優良電子帳簿は、この機能では扱っていません。\n")
	b.WriteString("  ・保存の要件を満たしているかどうかの最終的な判断は、顧問税理士等にご確認ください。\n")
	_, err = io.WriteString(w, b.String())
	return err
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "（指定なし）"
	}
	return s
}

func labelOrEmpty(value, label string) string {
	if value == "" {
		return ""
	}
	return label
}

func amountRange(f SearchFilter) string {
	if f.AmountFrom == nil && f.AmountTo == nil {
		return "（指定なし）"
	}
	lo, hi := "", ""
	if f.AmountFrom != nil {
		lo = strconv.FormatInt(*f.AmountFrom, 10)
	}
	if f.AmountTo != nil {
		hi = strconv.FormatInt(*f.AmountTo, 10)
	}
	return orDash(lo) + " 〜 " + orDash(hi)
}

// ExportFileName は、出力する ZIP のファイル名。
func ExportFileName(f SearchFilter) string {
	name := "電子取引データ"
	if f.DateFrom != "" || f.DateTo != "" {
		name += "_" + strings.ReplaceAll(firstNonEmpty(f.DateFrom, "開始"), "-", "") +
			"-" + strings.ReplaceAll(firstNonEmpty(f.DateTo, "終了"), "-", "")
	}
	return path.Clean(name) + ".zip"
}
