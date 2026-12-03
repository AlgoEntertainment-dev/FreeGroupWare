package server_test

// 添付ファイルは、添付先の記録を見られる人だけが見られる（社員・申請も、詳しい画面と同じ範囲。R-25）。

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
)

// 社員を見る・申請を見るの範囲を「自部署」にした人は、ほかの部署の社員の添付・見られない申請の添付を、一覧でも取り出しでも見られない
// （ID を直接指定しても 404）。自部署の社員の添付・自分の申請の添付は、これまでどおり見られる。
func TestAttachmentsFollowTheOwnerRecordsScope(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Employee, true, nil); err != nil {
		t.Fatal(err)
	}
	deptA := testfixture.Department(t, h.db, "AA", "総務部", 0)
	deptB := testfixture.Department(t, h.db, "BB", "製造部", 0)
	empB := testfixture.Employee(t, h.db, "B001", "製造", "次郎", deptB)
	approverB := testfixture.User(t, h.db, "appB", "承認三郎", testfixture.Employee(t, h.db, "B002", "承認", "三郎", deptB), "approver")
	testfixture.User(t, h.db, "reqB", "申請次郎", empB, "employee")
	if _, err := h.db.Write().ExecContext(ctx, `
        INSERT INTO approval_target_type (code, module_id, name, description, enabled, sort_order, created_at, updated_at)
        VALUES ('test_generic', 'core', 'テスト用の申請', '', 1, 999, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	testfixture.Route(t, h.db, "test_generic", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: approverB})

	// 総務部・製造部の社員の役割: 社員を見る・申請を見る（範囲は自部署）・添付を見る
	for perm, scope := range map[string]string{rbac.PermEmployeeRead: "department", rbac.PermApprovalRead: "department", rbac.PermAttachmentRead: "all"} {
		if _, err := h.db.Write().ExecContext(ctx, `INSERT OR REPLACE INTO role_permission (role_id, permission, scope) SELECT id, ?, ? FROM role WHERE code = 'employee'`,
			perm, scope); err != nil {
			t.Fatal(err)
		}
	}
	reqB := h.login("reqB", testfixture.TestPassword)
	res := reqB.do("POST", "/api/approvals", map[string]any{"target_type": "test_generic", "target_id": 1, "title": "製造部の申請"})
	mustStatus(t, res, http.StatusCreated, "製造部の人の申請")
	var req struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &req)

	viewer := h.userWithRole("viewA", "employee", deptA)
	var adminID, empA int64
	if err := h.db.Read().QueryRow(`SELECT id FROM app_user WHERE login_id = 'admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if err := h.db.Read().QueryRow(`SELECT id FROM employee WHERE employee_no = 'EviewA'`).Scan(&empA); err != nil {
		t.Fatal(err)
	}
	attach := func(ownerType string, ownerID int64, stored string) int64 {
		t.Helper()
		r, err := h.db.Write().ExecContext(ctx, `INSERT INTO attachment (owner_type, owner_id, original_name, stored_name, ext, size_bytes, content_type,
            uploaded_by, uploaded_at) VALUES (?, ?, '資料.pdf', ?, '.pdf', 10, 'application/pdf', ?, '2026-09-16T00:00:00Z')`, ownerType, ownerID, stored, adminID)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := r.LastInsertId()
		return id
	}
	attEmpB := attach("employee", empB, "202609/scopeemp0b.pdf")
	attEmpA := attach("employee", empA, "202609/scopeemp0a.pdf")
	attReq := attach("approval_request", req.ID, "202609/scopereq01.pdf")

	for _, c := range []struct{ what, path string }{
		{"ほかの部署の社員の添付の一覧", fmt.Sprintf("/api/attachments?owner_type=employee&owner_id=%d", empB)},
		{"ほかの部署の社員の添付の取り出し", fmt.Sprintf("/api/attachments/%d/download", attEmpB)},
		{"見られない申請の添付の一覧", fmt.Sprintf("/api/attachments?owner_type=approval_request&owner_id=%d", req.ID)},
		{"見られない申請の添付の取り出し", fmt.Sprintf("/api/attachments/%d/download", attReq)},
	} {
		if r := viewer.do("GET", c.path, nil); r.status != http.StatusNotFound {
			t.Errorf("%s: %d %s（404 のはず）", c.what, r.status, r.body)
		}
	}

	// 見られる記録の添付は、これまでどおり見られる
	var list struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	r := viewer.do("GET", fmt.Sprintf("/api/attachments?owner_type=employee&owner_id=%d", empA), nil)
	mustStatus(t, r, http.StatusOK, "自部署の社員の添付の一覧")
	r.decode(t, &list)
	if len(list.Items) != 1 || list.Items[0].ID != attEmpA {
		t.Errorf("自部署の社員の添付: %+v", list.Items)
	}
	r = reqB.do("GET", fmt.Sprintf("/api/attachments?owner_type=approval_request&owner_id=%d", req.ID), nil)
	mustStatus(t, r, http.StatusOK, "申請した本人の、自分の申請の添付の一覧")
	r.decode(t, &list)
	if len(list.Items) != 1 || list.Items[0].ID != attReq {
		t.Errorf("自分の申請の添付: %+v", list.Items)
	}
}
