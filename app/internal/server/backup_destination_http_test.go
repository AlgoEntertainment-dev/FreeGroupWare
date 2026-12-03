package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/folderpick"
	"gyomu/app/internal/server"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// バックアップの保存先を選ぶ・確かめる・変える口を HTTP で確かめる。
// 本物の Windows の窓（フォルダーの選択）は出さない。窓を出す口（folderpick.Picker）を差し替えて、選ばれた場所を返す
// （本物の窓は、人がデスクトップで確かめる。internal/folderpick/picker_manual_test.go）。

// fakePicker は、親機の画面に出す「フォルダーの選択」の窓の代わり。
type fakePicker struct {
	mu       sync.Mutex
	calls    int
	path     string
	canceled bool
	err      error
	last     folderpick.Options
}

func (p *fakePicker) pick(_ context.Context, o folderpick.Options) (folderpick.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.last = o
	switch {
	case p.err != nil:
		return folderpick.Result{}, p.err
	case p.canceled:
		return folderpick.Result{Canceled: true}, nil
	}
	return folderpick.Result{Path: p.path}, nil
}

func (p *fakePicker) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *fakePicker) set(path string, canceled bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.path, p.canceled, p.err = path, canceled, err
}

func (p *fakePicker) options() folderpick.Options {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

// withPicker は、窓を出す口と、置けない場所を決める環境（試験の一時フォルダを保存先に選べるように）を差し替える。
func withPicker(p *fakePicker) func(*server.Options) {
	return func(o *server.Options) {
		o.FolderPicker = p.pick
		o.FolderPickerAvailable = func() (bool, string) { return true, "" }
		o.DestinationSystem = okDrive{}
	}
}

// requester は、試験の要求を送るもの（親機の画面の client・子機の netClient）。
type requester interface {
	do(method, path string, body any) response
}

// freshAuth は、ログイン中の人のパスワードで再認証する（5 分のあいだ、強い操作ができる）。
func freshAuth(t *testing.T, c requester, password string) {
	t.Helper()
	if res := c.do("POST", "/api/auth/reauth", map[string]any{"password": password}); res.status != http.StatusOK {
		t.Fatalf("再認証できません: %d %s", res.status, res.errorMessage())
	}
}

// mustCreateBackup は、今すぐバックアップを作り、その名前を返す。
func mustCreateBackup(t *testing.T, c requester, note string) string {
	t.Helper()
	res := c.do("POST", "/api/backups", map[string]any{"note": note})
	if res.status != http.StatusOK && res.status != http.StatusCreated {
		t.Fatalf("バックアップを作れません: %d %s", res.status, res.errorMessage())
	}
	var a struct {
		Name string `json:"name"`
	}
	res.decode(t, &a)
	return a.Name
}

// genNames は、保存先の世代の名前（並べたもの）。
func genNames(t *testing.T, dir string) []string {
	t.Helper()
	list, err := backup.ListGenerationsAt(dir)
	if err != nil {
		t.Fatalf("世代を読めません（%s）: %v", dir, err)
	}
	out := []string{}
	for _, a := range list {
		out = append(out, a.Name)
	}
	sort.Strings(out)
	return out
}

type destinationCheckView struct {
	Requested string `json:"requested"`
	Path      string `json:"path"`
	OK        bool   `json:"ok"`
	Tested    bool   `json:"tested"`
	Adjusted  bool   `json:"adjusted"`
	Media     string `json:"media"`
	Items     []struct {
		Key     string `json:"key"`
		Label   string `json:"label"`
		Level   string `json:"level"`
		Message string `json:"message"`
	} `json:"items"`
	ExistingGenerations int `json:"existing_generations"`
}

// level は、確かめ key の段階（無ければ空）。
func (c destinationCheckView) level(key string) string {
	for _, it := range c.Items {
		if it.Key == key {
			return it.Level
		}
	}
	return ""
}

type destinationView struct {
	Status struct {
		Dir         string          `json:"dir"`
		State       string          `json:"state"`
		StateLabel  string          `json:"state_label"`
		Generations int             `json:"generations"`
		LastSuccess json.RawMessage `json:"last_success"`
	} `json:"status"`
	ThisPC          bool   `json:"this_pc"`
	CanChange       bool   `json:"can_change"`
	ChangeBlocked   string `json:"change_blocked"`
	PickerAvailable bool   `json:"picker_available"`
	PickerReason    string `json:"picker_reason"`
	PreviousDirs    []struct {
		Dir string `json:"dir"`
	} `json:"previous_dirs"`
}

func getDestination(t *testing.T, c requester) destinationView {
	t.Helper()
	res := c.do("GET", "/api/backups/destination", nil)
	if res.status != http.StatusOK {
		t.Fatalf("保存先の状態を読めません: %d %s", res.status, res.errorMessage())
	}
	var v destinationView
	res.decode(t, &v)
	return v
}

// 親機の画面から、管理者が直前の再認証のうえで「保存先を選ぶ」を押すと、窓で選んだ場所を確かめる（まだ変えない・何も残さない）。
// 「この場所に決める」で変えても、前の保存先のバックアップは消さない。変えたら「最初のバックアップを今すぐ作る」をすすめ、作れば新しい保存先に世代ができる。
func TestBackupDestinationPickCheckAndChangeKeepsOldBackups(t *testing.T) {
	picker := &fakePicker{}
	h := newHarnessWith(t, withPicker(picker))
	h.setup()
	admin := h.login("admin", adminPassword)
	oldDir := h.backupDir
	mustCreateBackup(t, admin, "前の保存先")
	oldGens := genNames(t, oldDir)
	if len(oldGens) != 1 {
		t.Fatalf("前の保存先の世代: %v", oldGens)
	}

	newDir := filepath.Join(t.TempDir(), "外付けの媒体", "バックアップ")
	picker.set(newDir, false, nil)
	freshAuth(t, admin, adminPassword)
	res := admin.do("POST", "/api/backups/destination/pick", map[string]any{})
	if res.status != http.StatusOK {
		t.Fatalf("保存先を選べません: %d %s", res.status, res.errorMessage())
	}
	var picked struct {
		Canceled bool                 `json:"canceled"`
		Picked   string               `json:"picked"`
		Check    destinationCheckView `json:"check"`
	}
	res.decode(t, &picked)
	if picked.Canceled || picked.Picked != newDir || !picked.Check.OK || !picked.Check.Tested || picked.Check.Path != newDir {
		t.Fatalf("選んだ場所の確かめ: %s", res.body)
	}
	for _, k := range []string{"place", "forbidden", "media", "space", "temp", "write", "read", "rename"} {
		if lv := picked.Check.level(k); lv != backup.CheckOK {
			t.Errorf("確かめ %s の段階: %q（%s）", k, lv, res.body)
		}
	}
	if picked.Check.level("same_disk") == "" {
		t.Error("業務データと同じディスクかの確かめがありません")
	}
	if _, err := os.Stat(newDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("確かめただけなのに、保存先のフォルダが残っています: %v", err)
	}
	if o := picker.options(); !strings.Contains(o.Title, "保存先") || o.OKLabel == "" || o.StartDir != oldDir {
		t.Errorf("窓の出し方: %+v", o)
	}

	// 確かめの結果を見てからの確認が無ければ変えない
	if res := admin.do("PUT", "/api/backups/destination", map[string]any{"path": newDir}); res.status != http.StatusBadRequest {
		t.Errorf("確認の無い変更: %d %s", res.status, res.body)
	}
	res = admin.do("PUT", "/api/backups/destination", map[string]any{"path": newDir, "confirm": true})
	if res.status != http.StatusOK {
		t.Fatalf("保存先を変えられません: %d %s", res.status, res.errorMessage())
	}
	var changed struct {
		OK          bool   `json:"ok"`
		PreviousDir string `json:"previous_dir"`
		OfferFirst  bool   `json:"offer_first_backup"`
		Message     string `json:"message"`
	}
	res.decode(t, &changed)
	if !changed.OK || changed.PreviousDir != oldDir || !changed.OfferFirst || !strings.Contains(changed.Message, "消していません") {
		t.Errorf("変えた結果: %s", res.body)
	}
	// 前の保存先のバックアップは消していない
	if got := genNames(t, oldDir); strings.Join(got, ",") != strings.Join(oldGens, ",") {
		t.Errorf("前の保存先の世代が変わりました: %v → %v", oldGens, got)
	}
	v := getDestination(t, admin)
	if v.Status.Dir != newDir || !v.CanChange || !v.PickerAvailable || !v.ThisPC || len(v.PreviousDirs) != 1 || v.PreviousDirs[0].Dir != oldDir {
		t.Errorf("変えたあとの状態: %+v", v)
	}

	// 最初のバックアップを今すぐ作る（新しい保存先に世代ができる）
	mustCreateBackup(t, admin, "最初のバックアップ")
	if n := len(genNames(t, newDir)); n != 1 {
		t.Errorf("新しい保存先の世代の数: %d", n)
	}
	v = getDestination(t, admin)
	if v.Status.Generations != 1 || len(v.Status.LastSuccess) == 0 || string(v.Status.LastSuccess) == "null" || v.Status.State != backup.DestOK {
		t.Errorf("作ったあとの状態: %+v", v.Status)
	}
	var n int
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE summary LIKE 'バックアップの保存先を変えました%'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("操作履歴: %d %v", n, err)
	}
}

// 子機（社内 LAN の PC）からの要求、親機の上でも LAN の名前で開いた画面、管理者でない人、再認証していない・5 分より前の再認証では、
// 窓を出さず、場所を確かめず（作らず）、保存先を変えない。前からある PUT /api/backups/settings も同じ守り。
func TestBackupDestinationRefusesChildPCNonAdminAndStaleReauth(t *testing.T) {
	picker := &fakePicker{path: filepath.Join(t.TempDir(), "選んだ場所")}
	nh := newNetHarness(t, withPicker(picker))
	nh.setup()
	before := getDestination(t, nh.login("admin", adminPassword)).Status.Dir

	calls := []struct {
		method, path string
		body         map[string]any
	}{
		{"POST", "/api/backups/destination/pick", map[string]any{}},
		{"POST", "/api/backups/destination/check", map[string]any{"path": picker.path}},
		{"PUT", "/api/backups/destination", map[string]any{"path": picker.path, "confirm": true}},
		{"PUT", "/api/backups/settings", map[string]any{"backup_dir": picker.path}},
	}
	expect := func(who string, c requester, status int, code string) {
		t.Helper()
		for _, call := range calls {
			res := c.do(call.method, call.path, call.body)
			if res.status != status || errorCode(t, res) != code {
				t.Errorf("%s: %s %s → %d %s（%d %s のはず）", who, call.method, call.path, res.status, res.body, status, code)
			}
		}
	}

	// 1) 子機（社内 LAN の PC）から: 管理者で、直前に再認証していても断る
	lan := nh.from("192.168.10.55:50003", "192.168.10.20:8765")
	lan.login("admin", adminPassword)
	freshAuth(t, lan, adminPassword)
	expect("社内 LAN の子機", lan, http.StatusForbidden, "local_only")
	if v := getDestination(t, lan); v.CanChange || v.PickerAvailable || v.ThisPC || v.ChangeBlocked == "" {
		t.Errorf("子機に出す状態: %+v", v)
	}

	// 1') VPN の接続元（許可した VPN の範囲）から: 管理者で、直前に再認証していても断る
	nh.allowVPN("100.101.0.0/16")
	vpn := nh.from("100.101.1.2:50002", "192.168.10.20:8765")
	vpn.login("admin", adminPassword)
	freshAuth(t, vpn, adminPassword)
	expect("VPN の接続元", vpn, http.StatusForbidden, "local_only")

	// 2) 親機の上でも、社内 LAN の名前で開いた画面（名前が localhost ではない）は断る
	named := nh.from("127.0.0.1:50004", "192.168.10.20:8765")
	named.login("admin", adminPassword)
	freshAuth(t, named, adminPassword)
	expect("親機の LAN の名前で開いた画面", named, http.StatusForbidden, "local_only")

	// 3) 管理者でない人（役割に基本設定の変更の権限を「全社」で足した人）は、親機の画面からでも断る
	dept := testfixture.Department(t, nh.db, "SX", "総務部", 0)
	emp := nh.userWithRole("setter1", "employee", dept)
	nh.grantRolePermission(t, "employee", "core.setting:update")
	freshAuth(t, emp, testfixture.TestPassword)
	expect("管理者でない人", emp, http.StatusForbidden, "admin_only")

	// 4) 管理者でも、再認証していなければ断る。5 分より前の再認証も断る
	admin := nh.login("admin", adminPassword)
	expect("再認証していない管理者", admin, http.StatusForbidden, "reauth_required")
	freshAuth(t, admin, adminPassword)
	if _, err := nh.db.Write().Exec(`UPDATE user_session SET reauth_at = ? WHERE reauth_at IS NOT NULL`,
		timeutil.Format(timeutil.Now().Add(-6*time.Minute))); err != nil {
		t.Fatal(err)
	}
	expect("5 分より前に再認証した管理者", admin, http.StatusForbidden, "reauth_required")

	// どの断りでも、窓は出していない・保存先は変わっていない・選んだ場所も作っていない
	if n := picker.count(); n != 0 {
		t.Errorf("断ったのに窓を出しました: %d 回", n)
	}
	if after := getDestination(t, admin).Status.Dir; after != before {
		t.Errorf("断ったのに保存先が変わりました: %s → %s", before, after)
	}
	if _, err := os.Stat(picker.path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("断ったのに、選んだ場所にフォルダを作りました: %v", err)
	}

	// 守りを満たす要求（親機の画面・管理者・直前の再認証）なら窓を出す（断りの理由が、ほかの設定の食い違いではないこと）
	freshAuth(t, admin, adminPassword)
	if res := admin.do("POST", "/api/backups/destination/pick", map[string]any{}); res.status != http.StatusOK {
		t.Errorf("親機の画面の管理者: %d %s", res.status, res.body)
	}
	if n := picker.count(); n != 1 {
		t.Errorf("窓を出した回数: %d", n)
	}
}

// 窓を閉じた・時間が過ぎた・もう出している・出せない起動・そのほかの誤りでは、それぞれの案内を返し、保存先は変えない。
// 「詳しい設定」で入れた場所も、同じ確かめをする（業務データのフォルダの中・\\?\ の形は選べない）。
func TestBackupDestinationPickerOutcomesAndManualPath(t *testing.T) {
	picker := &fakePicker{}
	var unavailable atomic.Bool
	h := newHarnessWith(t, func(o *server.Options) {
		withPicker(picker)(o)
		o.FolderPickerAvailable = func() (bool, string) {
			if unavailable.Load() {
				return false, "サービス（Windows のセッション 0）として動いているため、画面に窓を出せません"
			}
			return true, ""
		}
	})
	h.setup()
	admin := h.login("admin", adminPassword)
	freshAuth(t, admin, adminPassword)
	before := getDestination(t, admin).Status.Dir
	pick := func() response { return admin.do("POST", "/api/backups/destination/pick", map[string]any{}) }
	type pickOut struct {
		Canceled bool   `json:"canceled"`
		TimedOut bool   `json:"timed_out"`
		Message  string `json:"message"`
	}

	picker.set("", true, nil)
	var out pickOut
	if res := pick(); res.status != http.StatusOK {
		t.Fatalf("閉じたとき: %d %s", res.status, res.body)
	} else if res.decode(t, &out); !out.Canceled || out.TimedOut {
		t.Errorf("閉じたとき: %+v", out)
	}
	picker.set("", false, context.DeadlineExceeded)
	out = pickOut{}
	if res := pick(); res.status != http.StatusOK {
		t.Fatalf("時間が過ぎたとき: %d %s", res.status, res.body)
	} else if res.decode(t, &out); !out.Canceled || !out.TimedOut || !strings.Contains(out.Message, "時間が過ぎた") {
		t.Errorf("時間が過ぎたとき: %+v", out)
	}
	picker.set("", false, folderpick.ErrBusy)
	if res := pick(); res.status != http.StatusConflict || errorCode(t, res) != "picker_busy" {
		t.Errorf("もう出しているとき: %d %s", res.status, res.body)
	}
	picker.set("", false, fmt.Errorf("%w（画面の無い場所）", folderpick.ErrUnavailable))
	if res := pick(); res.status != http.StatusServiceUnavailable || errorCode(t, res) != "picker_unavailable" ||
		!strings.Contains(res.errorMessage(), "詳しい設定") {
		t.Errorf("窓の口が出せないと答えたとき: %d %s", res.status, res.body)
	}
	picker.set("", false, errors.New("選ばれたものは、ドライブのフォルダではありません"))
	if res := pick(); res.status != http.StatusUnprocessableEntity || errorCode(t, res) != "picker_failed" {
		t.Errorf("そのほかの誤り: %d %s", res.status, res.body)
	}

	// この起動では窓を出せない（サービスなど）: 窓の口を呼ばずに「詳しい設定」を案内する
	unavailable.Store(true)
	n := picker.count()
	if res := pick(); res.status != http.StatusServiceUnavailable || errorCode(t, res) != "picker_unavailable" {
		t.Errorf("窓を出せない起動: %d %s", res.status, res.body)
	}
	if picker.count() != n {
		t.Error("窓を出せない起動なのに、窓の口を呼びました")
	}
	if v := getDestination(t, admin); v.PickerAvailable || !strings.Contains(v.PickerReason, "サービス") || !v.CanChange {
		t.Errorf("窓を出せない起動の状態: %+v", v)
	}

	// 「詳しい設定」で入れた場所も、同じ確かめ（業務データのフォルダの中・\\?\ の形は使えない）
	inside := filepath.Join(h.dataDir, "data", "attachments", "バックアップ")
	for _, c := range []struct{ path, key string }{{inside, "forbidden"}, {`\\?\C:\バックアップ`, "place"}, {"バックアップ", "place"}} {
		res := admin.do("POST", "/api/backups/destination/check", map[string]any{"path": c.path})
		var got struct {
			Check destinationCheckView `json:"check"`
		}
		if res.status != http.StatusOK {
			t.Fatalf("入れた場所の確かめ（%s）: %d %s", c.path, res.status, res.body)
		}
		res.decode(t, &got)
		if got.Check.OK || got.Check.level(c.key) != backup.CheckNG {
			t.Errorf("入れた場所（%s）の確かめ: %s", c.path, res.body)
		}
	}
	if res := admin.do("PUT", "/api/backups/destination", map[string]any{"path": inside, "confirm": true}); res.status != http.StatusUnprocessableEntity ||
		errorCode(t, res) != "destination_not_usable" {
		t.Errorf("使えない場所へ変える: %d %s", res.status, res.body)
	}
	if after := getDestination(t, admin).Status.Dir; after != before {
		t.Errorf("保存先が変わりました: %s → %s", before, after)
	}

	// 窓を出す口を渡していない起動（開発・試験）でも、同じ案内
	h2 := newHarnessWith(t, func(o *server.Options) { o.DestinationSystem = okDrive{} })
	h2.setup()
	admin2 := h2.login("admin", adminPassword)
	freshAuth(t, admin2, adminPassword)
	if res := admin2.do("POST", "/api/backups/destination/pick", map[string]any{}); res.status != http.StatusServiceUnavailable ||
		errorCode(t, res) != "picker_unavailable" {
		t.Errorf("窓の口の無い起動: %d %s", res.status, res.body)
	}
}
