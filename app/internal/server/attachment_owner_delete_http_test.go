package server_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

// 添付を削除する権限（管理者の既定）が無い一般社員も、自分で付けた領収書は、経費を直せるあいだ（下書き）は外せる
// （画面の案内「付け外しできるのは、申請した本人が直せるとき」と同じ。全画面の監査で、一般社員が外せないことを発見）。
// 申請して直せなくなった経費の領収書・ほかの人の経費の領収書は、これまでどおり外せない。
func TestUploaderCanRemoveOwnReceiptWhileEditable(t *testing.T) {
	oh := newOpsHarness(t)
	id := createdID(t, oh.emp.do("POST", "/api/expenses", map[string]any{
		"title": "交通費", "lines": []map[string]any{
			{"spent_on": todayPlus(-1), "category": "transport", "description": "電車", "amount": 1200, "tax_rate": 10},
		},
	}), "経費")
	list := fmt.Sprintf("/api/attachments?owner_type=expense_claim&owner_id=%d", id)
	type listed struct {
		Items []struct {
			ID        int64 `json:"id"`
			CanDelete bool  `json:"can_delete"`
		} `json:"items"`
	}

	// 下書きのあいだ: 自分で付けた領収書は「外せる」と返り、実際に外せる
	first := createdID(t, oh.emp.upload("expense_claim", id, "領収書.pdf", []byte("%PDF-1.4 test")), "領収書")
	var l listed
	oh.emp.do("GET", list, nil).decode(t, &l)
	if len(l.Items) != 1 || l.Items[0].ID != first || !l.Items[0].CanDelete {
		t.Fatalf("自分で付けた領収書が外せる扱いになっていません: %+v", l.Items)
	}
	if res := oh.emp.do("DELETE", fmt.Sprintf("/api/attachments/%d", first), nil); res.status != http.StatusOK {
		t.Fatalf("自分で付けた領収書を外せません: %d %s", res.status, res.errorMessage())
	}
	// ほかの人（ほかの部署の人）は、見ることも外すこともできない
	second := createdID(t, oh.emp.upload("expense_claim", id, "領収書2.pdf", []byte("%PDF-1.4 test")), "領収書 2")
	if res := oh.other.do("DELETE", fmt.Sprintf("/api/attachments/%d", second), nil); res.status == http.StatusOK {
		t.Error("ほかの人が領収書を外せました")
	}

	// 申請して直せなくなったら、自分で付けた領収書も外せない（承認を使わない設定で申請すると、そのまま精算待ち）
	if _, err := oh.db.Write().ExecContext(context.Background(), `UPDATE approval_target_type SET enabled = 0 WHERE code = 'expense_request'`); err != nil {
		t.Fatal(err)
	}
	mustStatus(t, oh.emp.do("POST", fmt.Sprintf("/api/expenses/%d/submit", id), map[string]any{}), http.StatusOK, "経費の申請")
	if res := oh.emp.do("DELETE", fmt.Sprintf("/api/attachments/%d", second), nil); res.status != http.StatusForbidden {
		t.Errorf("申請したあとの領収書を外せました（または別の断り方）: %d %s", res.status, res.errorMessage())
	}
}
