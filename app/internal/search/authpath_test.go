package search

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 見る権限の確かめ方（1 件ずつ渡す・ID の範囲で絞る・見てよい ID の一覧）が、どれも同じ結果になることの確かめ。
// 速くするために入れた「範囲で絞る形」が、見えてはいけないものを通さないことを、役割 × 種類 × 絞り込みで確かめる。
// ---------------------------------------------------------------------------

type authWorld struct {
	db    *store.DB
	s     *Service
	users map[string]int64
	ids   map[string][]int64
}

func newAuthWorld(t *testing.T) *authWorld {
	t.Helper()
	ctx := context.Background()
	db := testfixture.NewDB(t)
	for _, m := range modules.Registry {
		// 提供を止めた機能（給与・会計ソフト連携など）は有効にできない（server の enableAllModules と同じ）
		if m.IsCore || modules.Retired(m.ID) {
			continue
		}
		if _, err := modules.Enable(ctx, db, m.ID, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	// 一般社員の販売の範囲は「自部署」（部署で見え方が変わる形で確かめる）
	if _, err := db.Write().ExecContext(ctx, `UPDATE role_permission SET scope = 'department'
        WHERE permission LIKE 'sales.%' AND role_id = (SELECT id FROM role WHERE code = 'employee')`); err != nil {
		t.Fatal(err)
	}
	w := &authWorld{db: db, users: map[string]int64{}, ids: map[string][]int64{}}

	deptA := testfixture.Department(t, db, "A", "営業部", 0)
	deptA2 := testfixture.Department(t, db, "A2", "営業一課", deptA)
	deptB := testfixture.Department(t, db, "B", "製造部", 0)
	empAdmin := testfixture.Employee(t, db, "E0", "管理", "太郎", deptA)
	empA := testfixture.Employee(t, db, "E1", "青木", "一郎", deptA)
	empA2 := testfixture.Employee(t, db, "E2", "伊藤", "二郎", deptA2)
	empB := testfixture.Employee(t, db, "E3", "上田", "三郎", deptB)
	empV := testfixture.Employee(t, db, "E4", "江藤", "四郎", deptB)
	w.users["admin"] = testfixture.User(t, db, "admin", "管理者", empAdmin, rbac.RoleCodeAdmin)
	w.users["empA"] = testfixture.User(t, db, "empa", "社員A", empA, "employee")
	w.users["empA2"] = testfixture.User(t, db, "empa2", "社員A2", empA2, "employee")
	w.users["empB"] = testfixture.User(t, db, "empb", "社員B", empB, "employee")
	w.users["viewer"] = testfixture.User(t, db, "viewer", "閲覧", empV, "viewer")

	now := timeutil.NowString()
	depts := []int64{deptA, deptA2, deptB}
	emps := []int64{empA, empA2, empB}
	users := []int64{w.users["admin"], w.users["empA"], w.users["empB"]}
	exec := func(kind, q string, args ...any) {
		t.Helper()
		res, err := db.Write().ExecContext(ctx, q, args...)
		if err != nil {
			t.Fatalf("%s を入れられません: %v", kind, err)
		}
		id, _ := res.LastInsertId()
		w.ids[kind] = append(w.ids[kind], id)
	}
	// 種類ごとに 24 件（部署・担当・作った人を散らし、一部は削除済み）
	for i := 0; i < 24; i++ {
		d, e, u := depts[i%3], emps[i%3], users[i%3]
		del := any(nil)
		if i%7 == 0 {
			del = now
		}
		exec("customer", `INSERT INTO customer (code, name, note, department_id, staff_employee_id, deleted_at,
            created_at, created_by, updated_at) VALUES (?, ?, '横断の確かめ', ?, ?, ?, ?, ?, ?)`,
			fmt.Sprintf("CU%03d", i), fmt.Sprintf("顧客%03d", i), d, e, del, now, u, now)
		exec("quote", `INSERT INTO quote (quote_no, customer_id, subject, quoted_on, status, staff_employee_id, department_id,
            subtotal, tax_total, total, note, deleted_at, created_at, created_by, updated_at)
            VALUES (?, ?, '横断の確かめの見積', '2026-01-05', 'draft', ?, ?, 1000, 0, 1000, '横断の確かめ', ?, ?, ?, ?)`,
			fmt.Sprintf("Q%03d", i), w.ids["customer"][0], e, d, del, now, u, now)
		exec("sales_order", `INSERT INTO sales_order (order_no, customer_id, subject, ordered_on, status, staff_employee_id,
            department_id, total, deleted_at, created_at, created_by, updated_at)
            VALUES (?, ?, '横断の確かめの受注', '2026-01-06', 'open', ?, ?, 2000, ?, ?, ?, ?)`,
			fmt.Sprintf("SO%03d", i), w.ids["customer"][0], e, d, del, now, u, now)
		exec("project", `INSERT INTO project (project_no, name, customer_id, manager_employee_id, department_id, status,
            start_on, note, deleted_at, created_at, created_by, updated_at)
            VALUES (?, ?, ?, ?, ?, 'active', '2026-01-07', '横断の確かめ', ?, ?, ?, ?)`,
			fmt.Sprintf("PJ%03d", i), fmt.Sprintf("案件%03d", i), w.ids["customer"][0], e, d, del, now, u, now)
		priv := 0
		if i%5 == 0 {
			priv = 1
		}
		exec("schedule_event", `INSERT INTO schedule_event (title, start_at, end_at, scope, owner_employee_id, department_id,
            location, note, is_private, deleted_at, created_by, created_at, updated_at)
            VALUES ('横断の確かめの予定', '2026-01-08T01:00:00Z', '2026-01-08T02:00:00Z', 'personal', ?, ?, '会議室', '横断の確かめ', ?, ?, ?, ?, ?)`,
			e, d, priv, del, u, now, now)
		var bpDept any
		if i%2 == 0 {
			bpDept = d
		}
		exec("board_post", `INSERT INTO board_post (title, body, category, department_id, status, published_at,
            author_user_id, deleted_at, created_at, updated_at)
            VALUES (?, '横断の確かめ', 'info', ?, 'published', ?, ?, ?, ?, ?)`,
			fmt.Sprintf("お知らせ%03d", i), bpDept, now, u, del, now, now)
	}
	if err := rbac.RefreshAllIndividual(ctx, db); err != nil {
		t.Fatal(err)
	}
	w.s = newTestService(t, db, filepath.Join(t.TempDir(), "search"))
	return w
}

func (w *authWorld) principal(t *testing.T, name string) *rbac.Principal {
	t.Helper()
	p, err := rbac.LoadPrincipal(context.Background(), w.db.Read(), w.users[name])
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// 1 件ずつ渡す形と、ID の範囲で絞る形が、どの役割・どの種類・どの絞り込みでも同じ結果になること。
func TestAuthorizePathsAgree(t *testing.T) {
	ctx := context.Background()
	w := newAuthWorld(t)
	tx, err := w.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	filters := []Filters{{}, {IncludeDeleted: true}, {DepartmentID: 0, Status: "draft"}}
	checked, nonEmpty := 0, 0
	for _, who := range []string{"admin", "empA", "empA2", "empB", "viewer"} {
		for kind, ids := range w.ids {
			k := kindByName(kind)
			if k == nil || k.IDOnly {
				continue
			}
			for _, f := range filters {
				env, err := w.s.newEnv(ctx, w.principal(t, who))
				if err != nil {
					t.Fatal(err)
				}
				env.q = tx
				env.includeDeleted = f.IncludeDeleted
				pred, err := env.pred(k)
				if err != nil {
					t.Fatal(err)
				}
				if pred.Where == "1=0" {
					continue
				}
				probe, pc, err := w.s.authorizeByProbe(env, k, pred, ids, f)
				if err != nil {
					t.Fatalf("%s/%s: %v", who, kind, err)
				}
				rng, rc, err := w.s.authorizeByRange(env, k, pred, ids, f)
				if err != nil {
					t.Fatalf("%s/%s: %v", who, kind, err)
				}
				if fmt.Sprint(probe) != fmt.Sprint(rng) || pc != rc {
					t.Errorf("%s・%s・%+v: 1 件ずつ %v(%v)・範囲 %v(%v)", who, kind, f, probe, pc, rng, rc)
				}
				checked++
				if len(probe) > 0 {
					nonEmpty++
				}
			}
		}
	}
	if checked < 50 || nonEmpty < 20 {
		t.Fatalf("確かめの数が足りません（確かめ %d・見えたもの %d）", checked, nonEmpty)
	}
}

// ID の範囲で絞る問い合わせが、主キーの索引を使っていること（表を丸ごと読んでいないこと）。
func TestAuthorizeRangeUsesPrimaryKey(t *testing.T) {
	ctx := context.Background()
	w := newAuthWorld(t)
	for kind, ids := range w.ids {
		k := kindByName(kind)
		if k == nil || k.IDOnly {
			continue
		}
		env, err := w.s.newEnv(ctx, w.principal(t, "empA"))
		if err != nil {
			t.Fatal(err)
		}
		pred, err := env.pred(k)
		if err != nil {
			t.Fatal(err)
		}
		if pred.Where == "1=0" {
			continue
		}
		lo, hi := minMaxID(ids)
		rows, err := w.db.Read().QueryContext(ctx, "EXPLAIN QUERY PLAN "+authRangeQuery(k, pred, Filters{}),
			append([]any{lo, hi}, pred.Args...)...)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		used := false
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s の実行計画: %s", kind, detail)
			if strings.HasPrefix(detail, "SEARCH "+k.Alias+" USING INTEGER PRIMARY KEY") {
				used = true
			}
			if strings.HasPrefix(detail, "SCAN "+k.Alias+" ") || detail == "SCAN "+k.Alias {
				t.Errorf("%s: 表を丸ごと読んでいます: %s", kind, detail)
			}
		}
		_ = rows.Close()
		if !used {
			t.Errorf("%s: 主キーの索引を使っていません", kind)
		}
	}
}

// 範囲で絞る形を使っても、検索の結果（件数・並び・中身）が、1 件ずつ確かめる形と同じになること。
func TestSearchSameWithRangeAuthorization(t *testing.T) {
	ctx := context.Background()
	w := newAuthWorld(t)
	run := func() map[string]string {
		out := map[string]string{}
		for _, who := range []string{"admin", "empA", "empA2", "empB", "viewer"} {
			for _, f := range []Filters{{}, {IncludeDeleted: true}} {
				res, err := w.s.Search(ctx, w.principal(t, who), Request{Q: "横断の確かめ", PerPage: 50, Filters: f})
				if err != nil {
					t.Fatalf("%s: %v", who, err)
				}
				var b []byte
				for _, g := range res.Groups {
					b = append(b, fmt.Sprintf("%s:%d:%v|", g.Kind, g.Total, g.Capped)...)
					for _, it := range g.Items {
						b = append(b, fmt.Sprintf("%d,", it.ID)...)
					}
				}
				out[fmt.Sprintf("%s/%v", who, f.IncludeDeleted)] = string(b)
			}
		}
		return out
	}
	saved := idSetMinCandidates
	t.Cleanup(func() { idSetMinCandidates = saved })

	idSetMinCandidates = 1 << 30 // 1 件ずつ確かめる形だけ
	probe := run()
	idSetMinCandidates = 1 // 範囲で絞る形・見てよい ID の一覧を使う
	other := run()
	if len(probe) == 0 {
		t.Fatal("結果がありません")
	}
	empty := 0
	for key, want := range probe {
		if other[key] != want {
			t.Errorf("%s: 1 件ずつ %q・切り替えたあと %q", key, want, other[key])
		}
		if want == "" {
			empty++
		}
	}
	if empty > len(probe)/2 {
		t.Fatalf("見えたものが少なすぎて確かめになりません（空 %d / %d）", empty, len(probe))
	}
}

// ID の範囲で絞る形で、**範囲の途中に「見てはいけない ID」が混ざっている**ときも、権限の判定が正しいままであること。
//   - 範囲の中の、見てはいけない記録（ほかの部署のもの）が、結果にも件数にも入らない
//   - 範囲に入るだけで候補ではない ID（＝余分な ID）も、結果に入らない
func TestAuthorizeRangeExcludesForbiddenIDsInsideRange(t *testing.T) {
	ctx := context.Background()
	w := newAuthWorld(t)
	k := kindByName("customer")
	if k == nil {
		t.Fatal("お客様の種類がありません")
	}
	all := append([]int64(nil), w.ids["customer"]...)
	if len(all) < 10 {
		t.Fatalf("確かめるには記録が足りません: %d", len(all))
	}
	env, err := w.s.newEnv(ctx, w.principal(t, "empA"))
	if err != nil {
		t.Fatal(err)
	}
	env.q = w.db.Read()
	pred, err := env.pred(k)
	if err != nil {
		t.Fatal(err)
	}
	f := Filters{}

	// (1) 候補は全件。見てよいのは自部署のものだけなので、範囲の途中に見てはいけない ID が混ざる
	if !idRange(all) {
		t.Fatal("候補が ID の範囲に詰まっていません（範囲で絞る形を通りません）")
	}
	probe, pc, err := w.s.authorizeByProbe(env, k, pred, all, f)
	if err != nil {
		t.Fatal(err)
	}
	rng, rc, err := w.s.authorizeByRange(env, k, pred, all, f)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(probe) != fmt.Sprint(rng) || pc != rc {
		t.Fatalf("結果が違います: 1 件ずつ %v(%v)・範囲 %v(%v)", probe, pc, rng, rc)
	}
	if len(probe) == 0 || len(probe) == len(all) {
		t.Fatalf("見える・見えないが混ざっていません（見えた %d / 候補 %d）", len(probe), len(all))
	}
	ok := map[int64]bool{}
	for _, id := range rng {
		ok[id] = true
	}
	lo, hi := minMaxID(all)
	inside := 0
	for _, id := range all {
		if !ok[id] && id > lo && id < hi {
			inside++
		}
	}
	if inside == 0 {
		t.Fatal("範囲の途中に、見てはいけない ID がありません（確かめになりません）")
	}

	// (2) 候補を 1 つおきにして、「範囲には入るが候補ではない ID」を作る。結果は候補の中だけ
	var every2 []int64
	for i, id := range all {
		if i%2 == 0 {
			every2 = append(every2, id)
		}
	}
	cand := map[int64]bool{}
	for _, id := range every2 {
		cand[id] = true
	}
	probe2, pc2, err := w.s.authorizeByProbe(env, k, pred, every2, f)
	if err != nil {
		t.Fatal(err)
	}
	rng2, rc2, err := w.s.authorizeByRange(env, k, pred, every2, f)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(probe2) != fmt.Sprint(rng2) || pc2 != rc2 {
		t.Fatalf("候補を 1 つおきにしたときの結果が違います: 1 件ずつ %v・範囲 %v", probe2, rng2)
	}
	for _, id := range rng2 {
		if !cand[id] {
			t.Errorf("候補にない ID %d が結果に入りました（範囲に入っただけの ID）", id)
		}
	}
	if len(rng2) == 0 {
		t.Fatal("1 つおきの候補で何も見えません（確かめになりません）")
	}
}
