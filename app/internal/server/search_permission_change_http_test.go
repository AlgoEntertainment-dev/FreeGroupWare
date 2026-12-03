package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 権限を変えた直後の検索。
//
// 横断検索の索引（doc・fts）には、見る権限の情報を持たせていない。見てよいかは、検索のたびに業務の DB の
// いまの決まりで確かめる。だから、権限を変えた直後（索引を作り直していなくても・反映待ちの変更があっても・
// 作り直しの最中でも）、権限の外のものは **結果・件数・抜粋のどこにも** 出てはいけない。
// ここでは、その「変えた直後」を、権限の取り上げ・部署の変更・予定の代理の解除・利用者の無効化・データの削除で確かめる。
//
// 画面（SearchPage）は、ここで確かめる `/api/search` の応答をそのまま並べるだけなので、
// 応答に出ないものは画面にも出ない（画面での確かめは、報告の「画面で確かめたこと」を参照）。
// ---------------------------------------------------------------------------

// searchText は、検索の応答（3 ページ分）をそのままの文字として返す（件数・抜粋も含めて目印を探すため）。
func searchText(t *testing.T, c *client, q string) (string, map[string]bool, map[string]int) {
	t.Helper()
	var body strings.Builder
	seen := map[string]bool{}
	totals := map[string]int{}
	for page := 1; page <= 3; page++ {
		res := c.do("POST", "/api/search", map[string]any{"q": q, "per_page": 50, "page": page})
		if res.status != http.StatusOK {
			t.Fatalf("検索に失敗しました: %d %s", res.status, res.errorMessage())
		}
		body.Write(res.body)
		var out searchResp
		res.decode(t, &out)
		for _, g := range out.Groups {
			totals[g.Kind] = g.Total
			for _, it := range g.Items {
				seen[fmt.Sprintf("%s/%d", g.Kind, it.ID)] = true
			}
		}
	}
	return body.String(), seen, totals
}

// mustNotSee は、目印・記録の番号・件数のどこにも出ないことを確かめる。
func mustNotSee(t *testing.T, w *sworld, c *client, who string, codes ...string) {
	t.Helper()
	text, seen, _ := searchText(t, c, commonTerm)
	for _, code := range codes {
		m := "印" + code
		kind := worldKinds[code[:2]]
		id := w.rec(code[:2], code[2:])
		if strings.Contains(text, m) {
			t.Errorf("%s の結果に、見てはいけない %s（%s）が出ました", who, m, kind)
		}
		if seen[fmt.Sprintf("%s/%d", kind, id)] {
			t.Errorf("%s の結果に、見てはいけない %s の %d が出ました", who, kind, id)
		}
		// 目印そのもので探しても出ない（件数にも出ない）
		res := c.do("POST", "/api/search", map[string]any{"q": m, "per_page": 50})
		var out searchResp
		res.decode(t, &out)
		if g := out.group(kind); g != nil {
			for _, it := range g.Items {
				if it.ID == id {
					t.Errorf("%s が、目印 %s で %s の %d を探せました", who, m, kind, id)
				}
			}
			if g.Total > 0 {
				t.Errorf("%s の %s の件数に、見てはいけないものが残っています: %d", who, kind, g.Total)
			}
		}
	}
}

// mustSee は、見えるはずのものが出ることを確かめる（狭めすぎていないこと）。
func mustSee(t *testing.T, w *sworld, c *client, who string, codes ...string) {
	t.Helper()
	_, seen, _ := searchText(t, c, commonTerm)
	for _, code := range codes {
		kind := worldKinds[code[:2]]
		if !seen[fmt.Sprintf("%s/%d", kind, w.rec(code[:2], code[2:]))] {
			t.Errorf("%s に、見えるはずの 印%s（%s）が出ません", who, code, kind)
		}
	}
}

// 権限を取り上げた直後（索引はそのまま）に、その種類が結果・件数・抜粋のどこにも出ないこと。
func TestSearchAfterPermissionRevokedHidesImmediately(t *testing.T) {
	w := newSearchWorld(t)
	empA := w.c["empA"]
	mustSee(t, w, empA, "empA（取り上げる前）", "cuA", "qtA")

	// 一般社員の役割から「お客様を見る」権限を取り上げる（索引は作り直さない）
	w.exec(`DELETE FROM role_permission WHERE permission = 'sales.customer:read'
        AND role_id = (SELECT id FROM role WHERE code = 'employee')`)
	if err := rbac.RefreshAllIndividual(context.Background(), w.h.db); err != nil {
		t.Fatal(err)
	}
	// 反映待ちの変更も作る（索引の更新待ちのあいだでも漏れないこと）
	w.exec(`UPDATE customer SET note = note || ' 追記', updated_at = ? WHERE id = ?`, timeutil.NowString(), w.rec("cu", "A"))

	mustNotSee(t, w, empA, "権限を取り上げた empA", "cuA")
	mustSee(t, w, empA, "権限を取り上げた empA", "qtA") // ほかの種類は見えたまま
}

// handOverToColleague は、部署 A の記録の担当を、同じ部署のべつの社員（伊藤二郎）に移す。
// 販売の記録は「自部署のもの」だけでなく「自分が担当のもの」も見えるので、部署を変える確かめでは、
// 担当を外しておかないと「担当だから見える」のか「部署だから見える」のかが分けられないため。
func handOverToColleague(w *sworld) {
	w.exec(`UPDATE customer SET staff_employee_id = ? WHERE id = ?`, w.emp["A2"], w.rec("cu", "A"))
	w.exec(`UPDATE quote SET staff_employee_id = ? WHERE id = ?`, w.emp["A2"], w.rec("qt", "A"))
	w.exec(`UPDATE sales_order SET staff_employee_id = ? WHERE id = ?`, w.emp["A2"], w.rec("so", "A"))
}

// 部署を変えた直後に、前の部署のものが出ず、新しい部署のものが出ること。
func TestSearchAfterDepartmentChangeHidesImmediately(t *testing.T) {
	w := newSearchWorld(t)
	empA := w.c["empA"]
	handOverToColleague(w)
	mustSee(t, w, empA, "empA（部署を変える前）", "cuA", "qtA", "soA")
	mustNotSee(t, w, empA, "empA（部署を変える前）", "cuB", "qtB", "soB")

	// 青木一郎を営業部から開発部へ移す（索引は作り直さない）
	w.exec(`UPDATE employee SET department_id = ?, updated_at = ? WHERE id = ?`, w.deptB, timeutil.NowString(), w.emp["A1"])

	mustNotSee(t, w, empA, "部署を変えた empA", "cuA", "qtA", "soA")
	mustSee(t, w, empA, "部署を変えた empA", "cuB", "qtB", "soB")
}

// 予定の代理を解除した直後に、任されていた人の非公開の予定が出ないこと。
func TestSearchAfterScheduleDelegationRevokedHidesImmediately(t *testing.T) {
	w := newSearchWorld(t)
	empA := w.c["empA"]
	now := timeutil.NowString()

	// 上田三郎（開発部）が、青木一郎に「非公開の予定の中身も見せる」で任せる
	w.exec(`INSERT INTO schedule_delegation (owner_user_id, delegate_user_id, level, include_private, created_at, updated_at,
        created_by) VALUES (?, ?, 'view', 1, ?, ?, ?)`, w.user["empB"], w.user["empA"], now, now, w.user["empB"])
	mustSee(t, w, empA, "任された empA", "evB")

	// 解除する（索引は作り直さない）
	w.exec(`DELETE FROM schedule_delegation WHERE owner_user_id = ? AND delegate_user_id = ?`, w.user["empB"], w.user["empA"])
	mustNotSee(t, w, empA, "代理を解除された empA", "evB")
}

// 利用者を無効にした直後に、その人の検索が断られること（結果が返らないこと）。
func TestSearchAfterUserDeactivatedIsRefused(t *testing.T) {
	w := newSearchWorld(t)
	empA := w.c["empA"]
	mustSee(t, w, empA, "empA（無効にする前）", "cuA")

	w.exec(`UPDATE app_user SET is_active = 0, updated_at = ? WHERE id = ?`, timeutil.NowString(), w.user["empA"])

	res := empA.do("POST", "/api/search", map[string]any{"q": commonTerm, "per_page": 50})
	if res.status == http.StatusOK {
		t.Fatalf("無効にした利用者の検索が通りました: %d %s", res.status, string(res.body))
	}
	if strings.Contains(string(res.body), "印cuA") {
		t.Error("無効にした利用者の応答に、記録の中身が出ました")
	}
}

// 記録を削除した直後に、ごみ箱を見る権限の無い人の結果・件数・抜粋のどこにも出ないこと。
func TestSearchAfterDeleteHidesImmediately(t *testing.T) {
	w := newSearchWorld(t)
	empA := w.c["empA"]
	mustSee(t, w, empA, "empA（削除する前）", "cuA")

	w.exec(`UPDATE customer SET deleted_at = ?, updated_at = ? WHERE id = ?`,
		timeutil.NowString(), timeutil.NowString(), w.rec("cu", "A"))

	mustNotSee(t, w, empA, "削除したあとの empA", "cuA")
	// 「削除済みを含む」を選んでも、ごみ箱を見る権限が無ければ断られる
	// （本人ごとのごみ箱を持つ種類（社内メール）は本人のデータなので、ここではお客様だけにしぼって確かめる）
	res := empA.do("POST", "/api/search", map[string]any{
		"q": commonTerm, "kinds": []string{"customer"}, "filters": map[string]any{"include_deleted": true}})
	if res.status == http.StatusOK {
		t.Errorf("ごみ箱の権限が無いのに「削除済みを含む」が通りました: %s", string(res.body))
	}
}

// 索引を作り直している最中でも、権限を変えた直後の決まりが守られること。
func TestSearchDuringReindexKeepsPermissionChanges(t *testing.T) {
	w := newSearchWorld(t)
	empA := w.c["empA"]
	handOverToColleague(w)

	// 権限を変える（部署の付け替え）
	w.exec(`UPDATE employee SET department_id = ?, updated_at = ? WHERE id = ?`, w.deptB, timeutil.NowString(), w.emp["A1"])

	// 作り直しを始める（作り直しのあいだも、いまの索引で探せる）
	if res := w.c["admin"].do("POST", "/api/admin/search/reindex", nil); res.status != http.StatusOK && res.status != http.StatusAccepted {
		t.Fatalf("作り直しを始められません: %d %s", res.status, res.errorMessage())
	}
	for i := 0; i < 6; i++ {
		mustNotSee(t, w, empA, "作り直しの最中の empA", "cuA", "qtA")
		mustSee(t, w, empA, "作り直しの最中の empA", "cuB", "qtB")
	}
}
