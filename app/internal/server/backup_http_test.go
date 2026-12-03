package server_test

// バックアップの口: 暗号化の決め（パスフレーズを答え・操作履歴・ファイルに出さない）・試しの復元・
// 真正性を確かめられないものの復元の確認・復元の準備の取り消し・ホームの注意。

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/backup"
)

func backupErrCode(res response) string {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(res.body, &env)
	return env.Error.Code
}

func newPassphrase(t *testing.T) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "pp-" + hex.EncodeToString(b)
}

type backupList struct {
	BackupDir      string `json:"backup_dir"`
	RestorePending bool   `json:"restore_pending"`
	Items          []struct {
		Name       string `json:"name"`
		State      string `json:"state"`
		Restorable bool   `json:"restorable"`
	} `json:"items"`
	Protection struct {
		Encrypt bool `json:"encrypt"`
		Ready   bool `json:"ready"`
	} `json:"protection"`
	Warnings []struct {
		Kind string `json:"kind"`
	} `json:"warnings"`
}

func TestBackupProtectionIsSavedWithoutEchoingPassphrase(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	pass := newPassphrase(t)

	res := admin.do("PUT", "/api/backups/protection", map[string]any{"encrypt": true, "passphrase": pass, "passphrase_confirm": pass + "x"})
	if res.status != http.StatusUnprocessableEntity {
		t.Fatalf("2 回が違うのに受け付けました: %d %s", res.status, res.errorMessage())
	}
	res = admin.do("PUT", "/api/backups/protection", map[string]any{"encrypt": true, "passphrase": pass, "passphrase_confirm": pass})
	if res.status != http.StatusOK {
		t.Fatalf("暗号化を決められません: %d %s", res.status, res.errorMessage())
	}
	if strings.Contains(string(res.body), pass) {
		t.Fatal("答えにパスフレーズが入っています")
	}
	var n int
	_ = h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE summary LIKE ? OR detail_json LIKE ?`, "%"+pass+"%", "%"+pass+"%").Scan(&n)
	if n != 0 {
		t.Fatal("操作履歴にパスフレーズが入っています")
	}
	if raw, err := os.ReadFile(backup.ProtectionPath(h.dataDir)); err != nil || strings.Contains(string(raw), pass) {
		t.Fatalf("決めのファイル: %v（パスフレーズを平文で書かないこと）", err)
	}

	// 手動のバックアップも、決めに従って暗号化する
	res = admin.do("POST", "/api/backups", map[string]any{"note": "手動"})
	if res.status != http.StatusCreated {
		t.Fatalf("バックアップを作れません: %d %s", res.status, res.errorMessage())
	}
	var a struct {
		Name      string `json:"name"`
		Encrypted bool   `json:"encrypted"`
		Format    string `json:"format"`
	}
	res.decode(t, &a)
	// いまの既定は世代の置き場（.gen）。前の形式なら .zip.enc
	if !a.Encrypted || (a.Format == "store" && !strings.HasSuffix(a.Name, ".gen")) || (a.Format != "store" && !strings.HasSuffix(a.Name, ".zip.enc")) {
		t.Errorf("決めに従って暗号化していません: %+v", a)
	}
	var list backupList
	admin.do("GET", "/api/backups", nil).decode(t, &list)
	if !list.Protection.Encrypt || !list.Protection.Ready {
		t.Errorf("暗号化の状態: %+v", list.Protection)
	}
	// 保存先のどのファイルにも、パスフレーズを書かない
	_ = filepath.WalkDir(list.BackupDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if raw, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(raw), pass) {
				t.Errorf("保存先のファイルにパスフレーズが入っています: %s", p)
			}
		}
		return nil
	})
}

// 試しの復元をするまで「復元できます」にしないこと。
func TestBackupTestRestoreMakesItRestorable(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	res := admin.do("POST", "/api/backups", map[string]any{"note": "手動"})
	if res.status != http.StatusCreated {
		t.Fatalf("バックアップを作れません: %d %s", res.status, res.errorMessage())
	}
	var a struct {
		Name string `json:"name"`
	}
	res.decode(t, &a)
	var list backupList
	admin.do("GET", "/api/backups", nil).decode(t, &list)
	if len(list.Items) != 1 || list.Items[0].Restorable || list.Items[0].State != "ok" {
		t.Fatalf("試す前の一覧: %+v", list.Items)
	}

	res = admin.do("POST", "/api/backups/"+a.Name+"/test-restore", map[string]any{})
	var tr struct {
		OK    bool     `json:"ok"`
		Steps []string `json:"steps"`
	}
	if res.status != http.StatusOK {
		t.Fatalf("試しの復元: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &tr)
	if !tr.OK || len(tr.Steps) == 0 {
		t.Fatalf("試しの復元の結果: %s", res.body)
	}
	admin.do("GET", "/api/backups", nil).decode(t, &list)
	if !list.Items[0].Restorable {
		t.Errorf("試したあとの一覧: %+v", list.Items)
	}
	var vr struct {
		OK         bool   `json:"ok"`
		Restorable bool   `json:"restorable"`
		Message    string `json:"message"`
	}
	admin.do("POST", "/api/backups/"+a.Name+"/verify", map[string]any{}).decode(t, &vr)
	if !vr.OK || !vr.Restorable || !strings.Contains(vr.Message, "記録と一致") {
		t.Errorf("確かめの結果: %+v", vr)
	}
}

// 真正性を確かめられないバックアップは、利用者が確かめたうえでだけ復元を準備し、準備は取り消せること。
func TestRestoreOfUnverifiableBackupNeedsConfirmation(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	res := admin.do("POST", "/api/backups", map[string]any{"note": "手動"})
	var a struct {
		Name string `json:"name"`
	}
	res.decode(t, &a)
	var list backupList
	admin.do("GET", "/api/backups", nil).decode(t, &list)

	// 別の PC で作ったもの（この PC の記録が無く、この PC の鍵でも確かめられない）の代わりに、この PC の記録と鍵を消す
	// （いまの既定の世代は、名前を変えて写すと内容の記録の名前と合わなくなるため、名前はそのまま）
	other := a.Name
	if _, err := h.db.Write().Exec(`DELETE FROM backup_archive`); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(backup.ProtectionPath(h.dataDir)); err != nil {
		t.Fatal(err)
	}

	res = admin.do("POST", "/api/backups/"+other+"/restore", map[string]any{})
	if res.status != http.StatusConflict || backupErrCode(res) != "backup_unverified" {
		t.Fatalf("確かめないまま復元を準備しました: %d %s", res.status, res.body)
	}
	res = admin.do("POST", "/api/backups/"+other+"/restore", map[string]any{"accept_unverified": true})
	if res.status != http.StatusOK {
		t.Fatalf("確かめたうえでの復元の準備: %d %s", res.status, res.errorMessage())
	}
	admin.do("GET", "/api/backups", nil).decode(t, &list)
	if !list.RestorePending {
		t.Fatal("復元の準備ができていません")
	}
	if res = admin.do("DELETE", "/api/backups/restore-pending", nil); res.status != http.StatusOK {
		t.Fatalf("準備の取り消し: %d %s", res.status, res.errorMessage())
	}
	admin.do("GET", "/api/backups", nil).decode(t, &list)
	if list.RestorePending {
		t.Error("取り消したのに準備が残っています")
	}
	if res = admin.do("DELETE", "/api/backups/restore-pending", nil); res.status != http.StatusConflict {
		t.Errorf("準備が無いときの取り消し: %d", res.status)
	}
}

// ホームに、バックアップの注意（業務データと同じディスク）を出すこと。
func TestDashboardShowsBackupWarnings(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	var d struct {
		Warnings []struct {
			Kind  string `json:"kind"`
			Title string `json:"title"`
		} `json:"backup_warnings"`
	}
	admin.do("GET", "/api/dashboard", nil).decode(t, &d)
	found := false
	for _, w := range d.Warnings {
		found = found || (w.Kind == "same_disk" && w.Title != "")
	}
	if !found {
		t.Errorf("同じディスクの注意がホームに出ません: %+v", d.Warnings)
	}
}
