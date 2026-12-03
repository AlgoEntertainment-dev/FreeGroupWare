package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 社内メールの宛先に部署を入れるの、口の試験
//
// 利用者は、パスワードを作らずに直接入れる（作ると 1 人ずつに時間がかかり、100 人の試験ができないため）。
// ---------------------------------------------------------------------------

// mailAddUser は、部署に属する利用者を 1 人足して ID を返す（画面からは使わない、試験のための近道）。
func mailAddUser(t *testing.T, h *harness, login string, dept int64) int64 {
	t.Helper()
	ctx := context.Background()
	emp := testfixture.Employee(t, h.db, "E"+login, login, "太郎", dept)
	now := timeutil.NowString()
	res, err := h.db.Write().ExecContext(ctx, `
        INSERT INTO app_user (login_id, display_name, employee_id, password_hash, password_changed_at, created_at, updated_at)
        VALUES (?, ?, ?, 'dummy', ?, ?, ?)`, login, login+"さん", emp, now, now, now)
	if err != nil {
		t.Fatalf("利用者 %s を作れません: %v", login, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	h.mailExec(t, `INSERT INTO user_role (user_id, role_id) SELECT ?, id FROM role WHERE code = 'employee'`, id)
	return id
}

// mailAddUsers は、部署に属する利用者を n 人足す。
func mailAddUsers(t *testing.T, h *harness, prefix string, dept int64, n int) []int64 {
	t.Helper()
	out := make([]int64, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, mailAddUser(t, h, fmt.Sprintf("%s%03d", prefix, i), dept))
	}
	return out
}

// mailDeptResp は、宛先に選べる部署の一覧の 1 行。
type mailDeptResp struct {
	ID                int64  `json:"id"`
	Name              string `json:"name"`
	ParentID          *int64 `json:"parent_id"`
	Count             int    `json:"count"`
	CountWithChildren int    `json:"count_with_children"`
}

// mailMessageDeptResp は、下書き・送ったメールに入れた部署。
type mailMessageDeptResp struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	IncludeChildren bool   `json:"include_children"`
	Count           int    `json:"count"`
	Sendable        int    `json:"sendable_count"`
	ExcludedCount   int    `json:"excluded_count"`
	Found           bool   `json:"found"`
}

type mailCountResp struct {
	Count           int                   `json:"count"`
	Limit           int                   `json:"limit"`
	LimitApplies    bool                  `json:"limit_applies"`
	OverLimit       bool                  `json:"over_limit"`
	IndividualCount int                   `json:"individual_count"`
	Departments     []mailMessageDeptResp `json:"departments"`
	Invalid         []mailPersonResp      `json:"invalid_recipients"`
	Excluded        []mailPersonResp      `json:"excluded"`
}

// 宛先の候補の口は、部署の一覧（ID・名前・親・送れる人の数）と、部署の人を返す。
func TestMailRecipientDepartmentsEndpoint(t *testing.T) {
	e := newMailEnv(t)
	first := testfixture.Department(t, e.h.db, "SALES1", "営業一課", e.dept)
	child := mailAddUser(t, e.h, "dept_child", first)

	var list struct {
		Items []mailDeptResp `json:"items"`
	}
	res := e.a.do("GET", "/api/mail/recipients?departments=1", nil)
	mailExpect(t, res, http.StatusOK, "部署の一覧")
	res.decode(t, &list)
	var sales, kids mailDeptResp
	for _, d := range list.Items {
		switch d.ID {
		case e.dept:
			sales = d
		case first:
			kids = d
		}
	}
	// 営業部には mail_a（自分）・mail_b・mail_c。自分は数えない
	if sales.Name != "営業部" || sales.Count != 2 || sales.CountWithChildren != 3 {
		t.Errorf("部署の人数: %+v", sales)
	}
	if kids.ParentID == nil || *kids.ParentID != e.dept || kids.Count != 1 {
		t.Errorf("配下の部署の行: %+v", kids)
	}

	// 部署の人（配下を含めるかは選べる）
	var people struct {
		Items []mailPersonResp `json:"items"`
	}
	res = e.a.do("GET", fmt.Sprintf("/api/mail/recipients?department=%d", e.dept), nil)
	mailExpect(t, res, http.StatusOK, "部署の人")
	res.decode(t, &people)
	if len(people.Items) != 2 {
		t.Errorf("その部署だけの人: %+v", people.Items)
	}
	res = e.a.do("GET", fmt.Sprintf("/api/mail/recipients?department=%d&children=1", e.dept), nil)
	mailExpect(t, res, http.StatusOK, "配下を含めた部署の人")
	res.decode(t, &people)
	if len(people.Items) != 3 {
		t.Errorf("配下を含めた人: %+v", people.Items)
	}
	found := false
	for _, p := range people.Items {
		if p.ID == child {
			found = true
		}
	}
	if !found {
		t.Error("配下の部署の人が出ていません")
	}
	// 無い部署は「無い」と同じ
	mailExpect(t, e.a.do("GET", "/api/mail/recipients?department=99999", nil), http.StatusNotFound, "無い部署")
}

// 宛先の人数を数える口は、1 人ずつ選んだ人と部署を展開し、重複を除いた実人数を返す（画面の「○／100 人」）。
func TestMailRecipientCountEndpoint(t *testing.T) {
	e := newMailEnv(t)
	e.h.mailExec(t, `UPDATE app_user SET is_active = 0 WHERE login_id = 'mail_c'`)

	var got mailCountResp
	res := e.a.do("POST", "/api/mail/recipients/count", map[string]any{
		"recipient_ids": []int64{e.bID},
		"departments":   []map[string]any{{"id": e.dept}},
	})
	mailExpect(t, res, http.StatusOK, "宛先の人数を数える")
	res.decode(t, &got)
	if got.Count != 1 || got.IndividualCount != 1 {
		t.Fatalf("重複を除いた人数: %+v", got)
	}
	if got.Limit != 100 || !got.LimitApplies || got.OverLimit {
		t.Errorf("上限の返し方: %+v", got)
	}
	if len(got.Departments) != 1 || got.Departments[0].Name != "営業部" ||
		got.Departments[0].Count != 0 || got.Departments[0].Sendable != 1 {
		t.Errorf("部署の数え方（mail_b はすでに選んでいる）: %+v", got.Departments)
	}
	if len(got.Excluded) != 1 || got.Excluded[0].ID != e.cID {
		t.Errorf("無効にした人を、除いた人として返していません: %+v", got.Excluded)
	}
	// 全員宛て送信の権限を持つ人には、上限が効かない
	e.h.grantRolePermission(t, "employee", rbac.PermMailSendAll)
	e.b = e.h.login("mail_b", testfixture.TestPassword)
	res = e.b.do("POST", "/api/mail/recipients/count", map[string]any{"recipient_ids": []int64{e.aID}})
	mailExpect(t, res, http.StatusOK, "全員宛ての権限を持つ人が数える")
	res.decode(t, &got)
	if got.LimitApplies || got.OverLimit {
		t.Errorf("全員宛て送信の権限を持つ人に上限が効いています: %+v", got)
	}
}

// 部署を宛先にした下書きは、送る時点で部署の人へ展開され、送ったあとも「営業部（2 人）」と分かる。
func TestMailDepartmentDraftSendAndView(t *testing.T) {
	e := newMailEnv(t)
	other := testfixture.Department(t, e.h.db, "GENERAL", "総務部", 0)
	mailAddUser(t, e.h, "dept_out", other) // 送れる人全員（全員宛ての決まり）に当たらないようにする

	var draft struct {
		mailDraftResp
		Departments   []mailMessageDeptResp `json:"departments"`
		ResolvedCount int                   `json:"resolved_count"`
	}
	res := e.a.do("POST", "/api/mail/drafts", map[string]any{
		"subject": "部署宛て", "body": "本文です。",
		"departments": []map[string]any{{"id": e.dept, "include_children": false}},
	})
	mailExpect(t, res, http.StatusCreated, "部署を入れた下書きを作る")
	res.decode(t, &draft)
	if len(draft.Departments) != 1 || draft.Departments[0].Name != "営業部" || !draft.Departments[0].Found {
		t.Fatalf("下書きの部署: %+v", draft.Departments)
	}
	if draft.ResolvedCount != 2 || draft.Departments[0].Count != 2 {
		t.Fatalf("下書きのいまの実人数: %+v", draft)
	}

	var sent struct {
		ID             int64                 `json:"id"`
		RecipientCount int                   `json:"recipient_count"`
		Departments    []mailMessageDeptResp `json:"departments"`
		Excluded       []mailPersonResp      `json:"excluded"`
	}
	res = e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", draft.ID), map[string]any{"version": draft.Version})
	mailExpect(t, res, http.StatusOK, "部署宛てに送る")
	res.decode(t, &sent)
	if sent.RecipientCount != 2 || len(sent.Departments) != 1 || sent.Departments[0].Count != 2 {
		t.Fatalf("送った結果: %+v", sent)
	}
	// 受け取った人の詳細にも、部署が出る
	var msg struct {
		RecipientCount int                   `json:"recipient_count"`
		Departments    []mailMessageDeptResp `json:"departments"`
	}
	res = e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", sent.ID), nil)
	mailExpect(t, res, http.StatusOK, "受け取ったメールを開く")
	res.decode(t, &msg)
	if len(msg.Departments) != 1 || msg.Departments[0].Name != "営業部" || msg.Departments[0].Count != 2 {
		t.Fatalf("受け取った人から見た部署: %+v", msg.Departments)
	}
	// 送ったあとに部署の名前を変えても、送ったメールの宛先と表示は変わらない
	e.h.mailExec(t, `UPDATE department SET name = '第一営業部' WHERE id = ?`, e.dept)
	res = e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", sent.ID), nil)
	mailExpect(t, res, http.StatusOK, "名前を変えたあとに開く")
	res.decode(t, &msg)
	if msg.Departments[0].Name != "営業部" || msg.RecipientCount != 2 {
		t.Errorf("送った時点の部署の名前が残っていません: %+v", msg)
	}
}

// 宛先は 100 人ちょうどまで。101 人は、送る前に断る（一部だけ送ることはしない）。
func TestMailSendLimitIs100People(t *testing.T) {
	e := newMailEnv(t)
	big := testfixture.Department(t, e.h.db, "BIG", "大部署", 0)
	ids := mailAddUsers(t, e.h, "dept_big", big, 105)

	// 100 人ちょうど
	d := e.a.mailDraft(t, ids[:100], "100 人ちょうど")
	mailExpect(t, e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version}),
		http.StatusOK, "100 人ちょうどを送る")

	// 101 人
	d = e.a.mailDraft(t, ids[:101], "101 人")
	res := e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version})
	mailExpect(t, res, http.StatusForbidden, "101 人を送る")
	code, fields, message := mailErr(res)
	if code != "mail_limit" || fields["count"] != "101" || fields["limit"] != "100" {
		t.Fatalf("断りの形: %s %v %s", code, fields, message)
	}
	// 送っていない（下書きのまま・箱の行も無い）
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_message WHERE id = ? AND status = 'draft'`, d.ID); n != 1 {
		t.Errorf("断ったのに送っています")
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ?`, d.ID); n != 0 {
		t.Errorf("断ったのに箱の行が増えています: %d", n)
	}

	// 部署を展開した結果の超過も断る（合計の人数を出す）
	res = e.a.do("POST", "/api/mail/drafts", map[string]any{
		"subject": "部署で超える", "body": "本文です。", "recipient_ids": []int64{e.bID, e.cID},
		"departments": []map[string]any{{"id": big}},
	})
	mailExpect(t, res, http.StatusCreated, "部署を入れた下書きを作る")
	var draft mailDraftResp
	res.decode(t, &draft)
	res = e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", draft.ID), map[string]any{"version": draft.Version})
	mailExpect(t, res, http.StatusForbidden, "部署で上限を超えて送る")
	code, fields, message = mailErr(res)
	if code != "mail_limit" || fields["count"] != "107" {
		t.Fatalf("部署の超過の断り: %s %v %s", code, fields, message)
	}
	for _, want := range []string{"大部署の 105 人", "合計 107 人"} {
		if !strings.Contains(message, want) {
			t.Errorf("断りに「%s」が出ていません: %s", want, message)
		}
	}
}

// 転送でも、同じ 100 人の上限が効く。
func TestMailForwardKeepsRecipientLimit(t *testing.T) {
	e := newMailEnv(t)
	big := testfixture.Department(t, e.h.db, "BIG", "大部署", 0)
	ids := mailAddUsers(t, e.h, "dept_fw", big, 101)
	id := e.b.mailSend(t, []int64{e.aID}, "転送のもと")

	res := e.a.do("POST", fmt.Sprintf("/api/mail/messages/%d/forward", id), map[string]any{})
	mailExpect(t, res, http.StatusCreated, "転送の下書きを作る")
	var fw mailDraftResp
	res.decode(t, &fw)
	res = e.a.do("PUT", fmt.Sprintf("/api/mail/drafts/%d", fw.ID), map[string]any{
		"subject": fw.Subject, "body": fw.Body, "recipient_ids": ids, "version": fw.Version})
	mailExpect(t, res, http.StatusOK, "転送の宛先を 101 人にする")
	var saved mailDraftResp
	res.decode(t, &saved)
	res = e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", saved.ID), map[string]any{"version": saved.Version})
	mailExpect(t, res, http.StatusForbidden, "101 人へ転送する")
	if code, fields, _ := mailErr(res); code != "mail_limit" || fields["count"] != "101" {
		t.Errorf("転送の断り: %s %v", code, fields)
	}
}
