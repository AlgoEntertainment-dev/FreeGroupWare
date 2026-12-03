package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 社内メールの種類（kinds_mail.go）を、業務の DB と索引で確かめる。見る権限の役割ごとの確かめは、HTTP の試験
// （server の search_mail_http_test.go・search_permission_http_test.go）で行う。

type mailWorld struct {
	db            *store.DB
	s             *Service
	a, b, c, root int64
}

func newMailWorld(t *testing.T) *mailWorld {
	t.Helper()
	ctx := context.Background()
	db := testfixture.NewDB(t)
	if _, err := modules.Enable(ctx, db, modules.Mail, true, nil); err != nil {
		t.Fatal(err)
	}
	dept := testfixture.Department(t, db, "M1", "総務部", 0)
	user := func(login, name, role string) int64 {
		emp := testfixture.Employee(t, db, "E"+login, name, "花子", dept)
		return testfixture.User(t, db, login, name, emp, role)
	}
	w := &mailWorld{db: db}
	w.a, w.b, w.c = user("ma", "青山", "employee"), user("mb", "石田", "employee"), user("mc", "内田", "employee")
	w.root = user("mroot", "管理者", rbac.RoleCodeAdmin)
	w.s = newTestService(t, db, t.TempDir())
	return w
}

// send は、送信の API と同じ順で送る（insertSentMail）。
func (w *mailWorld) send(t *testing.T, from int64, to []int64, toAll bool, subject, body string) int64 {
	t.Helper()
	id, err := insertSentMail(context.Background(), w.db, from, to, toAll, subject, body)
	if err != nil {
		t.Fatalf("送れません: %v", err)
	}
	return id
}

// insertSentMail は、送信の API と同じ順（下書き → 宛先 → 送信済み → 箱の行）で、1 つの取引でメールを送る
// （試験と性能の確かめで使う。お知らせ・操作履歴は作らない）。
func insertSentMail(ctx context.Context, db *store.DB, from int64, to []int64, toAll bool, subject, body string) (int64, error) {
	now := timeutil.NowString()
	var id int64
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO mail_message (sender_id, status, kind, subject, body, to_all, created_at, updated_at)
            VALUES (?, 'draft', 'new', ?, ?, ?, ?, ?)`, from, subject, body, b2i(toAll), now, now)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		for i, u := range to {
			if _, err := tx.ExecContext(ctx, `INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, ?, ?)`, id, u, i); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE mail_message SET status = 'sent', sent_at = ?, updated_at = ?, recipient_count = ? WHERE id = ?`,
			now, now, len(to), id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO mail_box (message_id, user_id, role, sent_at) VALUES (?, ?, 'sender', ?)`, id, from, now); err != nil {
			return err
		}
		for _, u := range to {
			if _, err := tx.ExecContext(ctx, `INSERT INTO mail_box (message_id, user_id, role, sent_at, is_unread) VALUES (?, ?, 'recipient', ?, 1)`,
				id, u, now); err != nil {
				return err
			}
		}
		return nil
	})
	return id, err
}

func (w *mailWorld) principal(t *testing.T, uid int64) *rbac.Principal {
	t.Helper()
	p, err := rbac.LoadPrincipal(context.Background(), w.db.Read(), uid)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// finds は、uid の人が q で社内メール id を見つけるか。
func (w *mailWorld) finds(t *testing.T, uid int64, q string, id int64, f Filters) bool {
	t.Helper()
	res, err := w.s.Search(context.Background(), w.principal(t, uid), Request{Q: q, Kinds: []string{"mail_message"}, Filters: f})
	if err != nil {
		t.Fatalf("探せません: %v", err)
	}
	for _, g := range res.Groups {
		for _, it := range g.Items {
			if it.ID == id {
				return true
			}
		}
	}
	return false
}

func (w *mailWorld) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := w.db.Write().ExecContext(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// 全員が自分の箱から完全に消した送信済みのメールは、索引から外す（ひとりが消しただけでは、ほかの人は探せる）。
func TestMailIndexDropsMessagesPurgedByEveryone(t *testing.T) {
	w := newMailWorld(t)
	ctx := context.Background()
	id := w.send(t, w.a, []int64{w.b}, false, "倉庫の棚卸しの日程", "来月の棚卸しは第二倉庫から始めます。")
	if !w.finds(t, w.b, "棚卸", id, Filters{}) || !w.finds(t, w.a, "第二倉庫", id, Filters{}) {
		t.Fatal("送ったメールが、差出人と宛先の人に見つかりません")
	}
	if w.finds(t, w.c, "棚卸", id, Filters{}) || w.finds(t, w.root, "棚卸", id, Filters{}) {
		t.Fatal("宛先でない人・管理者に見つかりました")
	}
	now := timeutil.NowString()
	w.exec(t, `UPDATE mail_box SET trashed_at = ?, purged_at = ? WHERE message_id = ? AND user_id = ?`, now, now, id, w.b)
	if w.finds(t, w.b, "棚卸", id, Filters{IncludeDeleted: true}) {
		t.Error("自分の箱から完全に消した人に、まだ見つかります")
	}
	if !w.finds(t, w.a, "棚卸", id, Filters{}) || !hasDoc(t, w.s, "mail_message", id) {
		t.Fatal("ほかの人が消しただけで、差出人が探せなくなりました")
	}
	w.exec(t, `UPDATE mail_box SET purged_at = ? WHERE message_id = ? AND user_id = ?`, now, id, w.a)
	if err := w.s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	if hasDoc(t, w.s, "mail_message", id) {
		t.Error("全員が消したメールが、索引に残っています")
	}
}

// 全員宛てのメールは、詳細の画面と同じく宛先の名前を索引に入れない（「全員宛て（N 人）」だけ）。
func TestMailToAllDoesNotIndexRecipientNames(t *testing.T) {
	w := newMailWorld(t)
	id := w.send(t, w.root, []int64{w.a, w.b, w.c}, true, "全社の避難訓練", "来週の金曜日に避難訓練を行います。")
	one := w.send(t, w.a, []int64{w.b}, false, "個別の連絡", "石田さんへの連絡です。")
	ctx := context.Background()
	if err := w.s.flush(ctx); err != nil {
		t.Fatal(err)
	}
	// 索引に入る文（社内メールの読み方が作る項目。索引は元の文を持たないので、ここで確かめる）に、宛先の名前が入らない
	mk := kindByName("mail_message")
	docs, err := mk.Build(ctx, w.db.Read(), Selector{IDs: []int64{id}})
	if err != nil || len(docs) != 1 {
		t.Fatalf("全員宛てのメールを読めません: %d %v", len(docs), err)
	}
	body := docs[0].foldedBody()
	if strings.Contains(body, "内田") || strings.Contains(body, "石田") || !strings.Contains(body, Fold("全員宛て（3 人）")) {
		t.Errorf("全員宛ての宛先の名前が索引に入っています: %s", body)
	}
	// 索引そのものでも、宛先の名前では当たらない（見る権限を通す前の候補にも入らない）
	for _, name := range []string{"内田", "石田"} {
		q, err := ParseQuery(name)
		if err != nil {
			t.Fatal(err)
		}
		cands, err := w.s.candidates(ctx, w.s.index(), q, []*Kind{mk}, Filters{})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cands["mail_message"] {
			if c == id {
				t.Errorf("全員宛てのメールが、索引の候補で宛先の名前（%s）に当たりました", name)
			}
		}
	}
	if w.finds(t, w.b, "内田", id, Filters{}) {
		t.Error("全員宛てのメールが、宛先のほかの人の名前で見つかりました")
	}
	if !w.finds(t, w.b, "青山", one, Filters{}) {
		t.Error("ふつうのメールが、差出人の名前で見つかりません")
	}
}

// 「削除済みを含む」: 本人のごみ箱の社内メールは、trash.item:read が無くても探せる。削除のある種類だけを探すときは、これまでどおり権限が要る。
func TestMailOwnTrashWithoutTrashPermission(t *testing.T) {
	w := newMailWorld(t)
	ctx := context.Background()
	id := w.send(t, w.a, []int64{w.b}, false, "見積の再提出", "ごみ箱の試験です。")
	w.exec(t, `UPDATE mail_box SET trashed_at = ? WHERE message_id = ? AND user_id = ?`, timeutil.NowString(), id, w.b)
	if w.finds(t, w.b, "再提出", id, Filters{}) {
		t.Error("ごみ箱のメールが、ふつうの検索に出ました")
	}
	if !w.finds(t, w.b, "再提出", id, Filters{IncludeDeleted: true}) {
		t.Error("本人のごみ箱のメールが、「削除済みを含む」で見つかりません")
	}
	if w.finds(t, w.c, "再提出", id, Filters{IncludeDeleted: true}) {
		t.Error("宛先でない人に、ほかの人のごみ箱のメールが出ました")
	}
	if !w.finds(t, w.a, "再提出", id, Filters{}) {
		t.Error("宛先の人がごみ箱へ移しただけで、差出人が探せなくなりました")
	}
	if _, err := modules.Enable(ctx, w.db, modules.Customer, true, nil); err != nil {
		t.Fatal(err)
	}
	// 管理者の役割には、ごみ箱を見る権限（trash.item:read）が初めから入っている。ここでは外し、その権限の無い人として確かめる
	w.exec(t, `DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = ?)`, rbac.PermTrashRead, rbac.RoleCodeAdmin)
	_, err := w.s.Search(ctx, w.principal(t, w.root), Request{Q: "再提出", Kinds: []string{"customer"}, Filters: Filters{IncludeDeleted: true}})
	if !errors.Is(err, ErrDeletedNotAllowed) {
		t.Errorf("削除のある種類だけを「削除済みを含む」で探せました: %v", err)
	}
}

// 社内メールの見る権限の確かめは、メールの行（大きな本文）を読まず、見る人の箱の行の索引と下書きの索引だけで行う（IDOnly）。
// 多くのメールに当たる語でも本文の行を 1 件ずつ読まないことを、実行計画で確かめる（性能の確かめで、同時に探すと待たされていたため）。
func TestMailVisibilityReadsOnlyIndexes(t *testing.T) {
	w := newMailWorld(t)
	ctx := context.Background()
	k := kindByName("mail_message")
	if k == nil || !k.IDOnly {
		t.Fatal("社内メールの種類が IDOnly ではありません")
	}
	for _, f := range []Filters{{}, {Unread: true}, {IncludeDeleted: true}} {
		env, err := w.s.newEnv(ctx, w.principal(t, w.b))
		if err != nil {
			t.Fatal(err)
		}
		env.includeDeleted = f.IncludeDeleted
		cond, err := k.Visible(env)
		if err != nil {
			t.Fatal(err)
		}
		if f.Unread {
			up, err := k.Unread(env)
			if err != nil {
				t.Fatal(err)
			}
			cond = cond.and(up)
		}
		args := append([]any{idsJSON([]int64{1, 2, 3})}, cond.Args...)
		rows, err := w.db.Read().QueryContext(ctx, "EXPLAIN QUERY PLAN "+authQuery(k, cond, f), args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		text := strings.Join(plan, " / ")
		if !strings.Contains(text, "COVERING INDEX ix_mail_box_search") || strings.Contains(text, "PRIMARY KEY") {
			t.Errorf("%+v: 箱の行の索引だけで確かめていません: %s", f, text)
		}
		for _, line := range plan {
			if strings.HasPrefix(line, "SCAN") && !strings.Contains(line, "json_each") && !strings.Contains(line, "SCAN "+k.Alias) {
				t.Errorf("%+v: 表を順に読んでいます: %s", f, line)
			}
		}
	}
}

// 社内メールの見てよい ID の一覧（VisibleIDs。候補がとても多いときに使う）は、候補を 1 件ずつ確かめる条件（Visible・Unread）と
// 同じ結果になる（差出人・宛先・宛先でない人・管理者・下書きを書けない人 × ふつう・削除済みを含む・未読・その両方）。
// 検索の結果（件数・並び）も、どちらで確かめても同じ。
func TestMailVisibleIDsMatchVisible(t *testing.T) {
	w := newMailWorld(t)
	ctx := context.Background()
	now := timeutil.NowString()
	m1 := w.send(t, w.a, []int64{w.b, w.c}, false, "突き合わせ 1", "打ち合わせの件")
	m2 := w.send(t, w.b, []int64{w.a}, false, "突き合わせ 2", "打ち合わせの件")
	m3 := w.send(t, w.a, []int64{w.b}, false, "突き合わせ 3", "差出人がごみ箱へ移した打ち合わせ")
	m4 := w.send(t, w.root, []int64{w.a, w.b, w.c}, true, "突き合わせ 4", "全員宛ての打ち合わせ")
	w.send(t, w.c, []int64{w.b}, false, "突き合わせ 5", "打ち合わせの件")
	for _, from := range []int64{w.a, w.c} {
		w.exec(t, `INSERT INTO mail_message (sender_id, status, kind, subject, body, created_at, updated_at) VALUES (?, 'draft', 'new', ?, ?, ?, ?)`,
			from, "突き合わせの下書き", "打ち合わせの下書き", now, now)
	}
	// b は m1 を読んでごみ箱へ・a は m2 を完全に消した・a は m3 の送信の行をごみ箱へ（b の受信の行は未読のまま）・c は m4 をごみ箱へ
	w.exec(t, `UPDATE mail_box SET is_unread = 0, first_read_at = ?, trashed_at = ? WHERE message_id = ? AND user_id = ?`, now, now, m1, w.b)
	w.exec(t, `UPDATE mail_box SET trashed_at = ?, purged_at = ? WHERE message_id = ? AND user_id = ?`, now, now, m2, w.a)
	w.exec(t, `UPDATE mail_box SET trashed_at = ? WHERE message_id = ? AND user_id = ? AND role = 'sender'`, now, m3, w.a)
	w.exec(t, `UPDATE mail_box SET trashed_at = ? WHERE message_id = ? AND user_id = ?`, now, m4, w.c)
	var all []int64
	rows, err := w.db.Read().QueryContext(ctx, `SELECT id FROM mail_message ORDER BY id DESC`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		all = append(all, id)
	}
	_ = rows.Close()
	k := kindByName("mail_message")
	check := func(label string) {
		nonEmpty := 0
		for _, uid := range []int64{w.a, w.b, w.c, w.root} {
			for _, f := range []Filters{{}, {IncludeDeleted: true}, {Unread: true}, {IncludeDeleted: true, Unread: true}} {
				env, err := w.s.newEnv(ctx, w.principal(t, uid))
				if err != nil {
					t.Fatal(err)
				}
				env.includeDeleted = f.IncludeDeleted
				pred, err := env.pred(k)
				if err != nil {
					t.Fatal(err)
				}
				probe, _, err := w.s.authorizeByProbe(env, k, pred, all, f)
				if err != nil {
					t.Fatal(err)
				}
				// 読む上限は、見てよい ID をすべて読める大きさにする（一覧と 1 件ずつが同じ結果になることを確かめるため）
				set, _, used, err := w.s.authorizeBySet(env, k, all, f, 10*len(all)+10)
				if err != nil {
					t.Fatal(err)
				}
				if !used {
					t.Errorf("%s・利用者 %d・%+v: 見てよい ID の一覧を使えませんでした", label, uid, f)
				}
				if fmt.Sprint(probe) != fmt.Sprint(set) {
					t.Errorf("%s・利用者 %d・%+v: 1 件ずつ %v・一覧 %v", label, uid, f, probe, set)
				}
				// 読む上限が足りないときは使わない（1 件ずつ確かめる形に戻す）
				if _, _, used1, err := w.s.authorizeBySet(env, k, all, f, 1); err != nil {
					t.Fatal(err)
				} else if used1 && len(probe) > 0 {
					t.Errorf("%s・利用者 %d・%+v: 読み切れていないのに一覧を使いました", label, uid, f)
				}
				if len(probe) > 0 {
					nonEmpty++
				}
			}
		}
		if nonEmpty < 8 {
			t.Errorf("%s: 確かめの意味が無いほど、見られるものがありません（%d）", label, nonEmpty)
		}
	}
	check("下書きを書ける人")
	// 下書きを書けない人（社内メールを書く権限を外す）
	w.exec(t, `DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = 'employee')`, rbac.PermMailCreate)
	check("下書きを書けない人")

	// 検索の結果も同じ（件数・並び・出る項目）
	search := func(uid int64, f Filters) string {
		res, err := w.s.Search(ctx, w.principal(t, uid), Request{Q: "打ち合わせ", Kinds: []string{"mail_message"}, Filters: f, PerPage: 50})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range res.Groups {
			out = append(out, fmt.Sprintf("%s:%d", g.Kind, g.Total))
			for _, it := range g.Items {
				out = append(out, fmt.Sprintf("%d/%s", it.ID, it.StatusLabel))
			}
		}
		return strings.Join(out, ",")
	}
	for _, uid := range []int64{w.a, w.b, w.c} {
		for _, f := range []Filters{{}, {IncludeDeleted: true}, {Unread: true}} {
			old := idSetMinCandidates
			idSetMinCandidates = 1 << 30
			probe := search(uid, f)
			idSetMinCandidates = 1
			set := search(uid, f)
			idSetMinCandidates = old
			if probe != set {
				t.Errorf("利用者 %d・%+v: 検索の結果が違います: 1 件ずつ %s・一覧 %s", uid, f, probe, set)
			}
		}
	}
}

// 変更を積む trigger は、送信 1 回で、宛先の数と同じくらいの行だけを積む（箱の行・未読・既読・ごみ箱では積まない）。
func TestMailTriggersQueueOnlyWhatChangesTheIndex(t *testing.T) {
	w := newMailWorld(t)
	count := func() int {
		var n int
		if err := w.db.Read().QueryRow(`SELECT COUNT(*) FROM search_queue WHERE kind = 'mail_message'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	id := w.send(t, w.a, []int64{w.b, w.c}, false, "積む数の試験", "本文")
	// 下書きの登録 1・宛先 2・送信済みにする 1（箱の行 3 は積まない）
	if got := count() - before; got != 4 {
		t.Errorf("送信で積んだ数: %d（4 のはず）", got)
	}
	before = count()
	w.exec(t, `UPDATE mail_box SET is_unread = 0, first_read_at = ? WHERE message_id = ? AND user_id = ?`, timeutil.NowString(), id, w.b)
	w.exec(t, `UPDATE mail_box SET trashed_at = ? WHERE message_id = ? AND user_id = ?`, timeutil.NowString(), id, w.b)
	if got := count() - before; got != 0 {
		t.Errorf("既読・ごみ箱で積みました: %d", got)
	}
	w.exec(t, `UPDATE mail_box SET purged_at = ? WHERE message_id = ? AND user_id = ?`, timeutil.NowString(), id, w.b)
	if got := count() - before; got != 1 {
		t.Errorf("自分の箱から完全に消したときに積んだ数: %d（1 のはず）", got)
	}
}
