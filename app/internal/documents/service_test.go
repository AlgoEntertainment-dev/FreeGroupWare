package documents_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/documents"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

var ctx = context.Background()

const pdf = "%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"

type env struct {
	t    *testing.T
	db   *store.DB
	svc  *documents.Service
	root string
	dept map[string]int64
}

// newEnv は、部署の階層（本社 → 営業部 → 営業一課、本社 → 製造部）と共有資料の置き場を作る。
func newEnv(t *testing.T) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	root := t.TempDir()
	// ファイルは、差し替えの検査器（本物のウイルス対策ソフトを呼ばない）で確かめる。検査の記録は同じ DB に残る
	intake := filescan.New(filescan.Options{Dir: filepath.Join(t.TempDir(), "quarantine"), Scanner: scantest.New(), DB: db})
	e := &env{t: t, db: db, root: root, svc: documents.NewService(db, documents.NewFiles(root, 1<<20, intake)), dept: map[string]int64{}}
	e.dept["本社"] = testfixture.Department(t, db, "D0", "本社", 0)
	e.dept["営業部"] = testfixture.Department(t, db, "D1", "営業部", e.dept["本社"])
	e.dept["営業一課"] = testfixture.Department(t, db, "D2", "営業一課", e.dept["営業部"])
	e.dept["製造部"] = testfixture.Department(t, db, "D3", "製造部", e.dept["本社"])
	return e
}

type who struct {
	id    int64
	a     documents.Access
	actor biz.Actor
}

// user は、部署に所属する社員とログインを作り、役割の権限から見える範囲を求める。
func (e *env) user(login, dept, role string) who {
	e.t.Helper()
	emp := testfixture.Employee(e.t, e.db, "E-"+login, login, "試験", e.dept[dept])
	id := testfixture.User(e.t, e.db, login, login, emp, role)
	p, err := rbac.LoadPrincipal(ctx, e.db.Read(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	a, err := documents.ResolveAccess(ctx, e.db.Read(), p)
	if err != nil {
		e.t.Fatal(err)
	}
	return who{id: id, a: a, actor: biz.Actor{UserID: id, LoginID: login}}
}

func (e *env) put(name, body string) documents.Stored {
	e.t.Helper()
	st, err := e.svc.Files().Put(ctx, documents.Upload{Name: name, Body: strings.NewReader(body)})
	if err != nil {
		e.t.Fatalf("%s を置けません: %v", name, err)
	}
	return st
}

func (e *env) create(w who, m documents.Meta, files ...documents.Stored) int64 {
	e.t.Helper()
	ids, _, err := e.svc.Create(ctx, w.a, w.actor, documents.CreateInput{Meta: m}, files)
	if err != nil {
		var ve *biz.ValidationError
		if errors.As(err, &ve) {
			e.t.Fatalf("登録できません: %v %v", err, ve.Fields)
		}
		e.t.Fatalf("登録できません: %v", err)
	}
	return ids[0]
}

func (e *env) folder(w who, in documents.FolderInput) int64 {
	e.t.Helper()
	id, err := e.svc.CreateFolder(ctx, w.a, w.actor, in)
	if err != nil {
		var ve *biz.ValidationError
		if errors.As(err, &ve) {
			e.t.Fatalf("フォルダ「%s」を作れません: %v %v", in.Name, err, ve.Fields)
		}
		e.t.Fatalf("フォルダ「%s」を作れません: %v", in.Name, err)
	}
	return id
}

// folderByName は、見られるフォルダの一覧からその名前のフォルダを探す（見つからなければ、名前だけの空のフォルダ）。
func (e *env) folderByName(w who, name string) documents.Folder {
	e.t.Helper()
	tree, err := e.svc.Folders(ctx, w.a)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, f := range tree.Folders {
		if f.Name == name {
			return f
		}
	}
	return documents.Folder{}
}

func (e *env) titles(w who, f documents.ListFilter) []string {
	e.t.Helper()
	list, total, err := e.svc.List(ctx, w.a, f)
	if err != nil {
		e.t.Fatal(err)
	}
	if total != len(list) {
		e.t.Errorf("件数 %d と一覧 %d が合いません", total, len(list))
	}
	out := make([]string, 0, len(list))
	for _, d := range list {
		out = append(out, d.Title)
	}
	sort.Strings(out)
	return out
}

// storedFiles は、置き場にあるファイルの数（受け取りの途中の一時ファイルを除く）。
func (e *env) storedFiles() int {
	n := 0
	_ = filepath.WalkDir(e.root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.Contains(filepath.ToSlash(p), "/.incoming/") {
			n++
		}
		return nil
	})
	return n
}

func ids(v ...int64) []int64 { return v }

func ptr(v int64) *int64 { return &v }

// 見られるのは、全社向けか、対象部署に入っている人だけ（上の部署あては配下の人にも届く。「自部署と配下」の人は配下あても見る）。
// 部署のフォルダは、その部署と配下の人だけが見られる（中の資料が全社向けでも）。見られない資料は、有るかどうかも見せない。
func TestVisibilityFollowsTargetDepartmentsAndFolders(t *testing.T) {
	e := newEnv(t)
	admin := e.user("admin1", "本社", "admin")
	e1 := e.user("eigyo", "営業部", "employee")
	e2 := e.user("ika", "営業一課", "employee")
	e3 := e.user("seizo", "製造部", "employee")
	ap := e.user("bucho", "営業部", "approver")

	a := e.create(admin, documents.Meta{DepartmentIDs: ids(e.dept["営業部"])}, e.put("営業部の手順.pdf", pdf))
	b := e.create(admin, documents.Meta{DepartmentIDs: ids(e.dept["営業一課"])}, e.put("営業一課の手順.pdf", pdf))
	e.create(admin, documents.Meta{TargetAll: true}, e.put("全社の規程.pdf", pdf))
	folder, err := e.svc.CreateFolder(ctx, admin.a, admin.actor, documents.FolderInput{Name: "製造部のフォルダ", DepartmentID: ptr(e.dept["製造部"])})
	if err != nil {
		t.Fatal(err)
	}
	d := e.create(admin, documents.Meta{TargetAll: true, FolderID: &folder}, e.put("製造の資料.pdf", pdf))

	for _, c := range []struct {
		name string
		w    who
		want string
	}{
		{"管理者", admin, "全社の規程,営業一課の手順,営業部の手順,製造の資料"},
		{"営業部の一般社員", e1, "全社の規程,営業部の手順"},
		{"営業一課の一般社員（上の部署あても届く）", e2, "全社の規程,営業一課の手順,営業部の手順"},
		{"製造部の一般社員", e3, "全社の規程,製造の資料"},
		{"営業部の承認者（自部署と配下）", ap, "全社の規程,営業一課の手順,営業部の手順"},
	} {
		if got := strings.Join(e.titles(c.w, documents.ListFilter{}), ","); got != c.want {
			t.Errorf("%s: %s（%s のはず）", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		w  who
		id int64
	}{{e1, b}, {e1, d}, {e3, a}, {e2, d}} {
		if _, err := c.w.a, error(nil); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Get(ctx, c.w.a, c.id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("見られない資料 %d: %v（見つからない、のはず）", c.id, err)
		}
		if _, _, err := e.svc.VersionFile(ctx, c.w.a, c.id, 1); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("見られない資料 %d のファイル: %v", c.id, err)
		}
	}
	if _, _, err := e.svc.List(ctx, e1.a, documents.ListFilter{FolderID: folder}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("見られないフォルダの一覧: %v", err)
	}
	tree1, _ := e.svc.Folders(ctx, e1.a)
	tree3, _ := e.svc.Folders(ctx, e3.a)
	if len(tree1.Folders) != 0 || len(tree3.Folders) != 1 || tree3.Folders[0].DocumentCount != 1 || tree1.RootCount != 2 {
		t.Errorf("フォルダ: 営業部 %+v・製造部 %+v", tree1, tree3)
	}
	// 検索（名前・タグ・種類・部署・フォルダ）も、見られるものの中だけ
	if got := e.titles(e1, documents.ListFilter{Q: "手順"}); strings.Join(got, ",") != "営業部の手順" {
		t.Errorf("営業部の一般社員の検索: %v", got)
	}
	if got := e.titles(admin, documents.ListFilter{DepartmentID: e.dept["営業一課"]}); strings.Join(got, ",") != "営業一課の手順" {
		t.Errorf("部署で絞る: %v", got)
	}
}

// 追加の決まり: 権限・全社向け・選べる部署・同じフォルダの同じ名前・まとめての追加（すべてか 1 つも登録しない）・押し直し。
// 断ったときは、受け取ったファイルを残さない。
func TestCreateRulesAndAllOrNothing(t *testing.T) {
	e := newEnv(t)
	emp := e.user("eigyo", "営業部", "employee")
	ap := e.user("bucho", "営業部", "approver")

	if _, _, err := e.svc.Create(ctx, emp.a, emp.actor, documents.CreateInput{Meta: documents.Meta{DepartmentIDs: ids(e.dept["営業部"])}},
		[]documents.Stored{e.put("a.pdf", pdf)}); !errors.Is(err, rbac.ErrForbidden) {
		t.Errorf("追加の権限の無い人: %v", err)
	}
	for name, m := range map[string]documents.Meta{
		"全社向け（全社の範囲ではない）": {TargetAll: true},
		"ほかの部署":     {DepartmentIDs: ids(e.dept["製造部"])},
		"部署を選んでいない": {},
	} {
		_, _, err := e.svc.Create(ctx, ap.a, ap.actor, documents.CreateInput{Meta: m}, []documents.Stored{e.put("b.pdf", pdf)})
		var ve *biz.ValidationError
		if !errors.As(err, &ve) || ve.Fields["department_ids"] == "" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := e.storedFiles(); n != 0 {
		t.Fatalf("断ったのにファイルが %d 個残っています", n)
	}
	// 配下の部署あては作れる
	e.create(ap, documents.Meta{DepartmentIDs: ids(e.dept["営業一課"]), Tags: []string{" #見積 ", "見積", "手順"}}, e.put("手順書.pdf", pdf))
	// 同じフォルダに同じ名前は置かない（黙って上書きしない）
	if _, _, err := e.svc.Create(ctx, ap.a, ap.actor, documents.CreateInput{Meta: documents.Meta{DepartmentIDs: ids(e.dept["営業部"])}},
		[]documents.Stored{e.put("手順書.pdf", pdf)}); !biz.IsCode(err, "document_title_exists") {
		t.Errorf("同じ名前: %v", err)
	}
	// まとめての追加で 1 つでも登録できなければ、1 つも登録しない
	_, _, err := e.svc.Create(ctx, ap.a, ap.actor, documents.CreateInput{Meta: documents.Meta{DepartmentIDs: ids(e.dept["営業部"])}},
		[]documents.Stored{e.put("新しい資料.pdf", pdf), e.put("手順書.pdf", pdf)})
	if !biz.IsCode(err, "document_title_exists") {
		t.Errorf("まとめての追加の途中の重なり: %v", err)
	}
	if got := e.titles(ap, documents.ListFilter{}); strings.Join(got, ",") != "手順書" {
		t.Errorf("まとめての追加に失敗したあとの一覧: %v", got)
	}
	if n := e.storedFiles(); n != 1 {
		t.Errorf("登録した 1 つのほかにファイルが残っています: %d 個", n)
	}
	// 押し直し（同じ送信の識別子）は、新しく作らずに前の資料を返す
	in := documents.CreateInput{Meta: documents.Meta{DepartmentIDs: ids(e.dept["営業部"])}, RequestKey: "doc-key-00000001"}
	first, _, err := e.svc.Create(ctx, ap.a, ap.actor, in, []documents.Stored{e.put("議事録.pdf", pdf)})
	if err != nil {
		t.Fatal(err)
	}
	again, replayed, err := e.svc.Create(ctx, ap.a, ap.actor, in, []documents.Stored{e.put("議事録.pdf", pdf)})
	if err != nil || !replayed || again[0] != first[0] {
		t.Errorf("押し直し: %v %v %v", again, replayed, err)
	}
	if n := e.storedFiles(); n != 2 {
		t.Errorf("押し直しで受け取ったファイルが残っています: %d 個", n)
	}
	d, err := e.svc.Get(ctx, ap.a, first[0])
	if err != nil || d.Title != "議事録" || d.CurrentVersion != 1 || d.Format != "pdf" || len(d.Versions) != 1 {
		t.Errorf("登録した資料: %+v %v", d, err)
	}
}

// 「上書き」は新しい版として残し、過去の版へ戻せる（戻すのも新しい版）。同時に差し替えたら、あとの方を断る（黙って上書きしない）。
// 版は DB の仕掛けで変更・削除できない。削除しても、版とファイルは残る。すべての操作を操作履歴に残す。
func TestVersionsNeverOverwriteSilently(t *testing.T) {
	e := newEnv(t)
	admin := e.user("admin1", "本社", "admin")
	id := e.create(admin, documents.Meta{TargetAll: true, Description: "第 1 版"}, e.put("規程.pdf", pdf+"v1"))
	v1, _ := e.svc.Get(ctx, admin.a, id)

	no, err := e.svc.AddVersion(ctx, admin.a, admin.actor, id, 1, "第 2 条を直した", e.put("規程_改訂.pdf", pdf+"v2"))
	if err != nil || no != 2 {
		t.Fatalf("新しい版: %d %v", no, err)
	}
	// 同じ版（第 1 版）を見ていた別の人が差し替えようとしても、上書きしない（受け取ったファイルも残さない）
	before := e.storedFiles()
	if _, err := e.svc.AddVersion(ctx, admin.a, admin.actor, id, 1, "", e.put("規程_別の改訂.pdf", pdf+"v2b")); !biz.IsCode(err, "document_version_conflict") {
		t.Fatalf("同時の差し替え: %v", err)
	}
	if n := e.storedFiles(); n != before {
		t.Errorf("断った差し替えのファイルが残っています（%d → %d）", before, n)
	}
	no, err = e.svc.RestoreVersion(ctx, admin.a, admin.actor, id, 1, 2, "")
	if err != nil || no != 3 {
		t.Fatalf("第 1 版に戻す: %d %v", no, err)
	}
	d, _ := e.svc.Get(ctx, admin.a, id)
	if d.CurrentVersion != 3 || len(d.Versions) != 3 || d.SHA256 != v1.SHA256 || d.Versions[0].RestoredFrom == nil ||
		*d.Versions[0].RestoredFrom != 1 || !d.Versions[0].Current || !strings.Contains(d.Versions[0].Note, "第 1 版") {
		t.Fatalf("戻したあと: %+v", d)
	}
	if _, err := e.svc.RestoreVersion(ctx, admin.a, admin.actor, id, 3, 3, ""); err == nil {
		t.Error("いまの版に戻せました")
	}
	// 情報の変更も、読んだときの版と違えば変えない
	if err := e.svc.Update(ctx, admin.a, admin.actor, id, documents.UpdateInput{Meta: documents.Meta{Title: "規程（改）", TargetAll: true}, Version: d.Version - 1}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("古い版での情報の変更: %v", err)
	}
	if err := e.svc.Update(ctx, admin.a, admin.actor, id, documents.UpdateInput{Meta: documents.Meta{Title: "規程（改）", TargetAll: true, Tags: []string{"規程"}}, Version: d.Version}); err != nil {
		t.Fatal(err)
	}
	// 版は変更・削除できない
	for _, q := range []string{`UPDATE document_version SET sha256 = 'x' WHERE document_id = ?`, `DELETE FROM document_version WHERE document_id = ?`} {
		if _, err := e.db.Write().ExecContext(ctx, q, id); err == nil || !strings.Contains(err.Error(), "document_version_is_append_only") {
			t.Errorf("%s: %v", q, err)
		}
	}
	d, _ = e.svc.Get(ctx, admin.a, id)
	if err := e.svc.Delete(ctx, admin.a, admin.actor, id, d.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(ctx, admin.a, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("削除したあと: %v", err)
	}
	var versions int
	_ = e.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM document_version WHERE document_id = ?`, id).Scan(&versions)
	if versions != 3 || e.storedFiles() != 2 {
		t.Errorf("削除しても版とファイルは残るはず: 版 %d・ファイル %d", versions, e.storedFiles())
	}
	var summaries []string
	rows, _ := e.db.Read().QueryContext(ctx, `SELECT summary FROM audit_log WHERE target_type = 'document' AND target_id = ? ORDER BY id`, id)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		summaries = append(summaries, s)
	}
	_ = rows.Close()
	all := strings.Join(summaries, " / ")
	for _, want := range []string{"追加しました", "第 2 版に差し替えました", "第 1 版の内容に戻しました", "情報を変更しました", "削除しました"} {
		if !strings.Contains(all, want) {
			t.Errorf("操作履歴に「%s」がありません: %s", want, all)
		}
	}
}

// AI が作った下書きは、人が確かめて正式な資料にできる人（情報を変えられる人）にだけ見せる。
func TestAIDraftsAreHiddenFromReaders(t *testing.T) {
	e := newEnv(t)
	admin := e.user("admin1", "本社", "admin")
	emp := e.user("eigyo", "営業部", "employee")
	ap := e.user("bucho", "営業部", "approver")
	id := e.create(admin, documents.Meta{DepartmentIDs: ids(e.dept["営業部"])}, e.put("下書き.pdf", pdf))
	if _, err := e.db.Write().ExecContext(ctx, `UPDATE document SET status = 'ai_draft', origin = 'ai' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(ctx, emp.a, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("一般社員に AI の下書きが見えます: %v", err)
	}
	if d, err := e.svc.Get(ctx, ap.a, id); err != nil || d.Status != "ai_draft" {
		t.Errorf("承認者（情報を変えられる人）: %+v %v", d, err)
	}
}

// フォルダ: 管理の権限・自分の中への移動・空でないフォルダの削除・同じ名前。
func TestFolderRules(t *testing.T) {
	e := newEnv(t)
	admin := e.user("admin1", "本社", "admin")
	ap := e.user("bucho", "営業部", "approver")
	if _, err := e.svc.CreateFolder(ctx, ap.a, ap.actor, documents.FolderInput{Name: "営業", DepartmentID: ptr(e.dept["営業部"])}); !errors.Is(err, rbac.ErrForbidden) {
		t.Errorf("フォルダの管理の権限の無い人: %v", err)
	}
	top, err := e.svc.CreateFolder(ctx, admin.a, admin.actor, documents.FolderInput{Name: "規程"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.svc.CreateFolder(ctx, admin.a, admin.actor, documents.FolderInput{Name: "就業", ParentID: &top})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateFolder(ctx, admin.a, admin.actor, documents.FolderInput{Name: "就業", ParentID: &top}); !biz.IsCode(err, "document_folder_exists") {
		t.Errorf("同じ場所の同じ名前: %v", err)
	}
	var ve *biz.ValidationError
	if err := e.svc.UpdateFolder(ctx, admin.a, admin.actor, top, documents.FolderInput{Name: "規程", ParentID: &child, Version: 1}); !errors.As(err, &ve) || ve.Fields["parent_id"] == "" {
		t.Errorf("自分の中への移動: %v", err)
	}
	e.create(admin, documents.Meta{TargetAll: true, FolderID: &child}, e.put("就業規則.pdf", pdf))
	if err := e.svc.DeleteFolder(ctx, admin.a, admin.actor, child, 1); !biz.IsCode(err, "document_folder_not_empty") {
		t.Errorf("空でないフォルダの削除: %v", err)
	}
	if err := e.svc.DeleteFolder(ctx, admin.a, admin.actor, top, 1); !biz.IsCode(err, "document_folder_not_empty") {
		t.Errorf("中にフォルダがあるフォルダの削除: %v", err)
	}
	empty, _ := e.svc.CreateFolder(ctx, admin.a, admin.actor, documents.FolderInput{Name: "空"})
	if err := e.svc.DeleteFolder(ctx, admin.a, admin.actor, empty, 1); err != nil {
		t.Errorf("空のフォルダの削除: %v", err)
	}
}

// フォルダは何階層でも作れ、どの階層にも資料を置ける。それぞれの階層の一覧には、その階層に直接入っている資料だけが出る
// （中のフォルダの資料は出さない）。フォルダの一覧は、親子と、その階層に直接入っている資料の数を返す。
func TestFolderHierarchyHoldsDocumentsAtEveryLevel(t *testing.T) {
	e := newEnv(t)
	admin := e.user("admin1", "本社", "admin")
	photos := e.folder(admin, documents.FolderInput{Name: "製品写真"})
	year := e.folder(admin, documents.FolderInput{Name: "2026年", ParentID: &photos})
	spring := e.folder(admin, documents.FolderInput{Name: "春", ParentID: &year})

	e.create(admin, documents.Meta{TargetAll: true}, e.put("会社案内.pdf", pdf))
	e.create(admin, documents.Meta{TargetAll: true, FolderID: &photos}, e.put("製品の一覧.pdf", pdf))
	e.create(admin, documents.Meta{TargetAll: true, FolderID: &year}, e.put("2026年の新製品.pdf", pdf))
	e.create(admin, documents.Meta{TargetAll: true, FolderID: &spring}, e.put("春の新製品.pdf", pdf))

	for _, c := range []struct {
		name string
		f    documents.ListFilter
		want string
	}{
		{"いちばん上（フォルダに入れていない資料）", documents.ListFilter{Root: true}, "会社案内"},
		{"製品写真の中", documents.ListFilter{FolderID: photos}, "製品の一覧"},
		{"2026年の中", documents.ListFilter{FolderID: year}, "2026年の新製品"},
		{"春の中", documents.ListFilter{FolderID: spring}, "春の新製品"},
		{"横断（絞り込んでいるとき）", documents.ListFilter{}, "2026年の新製品,会社案内,春の新製品,製品の一覧"},
		{"横断の検索", documents.ListFilter{Q: "新製品"}, "2026年の新製品,春の新製品"},
	} {
		if got := strings.Join(e.titles(admin, c.f), ","); got != c.want {
			t.Errorf("%s: %s（%s のはず）", c.name, got, c.want)
		}
	}

	tree, err := e.svc.Folders(ctx, admin.a)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Folders) != 3 || tree.RootCount != 1 {
		t.Fatalf("フォルダの一覧: %+v", tree)
	}
	parent := map[string]*int64{}
	for _, f := range tree.Folders {
		parent[f.Name] = f.ParentID
		if f.DocumentCount != 1 {
			t.Errorf("「%s」に直接入っている資料の数: %d（1 のはず）", f.Name, f.DocumentCount)
		}
	}
	if parent["製品写真"] != nil || parent["2026年"] == nil || *parent["2026年"] != photos ||
		parent["春"] == nil || *parent["春"] != year {
		t.Errorf("親子: %+v", tree.Folders)
	}
}

// フォルダの名前の変更・移動（上のフォルダの選び直し）・削除。自分自身と、自分の中のフォルダ（孫まで）へは移せない。
// 画面が読んだときの版と違えば変えない。
func TestFolderRenameMoveAndDelete(t *testing.T) {
	e := newEnv(t)
	admin := e.user("admin1", "本社", "admin")
	photos := e.folder(admin, documents.FolderInput{Name: "製品写真"})
	year := e.folder(admin, documents.FolderInput{Name: "2026年", ParentID: &photos})
	spring := e.folder(admin, documents.FolderInput{Name: "春", ParentID: &year})
	intro := e.folder(admin, documents.FolderInput{Name: "会社紹介資料"})

	// 名前を変える（場所は変えない）
	if err := e.svc.UpdateFolder(ctx, admin.a, admin.actor, spring, documents.FolderInput{Name: "春の写真", ParentID: &year, Version: 1}); err != nil {
		t.Fatalf("名前の変更: %v", err)
	}
	if got := e.folderByName(admin, "春の写真"); got.ID != spring || got.ParentID == nil || *got.ParentID != year || got.Version != 2 {
		t.Errorf("名前を変えたあと: %+v", got)
	}
	// 読んだときの版と違えば変えない（ほかの人が先に変えていた）
	if err := e.svc.UpdateFolder(ctx, admin.a, admin.actor, spring, documents.FolderInput{Name: "春の写真", ParentID: &year, Version: 1}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("古い版での変更: %v", err)
	}
	// 自分自身・自分の子・自分の孫を上のフォルダにはできない
	var ve *biz.ValidationError
	for name, candidate := range map[string]int64{"自分自身": photos, "自分の子": year, "自分の孫": spring} {
		err := e.svc.UpdateFolder(ctx, admin.a, admin.actor, photos, documents.FolderInput{Name: "製品写真", ParentID: &candidate, Version: 1})
		if !errors.As(err, &ve) || ve.Fields["parent_id"] == "" {
			t.Errorf("%s を上のフォルダにできました: %v", name, err)
		}
	}
	// 移動する（春の写真を、会社紹介資料の中へ）
	if err := e.svc.UpdateFolder(ctx, admin.a, admin.actor, spring, documents.FolderInput{Name: "春の写真", ParentID: &intro, Version: 2}); err != nil {
		t.Fatalf("移動: %v", err)
	}
	if got := e.folderByName(admin, "春の写真"); got.ParentID == nil || *got.ParentID != intro {
		t.Errorf("移動したあと: %+v", got)
	}
	// いちばん上へも移せる
	if err := e.svc.UpdateFolder(ctx, admin.a, admin.actor, spring, documents.FolderInput{Name: "春の写真", Version: 3}); err != nil {
		t.Fatalf("いちばん上への移動: %v", err)
	}
	if got := e.folderByName(admin, "春の写真"); got.ParentID != nil {
		t.Errorf("いちばん上へ移したあと: %+v", got)
	}
	// 移したあとは、元の場所（2026年）は空になっているので削除できる
	if err := e.svc.DeleteFolder(ctx, admin.a, admin.actor, year, 1); err != nil {
		t.Errorf("空になったフォルダの削除: %v", err)
	}
	if got := e.folderByName(admin, "2026年"); got.ID != 0 {
		t.Errorf("削除したフォルダが残っています: %+v", got)
	}
	// 削除したあとは、資料の一覧にも出てこない（有るかどうかも見せない）
	if _, _, err := e.svc.List(ctx, admin.a, documents.ListFilter{FolderID: year}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("削除したフォルダの一覧: %v", err)
	}
	if got := e.folderByName(admin, "春の写真"); got.Version != 4 {
		t.Errorf("名前の変更と 2 回の移動のあとの版: %d（4 のはず）", got.Version)
	}
}
