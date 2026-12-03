package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

type shortcutView struct {
	Items []struct {
		Key       string `json:"key"`
		Path      string `json:"path"`
		Available bool   `json:"available"`
	} `json:"items"`
	Catalog []struct {
		Key    string `json:"key"`
		Pinned bool   `json:"pinned"`
	} `json:"catalog"`
	Max int `json:"max"`
}

func (v shortcutView) keys() string {
	var ks []string
	for _, it := range v.Items {
		ks = append(ks, it.Key)
	}
	return strings.Join(ks, ",")
}

// ホームのショートカット（P1-8）: 本人の分だけ・置ける画面は一覧と権限で決まる・12 個まで・操作履歴に残る。
func TestHomeShortcutsOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	admin := h.login("admin", adminPassword)
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	emp1 := h.userWithRole("emp1", "employee", dept)
	emp2 := h.userWithRole("emp2", "employee", dept)

	var v shortcutView
	emp1.do("GET", "/api/me/shortcuts", nil).decode(t, &v)
	if len(v.Items) != 0 || len(v.Catalog) == 0 || v.Max != 12 {
		t.Fatalf("はじめのショートカット: %+v", v)
	}
	for _, c := range v.Catalog {
		if c.Key == "settings_users" || c.Key == "settings_backup" || c.Key == "ai" {
			t.Errorf("一般社員の選べる画面に、開く権限の無い管理の画面があります: %s", c.Key)
		}
	}

	res := emp1.do("PUT", "/api/me/shortcuts", map[string]any{"keys": []string{"notifications", "approvals"}})
	if res.status != http.StatusOK {
		t.Fatalf("置けません: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &v)
	if v.keys() != "notifications,approvals" || !v.Items[0].Available || v.Items[0].Path != "/notifications" {
		t.Fatalf("置いた画面（置いた順）: %+v", v.Items)
	}
	// ほかの人の分は見えない・変わらない
	var other shortcutView
	emp2.do("GET", "/api/me/shortcuts", nil).decode(t, &other)
	if len(other.Items) != 0 {
		t.Errorf("ほかの人のショートカットが見えます: %+v", other.Items)
	}
	// 並べ替え・外す
	emp1.do("PUT", "/api/me/shortcuts", map[string]any{"keys": []string{"approvals"}}).decode(t, &v)
	if v.keys() != "approvals" {
		t.Errorf("外した後: %s", v.keys())
	}

	for name, keys := range map[string][]string{
		"一覧に無い画面":   {"approvals", "no_such_screen"},
		"同じ画面を 2 回": {"approvals", "approvals"},
		"開けない画面":    {"settings_users"},
	} {
		if res := emp1.do("PUT", "/api/me/shortcuts", map[string]any{"keys": keys}); res.status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, res.status, res.errorMessage())
		}
	}
	// 13 個は置けない（管理者はたくさん選べる）
	var av shortcutView
	admin.do("GET", "/api/me/shortcuts", nil).decode(t, &av)
	if len(av.Catalog) < 13 {
		t.Fatalf("管理者の選べる画面が少なすぎます: %d", len(av.Catalog))
	}
	var many []string
	for _, c := range av.Catalog[:13] {
		many = append(many, c.Key)
	}
	if res := admin.do("PUT", "/api/me/shortcuts", map[string]any{"keys": many}); res.status != http.StatusUnprocessableEntity || !strings.Contains(string(res.body), "12 個まで") {
		t.Errorf("13 個: %d %s", res.status, string(res.body))
	}
	if res := admin.do("PUT", "/api/me/shortcuts", map[string]any{"keys": many[:12]}); res.status != http.StatusOK {
		t.Errorf("12 個: %d %s", res.status, res.errorMessage())
	}
	// 利用者の番号を送っても、本人の分しか変わらない（知らない項目は受け付けない）
	if res := emp2.do("PUT", "/api/me/shortcuts", map[string]any{"keys": []string{"approvals"}, "user_id": 1}); res.status != http.StatusBadRequest {
		t.Errorf("利用者の番号つき: %d %s", res.status, res.errorMessage())
	}

	var uid int64
	if err := h.db.Read().QueryRowContext(ctx, `SELECT id FROM app_user WHERE login_id = 'emp1'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target_type = 'home_shortcut' AND target_id = ?`, uid).Scan(&n); err != nil || n != 2 {
		t.Errorf("操作履歴（置いた・外した の 2 回）: %d %v", n, err)
	}
}

// 一覧の並べ替え（P1-9）: 許可リストの項目だけで並べ替え、知らない項目・向きは 422。
func TestListSortOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	if _, err := modules.Enable(context.Background(), h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	for _, e := range [][3]string{{"E003", "佐藤", "三郎"}, {"E001", "鈴木", "一郎"}, {"E002", "田中", "二郎"}} {
		testfixture.Employee(t, h.db, e[0], e[1], e[2], dept)
	}
	nos := func(path string) string {
		var list struct {
			Items []struct {
				EmployeeNo string `json:"employee_no"`
			} `json:"items"`
		}
		res := admin.do("GET", path, nil)
		if res.status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, res.status, res.errorMessage())
		}
		res.decode(t, &list)
		var out []string
		for _, it := range list.Items {
			out = append(out, it.EmployeeNo)
		}
		return strings.Join(out, ",")
	}
	if got := nos("/api/employees?sort=employee_no&order=desc"); got != "E003,E002,E001" {
		t.Errorf("社員番号の逆順: %s", got)
	}
	if got := nos("/api/employees?sort=employee_no&order=asc&per_page=2&page=2"); got != "E003" {
		t.Errorf("並べ替えとページ（SQL で並べてから切り出す）: %s", got)
	}
	for _, q := range []string{"sort=password&order=asc", "sort=e.id&order=asc", "sort=employee_no%20DESC&order=asc", "sort=employee_no&order=sideways"} {
		if res := admin.do("GET", "/api/employees?"+q, nil); res.status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", q, res.status)
		}
	}
	// 出力（CSV）も同じ並び順
	resp := admin.rawGet("/api/employees/export?format=csv&sort=employee_no&order=desc")
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("社員の出力: %d", resp.StatusCode)
	}
	buf := new(strings.Builder)
	if _, err := io.Copy(buf, resp.Body); err != nil {
		t.Fatal(err)
	}
	body := buf.String()
	if i3, i1 := strings.Index(body, "E003"), strings.Index(body, "E001"); i3 < 0 || i1 < 0 || i3 > i1 {
		t.Errorf("出力の並び順が画面と違います: E003 %d / E001 %d", i3, i1)
	}
}
