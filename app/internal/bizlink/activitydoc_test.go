package bizlink_test

// 営業の記録と見積・受注を結ぶ試験（2026-09-25 の持ち主の指示 §4-④）。
//
// 見るところ
//   - 結んでも、金額や日付は**どちらへも写らない**
//   - **同じものを二度結ばない**（押し直しても増えない）
//   - **別の顧客の書類は結べない**
//   - 結びを外しても、書類も記録も残る
//   - 書類の側からも、元の営業の記録をたどれる

import (
	"database/sql"
	"testing"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/bizlink"
)

// customer は顧客を 1 件作る。
func (e *env) customer(t *testing.T, code, name string) int64 {
	t.Helper()
	res, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO customer (code, name, created_at, updated_at)
        VALUES (?, ?, '2026-09-01T00:00:00Z', '2026-09-01T00:00:00Z')`, code, name)
	if err != nil {
		t.Fatalf("顧客を作れません: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// activity は営業の活動記録を 1 件作る。
func (e *env) activity(t *testing.T, customerID int64, summary string) int64 {
	t.Helper()
	res, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO customer_activity (customer_id, occurred_on, kind, summary, employee_id, created_at, updated_at)
        VALUES (?, '2026-09-10', 'visit', ?, ?, '2026-09-10T00:00:00Z', '2026-09-10T00:00:00Z')`,
		customerID, summary, e.empID)
	if err != nil {
		t.Fatalf("活動記録を作れません: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// quote は見積を 1 件作る。
func (e *env) quote(t *testing.T, customerID int64, no string, total int64) int64 {
	t.Helper()
	res, err := e.db.Write().ExecContext(e.ctx, `
        INSERT INTO quote (quote_no, customer_id, subject, quoted_on, status, total, created_at, updated_at)
        VALUES (?, ?, '工事一式', '2026-09-10', 'draft', ?, '2026-09-10T00:00:00Z', '2026-09-10T00:00:00Z')`,
		no, customerID, total)
	if err != nil {
		t.Fatalf("見積を作れません: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// 結ぶ・二度結ばない・外す。
func TestLinkActivityToQuote(t *testing.T) {
	e := newEnv(t)
	cust := e.customer(t, "C-0001", "得意先A")
	act := e.activity(t, cust, "訪問して見積の話をした")
	q := e.quote(t, cust, "Q-0001", 330000)

	created, err := e.links.LinkDoc(e.ctx, act, bizlink.DocQuote, q, e.actor)
	if err != nil {
		t.Fatalf("結べません: %v", err)
	}
	if !created {
		t.Fatal("1 回目で結ばれていません")
	}

	// もう一度押しても増えない
	created, err = e.links.LinkDoc(e.ctx, act, bizlink.DocQuote, q, e.actor)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("**押し直しで結びが増えています**")
	}
	docs, err := e.links.DocsOfActivity(e.ctx, act)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("結んだ書類の件数 = %d（1 件のはず）: %+v", len(docs), docs)
	}
	if docs[0].DocNo != "Q-0001" || docs[0].Total != 330000 || docs[0].Path != "/quotes/"+itoaT(q) {
		t.Fatalf("結んだ書類の中身が合いません: %+v", docs[0])
	}

	// 書類の側からも、元の営業の記録をたどれる
	acts, err := e.links.ActivitiesOfDoc(e.ctx, bizlink.DocQuote, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 1 || acts[0].ActivityID != act || acts[0].CustomerName != "得意先A" {
		t.Fatalf("書類から元の記録をたどれません: %+v", acts)
	}

	// 外しても、見積も記録も残る
	var linkID int64
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT id FROM activity_doc_link WHERE activity_id = ?`, act).Scan(&linkID); err != nil {
		t.Fatal(err)
	}
	if err := e.links.UnlinkDoc(e.ctx, linkID, e.actor); err != nil {
		t.Fatalf("結びを外せません: %v", err)
	}
	var n int
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COUNT(*) FROM quote WHERE id = ? AND deleted_at IS NULL`, q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("**結びを外したら、見積まで消えています**")
	}
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT COUNT(*) FROM customer_activity WHERE id = ? AND deleted_at IS NULL`, act).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("**結びを外したら、営業の記録まで消えています**")
	}
}

// **別の顧客の書類は結べない。**
func TestCannotLinkOtherCustomersDoc(t *testing.T) {
	e := newEnv(t)
	a := e.customer(t, "C-0001", "得意先A")
	b := e.customer(t, "C-0002", "得意先B")
	act := e.activity(t, a, "訪問した")
	q := e.quote(t, b, "Q-0002", 110000)

	_, err := e.links.LinkDoc(e.ctx, act, bizlink.DocQuote, q, e.actor)
	var ve *biz.ValidationError
	if !asValidationErr(err, &ve) {
		t.Fatalf("**別の顧客の見積が結べてしまいます**: %v", err)
	}
}

// 結んでも、見積の金額は活動記録へ写らない（結びは「たどれる」だけ）。
func TestLinkCopiesNothing(t *testing.T) {
	e := newEnv(t)
	cust := e.customer(t, "C-0001", "得意先A")
	act := e.activity(t, cust, "訪問した")
	q := e.quote(t, cust, "Q-0003", 550000)
	if _, err := e.links.LinkDoc(e.ctx, act, bizlink.DocQuote, q, e.actor); err != nil {
		t.Fatal(err)
	}

	var summary string
	if err := e.db.Read().QueryRowContext(e.ctx,
		`SELECT summary FROM customer_activity WHERE id = ?`, act).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if summary != "訪問した" {
		t.Fatalf("**結んだだけで営業の記録が書き換わっています**: %q", summary)
	}

	// 見積の金額を変えても、結びはそのまま（値を追いかけない）
	if _, err := e.db.Write().ExecContext(e.ctx,
		`UPDATE quote SET total = 660000 WHERE id = ?`, q); err != nil {
		t.Fatal(err)
	}
	docs, err := e.links.DocsOfActivity(e.ctx, act)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].Total != 660000 {
		t.Fatalf("いまの見積の金額が出ていません（写しではなく、そのつど読むはず）: %+v", docs)
	}
}

// 候補には、その顧客の見積・受注だけが出て、結び済みが分かる。
func TestDocCandidates(t *testing.T) {
	e := newEnv(t)
	a := e.customer(t, "C-0001", "得意先A")
	b := e.customer(t, "C-0002", "得意先B")
	act := e.activity(t, a, "訪問した")
	q1 := e.quote(t, a, "Q-0001", 100000)
	e.quote(t, a, "Q-0002", 200000)
	e.quote(t, b, "Q-0003", 300000) // 別の顧客

	if _, err := e.links.LinkDoc(e.ctx, act, bizlink.DocQuote, q1, e.actor); err != nil {
		t.Fatal(err)
	}
	list, err := e.links.DocCandidates(e.ctx, act)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("候補の件数 = %d（同じ顧客の 2 件のはず）: %+v", len(list), list)
	}
	var linked int
	for _, c := range list {
		if c.Linked {
			linked++
		}
	}
	if linked != 1 {
		t.Fatalf("「結び済み」の件数 = %d（1 件のはず）", linked)
	}
}

func itoaT(v int64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func asValidationErr(err error, target **biz.ValidationError) bool {
	if err == nil {
		return false
	}
	v, ok := err.(*biz.ValidationError)
	if ok {
		*target = v
	}
	return ok
}

var _ = sql.ErrNoRows
