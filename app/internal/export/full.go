package export

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// sensitiveColumns は全データエクスポートから除外する列。
//
// 利用者自身のデータであっても、パスワードのハッシュやセッションの鍵を
// 持ち出せる形にするのは危険。エクスポートしたファイルはメールで送られたり
// 共有フォルダに置かれたりするため、そこに認証情報を含めない。
var sensitiveColumns = map[string]map[string]bool{
	"app_user":     {"password_hash": true},
	"user_session": {"token_hash": true},
	// 社員の招待のリンクの合言葉のハッシュ（リンクそのものは戻せないが、認証に使う値なので持ち出させない）
	"user_invitation": {"token_hash": true},
}

// skipTables はエクスポートしないテーブル。
var skipTables = map[string]bool{
	"sqlite_sequence": true,
	"user_session":    true, // ログイン中の情報。持ち出す意味がない
	"login_attempt":   true, // 一時的な記録
	// 認証の記録（ログインの失敗・ロックの解除・接続元をまとめる塩）。持ち出す意味がなく、塩は持ち出させない
	"auth_failure":     true,
	"auth_unlock":      true,
	"auth_source_salt": true,
	// アカウントごとのロックの状態。その PC のいまの状態でしかない
	"auth_lock_state": true,
	"search_queue":    true, // 検索の索引へ反映する変更の控え（業務のデータではない）
}

// mailTables は社内メールの表。社員どうしの私信になりうるため、社内メールの監査の権限の無い人の書き出しには入れない。
var mailTables = map[string]bool{"mail_message": true, "mail_recipient": true, "mail_box": true, "mail_attachment": true,
	"mail_message_department": true}

// mailRowFilters は、社内メールを入れないときに、ほかの表から除く行（社内メールのお知らせ〈差出人の名前〉と、添付の受け取りの検査の記録〈ファイル名〉）。
var mailRowFilters = map[string]string{
	"notification":           "COALESCE(kind, '') <> 'mail'",
	"notification_recipient": "notification_id NOT IN (SELECT id FROM notification WHERE kind = 'mail')",
	"file_scan":              "COALESCE(channel, '') <> 'mail'",
}

// MailExcludedNote は、社内メールを入れなかったときの説明（書き出しの説明書きと要約に入れる）。
const MailExcludedNote = "社内メールは含めていません（監査の権限が必要）"

// Options は全データの書き出しの指定。
type Options struct {
	AttachmentDir string
	SharedDocDir  string
	// MailAttachmentDir は社内メールの添付の置き場（IncludeMail のときだけ入れる）
	MailAttachmentDir string
	AppVersion        string
	// IncludeMail は、社内メール（表・添付・お知らせ）を入れるか（社内メールの監査の権限を持つ人だけ。既定は入れない）
	IncludeMail bool
}

// FullExportSummary はエクスポート結果の要約。
type FullExportSummary struct {
	ExportedAt      string         `json:"exported_at"`
	SchemaVersion   int            `json:"schema_version"`
	AppVersion      string         `json:"app_version"`
	TableRowCounts  map[string]int `json:"table_row_counts"`
	AttachmentCount int            `json:"attachment_count"`
	AttachmentBytes int64          `json:"attachment_bytes"`
	// SharedDocumentCount・SharedDocumentBytes は、共有資料の実体（ファイル）の数と大きさ
	SharedDocumentCount int      `json:"shared_document_count"`
	SharedDocumentBytes int64    `json:"shared_document_bytes"`
	ExcludedColumns     []string `json:"excluded_columns"`
	// MailIncluded は社内メールを入れたか。入れなかったときは MailNote に説明を入れる
	MailIncluded        bool   `json:"mail_included"`
	MailNote            string `json:"mail_note,omitempty"`
	MailAttachmentCount int    `json:"mail_attachment_count"`
	MailAttachmentBytes int64  `json:"mail_attachment_bytes"`
}

// ExportAllWith は、指定に従って全データを zip で書き出す（社内メールは IncludeMail のときだけ入れる）。
// ファイルの実体は、業務データの場所のフォルダから読む。
func ExportAllWith(ctx context.Context, db *store.DB, o Options, w io.Writer) (*FullExportSummary, error) {
	addAttachments := func(zw *zip.Writer) (int, int64, error) {
		// 中に別の置き場があれば、二重に入れない。社内メールの添付は、ここには入れない
		return addFiles(zw, o.AttachmentDir, "添付ファイル/", o.SharedDocDir, o.MailAttachmentDir)
	}
	addShared := func(zw *zip.Writer) (int, int64, error) {
		return addFiles(zw, o.SharedDocDir, "共有資料/", o.MailAttachmentDir)
	}
	addMail := func(zw *zip.Writer) (int, int64, error) {
		return addFiles(zw, o.MailAttachmentDir, "社内メールの添付/")
	}
	zw := zip.NewWriter(w)

	summary := &FullExportSummary{
		ExportedAt:     timeutil.NowString(),
		AppVersion:     o.AppVersion,
		TableRowCounts: map[string]int{},
		MailIncluded:   o.IncludeMail,
	}
	if !o.IncludeMail {
		summary.MailNote = MailExcludedNote
	}
	if v, err := db.SchemaVersion(ctx); err == nil {
		summary.SchemaVersion = v
	}
	for table, cols := range sensitiveColumns {
		for col := range cols {
			summary.ExcludedColumns = append(summary.ExcludedColumns, table+"."+col)
		}
	}
	sort.Strings(summary.ExcludedColumns)

	tables, err := listTables(ctx, db)
	if err != nil {
		_ = zw.Close()
		return nil, err
	}

	// 各テーブルを CSV で書き出す（社内メールを入れないときは、社内メールの表と、ほかの表の社内メールの行を除く）
	for _, table := range tables {
		where := ""
		if !o.IncludeMail {
			if mailTables[table] {
				continue
			}
			where = mailRowFilters[table]
		}
		t, err := dumpTable(ctx, db, table, where)
		if err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("%s を書き出せません: %w", table, err)
		}
		summary.TableRowCounts[table] = len(t.Rows)

		f, err := zw.Create("データ/" + table + ".csv")
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if err := WriteCSV(f, t); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}

	// 添付ファイルの実体
	n, size, err := addAttachments(zw)
	if err != nil {
		_ = zw.Close()
		return nil, fmt.Errorf("添付ファイルを書き出せません: %w", err)
	}
	summary.AttachmentCount, summary.AttachmentBytes = n, size
	// 共有資料の実体（利用を止めているあいだも、自分のデータとして取り出せるように）
	n, size, err = addShared(zw)
	if err != nil {
		_ = zw.Close()
		return nil, fmt.Errorf("共有資料を書き出せません: %w", err)
	}
	summary.SharedDocumentCount, summary.SharedDocumentBytes = n, size
	// 社内メールの添付（社内メールの監査の権限を持つ人の書き出しだけ）
	if o.IncludeMail {
		n, size, err = addMail(zw)
		if err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("社内メールの添付を書き出せません: %w", err)
		}
		summary.MailAttachmentCount, summary.MailAttachmentBytes = n, size
	}

	// 説明書き
	readme, err := zw.Create("はじめにお読みください.txt")
	if err != nil {
		_ = zw.Close()
		return nil, err
	}
	if _, err := readme.Write([]byte(readmeText(summary))); err != nil {
		_ = zw.Close()
		return nil, err
	}

	// 機械可読の要約
	infoFile, err := zw.Create("export-info.json")
	if err != nil {
		_ = zw.Close()
		return nil, err
	}
	enc := json.NewEncoder(infoFile)
	enc.SetIndent("", "  ")
	if err := enc.Encode(summary); err != nil {
		_ = zw.Close()
		return nil, err
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return summary, nil
}

// addFiles は、root の下のファイルを zip の prefix の下へ入れ、入れた数と大きさを返す。
// 読めないものは飛ばす（書き出し全体を失敗させない）。受け取りの途中のファイルの置き場（.incoming）と、
// skipDirs（root の中に別に書き出す・入れないフォルダがあるとき。二重に入れない）は入れない。root が空・無いときは何もしない。
func addFiles(zw *zip.Writer, root, prefix string, skipDirs ...string) (int, int64, error) {
	if root == "" {
		return 0, 0, nil
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return 0, 0, nil
	}
	count, total := 0, int64(0)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // 読めないものは飛ばす
		}
		if d.IsDir() {
			if p != root && (d.Name() == ".incoming" || isSkipDir(p, skipDirs)) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		src, openErr := os.Open(p)
		if openErr != nil {
			return nil
		}
		defer func() { _ = src.Close() }()
		dst, createErr := zw.Create(prefix + filepath.ToSlash(rel))
		if createErr != nil {
			return createErr
		}
		n, copyErr := io.Copy(dst, src)
		if copyErr != nil {
			return copyErr
		}
		count++
		total += n
		return nil
	})
	return count, total, err
}

// isSkipDir は、p が skipDirs のどれかと同じ場所か。
func isSkipDir(p string, skipDirs []string) bool {
	for _, s := range skipDirs {
		if s != "" && filepath.Clean(p) == filepath.Clean(s) {
			return true
		}
	}
	return false
}

// listTables はエクスポート対象のテーブル名を返す。
func listTables(ctx context.Context, db *store.DB) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
        SELECT name FROM sqlite_master
        WHERE type = 'table' AND name NOT LIKE 'sqlite_%'
        ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("テーブル一覧を取得できません: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var list []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if skipTables[name] {
			continue
		}
		list = append(list, name)
	}
	return list, rows.Err()
}

// dumpTable は 1 テーブルの内容を Table へ読み出す。where が空でなければ、その条件の行だけ（コードの中の決まった条件だけを渡す）。
func dumpTable(ctx context.Context, db *store.DB, table, where string) (Table, error) {
	t := Table{Name: table}

	// table は sqlite_master から取った名前であり外部入力ではないが、
	// 念のため識別子として引用する。
	quoted := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
	query := `SELECT * FROM ` + quoted
	if where != "" {
		query += ` WHERE ` + where
	}

	rows, err := db.Read().QueryContext(ctx, query)
	if err != nil {
		return t, err
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return t, err
	}

	// 除外する列を落とす
	excluded := sensitiveColumns[table]
	keep := make([]int, 0, len(cols))
	for i, c := range cols {
		if excluded != nil && excluded[c] {
			continue
		}
		keep = append(keep, i)
		t.Headers = append(t.Headers, c)
	}

	t.Rows = [][]string{}
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return t, err
		}

		record := make([]string, 0, len(keep))
		for _, i := range keep {
			record = append(record, formatValue(raw[i]))
		}
		t.Rows = append(t.Rows, record)
	}
	return t, rows.Err()
}

// formatValue は DB の値を CSV 用の文字列へ変換する。
func formatValue(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case []byte:
		return string(val)
	case string:
		return val
	case int64:
		return fmt.Sprintf("%d", val)
	case float64:
		return fmt.Sprintf("%g", val)
	case bool:
		if val {
			return "1"
		}
		return "0"
	case sql.NullString:
		if val.Valid {
			return val.String
		}
		return ""
	default:
		return fmt.Sprintf("%v", val)
	}
}

func readmeText(s *FullExportSummary) string {
	var b strings.Builder

	b.WriteString("このファイルについて\r\n")
	b.WriteString("====================\r\n\r\n")
	b.WriteString("業務管理システムに登録されているデータを、すべて書き出したものです。\r\n")
	b.WriteString("ほかのソフトへ移す場合や、記録として保管する場合にご利用ください。\r\n\r\n")

	b.WriteString("■ 書き出した日時\r\n")
	b.WriteString("    " + s.ExportedAt + "（世界標準時）\r\n\r\n")

	b.WriteString("■ 中身\r\n")
	b.WriteString("    データ/            … 種類ごとの一覧（CSV形式）。Excelで開けます。\r\n")
	b.WriteString("    添付ファイル/      … 登録された添付ファイルの実体\r\n")
	b.WriteString("    共有資料/          … 登録された共有資料の実体（ファイル）\r\n")
	if s.MailIncluded {
		b.WriteString("    社内メールの添付/  … 社内メールの添付の実体（監査の権限で書き出したもの）\r\n")
	}
	b.WriteString("    export-info.json   … 内容の要約（システム用）\r\n\r\n")

	b.WriteString("■ 件数\r\n")
	names := make([]string, 0, len(s.TableRowCounts))
	for name := range s.TableRowCounts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		b.WriteString(fmt.Sprintf("    %-28s %6d 件\r\n", name, s.TableRowCounts[name]))
	}
	b.WriteString(fmt.Sprintf("    %-28s %6d 件\r\n", "添付ファイル", s.AttachmentCount))
	b.WriteString(fmt.Sprintf("    %-28s %6d 件\r\n", "共有資料", s.SharedDocumentCount))
	if s.MailIncluded {
		b.WriteString(fmt.Sprintf("    %-28s %6d 件\r\n", "社内メールの添付", s.MailAttachmentCount))
	}
	b.WriteString("\r\n")

	b.WriteString("■ 含まれていないもの\r\n")
	b.WriteString("    安全のため、次の情報は書き出していません。\r\n")
	for _, c := range s.ExcludedColumns {
		b.WriteString("    ・" + c + "（パスワードやログイン情報）\r\n")
	}
	b.WriteString("    ・ログイン中の情報、ログインの試行記録\r\n")
	if !s.MailIncluded {
		b.WriteString("    ・" + MailExcludedNote + "。社内メールの本文・宛先・添付・お知らせは入っていません\r\n")
	}
	b.WriteString("\r\n")

	b.WriteString("■ CSVファイルが文字化けする場合\r\n")
	b.WriteString("    Excelで開いて文字が崩れる場合は、Excelの「データ」タブから\r\n")
	b.WriteString("    「テキストまたはCSVから」を選び、文字コードに「UTF-8」を\r\n")
	b.WriteString("    指定して読み込んでください。\r\n\r\n")

	b.WriteString("■ 取り扱いのお願い\r\n")
	b.WriteString("    社員や取引先の個人情報が含まれます。\r\n")
	b.WriteString("    保管場所と共有範囲にご注意ください。\r\n")

	return b.String()
}
