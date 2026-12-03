package etrans_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/etrans"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/trash"
)

var ctx = context.Background()

const pdf = "%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"

type env struct {
	t    *testing.T
	db   *store.DB
	svc  *etrans.Service
	dept map[string]int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト工業株式会社")
	// 差し替えの検査器（本物のウイルス対策ソフトを呼ばない）。検査の記録は同じ DB に残る
	intake := filescan.New(filescan.Options{Dir: filepath.Join(t.TempDir(), "quarantine"), Scanner: scantest.New(), DB: db})
	files := etrans.NewFiles(t.TempDir(), 1<<20, intake, nil)
	e := &env{t: t, db: db, svc: etrans.NewService(db, files), dept: map[string]int64{}}
	e.dept["本社"] = testfixture.Department(t, db, "D0", "本社", 0)
	e.dept["営業部"] = testfixture.Department(t, db, "D1", "営業部", e.dept["本社"])
	e.dept["製造部"] = testfixture.Department(t, db, "D2", "製造部", e.dept["本社"])
	return e
}

type who struct {
	id    int64
	a     etrans.Access
	actor biz.Actor
}

// grant は、役割に電子取引データの権限（範囲つき）を足す（初期の役割には入っていない）。
func (e *env) grant(role, scope string, perms ...string) {
	e.t.Helper()
	for _, p := range perms {
		if _, err := e.db.Write().ExecContext(ctx, `
            INSERT INTO role_permission (role_id, permission, scope)
            SELECT id, ?, ? FROM role WHERE code = ?
            ON CONFLICT(role_id, permission) DO UPDATE SET scope = excluded.scope`, p, scope, role); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) user(login, dept, role string) who {
	e.t.Helper()
	emp := testfixture.Employee(e.t, e.db, "E-"+login, login, "試験", e.dept[dept])
	id := testfixture.User(e.t, e.db, login, login, emp, role)
	return e.reload(who{id: id, actor: biz.Actor{UserID: id, LoginID: login}})
}

// reload は、権限を足したあとに範囲を読み直す。
func (e *env) reload(w who) who {
	e.t.Helper()
	p, err := rbac.LoadPrincipal(ctx, e.db.Read(), w.id)
	if err != nil {
		e.t.Fatal(err)
	}
	a, err := etrans.ResolveAccess(ctx, e.db.Read(), p)
	if err != nil {
		e.t.Fatal(err)
	}
	w.a = a
	return w
}

func (e *env) put(name, body string) etrans.Stored {
	e.t.Helper()
	st, err := e.svc.Files().Put(ctx, etrans.Upload{Name: name, Body: strings.NewReader(body)})
	if err != nil {
		e.t.Fatalf("%s を置けません: %v", name, err)
	}
	return st
}

func (e *env) create(w who, m etrans.Meta, body string, links ...etrans.LinkInput) int64 {
	e.t.Helper()
	id, err := e.svc.Create(ctx, w.a, w.actor, etrans.CreateInput{Meta: m, Links: links}, e.put("請求書.pdf", body))
	if err != nil {
		var ve *biz.ValidationError
		if errors.As(err, &ve) {
			e.t.Fatalf("登録できません: %v %v", err, ve.Fields)
		}
		e.t.Fatalf("登録できません: %v", err)
	}
	return id
}

func rec(party, on string, amount int64) etrans.Meta {
	return etrans.Meta{DocType: etrans.DocInvoice, Direction: etrans.Received,
		TransactedOn: on, Amount: amount, Counterparty: party}
}

func ids(list []etrans.Record) []int64 {
	out := []int64{}
	for _, r := range list {
		out = append(out, r.ID)
	}
	return out
}

func same(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// admin は、管理者（初期のマイグレーションで全社の権限が付いている）。
func (e *env) admin() who { return e.user("admin1", "本社", "admin") }

// ---------------------------------------------------------------------------
// 登録とマルウェア検査
// ---------------------------------------------------------------------------

// 検査を通っていないファイル（検査の記録が無い）は登録できない。DB の trigger も断る。
func TestCreateNeedsScannedFile(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	if _, err := e.svc.Create(ctx, w.a, w.actor, etrans.CreateInput{Meta: rec("ABC", "2026-09-16", 1000)},
		etrans.Stored{Name: "x.pdf", StoredName: "202609/aaaa.pdf", ScanID: 0}); err == nil {
		t.Fatal("検査の記録が無いファイルを登録できてしまいました")
	}
	// DB でも断る（アプリの経路を通らない書き込み）
	id := e.create(w, rec("ABC", "2026-09-16", 1000), pdf)
	_, err := e.db.Write().ExecContext(ctx, `
        INSERT INTO electronic_transaction_file (etrans_id, version_no, stored_name, original_name, content_type,
            size_bytes, sha256, scan_id, reason, created_at, created_by)
        VALUES (?, 99, 'x', 'x.pdf', 'application/pdf', 1, 'aa', NULL, '理由', '2026-09-16T00:00:00Z', NULL)`, id)
	if err == nil || !strings.Contains(err.Error(), "needs_scan") {
		t.Fatalf("検査の記録の無い版を DB が受け付けました: %v", err)
	}
}

// ウイルスが見つかったファイルは、置く前に断る（記録も残らない）。
func TestInfectedFileIsRefused(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.Files().Put(ctx, etrans.Upload{Name: "請求書.pdf",
		Body: strings.NewReader(pdf + scantest.Marker)})
	var se *filescan.ScanError
	if !errors.As(err, &se) {
		t.Fatalf("ウイルスの見つかったファイルを受け付けました: %v", err)
	}
}

// 登録できない形式（HTML・実行ファイル）は断る。
func TestFormatIsChecked(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.Files().Put(ctx, etrans.Upload{Name: "請求書.html", Body: strings.NewReader("<html></html>")}); err == nil {
		t.Fatal("HTML を受け付けました")
	}
}

// 登録すると、第 1 版のファイル・登録の履歴・保存期間の満了日が入る。
func TestCreateStoresFieldsAndHistory(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	id := e.create(w, rec("株式会社ABC商事", "2026-09-16", 132000), pdf)
	got, err := e.svc.Get(ctx, w.a, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentVer != 1 || len(got.Files) != 1 || got.Files[0].VersionNo != 1 {
		t.Errorf("版: %d %+v", got.CurrentVer, got.Files)
	}
	sum := sha256.Sum256([]byte(pdf))
	if got.Files[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("ハッシュ: %s", got.Files[0].SHA256)
	}
	if got.RetentionTill != "2033-09-16" {
		t.Errorf("保存期間の満了日: %s", got.RetentionTill)
	}
	if len(got.History) != 1 || got.History[0].Action != etrans.HistoryRegister {
		t.Errorf("履歴: %+v", got.History)
	}
}

// ---------------------------------------------------------------------------
// 構造化検索（範囲・組合せ・関連帳票番号）
// ---------------------------------------------------------------------------

func TestStructuredSearch(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	a := e.create(w, rec("ABC商事", "2026-04-10", 100000), pdf)
	b := e.create(w, rec("ABC商事", "2026-08-20", 300000), pdf)
	cID, err := e.svc.Create(ctx, w.a, w.actor, etrans.CreateInput{Meta: etrans.Meta{
		DocType: etrans.DocReceipt, Direction: etrans.Issued, TransactedOn: "2026-12-01",
		Amount: 50000, Counterparty: "XYZ工業", DocNo: "R-2026-77"}}, e.put("領収書.pdf", pdf+"x"))
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		f    etrans.SearchFilter
		want []int64
	}{
		{"日付の範囲", etrans.SearchFilter{DateFrom: "2026-04-01", DateTo: "2026-09-30"}, []int64{a, b}},
		{"日付の片側だけ", etrans.SearchFilter{DateFrom: "2026-09-01"}, []int64{cID}},
		{"金額の範囲", etrans.SearchFilter{AmountFrom: p64(60000), AmountTo: p64(200000)}, []int64{a}},
		{"取引先（部分一致）", etrans.SearchFilter{Counterparty: "ABC"}, []int64{a, b}},
		{"書類の種類", etrans.SearchFilter{DocType: etrans.DocReceipt}, []int64{cID}},
		{"受領・発行の区分", etrans.SearchFilter{Direction: etrans.Issued}, []int64{cID}},
		{"取引先の書類番号", etrans.SearchFilter{DocNo: "R-2026"}, []int64{cID}},
		{"2 項目の組合せ（取引先 + 日付）", etrans.SearchFilter{Counterparty: "ABC", DateFrom: "2026-06-01"}, []int64{b}},
		{"3 項目の組合せ（取引先 + 日付 + 金額）",
			etrans.SearchFilter{Counterparty: "ABC", DateFrom: "2026-01-01", AmountTo: p64(150000)}, []int64{a}},
		{"当たらない組合せ", etrans.SearchFilter{Counterparty: "ABC", Direction: etrans.Issued}, []int64{}},
	}
	for _, tc := range cases {
		list, total, err := e.svc.List(ctx, w.a, tc.f)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !same(ids(list), tc.want) || total != len(tc.want) {
			t.Errorf("%s: %v（%v のはず。件数 %d）", tc.name, ids(list), tc.want, total)
		}
	}
}

func p64(v int64) *int64 { return &v }

// 関連帳票番号は、結び付けた帳票の番号でも探せる。
func TestSearchByLinkedDocumentNumber(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	id := e.create(w, rec("ABC商事", "2026-09-16", 1000), pdf,
		etrans.LinkInput{DocType: etrans.LinkInvoice, DocID: 42, DocNo: "INV-2026-0042"})
	other := e.create(w, rec("XYZ工業", "2026-09-17", 2000), pdf+"y")

	list, _, err := e.svc.List(ctx, w.a, etrans.SearchFilter{DocNo: "INV-2026-0042"})
	if err != nil || !same(ids(list), []int64{id}) {
		t.Fatalf("関連帳票番号で引けません: %v %v", ids(list), err)
	}
	list, _, err = e.svc.List(ctx, w.a, etrans.SearchFilter{LinkType: etrans.LinkInvoice, LinkID: 42})
	if err != nil || !same(ids(list), []int64{id}) {
		t.Fatalf("結び付けた帳票で引けません: %v %v", ids(list), err)
	}
	if list, _, _ := e.svc.List(ctx, w.a, etrans.SearchFilter{DocNo: "INV-2026-9999"}); len(list) != 0 {
		t.Errorf("当たらないはずの番号で引けました: %v", ids(list))
	}
	_ = other
}

// ---------------------------------------------------------------------------
// 訂正・差し替え
// ---------------------------------------------------------------------------

// 差し替えは、前の版と理由を残す。いまの版だけが current になる。
func TestReplaceKeepsOldVersionAndReason(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	id := e.create(w, rec("ABC商事", "2026-09-16", 1000), pdf)

	if _, err := e.svc.ReplaceFile(ctx, w.a, w.actor, id, "  ", e.put("訂正版.pdf", pdf+"v2")); err == nil {
		t.Fatal("理由なしで差し替えられました")
	}
	no, err := e.svc.ReplaceFile(ctx, w.a, w.actor, id, "取引先から訂正版を受け取ったため", e.put("訂正版.pdf", pdf+"v2"))
	if err != nil || no != 2 {
		t.Fatalf("差し替え: %d %v", no, err)
	}
	got, err := e.svc.Get(ctx, w.a, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentVer != 2 || len(got.Files) != 2 {
		t.Fatalf("版: %d %+v", got.CurrentVer, got.Files)
	}
	var v1, v2 etrans.FileVersion
	for _, f := range got.Files {
		if f.VersionNo == 1 {
			v1 = f
		} else {
			v2 = f
		}
	}
	if v1.Current || !v2.Current {
		t.Errorf("いまの版の印が違います: %+v %+v", v1, v2)
	}
	if v2.Reason != "取引先から訂正版を受け取ったため" || v1.Reason != "" {
		t.Errorf("理由: %q %q", v2.Reason, v1.Reason)
	}
	sum := sha256.Sum256([]byte(pdf))
	if v1.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("前の版のハッシュが変わりました: %s", v1.SHA256)
	}
	if len(got.History) != 2 || got.History[0].Action != etrans.HistoryReplace {
		t.Errorf("履歴: %+v", got.History)
	}
	// 版そのものは書き換えられない（DB の trigger）
	if _, err := e.db.Write().ExecContext(ctx,
		`UPDATE electronic_transaction_file SET sha256 = 'x' WHERE etrans_id = ? AND version_no = 1`, id); err == nil {
		t.Error("前の版を書き換えられました")
	}
	// ふだんの経路では、版の行を消せない
	if _, err := e.db.Write().ExecContext(ctx,
		`DELETE FROM electronic_transaction_file WHERE etrans_id = ? AND version_no = 1`, id); err == nil {
		t.Error("前の版を消せました")
	}
}

// 訂正は理由が要り、前後の値が履歴に残る。
func TestCorrectRecordsBeforeAndAfter(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	id := e.create(w, rec("ABC商亊", "2026-09-16", 132000), pdf)

	m := rec("株式会社ABC商事", "2026-09-16", 133100)
	if err := e.svc.Correct(ctx, w.a, w.actor, id, m, ""); err == nil {
		t.Fatal("理由なしで訂正できました")
	}
	if err := e.svc.Correct(ctx, w.a, w.actor, id, m, "取引先の名前と金額の入力が誤っていたため"); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.Get(ctx, w.a, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Counterparty != "株式会社ABC商事" || got.Amount != 133100 {
		t.Errorf("訂正できていません: %+v", got)
	}
	h := got.History[0]
	if h.Action != etrans.HistoryCorrect || h.Reason == "" {
		t.Fatalf("履歴: %+v", h)
	}
	if !strings.Contains(h.Changes, "ABC商亊") || !strings.Contains(h.Changes, "133100") {
		t.Errorf("前後の値が残っていません: %s", h.Changes)
	}
	// 履歴は書き換えも削除もできない
	if _, err := e.db.Write().ExecContext(ctx,
		`UPDATE electronic_transaction_history SET reason = 'x' WHERE etrans_id = ?`, id); err == nil {
		t.Error("履歴を書き換えられました")
	}
	if _, err := e.db.Write().ExecContext(ctx,
		`DELETE FROM electronic_transaction_history WHERE etrans_id = ?`, id); err == nil {
		t.Error("履歴を消せました")
	}
}

// ---------------------------------------------------------------------------
// 削除と完全削除（ごみ箱）
// ---------------------------------------------------------------------------

// 削除は論理削除。理由が要り、履歴とごみ箱に残る。
func TestDeleteIsLogicalAndNeedsReason(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	id := e.create(w, rec("ABC商事", "2026-09-16", 1000), pdf)

	if err := e.svc.Delete(ctx, w.a, w.actor, id, " "); err == nil {
		t.Fatal("理由なしで削除できました")
	}
	if err := e.svc.Delete(ctx, w.a, w.actor, id, "同じ請求書を二重に登録したため"); err != nil {
		t.Fatal(err)
	}
	// 一覧からは消える（削除したものも出す指定にすれば出る）
	if list, _, _ := e.svc.List(ctx, w.a, etrans.SearchFilter{}); len(list) != 0 {
		t.Errorf("削除したものが一覧に出ます: %v", ids(list))
	}
	list, _, err := e.svc.List(ctx, w.a, etrans.SearchFilter{IncludeDeleted: true})
	if err != nil || len(list) != 1 || !list[0].Deleted {
		t.Fatalf("削除したものを出せません: %v %v", list, err)
	}
	// 行は残る
	var n int
	if err := e.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM electronic_transaction WHERE id = ?`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("行が消えました: %d %v", n, err)
	}
	// ごみ箱に入る
	it, err := trash.OpenFor(ctx, e.db.Read(), trash.KindElectronicTransaction, id)
	if err != nil || it == nil {
		t.Fatalf("ごみ箱の記録がありません: %v", err)
	}
	if it.Reason != "同じ請求書を二重に登録したため" {
		t.Errorf("ごみ箱の理由: %q", it.Reason)
	}
	got, err := e.svc.Get(ctx, w.a, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.History[0].Action != etrans.HistoryDelete || got.History[0].Reason == "" {
		t.Errorf("削除の履歴: %+v", got.History[0])
	}
}

// 保存期間のあいだは完全削除を断り、ごみ箱に残す。期間が過ぎたものは消せる。
func TestPurgeRefusedWithinRetention(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	keep := e.create(w, rec("ABC商事", "2026-09-16", 1000), pdf)
	old := e.create(w, rec("XYZ工業", "2010-01-05", 2000), pdf+"old")
	for _, id := range []int64{keep, old} {
		if err := e.svc.Delete(ctx, w.a, w.actor, id, "試験のため"); err != nil {
			t.Fatal(err)
		}
	}
	engine := trash.NewEngine(trash.Options{DB: e.db})
	items := map[int64]int64{}
	for _, id := range []int64{keep, old} {
		it, err := trash.OpenFor(ctx, e.db.Read(), trash.KindElectronicTransaction, id)
		if err != nil || it == nil {
			t.Fatal(err)
		}
		items[id] = it.ID
	}
	pv, err := engine.PreviewPurge(ctx, []int64{items[keep], items[old]}, w.actor)
	if err != nil {
		t.Fatal(err)
	}
	byItem := map[int64]trash.Preview{}
	for _, p := range pv {
		byItem[p.ItemID] = p
	}
	if p := byItem[items[keep]]; p.CanPurge || !strings.Contains(p.Reason, "保存期間") {
		t.Errorf("保存期間の中を消せると答えました: %+v", p)
	}
	if p := byItem[items[old]]; !p.CanPurge {
		t.Errorf("保存期間の過ぎたものを消せません: %+v", p)
	}
}

// ---------------------------------------------------------------------------
// 見られる範囲。範囲の外は、無い記録と同じ答え
// ---------------------------------------------------------------------------

func TestScopeAndNoExistenceLeak(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	e.grant("employee", "department", etrans.PermRead, etrans.PermCreate, etrans.PermCorrect, etrans.PermDelete)
	sales := e.user("eigyo", "営業部", "employee")
	factory := e.user("seizo", "製造部", "employee")

	dept := e.dept["営業部"]
	m := rec("ABC商事", "2026-09-16", 1000)
	m.DepartmentID = &dept
	id, err := e.svc.Create(ctx, sales.a, sales.actor, etrans.CreateInput{Meta: m}, e.put("請求書.pdf", pdf))
	if err != nil {
		t.Fatal(err)
	}

	// 営業部の人は見られる
	if _, err := e.svc.Get(ctx, sales.a, id); err != nil {
		t.Fatalf("自部署の記録を見られません: %v", err)
	}
	// 製造部の人は、無い記録と同じ答え（404）
	_, err = e.svc.Get(ctx, factory.a, id)
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("範囲の外の記録の答え: %v（無い記録と同じ 404 のはず）", err)
	}
	_, missing := e.svc.Get(ctx, factory.a, 999999)
	if !errors.Is(missing, store.ErrNotFound) || err.Error() != missing.Error() {
		t.Errorf("有る記録と無い記録で答えが違います: %v / %v", err, missing)
	}
	// 一覧にも出ない
	if list, total, _ := e.svc.List(ctx, factory.a, etrans.SearchFilter{}); len(list) != 0 || total != 0 {
		t.Errorf("範囲の外の記録が一覧に出ます: %v（%d 件）", ids(list), total)
	}
	// 範囲の外の記録は、訂正も削除もできない（404。自分の部署の値を入れても、記録そのものが見つからない）
	mine := rec("ABC商事", "2026-09-16", 1000)
	if err := e.svc.Correct(ctx, factory.a, factory.actor, id, mine, "理由"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("範囲の外の記録を訂正できました: %v", err)
	}
	if err := e.svc.Delete(ctx, factory.a, factory.actor, id, "理由"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("範囲の外の記録を削除できました: %v", err)
	}
	// 全社の人は見られる
	if _, err := e.svc.Get(ctx, admin.a, id); err != nil {
		t.Fatalf("全社の人が見られません: %v", err)
	}
	// 権限の無い人は何も見られない
	none := e.user("nobody", "製造部", "viewer")
	if none.a.Granted {
		t.Fatal("権限の無い人に範囲が付きました")
	}
	if _, err := e.svc.Get(ctx, none.a, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("権限の無い人が見られました: %v", err)
	}
}

// 権限の段階（登録・訂正・削除・出力）は別々。持っていない操作は断る。
func TestPermissionsAreSeparate(t *testing.T) {
	e := newEnv(t)
	e.grant("employee", "all", etrans.PermRead, etrans.PermCreate)
	w := e.user("eigyo", "営業部", "employee")
	id := e.create(w, rec("ABC商事", "2026-09-16", 1000), pdf)

	if err := e.svc.Correct(ctx, w.a, w.actor, id, rec("ABC", "2026-09-16", 2000), "理由"); !errors.Is(err, rbac.ErrForbidden) {
		t.Errorf("訂正の権限なしで訂正できました: %v", err)
	}
	if err := e.svc.Delete(ctx, w.a, w.actor, id, "理由"); !errors.Is(err, rbac.ErrForbidden) {
		t.Errorf("削除の権限なしで削除できました: %v", err)
	}
	var buf bytes.Buffer
	if _, err := e.svc.Export(ctx, w.a, w.actor, etrans.ExportOptions{WithFiles: true}, &buf); !errors.Is(err, rbac.ErrForbidden) {
		t.Errorf("出力の権限なしで出力できました: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 税務調査用の一括出力
// ---------------------------------------------------------------------------

func TestExportContainsIndexFilesAndHashes(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	id := e.create(w, rec("株式会社ABC商事", "2026-09-16", 132000), pdf)
	if _, err := e.svc.ReplaceFile(ctx, w.a, w.actor, id, "訂正版を受け取ったため", e.put("訂正版.pdf", pdf+"v2")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	res, err := e.svc.Export(ctx, w.a, w.actor, etrans.ExportOptions{WithFiles: true}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if res.Records != 1 || res.Files != 1 || len(res.Missing) != 0 {
		t.Fatalf("出した中身: %+v", res)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		names[f.Name] = string(b)
	}
	for _, want := range []string{"index.csv", "history.csv", "README.txt"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("%s がありません（%v）", want, keys(names))
		}
	}
	sum := sha256.Sum256([]byte(pdf + "v2"))
	index := names["index.csv"]
	for _, want := range []string{"株式会社ABC商事", "2026-09-16", "132000", "請求書", "受領",
		"2033-09-16", hex.EncodeToString(sum[:])} {
		if !strings.Contains(index, want) {
			t.Errorf("索引の CSV に %q がありません", want)
		}
	}
	if !strings.HasPrefix(index, "\uFEFF") {
		t.Error("索引の CSV に BOM がありません（Excel でそのまま開けない）")
	}
	if !strings.Contains(names["history.csv"], "ファイルの差し替え") {
		t.Errorf("履歴の CSV: %s", names["history.csv"])
	}
	// 元ファイルは、いまの版だけが入り、中身は保存したときのまま
	var fileName, fileBody string
	for n, b := range names {
		if strings.HasPrefix(n, "files/") {
			fileName, fileBody = n, b
		}
	}
	if fileName == "" || !strings.Contains(fileName, "-v2-") || fileBody != pdf+"v2" {
		t.Errorf("元ファイル: %q（%d バイト）", fileName, len(fileBody))
	}
	// 「対応していないもの」を README に書く
	for _, want := range []string{"スキャナ保存", "SHA-256", "見られる範囲"} {
		if !strings.Contains(names["README.txt"], want) {
			t.Errorf("README に %q がありません", want)
		}
	}

	// すべての版を入れると 2 つになる
	buf.Reset()
	res, err = e.svc.Export(ctx, w.a, w.actor, etrans.ExportOptions{WithFiles: true, AllVersions: true}, &buf)
	if err != nil || res.Files != 2 {
		t.Fatalf("すべての版: %+v %v", res, err)
	}
	// 索引だけの出力
	buf.Reset()
	res, err = e.svc.Export(ctx, w.a, w.actor, etrans.ExportOptions{}, &buf)
	if err != nil || res.Files != 0 {
		t.Fatalf("索引だけ: %+v %v", res, err)
	}
}

func keys(m map[string]string) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}

// 出力は、その人が見られる範囲の記録だけを入れる。
func TestExportRespectsScope(t *testing.T) {
	e := newEnv(t)
	admin := e.admin()
	e.grant("employee", "department", etrans.PermRead, etrans.PermCreate, etrans.PermExport)
	sales := e.user("eigyo", "営業部", "employee")

	dept := e.dept["製造部"]
	m := rec("秘密の取引先", "2026-09-16", 999999)
	m.DepartmentID = &dept
	if _, err := e.svc.Create(ctx, admin.a, admin.actor, etrans.CreateInput{Meta: m}, e.put("請求書.pdf", pdf)); err != nil {
		t.Fatal(err)
	}
	ownDept := e.dept["営業部"]
	own := rec("見える取引先", "2026-09-17", 1000)
	own.DepartmentID = &ownDept
	if _, err := e.svc.Create(ctx, sales.a, sales.actor, etrans.CreateInput{Meta: own}, e.put("請求書.pdf", pdf+"b")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	res, err := e.svc.Export(ctx, sales.a, sales.actor, etrans.ExportOptions{WithFiles: true}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if res.Records != 1 {
		t.Fatalf("出した件数: %d（自部署の 1 件だけのはず）", res.Records)
	}
	if strings.Contains(buf.String(), "秘密の取引先") {
		t.Error("範囲の外の記録が出力に入りました")
	}
}

// 条件に当たる記録が無ければ、空の ZIP を作らずに知らせる。
func TestExportEmptyIsRefused(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	var buf bytes.Buffer
	_, err := e.svc.Export(ctx, w.a, w.actor, etrans.ExportOptions{WithFiles: true}, &buf)
	if !biz.IsCode(err, "etrans_export_empty") {
		t.Fatalf("空の出力: %v", err)
	}
}

// ---------------------------------------------------------------------------
// バックアップに入ること
// ---------------------------------------------------------------------------

// 元ファイルは、置いたファイルの記録（stored_file）に残る。
// バックアップ・移行は、この記録をたどってファイルを集めるため、
// ここに残っていれば、そのまま対象になる。
func TestStoredFileRecordForBackupAndMigration(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	id := e.create(w, rec("ABC商事", "2026-09-16", 1000), pdf)
	got, err := e.svc.Get(ctx, w.a, id)
	if err != nil {
		t.Fatal(err)
	}

	var category, owner string
	var size int64
	var sum string
	err = e.db.Read().QueryRowContext(ctx, `
        SELECT sf.category, sf.owner_kind, sf.size_bytes, sf.sha256
        FROM stored_file sf
        JOIN electronic_transaction_file f ON f.id = sf.owner_id
        WHERE sf.owner_kind = 'etrans_file' AND f.etrans_id = ?`, id).Scan(&category, &owner, &size, &sum)
	if err != nil {
		t.Fatalf("置いたファイルの記録がありません（バックアップの対象にならない）: %v", err)
	}
	if category != "shared-documents" || owner != "etrans_file" {
		t.Errorf("記録の種類・持ち主: %s / %s", category, owner)
	}
	if size != int64(len(pdf)) || sum != got.Files[0].SHA256 {
		t.Errorf("記録の大きさ・ハッシュ: %d %s", size, sum)
	}
	// 会社ごとの使用量にも足される（容量の上限の判定に使う）
	var used int64
	if err := e.db.Read().QueryRowContext(ctx, `SELECT used_bytes FROM storage_usage WHERE tenant_id = 'local'`).Scan(&used); err != nil {
		t.Fatalf("使用量の記録がありません: %v", err)
	}
	if used < int64(len(pdf)) {
		t.Errorf("使用量: %d", used)
	}
}

// 保存期間の設定は 7 年か 10 年だけ。変えると、これから登録する記録の満了日が変わる。
func TestSettings(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	if err := e.svc.SaveSettings(ctx, w.actor, 5); err == nil {
		t.Fatal("5 年を受け付けました")
	}
	if err := e.svc.SaveSettings(ctx, w.actor, 10); err != nil {
		t.Fatal(err)
	}
	set, err := e.svc.Settings(ctx)
	if err != nil || set.RetentionYears != 10 {
		t.Fatalf("設定: %+v %v", set, err)
	}
	id := e.create(w, rec("ABC商事", "2026-09-16", 1000), pdf)
	got, err := e.svc.Get(ctx, w.a, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.RetentionTill != "2036-09-16" {
		t.Errorf("満了日: %s", got.RetentionTill)
	}
}

// 登録・訂正・差し替え・削除は、操作履歴にも残る（消せない記録）。
func TestAuditLog(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	id := e.create(w, rec("ABC商事", "2026-09-16", 1000), pdf)
	if _, err := e.svc.ReplaceFile(ctx, w.a, w.actor, id, "訂正版のため", e.put("v2.pdf", pdf+"2")); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Correct(ctx, w.a, w.actor, id, rec("ABC商事", "2026-09-17", 1100), "日付の誤り"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Delete(ctx, w.a, w.actor, id, "二重登録のため"); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"etrans_register", "etrans_replace", "etrans_correct", "etrans_delete"} {
		var n int
		if err := e.db.Read().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM audit_log WHERE action = ? AND target_id = ?`, action, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("操作履歴 %s: %d 件", action, n)
		}
	}
}

func TestLabelOf(t *testing.T) {
	e := newEnv(t)
	w := e.admin()
	m := rec("ABC商事", "2026-09-16", 1000)
	m.Title = "9月分請求書"
	id := e.create(w, m, pdf)
	got, err := etrans.LabelOf(ctx, e.db.Read(), id)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%s %s %s", "2026-09-16", "ABC商事", "9月分請求書"); got != want {
		t.Errorf("ごみ箱の名前: %q（%q のはず）", got, want)
	}
}
