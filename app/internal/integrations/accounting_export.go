package integrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 会計 CSV のひな型と書き出し（利用者の依頼 §14）
// ---------------------------------------------------------------------------
//
// 流れ: 候補を作る → 中身を確かめる（Preview）→ 承認 → 書き出し（または API で送る）。
// 承認していない候補・対応表に無い区分のある候補は、書き出しに入れない。

// AccountingColumn は会計 CSV のひな型の列。
type AccountingColumn struct {
	ID         int64  `json:"id"`
	Position   int    `json:"position"`
	Header     string `json:"header"`
	Item       string `json:"item"`
	ItemLabel  string `json:"item_label"`
	FixedValue string `json:"fixed_value"`
	Required   bool   `json:"required"`
	Note       string `json:"note"`
}

// AccountingTemplate は会計 CSV のひな型。
type AccountingTemplate struct {
	ID            int64              `json:"id"`
	Name          string             `json:"name"`
	Preset        string             `json:"preset"`
	PresetName    string             `json:"preset_name"`
	Official      bool               `json:"official"`
	Source        *PresetSource      `json:"source,omitempty"`
	Origin        string             `json:"origin"`
	Encoding      string             `json:"encoding"`
	Delimiter     string             `json:"delimiter"`
	Newline       string             `json:"newline"`
	HeaderRow     bool               `json:"header_row"`
	DateFormat    string             `json:"date_format"`
	Layout        string             `json:"layout"`
	HeaderMarker  string             `json:"header_marker"`
	RowMarker     string             `json:"row_marker"`
	NegativeStyle string             `json:"negative_style"`
	Note          string             `json:"note"`
	IsDefault     bool               `json:"is_default"`
	Version       int                `json:"version"`
	UpdatedAt     string             `json:"updated_at"`
	Columns       []AccountingColumn `json:"columns"`
}

// AccountingTemplateInput はひな型の登録・変更。
type AccountingTemplateInput struct {
	ID            int64                   `json:"id"`
	Name          string                  `json:"name"`
	Preset        string                  `json:"preset"`
	Origin        string                  `json:"origin"`
	Encoding      string                  `json:"encoding"`
	Delimiter     string                  `json:"delimiter"`
	Newline       string                  `json:"newline"`
	HeaderRow     bool                    `json:"header_row"`
	DateFormat    string                  `json:"date_format"`
	Layout        string                  `json:"layout"`
	HeaderMarker  string                  `json:"header_marker"`
	RowMarker     string                  `json:"row_marker"`
	NegativeStyle string                  `json:"negative_style"`
	Note          string                  `json:"note"`
	IsDefault     bool                    `json:"is_default"`
	Version       int                     `json:"version"`
	Columns       []AccountingColumnInput `json:"columns"`
}

// AccountingColumnInput は列の指定。
type AccountingColumnInput struct {
	Header     string `json:"header"`
	Item       string `json:"item"`
	FixedValue string `json:"fixed_value"`
	Required   bool   `json:"required"`
	Note       string `json:"note"`
}

// AccountingFromPreset は、ひな型の定義から登録の指定を作る。
func AccountingFromPreset(p PresetDef, name string) AccountingTemplateInput {
	if name == "" {
		name = p.Name
	}
	origin := "manual"
	if p.Code != "" {
		origin = "preset"
	}
	in := AccountingTemplateInput{
		Name: name, Preset: p.Code, Origin: origin,
		Encoding: p.Format.Encoding, Delimiter: p.Format.Delimiter, Newline: p.Format.Newline,
		HeaderRow: p.Format.HeaderRow, DateFormat: p.Format.DateFormat, Layout: p.Format.Layout,
		HeaderMarker: p.Format.HeaderMarker, RowMarker: p.Format.RowMarker,
		NegativeStyle: p.Format.NegativeStyle,
	}
	for _, c := range p.Columns {
		in.Columns = append(in.Columns, AccountingColumnInput{
			Header: c.Header, Item: c.Item, FixedValue: c.FixedValue, Required: c.Required, Note: c.Note})
	}
	return in
}

// AccountingFromHeaders は、読み込んだサンプル CSV の見出しから登録の指定を作る。
func AccountingFromHeaders(d *DetectedHeader, name string) AccountingTemplateInput {
	in := AccountingTemplateInput{
		Name: name, Origin: "header_import", Encoding: d.Encoding, Delimiter: d.Delimiter,
		Newline: NewlineCRLF, HeaderRow: true, DateFormat: DateSlash, Layout: "pair", NegativeStyle: "minus",
	}
	for _, h := range d.Headers {
		in.Columns = append(in.Columns, AccountingColumnInput{Header: h, Item: guessAccountingItem(h)})
	}
	return in
}

func guessAccountingItem(header string) string {
	h := strings.NewReplacer("（", "(", "）", ")", " ", "", "　", "").Replace(header)
	for _, c := range []struct{ key, item string }{
		{"借方勘定科目", AccDebitAccount}, {"借方補助科目", AccDebitSub}, {"借方税区分", AccDebitTax},
		{"借方税額", AccDebitTaxAmount}, {"借方金額", AccDebitAmount}, {"借方部門", AccDebitDepartment},
		{"借方取引先コード", AccDebitPartnerNo}, {"借方取引先", AccDebitPartner},
		{"貸方勘定科目", AccCreditAccount}, {"貸方補助科目", AccCreditSub}, {"貸方税区分", AccCreditTax},
		{"貸方税額", AccCreditTaxAmount}, {"貸方金額", AccCreditAmount}, {"貸方部門", AccCreditDepartment},
		{"貸方取引先コード", AccCreditPartnerNo}, {"貸方取引先", AccCreditPartner},
		{"伝票番号", AccVoucherNo}, {"取引No", AccVoucherNo}, {"決算整理", AccAdjustment},
		{"取引日", AccEntryDate}, {"日付", AccEntryDate}, {"摘要", AccMemo},
		{"税区分", AccTax}, {"勘定科目", AccAccount}, {"補助科目", AccSub}, {"部門", AccDept},
		{"取引先", AccPartner}, {"金額", AccAmount},
	} {
		if strings.Contains(h, c.key) {
			return c.item
		}
	}
	return ItemBlank
}

func (in *AccountingTemplateInput) normalize() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return biz.InvalidField("name", "ひな型の名前を入れてください。")
	}
	if in.Preset != "" {
		if _, ok := AccountingPreset(in.Preset); !ok {
			return biz.InvalidField("preset", "このひな型は使えません。")
		}
	}
	switch in.Origin {
	case "manual", "header_import", "preset":
	default:
		in.Origin = "manual"
	}
	if !ValidEncoding(in.Encoding) {
		return biz.InvalidField("encoding", "文字コードは UTF-8・UTF-8（BOM つき）・Shift_JIS から選んでください。")
	}
	if !ValidDelimiter(in.Delimiter) {
		return biz.InvalidField("delimiter", "区切り文字はカンマ・タブ・セミコロンから選んでください。")
	}
	if in.Newline != NewlineLF {
		in.Newline = NewlineCRLF
	}
	switch in.DateFormat {
	case DateISO, DateSlash, DateCompact:
	default:
		return biz.InvalidField("date_format", "日付の書き方が正しくありません。")
	}
	switch in.Layout {
	case "pair", "side":
	default:
		return biz.InvalidField("layout", "仕訳の書き方は「借方と貸方を 1 行に並べる」か「別の行に書く」から選んでください。")
	}
	if in.NegativeStyle != "paren" {
		in.NegativeStyle = "minus"
	}
	if len(in.Columns) == 0 {
		return biz.InvalidField("columns", "列を 1 つ以上入れてください。")
	}
	if len(in.Columns) > 300 {
		return biz.InvalidField("columns", "列は 300 までにしてください。")
	}
	seen := map[string]bool{}
	for i := range in.Columns {
		c := &in.Columns[i]
		c.Header = strings.TrimSpace(c.Header)
		if c.Header == "" {
			return biz.InvalidField(fmt.Sprintf("columns.%d.header", i), "見出しを入れてください。")
		}
		if seen[c.Header] {
			return biz.InvalidField(fmt.Sprintf("columns.%d.header", i),
				fmt.Sprintf("見出し「%s」が重なっています。", c.Header))
		}
		seen[c.Header] = true
		if !KnownAccountingItem(c.Item) {
			return biz.InvalidField(fmt.Sprintf("columns.%d.item", i), "この項目は選べません。")
		}
		if it, ok := accountingItemByCode[c.Item]; ok && it.Layout != "both" && it.Layout != in.Layout {
			return biz.InvalidField(fmt.Sprintf("columns.%d.item", i),
				fmt.Sprintf("「%s」は、いまの仕訳の書き方では使えません。", it.Label))
		}
		if c.Item == ItemFixed && strings.TrimSpace(c.FixedValue) == "" {
			return biz.InvalidField(fmt.Sprintf("columns.%d.fixed_value", i), "決まった値を入れてください。")
		}
	}
	return nil
}

// SaveAccountingTemplate は会計 CSV のひな型を保存する。
func (s *Service) SaveAccountingTemplate(ctx context.Context, in AccountingTemplateInput, actor biz.Actor) (int64, error) {
	if err := in.normalize(); err != nil {
		return 0, err
	}
	now := s.now()
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO accounting_csv_template
                    (name, preset, origin, encoding, delimiter, newline, header_row, date_format, layout,
                     header_marker, row_marker, negative_style, note, is_default,
                     created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				in.Name, in.Preset, in.Origin, in.Encoding, in.Delimiter, in.Newline, boolInt(in.HeaderRow),
				in.DateFormat, in.Layout, in.HeaderMarker, in.RowMarker, in.NegativeStyle, in.Note,
				boolInt(in.IsDefault), now, actor.UserID, now, actor.UserID)
			if err != nil {
				return templateNameError(err)
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		} else {
			res, err := tx.ExecContext(ctx, `
                UPDATE accounting_csv_template SET name = ?, preset = ?, origin = ?, encoding = ?, delimiter = ?,
                    newline = ?, header_row = ?, date_format = ?, layout = ?, header_marker = ?, row_marker = ?,
                    negative_style = ?, note = ?, is_default = ?, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND deleted_at IS NULL AND version = ?`,
				in.Name, in.Preset, in.Origin, in.Encoding, in.Delimiter, in.Newline, boolInt(in.HeaderRow),
				in.DateFormat, in.Layout, in.HeaderMarker, in.RowMarker, in.NegativeStyle, in.Note,
				boolInt(in.IsDefault), now, actor.UserID, id, in.Version)
			if err != nil {
				return templateNameError(err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return store.ErrConflict
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM accounting_csv_column WHERE template_id = ?`, id); err != nil {
				return err
			}
		}
		for i, c := range in.Columns {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO accounting_csv_column (template_id, position, header, item, fixed_value, required, note)
                VALUES (?,?,?,?,?,?,?)`, id, i+1, c.Header, c.Item, c.FixedValue, boolInt(c.Required), c.Note); err != nil {
				return err
			}
		}
		if in.IsDefault {
			if _, err := tx.ExecContext(ctx,
				`UPDATE accounting_csv_template SET is_default = 0 WHERE id <> ? AND deleted_at IS NULL`, id); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "accounting_csv_template", id,
			fmt.Sprintf("会計ソフト向け CSV のひな型「%s」を保存しました（%d 列）", in.Name, len(in.Columns)),
			map[string]any{"preset": in.Preset, "encoding": in.Encoding, "layout": in.Layout}))
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// DeleteAccountingTemplate はひな型を使わなくする。
func (s *Service) DeleteAccountingTemplate(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		err := tx.QueryRowContext(ctx,
			`SELECT name FROM accounting_csv_template WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE accounting_csv_template SET deleted_at = ?, is_default = 0, updated_at = ?, updated_by = ?,
             version = version + 1 WHERE id = ?`, s.now(), s.now(), actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "accounting_csv_template", id,
			fmt.Sprintf("会計ソフト向け CSV のひな型「%s」を削除しました", name), nil))
	})
}

const accountingTemplateSelect = `
    SELECT id, name, preset, origin, encoding, delimiter, newline, header_row, date_format, layout,
           header_marker, row_marker, negative_style, note, is_default, version, updated_at
    FROM accounting_csv_template`

// AccountingTemplates はひな型の一覧。
func (s *Service) AccountingTemplates(ctx context.Context) ([]AccountingTemplate, error) {
	rows, err := s.db.Read().QueryContext(ctx, accountingTemplateSelect+
		` WHERE deleted_at IS NULL ORDER BY is_default DESC, name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []AccountingTemplate{}
	for rows.Next() {
		t, err := scanAccountingTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Columns, err = loadAccountingColumns(ctx, s.db.Read(), out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// AccountingTemplateByID はひな型 1 つ。
func (s *Service) AccountingTemplateByID(ctx context.Context, id int64) (*AccountingTemplate, error) {
	row := s.db.Read().QueryRowContext(ctx, accountingTemplateSelect+` WHERE id = ? AND deleted_at IS NULL`, id)
	t, err := scanAccountingTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if t.Columns, err = loadAccountingColumns(ctx, s.db.Read(), id); err != nil {
		return nil, err
	}
	return t, nil
}

func (s *Service) defaultAccountingTemplate(ctx context.Context) (*AccountingTemplate, error) {
	var id int64
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT id FROM accounting_csv_template WHERE deleted_at IS NULL ORDER BY is_default DESC, id LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, biz.State("accounting_template_missing",
			"会計ソフト向けの書き出しのひな型がまだありません。",
			"「会計ソフト連携」の設定で、ひな型を作ってから書き出してください（会計ソフトのサンプル CSV の見出しを読み込めます）。")
	}
	if err != nil {
		return nil, err
	}
	return s.AccountingTemplateByID(ctx, id)
}

func scanAccountingTemplate(sc rowScanner) (*AccountingTemplate, error) {
	var t AccountingTemplate
	var headerRow, isDefault int
	if err := sc.Scan(&t.ID, &t.Name, &t.Preset, &t.Origin, &t.Encoding, &t.Delimiter, &t.Newline, &headerRow,
		&t.DateFormat, &t.Layout, &t.HeaderMarker, &t.RowMarker, &t.NegativeStyle, &t.Note, &isDefault,
		&t.Version, &t.UpdatedAt); err != nil {
		return nil, err
	}
	t.HeaderRow, t.IsDefault = headerRow != 0, isDefault != 0
	if p, ok := AccountingPreset(t.Preset); ok && t.Preset != "" {
		t.PresetName, t.Official = p.Name, true
		src := p.Source
		t.Source = &src
	}
	t.Columns = []AccountingColumn{}
	return &t, nil
}

func loadAccountingColumns(ctx context.Context, q store.Queryer, templateID int64) ([]AccountingColumn, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, position, header, item, fixed_value, required, note
        FROM accounting_csv_column WHERE template_id = ? ORDER BY position`, templateID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []AccountingColumn{}
	for rows.Next() {
		var c AccountingColumn
		var required int
		if err := rows.Scan(&c.ID, &c.Position, &c.Header, &c.Item, &c.FixedValue, &required, &c.Note); err != nil {
			return nil, err
		}
		c.Required = required != 0
		c.ItemLabel = AccountingItemLabel(c.Item)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// 書き出し
// ---------------------------------------------------------------------------

// AccountingExportInput は会計 CSV の書き出しの指定。
type AccountingExportInput struct {
	From       string  `json:"from"`
	To         string  `json:"to"`
	TemplateID int64   `json:"template_id"`
	EntryIDs   []int64 `json:"entry_ids"`
	Encoding   string  `json:"encoding"`
	Delimiter  string  `json:"delimiter"`
	Note       string  `json:"note"`
}

// AccountingPreview は、書き出す前の確認。
type AccountingPreview struct {
	Template    *AccountingTemplate `json:"template"`
	Headers     []string            `json:"headers"`
	Rows        [][]string          `json:"rows"`
	EntryCount  int                 `json:"entry_count"`
	RowCount    int                 `json:"row_count"`
	DebitTotal  int64               `json:"debit_total"`
	CreditTotal int64               `json:"credit_total"`
	Balanced    bool                `json:"balanced"`
	// Blocked は、書き出しに入れられない候補（未承認・未設定・貸借が合わない）
	Blocked        []string          `json:"blocked"`
	Warnings       []string          `json:"warnings"`
	EncodeProblems []UnencodableChar `json:"encode_problems"`
	SampleCSV      string            `json:"sample_csv"`
}

// AccountingFile は書き出した中身。
type AccountingFile struct {
	FileName string
	Content  []byte
	Record   AccountingExportRecord
}

// AccountingExportRecord は会計の書き出しの履歴 1 件。
type AccountingExportRecord struct {
	ID            int64  `json:"id"`
	TemplateName  string `json:"template_name"`
	Preset        string `json:"preset"`
	Kind          string `json:"kind"`
	From          string `json:"from"`
	To            string `json:"to"`
	Encoding      string `json:"encoding"`
	Delimiter     string `json:"delimiter"`
	EntryCount    int    `json:"entry_count"`
	DebitTotal    int64  `json:"debit_total"`
	CreditTotal   int64  `json:"credit_total"`
	ContentSHA256 string `json:"content_sha256"`
	FileName      string `json:"file_name"`
	ByteSize      int64  `json:"byte_size"`
	Note          string `json:"note"`
	CreatedAt     string `json:"created_at"`
	CreatedBy     string `json:"created_by"`
}

// accountingTemplateFor はひな型を決める。
func (s *Service) accountingTemplateFor(ctx context.Context, id int64) (*AccountingTemplate, error) {
	if id > 0 {
		return s.AccountingTemplateByID(ctx, id)
	}
	return s.defaultAccountingTemplate(ctx)
}

// collectEntries は、書き出しに入れる候補を集める（承認済み・未設定でない・貸借が合うものだけ）。
func (s *Service) collectEntries(ctx context.Context, in AccountingExportInput) (ok []JournalEntry, blocked []string, err error) {
	all, err := s.Journals(ctx, JournalFilter{From: in.From, To: in.To, Limit: 1000})
	if err != nil {
		return nil, nil, err
	}
	want := map[int64]bool{}
	for _, id := range in.EntryIDs {
		want[id] = true
	}
	blocked = []string{}
	for _, e := range all {
		if len(want) > 0 && !want[e.ID] {
			continue
		}
		switch {
		case e.Status == "cancelled":
			continue
		case e.Status == "exported" || e.Status == "sent":
			blocked = append(blocked, fmt.Sprintf("%s は、すでに%sです（二重計上を防ぐため入れません）。", e.SourceNo, e.StatusLabel))
			continue
		case e.Unmapped:
			blocked = append(blocked, fmt.Sprintf("%s は、対応表に無い区分があります（勘定科目・税区分を決めてください）。", e.SourceNo))
			continue
		case e.Status != "approved":
			blocked = append(blocked, fmt.Sprintf("%s は、まだ承認していません。", e.SourceNo))
			continue
		case !e.Balanced:
			blocked = append(blocked, fmt.Sprintf("%s は、借方と貸方の合計が合いません。", e.SourceNo))
			continue
		}
		ok = append(ok, e)
	}
	return ok, blocked, nil
}

// buildAccountingRows は、ひな型どおりに行を作る。
func buildAccountingRows(t *AccountingTemplate, entries []JournalEntry) (headers []string, rows [][]string) {
	if t.HeaderMarker != "" {
		headers = append(headers, t.HeaderMarker)
	}
	for _, c := range t.Columns {
		headers = append(headers, c.Header)
	}
	for i := range entries {
		e := &entries[i]
		for _, r := range splitEntry(e, t.Layout) {
			cells := make([]string, 0, len(t.Columns)+1)
			if t.HeaderMarker != "" {
				cells = append(cells, t.RowMarker)
			}
			for _, c := range t.Columns {
				cells = append(cells, renderAccountingCell(c.Item, c.FixedValue, r, t.DateFormat, t.NegativeStyle))
			}
			rows = append(rows, cells)
		}
	}
	return headers, rows
}

func (s *Service) accountingFormat(t *AccountingTemplate, in AccountingExportInput) FileFormat {
	f := FileFormat{Encoding: t.Encoding, Delimiter: t.Delimiter, Newline: t.Newline, HeaderRow: t.HeaderRow}
	if ValidEncoding(in.Encoding) {
		f.Encoding = in.Encoding
	}
	if ValidDelimiter(in.Delimiter) {
		f.Delimiter = in.Delimiter
	}
	return f.Normalize()
}

// PreviewAccounting は書き出す前の確認を作る（保存しない）。
func (s *Service) PreviewAccounting(ctx context.Context, in AccountingExportInput) (*AccountingPreview, error) {
	t, err := s.accountingTemplateFor(ctx, in.TemplateID)
	if err != nil {
		return nil, err
	}
	entries, blocked, err := s.collectEntries(ctx, in)
	if err != nil {
		return nil, err
	}
	headers, rows := buildAccountingRows(t, entries)
	pv := &AccountingPreview{Template: t, Headers: headers, Rows: rows, EntryCount: len(entries),
		RowCount: len(rows), Blocked: blocked, Warnings: []string{}, EncodeProblems: []UnencodableChar{}}
	for _, e := range entries {
		for _, l := range e.Lines {
			if l.Side == "debit" {
				pv.DebitTotal += l.Amount
			} else {
				pv.CreditTotal += l.Amount
			}
		}
	}
	pv.Balanced = pv.DebitTotal == pv.CreditTotal
	if !pv.Balanced {
		pv.Warnings = append(pv.Warnings,
			fmt.Sprintf("借方の合計 %d 円と貸方の合計 %d 円が合いません。", pv.DebitTotal, pv.CreditTotal))
	}
	if len(entries) == 0 {
		pv.Warnings = append(pv.Warnings, "書き出せる仕訳がありません。候補を作って、対応表を決めて、承認してください。")
	}
	format := s.accountingFormat(t, in)
	if bad := checkEncodable(format.Encoding, headersFor(format, headers), rows); len(bad) > 0 {
		pv.EncodeProblems = bad
		pv.Warnings = append(pv.Warnings,
			fmt.Sprintf("%s で表せない文字が %d か所あります。このままでは書き出せません。",
				EncodingLabel(format.Encoding), len(bad)))
	}
	sample := rows
	if len(sample) > 5 {
		sample = sample[:5]
	}
	if b, err := BuildCSV(FileFormat{Encoding: EncodingUTF8, Delimiter: format.Delimiter,
		Newline: NewlineLF, HeaderRow: format.HeaderRow}, headers, sample); err == nil {
		pv.SampleCSV = string(b)
	}
	return pv, nil
}

// ExportAccounting は会計 CSV を組み立て、候補を「書き出し済み」にし、履歴を残す。
func (s *Service) ExportAccounting(ctx context.Context, in AccountingExportInput, actor biz.Actor) (*AccountingFile, error) {
	t, err := s.accountingTemplateFor(ctx, in.TemplateID)
	if err != nil {
		return nil, err
	}
	entries, _, err := s.collectEntries(ctx, in)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, biz.State("accounting_nothing_to_export",
			"書き出せる仕訳がありません。",
			"仕訳の候補を作り、対応表で勘定科目と税区分を決め、内容を確かめて承認してください。")
	}
	headers, rows := buildAccountingRows(t, entries)
	format := s.accountingFormat(t, in)
	content, err := BuildCSV(format, headers, rows)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(content)
	rec := AccountingExportRecord{TemplateName: t.Name, Preset: t.Preset, Kind: "csv",
		From: in.From, To: in.To, Encoding: format.Encoding, Delimiter: format.Delimiter,
		EntryCount: len(entries), ContentSHA256: hex.EncodeToString(sum[:]), ByteSize: int64(len(content)),
		Note: strings.TrimSpace(in.Note)}
	for _, e := range entries {
		for _, l := range e.Lines {
			if l.Side == "debit" {
				rec.DebitTotal += l.Amount
			} else {
				rec.CreditTotal += l.Amount
			}
		}
	}
	rec.FileName = fmt.Sprintf("会計連携_%s_%s_%s.csv",
		strings.ReplaceAll(in.From, "-", ""), strings.ReplaceAll(in.To, "-", ""), t.Name)

	now := s.now()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO accounting_export
                (template_id, template_name, preset, kind, date_from, date_to, encoding, delimiter,
                 entry_count, debit_total, credit_total, content_sha256, file_name, byte_size, note, created_at, created_by)
            VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			t.ID, t.Name, t.Preset, "csv", in.From, in.To, format.Encoding, format.Delimiter,
			len(entries), rec.DebitTotal, rec.CreditTotal, rec.ContentSHA256, rec.FileName, rec.ByteSize,
			rec.Note, now, actor.UserID)
		if err != nil {
			return err
		}
		if rec.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		for _, e := range entries {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO accounting_export_entry (export_id, entry_id) VALUES (?,?)`, rec.ID, e.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
                UPDATE journal_entry SET status = 'exported', exported_at = ?, exported_by = ?,
                    updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND status = 'approved'`, now, actor.UserID, now, actor.UserID, e.ID); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionExport, "accounting_export", rec.ID,
			fmt.Sprintf("会計ソフト向けの仕訳を書き出しました（%s〜%s・%d 件・ひな型「%s」・%s）",
				in.From, in.To, len(entries), t.Name, EncodingLabel(format.Encoding)),
			map[string]any{"entries": len(entries), "sha256": rec.ContentSHA256,
				"debit": rec.DebitTotal, "credit": rec.CreditTotal}))
	})
	if err != nil {
		return nil, err
	}
	return &AccountingFile{FileName: rec.FileName, Content: content, Record: rec}, nil
}

// AccountingExports は会計の書き出しの履歴。
func (s *Service) AccountingExports(ctx context.Context, limit int) ([]AccountingExportRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.template_name, e.preset, e.kind, e.date_from, e.date_to, e.encoding, e.delimiter,
               e.entry_count, e.debit_total, e.credit_total, e.content_sha256, e.file_name, e.byte_size,
               e.note, e.created_at, COALESCE(u.display_name, '')
        FROM accounting_export e LEFT JOIN app_user u ON u.id = e.created_by
        ORDER BY e.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []AccountingExportRecord{}
	for rows.Next() {
		var r AccountingExportRecord
		if err := rows.Scan(&r.ID, &r.TemplateName, &r.Preset, &r.Kind, &r.From, &r.To, &r.Encoding, &r.Delimiter,
			&r.EntryCount, &r.DebitTotal, &r.CreditTotal, &r.ContentSHA256, &r.FileName, &r.ByteSize,
			&r.Note, &r.CreatedAt, &r.CreatedBy); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
