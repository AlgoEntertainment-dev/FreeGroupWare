package server_test

import (
	"fmt"
	"net/http"
	"testing"

	"gyomu/app/internal/rbac"
)

// 会社全体からの社内メールの完全削除は、専用の権限（mail.admin:purge。初期ではだれにも無い）と、
// 5 分以内の本物の再認証（パスワード）が要る。消すと、差出人・宛先のだれの箱からも消え、本文と添付の実体も消える。操作履歴には件名を写さない。
func TestMailCompanyPurgeNeedsPermissionAndRealReauth(t *testing.T) {
	e := newMailEnv(t)
	subject := "会社全体から消す試験の件名（ほかに出してはいけない）"
	msgID, attID := e.sendWithFile(t, e.a, []int64{e.bID, e.cID}, subject, "消す試験.pdf")
	body := map[string]any{"message_id": msgID, "reason": "個人情報を誤って送ったため"}

	// 1) 権限が無い: 管理者でも、再認証しても断る
	mailExpect(t, e.admin.do("POST", "/api/auth/reauth", map[string]any{"password": adminPassword}), http.StatusOK, "管理者の再認証")
	if res := e.admin.do("POST", "/api/mail/admin/purge", body); res.status != http.StatusForbidden {
		t.Fatalf("権限が無いのに消せました: %d", res.status)
	}

	// 2) 権限を付けても、再認証していないセッションでは断る（403 reauth_required）
	e.h.grantRolePermission(t, "admin", rbac.PermMailPurge)
	fresh := e.h.login("admin", adminPassword)
	res := fresh.do("POST", "/api/mail/admin/purge", body)
	if code, _, _ := mailErr(res); res.status != http.StatusForbidden || code != "reauth_required" {
		t.Fatalf("再認証の無いセッションで消せた・理由が違う: %d %s", res.status, code)
	}
	// パスワードを間違えた再認証では、消せるようにならない
	if res := fresh.do("POST", "/api/auth/reauth", map[string]any{"password": "違うパスワード-0000-xyz"}); res.status == http.StatusOK {
		t.Fatal("違うパスワードで再認証できました")
	}
	if res := fresh.do("POST", "/api/mail/admin/purge", body); res.status != http.StatusForbidden {
		t.Fatalf("違うパスワードのあとで消せました: %d", res.status)
	}

	// 3) 本物の再認証のあとは消せる
	mailExpect(t, fresh.do("POST", "/api/auth/reauth", map[string]any{"password": adminPassword}), http.StatusOK, "再認証")
	mailExpect(t, fresh.do("POST", "/api/mail/admin/purge", body), http.StatusOK, "会社全体からの完全削除")

	// だれの箱からも消え、詳細も添付も取れない
	for name, c := range map[string]*client{"A": e.a, "B": e.b, "C": e.c} {
		if res := c.do("GET", fmt.Sprintf("/api/mail/messages/%d", msgID), nil); res.status == http.StatusOK {
			t.Errorf("%s がまだ開けます", name)
		}
		if res := c.do("GET", fmt.Sprintf("/api/mail/attachments/%d", attID), nil); res.status == http.StatusOK {
			t.Errorf("%s がまだ添付を取れます", name)
		}
	}
	// 本文（件名）と添付の実体の記録が残っていない（行を消す・中身を消す、のどちらの作りでも確かめられる形で）
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_message WHERE id = ? AND subject = ?`, msgID, subject); n != 0 {
		t.Errorf("本文の行が残っています: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM stored_file WHERE owner_kind = 'mail_attachment' AND owner_id = ? AND purged_at IS NULL`, attID); n != 0 {
		t.Errorf("添付の実体の記録が残っています: %d", n)
	}
	// 操作履歴は残るが、件名は写さない
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_purge_company'`); n == 0 {
		t.Error("会社全体からの完全削除が操作履歴にありません")
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE summary LIKE ? OR COALESCE(detail_json, '') LIKE ?`,
		"%"+subject+"%", "%"+subject+"%"); n != 0 {
		t.Errorf("操作履歴に件名が写っています: %d 件", n)
	}
}
