package server_test

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/seed"
	"gyomu/app/internal/testfixture"
)

// upload はファイルを添付として送る。
func (c *client) upload(ownerType string, ownerID int64, fileName string, content []byte) response {
	c.t.Helper()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("owner_type", ownerType)
	_ = mw.WriteField("owner_id", fmt.Sprintf("%d", ownerID))

	part, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		c.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		c.t.Fatal(err)
	}

	req, err := http.NewRequest("POST", c.ts.URL+"/api/attachments", &body)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", c.ts.URL)
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: raw}
}

// rawGet はヘッダも確認したい場合に使う。
func (c *client) rawGet(path string) *http.Response {
	c.t.Helper()
	req, err := http.NewRequest("GET", c.ts.URL+path, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Origin", c.ts.URL)
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	return resp
}

// enableEmployees は社員名簿モジュールを有効にして社員を 1 名作る。
func (h *harness) enableEmployees(t *testing.T) int64 {
	t.Helper()
	if _, err := modules.Enable(context.Background(), h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	return testfixture.Employee(t, h.db, "S001", "営業", "一郎", dept)
}

// ---------------------------------------------------------------------------
// 添付ファイル
// ---------------------------------------------------------------------------

func TestAttachmentUploadListDownloadDelete(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	empID := h.enableEmployees(t)

	// 中身を確かめるため、PDF の印のある中身にする
	content := []byte("%PDF-1.7\n% これは添付ファイルの中身です。\n")

	// 追加
	res := admin.upload("employee", empID, "契約書.pdf", content)
	if res.status != http.StatusCreated {
		t.Fatalf("添付できません: %d %s", res.status, res.errorMessage())
	}
	var created struct {
		ID           int64  `json:"id"`
		OriginalName string `json:"original_name"`
		SizeBytes    int64  `json:"size_bytes"`
	}
	res.decode(t, &created)
	if created.OriginalName != "契約書.pdf" {
		t.Errorf("ファイル名が保持されていません: %q", created.OriginalName)
	}
	if created.SizeBytes != int64(len(content)) {
		t.Errorf("大きさが想定と異なります: %d", created.SizeBytes)
	}

	// 一覧
	res = admin.do("GET", fmt.Sprintf("/api/attachments?owner_type=employee&owner_id=%d", empID), nil)
	if res.status != http.StatusOK {
		t.Fatalf("一覧を取得できません: %d", res.status)
	}
	var list struct {
		Items []struct {
			ID           int64  `json:"id"`
			OriginalName string `json:"original_name"`
		} `json:"items"`
		Total int `json:"total"`
	}
	res.decode(t, &list)
	if list.Total != 1 {
		t.Fatalf("一覧の件数が想定と異なります: %d", list.Total)
	}

	// ダウンロード
	resp := admin.rawGet(fmt.Sprintf("/api/attachments/%d/download", created.ID))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ダウンロードできません: %d", resp.StatusCode)
	}
	got, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(got, content) {
		t.Error("ダウンロードした内容が一致しません")
	}

	// 画面内で開かせず、必ず保存させること
	cd := resp.Header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") {
		t.Errorf("添付として返っていません: %q", cd)
	}
	if !strings.Contains(cd, "filename*=UTF-8''") {
		t.Errorf("日本語ファイル名の指定がありません: %q", cd)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("nosniff が付いていません")
	}

	// 削除（論理削除）
	res = admin.do("DELETE", fmt.Sprintf("/api/attachments/%d", created.ID), nil)
	if res.status != http.StatusOK {
		t.Fatalf("削除できません: %d %s", res.status, res.errorMessage())
	}
	res = admin.do("GET", fmt.Sprintf("/api/attachments?owner_type=employee&owner_id=%d", empID), nil)
	res.decode(t, &list)
	if list.Total != 0 {
		t.Errorf("削除後も一覧に残っています: %d", list.Total)
	}

	// 行は残っていること（誤操作からの復旧のため）
	var rows int
	if err := h.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM attachment WHERE id = ?`, created.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Error("添付の記録が物理削除されています")
	}
}

// 許可されていない形式は拒否すること。
func TestAttachmentRejectsDisallowedExtension(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	empID := h.enableEmployees(t)

	for _, name := range []string{"わるいファイル.exe", "script.js", "page.html", "noext"} {
		res := admin.upload("employee", empID, name, []byte("x"))
		if res.status == http.StatusCreated {
			t.Errorf("許可していない形式が登録できました: %s", name)
		}
	}
}

// 添付先の権限が無ければ添付できないこと。
func TestAttachmentRequiresOwnerPermission(t *testing.T) {
	h := newHarness(t)
	h.setup()
	empID := h.enableEmployees(t)

	dept := testfixture.Department(t, h.db, "DEV", "開発部", 0)
	viewer := h.userWithRole("viewer1", "viewer", dept)

	// 閲覧専用は追加できない
	res := viewer.upload("employee", empID, "メモ.txt", []byte("x"))
	if res.status != http.StatusForbidden {
		t.Errorf("閲覧専用が添付できてしまいました: %d %s", res.status, res.errorMessage())
	}
}

// 添付先の種別が未知なら拒否すること。
func TestAttachmentRejectsUnknownOwner(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	res := admin.upload("secret_table", 1, "メモ.txt", []byte("x"))
	if res.status == http.StatusCreated {
		t.Error("未知の添付先が受け入れられました")
	}
}

// ---------------------------------------------------------------------------
// CSV / Excel 出力
// ---------------------------------------------------------------------------

func TestExportEmployeesCSV(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	h.enableEmployees(t)

	resp := admin.rawGet("/api/employees/export?format=csv")
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("出力できません: %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)

	// Excel で開いたときに文字化けしないよう BOM を付ける
	if !bytes.HasPrefix(body, []byte{0xEF, 0xBB, 0xBF}) {
		t.Error("CSV に UTF-8 BOM が付いていません（Excel で文字化けします）")
	}
	text := string(body)
	if !strings.Contains(text, "社員番号") {
		t.Error("見出しが日本語で出力されていません")
	}
	if !strings.Contains(text, "営業") {
		t.Error("データが出力されていません")
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment;") {
		t.Error("ダウンロードとして返っていません")
	}
}

func TestExportEmployeesExcel(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	h.enableEmployees(t)

	resp := admin.rawGet("/api/employees/export?format=xlsx")
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("出力できません: %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)

	// xlsx は zip 形式
	if !bytes.HasPrefix(body, []byte("PK")) {
		t.Error("Excel ファイルとして出力されていません")
	}
	if len(body) < 1000 {
		t.Errorf("Excel ファイルが小さすぎます: %d バイト", len(body))
	}
}

// 出力にも部署スコープが効くこと。
//
// 画面では見えないデータが、出力からは漏れてしまう事故を防ぐ。
func TestExportRespectsDepartmentScope(t *testing.T) {
	h := newHarness(t)
	h.setup()

	if _, err := modules.Enable(context.Background(), h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	sales := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	dev := testfixture.Department(t, h.db, "DEV", "開発部", 0)
	testfixture.Employee(t, h.db, "S001", "営業", "一郎", sales)
	testfixture.Employee(t, h.db, "D001", "開発", "花子", dev)

	employee := h.userWithRole("sales1", "employee", sales)

	resp := employee.rawGet("/api/employees/export?format=csv")
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)

	if strings.Contains(text, "開発") && strings.Contains(text, "花子") {
		t.Error("自部署以外の社員が出力に含まれています")
	}
	if !strings.Contains(text, "営業") {
		t.Error("自部署の社員が出力に含まれていません")
	}
}

// 管理者限定項目は、権限が無ければ出力にも含まれないこと。
func TestExportHidesConfidentialFields(t *testing.T) {
	h := newHarness(t)
	h.setup()

	if _, err := modules.Enable(context.Background(), h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	empID := testfixture.Employee(t, h.db, "S001", "営業", "一郎", dept)
	if _, err := h.db.Write().ExecContext(context.Background(),
		`UPDATE employee SET emergency_contact_phone = '090-1111-2222' WHERE id = ?`, empID); err != nil {
		t.Fatal(err)
	}

	employee := h.userWithRole("sales1", "employee", dept)
	resp := employee.rawGet("/api/employees/export?format=csv")
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)

	if strings.Contains(string(body), "090-1111-2222") {
		t.Error("権限の無い利用者の出力に緊急連絡先が含まれています")
	}
	if strings.Contains(string(body), "緊急連絡先") {
		t.Error("権限の無い利用者の出力に管理者限定の列が含まれています")
	}
}

// ---------------------------------------------------------------------------
// 全データエクスポート
// ---------------------------------------------------------------------------

func TestExportAll(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	empID := h.enableEmployees(t)
	admin.upload("employee", empID, "資料.txt", []byte("添付の中身"))

	resp := admin.rawGet("/api/export/all")
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("全データを出力できません: %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !bytes.HasPrefix(body, []byte("PK")) {
		t.Fatal("zip 形式で出力されていません")
	}

	// 中身を確認する
	names := zipEntryNames(t, body)
	joined := strings.Join(names, "\n")

	for _, want := range []string{
		"はじめにお読みください.txt",
		"export-info.json",
		"データ/employee.csv",
		"データ/company.csv",
		"添付ファイル/",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("エクスポートに %s が含まれていません\n実際: %s", want, joined)
		}
	}

	// パスワードのハッシュが含まれていないこと
	content := readZipEntry(t, body, "データ/app_user.csv")
	if strings.Contains(content, "password_hash") || strings.Contains(content, "$argon2id$") {
		t.Error("エクスポートにパスワードのハッシュが含まれています")
	}
}

// 一般社員は全データを持ち出せないこと。
func TestExportAllRequiresPermission(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	employee := h.userWithRole("sales1", "employee", dept)

	res := employee.do("GET", "/api/export/all", nil)
	if res.status != http.StatusForbidden {
		t.Errorf("一般社員が全データを持ち出せてしまいました: %d", res.status)
	}
}

// ---------------------------------------------------------------------------
// お試し用データ
// ---------------------------------------------------------------------------

// デモデータは明示的に入れたときだけ投入されること。
func TestDemoDataOptIn(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	// 初期設定直後は入っていない
	res := admin.do("GET", "/api/demo", nil)
	var status struct {
		Seeded bool `json:"seeded"`
	}
	res.decode(t, &status)
	if status.Seeded {
		t.Fatal("何もしていないのにデモデータが入っています")
	}

	var empCount int
	if err := h.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM employee`).Scan(&empCount); err != nil {
		t.Fatal(err)
	}
	if empCount != 0 {
		t.Errorf("初期設定だけで社員が作られています: %d 件", empCount)
	}

	// 明示的に入れる
	res = admin.do("POST", "/api/demo", nil)
	if res.status != http.StatusCreated {
		t.Fatalf("デモデータを入れられません: %d %s", res.status, res.errorMessage())
	}
	var installed struct {
		Employees int      `json:"employees"`
		Accounts  []string `json:"accounts"`
	}
	res.decode(t, &installed)
	if installed.Employees == 0 {
		t.Error("デモ社員が作られていません")
	}

	// 二重投入は拒否される
	if r := admin.do("POST", "/api/demo", nil); r.status != http.StatusUnprocessableEntity {
		t.Errorf("デモデータを二重に入れられました: %d", r.status)
	}

	// デモ用アカウントでログインできる
	demo := h.login("demo-kacho", "demo-password-2026")
	if r := demo.do("GET", "/api/me", nil); r.status != http.StatusOK {
		t.Errorf("デモ用アカウントでログインできません: %d", r.status)
	}

	// 削除できる。ただし発行した帳票（確定した見積・納品・発行した請求書・返還請求書）と、
	// それに結びつくお客様・受注・入金は残る。残る間は「投入済み」のままで、
	// 入れ直しは断る（残った帳票と、入れ直した分が混ざらないようにするため）
	if r := admin.do("DELETE", "/api/demo", nil); r.status != http.StatusOK {
		t.Fatalf("デモデータを削除できません: %d %s", r.status, r.errorMessage())
	}
	var after struct {
		Seeded         bool                `json:"seeded"`
		Retained       seed.RetainedResult `json:"retained"`
		RetainedNotice string              `json:"retained_notice"`
	}
	admin.do("GET", "/api/demo", nil).decode(t, &after)
	if after.Retained.Documents() == 0 {
		t.Errorf("残った発行済みの帳票を知らせていません: %+v", after)
	}
	if after.RetainedNotice == "" {
		t.Error("残る帳票の説明が空です")
	}
	if !after.Seeded {
		t.Error("発行した帳票が残っているのに、投入済みでなくなっています")
	}
	if r := admin.do("POST", "/api/demo", nil); r.status != http.StatusUnprocessableEntity {
		t.Errorf("帳票が残っているのに入れ直せました: %d %s", r.status, r.errorMessage())
	}
}

// ---------------------------------------------------------------------------
// 承認ルートの作成・編集
// ---------------------------------------------------------------------------

func TestApprovalRouteCRUD(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	if _, err := modules.Enable(context.Background(), h.db, modules.Expense, true, nil); err != nil {
		t.Fatal(err)
	}
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	emp := testfixture.Employee(t, h.db, "S002", "承認", "花子", dept)
	approverID := testfixture.User(t, h.db, "app1", "承認花子", emp, "approver")

	// 承認者の候補を取得できること（ID を手入力させないため）
	res := admin.do("GET", "/api/approval-approvers", nil)
	if res.status != http.StatusOK {
		t.Fatalf("承認者の候補を取得できません: %d", res.status)
	}
	var options struct {
		Users []struct {
			ID         int64  `json:"id"`
			Name       string `json:"display_name"`
			CanApprove bool   `json:"can_approve"`
		} `json:"users"`
		Roles []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"roles"`
	}
	res.decode(t, &options)
	if len(options.Users) == 0 || len(options.Roles) == 0 {
		t.Fatal("承認者・役割の候補が空です")
	}
	foundApprover := false
	for _, u := range options.Users {
		if u.ID == approverID {
			foundApprover = true
			if !u.CanApprove {
				t.Error("承認権限を持つ人が can_approve=false になっています")
			}
		}
	}
	if !foundApprover {
		t.Error("承認者が候補に含まれていません")
	}

	// 作成
	res = admin.do("POST", "/api/approval-routes", map[string]any{
		"target_type":    "expense_request",
		"name":           "経費（少額）",
		"priority":       10,
		"condition_json": `{"all":[{"field":"amount","op":"<","value":50000}]}`,
		"steps": []map[string]any{
			{"approver_kind": "user", "approver_user_id": approverID, "name": "課長の承認"},
		},
	})
	if res.status != http.StatusCreated {
		t.Fatalf("承認ルートを作成できません: %d %s", res.status, res.errorMessage())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &created)

	// 編集（段階を 2 つに増やす）
	res = admin.do("PUT", fmt.Sprintf("/api/approval-routes/%d", created.ID), map[string]any{
		"target_type":    "expense_request",
		"name":           "経費（少額）改",
		"priority":       20,
		"condition_json": "",
		"is_active":      true,
		"version":        1,
		"steps": []map[string]any{
			{"approver_kind": "user", "approver_user_id": approverID, "name": "1次"},
			{"approver_kind": "manager", "name": "上長"},
		},
	})
	if res.status != http.StatusOK {
		t.Fatalf("承認ルートを編集できません: %d %s", res.status, res.errorMessage())
	}

	res = admin.do("GET", "/api/approval-routes", nil)
	var routes struct {
		Items []struct {
			ID    int64  `json:"id"`
			Name  string `json:"name"`
			Steps []struct {
				StepNo int    `json:"step_no"`
				Name   string `json:"name"`
			} `json:"steps"`
		} `json:"items"`
	}
	res.decode(t, &routes)
	if len(routes.Items) != 1 {
		t.Fatalf("ルートの件数が想定と異なります: %d", len(routes.Items))
	}
	if routes.Items[0].Name != "経費（少額）改" {
		t.Errorf("名前が更新されていません: %s", routes.Items[0].Name)
	}
	if len(routes.Items[0].Steps) != 2 {
		t.Fatalf("段階が更新されていません: %d", len(routes.Items[0].Steps))
	}
	// 段階番号は画面の並び順で振り直される
	if routes.Items[0].Steps[0].StepNo != 1 || routes.Items[0].Steps[1].StepNo != 2 {
		t.Error("段階番号が並び順どおりに振られていません")
	}

	// 古い版で編集すると競合になる
	r := admin.do("PUT", fmt.Sprintf("/api/approval-routes/%d", created.ID), map[string]any{
		"target_type": "expense_request", "name": "x", "priority": 1,
		"condition_json": "", "is_active": true, "version": 1,
		"steps": []map[string]any{{"approver_kind": "manager"}},
	})
	if r.status != http.StatusConflict {
		t.Errorf("更新競合を検知できませんでした: %d", r.status)
	}

	// 段階が無いルートは保存できない
	r = admin.do("POST", "/api/approval-routes", map[string]any{
		"target_type": "expense_request", "name": "段階なし", "priority": 1,
		"condition_json": "", "steps": []map[string]any{},
	})
	if r.status != http.StatusUnprocessableEntity {
		t.Errorf("段階の無いルートが保存できました: %d", r.status)
	}

	// 承認が必要な手続きの、最後の使っているルートは消せない（申請できなくなるため。承認を勝手に不要にもしない）
	r = admin.do("DELETE", fmt.Sprintf("/api/approval-routes/%d", created.ID), nil)
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.errorMessage(), "最後") {
		t.Fatalf("最後のルートを消せました（または理由が分かりません）: %d %s", r.status, r.errorMessage())
	}
	// 管理者が承認を不要にしてからなら消せる（承認の設定は、管理者が決めたまま）
	if r := admin.do("PATCH", "/api/approval-targets/expense_request", map[string]any{"enabled": false}); r.status != http.StatusOK {
		t.Fatalf("承認を不要にできません: %d %s", r.status, r.errorMessage())
	}
	if r := admin.do("DELETE", fmt.Sprintf("/api/approval-routes/%d", created.ID), nil); r.status != http.StatusOK {
		t.Fatalf("承認ルートを削除できません: %d %s", r.status, r.errorMessage())
	}
}

// 承認ルートを作れば、承認を「必要」にできること。
func TestApprovalTargetEnableRequiresRoute(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	// ルートが無い状態では有効にできない
	res := admin.do("PATCH", "/api/approval-targets/quote_confirm", map[string]any{"enabled": true})
	if res.status != http.StatusUnprocessableEntity {
		t.Fatalf("ルート無しで承認を必要にできました: %d", res.status)
	}
	if !strings.Contains(res.errorMessage(), "承認ルート") {
		t.Errorf("案内が分かりにくいです: %s", res.errorMessage())
	}

	// ルートを作れば有効にできる
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	emp := testfixture.Employee(t, h.db, "S002", "承認", "花子", dept)
	approverID := testfixture.User(t, h.db, "app1", "承認花子", emp, "approver")

	r := admin.do("POST", "/api/approval-routes", map[string]any{
		"target_type": "quote_confirm", "name": "見積の承認", "priority": 10,
		"condition_json": "",
		"steps": []map[string]any{
			{"approver_kind": approval.ApproverUser, "approver_user_id": approverID},
		},
	})
	if r.status != http.StatusCreated {
		t.Fatalf("ルートを作成できません: %d %s", r.status, r.errorMessage())
	}

	res = admin.do("PATCH", "/api/approval-targets/quote_confirm", map[string]any{"enabled": true})
	if res.status != http.StatusOK {
		t.Fatalf("ルートを作っても有効にできません: %d %s", res.status, res.errorMessage())
	}
}

// 承認が必要な設定なのに使える承認ルートが無い手続き（初期の設定の請求書取消など）は、承認設定の一覧とホームで知らせる。
// 承認を勝手に不要にはしない。最後の使っているルートは止めることも削除することもできない。
func TestApprovalTargetWithoutRouteIsReported(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if _, err := modules.Enable(context.Background(), h.db, modules.Invoice, true, nil); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	approverID := testfixture.User(t, h.db, "app1", "承認花子", testfixture.Employee(t, h.db, "S002", "承認", "花子", dept), "approver")
	staff := h.userWithRole("staff1", "employee", dept)

	type target struct {
		Code             string `json:"code"`
		Enabled          bool   `json:"enabled"`
		ActiveRouteCount int    `json:"active_route_count"`
		NeedsRoute       bool   `json:"needs_route"`
		ModuleEnabled    bool   `json:"module_enabled"`
	}
	invoiceCancel := func() target {
		t.Helper()
		var list struct {
			Items []target `json:"items"`
		}
		admin.do("GET", "/api/approval-targets", nil).decode(t, &list)
		for _, it := range list.Items {
			if it.Code == "invoice_cancel" {
				return it
			}
		}
		t.Fatal("請求書取消が、承認の対象の一覧にありません")
		return target{}
	}
	// 申請の画面の近くの案内に使う状態（だれでも読める。承認設定を変えられるかも返す）
	readiness := func(c *client) (needsRoute, canConfigure bool) {
		t.Helper()
		var d struct {
			Items []struct {
				Code       string `json:"code"`
				Required   bool   `json:"required"`
				NeedsRoute bool   `json:"needs_route"`
			} `json:"items"`
			CanConfigure bool `json:"can_configure"`
		}
		res := c.do("GET", "/api/approval-readiness", nil)
		if res.status != http.StatusOK {
			t.Fatalf("承認の準備の状態を読めません: %d %s", res.status, res.errorMessage())
		}
		res.decode(t, &d)
		for _, it := range d.Items {
			if it.Code == "invoice_cancel" {
				return it.NeedsRoute, d.CanConfigure
			}
		}
		t.Fatal("請求書取消が、承認の準備の状態にありません")
		return false, false
	}

	// 初期の設定: 請求書取消は承認が必要で、ルートが無い → 承認設定の一覧と、請求書の画面の近くの案内で知らせる（承認を不要には変えない）
	if it := invoiceCancel(); !it.Enabled || it.ActiveRouteCount != 0 || !it.NeedsRoute || !it.ModuleEnabled {
		t.Fatalf("ルートの無い請求書取消: %+v", it)
	}
	if needs, can := readiness(admin); !needs || !can {
		t.Errorf("承認設定を変えられる人への案内: 未設定 %v・設定できる %v", needs, can)
	}
	if needs, can := readiness(staff); !needs || can {
		t.Errorf("承認設定を変えられない人への案内: 未設定 %v・設定できる %v（未設定は知らせ、承認設定へは案内しない）", needs, can)
	}
	// ホームでは、まとめて知らせない（その手続きの画面の近くで知らせる）
	var home map[string]any
	admin.do("GET", "/api/dashboard", nil).decode(t, &home)
	if _, ok := home["approval_unrouted"]; ok {
		t.Error("ホームに、ルートの無い手続きをまとめて出しています")
	}

	// ルートを作ると、知らせは消える
	route := func() map[string]any {
		return map[string]any{
			"target_type": "invoice_cancel", "name": "請求書取消の承認", "priority": 10, "condition_json": "",
			"steps": []map[string]any{{"approver_kind": approval.ApproverUser, "approver_user_id": approverID}},
		}
	}
	res := admin.do("POST", "/api/approval-routes", route())
	if res.status != http.StatusCreated {
		t.Fatalf("ルートを作れません: %d %s", res.status, res.errorMessage())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &created)
	if it := invoiceCancel(); it.ActiveRouteCount != 1 || it.NeedsRoute {
		t.Errorf("ルートを作った後: %+v", it)
	}
	if needs, _ := readiness(staff); needs {
		t.Error("ルートを作った後も、承認する人が未設定と知らせます")
	}

	// 最後の使っているルートは止められない・削除できない（申請できなくなるため）。承認の設定もそのまま
	stop := route()
	stop["is_active"], stop["version"] = false, 1
	res = admin.do("PUT", fmt.Sprintf("/api/approval-routes/%d", created.ID), stop)
	if res.status != http.StatusUnprocessableEntity || !strings.Contains(res.errorMessage(), "最後") {
		t.Fatalf("最後のルートを止められました（または理由が分かりません）: %d %s", res.status, res.errorMessage())
	}
	if res := admin.do("DELETE", fmt.Sprintf("/api/approval-routes/%d", created.ID), nil); res.status != http.StatusUnprocessableEntity {
		t.Errorf("最後のルートを削除できました: %d", res.status)
	}
	if it := invoiceCancel(); !it.Enabled || it.ActiveRouteCount != 1 || it.NeedsRoute {
		t.Errorf("断った後の設定: %+v", it)
	}

	// 承認を不要にした手続きは、未設定と知らせない
	if res := admin.do("PATCH", "/api/approval-targets/invoice_cancel", map[string]any{"enabled": false}); res.status != http.StatusOK {
		t.Fatalf("承認を不要にできません: %d %s", res.status, res.errorMessage())
	}
	if needs, _ := readiness(staff); needs {
		t.Error("承認を不要にした手続きを、承認する人が未設定と知らせます")
	}
}

// ---------------------------------------------------------------------------
// 補助
// ---------------------------------------------------------------------------

func zipEntryNames(t *testing.T, data []byte) []string {
	t.Helper()
	zr, err := newZipReader(data)
	if err != nil {
		t.Fatalf("zip を開けません: %v", err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	return names
}

func readZipEntry(t *testing.T, data []byte, name string) string {
	t.Helper()
	zr, err := newZipReader(data)
	if err != nil {
		t.Fatalf("zip を開けません: %v", err)
	}
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()
		content, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	t.Fatalf("%s が見つかりません", name)
	return ""
}

// newZipReader はバイト列から zip を開く。
func newZipReader(data []byte) (*zip.Reader, error) {
	return zip.NewReader(bytes.NewReader(data), int64(len(data)))
}
