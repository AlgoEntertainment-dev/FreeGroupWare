package integrations

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gyomu/app/internal/attendance"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// fakePayroll は、締めた月の勤怠を返すまねの口（試験用）。
type fakePayroll struct {
	export *attendance.PayrollExport
}

func (f *fakePayroll) PayrollMonths(context.Context, rbac.Visibility, string, []int64) (*attendance.PayrollExport, error) {
	return f.export, nil
}

func period() attendance.Period {
	return attendance.Period{Label: "2026-08", From: "2026-08-01", To: "2026-08-31"}
}

func closedMonth(id int64, no, name string) attendance.PayrollMonth {
	return attendance.PayrollMonth{
		Employee: attendance.EmployeeRef{ID: id, EmployeeNo: no, Name: name, Department: "営業部"},
		Period:   period(), Title: "2026年8月", Status: "closed", StatusLabel: "締め済み",
		Exportable: true, Calculated: true, ClosedAt: "2026-09-01T00:00:00Z", CloseCount: 1,
		ScheduledDays: 21, WorkDays: 20, ScheduledWorkDays: 20, ScheduledMinutes: 9600,
		WorkMinutes: 10200, WithinScheduledMinutes: 9600, WithinLegalOverMinutes: 120,
		OverMinutes: 480, NightMinutes: 60, LegalHolidayMinutes: 0, HolidayMinutes: 0,
		LateMinutes: 15, EarlyMinutes: 0, LateDays: 1, AbsentDays: 0,
		PaidLeaveDaysMilli: 1000, DeductionMinutes: 15,
	}
}

func openMonth(id int64, no, name string) attendance.PayrollMonth {
	m := closedMonth(id, no, name)
	m.Status, m.StatusLabel, m.Exportable = "open", "未締め", false
	m.Reason = "2026年8月 はまだ締めていません。"
	return m
}

type env struct {
	db     *store.DB
	svc    *Service
	src    *fakePayroll
	userID int64
}

func newEnv(t *testing.T, rows ...attendance.PayrollMonth) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "試験株式会社")
	// closedMonth・openMonth が使う社員（書き出しの履歴が社員を指すため、実際に作っておく）
	if id := testfixture.Employee(t, db, "E001", "山田", "太郎", 0); id != 1 {
		t.Fatalf("社員 E001 の番号が %d です（1 のはず）", id)
	}
	if id := testfixture.Employee(t, db, "E002", "鈴木", "花子", 0); id != 2 {
		t.Fatalf("社員 E002 の番号が %d です（2 のはず）", id)
	}
	userID := testfixture.User(t, db, "admin", "管理者", 0, "admin")
	src := &fakePayroll{export: &attendance.PayrollExport{Period: period(), Title: "2026年8月",
		Rows: rows, Disclaimer: attendance.Disclaimer}}
	return &env{db: db, svc: NewService(db, src), src: src, userID: userID}
}

func (e *env) actor() biz.Actor { return biz.Actor{UserID: e.userID, LoginID: "admin"} }

func genericTemplate(t *testing.T, e *env) int64 {
	t.Helper()
	p, _ := PayrollPreset("")
	id, err := e.svc.SavePayrollTemplate(context.Background(), FromPreset(p, "試験用"), e.actor())
	if err != nil {
		t.Fatalf("ひな型を保存できません: %v", err)
	}
	return id
}

// 締めた月だけを書き出し、締めていない人は理由つきで「出せない人」に並べる。
func TestExportPayrollOnlyClosedMonths(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"), openMonth(2, "E002", "鈴木 花子"))
	id := genericTemplate(t, e)

	pv, err := e.svc.PreviewPayroll(ctx, rbac.Visibility{All: true}, PayrollExportInput{Period: "2026-08", TemplateID: id})
	if err != nil {
		t.Fatal(err)
	}
	if pv.Totals.Rows != 1 || pv.Totals.Blocked != 1 {
		t.Errorf("件数が違います: 出せる %d・出せない %d", pv.Totals.Rows, pv.Totals.Blocked)
	}
	if pv.Totals.WorkMinutes != 10200 || pv.Totals.OverMinutes != 480 {
		t.Errorf("合計が違います: %+v", pv.Totals)
	}
	blocked := pv.Rows[1]
	if blocked.Exportable || !strings.Contains(blocked.Reason, "締めていません") {
		t.Errorf("締めていない人の理由が出ていません: %+v", blocked)
	}

	file, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true}, PayrollExportInput{Period: "2026-08", TemplateID: id}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	body := string(file.Content)
	if !strings.Contains(body, "E001") {
		t.Errorf("締めた人が入っていません: %q", body)
	}
	if strings.Contains(body, "E002") {
		t.Errorf("締めていない人を書き出しました: %q", body)
	}
	if file.Record.RowCount != 1 {
		t.Errorf("履歴の件数が違います: %d", file.Record.RowCount)
	}
}

// 誰も締めていなければ、書き出しを断る。
func TestExportPayrollRefusesWhenNothingClosed(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, openMonth(2, "E002", "鈴木 花子"))
	id := genericTemplate(t, e)
	_, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true}, PayrollExportInput{Period: "2026-08", TemplateID: id}, e.actor())
	if !biz.IsCode(err, "payroll_not_closed") {
		t.Fatalf("締めていない月の書き出しを断りませんでした: %v", err)
	}
}

// 同じ締め期間の再出力: 中身が同じなら changed = false、締め直しで変わっていれば true。
func TestReexportDetectsChange(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"))
	id := genericTemplate(t, e)
	in := PayrollExportInput{Period: "2026-08", TemplateID: id}

	first, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true}, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	same, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true}, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if same.Record.ReexportOf == nil || *same.Record.ReexportOf != first.Record.ID {
		t.Errorf("前の書き出しを指していません: %+v", same.Record)
	}
	if same.Record.Changed {
		t.Error("中身が同じなのに「変わった」としています")
	}

	// 締め直しで残業が増えた
	m := closedMonth(1, "E001", "山田 太郎")
	m.OverMinutes, m.CloseCount, m.PayrollResendNeeded = 600, 2, true
	e.src.export.Rows = []attendance.PayrollMonth{m}

	pv, err := e.svc.PreviewPayroll(ctx, rbac.Visibility{All: true}, in)
	if err != nil {
		t.Fatal(err)
	}
	if !pv.Rows[0].Changed {
		t.Error("締め直しの差を見つけられていません")
	}
	if !pv.Rows[0].ResendNeeded {
		t.Error("「渡し直しが必要」を引き継いでいません")
	}
	third, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true}, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if !third.Record.Changed {
		t.Error("再出力で中身が変わったことを残していません")
	}

	hist, err := e.svc.PayrollExports(ctx, "2026-08", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 {
		t.Errorf("履歴が %d 件です（3 件のはず）", len(hist))
	}
}

// Shift_JIS で表せない文字があるときは、書き出さずに止め、画面の確認にも出す。
func TestExportPayrollRefusesUnencodableName(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "𠮷田 花子"))
	p, _ := PayrollPreset("")
	in := FromPreset(p, "SJIS")
	in.Encoding = EncodingSJIS
	id, err := e.svc.SavePayrollTemplate(ctx, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	pv, err := e.svc.PreviewPayroll(ctx, rbac.Visibility{All: true}, PayrollExportInput{Period: "2026-08", TemplateID: id})
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.EncodeProblems) == 0 {
		t.Fatal("確認の画面に、表せない文字を出していません")
	}
	_, err = e.svc.ExportPayroll(ctx, rbac.Visibility{All: true},
		PayrollExportInput{Period: "2026-08", TemplateID: id}, e.actor())
	if !errors.Is(err, ErrUnencodable) {
		t.Fatalf("表せない文字があるのに書き出しました: %v", err)
	}
	// 文字コードをその場で UTF-8 に変えれば書き出せる
	if _, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true},
		PayrollExportInput{Period: "2026-08", TemplateID: id, Encoding: EncodingUTF8BOM}, e.actor()); err != nil {
		t.Fatalf("UTF-8 でも書き出せません: %v", err)
	}
}

// 時間の単位（hh:mm・小数・分）を、ひな型と列で変えられる。
func TestPayrollTimeUnits(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"))
	in := PayrollTemplateInput{
		Name: "単位の試験", Encoding: EncodingUTF8, Delimiter: DelimiterComma, Newline: NewlineLF,
		HeaderRow: true, TimeFormat: TimeHHMM, DecimalPlaces: 2, DateFormat: DateSlash,
		MonthFormat: MonthSlash, DayDecimals: 1,
		Columns: []PayrollColumnInput{
			{Header: "コード", Item: "employee_no"},
			{Header: "実労働（既定）", Item: "work_minutes"},
			{Header: "実労働（分）", Item: "work_minutes", Unit: TimeMinutes},
			{Header: "実労働（小数）", Item: "work_minutes", Unit: TimeDecimal},
			{Header: "有給", Item: "paid_leave_days"},
			{Header: "版", Item: ItemFixed, FixedValue: "2"},
			{Header: "空の列", Item: ItemBlank},
		},
	}
	id, err := e.svc.SavePayrollTemplate(ctx, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	file, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true},
		PayrollExportInput{Period: "2026-08", TemplateID: id}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(file.Content), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("行数が違います: %q", lines)
	}
	got := strings.Split(lines[1], ",")
	want := []string{"E001", "170:00", "10200", "170.00", "1.0", "2", ""}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d 列目: %q ではなく %q（%q）", i+1, want[i], got[i], lines[1])
		}
	}
}

// freee 人事労務のひな型は、分・0 埋め・YYYY/MM/DD で出る（公開ページで確かめた決まり）。
func TestFreeeHRPresetShape(t *testing.T) {
	ctx := context.Background()
	m := closedMonth(1, "E001", "山田 太郎")
	m.OverMinutes, m.NightMinutes, m.AbsentDays = 0, 0, 0
	e := newEnv(t, m)
	p, ok := PayrollPreset(PresetFreeeHR)
	if !ok {
		t.Fatal("freee 人事労務のひな型がありません")
	}
	if !strings.Contains(p.Source.URL, "support.freee.co.jp") || p.Source.ConfirmedOn == "" {
		t.Errorf("出どころが書かれていません: %+v", p.Source)
	}
	id, err := e.svc.SavePayrollTemplate(ctx, FromPreset(p, ""), e.actor())
	if err != nil {
		t.Fatal(err)
	}
	file, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true},
		PayrollExportInput{Period: "2026-08", TemplateID: id, Encoding: EncodingUTF8}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(file.Content), "\r\n"), "\r\n")
	headers := strings.Split(lines[0], ",")
	cells := strings.Split(lines[1], ",")
	col := func(name string) string {
		for i, h := range headers {
			if h == name && i < len(cells) {
				return cells[i]
			}
		}
		t.Fatalf("列「%s」がありません: %q", name, headers)
		return ""
	}
	if col("従業員番号") != "E001" {
		t.Errorf("従業員番号: %q", col("従業員番号"))
	}
	if col("総労働時間（分）") != "10200" {
		t.Errorf("時間が分になっていません: %q", col("総労働時間（分）"))
	}
	// 実績が無いときは空欄ではなく 0
	if col("時間外労働時間（分）") != "0" {
		t.Errorf("実績なしを 0 にしていません: %q", col("時間外労働時間（分）"))
	}
	if col("集計開始日") != "2026/08/01" {
		t.Errorf("日付の書き方: %q", col("集計開始日"))
	}
	if col("有休取得日数") != "1.0" {
		t.Errorf("有休の日数: %q", col("有休取得日数"))
	}
	// 裁量労働制だけの列は空で出す（推測で埋めない）
	if col("みなし外の時間外労働時間（分）") != "" {
		t.Errorf("使わない列を埋めています: %q", col("みなし外の時間外労働時間（分）"))
	}
}

// 見出しの読み込みからひな型を作れる（名前つきのひな型を作らないソフト向け）。
func TestTemplateFromSampleHeaders(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, closedMonth(1, "E001", "山田 太郎"))
	sample := "Version,従業員識別子,従業員番号,,,,,,,所定労働時間,時間外労働時間\n"
	d, err := ReadHeaderRow([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	in := FromHeaders(d, "MF クラウド給与（自社）")
	// 空の見出しは使えないため、埋めてもらう
	for i := range in.Columns {
		if in.Columns[i].Header == "" {
			in.Columns[i].Header = "予備" + string(rune('A'+i))
		}
	}
	in.Columns[0].Item, in.Columns[0].FixedValue = ItemFixed, "2"
	id, err := e.svc.SavePayrollTemplate(ctx, in, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := e.svc.PayrollTemplateByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Official {
		t.Error("見出しの読み込みで作ったひな型を「公式」としています")
	}
	if tpl.Origin != "header_import" {
		t.Errorf("出どころ: %q", tpl.Origin)
	}
	if tpl.Columns[2].Item != "employee_no" {
		t.Errorf("従業員番号を割り当てられていません: %+v", tpl.Columns[2])
	}
	file, err := e.svc.ExportPayroll(ctx, rbac.Visibility{All: true},
		PayrollExportInput{Period: "2026-08", TemplateID: id, Encoding: EncodingUTF8}, e.actor())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(file.Content), "2,,E001") {
		t.Errorf("Version と従業員番号の並びが違います: %q", string(file.Content))
	}
}

// 同じ見出しを 2 つ入れたひな型は断る（給与ソフトは見出しで項目を見分けるため）。
func TestTemplateRefusesDuplicateHeaders(t *testing.T) {
	e := newEnv(t)
	in := PayrollTemplateInput{Name: "重なり", Encoding: EncodingUTF8, Delimiter: DelimiterComma,
		Newline: NewlineLF, HeaderRow: true, TimeFormat: TimeHHMM, DateFormat: DateSlash,
		MonthFormat: MonthSlash, DayDecimals: 1,
		Columns: []PayrollColumnInput{{Header: "同じ", Item: "employee_no"}, {Header: "同じ", Item: "employee_name"}}}
	_, err := e.svc.SavePayrollTemplate(context.Background(), in, e.actor())
	var ve *biz.ValidationError
	if !errors.As(err, &ve) || ve.Fields["columns.1.header"] == "" {
		t.Fatalf("重なった見出しを断りませんでした: %v", err)
	}
}
