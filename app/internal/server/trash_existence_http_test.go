package server_test

// ごみ箱の削除の確かめ・まとめての削除の確かめ・ごみ箱から戻す・完全削除の確かめは、ほかの部署の記録が有るか・ごみ箱にあるかを知らせない
// （R-25。組み立ては trash_http_test.go）。

import (
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/trash"
)

// 自部署の範囲の人にとって、ほかの部署の案件が「ごみ箱にある」「ある（範囲の外）」「無い」は、どれも同じ 404（状態・コード・文がバイトまで同じ）。
// ごみ箱の記録の番号でも、見られないごみ箱の記録と無いごみ箱の記録は、戻す・完全削除の確かめで同じ 404。
func TestTrashDoesNotRevealOtherDepartmentsRecords(t *testing.T) {
	e := newTrashEnv(t)
	other := testfixture.Department(t, e.h.db, "TB", "製造部", 0)
	now := trashNow()
	hidden := e.insert(t, `INSERT INTO project (project_no, name, department_id, created_at, updated_at) VALUES ('P-HID1', '製造部の案件', ?, ?, ?)`,
		other, now, now)
	live := e.insert(t, `INSERT INTO project (project_no, name, department_id, created_at, updated_at) VALUES ('P-HID2', '製造部の案件その2', ?, ?, ?)`,
		other, now, now)
	tid := e.deleteOK(t, e.admin, fmt.Sprintf("/api/projects/%d", hidden), nil)
	absent, absentTrash := live+1000, tid+1000

	// 総務部の人: 案件を見る・削除する・ごみ箱から戻す・完全に削除する権限（範囲は自部署）
	for _, perm := range []string{rbac.PermProjectRead, rbac.PermProjectDelete, rbac.PermTrashRestore, rbac.PermTrashPurge} {
		e.exec(t, `INSERT OR REPLACE INTO role_permission (role_id, permission, scope) SELECT id, ?, 'department' FROM role WHERE code = 'employee'`, perm)
	}
	u := e.h.userWithRole("scoped1", "employee", e.dept)
	same := func(what string, a, b response) {
		t.Helper()
		if a.status != http.StatusNotFound || a.status != b.status || string(a.body) != string(b.body) {
			t.Errorf("%s: %d %s ／ %d %s（同じ 404 のはず）", what, a.status, a.body, b.status, b.body)
		}
	}

	check := func(id int64) response {
		return u.do("GET", fmt.Sprintf("/api/trash/check?kind=%s&id=%d", trash.KindProject, id), nil)
	}
	same("削除の確かめ: 見られないごみ箱の記録 と 無い記録", check(hidden), check(absent))
	same("削除の確かめ: 範囲の外の記録 と 無い記録", check(live), check(absent))

	var bulk struct {
		WillRemain []struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
			Remedy string `json:"remedy"`
		} `json:"will_remain"`
	}
	r := u.do("POST", "/api/trash/bulk-check", map[string]any{"items": []map[string]any{
		{"kind": trash.KindProject, "id": hidden}, {"kind": trash.KindProject, "id": absent}}})
	mustStatus(t, r, http.StatusOK, "まとめての削除の確かめ")
	r.decode(t, &bulk)
	if len(bulk.WillRemain) != 2 || bulk.WillRemain[0] != bulk.WillRemain[1] || bulk.WillRemain[0].Code != "not_found" {
		t.Errorf("まとめての削除の確かめ（見られないごみ箱の記録 と 無い記録）: %+v（同じ理由のはず）", bulk.WillRemain)
	}

	restore := func(id int64) response {
		return u.do("POST", fmt.Sprintf("/api/trash/%d/restore", id), map[string]any{})
	}
	same("ごみ箱から戻す: 見られないごみ箱の記録 と 無いごみ箱の記録", restore(tid), restore(absentTrash))
	preview := func(id int64) response {
		return u.do("POST", "/api/trash/purge-preview", map[string]any{"ids": []int64{id}})
	}
	same("完全削除の確かめ: 見られないごみ箱の記録 と 無いごみ箱の記録", preview(tid), preview(absentTrash))
}
