package integrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
)

// ---------------------------------------------------------------------------
// 給与ソフト向けの書き出し（利用者の依頼 §12）
// ---------------------------------------------------------------------------
//
//   - 出せるのは締めた月だけ。締めていない人は「出せない人」として理由つきで並べ、CSV には入れない
//   - 出す前に、件数と合計を必ず見せる（PayrollPreview）
//   - 同じ締め期間をもう一度出したときは、前に出した中身との差を知らせる
//     （締め直しがあれば、勤怠が「渡し直しが必要」の印を持っている）

// PayrollPreviewRow は、出す前の確認の 1 行。
type PayrollPreviewRow struct {
	EmployeeID   int64  `json:"employee_id"`
	EmployeeNo   string `json:"employee_no"`
	Name         string `json:"name"`
	Department   string `json:"department"`
	Exportable   bool   `json:"exportable"`
	Reason       string `json:"reason"`
	ResendNeeded bool   `json:"resend_needed"`
	// ExportedAt は、前に給与計算へ渡した印（あれば）
	ExportedAt string `json:"exported_at"`
	// Changed は、前に出した内容と変わっているか（再出力のときだけ）
	Changed bool `json:"changed"`
	// Cells は、ひな型の列の並びどおりの値（画面の表に出す）
	Cells []string `json:"cells"`
}

// PayrollTotals は出す前に見せる合計。
type PayrollTotals struct {
	Rows                int `json:"rows"`
	Blocked             int `json:"blocked"`
	WorkMinutes         int `json:"work_minutes"`
	OverMinutes         int `json:"over_minutes"`
	NightMinutes        int `json:"night_minutes"`
	LegalHolidayMinutes int `json:"legal_holiday_minutes"`
	WorkDays            int `json:"work_days"`
	PaidLeaveDaysMilli  int `json:"paid_leave_days_milli"`
	AbsentDays          int `json:"absent_days"`
}

// PayrollPreview は、出す前の確認の中身。
type PayrollPreview struct {
	Period     attendance.Period   `json:"period"`
	Title      string              `json:"title"`
	Template   *PayrollTemplate    `json:"template"`
	Headers    []string            `json:"headers"`
	Rows       []PayrollPreviewRow `json:"rows"`
	Totals     PayrollTotals       `json:"totals"`
	Warnings   []string            `json:"warnings"`
	Disclaimer string              `json:"disclaimer"`
	// Previous は、同じ期間・同じひな型で前に出した書き出し（あれば）
	Previous *PayrollExportRecord `json:"previous,omitempty"`
	// SampleCSV は、先頭 5 行までの見本（そのままの書き方。画面で文字化けを確かめる）
	SampleCSV string `json:"sample_csv"`
	// EncodeProblems は、選んだ文字コードで表せない文字（あれば、この書き出しは止める）
	EncodeProblems []UnencodableChar `json:"encode_problems"`
}

// PayrollExportInput は書き出しの指定。
type PayrollExportInput struct {
	Period      string  `json:"period"`
	TemplateID  int64   `json:"template_id"`
	EmployeeIDs []int64 `json:"employee_ids"`
	// Encoding・Delimiter を入れると、ひな型の既定より優先する（その場で変えて出す）
	Encoding  string `json:"encoding"`
	Delimiter string `json:"delimiter"`
	Note      string `json:"note"`
	// MarkExported が true なら、書き出しのあと勤怠に「給与計算へ渡した印」を付ける
	MarkExported bool `json:"mark_exported"`
}

// PayrollFile は、書き出した中身。
type PayrollFile struct {
	FileName string
	Content  []byte
	Record   PayrollExportRecord
}

// PayrollExportRecord は書き出しの履歴 1 件。
type PayrollExportRecord struct {
	ID            int64  `json:"id"`
	TemplateID    *int64 `json:"template_id"`
	TemplateName  string `json:"template_name"`
	Preset        string `json:"preset"`
	Period        string `json:"period"`
	Kind          string `json:"kind"`
	Encoding      string `json:"encoding"`
	Delimiter     string `json:"delimiter"`
	RowCount      int    `json:"row_count"`
	WorkMinutes   int    `json:"work_minutes"`
	OverMinutes   int    `json:"over_minutes"`
	ContentSHA256 string `json:"content_sha256"`
	FileName      string `json:"file_name"`
	ByteSize      int64  `json:"byte_size"`
	ReexportOf    *int64 `json:"reexport_of"`
	Changed       bool   `json:"changed"`
	Note          string `json:"note"`
	CreatedAt     string `json:"created_at"`
	CreatedBy     string `json:"created_by"`
}

// buildPayrollRows は、ひな型どおりに 1 人ずつの値を組み立てる。
func buildPayrollRows(t *PayrollTemplate, months []attendance.PayrollMonth) (headers []string, rows [][]string, refs []attendance.PayrollMonth) {
	f := cellFormat{TimeFormat: t.TimeFormat, DecimalPlaces: t.DecimalPlaces, DateFormat: t.DateFormat,
		MonthFormat: t.MonthFormat, DayDecimals: t.DayDecimals, ZeroForBlank: t.ZeroForBlank}
	for _, c := range t.Columns {
		headers = append(headers, c.Header)
	}
	for i := range months {
		m := &months[i]
		if !m.Exportable {
			continue
		}
		cells := make([]string, 0, len(t.Columns))
		for _, c := range t.Columns {
			cells = append(cells, renderPayrollCell(c.Item, c.Unit, c.FixedValue, m, f))
		}
		rows = append(rows, cells)
		refs = append(refs, *m)
	}
	return headers, rows, refs
}

// PreviewPayroll は、出す前の確認（件数・合計・見本・出せない人の理由）を作る。保存しない。
func (s *Service) PreviewPayroll(ctx context.Context, vis rbac.Visibility, in PayrollExportInput) (*PayrollPreview, error) {
	t, err := s.templateFor(ctx, in)
	if err != nil {
		return nil, err
	}
	ex, err := s.att.PayrollMonths(ctx, vis, in.Period, in.EmployeeIDs)
	if err != nil {
		return nil, err
	}
	headers, rows, _ := buildPayrollRows(t, ex.Rows)
	pv := &PayrollPreview{Period: ex.Period, Title: ex.Title, Template: t, Headers: headers,
		Rows: []PayrollPreviewRow{}, Disclaimer: ex.Disclaimer, Warnings: []string{},
		EncodeProblems: []UnencodableChar{}}

	prev, err := s.lastPayrollExport(ctx, ex.Period.Label, t.ID)
	if err != nil {
		return nil, err
	}
	pv.Previous = prev
	prevRows := map[int64]string{}
	if prev != nil {
		if prevRows, err = s.payrollExportRowHashes(ctx, prev.ID); err != nil {
			return nil, err
		}
	}

	ri := 0
	for i := range ex.Rows {
		m := &ex.Rows[i]
		row := PayrollPreviewRow{EmployeeID: m.Employee.ID, EmployeeNo: m.Employee.EmployeeNo,
			Name: m.Employee.Name, Department: m.Employee.Department, Exportable: m.Exportable,
			Reason: m.Reason, ResendNeeded: m.PayrollResendNeeded, ExportedAt: m.PayrollExportedAt,
			Cells: []string{}}
		if m.Exportable {
			row.Cells = rows[ri]
			if h, ok := prevRows[m.Employee.ID]; ok {
				row.Changed = h != rowHash(rows[ri])
			}
			ri++
			pv.Totals.Rows++
			pv.Totals.WorkMinutes += m.WorkMinutes
			pv.Totals.OverMinutes += m.OverMinutes
			pv.Totals.NightMinutes += m.NightMinutes
			pv.Totals.LegalHolidayMinutes += m.LegalHolidayMinutes
			pv.Totals.WorkDays += m.WorkDays
			pv.Totals.PaidLeaveDaysMilli += m.PaidLeaveDaysMilli
			pv.Totals.AbsentDays += m.AbsentDays
			if !m.Calculated {
				pv.Warnings = append(pv.Warnings,
					fmt.Sprintf("%s さんの月は、未対応の労働時間制のまま締めています。時間外・深夜・休日の区分は 0 で出ます。", m.Employee.Name))
			}
		} else {
			pv.Totals.Blocked++
		}
		pv.Rows = append(pv.Rows, row)
	}

	format := s.formatFor(t, in)
	if bad := checkEncodable(format.Encoding, headersFor(format, headers), rows); len(bad) > 0 {
		pv.EncodeProblems = bad
		pv.Warnings = append(pv.Warnings,
			fmt.Sprintf("%s で表せない文字が %d か所あります。このままでは書き出せません（化けたまま渡さないためです）。",
				EncodingLabel(format.Encoding), len(bad)))
	}
	if pv.Totals.Rows == 0 {
		pv.Warnings = append(pv.Warnings, "渡せる人がいません。先に「勤怠の締め」でその月を締めてください。")
	}
	if prev != nil {
		pv.Warnings = append(pv.Warnings,
			fmt.Sprintf("この期間は %s に一度出しています（%d 件）。同じ内容なら、給与ソフト側で二重に取り込まないよう気を付けてください。",
				prev.CreatedAt, prev.RowCount))
	}
	// 見本（先頭 5 行）。文字コードの確かめは画面ではなく、この関数の EncodeProblems で行う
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

func (s *Service) templateFor(ctx context.Context, in PayrollExportInput) (*PayrollTemplate, error) {
	if in.TemplateID > 0 {
		return s.PayrollTemplateByID(ctx, in.TemplateID)
	}
	return s.defaultPayrollTemplate(ctx)
}

func (s *Service) formatFor(t *PayrollTemplate, in PayrollExportInput) FileFormat {
	f := FileFormat{Encoding: t.Encoding, Delimiter: t.Delimiter, Newline: t.Newline, HeaderRow: t.HeaderRow}
	if ValidEncoding(in.Encoding) {
		f.Encoding = in.Encoding
	}
	if ValidDelimiter(in.Delimiter) {
		f.Delimiter = in.Delimiter
	}
	return f.Normalize()
}

// ExportPayroll は CSV を組み立て、書き出しの履歴を残す。
//
// 締めていない人は入れない。表せない文字があれば、書き出さずに誤りを返す。
func (s *Service) ExportPayroll(ctx context.Context, vis rbac.Visibility, in PayrollExportInput, actor biz.Actor) (*PayrollFile, error) {
	t, err := s.templateFor(ctx, in)
	if err != nil {
		return nil, err
	}
	ex, err := s.att.PayrollMonths(ctx, vis, in.Period, in.EmployeeIDs)
	if err != nil {
		return nil, err
	}
	headers, rows, refs := buildPayrollRows(t, ex.Rows)
	if len(rows) == 0 {
		return nil, biz.State("payroll_not_closed",
			"渡せる人がいません。締めた月の勤怠だけを給与ソフトへ渡せます。",
			"「勤怠の締め」でその月を締めてから、もう一度お試しください。")
	}
	format := s.formatFor(t, in)
	content, err := BuildCSV(format, headers, rows)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])

	rec := PayrollExportRecord{
		TemplateID: &t.ID, TemplateName: t.Name, Preset: t.Preset, Period: ex.Period.Label, Kind: "csv",
		Encoding: format.Encoding, Delimiter: format.Delimiter, RowCount: len(rows),
		ContentSHA256: digest, ByteSize: int64(len(content)), Note: strings.TrimSpace(in.Note),
	}
	for _, m := range refs {
		rec.WorkMinutes += m.WorkMinutes
		rec.OverMinutes += m.OverMinutes
	}
	rec.FileName = fmt.Sprintf("給与連携_%s_%s.csv", strings.ReplaceAll(ex.Period.Label, "-", ""), t.Name)

	prev, err := s.lastPayrollExport(ctx, ex.Period.Label, t.ID)
	if err != nil {
		return nil, err
	}
	if prev != nil {
		rec.ReexportOf = &prev.ID
		rec.Changed = prev.ContentSHA256 != digest
	}

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO payroll_export
                (template_id, template_name, preset, period, kind, encoding, delimiter, row_count,
                 total_work_minutes, total_over_minutes, content_sha256, file_name, byte_size,
                 reexport_of, changed, note, created_at, created_by)
            VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			t.ID, t.Name, t.Preset, ex.Period.Label, "csv", format.Encoding, format.Delimiter, len(rows),
			rec.WorkMinutes, rec.OverMinutes, digest, rec.FileName, rec.ByteSize,
			rec.ReexportOf, boolInt(rec.Changed), rec.Note, s.now(), actor.UserID)
		if err != nil {
			return err
		}
		if rec.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		for i, m := range refs {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO payroll_export_row (export_id, employee_id, employee_no, close_count, closed_at, row_sha256)
                VALUES (?,?,?,?,?,?)`,
				rec.ID, m.Employee.ID, m.Employee.EmployeeNo, m.CloseCount, m.ClosedAt, rowHash(rows[i])); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionExport, "payroll_export", rec.ID,
			fmt.Sprintf("%s の勤怠を給与ソフト向け CSV に出しました（%d 件・ひな型「%s」・%s）",
				ex.Title, len(rows), t.Name, EncodingLabel(format.Encoding)),
			map[string]any{"period": ex.Period.Label, "rows": len(rows), "sha256": digest,
				"reexport": rec.ReexportOf != nil, "changed": rec.Changed}))
	})
	if err != nil {
		return nil, err
	}
	return &PayrollFile{FileName: rec.FileName, Content: content, Record: rec}, nil
}

func rowHash(cells []string) string {
	h := sha256.Sum256([]byte(strings.Join(cells, "\x1f")))
	return hex.EncodeToString(h[:])
}

func (s *Service) lastPayrollExport(ctx context.Context, period string, templateID int64) (*PayrollExportRecord, error) {
	row := s.db.Read().QueryRowContext(ctx, `
        SELECT e.id, e.template_id, e.template_name, e.preset, e.period, e.kind, e.encoding, e.delimiter,
               e.row_count, e.total_work_minutes, e.total_over_minutes, e.content_sha256, e.file_name,
               e.byte_size, e.reexport_of, e.changed, e.note, e.created_at, COALESCE(u.display_name, '')
        FROM payroll_export e LEFT JOIN app_user u ON u.id = e.created_by
        WHERE e.period = ? AND e.template_id = ? ORDER BY e.id DESC LIMIT 1`, period, templateID)
	rec, err := scanPayrollExport(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

func (s *Service) payrollExportRowHashes(ctx context.Context, exportID int64) (map[int64]string, error) {
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT employee_id, row_sha256 FROM payroll_export_row WHERE export_id = ?`, exportID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var h string
		if err := rows.Scan(&id, &h); err != nil {
			return nil, err
		}
		out[id] = h
	}
	return out, rows.Err()
}

// PayrollExports は書き出しの履歴（新しい順）。
func (s *Service) PayrollExports(ctx context.Context, period string, limit int) ([]PayrollExportRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where, args := "", []any{}
	if period != "" {
		where, args = "WHERE e.period = ?", []any{period}
	}
	args = append(args, limit)
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT e.id, e.template_id, e.template_name, e.preset, e.period, e.kind, e.encoding, e.delimiter,
               e.row_count, e.total_work_minutes, e.total_over_minutes, e.content_sha256, e.file_name,
               e.byte_size, e.reexport_of, e.changed, e.note, e.created_at, COALESCE(u.display_name, '')
        FROM payroll_export e LEFT JOIN app_user u ON u.id = e.created_by
        `+where+` ORDER BY e.id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PayrollExportRecord{}
	for rows.Next() {
		rec, err := scanPayrollExport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

func scanPayrollExport(sc rowScanner) (*PayrollExportRecord, error) {
	var r PayrollExportRecord
	var templateID, reexport sql.NullInt64
	var changed int
	if err := sc.Scan(&r.ID, &templateID, &r.TemplateName, &r.Preset, &r.Period, &r.Kind, &r.Encoding, &r.Delimiter,
		&r.RowCount, &r.WorkMinutes, &r.OverMinutes, &r.ContentSHA256, &r.FileName, &r.ByteSize,
		&reexport, &changed, &r.Note, &r.CreatedAt, &r.CreatedBy); err != nil {
		return nil, err
	}
	if templateID.Valid {
		v := templateID.Int64
		r.TemplateID = &v
	}
	if reexport.Valid {
		v := reexport.Int64
		r.ReexportOf = &v
	}
	r.Changed = changed != 0
	return &r, nil
}
