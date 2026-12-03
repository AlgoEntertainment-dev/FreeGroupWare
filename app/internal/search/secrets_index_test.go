package search

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gyomu/app/internal/timeutil"
)

// 索引に、パスワード（のハッシュ）・セッションのトークン・クラウド連携の秘密（封をした認証情報・証書）を入れない
// （利用者の決まり「検索索引に平文パスワード、秘密鍵、トークン、バックアップのパスフレーズを入れない」）。
// 平文のパスワード・パスフレーズは業務の DB に保存しないため、DB にある秘密の列（ハッシュ・封をした値）を確かめる。

// secretColumns は、秘密を持つ列の名前（索引を作る問い合わせで読んではいけない）。
var secretColumns = regexp.MustCompile(`\b(password_hash|token_hash|credential_sealed|entitlement_token|install_secret|passphrase[a-z_]*|secret_access_key|access_key_id|api_key|private_key)\b`)

// 種類ごとの索引の作り方（kinds_*.go）が、秘密を持つ列を読まない。
func TestKindsReadNoSecretColumns(t *testing.T) {
	files, err := filepath.Glob("kinds_*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("種類のファイルが見つかりません: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := secretColumns.FindString(string(b)); m != "" {
			t.Errorf("%s が、秘密を持つ列 %s を読んでいます", f, m)
		}
	}
}

// 秘密を持つ列に目印を入れ、その人たちが差出人・宛先・社員として索引に入る状態で索引をはじめから作っても、
// 索引のどの文書にも目印が入らず、目印で探しても（見る権限を通す前の候補にも）当たらない。
func TestIndexHoldsNoSecrets(t *testing.T) {
	ctx := context.Background()
	w := newMailWorld(t)
	const mark = "SECRETMARKQZ"
	now := timeutil.NowString()
	for i, uid := range []int64{w.a, w.b, w.c, w.root} {
		w.exec(t, `UPDATE app_user SET password_hash = ? WHERE id = ?`, fmt.Sprintf("%s-pw-%d", mark, i), uid)
		w.exec(t, `INSERT INTO user_session (token_hash, user_id, created_at, last_seen_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			fmt.Sprintf("%s-tok-%d", mark, i), uid, now, now, now)
	}
	w.exec(t, `INSERT INTO cloud_link (id, install_id, credential_sealed, entitlement_token, updated_at) VALUES (1, 'install-1', ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET credential_sealed = excluded.credential_sealed, entitlement_token = excluded.entitlement_token`,
		mark+"-sealed", mark+"-entitlement", now)
	id := w.send(t, w.a, []int64{w.b, w.c}, false, "秘密の確かめ", "打ち合わせの件です。")
	w.send(t, w.root, nil, true, "全員へのお知らせ", "来週の予定です。")

	s := newTestService(t, w.db, t.TempDir()) // 索引をはじめから作る
	ix := s.index()
	if ix == nil {
		t.Fatal("索引がありません")
	}
	var docs int
	if err := ix.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM doc`).Scan(&docs); err != nil || docs == 0 {
		t.Fatalf("索引の文書がありません（%d 件）: %v", docs, err)
	}
	rows, err := ix.r.QueryContext(ctx, `SELECT * FROM doc`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, v := range vals {
			var text string
			switch x := v.(type) {
			case string:
				text = x
			case []byte:
				text = string(x)
			default:
				continue
			}
			if strings.Contains(text, mark) {
				t.Errorf("索引の文書の %s に、秘密の列の値が入っています", cols[i])
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	q, err := ParseQuery(mark)
	if err != nil {
		t.Fatal(err)
	}
	cands, err := s.candidates(ctx, ix, q, Kinds(), Filters{IncludeDeleted: true})
	if err != nil {
		t.Fatal(err)
	}
	for kind, ids := range cands {
		if len(ids) > 0 {
			t.Errorf("秘密の列の値で探すと、%s の %d 件に当たりました", kind, len(ids))
		}
	}
	// 確かめの意味があること: 同じ人たちが入った文書は、ふつうの言葉では当たる
	if !w.finds(t, w.b, "打ち合わせ", id, Filters{}) {
		t.Error("ふつうの言葉で社内メールが見つかりません（索引が作られていない）")
	}
}
