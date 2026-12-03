package server_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/erase"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// jsonUnmarshal は、応答の本文を読む（試験の中の小さな道具）。
func jsonUnmarshal(raw []byte, v any) error { return json.Unmarshal(raw, v) }

// 会社のデータの全消去: 専用の権限・直前の再認証・会社名・確かめた計画が要る。予約のあいだは、ほかの操作を断る。
// 消すのは次の起動（DB を開く前）。消すのは、試験の一時フォルダの中の業務データの場所だけ。
func TestCompanyEraseNeedsPermissionReauthAndCompanyName(t *testing.T) {
	h, ls, loc := storageHarness(t)
	admin := h.login("admin", adminPassword)
	viewer := h.userWithRole("viewer1", "viewer", testfixture.Department(t, h.db, "EV", "閲覧部", 0))
	for rel, body := range map[string]string{"attachments/202609/a.bin": "a", "backups/gyomu-backup-1.zip": "zip", "shared-documents/1/v1.pdf": "v1"} {
		trashWriteFile(t, filepath.Join(loc.Root, filepath.FromSlash(rel)), body)
	}
	trashWriteFile(t, loc.Database, "db")

	// 初期では、管理者にも全消去の権限が無い
	if r := admin.do("GET", "/api/erase/plan", nil); r.status != http.StatusForbidden {
		t.Fatalf("初期の管理者が全消去の計画を見られました: %d", r.status)
	}
	if _, err := h.db.Write().Exec(`INSERT OR REPLACE INTO role_permission (role_id, permission, scope) SELECT id, ?, 'all' FROM role WHERE code = 'admin'`, rbac.PermCompanyErase); err != nil {
		t.Fatal(err)
	}
	if r := viewer.do("GET", "/api/erase/plan", nil); r.status != http.StatusForbidden {
		t.Errorf("見るだけの人が全消去の計画を見られました: %d", r.status)
	}
	var pl struct {
		CompanyName string     `json:"company_name"`
		Plan        erase.Plan `json:"plan"`
	}
	admin.do("GET", "/api/erase/plan", nil).decode(t, &pl)
	targets := map[string]bool{}
	for _, tg := range pl.Plan.Targets {
		targets[tg.Rel] = true
	}
	kept := map[string]bool{}
	for _, k := range pl.Plan.Kept {
		kept[k.Rel] = true
	}
	if !targets["attachments"] || !targets["database"] || !targets["shared-documents"] || targets["backups"] || !kept["backups"] || pl.CompanyName != trashCompany {
		t.Fatalf("全消去の計画: %+v", pl)
	}
	start := map[string]any{"confirm_text": trashCompany, "plan_hash": pl.Plan.Hash}
	if r := admin.do("POST", "/api/erase/start", start); r.status != http.StatusForbidden || errorCode(t, r) != "reauth_required" {
		t.Fatalf("再認証なしで予約しようとしました: %d %s", r.status, r.body)
	}
	if r := admin.do("POST", "/api/auth/reauth", map[string]any{"password": adminPassword}); r.status != http.StatusOK {
		t.Fatalf("再認証できません: %d", r.status)
	}
	if r := admin.do("POST", "/api/erase/start", map[string]any{"confirm_text": "テスト", "plan_hash": pl.Plan.Hash}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("会社名が違うのに予約しようとしました: %d", r.status)
	}
	if r := admin.do("POST", "/api/erase/start", map[string]any{"confirm_text": trashCompany, "plan_hash": "0000"}); r.status != http.StatusConflict || errorCode(t, r) != "erase_plan_changed" {
		t.Errorf("確かめた計画と違うのに予約しようとしました: %d %s", r.status, r.body)
	}
	if r := admin.do("POST", "/api/erase/start", start); r.status != http.StatusOK {
		t.Fatalf("予約できません: %d %s", r.status, r.errorMessage())
	}
	// 予約しただけで、まだ消していない。手順の記録は、業務データの場所の外
	if _, err := os.Stat(loc.Database); err != nil {
		t.Fatalf("予約しただけで消えました: %v", err)
	}
	if j, err := erase.Pending(ls.ControlDir); err != nil || j == nil || j.RequestedBy != "admin" {
		t.Fatalf("手順の記録: %+v %v", j, err)
	}
	if datalocation.Within(erase.JournalPath(ls.ControlDir), loc.Root) {
		t.Error("手順の記録が、業務データの場所の中にあります")
	}
	// 予約のあいだは、ほかの操作を断る（ログイン・起動時の状態・全消去の状態と取りやめのほか）
	if r := admin.do("GET", "/api/dashboard", nil); r.status != http.StatusServiceUnavailable || errorCode(t, r) != "erase_scheduled" {
		t.Errorf("予約のあいだに、ほかの操作ができました: %d %s", r.status, r.body)
	}
	var boot struct {
		EraseScheduled bool `json:"erase_scheduled"`
	}
	admin.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	var status struct {
		Scheduled bool `json:"scheduled"`
	}
	admin.do("GET", "/api/erase", nil).decode(t, &status)
	if !boot.EraseScheduled || !status.Scheduled {
		t.Errorf("予約の状態: 起動時 %v・全消去の画面 %v", boot.EraseScheduled, status.Scheduled)
	}
	// 取りやめると、いつもどおり使える
	if r := admin.do("DELETE", "/api/erase", nil); r.status != http.StatusOK {
		t.Fatalf("取りやめられません: %d %s", r.status, r.errorMessage())
	}
	if r := admin.do("GET", "/api/dashboard", nil); r.status != http.StatusOK {
		t.Errorf("取りやめたのに、ほかの操作ができません: %d", r.status)
	}
	if j, _ := erase.Pending(ls.ControlDir); j != nil {
		t.Error("取りやめたのに、手順の記録が残っています")
	}

	// もう一度予約して、次の起動（DB を開く前）の段階で消す
	admin.do("GET", "/api/erase/plan", nil).decode(t, &pl)
	start["plan_hash"] = pl.Plan.Hash
	if r := admin.do("POST", "/api/erase/start", start); r.status != http.StatusOK {
		t.Fatalf("予約できません: %d %s", r.status, r.errorMessage())
	}
	res, err := erase.Execute(erase.ExecOptions{Store: ls, Env: erase.DefaultEnv()})
	if err != nil {
		t.Fatalf("起動の段階で消せません: %v", err)
	}
	for _, rel := range []string{"attachments", "database", "shared-documents"} {
		if _, err := os.Stat(filepath.Join(loc.Root, rel)); err == nil {
			t.Errorf("%s が残っています", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(loc.Root, "backups", "gyomu-backup-1.zip")); err != nil {
		t.Errorf("バックアップを消しました: %v", err)
	}
	if p, _ := ls.ReadPointer(); p != nil {
		t.Error("保存場所の記録が残っています（次の起動が、はじめての起動になりません）")
	}
	if len(res.Erased) == 0 {
		t.Errorf("結果: %+v", res)
	}
	var n int
	_ = h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'company_erase'`).Scan(&n)
	if n != 3 {
		t.Errorf("全消去の操作履歴: %d 件（予約・取りやめ・予約の 3 件のはず）", n)
	}
}

// 全消去のあとの、はじめての起動の画面に、結果（消したもの・バックアップの場所）を出し、確かめたら片付ける。
func TestFirstRunShowsTheEraseResult(t *testing.T) {
	e := newSetupEnv(t)
	res := erase.Result{Root: `C:\data`, Message: "会社のデータを消しました。", Erased: []erase.Target{{Rel: "database"}},
		BackupDirs: []string{`E:\backups`}}
	raw, _ := json.Marshal(res)
	trashWriteFile(t, filepath.Join(e.ls.ControlDir, "erase-result.json"), string(raw))
	var boot struct {
		EraseResult *erase.Result `json:"erase_result"`
	}
	e.c.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	if boot.EraseResult == nil || len(boot.EraseResult.BackupDirs) != 1 {
		t.Fatalf("はじめての起動の画面の結果: %+v", boot.EraseResult)
	}
	if r := e.c.do("POST", "/api/storage/erase-result/dismiss", nil); r.status != http.StatusOK {
		t.Fatalf("結果を片付けられません: %d %s", r.status, r.errorMessage())
	}
	boot.EraseResult = nil
	e.c.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	if boot.EraseResult != nil {
		t.Error("確かめた結果が、また出ます")
	}
}
