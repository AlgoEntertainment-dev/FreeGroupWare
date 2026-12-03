package links_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/links"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

var ctx = context.Background()

// https と必要な http だけを受け付け、javascript:・data:・file:・ID とパスワード入りの URL は断る。
// 秘密の情報が入っていそうな URL と http には、確かめてほしいことを返す。
func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.example.jp/":             "https://www.example.jp/",
		" HTTPS://Example.JP/path?x=1 ":       "https://example.jp/path?x=1",
		"https://edi.example.co.jp:8443/menu": "https://edi.example.co.jp:8443/menu",
	} {
		got, warnings, err := links.NormalizeURL(in)
		if err != nil || got != want || len(warnings) != 0 {
			t.Errorf("%q → %q %v %v（%q のはず）", in, got, warnings, err, want)
		}
	}
	for _, bad := range []string{"javascript:alert(1)", "JaVaScRiPt:alert(document.cookie)", "data:text/html,<script>alert(1)</script>",
		"file:///C:/Windows/win.ini", "vbscript:msgbox", "ftp://example.jp/", "//example.jp/", "example.jp", "https://user:pass@example.jp/",
		"https://id@example.jp/", "https:///path", "https://exa mple.jp/", "https://example.jp/\nx", "", "https://.example.jp/"} {
		if got, _, err := links.NormalizeURL(bad); !errors.Is(err, links.ErrURL) {
			t.Errorf("%q を受け付けました（%q）", bad, got)
		}
	}
	for _, in := range []string{"http://intranet.example.local/", "https://ex.jp/login?password=abc", "https://ex.jp/?access_token=abc",
		"https://ex.jp/#access_token=abc", "https://ex.jp/?x=abcdefghijklmnopqrstuvwxyz0123456789ABCD", "https://ex.jp/s/abcdefghijklmnopqrstuvwxyz0123456789ABCD"} {
		if _, warnings, err := links.NormalizeURL(in); err != nil || len(warnings) == 0 {
			t.Errorf("%q: 確かめてほしいことがありません（%v %v）", in, warnings, err)
		}
	}
}

type env struct {
	t    *testing.T
	db   *store.DB
	svc  *links.Service
	dept map[string]int64
}

type who struct {
	a     links.Access
	actor biz.Actor
}

func newEnv(t *testing.T) *env {
	db := testfixture.NewDB(t)
	e := &env{t: t, db: db, svc: links.NewService(db), dept: map[string]int64{}}
	e.dept["本社"] = testfixture.Department(t, db, "D0", "本社", 0)
	e.dept["営業部"] = testfixture.Department(t, db, "D1", "営業部", e.dept["本社"])
	e.dept["製造部"] = testfixture.Department(t, db, "D2", "製造部", e.dept["本社"])
	return e
}

func (e *env) user(login, dept, role string) who {
	e.t.Helper()
	emp := testfixture.Employee(e.t, e.db, "E-"+login, login, "試験", e.dept[dept])
	id := testfixture.User(e.t, e.db, login, login, emp, role)
	p, err := rbac.LoadPrincipal(ctx, e.db.Read(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	a, err := links.ResolveAccess(ctx, e.db.Read(), p)
	if err != nil {
		e.t.Fatal(err)
	}
	return who{a: a, actor: biz.Actor{UserID: id, LoginID: login}}
}

func (e *env) titles(w who) string {
	e.t.Helper()
	list, err := e.svc.List(ctx, w.a)
	if err != nil {
		e.t.Fatal(err)
	}
	out := []string{}
	for _, l := range list {
		out = append(out, l.Title)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// 対象部署の外の人には、リンクを返さない（無効にしたリンクは、管理できる人にだけ見せる）。閲覧と管理は別の権限。
func TestLinkVisibilityAndManagement(t *testing.T) {
	e := newEnv(t)
	admin := e.user("admin1", "本社", "admin")
	sales := e.user("eigyo", "営業部", "employee")
	maker := e.user("seizo", "製造部", "employee")

	add := func(in links.Input) int64 {
		t.Helper()
		id, err := e.svc.Create(ctx, admin.a, admin.actor, in)
		if err != nil {
			t.Fatalf("%s: %v", in.Title, err)
		}
		return id
	}
	add(links.Input{Title: "得意先の EDI", URL: "https://edi.example.jp/", DepartmentIDs: []int64{e.dept["営業部"]}, Enabled: true, OpenNewTab: true})
	add(links.Input{Title: "会社のホームページ", URL: "https://www.example.jp/", TargetAll: true, Enabled: true, OpenNewTab: true})
	add(links.Input{Title: "仕入先のサイト", URL: "https://supplier.example.jp/", DepartmentIDs: []int64{e.dept["製造部"]}, Enabled: true})
	off := add(links.Input{Title: "止めたリンク", URL: "https://old.example.jp/", TargetAll: true, Enabled: false})

	if got := e.titles(sales); got != "会社のホームページ,得意先の EDI" {
		t.Errorf("営業部: %s", got)
	}
	if got := e.titles(maker); got != "仕入先のサイト,会社のホームページ" {
		t.Errorf("製造部: %s", got)
	}
	if got := e.titles(admin); got != "仕入先のサイト,会社のホームページ,得意先の EDI,止めたリンク" {
		t.Errorf("管理者: %s", got)
	}
	if _, err := e.svc.Create(ctx, sales.a, sales.actor, links.Input{Title: "x", URL: "https://x.example.jp/", TargetAll: true}); !errors.Is(err, rbac.ErrForbidden) {
		t.Errorf("管理の権限の無い人の登録: %v", err)
	}
	if err := e.svc.Delete(ctx, sales.a, sales.actor, off, 1); !errors.Is(err, rbac.ErrForbidden) {
		t.Errorf("管理の権限の無い人の削除: %v", err)
	}

	// 危険な URL は断り、http・秘密の情報らしいものは確かめてからでないと保存しない
	var ve *biz.ValidationError
	if _, err := e.svc.Create(ctx, admin.a, admin.actor, links.Input{Title: "悪い", URL: "javascript:alert(1)", TargetAll: true}); !errors.As(err, &ve) || ve.Fields["url"] == "" {
		t.Errorf("javascript: の URL: %v", err)
	}
	var we *links.WarningError
	in := links.Input{Title: "社内の古いシステム", URL: "http://intranet.example.local/?token=abc", TargetAll: true, Enabled: true}
	if _, err := e.svc.Create(ctx, admin.a, admin.actor, in); !errors.As(err, &we) || len(we.Warnings) != 2 {
		t.Fatalf("確かめてほしいこと: %v", err)
	}
	in.AcknowledgeWarnings = true
	if _, err := e.svc.Create(ctx, admin.a, admin.actor, in); err != nil {
		t.Errorf("確かめたうえでの保存: %v", err)
	}
	if err := e.svc.Update(ctx, admin.a, admin.actor, off, links.Input{Title: "止めたリンク", URL: "https://old.example.jp/", TargetAll: true, Version: 99}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("古い版での変更: %v", err)
	}
	var n int
	_ = e.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target_type = 'link'`).Scan(&n)
	if n != 5 {
		t.Errorf("リンクの操作履歴: %d 件（5 件のはず）", n)
	}
}
