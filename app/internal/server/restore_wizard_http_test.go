package server_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 同じ PC での復元の案内の、画面の口を HTTP で確かめる。置く・比べる・起動を確かめる・通らなければ戻すは、
// 親機のアプリを起動し直したとき（restore_verify_http_test.go で、起動し直しを模して確かめる）。

type wizardState struct {
	Phase string `json:"phase"`
	Steps []struct {
		No     int    `json:"no"`
		Key    string `json:"key"`
		Label  string `json:"label"`
		State  string `json:"state"`
		Detail string `json:"detail"`
	} `json:"steps"`
	Pending   json.RawMessage `json:"pending"`
	WriteStop *struct {
		Archive string `json:"archive"`
	} `json:"write_stop"`
	LastRestore *struct {
		OK         bool   `json:"ok"`
		RolledBack bool   `json:"rolled_back"`
		FailedStep string `json:"failed_step"`
	} `json:"last_restore"`
}

func (w wizardState) states() string {
	out := make([]string, 0, len(w.Steps))
	for _, s := range w.Steps {
		out = append(out, s.State)
	}
	return strings.Join(out, ",")
}

func (w wizardState) pending() bool { return len(w.Pending) > 0 && string(w.Pending) != "null" }

func getWizard(t *testing.T, c requester) wizardState {
	t.Helper()
	res := c.do("GET", "/api/restore-wizard", nil)
	if res.status != http.StatusOK {
		t.Fatalf("復元の案内の状態を読めません: %d %s", res.status, res.errorMessage())
	}
	var w wizardState
	res.decode(t, &w)
	return w
}

// 戻す時点を選ぶ → 中身と確かめの結果を見る → 確認と直前の再認証のうえで準備（登録・変更を止め、いまの状態を保存し、確かめる）→
// 準備のあいだは登録・変更を断り（見ること・検索はできる）、二重の準備は断る。取り消せば、いまのデータのまま、いつもどおり使える。
func TestRestoreWizardPrepareStopsWritesAndCancelResumes(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	if res := admin.do("POST", "/api/departments", map[string]any{"code": "D1", "name": "営業部"}); res.status != http.StatusCreated {
		t.Fatalf("部署を作れません: %d %s", res.status, res.errorMessage())
	}
	name := mustCreateBackup(t, admin, "戻す時点")

	if w := getWizard(t, admin); w.Phase != "idle" || len(w.Steps) != 10 || w.states() != "current,todo,todo,todo,todo,todo,todo,todo,todo,todo" {
		t.Fatalf("まだ始めていない: %s %s", w.Phase, w.states())
	}

	res := admin.do("POST", "/api/restore-wizard/inspect", map[string]any{"name": name})
	if res.status != http.StatusOK {
		t.Fatalf("中身を見られません: %d %s", res.status, res.errorMessage())
	}
	var contents struct {
		Name      string `json:"name"`
		OK        bool   `json:"ok"`
		SizeBytes int64  `json:"size_bytes"`
		Groups    []struct {
			Key  string `json:"key"`
			Rows int64  `json:"rows"`
		} `json:"groups"`
	}
	res.decode(t, &contents)
	groups := map[string]int64{}
	for _, g := range contents.Groups {
		groups[g.Key] = g.Rows
	}
	if !contents.OK || contents.Name != name || contents.SizeBytes <= 0 || groups["company"] < 2 || groups["users"] < 1 {
		t.Errorf("中身・大きさ・確かめの結果: %s", res.body)
	}

	prepare := func(body map[string]any) response { return admin.do("POST", "/api/restore-wizard/prepare", body) }
	if res := prepare(map[string]any{"name": name}); res.status != http.StatusBadRequest {
		t.Errorf("確認の無い準備: %d %s", res.status, res.body)
	}
	if res := prepare(map[string]any{"name": name, "confirm": true}); res.status != http.StatusForbidden || errorCode(t, res) != "reauth_required" {
		t.Errorf("再認証していない準備: %d %s", res.status, res.body)
	}
	freshAuth(t, admin, adminPassword)
	res = prepare(map[string]any{"name": name, "confirm": true})
	if res.status != http.StatusOK {
		t.Fatalf("戻す準備ができません: %d %s", res.status, res.errorMessage())
	}
	var prep struct {
		OK           bool   `json:"ok"`
		SafetyBackup string `json:"safety_backup"`
		Phase        string `json:"phase"`
		Steps        []struct {
			Key string `json:"key"`
		} `json:"steps"`
	}
	res.decode(t, &prep)
	var done []string
	for _, s := range prep.Steps {
		done = append(done, s.Key)
	}
	for _, k := range []string{"verify", "stop_writes", "test_restore", "safety_backup", "hashes", "scan", "db_integrity"} {
		if !strings.Contains(strings.Join(done, ","), k) {
			t.Errorf("準備で済ませた手順に %s がありません: %v", k, done)
		}
	}
	if !prep.OK || prep.SafetyBackup == "" || prep.Phase != "prepared" {
		t.Errorf("準備の結果: %s", res.body)
	}

	w := getWizard(t, admin)
	if w.Phase != "prepared" || w.states() != "done,done,done,done,done,current,todo,todo,todo,todo" || w.WriteStop == nil || !w.pending() {
		t.Errorf("準備ができた: %s %s", w.Phase, w.states())
	}
	var boot struct {
		RestorePending *struct {
			Archive string `json:"archive"`
		} `json:"restore_pending"`
	}
	admin.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	if boot.RestorePending == nil || boot.RestorePending.Archive != name {
		t.Errorf("画面の上の案内: %+v", boot.RestorePending)
	}
	if res := admin.do("POST", "/api/departments", map[string]any{"code": "D2", "name": "開発部"}); res.status != http.StatusServiceUnavailable ||
		errorCode(t, res) != "restore_pending" {
		t.Errorf("準備のあいだの登録: %d %s", res.status, res.body)
	}
	if res := admin.do("GET", "/api/departments", nil); res.status != http.StatusOK {
		t.Errorf("準備のあいだの参照: %d %s", res.status, res.body)
	}
	freshAuth(t, admin, adminPassword)
	if res := prepare(map[string]any{"name": name, "confirm": true}); res.status != http.StatusConflict || errorCode(t, res) != "restore_already_prepared" {
		t.Errorf("二重の準備: %d %s", res.status, res.body)
	}

	if res := admin.do("POST", "/api/restore-wizard/cancel", map[string]any{}); res.status != http.StatusOK {
		t.Fatalf("準備を取り消せません: %d %s", res.status, res.errorMessage())
	}
	if w := getWizard(t, admin); w.Phase != "idle" || w.WriteStop != nil || w.pending() {
		t.Errorf("取り消したあと: %s %s", w.Phase, w.states())
	}
	if res := admin.do("POST", "/api/departments", map[string]any{"code": "D2", "name": "開発部"}); res.status != http.StatusCreated {
		t.Errorf("取り消したあとの登録: %d %s", res.status, res.body)
	}
}

// blobFiles は、世代の置き場の塊のファイル。
func blobFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	if err != nil || len(out) == 0 {
		t.Fatalf("塊が見つかりません（%s）: %v", dir, err)
	}
	return out
}

// 中身の壊れた塊（大きさは同じ）・足りない塊・書き終えた印の無い世代からは戻さない。どれでも、いまのデータには触らず、
// 準備を残さず、登録・変更を止めたままにせず、いまの状態の保存（復元の前の自動退避）も作らない。
func TestRestoreWizardRefusesIncompleteOrCorruptChains(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	attach := filepath.Join(h.dataDir, "data", "attachments", "2026", "09")
	if err := os.MkdirAll(attach, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attach, "見積.txt"), []byte(strings.Repeat("見積の中身。", 2000)), 0o600); err != nil {
		t.Fatal(err)
	}
	name := mustCreateBackup(t, admin, "壊す世代")
	store := filepath.Join(h.backupDir, "gyomu-store")
	gens := len(genNames(t, h.backupDir))
	codes := 0
	refused := func(what string) {
		t.Helper()
		freshAuth(t, admin, adminPassword)
		res := admin.do("POST", "/api/restore-wizard/prepare", map[string]any{"name": name, "confirm": true, "accept_unverified": true})
		if res.status < 400 {
			t.Errorf("%s: 戻す準備をしてしまいました: %d %s", what, res.status, res.body)
		}
		if w := getWizard(t, admin); w.Phase != "idle" || w.WriteStop != nil || w.pending() {
			t.Errorf("%s: 断ったあとの状態: %s %s", what, w.Phase, w.states())
		}
		if n := len(genNames(t, h.backupDir)); n != gens {
			t.Errorf("%s: 断ったのに、いまの状態を保存しました（世代 %d → %d）", what, gens, n)
		}
		codes++
		if res := admin.do("POST", "/api/departments", map[string]any{"code": fmt.Sprintf("R%d", codes), "name": "断ったあとの部署"}); res.status != http.StatusCreated {
			t.Errorf("%s: 断ったあとに登録できません: %d %s", what, res.status, res.body)
		}
	}
	inspectOK := func() (bool, string) {
		t.Helper()
		res := admin.do("POST", "/api/restore-wizard/inspect", map[string]any{"name": name})
		if res.status != http.StatusOK {
			return false, string(res.body)
		}
		var v struct {
			OK       bool     `json:"ok"`
			Problems []string `json:"problems"`
		}
		res.decode(t, &v)
		return v.OK, strings.Join(v.Problems, " ")
	}

	// 1) 中身の壊れた塊（大きさは同じ）: 速い確かめでは見つからないが、準備で、すべての塊の中身の SHA-256 を確かめて断る
	blobs := blobFiles(t, filepath.Join(store, "blobs"))
	target := blobs[len(blobs)-1]
	orig, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	broken := append([]byte(nil), orig...)
	broken[len(broken)/2] ^= 0xFF
	if err := os.WriteFile(target, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, why := inspectOK(); !ok {
		t.Logf("速い確かめでも見つかりました: %s", why)
	}
	refused("中身の壊れた塊")
	if err := os.WriteFile(target, orig, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2) 足りない塊: 中身を見る段階で問題を示し、準備も断る
	aside := target + ".aside"
	if err := os.Rename(target, aside); err != nil {
		t.Fatal(err)
	}
	if ok, why := inspectOK(); ok || why == "" {
		t.Errorf("足りない塊を中身の確かめで示しません: %v %s", ok, why)
	}
	refused("足りない塊")
	if err := os.Rename(aside, target); err != nil {
		t.Fatal(err)
	}

	// 3) 書き終えた印（COMMIT.json）の無い世代（書いている途中で止まったもの）
	dirs, _ := filepath.Glob(filepath.Join(store, "*", name))
	if len(dirs) != 1 {
		t.Fatalf("世代のフォルダ: %v", dirs)
	}
	if err := os.Remove(filepath.Join(dirs[0], "COMMIT.json")); err != nil {
		t.Fatal(err)
	}
	if ok, _ := inspectOK(); ok {
		t.Error("書き終えた印の無い世代を、中身の確かめで通しました")
	}
	gens = len(genNames(t, h.backupDir))
	refused("書き終えた印の無い世代")
}
