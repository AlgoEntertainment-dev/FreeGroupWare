package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// ものづくり・管理の記録の見る範囲（R-25）の、総当たり（ops_scope_matrix_http_test.go）では
// 当たらない経路と場面。総当たりは「役割 × 範囲 × 人」を静かな状態で確かめるので、ここでは次を確かめる。
//
//   - ページ送りと件数（total）… 1 ページに収まらない大きさで送っても、どのページにも範囲の外が出ない。
//     件数は範囲の中だけを数える（総当たりは per_page=500 の 1 ページしか見ていない）
//   - ID を直接指定する経路 … 範囲の外の ID が、範囲の中の ID のあいだに混ざっても、その 1 件だけを断る
//     （前後の見られる記録まで落とさない・断りの文に範囲の外の名前と番号を出さない）
//   - 部署を変えた直後 … 次の要求から、新しい部署の範囲になる（古い部署のものが見えたままにならない）
//   - 兼務（役割を 2 つ持つ）… 広い方の範囲が効く。狭い役割だけに戻せば狭まる
//   - 代理（承認の代理）… 代理を受けても、ものづくり・管理の見る範囲は広がらない
//   - 無効にした直後・消した直後 … どの経路でも断る（内部の誤り〈500〉にしない）
//   - 索引を作り直している最中の横断検索 … 範囲の外が出ない
//
// どれも画面ではなく API の応答で確かめる（画面で隠すのではなく、親機が絞る・断ることの確かめ）。
// ---------------------------------------------------------------------------

// opsPage は、ページを送る一覧の応答。
type opsPage struct {
	Items   []opsRow `json:"items"`
	Total   int      `json:"total"`
	Page    int      `json:"page"`
	PerPage int      `json:"per_page"`
}

// pagePaths は、ページを送って確かめる一覧（経路と、そこに出る記録の種類）。
var opsPagePaths = []struct {
	kind string
	path string
}{
	{"project", "/api/projects?per_page=2&page=%d"},
	{"claim", "/api/claims?per_page=2&page=%d"},
	{"stock_move", "/api/stock/moves?per_page=2&page=%d"},
}

// 一覧をページで送っても、どのページにも範囲の外が出ず、件数（total）も範囲の中だけを数える。
func TestOpsScopePagingAndTotalStayInScope(t *testing.T) {
	m := newOpsMatrix(t)
	m.setRole("employee")
	for _, scope := range []string{"department", "department_tree", "self"} {
		m.setScope("employee", scope)
		for _, who := range m.people {
			if who.login == "r-indiv" {
				continue
			}
			for _, p := range opsPagePaths {
				want := m.expected(scope, who, p.kind)
				got := map[int64]bool{}
				total := -1
				for page := 1; page <= 50; page++ {
					var out opsPage
					if st, _ := m.get(who.c, fmt.Sprintf(p.path, page), &out); st != http.StatusOK {
						t.Fatalf("%s/%s: %s の %d ページ目が %d", scope, who.login, p.kind, page, st)
					}
					if page == 1 {
						total = out.Total
					} else if out.Total != total {
						t.Errorf("%s/%s: %s の件数がページで変わりました（%d → %d）", scope, who.login, p.kind, total, out.Total)
					}
					for id := range rowIDs(out.Items) {
						got[id] = true
					}
					// 範囲の外が 1 件でも出ていないか、ページごとに見る
					for _, r := range m.records(p.kind) {
						if !want[r.id] && rowIDs(out.Items)[r.id] {
							t.Errorf("%s/%s: %s の %d ページ目に、見えないはずの %s が出ました", scope, who.login, p.kind, page, r.key)
						}
					}
					if len(out.Items) < 2 {
						break
					}
				}
				m.same(fmt.Sprintf("%s/%s ページを送った %s", scope, who.login, p.kind), p.kind, got, want)
				// 件数は、この試験で入れた記録のぶんだけ、範囲の中の数と合う（ほかの試験データは入れていない）
				if total != len(got) {
					t.Errorf("%s/%s: %s の件数が %d（ページを送って集めたのは %d 件）", scope, who.login, p.kind, total, len(got))
				}
			}
		}
	}
}

// opsDirectPaths は、ID を直接指定する経路（%d に記録の ID）。
var opsDirectPaths = []struct {
	kind string
	path string
}{
	{"project", "/api/projects/%d"},
	{"project", "/api/projects/%d/tasks"},
	{"project", "/api/projects/%d/cost"},
	{"claim", "/api/claims/%d"},
	{"item", "/api/items/%d"},
	{"equipment", "/api/equipment/%d"},
	{"vehicle", "/api/vehicles/%d"},
}

// 範囲の外の ID が、範囲の中の ID のあいだに混ざっても、その 1 件だけを断る。
// 断りの文に、範囲の外の記録の名前・案件の番号を出さない。
func TestOpsScopeMixedIDsRefusedOneByOne(t *testing.T) {
	m := newOpsMatrix(t)
	m.setRole("employee")
	who := m.byLogin["r-sato"] // 営業部
	// 部署を持たない種類（品目・車両）は、自部署の範囲では全部が見えるので、
	// 範囲の外が出る「自分のみ」も合わせて回す
	tried := 0
	for _, scope := range []string{"department", "self"} {
		m.setScope("employee", scope)
		for _, p := range opsDirectPaths {
			want := m.expected(scope, who, p.kind)
			var inside, outside []*opsRecord
			for _, r := range m.records(p.kind) {
				if want[r.id] {
					inside = append(inside, r)
				} else {
					outside = append(outside, r)
				}
			}
			if len(inside) == 0 || len(outside) == 0 {
				continue // この範囲では、中と外がそろわない（別の範囲で確かめる）
			}
			tried++
			// 中 → 外 → 中 の順に開く。外の 1 件だけが 404 で、そのあとの中の記録はそのまま開ける
			for i, r := range []*opsRecord{inside[0], outside[0], inside[len(inside)-1]} {
				st, body := m.get(who.c, fmt.Sprintf(p.path, r.id), nil)
				label := fmt.Sprintf("%s/%s（%d 番目・%s）", scope, p.path, i+1, r.key)
				if want[r.id] {
					if st != http.StatusOK {
						t.Errorf("%s: 見られるはずが %d", label, st)
					}
					continue
				}
				if st != http.StatusNotFound {
					t.Errorf("%s: 範囲の外が %d（404 のはず）", label, st)
				}
				m.noProjectLeak(label+" の断り", scope, who, body)
				if strings.Contains(body, opsMark(r.key)) {
					t.Errorf("%s: 断りの文に、範囲の外の目印が出ました: %s", label, body)
				}
				if r.no != "" && strings.Contains(body, r.no) {
					t.Errorf("%s: 断りの文に、範囲の外の案件の番号 %s が出ました: %s", label, r.no, body)
				}
			}
		}
	}
	if tried < len(opsDirectPaths) {
		t.Fatalf("混ざった並びを確かめられた経路が %d 件しかありません（%d 件の経路のうち）", tried, len(opsDirectPaths))
	}
}

// 部署を変えた直後は、次の要求から新しい部署の範囲になる（古い部署の記録が見えたままにならない）。
func TestOpsScopeFollowsDepartmentChangeImmediately(t *testing.T) {
	m := newOpsMatrix(t)
	m.setRole("employee")
	m.setScope("employee", "department")
	who := m.byLogin["r-sato"] // 営業部

	before := map[int64]bool{}
	var list opsPage
	m.get(who.c, "/api/projects?per_page=500", &list)
	for id := range rowIDs(list.Items) {
		before[id] = true
	}
	m.same("部署を変える前の案件", "project", before, m.expected("department", who, "project"))

	// 営業部 → 製造部（ログインし直さない。同じセッションのまま）
	m.exec(`UPDATE employee SET department_id = ?, updated_at = ? WHERE id = ?`, m.dM, timeutil.NowString(), who.emp)
	who.dept = m.dM
	m.empDept[who.emp] = m.dM

	after := map[int64]bool{}
	var list2 opsPage
	m.get(who.c, "/api/projects?per_page=500", &list2)
	for id := range rowIDs(list2.Items) {
		after[id] = true
	}
	m.same("部署を変えた直後の案件", "project", after, m.expected("department", who, "project"))

	// 古い部署（営業部）だけの記録が、変えたあとも見えたままになっていないこと
	for _, r := range m.records("project") {
		if r.dept == m.dS && !m.expected("department", who, "project")[r.id] && after[r.id] {
			t.Errorf("部署を変えたのに、古い部署の案件 %s が見えたままです", r.key)
		}
	}
	if len(before) == len(after) && len(before) > 0 {
		var same bool = true
		for id := range before {
			if !after[id] {
				same = false
			}
		}
		if same {
			t.Errorf("部署を変えても、見える案件が変わりませんでした（試験のデータが足りません）")
		}
	}
}

// 兼務（役割を 2 つ持つ）は、広い方の範囲が効く。狭い役割だけに戻せば狭まる。
func TestOpsScopeUsesWidestOfConcurrentRoles(t *testing.T) {
	m := newOpsMatrix(t)
	m.setRole("employee")
	m.setScope("employee", "department")
	// もう 1 つの役割（同じ権限を全社の範囲で持つ）
	m.exec(`INSERT INTO role (code, name, description, is_system, sort_order, created_at, updated_at)
        VALUES ('ops_wide', '全社を見る役', '', 0, 91, ?, ?)`, m.now, m.now)
	for perm, sc := range opsBasicPerms {
		m.exec(`INSERT INTO role_permission (role_id, permission, scope) SELECT id, ?, ? FROM role WHERE code = 'ops_wide'`, perm, sc)
	}
	for _, perm := range opsMatrixPerms {
		m.exec(`INSERT INTO role_permission (role_id, permission, scope) SELECT id, ?, 'all' FROM role WHERE code = 'ops_wide'`, perm)
	}
	who := m.byLogin["r-sato"]

	narrow := map[int64]bool{}
	var l1 opsPage
	m.get(who.c, "/api/projects?per_page=500", &l1)
	for id := range rowIDs(l1.Items) {
		narrow[id] = true
	}
	m.same("兼務の前（自部署）", "project", narrow, m.expected("department", who, "project"))

	// 兼務にする（自部署の役割はそのまま、全社の役割を足す）
	m.exec(`INSERT INTO user_role (user_id, role_id) SELECT ?, id FROM role WHERE code = 'ops_wide'`, who.user)
	wide := map[int64]bool{}
	var l2 opsPage
	m.get(who.c, "/api/projects?per_page=500", &l2)
	for id := range rowIDs(l2.Items) {
		wide[id] = true
	}
	m.same("兼務のあいだ（広い方＝全社）", "project", wide, m.expected("all", who, "project"))

	// 広い方の役割を外すと、また自部署に戻る
	m.exec(`DELETE FROM user_role WHERE user_id = ? AND role_id = (SELECT id FROM role WHERE code = 'ops_wide')`, who.user)
	back := map[int64]bool{}
	var l3 opsPage
	m.get(who.c, "/api/projects?per_page=500", &l3)
	for id := range rowIDs(l3.Items) {
		back[id] = true
	}
	m.same("兼務をやめたあと（自部署）", "project", back, m.expected("department", who, "project"))
}

// 承認の代理を受けても、ものづくり・管理の見る範囲は広がらない（代理は承認のための仕組みで、範囲の設定ではない）。
func TestOpsScopeIgnoresApprovalDelegation(t *testing.T) {
	m := newOpsMatrix(t)
	m.setRole("employee")
	m.setScope("employee", "department")
	from, to := m.byLogin["r-tanaka"], m.byLogin["r-sato"] // 製造部 → 営業部

	before := map[int64]bool{}
	var l1 opsPage
	m.get(to.c, "/api/projects?per_page=500", &l1)
	for id := range rowIDs(l1.Items) {
		before[id] = true
	}

	now := timeutil.NowString()
	m.exec(`INSERT INTO approval_delegation (from_user_id, to_user_id, starts_on, ends_on, reason, created_at, updated_at, created_by, updated_by)
        VALUES (?, ?, date('now','-1 day'), date('now','+30 day'), '試験', ?, ?, ?, ?)`,
		from.user, to.user, now, now, m.admin, m.admin)

	after := map[int64]bool{}
	var l2 opsPage
	m.get(to.c, "/api/projects?per_page=500", &l2)
	for id := range rowIDs(l2.Items) {
		after[id] = true
	}
	m.same("代理を受けたあとの案件", "project", after, m.expected("department", to, "project"))
	for _, r := range m.records("project") {
		if r.dept == m.dM && after[r.id] && !before[r.id] {
			t.Errorf("代理を受けただけで、任せた人の部署の案件 %s が見えるようになりました", r.key)
		}
	}
}

// 無効にした直後・消した直後は、どの経路でも断る（内部の誤り〈500〉にしない・記録の中身を返さない）。
func TestOpsScopeInactiveOrDeletedUserIsRefused(t *testing.T) {
	paths := []string{"/api/projects?per_page=500", "/api/claims", "/api/stock/moves", "/api/projects/export?format=csv", "/api/dashboard"}

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"無効にした直後", `UPDATE app_user SET is_active = 0 WHERE id = ?`},
		// 実際の削除は is_active も 0 にするが、記録が食い違っていても中身を返さないことを確かめる
		{"消した直後（有効のまま消えた食い違いも含む）", `UPDATE app_user SET deleted_at = ? WHERE id = ?`},
	} {
		mm := newOpsMatrix(t)
		mm.setRole("employee")
		mm.setScope("employee", "all")
		who := mm.byLogin["r-suzuki"]
		if strings.Contains(tc.sql, "deleted_at") {
			mm.exec(tc.sql, timeutil.NowString(), who.user)
		} else {
			mm.exec(tc.sql, who.user)
		}
		for _, path := range paths {
			st, body := mm.get(who.c, path, nil)
			if st != http.StatusForbidden && st != http.StatusUnauthorized {
				t.Errorf("%s: %s が %d（403 か 401 のはず）: %s", tc.name, path, st, body)
			}
			for _, r := range mm.records("project") {
				if strings.Contains(body, opsMark(r.key)) {
					t.Errorf("%s: %s の断りに、案件 %s の中身が出ました", tc.name, path, r.key)
				}
			}
		}
	}
}

// 索引を作り直している最中でも、横断検索に範囲の外が出ない（索引ではなく、業務の DB の範囲で絞るため）。
func TestOpsScopeSearchDuringIndexRebuild(t *testing.T) {
	m := newOpsMatrix(t)
	m.setRole("employee")
	m.setScope("employee", "department")
	who := m.byLogin["r-sato"]

	// 索引を作り直す（管理者の指示）。作り直しの最中でも、あとでも、範囲の外は出ない
	admin := m.login("admin", adminPassword)
	if st := admin.do("POST", "/api/admin/search/reindex", map[string]any{}).status; st != http.StatusOK && st != http.StatusAccepted {
		t.Fatalf("索引の作り直しを始められません: %d", st)
	}
	for _, kind := range []string{"project", "claim", "work_log"} {
		hits, body := allHits(t, who.c, opsTerm, kind, nil)
		want := m.expected("department", who, kind)
		for _, r := range m.records(kind) {
			if !want[r.id] && hits[r.id] {
				t.Errorf("作り直しの最中の検索（%s）に、見えないはずの %s が出ました", kind, r.key)
			}
			if !want[r.id] && strings.Contains(body, opsMark(r.key)) {
				t.Errorf("作り直しの最中の検索（%s）の応答に、見えないはずの %s の目印が出ました", kind, r.key)
			}
		}
	}
}

// 範囲の外の ID を直接指定したときの断りが、無い ID の断りと見分けられない（あることを知らせない）。
func TestOpsScopeHiddenAndMissingLookAlike(t *testing.T) {
	m := newOpsMatrix(t)
	m.setRole("employee")
	m.setScope("employee", "department")
	who := m.byLogin["r-sato"]
	want := m.expected("department", who, "project")
	var hidden *opsRecord
	for _, r := range m.records("project") {
		if !want[r.id] {
			hidden = r
			break
		}
	}
	if hidden == nil {
		t.Fatal("範囲の外の案件がありません")
	}
	for _, path := range []string{"/api/projects/%d", "/api/projects/%d/tasks", "/api/projects/%d/cost", "/api/projects/%d/order-lines"} {
		_, hiddenBody := m.get(who.c, fmt.Sprintf(path, hidden.id), nil)
		_, missingBody := m.get(who.c, fmt.Sprintf(path, int64(9999999)), nil)
		if hiddenBody != missingBody {
			t.Errorf("%s: 範囲の外の断りと、無い ID の断りが違います\n範囲の外: %s\n無い ID: %s", path, hiddenBody, missingBody)
		}
	}
}

// 見る権限そのものが無い人は、どの経路でも断られる（範囲の問題ではなく、権限の問題として）。
func TestOpsScopeWithoutReadPermission(t *testing.T) {
	m := newOpsMatrix(t)
	m.setRole("employee")
	m.setScope("employee", "all")
	who := m.byLogin["r-suzuki"]
	// 案件を見る権限だけを外す
	m.exec(`DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = 'employee')`, rbac.PermProjectRead)
	for _, path := range []string{"/api/projects?per_page=500", "/api/projects/export?format=csv"} {
		st, body := m.get(who.c, path, nil)
		if st != http.StatusForbidden {
			t.Errorf("%s が %d（403 のはず）: %s", path, st, body)
		}
	}
	// 一覧が断られるのに、案件 1 件が開けてしまわないこと
	for _, r := range m.records("project") {
		if st, _ := m.get(who.c, fmt.Sprintf("/api/projects/%d", r.id), nil); st == http.StatusOK {
			t.Errorf("案件を見る権限が無いのに、案件 %s が開けました", r.key)
		}
	}
}
