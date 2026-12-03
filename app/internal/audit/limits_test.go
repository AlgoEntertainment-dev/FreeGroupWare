package audit_test

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/testfixture"
)

// 接続元が決められる文（User-Agent・要求の番号・失敗したログインの ID・要約）は、長さの上限で縮めて記録する
// （操作履歴は消せないため、大きな見出しで大きくされないように）。文字の途中では切らない。
func TestWriteClipsClientSuppliedText(t *testing.T) {
	ctx := context.Background()
	db := testfixture.NewDB(t)
	long := strings.Repeat("あ", 5000) // 15,000 バイト
	if err := audit.Write(ctx, db.Write(), audit.Entry{Action: audit.ActionLoginFailure, TargetType: "app_user",
		ActorLoginID: long, Summary: "ログインに失敗しました（ログインID: " + long + "）", IP: "127.0.0.1",
		UserAgent: "Mozilla/5.0 " + long, RequestID: long}); err != nil {
		t.Fatal(err)
	}
	var ua, login, summary, reqID string
	if err := db.Read().QueryRowContext(ctx, `SELECT user_agent, actor_login_id, summary, request_id FROM audit_log ORDER BY id DESC LIMIT 1`).
		Scan(&ua, &login, &summary, &reqID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, v string
		max     int
	}{{"User-Agent", ua, 256}, {"ログイン ID", login, 128}, {"要約", summary, 2000}, {"要求の番号", reqID, 128}} {
		if len(c.v) > c.max || !utf8.ValidString(c.v) || !strings.HasSuffix(c.v, "…") {
			t.Errorf("%s: %d バイト（%d まで）・正しい文字 %v・%q", c.name, len(c.v), c.max, utf8.ValidString(c.v), c.v[len(c.v)-6:])
		}
	}
	if !strings.HasPrefix(ua, "Mozilla/5.0 ") || !strings.HasPrefix(summary, "ログインに失敗しました") {
		t.Errorf("縮めた文の頭: %q %q", ua[:20], summary[:30])
	}

	// 上限より短い文は、そのまま
	if err := audit.Write(ctx, db.Write(), audit.Entry{Action: audit.ActionLogout, Summary: "ログアウトしました", UserAgent: "Mozilla/5.0"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(ctx, `SELECT user_agent, summary FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&ua, &summary); err != nil {
		t.Fatal(err)
	}
	if ua != "Mozilla/5.0" || summary != "ログアウトしました" {
		t.Errorf("短い文: %q %q", ua, summary)
	}
}
