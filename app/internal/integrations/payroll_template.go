package integrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 給与 CSV のひな型（会社ごと）
// ---------------------------------------------------------------------------

// PayrollColumn はひな型の列 1 つ。
type PayrollColumn struct {
	ID         int64  `json:"id"`
	Position   int    `json:"position"`
	Header     string `json:"header"`
	Item       string `json:"item"`
	ItemLabel  string `json:"item_label"`
	Unit       string `json:"unit"`
	FixedValue string `json:"fixed_value"`
	Required   bool   `json:"required"`
	Note       string `json:"note"`
}

// PayrollTemplate は会社の給与 CSV のひな型。
type PayrollTemplate struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Preset string `json:"preset"`
	// PresetName は、名前つきのひな型のときの元の名前（空なら会社独自）
	PresetName string `json:"preset_name"`
	// Official は、公開仕様を確かめたひな型か（false なら「正式対応ではない」と画面に出す）
	Official bool          `json:"official"`
	Source   *PresetSource `json:"source,omitempty"`

	Origin        string `json:"origin"`
	Encoding      string `json:"encoding"`
	Delimiter     string `json:"delimiter"`
	Newline       string `json:"newline"`
	HeaderRow     bool   `json:"header_row"`
	TimeFormat    string `json:"time_format"`
	DecimalPlaces int    `json:"decimal_places"`
	DateFormat    string `json:"date_format"`
	MonthFormat   string `json:"month_format"`
	ZeroForBlank  bool   `json:"zero_for_blank"`
	DayDecimals   int    `json:"day_decimals"`

	Note      string          `json:"note"`
	IsDefault bool            `json:"is_default"`
	Version   int             `json:"version"`
	UpdatedAt string          `json:"updated_at"`
	Columns   []PayrollColumn `json:"columns"`
}

// PayrollTemplateInput は、ひな型の登録・変更。
type PayrollTemplateInput struct {
	ID            int64                `json:"id"`
	Name          string               `json:"name"`
	Preset        string               `json:"preset"`
	Origin        string               `json:"origin"`
	Encoding      string               `json:"encoding"`
	Delimiter     string               `json:"delimiter"`
	Newline       string               `json:"newline"`
	HeaderRow     bool                 `json:"header_row"`
	TimeFormat    string               `json:"time_format"`
	DecimalPlaces int                  `json:"decimal_places"`
	DateFormat    string               `json:"date_format"`
	MonthFormat   string               `json:"month_format"`
	ZeroForBlank  bool                 `json:"zero_for_blank"`
	DayDecimals   int                  `json:"day_decimals"`
	Note          string               `json:"note"`
	IsDefault     bool                 `json:"is_default"`
	Version       int                  `json:"version"`
	Columns       []PayrollColumnInput `json:"columns"`
}

// PayrollColumnInput は列の指定。
type PayrollColumnInput struct {
	Header     string `json:"header"`
	Item       string `json:"item"`
	Unit       string `json:"unit"`
	FixedValue string `json:"fixed_value"`
	Required   bool   `json:"required"`
	Note       string `json:"note"`
}

// FromPreset は、ひな型の定義から登録の指定を作る（画面の「このひな型から作る」）。
func FromPreset(p PresetDef, name string) PayrollTemplateInput {
	if name == "" {
		name = p.Name
	}
	origin := "manual"
	if p.Code != "" {
		origin = "preset"
	}
	in := PayrollTemplateInput{
		Name: name, Preset: p.Code, Origin: origin,
		Encoding: p.Format.Encoding, Delimiter: p.Format.Delimiter, Newline: p.Format.Newline,
		HeaderRow: p.Format.HeaderRow, TimeFormat: p.Format.TimeFormat, DecimalPlaces: p.Format.DecimalPlaces,
		DateFormat: p.Format.DateFormat, MonthFormat: p.Format.MonthFormat,
		ZeroForBlank: p.Format.ZeroForBlank, DayDecimals: p.Format.DayDecimals,
	}
	for _, c := range p.Columns {
		in.Columns = append(in.Columns, PayrollColumnInput{
			Header: c.Header, Item: c.Item, Unit: c.Unit, FixedValue: c.FixedValue,
			Required: c.Required, Note: c.Note,
		})
	}
	return in
}

// FromHeaders は、読み込んだサンプル CSV の見出しから登録の指定を作る。
// 項目の割り当ては空（「空欄」）で作り、管理者が 1 列ずつ選ぶ。
func FromHeaders(d *DetectedHeader, name string) PayrollTemplateInput {
	in := PayrollTemplateInput{
		Name: name, Origin: "header_import", Encoding: d.Encoding, Delimiter: d.Delimiter,
		Newline: NewlineCRLF, HeaderRow: true, TimeFormat: TimeHHMM, DecimalPlaces: 2,
		DateFormat: DateSlash, MonthFormat: MonthSlash, DayDecimals: 1,
	}
	for _, h := range d.Headers {
		in.Columns = append(in.Columns, PayrollColumnInput{Header: h, Item: guessItem(h)})
	}
	return in
}

// guessItem は見出しの文字から項目を推し量る（あくまで下書き。人が確かめて決める）。
func guessItem(header string) string {
	h := strings.NewReplacer("（", "(", "）", ")", " ", "", "　", "").Replace(header)
	h = strings.ToLower(h)
	for _, c := range []struct{ key, item string }{
		{"従業員番号", "employee_no"}, {"社員番号", "employee_no"}, {"社員コード", "employee_no"},
		{"従業員コード", "employee_no"}, {"氏名", "employee_name"}, {"名前", "employee_name"},
		{"部署", "department"}, {"部門", "department"},
		{"対象年月", "month"}, {"集計開始日", "period_from"}, {"集計終了日", "period_to"},
		{"所定労働日数", "scheduled_days"}, {"所定労働出勤日数", "scheduled_work_days"},
		{"法定休日出勤日数", "legal_holiday_work_days"}, {"所定休日出勤日数", "holiday_work_days"},
		{"総労働日数", "work_days"}, {"出勤日数", "work_days"}, {"労働日数", "work_days"},
		{"総労働時間", "work_minutes"}, {"実労働時間", "work_minutes"},
		{"所定労働時間", "within_scheduled_minutes"}, {"所定内労働", "within_scheduled_minutes"},
		{"法定内残業", "within_legal_over_minutes"},
		{"時間外労働時間", "over_minutes"}, {"法定外残業", "over_minutes"}, {"普通残業", "over_minutes"},
		{"深夜", "night_minutes"},
		{"法定休日労働", "legal_holiday_minutes"}, {"所定休日労働", "holiday_minutes"},
		{"遅刻日数", "late_days"}, {"早退日数", "early_days"},
		{"遅刻", "late_minutes"}, {"早退", "early_minutes"},
		{"欠勤", "absent_days"},
		{"有休", "paid_leave_days"}, {"有給", "paid_leave_days"},
		{"特別休暇", "special_leave_days"}, {"不足時間", "short_minutes"},
	} {
		if strings.Contains(h, strings.ToLower(c.key)) {
			return c.item
		}
	}
	return ItemBlank
}

// ---------------------------------------------------------------------------
// 保存・読み出し
// ---------------------------------------------------------------------------

func (in *PayrollTemplateInput) normalize() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return biz.InvalidField("name", "ひな型の名前を入れてください。")
	}
	if len([]rune(in.Name)) > 60 {
		return biz.InvalidField("name", "ひな型の名前は 60 文字以内にしてください。")
	}
	if in.Preset != "" {
		if _, ok := PayrollPreset(in.Preset); !ok {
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
	switch in.TimeFormat {
	case TimeHHMM, TimeDecimal, TimeMinutes:
	default:
		return biz.InvalidField("time_format", "時間の書き方は hh:mm・小数・分から選んでください。")
	}
	if in.DecimalPlaces < 0 || in.DecimalPlaces > 4 {
		return biz.InvalidField("decimal_places", "小数の桁は 0〜4 で指定してください。")
	}
	switch in.DateFormat {
	case DateISO, DateSlash, DateCompact:
	default:
		return biz.InvalidField("date_format", "日付の書き方が正しくありません。")
	}
	switch in.MonthFormat {
	case MonthISO, MonthSlash, MonthCompact:
	default:
		return biz.InvalidField("month_format", "対象年月の書き方が正しくありません。")
	}
	if in.DayDecimals < 0 || in.DayDecimals > 3 {
		return biz.InvalidField("day_decimals", "日数の小数の桁は 0〜3 で指定してください。")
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
				fmt.Sprintf("見出し「%s」が重なっています。給与ソフトは見出しで項目を見分けるため、同じ見出しは使えません。", c.Header))
		}
		seen[c.Header] = true
		if !KnownPayrollItem(c.Item) {
			return biz.InvalidField(fmt.Sprintf("columns.%d.item", i), "この項目は選べません。")
		}
		switch c.Unit {
		case "", TimeHHMM, TimeDecimal, TimeMinutes, TimeHours, UnitDays:
		default:
			return biz.InvalidField(fmt.Sprintf("columns.%d.unit", i), "単位が正しくありません。")
		}
		if c.Item == ItemFixed && strings.TrimSpace(c.FixedValue) == "" {
			return biz.InvalidField(fmt.Sprintf("columns.%d.fixed_value", i), "決まった値を入れてください。")
		}
	}
	return nil
}

// SavePayrollTemplate はひな型を登録・変更する（列はまとめて置き換える）。
func (s *Service) SavePayrollTemplate(ctx context.Context, in PayrollTemplateInput, actor biz.Actor) (int64, error) {
	if err := in.normalize(); err != nil {
		return 0, err
	}
	now := s.now()
	id := in.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO payroll_csv_template
                    (name, preset, origin, encoding, delimiter, newline, header_row, time_format, decimal_places,
                     date_format, month_format, zero_for_blank, day_decimals, note, is_default,
                     created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				in.Name, in.Preset, in.Origin, in.Encoding, in.Delimiter, in.Newline, boolInt(in.HeaderRow),
				in.TimeFormat, in.DecimalPlaces, in.DateFormat, in.MonthFormat, boolInt(in.ZeroForBlank),
				in.DayDecimals, in.Note, boolInt(in.IsDefault), now, actor.UserID, now, actor.UserID)
			if err != nil {
				return templateNameError(err)
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		} else {
			res, err := tx.ExecContext(ctx, `
                UPDATE payroll_csv_template SET name = ?, preset = ?, origin = ?, encoding = ?, delimiter = ?,
                    newline = ?, header_row = ?, time_format = ?, decimal_places = ?, date_format = ?, month_format = ?,
                    zero_for_blank = ?, day_decimals = ?, note = ?, is_default = ?, updated_at = ?, updated_by = ?,
                    version = version + 1
                WHERE id = ? AND deleted_at IS NULL AND version = ?`,
				in.Name, in.Preset, in.Origin, in.Encoding, in.Delimiter, in.Newline, boolInt(in.HeaderRow),
				in.TimeFormat, in.DecimalPlaces, in.DateFormat, in.MonthFormat, boolInt(in.ZeroForBlank),
				in.DayDecimals, in.Note, boolInt(in.IsDefault), now, actor.UserID, id, in.Version)
			if err != nil {
				return templateNameError(err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return store.ErrConflict
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM payroll_csv_column WHERE template_id = ?`, id); err != nil {
				return err
			}
		}
		for i, c := range in.Columns {
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO payroll_csv_column (template_id, position, header, item, unit, fixed_value, required, note)
                VALUES (?,?,?,?,?,?,?,?)`,
				id, i+1, c.Header, c.Item, c.Unit, c.FixedValue, boolInt(c.Required), c.Note); err != nil {
				return err
			}
		}
		if in.IsDefault {
			if _, err := tx.ExecContext(ctx,
				`UPDATE payroll_csv_template SET is_default = 0 WHERE id <> ? AND deleted_at IS NULL`, id); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "payroll_csv_template", id,
			fmt.Sprintf("給与ソフト向け CSV のひな型「%s」を保存しました（%d 列）", in.Name, len(in.Columns)),
			map[string]any{"preset": in.Preset, "encoding": in.Encoding, "origin": in.Origin}))
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func templateNameError(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return biz.InvalidField("name", "同じ名前のひな型があります。別の名前にしてください。")
	}
	return err
}

// DeletePayrollTemplate はひな型を使わなくする（書き出しの履歴は残る）。
func (s *Service) DeletePayrollTemplate(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		err := tx.QueryRowContext(ctx,
			`SELECT name FROM payroll_csv_template WHERE id = ? AND deleted_at IS NULL`, id).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE payroll_csv_template SET deleted_at = ?, is_default = 0, updated_at = ?, updated_by = ?,
             version = version + 1 WHERE id = ?`, s.now(), s.now(), actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "payroll_csv_template", id,
			fmt.Sprintf("給与ソフト向け CSV のひな型「%s」を削除しました", name), nil))
	})
}

// PayrollTemplates はひな型の一覧（列つき）。
func (s *Service) PayrollTemplates(ctx context.Context) ([]PayrollTemplate, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT id, name, preset, origin, encoding, delimiter, newline, header_row, time_format, decimal_places,
               date_format, month_format, zero_for_blank, day_decimals, note, is_default, version, updated_at
        FROM payroll_csv_template WHERE deleted_at IS NULL ORDER BY is_default DESC, name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PayrollTemplate{}
	for rows.Next() {
		t, err := scanPayrollTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		cols, err := loadPayrollColumns(ctx, s.db.Read(), out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Columns = cols
	}
	return out, nil
}

// PayrollTemplateByID はひな型 1 つ。
func (s *Service) PayrollTemplateByID(ctx context.Context, id int64) (*PayrollTemplate, error) {
	row := s.db.Read().QueryRowContext(ctx, `
        SELECT id, name, preset, origin, encoding, delimiter, newline, header_row, time_format, decimal_places,
               date_format, month_format, zero_for_blank, day_decimals, note, is_default, version, updated_at
        FROM payroll_csv_template WHERE id = ? AND deleted_at IS NULL`, id)
	t, err := scanPayrollTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if t.Columns, err = loadPayrollColumns(ctx, s.db.Read(), id); err != nil {
		return nil, err
	}
	return t, nil
}

// defaultPayrollTemplate は、指定が無いときに使うひな型（既定の印 → いちばん古い）。
func (s *Service) defaultPayrollTemplate(ctx context.Context) (*PayrollTemplate, error) {
	var id int64
	err := s.db.Read().QueryRowContext(ctx, `
        SELECT id FROM payroll_csv_template WHERE deleted_at IS NULL
        ORDER BY is_default DESC, id LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, biz.State("payroll_template_missing",
			"給与ソフト向けの書き出しのひな型がまだありません。",
			"「給与ソフト連携」の設定で、ひな型を作ってから書き出してください（給与ソフトのサンプル CSV の見出しを読み込めます）。")
	}
	if err != nil {
		return nil, err
	}
	return s.PayrollTemplateByID(ctx, id)
}

type rowScanner interface{ Scan(dest ...any) error }

func scanPayrollTemplate(sc rowScanner) (*PayrollTemplate, error) {
	var t PayrollTemplate
	var headerRow, zero, isDefault int
	if err := sc.Scan(&t.ID, &t.Name, &t.Preset, &t.Origin, &t.Encoding, &t.Delimiter, &t.Newline, &headerRow,
		&t.TimeFormat, &t.DecimalPlaces, &t.DateFormat, &t.MonthFormat, &zero, &t.DayDecimals,
		&t.Note, &isDefault, &t.Version, &t.UpdatedAt); err != nil {
		return nil, err
	}
	t.HeaderRow, t.ZeroForBlank, t.IsDefault = headerRow != 0, zero != 0, isDefault != 0
	if p, ok := PayrollPreset(t.Preset); ok && t.Preset != "" {
		t.PresetName, t.Official = p.Name, true
		src := p.Source
		t.Source = &src
	}
	t.Columns = []PayrollColumn{}
	return &t, nil
}

func loadPayrollColumns(ctx context.Context, q store.Queryer, templateID int64) ([]PayrollColumn, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, position, header, item, unit, fixed_value, required, note
        FROM payroll_csv_column WHERE template_id = ? ORDER BY position`, templateID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PayrollColumn{}
	for rows.Next() {
		var c PayrollColumn
		var required int
		if err := rows.Scan(&c.ID, &c.Position, &c.Header, &c.Item, &c.Unit, &c.FixedValue, &required, &c.Note); err != nil {
			return nil, err
		}
		c.Required = required != 0
		c.ItemLabel = PayrollItemLabel(c.Item)
		out = append(out, c)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
