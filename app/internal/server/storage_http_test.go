package server_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/branding"
	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/server"
)

// 業務データの保存場所を HTTP で確かめる:
//   - はじめての起動の口: この端末の名前だけ・CSRF・確かめ・決める（2 回は決めない）・前の業務データの引き継ぎ・ほかの API は断る
//   - 管理画面: 見る・確かめる・移す予約（確認が要る・使えない場所は断る・操作履歴）・取り消し・管理者だけ・記録で持たない環境

// okDrive は、試験の一時フォルダを「内蔵の NTFS のドライブ」と見なす。
type okDrive struct{}

func (okDrive) DriveType(string) (datalocation.DriveKind, error) { return datalocation.DriveFixed, nil }
func (okDrive) ExternalBus(string) (bool, error)                 { return false, nil }
func (okDrive) FileSystem(string) (string, error)                { return "NTFS", nil }
func (okDrive) FreeBytes(string) (uint64, error)                 { return 100 << 30, nil }
func (okDrive) SharedFolders() ([]string, error)                 { return nil, nil }
func (okDrive) Env(string) string                                { return "" }

func storageStore(t *testing.T) datalocation.Store {
	t.Helper()
	return datalocation.Store{ControlDir: filepath.Join(t.TempDir(), "control"), DBFile: branding.DatabaseFileName, Product: branding.TechnicalID}
}

type setupEnv struct {
	setup *server.StorageSetup
	ls    datalocation.Store
	c     *client
}

func newSetupEnv(t *testing.T) *setupEnv {
	t.Helper()
	ls := storageStore(t)
	setup := server.NewStorageSetup(server.StorageSetupOptions{
		Store: ls, System: okDrive{}, Volumes: []string{"C:", "D:"},
		Brand: branding.Defaults(), Version: "test",
		DefaultRoot: filepath.Join(`C:\`, "ProgramData", "Vendor", "Product", "data"),
		Suffix:      filepath.Join("Vendor", "Product", "data"),
	})
	ts := httptest.NewServer(setup.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, ts: ts, http: &http.Client{Jar: jar}}
	return &setupEnv{setup: setup, ls: ls, c: c}
}

func TestStorageSetupChoosesANewPlace(t *testing.T) {
	e := newSetupEnv(t)
	var boot struct {
		SetupCompleted  bool `json:"setup_completed"`
		StorageRequired bool `json:"storage_required"`
	}
	e.c.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	if !boot.StorageRequired || boot.SetupCompleted {
		t.Fatalf("はじめての起動の状態: %+v", boot)
	}

	var initial struct {
		DefaultPath string                   `json:"default_path"`
		Candidates  []datalocation.Candidate `json:"candidates"`
	}
	e.c.do("GET", "/api/storage/initial", nil).decode(t, &initial)
	if !strings.HasSuffix(initial.DefaultPath, filepath.Join("Vendor", "Product", "data")) || len(initial.Candidates) != 2 ||
		initial.Candidates[1].Path != filepath.Join(`D:\`, "Vendor", "Product", "data") {
		t.Fatalf("候補: %+v", initial)
	}

	// ほかの API は「保存場所がまだ決まっていない」
	if r := e.c.do("GET", "/api/me", nil); r.status != http.StatusServiceUnavailable || !strings.Contains(string(r.body), "storage_required") {
		t.Fatalf("保存場所を決める前に、ほかの API が動きました: %d %s", r.status, r.body)
	}

	target := filepath.Join(t.TempDir(), "業務データ", "data")
	var chk struct {
		Check    datalocation.Result   `json:"check"`
		Existing datalocation.Existing `json:"existing"`
	}
	e.c.do("POST", "/api/storage/check", map[string]any{"path": target}).decode(t, &chk)
	if !chk.Check.OK || chk.Existing.Found {
		t.Fatalf("使えるはずの場所: %+v", chk)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("確かめだけでフォルダを残しました: %v", err)
	}

	// CSRF のトークンが無ければ決めない
	if r := e.c.doWithoutCSRF("POST", "/api/storage/initial", map[string]any{"path": target}); r.status != http.StatusForbidden {
		t.Fatalf("CSRF のトークン無しで決められました: %d", r.status)
	}
	if r := e.c.do("POST", "/api/storage/initial", map[string]any{"path": target}); r.status != http.StatusOK {
		t.Fatalf("保存場所を決められません: %d %s", r.status, r.errorMessage())
	}
	select {
	case got := <-e.setup.Chosen():
		if got.Location.Root != target || got.Location.Layout != datalocation.LayoutV2 || got.Reconnected {
			t.Fatalf("決まった保存場所: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("決まったことが知らされません")
	}
	for _, sub := range []string{"database", "attachments", "shared-documents", "backups", "data-location.json"} {
		if _, err := os.Stat(filepath.Join(target, sub)); err != nil {
			t.Errorf("保存場所に %s がありません: %v", sub, err)
		}
	}
	if p, err := e.ls.ReadPointer(); err != nil || p == nil || p.Root != target {
		t.Fatalf("保存場所の記録: %+v (%v)", p, err)
	}
	if r := e.c.do("POST", "/api/storage/initial", map[string]any{"path": filepath.Join(t.TempDir(), "other")}); r.status != http.StatusConflict {
		t.Fatalf("2 回目も決められました: %d", r.status)
	}
}

func TestStorageSetupRejectsBadPlacesAndOtherHosts(t *testing.T) {
	e := newSetupEnv(t)
	e.c.do("GET", "/api/bootstrap", nil)
	for _, bad := range []string{"", `\\server\share\data`, `data\relative`} {
		if r := e.c.do("POST", "/api/storage/initial", map[string]any{"path": bad}); r.status != http.StatusUnprocessableEntity {
			t.Errorf("使えない場所 %q で決められました: %d", bad, r.status)
		}
	}
	busy := t.TempDir()
	_ = os.WriteFile(filepath.Join(busy, "x.txt"), []byte("x"), 0o600)
	if r := e.c.do("POST", "/api/storage/initial", map[string]any{"path": busy}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("空でないフォルダで決められました: %d", r.status)
	}
	if p, _ := e.ls.ReadPointer(); p != nil {
		t.Fatalf("断ったのに記録を書きました: %+v", p)
	}

	// 名前が localhost・127.0.0.1 でなければ断る（外のサイトが名前を付け替えて操作できないように）
	req, _ := http.NewRequest("GET", e.c.ts.URL+"/api/bootstrap", nil)
	req.Host = "attacker.example:8765"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("別の名前からの接続を受け付けました: %d", resp.StatusCode)
	}
}

func TestStorageSetupReconnectsPreviousData(t *testing.T) {
	e := newSetupEnv(t)
	e.c.do("GET", "/api/bootstrap", nil)
	// 前に使っていた業務データ（別の記録で作った・DB がある）
	prev := storageStore(t)
	root := filepath.Join(t.TempDir(), "data")
	loc, err := prev.Initialize(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loc.Database, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	var chk struct {
		Check    datalocation.Result   `json:"check"`
		Existing datalocation.Existing `json:"existing"`
	}
	e.c.do("POST", "/api/storage/check", map[string]any{"path": root}).decode(t, &chk)
	if !chk.Existing.Usable || !chk.Check.OK {
		t.Fatalf("前の業務データを見つけられません: %+v", chk)
	}
	// 引き継ぐと選ばなければ、上書きも混ぜもしない
	if r := e.c.do("POST", "/api/storage/initial", map[string]any{"path": root}); r.status != http.StatusUnprocessableEntity ||
		!strings.Contains(string(r.body), "storage_has_data") {
		t.Fatalf("前の業務データのあるフォルダを、新しく使い始めようとしました: %d %s", r.status, r.body)
	}
	if r := e.c.do("POST", "/api/storage/initial", map[string]any{"path": root, "use_existing": true}); r.status != http.StatusOK {
		t.Fatalf("前の業務データを引き継げません: %d %s", r.status, r.errorMessage())
	}
	got := <-e.setup.Chosen()
	if !got.Reconnected || got.Location.ID != loc.ID || got.Location.Database != loc.Database {
		t.Fatalf("引き継いだ保存場所: %+v", got)
	}
	if b, _ := os.ReadFile(loc.Database); string(b) != "db" {
		t.Fatal("引き継いだ DB の中身が変わりました")
	}
}

// storageHarness は、保存場所を記録で持つサーバー（管理画面の「保存・バックアップ設定」）。
func storageHarness(t *testing.T) (*harness, datalocation.Store, datalocation.Location) {
	t.Helper()
	ls := storageStore(t)
	loc, err := ls.Initialize(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	h := newHarnessWith(t, func(o *server.Options) {
		o.Storage = &server.StorageOptions{Store: ls, Location: loc, System: okDrive{}}
	})
	h.setup()
	return h, ls, loc
}

func TestStorageAdminViewCheckMoveAndCancel(t *testing.T) {
	h, ls, loc := storageHarness(t)
	admin := h.login("admin", adminPassword)

	var view struct {
		Managed bool               `json:"managed"`
		Root    string             `json:"root"`
		Paths   datalocation.Paths `json:"paths"`
		Pending *struct {
			To string `json:"to"`
		} `json:"pending_move"`
	}
	admin.do("GET", "/api/storage", nil).decode(t, &view)
	if !view.Managed || view.Root != loc.Root || view.Paths.SharedDocuments != loc.SharedDocuments || view.Pending != nil {
		t.Fatalf("保存場所の表示: %+v", view)
	}

	to := filepath.Join(t.TempDir(), "新しい場所")
	var chk datalocation.Result
	admin.do("POST", "/api/storage/check", map[string]any{"path": to}).decode(t, &chk)
	if !chk.OK {
		t.Fatalf("移せるはずの場所: %+v", chk.Items)
	}
	// いまの保存場所の中へは移さない
	if r := admin.do("POST", "/api/storage/move", map[string]any{"path": filepath.Join(loc.Root, "sub"), "confirm": true}); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("いまの保存場所の中へ移す予約ができました: %d", r.status)
	}
	// 確認が無ければ予約しない
	if r := admin.do("POST", "/api/storage/move", map[string]any{"path": to}); r.status != http.StatusBadRequest {
		t.Fatalf("確認なしで予約できました: %d", r.status)
	}
	if r := admin.do("POST", "/api/storage/move", map[string]any{"path": to, "confirm": true}); r.status != http.StatusOK ||
		!strings.Contains(string(r.body), "restart_required") {
		t.Fatalf("移す予約ができません: %d %s", r.status, r.errorMessage())
	}
	req, _ := ls.PendingMove()
	if req == nil || req.To != to || req.From != loc.Root || !strings.Contains(req.RequestedBy, "admin") {
		t.Fatalf("移す予約: %+v", req)
	}
	admin.do("GET", "/api/storage", nil).decode(t, &view)
	if view.Pending == nil || view.Pending.To != to {
		t.Fatalf("予約が画面に出ません: %+v", view)
	}
	var n int
	_ = h.db.Read().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM audit_log WHERE target_type = 'data_location' AND summary LIKE '%予約をしました%'`).Scan(&n)
	if n != 1 {
		t.Fatalf("移す予約が操作履歴にありません: %d", n)
	}
	if _, err := os.Stat(to); !os.IsNotExist(err) {
		t.Fatalf("予約しただけで移す先に何かを作りました: %v", err)
	}

	if r := admin.do("DELETE", "/api/storage/move", nil); r.status != http.StatusOK {
		t.Fatalf("予約を取り消せません: %d %s", r.status, r.errorMessage())
	}
	if req, _ := ls.PendingMove(); req != nil {
		t.Fatalf("取り消した予約が残っています: %+v", req)
	}
}

func TestStorageAdminOnlyAndUnmanaged(t *testing.T) {
	h, ls, _ := storageHarness(t)
	emp := h.userWithRole("staff1", "employee", 0)
	for _, rq := range []struct{ method, path string }{
		{"GET", "/api/storage"}, {"POST", "/api/storage/check"}, {"POST", "/api/storage/move"}, {"DELETE", "/api/storage/move"},
	} {
		if r := emp.do(rq.method, rq.path, map[string]any{"path": t.TempDir(), "confirm": true}); r.status != http.StatusForbidden {
			t.Errorf("管理者でない人が %s %s を使えました: %d", rq.method, rq.path, r.status)
		}
	}
	if req, _ := ls.PendingMove(); req != nil {
		t.Fatalf("管理者でない人の要求で予約ができました: %+v", req)
	}

	// 設定ファイル・環境変数で置き場を決めている環境では、見られるが移せない
	h2 := newHarness(t)
	h2.setup()
	admin := h2.login("admin", adminPassword)
	var view struct {
		Managed bool   `json:"managed"`
		Reason  string `json:"reason"`
	}
	admin.do("GET", "/api/storage", nil).decode(t, &view)
	if view.Managed || view.Reason == "" {
		t.Fatalf("記録で持たない環境の表示: %+v", view)
	}
	if r := admin.do("POST", "/api/storage/move", map[string]any{"path": t.TempDir(), "confirm": true}); r.status != http.StatusConflict {
		t.Fatalf("記録で持たない環境で移す予約ができました: %d", r.status)
	}
}
