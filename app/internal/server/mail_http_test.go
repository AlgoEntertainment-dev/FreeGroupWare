package server_test

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filescan/scantest"
	"gyomu/app/internal/mail"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/server"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 社内メールの試験の道具
// ---------------------------------------------------------------------------

// mailEnv は、社内メールを使う会社（管理者と、一般社員の A・B・C）。
type mailEnv struct {
	h                      *harness
	admin, a, b, c         *client
	adminID, aID, bID, cID int64
	dept                   int64
}

func newMailEnv(t *testing.T) *mailEnv { return newMailEnvWith(t, nil) }

func newMailEnvWith(t *testing.T, adjust func(*server.Options)) *mailEnv {
	t.Helper()
	h := newHarnessWith(t, adjust)
	h.setup()
	if _, err := modules.Enable(context.Background(), h.db, modules.Mail, true, nil); err != nil {
		t.Fatal(err)
	}
	e := &mailEnv{h: h, dept: testfixture.Department(t, h.db, "SALES", "営業部", 0)}
	e.admin = h.login("admin", adminPassword)
	e.a = h.userWithRole("mail_a", "employee", e.dept)
	e.b = h.userWithRole("mail_b", "employee", e.dept)
	e.c = h.userWithRole("mail_c", "employee", e.dept)
	e.adminID, e.aID, e.bID, e.cID = h.mailUserID(t, "admin"), h.mailUserID(t, "mail_a"), h.mailUserID(t, "mail_b"), h.mailUserID(t, "mail_c")
	return e
}

func (h *harness) mailUserID(t *testing.T, login string) int64 {
	t.Helper()
	var id int64
	if err := h.db.Read().QueryRowContext(context.Background(), `SELECT id FROM app_user WHERE login_id = ?`, login).Scan(&id); err != nil {
		t.Fatalf("利用者 %s が見つかりません: %v", login, err)
	}
	return id
}

func (h *harness) mailCount(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := h.db.Read().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("数えられません（%s）: %v", query, err)
	}
	return n
}

func (h *harness) mailExec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := h.db.Write().ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("変えられません（%s）: %v", query, err)
	}
}

// grantRolePermission は、役割に権限を明示的に付ける（管理者が「役割と権限」で付けるのと同じ）。
func (h *harness) grantRolePermission(t *testing.T, role, perm string) {
	t.Helper()
	h.mailExec(t, `INSERT OR IGNORE INTO role_permission (role_id, permission, scope) SELECT id, ?, 'all' FROM role WHERE code = ?`, perm, role)
}

// mailDir は、試験のサーバーの社内メールの添付の置き場（前の版の並び: data\mail-attachments）。
func (h *harness) mailDir() string { return filepath.Join(h.dataDir, "data", "mail-attachments") }

func countTree(dir string) int {
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func mailExpect(t *testing.T, res response, want int, what string) {
	t.Helper()
	if res.status != want {
		t.Fatalf("%s: 状態 %d（期待 %d）: %s", what, res.status, want, res.errorMessage())
	}
}

// mailErr は、誤りの応答の code と項目を取り出す。
func mailErr(r response) (string, map[string]string, string) {
	var env struct {
		Error struct {
			Code    string            `json:"code"`
			Message string            `json:"message"`
			Fields  map[string]string `json:"fields"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.body, &env)
	return env.Error.Code, env.Error.Fields, env.Error.Message
}

type mailPersonResp struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type mailDraftResp struct {
	ID          int64            `json:"id"`
	Version     int64            `json:"version"`
	Kind        string           `json:"kind"`
	Subject     string           `json:"subject"`
	Body        string           `json:"body"`
	ParentID    *int64           `json:"parent_id"`
	ThreadID    *int64           `json:"thread_id"`
	Recipients  []mailPersonResp `json:"recipients"`
	Invalid     []mailPersonResp `json:"invalid_recipients"`
	Excluded    []mailPersonResp `json:"excluded"`
	Attachments []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"attachments"`
}

func personIDs(list []mailPersonResp) []int64 {
	out := make([]int64, 0, len(list))
	for _, p := range list {
		out = append(out, p.ID)
	}
	return out
}

func (c *client) mailDraft(t *testing.T, to []int64, subject string) mailDraftResp {
	t.Helper()
	res := c.do("POST", "/api/mail/drafts", map[string]any{"subject": subject, "body": "本文です。", "recipient_ids": to})
	mailExpect(t, res, http.StatusCreated, "下書きを作る")
	var d mailDraftResp
	res.decode(t, &d)
	return d
}

func (c *client) mailSendDraft(t *testing.T, d mailDraftResp) {
	t.Helper()
	mailExpect(t, c.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version}), http.StatusOK, "送る")
}

// mailSend は、to へ件名 subject のメールを送り、メールの ID を返す。
func (c *client) mailSend(t *testing.T, to []int64, subject string) int64 {
	t.Helper()
	d := c.mailDraft(t, to, subject)
	c.mailSendDraft(t, d)
	return d.ID
}

// mailUpload は、下書きに添付を 1 つ送る（multipart。画面と同じ送り方）。
func (c *client) mailUpload(draftID int64, name string, content []byte) response {
	c.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", name)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		c.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		c.t.Fatal(err)
	}
	req, err := http.NewRequest("POST", fmt.Sprintf("%s/api/mail/drafts/%d/attachments", c.ts.URL, draftID), &body)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", c.ts.URL)
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: raw}
}

// mailRawPost は、同時に送る試験のための POST（試験を止めない。状態の番号だけを返す）。
func (c *client) mailRawPost(path string, payload any) int {
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequest("POST", c.ts.URL+path, bytes.NewReader(raw))
	if err != nil {
		return -1
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.ts.URL)
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "gyomu_csrf" {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return -1
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func mailPDF(note string) []byte {
	return []byte("%PDF-1.7\n% 社内メールの添付: " + note + "\n")
}

func (e *mailEnv) sendWithFile(t *testing.T, from *client, to []int64, subject, fileName string) (int64, int64) {
	t.Helper()
	d := from.mailDraft(t, to, subject)
	res := from.mailUpload(d.ID, fileName, mailPDF(subject))
	mailExpect(t, res, http.StatusCreated, "添付を足す")
	var att struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &att)
	from.mailSendDraft(t, d)
	return d.ID, att.ID
}

type mailListResp struct {
	Items []struct {
		ID         int64  `json:"id"`
		Kind       string `json:"kind"`
		Subject    string `json:"subject"`
		SenderName string `json:"sender_name"`
		IsUnread   bool   `json:"is_unread"`
		Role       string `json:"role"`
	} `json:"items"`
	Total int `json:"total"`
}

func (c *client) mailFolder(t *testing.T, folder string) mailListResp {
	t.Helper()
	res := c.do("GET", "/api/mail/messages?folder="+folder, nil)
	mailExpect(t, res, http.StatusOK, "一覧（"+folder+"）")
	var l mailListResp
	res.decode(t, &l)
	return l
}

func (l mailListResp) has(id int64) bool {
	for _, it := range l.Items {
		if it.ID == id {
			return true
		}
	}
	return false
}

func (c *client) mailBulk(t *testing.T, action string, ids ...int64) (changed, skipped int) {
	t.Helper()
	res := c.do("POST", "/api/mail/messages/bulk", map[string]any{"action": action, "ids": ids})
	mailExpect(t, res, http.StatusOK, "まとめての操作（"+action+"）")
	var r struct {
		Changed int `json:"changed"`
		Skipped int `json:"skipped"`
	}
	res.decode(t, &r)
	return r.Changed, r.Skipped
}

func (c *client) bootUnreadMail(t *testing.T) *int {
	t.Helper()
	var boot struct {
		UnreadMail *int `json:"unread_mail"`
	}
	c.do("GET", "/api/bootstrap", nil).decode(t, &boot)
	return boot.UnreadMail
}

type noticeList struct {
	Items []struct {
		Kind     string `json:"kind"`
		Title    string `json:"title"`
		Body     string `json:"body"`
		SourceID *int64 `json:"source_id"`
	} `json:"items"`
	Unread int `json:"unread"`
}

func (c *client) notices(t *testing.T) noticeList {
	t.Helper()
	res := c.do("GET", "/api/notifications", nil)
	mailExpect(t, res, http.StatusOK, "お知らせの一覧")
	var n noticeList
	res.decode(t, &n)
	return n
}

func (n noticeList) mailCount() int {
	k := 0
	for _, it := range n.Items {
		if it.Kind == mail.NotificationKind {
			k++
		}
	}
	return k
}

// ---------------------------------------------------------------------------
// 送る・宛先
// ---------------------------------------------------------------------------

// A から B へ送ると、B の受信・A の送信済みに入り、B の未読の数が 1 になる（C には届かない）。
func TestMailSendAToB(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSend(t, []int64{e.bID}, "打ち合わせの件")

	in := e.b.mailFolder(t, "inbox")
	if in.Total != 1 || !in.has(id) || !in.Items[0].IsUnread || in.Items[0].SenderName != "mail_aさん" {
		t.Errorf("B の受信: %+v", in)
	}
	if sent := e.a.mailFolder(t, "sent"); sent.Total != 1 || !sent.has(id) {
		t.Errorf("A の送信済み: %+v", sent)
	}
	if got := e.a.mailFolder(t, "inbox"); got.Total != 0 {
		t.Errorf("差出人の受信に入りました: %+v", got)
	}
	if got := e.c.mailFolder(t, "inbox"); got.Total != 0 {
		t.Errorf("宛先でない C に届きました: %+v", got)
	}
	if n := e.b.bootUnreadMail(t); n == nil || *n != 1 {
		t.Errorf("B の未読の社内メールの数（起動時の状態）: %v", n)
	}
	var dash struct {
		UnreadMail *int `json:"unread_mail"`
	}
	e.b.do("GET", "/api/dashboard", nil).decode(t, &dash)
	if dash.UnreadMail == nil || *dash.UnreadMail != 1 {
		t.Errorf("ホームの自分の対応の、未読の社内メール: %v", dash.UnreadMail)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_send' AND target_id = ?`, id); n != 1 {
		t.Errorf("送信の操作履歴: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE summary LIKE '%打ち合わせの件%' OR detail_json LIKE '%打ち合わせの件%'`); n != 0 {
		t.Error("操作履歴に件名を写しました")
	}
}

// A から B と C へ送ると、2 人の受信に入る（箱の行は、差出人 1・宛先 2）。
func TestMailSendAToBAndC(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSend(t, []int64{e.bID, e.cID}, "全体の連絡")
	for name, c := range map[string]*client{"B": e.b, "C": e.c} {
		if l := c.mailFolder(t, "inbox"); !l.has(id) {
			t.Errorf("%s の受信に入っていません", name)
		}
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND role = 'recipient'`, id); n != 2 {
		t.Errorf("宛先の箱の行: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND role = 'sender'`, id); n != 1 {
		t.Errorf("差出人の箱の行: %d", n)
	}
	var m struct {
		RecipientCount int              `json:"recipient_count"`
		Recipients     []mailPersonResp `json:"recipients"`
		Role           string           `json:"role"`
	}
	e.c.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil).decode(t, &m)
	if m.RecipientCount != 2 || len(m.Recipients) != 2 || m.Role != "recipient" {
		t.Errorf("詳細の宛先: %+v", m)
	}
}

// 全員宛て: 全員宛て送信の権限を持つ人だけ。送る前に実際の人数を確かめ、確かめた人数と送る時点の人数が違えば 409（新しい人数）。
func TestMailSendAllNeedsConfirmedCount(t *testing.T) {
	e := newMailEnv(t)
	res := e.admin.do("POST", "/api/mail/drafts", map[string]any{"subject": "全社のお知らせ", "body": "来週は休みです。", "to_all": true})
	mailExpect(t, res, http.StatusCreated, "全員宛ての下書き")
	var d mailDraftResp
	res.decode(t, &d)

	var cnt struct {
		Count int `json:"count"`
	}
	res = e.admin.do("GET", "/api/mail/recipients?all=1", nil)
	mailExpect(t, res, http.StatusOK, "全員の人数")
	res.decode(t, &cnt)
	if cnt.Count != 3 {
		t.Fatalf("送れる人全員（自分を除く）の人数: %d", cnt.Count)
	}
	mailExpect(t, e.a.do("GET", "/api/mail/recipients?all=1", nil), http.StatusForbidden, "権限の無い人の全員の人数")

	send := fmt.Sprintf("/api/mail/drafts/%d/send", d.ID)
	res = e.admin.do("POST", send, map[string]any{"version": d.Version})
	mailExpect(t, res, http.StatusConflict, "人数を確かめずに送る")
	if code, fields, _ := mailErr(res); code != "recipient_count_changed" || fields["count"] != "3" {
		t.Errorf("人数の確かめの誤り: %s %v", code, fields)
	}
	// 確かめたあとに人が増えた → 409 で新しい人数を返す
	e.h.userWithRole("mail_d", "employee", e.dept)
	res = e.admin.do("POST", send, map[string]any{"version": d.Version, "confirm_count": 3})
	mailExpect(t, res, http.StatusConflict, "人数が変わったあとに送る")
	if _, fields, _ := mailErr(res); fields["count"] != "4" {
		t.Errorf("新しい人数: %v", fields)
	}
	res = e.admin.do("POST", send, map[string]any{"version": d.Version, "confirm_count": 4})
	mailExpect(t, res, http.StatusOK, "確かめた人数で送る")
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND role = 'recipient'`, d.ID); n != 4 {
		t.Errorf("全員に届いていません: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND user_id = ? AND role = 'recipient'`, d.ID, e.adminID); n != 0 {
		t.Error("全員宛てに自分が入りました")
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_send_all' AND target_id = ?`, d.ID); n != 1 {
		t.Errorf("全員宛て送信の操作履歴: %d", n)
	}
}

// 無効・削除した人は宛先に選べない。下書きのあとでそうなった宛先は、下書きを開くと名前が出て、送信は止まる。
func TestMailRefusesDisabledOrDeletedRecipients(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	d := e.a.mailDraft(t, []int64{e.bID, e.cID}, "宛先の確かめ")
	e.h.mailExec(t, `UPDATE app_user SET is_active = 0 WHERE id = ?`, e.cID)
	e.h.mailExec(t, `UPDATE app_user SET deleted_at = ? WHERE id = ?`, timeutil.NowString(), e.bID)

	var got mailDraftResp
	res := e.a.do("GET", fmt.Sprintf("/api/mail/drafts/%d", d.ID), nil)
	mailExpect(t, res, http.StatusOK, "下書きを開く")
	res.decode(t, &got)
	names := []string{}
	for _, p := range got.Invalid {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "mail_bさん,mail_cさん" {
		t.Errorf("送れない宛先の名前: %v", names)
	}
	res = e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": got.Version})
	mailExpect(t, res, http.StatusUnprocessableEntity, "送れない宛先があるまま送る")
	if code, _, msg := mailErr(res); code != "invalid_recipients" || !strings.Contains(msg, "mail_cさん") {
		t.Errorf("送れない宛先の誤り: %s %s", code, msg)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_message WHERE id = ? AND status = 'draft'`, d.ID); n != 1 {
		t.Error("送れない宛先があるのに送りました")
	}
	// 新しく選ぶこともできない（候補にも出ない）
	mailExpect(t, e.a.do("POST", "/api/mail/drafts", map[string]any{"subject": "x", "recipient_ids": []int64{e.cID}}),
		http.StatusUnprocessableEntity, "無効な人を新しく選ぶ")
	var cand struct {
		Items []mailPersonResp `json:"items"`
	}
	e.a.do("GET", "/api/mail/recipients?q=mail_c", nil).decode(t, &cand)
	if len(cand.Items) != 0 {
		t.Errorf("無効な人が候補に出ました: %+v", cand.Items)
	}
	// 社内メールの権限の無い人も選べない
	e.h.userWithRole("mail_d", "employee", e.dept)
	dID := e.h.mailUserID(t, "mail_d")
	if err := rbac.SaveIndividual(ctx, e.h.db.Write(), dID, map[string]rbac.Source{}); err != nil {
		t.Fatal(err)
	}
	mailExpect(t, e.a.do("POST", "/api/mail/drafts", map[string]any{"subject": "x", "recipient_ids": []int64{dID}}),
		http.StatusUnprocessableEntity, "社内メールの権限の無い人を選ぶ")
}

// 宛先の候補は、氏名・部署・ログイン ID で探せる。自分は出さない。
func TestMailRecipientSearch(t *testing.T) {
	e := newMailEnv(t)
	search := func(c *client, q string) []int64 {
		t.Helper()
		var r struct {
			Items []mailPersonResp `json:"items"`
		}
		res := c.do("GET", "/api/mail/recipients?q="+q, nil)
		mailExpect(t, res, http.StatusOK, "宛先の候補")
		res.decode(t, &r)
		return personIDs(r.Items)
	}
	if got := search(e.a, "mail_b"); len(got) != 1 || got[0] != e.bID {
		t.Errorf("ログイン ID で探す: %v", got)
	}
	if got := search(e.a, "営業部"); len(got) != 2 { // B と C（自分の A は出さない。管理者は部署が無い）
		t.Errorf("部署で探す: %v", got)
	}
	for _, id := range search(e.a, "") {
		if id == e.aID {
			t.Error("自分が候補に出ました")
		}
	}
}

// 同じ人を何度選んでも、宛先は 1 回だけ（自分も宛先にしない）。
func TestMailDuplicateRecipientsAreDeduped(t *testing.T) {
	e := newMailEnv(t)
	d := e.a.mailDraft(t, []int64{e.bID, e.bID, e.cID, e.aID, e.cID}, "重複の試験")
	if got := personIDs(d.Recipients); len(got) != 2 || got[0] != e.bID || got[1] != e.cID {
		t.Fatalf("重複と自分を除いた宛先: %v", got)
	}
	e.a.mailSendDraft(t, d)
	if n := e.h.mailCount(t, `SELECT recipient_count FROM mail_message WHERE id = ?`, d.ID); n != 2 {
		t.Errorf("宛先の数: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM notification_recipient nr JOIN notification n ON n.id = nr.notification_id
        WHERE n.source_type = 'mail_message' AND n.source_id = ?`, d.ID); n != 2 {
		t.Errorf("お知らせの宛先: %d", n)
	}
}

// ---------------------------------------------------------------------------
// 既読・未読
// ---------------------------------------------------------------------------

// B が開くと B だけが既読になり、C は未読のまま。開き直しても初回既読日時は上書きしない。
func TestMailReadStateIsPerRecipient(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSend(t, []int64{e.bID, e.cID}, "既読の試験")
	state := func(uid int64) (string, int) {
		t.Helper()
		var fr string
		var unread int
		if err := e.h.db.Read().QueryRowContext(context.Background(),
			`SELECT COALESCE(first_read_at, ''), is_unread FROM mail_box WHERE message_id = ? AND user_id = ?`, id, uid).Scan(&fr, &unread); err != nil {
			t.Fatal(err)
		}
		return fr, unread
	}
	e.b.mailFolder(t, "inbox") // 一覧に件名が出ただけでは既読にしない
	if fr, unread := state(e.bID); fr != "" || unread != 1 {
		t.Fatalf("一覧を見ただけで既読になりました: %q %d", fr, unread)
	}
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "B が開く")
	frB, unreadB := state(e.bID)
	if frB == "" || unreadB != 0 {
		t.Errorf("B が既読になっていません: %q %d", frB, unreadB)
	}
	if frC, unreadC := state(e.cID); frC != "" || unreadC != 1 {
		t.Errorf("C まで既読になりました: %q %d", frC, unreadC)
	}
	time.Sleep(1100 * time.Millisecond)
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "B が開き直す")
	if again, _ := state(e.bID); again != frB {
		t.Errorf("開き直して初回既読日時が変わりました: %s → %s", frB, again)
	}
	// 「未読に戻す」は自分の一覧の印だけ（差出人から見た既読は変わらない）
	if changed, _ := e.b.mailBulk(t, mail.BulkUnread, id); changed != 1 {
		t.Errorf("未読に戻せません: %d", changed)
	}
	if _, unread := state(e.bID); unread != 1 {
		t.Error("未読の印に戻っていません")
	}
	var rc struct {
		Read   int `json:"read"`
		Unread int `json:"unread"`
		Items  []struct {
			UserID      int64  `json:"user_id"`
			Read        bool   `json:"read"`
			FirstReadAt string `json:"first_read_at"`
		} `json:"items"`
	}
	res := e.a.do("GET", fmt.Sprintf("/api/mail/messages/%d/receipts", id), nil)
	mailExpect(t, res, http.StatusOK, "既読の状況")
	res.decode(t, &rc)
	if rc.Read != 1 || rc.Unread != 1 {
		t.Errorf("既読の状況の数: %+v", rc)
	}
	for _, it := range rc.Items {
		switch it.UserID {
		case e.bID:
			if !it.Read || it.FirstReadAt != frB {
				t.Errorf("B の既読の状況: %+v", it)
			}
		case e.cID:
			if it.Read || it.FirstReadAt != "" {
				t.Errorf("C の既読の状況: %+v", it)
			}
		}
	}
	// 「既読にする」（まとめて）も、差出人から見た既読は付けない
	e.c.mailBulk(t, mail.BulkRead, id)
	if fr, unread := state(e.cID); fr != "" || unread != 0 {
		t.Errorf("まとめて既読にしたときの C: %q %d", fr, unread)
	}
}

// 既読の状況は、そのメールの差出人だけ（管理者でも、宛先でも 403）。
func TestMailReceiptsOnlyForSender(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSend(t, []int64{e.bID, e.cID}, "既読の状況の権限")
	path := fmt.Sprintf("/api/mail/messages/%d/receipts", id)
	mailExpect(t, e.a.do("GET", path, nil), http.StatusOK, "差出人の A")
	for name, c := range map[string]*client{"差出人ではない管理者": e.admin, "宛先の B": e.b, "宛先の C": e.c} {
		if res := c.do("GET", path, nil); res.status != http.StatusForbidden {
			t.Errorf("%s に既読の状況が見えました: %d", name, res.status)
		}
	}
	if res := e.c.do("GET", "/api/mail/messages/999999/receipts", nil); res.status != http.StatusForbidden {
		t.Errorf("無いメールで答えが変わりました（有るかどうかが分かる）: %d", res.status)
	}
}

// ---------------------------------------------------------------------------
// 見られる範囲・添付
// ---------------------------------------------------------------------------

// 宛先でない C（管理者も）は、B あてのメールを ID で直接開けない・添付も取れない（404）。ID を推し量っても取れない。
func TestMailNonParticipantGets404(t *testing.T) {
	e := newMailEnv(t)
	id, attID := e.sendWithFile(t, e.a, []int64{e.bID}, "B だけへの連絡", "見積書.pdf")
	for name, c := range map[string]*client{"C": e.c, "管理者": e.admin} {
		if res := c.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil); res.status != http.StatusNotFound {
			t.Errorf("%s がメールを開けました: %d", name, res.status)
		}
		if res := c.do("GET", fmt.Sprintf("/api/mail/attachments/%d", attID), nil); res.status != http.StatusNotFound {
			t.Errorf("%s が添付を取れました: %d", name, res.status)
		}
		if res := c.do("POST", fmt.Sprintf("/api/mail/messages/%d/reply-all", id), map[string]any{}); res.status != http.StatusNotFound {
			t.Errorf("%s が全員に返信できました: %d", name, res.status)
		}
	}
	// 無い ID・ほかの人の下書きの添付も 404
	if res := e.b.do("GET", fmt.Sprintf("/api/mail/attachments/%d", attID+100), nil); res.status != http.StatusNotFound {
		t.Errorf("無い添付の ID: %d", res.status)
	}
	dc := e.c.mailDraft(t, []int64{e.aID}, "C の下書き")
	res := e.c.mailUpload(dc.ID, "下書きの添付.pdf", mailPDF("C の下書き"))
	mailExpect(t, res, http.StatusCreated, "C の下書きの添付")
	var catt struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &catt)
	if res := e.b.do("GET", fmt.Sprintf("/api/mail/attachments/%d", catt.ID), nil); res.status != http.StatusNotFound {
		t.Errorf("ほかの人の下書きの添付を取れました: %d", res.status)
	}
	mailExpect(t, e.c.do("GET", fmt.Sprintf("/api/mail/attachments/%d", catt.ID), nil), http.StatusOK, "下書きの本人は自分の添付を取れる")

	// 宛先の B は受け取れる（必ず添付として。形式はサーバーで決める・中で動かさない）
	resp := e.b.rawGet(fmt.Sprintf("/api/mail/attachments/%d", attID))
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, mailPDF("B だけへの連絡")) {
		t.Fatalf("宛先の B が添付を受け取れません: %d", resp.StatusCode)
	}
	for h, want := range map[string]string{
		"Content-Type": "application/pdf", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox", "Cache-Control": "private, no-store",
	} {
		if got := resp.Header.Get(h); got != want {
			t.Errorf("%s: %q（期待 %q）", h, got, want)
		}
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "filename*=UTF-8''") {
		t.Errorf("添付として返っていません: %q", cd)
	}
	// 途中から受け取れる（Range）
	req, _ := http.NewRequest("GET", e.h.ts.URL+fmt.Sprintf("/api/mail/attachments/%d", attID), nil)
	req.Header.Set("Range", "bytes=0-3")
	rr, err := e.b.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(rr.Body)
	_ = rr.Body.Close()
	if rr.StatusCode != http.StatusPartialContent || string(part) != "%PDF" {
		t.Errorf("Range: %d %q", rr.StatusCode, part)
	}
}

// 添付は共通の口で検査する（安全なものは受け付け、見つかったもの・検査器が止まっているときは受け付けない。どのファイルかを名前で示す）。
func TestMailAttachmentScanning(t *testing.T) {
	e := newMailEnv(t)
	d := e.a.mailDraft(t, []int64{e.bID}, "添付の検査")
	mailExpect(t, e.a.mailUpload(d.ID, "見積書.pdf", mailPDF("安全")), http.StatusCreated, "安全な添付")

	res := e.a.mailUpload(d.ID, "請求書.pdf", append(mailPDF("見つかる"), []byte(scantest.Marker)...))
	mailExpect(t, res, http.StatusUnprocessableEntity, "ウイルスが見つかった添付")
	if code, _, msg := mailErr(res); code != "file_unsafe" || !strings.Contains(msg, "「請求書.pdf」") {
		t.Errorf("見つかった添付の誤り（名前つき）: %s %s", code, msg)
	}
	e.h.scanner.Set(filescan.VerdictUnavailable, "検査器が止まっています")
	res = e.a.mailUpload(d.ID, "議事録.pdf", mailPDF("検査できない"))
	mailExpect(t, res, http.StatusUnprocessableEntity, "検査器を使えないときの添付")
	if code, _, msg := mailErr(res); code != "file_unsafe" || !strings.Contains(msg, "「議事録.pdf」") {
		t.Errorf("検査器を使えないときの誤り（名前つき）: %s %s", code, msg)
	}
	e.h.scanner.Set("", "")
	res = e.a.mailUpload(d.ID, "setup.exe", []byte("MZ this is not allowed"))
	mailExpect(t, res, http.StatusUnprocessableEntity, "実行ファイル")
	if _, _, msg := mailErr(res); !strings.Contains(msg, "「setup.exe」") {
		t.Errorf("形式で断ったときの誤り（名前つき）: %s", msg)
	}

	var got mailDraftResp
	e.a.do("GET", fmt.Sprintf("/api/mail/drafts/%d", d.ID), nil).decode(t, &got)
	if len(got.Attachments) != 1 || got.Attachments[0].Name != "見積書.pdf" {
		t.Errorf("受け付けた添付: %+v", got.Attachments)
	}
	if n := countTree(e.h.mailDir()); n != 1 {
		t.Errorf("置き場のファイルの数: %d", n)
	}
	if entries, _ := os.ReadDir(e.h.quarantine); len(entries) != 0 {
		t.Errorf("隔離の場所にファイルが残っています: %d", len(entries))
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM file_scan WHERE channel = 'mail' AND verdict = 'clean' AND target_type = 'mail_attachment'`); n != 1 {
		t.Errorf("検査の記録と添付の結び付け: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM file_scan WHERE channel = 'mail' AND verdict IN ('infected', 'unavailable')`); n != 2 {
		t.Errorf("受け付けなかった記録: %d", n)
	}
}

// 添付の数と合計は、会社の設定の上限まで（どのファイルかを名前で示す）。
func TestMailAttachmentLimits(t *testing.T) {
	e := newMailEnv(t)
	mailExpect(t, e.admin.do("PUT", "/api/mail/settings", map[string]any{"max_recipients": 20, "max_files": 1, "max_total_mb": 1}),
		http.StatusOK, "上限を変える")
	mailExpect(t, e.a.do("PUT", "/api/mail/settings", map[string]any{"max_recipients": 20, "max_files": 20, "max_total_mb": 100}),
		http.StatusForbidden, "管理の権限の無い人が上限を変える")
	d := e.a.mailDraft(t, []int64{e.bID}, "上限の試験")
	mailExpect(t, e.a.mailUpload(d.ID, "一つ目.pdf", mailPDF("1")), http.StatusCreated, "1 つ目")
	res := e.a.mailUpload(d.ID, "二つ目.pdf", mailPDF("2"))
	mailExpect(t, res, http.StatusUnprocessableEntity, "数の上限を超える")
	if _, fields, _ := mailErr(res); !strings.Contains(fields["file"], "「二つ目.pdf」") || !strings.Contains(fields["file"], "1 個まで") {
		t.Errorf("数の上限の誤り: %v", fields)
	}
	mailExpect(t, e.admin.do("PUT", "/api/mail/settings", map[string]any{"max_recipients": 20, "max_files": 5, "max_total_mb": 1}),
		http.StatusOK, "上限を変える")
	big := append(mailPDF("大きい"), bytes.Repeat([]byte("A"), 1<<20)...)
	res = e.a.mailUpload(d.ID, "大きい資料.pdf", big)
	mailExpect(t, res, http.StatusUnprocessableEntity, "合計の上限を超える")
	if _, fields, _ := mailErr(res); !strings.Contains(fields["file"], "「大きい資料.pdf」") {
		t.Errorf("合計の上限の誤り: %v", fields)
	}
	if n := countTree(e.h.mailDir()); n != 1 {
		t.Errorf("断った添付が置き場に残っています: %d", n)
	}
}

// ---------------------------------------------------------------------------
// 返信・下書き・二重送信・送ったあと
// ---------------------------------------------------------------------------

// 返信は、元の差出人へ。元のメールは変えず、新しいメールとして保存する（返信先・スレッド）。
func TestMailReply(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSend(t, []int64{e.bID, e.cID}, "相談")
	res := e.b.do("POST", fmt.Sprintf("/api/mail/messages/%d/reply", id), map[string]any{})
	mailExpect(t, res, http.StatusCreated, "返信の下書き")
	var d mailDraftResp
	res.decode(t, &d)
	if d.Kind != "reply" || d.Subject != "Re: 相談" || len(d.Recipients) != 1 || d.Recipients[0].ID != e.aID {
		t.Errorf("返信の下書き: %+v", d)
	}
	if d.ParentID == nil || *d.ParentID != id || d.ThreadID == nil || *d.ThreadID != id {
		t.Errorf("返信先・スレッド: %v %v", d.ParentID, d.ThreadID)
	}
	if !strings.Contains(d.Body, "----- 元のメール -----") {
		t.Errorf("元のメールの引用がありません: %q", d.Body)
	}
	e.b.mailSendDraft(t, d)
	if l := e.a.mailFolder(t, "inbox"); !l.has(d.ID) {
		t.Error("元の差出人に返信が届いていません")
	}
	if l := e.c.mailFolder(t, "inbox"); l.has(d.ID) {
		t.Error("返信（全員ではない）が C にも届きました")
	}
	var subject string
	if err := e.h.db.Read().QueryRowContext(context.Background(), `SELECT subject FROM mail_message WHERE id = ?`, id).Scan(&subject); err != nil || subject != "相談" {
		t.Errorf("元のメールが変わりました: %q %v", subject, err)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_reply' AND target_id = ?`, d.ID); n != 1 {
		t.Errorf("返信の操作履歴: %d", n)
	}
}

// 全員に返信は、元の差出人と宛先から、自分・重複・無効な人を除き、除いた人の名前を返す。
func TestMailReplyAllDedupesAndExcludes(t *testing.T) {
	e := newMailEnv(t)
	e.h.userWithRole("mail_d", "employee", e.dept)
	dID := e.h.mailUserID(t, "mail_d")
	id := e.a.mailSend(t, []int64{e.bID, e.cID, dID}, "みんなへ")
	e.h.mailExec(t, `UPDATE app_user SET is_active = 0 WHERE id = ?`, dID)

	res := e.b.do("POST", fmt.Sprintf("/api/mail/messages/%d/reply-all", id), map[string]any{})
	mailExpect(t, res, http.StatusCreated, "全員に返信の下書き")
	var d mailDraftResp
	res.decode(t, &d)
	if got := personIDs(d.Recipients); len(got) != 2 || got[0] != e.aID || got[1] != e.cID {
		t.Errorf("全員に返信の宛先（自分・無効な人を除く・元の差出人は 1 回）: %v", got)
	}
	if len(d.Excluded) != 1 || d.Excluded[0].Name != "mail_dさん" {
		t.Errorf("除いた人の名前: %+v", d.Excluded)
	}
	if d.Kind != "reply_all" {
		t.Errorf("種類: %s", d.Kind)
	}
	e.b.mailSendDraft(t, d)
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND role = 'recipient'`, d.ID); n != 2 {
		t.Errorf("全員に返信の宛先の行: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_reply_all' AND target_id = ?`, d.ID); n != 1 {
		t.Errorf("全員に返信の操作履歴: %d", n)
	}
}

// ---------------------------------------------------------------------------
// 転送
// ---------------------------------------------------------------------------

// mailForward は、転送の下書きを作る（作れなければ試験を止める）。
func (c *client) mailForward(t *testing.T, id int64) mailDraftResp {
	t.Helper()
	res := c.do("POST", fmt.Sprintf("/api/mail/messages/%d/forward", id), map[string]any{})
	mailExpect(t, res, http.StatusCreated, "転送の下書き")
	var d mailDraftResp
	res.decode(t, &d)
	return d
}

// 転送は、件名に「Fw: 」を付け、本文に元のメールの差出人・日時・宛先・件名と本文を引用し、宛先は空で作る。
// 元の添付は写しが入り（元の添付の行・実体はそのまま）、転送先を選んで送れる。元のメールは変わらない。
func TestMailForward(t *testing.T) {
	e := newMailEnv(t)
	id, attID := e.sendWithFile(t, e.a, []int64{e.bID, e.cID}, "見積の件", "見積書.pdf")
	before := countTree(e.h.mailDir())

	d := e.b.mailForward(t, id)
	if d.Kind != "forward" || d.Subject != "Fw: 見積の件" {
		t.Errorf("転送の下書き: kind=%q subject=%q", d.Kind, d.Subject)
	}
	if len(d.Recipients) != 0 {
		t.Errorf("転送の宛先は空のはずです: %+v", d.Recipients)
	}
	if d.ParentID == nil || *d.ParentID != id || d.ThreadID == nil || *d.ThreadID != id {
		t.Errorf("転送の元・つながり: %v %v", d.ParentID, d.ThreadID)
	}
	for _, want := range []string{
		"----- 元のメール -----", "差出人: mail_aさん", "宛先: mail_bさん、mail_cさん", "件名: 見積の件", "> 本文です。",
	} {
		if !strings.Contains(d.Body, want) {
			t.Errorf("引用に %q がありません: %q", want, d.Body)
		}
	}

	// 添付は「写し」が入る（元の添付の行でも、元の実体でもない）
	if len(d.Attachments) != 1 || d.Attachments[0].Name != "見積書.pdf" {
		t.Fatalf("転送の添付: %+v", d.Attachments)
	}
	copyID := d.Attachments[0].ID
	if copyID == attID {
		t.Fatal("元の添付の行を、そのまま転送の下書きに付けています")
	}
	var origStored, copyStored string
	for _, p := range []struct {
		id  int64
		out *string
	}{{attID, &origStored}, {copyID, &copyStored}} {
		if err := e.h.db.Read().QueryRowContext(context.Background(),
			`SELECT stored_name FROM mail_attachment WHERE id = ?`, p.id).Scan(p.out); err != nil {
			t.Fatal(err)
		}
	}
	if origStored == copyStored {
		t.Errorf("転送の添付が、元と同じ実体を指しています: %q", copyStored)
	}
	if n := countTree(e.h.mailDir()); n != before+1 {
		t.Errorf("置き場のファイルの数 = %d（写しが 1 つ増えるはず。前は %d）", n, before)
	}
	// 写しも、置いたファイルの記録と使用量に入る
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM stored_file WHERE owner_kind = 'mail_attachment' AND owner_id = ? AND purged_at IS NULL`, copyID); n != 1 {
		t.Errorf("写しの置いたファイルの記録: %d", n)
	}

	// 転送先を選んで送る（宛先は書く人が選ぶ）
	res := e.b.do("PUT", fmt.Sprintf("/api/mail/drafts/%d", d.ID), map[string]any{
		"subject": d.Subject, "body": d.Body, "recipient_ids": []int64{e.adminID}, "version": d.Version})
	mailExpect(t, res, http.StatusOK, "転送先を選ぶ")
	res.decode(t, &d)
	e.b.mailSendDraft(t, d)

	if l := e.admin.mailFolder(t, "inbox"); !l.has(d.ID) {
		t.Error("転送先に届いていません")
	}
	// 一覧・詳細で「転送」と分かる
	for _, it := range e.admin.mailFolder(t, "inbox").Items {
		if it.ID == d.ID && it.Kind != "forward" {
			t.Errorf("一覧の種類: %q", it.Kind)
		}
	}
	res = e.admin.do("GET", fmt.Sprintf("/api/mail/messages/%d", d.ID), nil)
	mailExpect(t, res, http.StatusOK, "転送の詳細")
	var m struct {
		Kind        string `json:"kind"`
		Subject     string `json:"subject"`
		Attachments []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"attachments"`
	}
	res.decode(t, &m)
	if m.Kind != "forward" || m.Subject != "Fw: 見積の件" || len(m.Attachments) != 1 {
		t.Errorf("転送の詳細: %+v", m)
	}
	// 転送先は、写した添付を受け取れる（中身は元と同じ）
	resp := e.admin.rawGet(fmt.Sprintf("/api/mail/attachments/%d", m.Attachments[0].ID))
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, mailPDF("見積の件")) {
		t.Errorf("転送先が添付を受け取れません: %d", resp.StatusCode)
	}

	// 元のメール・元の添付は変わらない
	var subject string
	if err := e.h.db.Read().QueryRowContext(context.Background(),
		`SELECT subject FROM mail_message WHERE id = ?`, id).Scan(&subject); err != nil || subject != "見積の件" {
		t.Errorf("元のメールが変わりました: %q %v", subject, err)
	}
	if st, _, _ := download(t, e.c, fmt.Sprintf("/api/mail/attachments/%d", attID), ""); st != http.StatusOK {
		t.Errorf("元の宛先が、元の添付を受け取れません: %d", st)
	}
	// 操作履歴（下書きを作った・送った）に「転送」が残る。件名は写さない
	if n := e.h.mailCount(t,
		`SELECT COUNT(*) FROM audit_log WHERE action = 'mail_draft_create' AND target_id = ? AND summary LIKE '%転送%'`, d.ID); n != 1 {
		t.Errorf("転送の下書きの操作履歴: %d", n)
	}
	if n := e.h.mailCount(t,
		`SELECT COUNT(*) FROM audit_log WHERE action = 'mail_send' AND target_id = ? AND summary LIKE '%転送%'`, d.ID); n != 1 {
		t.Errorf("転送の送信の操作履歴: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE summary LIKE '%見積の件%' OR detail_json LIKE '%見積の件%'`); n != 0 {
		t.Error("操作履歴に件名を写しました")
	}

	// 転送をもう一度転送しても「Fw:」は重ならない
	f2 := e.admin.mailForward(t, d.ID)
	if f2.Subject != "Fw: 見積の件" {
		t.Errorf("転送の転送の件名: %q", f2.Subject)
	}
}

// 元のメールを見られない人は転送できない（ほかの人のメール・自分の箱から完全に消したメールは「無い」と同じ）。
// 書く権限の無い人も転送できない（転送に新しい権限は作らない。「メールを書く」と同じ権限で確かめる）。
func TestMailForwardNeedsAccessToOriginal(t *testing.T) {
	e := newMailEnv(t)
	id, _ := e.sendWithFile(t, e.a, []int64{e.bID}, "B だけへの連絡", "見積書.pdf")
	path := fmt.Sprintf("/api/mail/messages/%d/forward", id)

	// 宛先でも差出人でもない人・監査の権限の無い管理者は 404（有るかどうかも見せない）
	for name, c := range map[string]*client{"C": e.c, "管理者": e.admin} {
		if res := c.do("POST", path, map[string]any{}); res.status != http.StatusNotFound {
			t.Errorf("%s が転送できました: %d", name, res.status)
		}
	}
	// 無いメールの ID も 404
	if res := e.b.do("POST", fmt.Sprintf("/api/mail/messages/%d/forward", id+1000), map[string]any{}); res.status != http.StatusNotFound {
		t.Errorf("無いメールの転送: %d", res.status)
	}
	// 書く権限の無い人（閲覧専用）は、受け取っていても転送できない（403）
	viewer := e.h.userWithRole("mail_viewer", "viewer", e.dept)
	vID := e.h.mailUserID(t, "mail_viewer")
	vid := e.a.mailSend(t, []int64{vID}, "閲覧専用の人へ")
	mailExpect(t, viewer.do("GET", fmt.Sprintf("/api/mail/messages/%d", vid), nil), http.StatusOK, "閲覧専用の人は読める")
	if res := viewer.do("POST", fmt.Sprintf("/api/mail/messages/%d/forward", vid), map[string]any{}); res.status != http.StatusForbidden {
		t.Errorf("書く権限の無い人が転送できました: %d", res.status)
	}
	// 自分の箱から完全に消したあとは、宛先だった人でも転送できない
	e.b.mailBulk(t, "trash", id)
	e.b.mailBulk(t, "purge", id)
	if res := e.b.do("POST", path, map[string]any{}); res.status != http.StatusNotFound {
		t.Errorf("完全に消したあとに転送できました: %d", res.status)
	}
	// どの場合も、転送の下書き・添付の写しは 1 つもできていない
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_message WHERE kind = 'forward'`); n != 0 {
		t.Errorf("転送の下書きができました: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_attachment`); n != 1 {
		t.Errorf("添付の写しができました（元の 1 件だけのはず）: %d", n)
	}
}

// 会社をまたいで転送できない: 添付の置いたファイルの記録がほかの会社のものなら、実体を写さずに断り、下書きも残さない
// （DB が汚された・ほかの会社の DB を戻した、と同じ状態。TestMailAttachmentOtherTenantNotServed と同じ確かめ方）。
func TestMailForwardDoesNotCrossCompany(t *testing.T) {
	e := newMailEnv(t)
	id, attID := e.sendWithFile(t, e.a, []int64{e.bID}, "ほかの会社の記録", "見積書.pdf")
	files := countTree(e.h.mailDir())
	const other = "99999999-8888-4777-8666-555555555555"
	e.h.mailExec(t, `UPDATE stored_file SET tenant_id = ? WHERE owner_kind = 'mail_attachment' AND owner_id = ?`, other, attID)

	res := e.b.do("POST", fmt.Sprintf("/api/mail/messages/%d/forward", id), map[string]any{})
	if res.status == http.StatusCreated {
		t.Fatalf("ほかの会社の記録の添付を転送できました: %s", res.body)
	}
	if code, _, _ := mailErr(res); code != "mail_attachment_unavailable" {
		t.Errorf("断り方: %d %s %s", res.status, code, res.body)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_message WHERE kind = 'forward'`); n != 0 {
		t.Errorf("転送の下書きが残りました: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_attachment`); n != 1 {
		t.Errorf("添付の写しができました（元の 1 件だけのはず）: %d", n)
	}
	if n := countTree(e.h.mailDir()); n != files {
		t.Errorf("置き場のファイルの数 = %d（増えないはず。前は %d）", n, files)
	}

	// 記録を戻せば、いつもどおり転送できる
	e.h.mailExec(t, `UPDATE stored_file SET tenant_id = 'local' WHERE owner_kind = 'mail_attachment' AND owner_id = ?`, attID)
	d := e.b.mailForward(t, id)
	if len(d.Attachments) != 1 {
		t.Errorf("記録を戻したあとの転送の添付: %+v", d.Attachments)
	}
}

// 監査の一覧・詳細でも「転送」と分かる（種類はメールの kind。件名・本文は一覧に出さない）。
func TestMailForwardShownInAudit(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSend(t, []int64{e.bID}, "監査に出す転送の元")
	d := e.b.mailForward(t, id)
	res := e.b.do("PUT", fmt.Sprintf("/api/mail/drafts/%d", d.ID), map[string]any{
		"subject": d.Subject, "body": d.Body, "recipient_ids": []int64{e.cID}, "version": d.Version})
	mailExpect(t, res, http.StatusOK, "転送先を選ぶ")
	res.decode(t, &d)
	e.b.mailSendDraft(t, d)

	e.h.grantRolePermission(t, "admin", rbac.PermMailAudit)
	res = e.admin.do("POST", "/api/mail/audit/search", map[string]any{"reason": "転送の確認"})
	mailExpect(t, res, http.StatusOK, "監査の一覧")
	var list struct {
		Items []struct {
			ID   int64  `json:"id"`
			Kind string `json:"kind"`
		} `json:"items"`
	}
	res.decode(t, &list)
	found := false
	for _, it := range list.Items {
		if it.ID == d.ID {
			found = true
			if it.Kind != "forward" {
				t.Errorf("監査の一覧の種類: %q", it.Kind)
			}
		}
	}
	if !found {
		t.Fatalf("監査の一覧に転送がありません: %s", res.body)
	}
	res = e.admin.do("POST", fmt.Sprintf("/api/mail/audit/messages/%d", d.ID), map[string]any{"reason": "転送の確認"})
	mailExpect(t, res, http.StatusOK, "監査の詳細")
	var m struct {
		Kind string `json:"kind"`
	}
	res.decode(t, &m)
	if m.Kind != "forward" {
		t.Errorf("監査の詳細の種類: %q", m.Kind)
	}
}

// 同じ下書きを同時に何度送っても、送れるのは 1 回だけ（ほかは 409）。お知らせ・箱の行も 1 回分。
func TestMailConcurrentSendOnlyOnce(t *testing.T) {
	e := newMailEnv(t)
	d := e.a.mailDraft(t, []int64{e.bID}, "二重送信の試験")
	const n = 8
	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses[i] = e.a.mailRawPost(fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version})
		}(i)
	}
	wg.Wait()
	ok, conflict := 0, 0
	for _, s := range statuses {
		switch s {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			conflict++
		}
	}
	if ok != 1 || conflict != n-1 {
		t.Fatalf("同時の送信の結果: %v", statuses)
	}
	if got := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ?`, d.ID); got != 2 {
		t.Errorf("箱の行: %d", got)
	}
	if got := e.h.mailCount(t, `SELECT COUNT(*) FROM notification WHERE source_type = 'mail_message' AND source_id = ?`, d.ID); got != 1 {
		t.Errorf("お知らせ: %d", got)
	}
	if got := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_send' AND target_id = ?`, d.ID); got != 1 {
		t.Errorf("送信の操作履歴: %d", got)
	}
}

// 送ったあとは変えられない（下書きの API は 409・変える経路は無い・DB でも拒む）。
func TestMailSentMessageCannotBeChanged(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	d := e.a.mailDraft(t, []int64{e.bID}, "送ったあとの件名")
	e.a.mailSendDraft(t, d)
	path := fmt.Sprintf("/api/mail/drafts/%d", d.ID)
	mailExpect(t, e.a.do("PUT", path, map[string]any{"subject": "書き換え", "body": "", "recipient_ids": []int64{e.cID}, "version": d.Version + 1}),
		http.StatusConflict, "送ったメールを下書きとして変える")
	mailExpect(t, e.a.mailUpload(d.ID, "あと.pdf", mailPDF("あと")), http.StatusConflict, "送ったメールに添付を足す")
	mailExpect(t, e.a.do("DELETE", path, nil), http.StatusConflict, "送ったメールを下書きとして消す")
	mailExpect(t, e.a.do("GET", path, nil), http.StatusNotFound, "送ったメールを下書きとして開く")
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		if res := e.a.do(m, fmt.Sprintf("/api/mail/messages/%d", d.ID), map[string]any{"subject": "書き換え"}); res.status != http.StatusMethodNotAllowed {
			t.Errorf("%s /api/mail/messages/{id} が受け付けられました: %d", m, res.status)
		}
	}
	if _, err := e.h.db.Write().ExecContext(ctx, `UPDATE mail_message SET subject = '書き換え' WHERE id = ?`, d.ID); err == nil {
		t.Error("DB で件名を書き換えられました")
	}
	if _, err := e.h.db.Write().ExecContext(ctx, `UPDATE mail_message SET body = '書き換え' WHERE id = ?`, d.ID); err == nil {
		t.Error("DB で本文を書き換えられました")
	}
	if _, err := e.h.db.Write().ExecContext(ctx, `INSERT INTO mail_recipient (message_id, user_id, sort_order) VALUES (?, ?, 5)`, d.ID, e.cID); err == nil {
		t.Error("DB で宛先を足せました")
	}
	if _, err := e.h.db.Write().ExecContext(ctx, `DELETE FROM mail_recipient WHERE message_id = ?`, d.ID); err == nil {
		t.Error("DB で宛先を消せました")
	}
	var m struct {
		Subject string `json:"subject"`
	}
	e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", d.ID), nil).decode(t, &m)
	if m.Subject != "送ったあとの件名" {
		t.Errorf("送ったメールが変わりました: %q", m.Subject)
	}
}

// 下書きは作る・直す（版が違えば 409）・消す（添付のファイルも）ができる。本人だけ。
func TestMailDraftsCreateEditDelete(t *testing.T) {
	e := newMailEnv(t)
	d := e.a.mailDraft(t, []int64{e.bID}, "下書き")
	path := fmt.Sprintf("/api/mail/drafts/%d", d.ID)
	res := e.a.do("PUT", path, map[string]any{"subject": "下書き（直した）", "body": "直した本文", "recipient_ids": []int64{e.bID, e.cID}, "version": d.Version})
	mailExpect(t, res, http.StatusOK, "下書きを直す")
	var d2 mailDraftResp
	res.decode(t, &d2)
	if d2.Version != d.Version+1 || len(d2.Recipients) != 2 || d2.Subject != "下書き（直した）" {
		t.Errorf("直した下書き: %+v", d2)
	}
	mailExpect(t, e.a.do("PUT", path, map[string]any{"subject": "古い版", "version": d.Version}), http.StatusConflict, "古い版で直す")

	var list struct {
		Items []struct {
			ID             int64  `json:"id"`
			Subject        string `json:"subject"`
			RecipientCount int    `json:"recipient_count"`
		} `json:"items"`
		Total int `json:"total"`
	}
	e.a.do("GET", "/api/mail/drafts", nil).decode(t, &list)
	if list.Total != 1 || list.Items[0].Subject != "下書き（直した）" || list.Items[0].RecipientCount != 2 {
		t.Errorf("下書きの一覧: %+v", list)
	}
	mailExpect(t, e.b.do("GET", path, nil), http.StatusNotFound, "ほかの人の下書きを開く")
	mailExpect(t, e.b.do("DELETE", path, nil), http.StatusNotFound, "ほかの人の下書きを消す")

	mailExpect(t, e.a.mailUpload(d.ID, "下書きの添付.pdf", mailPDF("下書き")), http.StatusCreated, "下書きに添付")
	if n := countTree(e.h.mailDir()); n != 1 {
		t.Fatalf("添付の実体: %d", n)
	}
	mailExpect(t, e.a.do("DELETE", path, nil), http.StatusOK, "下書きを消す")
	mailExpect(t, e.a.do("GET", path, nil), http.StatusNotFound, "消した下書き")
	if n := countTree(e.h.mailDir()); n != 0 {
		t.Errorf("消した下書きの添付の実体が残っています: %d", n)
	}
	if l := e.b.mailFolder(t, "inbox"); l.Total != 0 {
		t.Error("下書きが届いています")
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action IN ('mail_draft_create', 'mail_draft_save', 'mail_draft_delete', 'mail_attachment_add')`); n != 4 {
		t.Errorf("下書きの操作履歴: %d", n)
	}
}

// ---------------------------------------------------------------------------
// ごみ箱・完全に消す・実体の片付け
// ---------------------------------------------------------------------------

// 差出人が送信済みの自分の分をごみ箱へ移して消しても、宛先の人は見られる（添付も受け取れる）。
func TestMailSenderPurgeKeepsRecipientCopy(t *testing.T) {
	e := newMailEnv(t)
	id, attID := e.sendWithFile(t, e.a, []int64{e.bID}, "差出人が消す", "資料.pdf")
	if changed, _ := e.a.mailBulk(t, mail.BulkPurge, id); changed != 0 {
		t.Error("ごみ箱に入れていないものを完全に消せました")
	}
	if changed, _ := e.a.mailBulk(t, mail.BulkTrash, id); changed != 1 {
		t.Fatal("ごみ箱へ移せません")
	}
	if l := e.a.mailFolder(t, "trash"); !l.has(id) {
		t.Error("ごみ箱に入っていません")
	}
	if changed, _ := e.a.mailBulk(t, mail.BulkPurge, id); changed != 1 {
		t.Fatal("完全に消せません")
	}
	mailExpect(t, e.a.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusNotFound, "消した差出人が開く")
	if l := e.a.mailFolder(t, "sent"); l.has(id) {
		t.Error("消したのに送信済みに残っています")
	}
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "宛先の B が開く")
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/attachments/%d", attID), nil), http.StatusOK, "宛先の B が添付を受け取る")
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action IN ('mail_trash', 'mail_purge_own')`); n != 2 {
		t.Errorf("ごみ箱へ・完全に消すの操作履歴: %d", n)
	}
}

// 宛先の 1 人が消しても、ほかの人は見られ、添付の実体（1 通に 1 つ）も残る。戻すこともできる。
func TestMailOneRecipientPurgeKeepsOthers(t *testing.T) {
	e := newMailEnv(t)
	id, attID := e.sendWithFile(t, e.a, []int64{e.bID, e.cID}, "1 人が消す", "資料.pdf")
	if n := countTree(e.h.mailDir()); n != 1 {
		t.Fatalf("添付の実体は 1 通に 1 つ（宛先の人数だけ写さない）: %d", n)
	}
	e.b.mailBulk(t, mail.BulkTrash, id)
	if changed, _ := e.b.mailBulk(t, mail.BulkRestore, id); changed != 1 {
		t.Error("ごみ箱から戻せません")
	}
	if l := e.b.mailFolder(t, "inbox"); !l.has(id) {
		t.Error("戻したメールが受信にありません")
	}
	e.b.mailBulk(t, mail.BulkTrash, id)
	e.b.mailBulk(t, mail.BulkPurge, id)
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusNotFound, "消した B")
	mailExpect(t, e.c.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "C は見られる")
	mailExpect(t, e.c.do("GET", fmt.Sprintf("/api/mail/attachments/%d", attID), nil), http.StatusOK, "C は添付を受け取れる")
	mailExpect(t, e.a.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "差出人の A は見られる")
	if n := countTree(e.h.mailDir()); n != 1 {
		t.Errorf("添付の実体が消えました: %d", n)
	}
	if changed, _ := e.b.mailBulk(t, mail.BulkRestore, id); changed != 0 {
		t.Error("完全に消したものを戻せました")
	}
}

// 本文と添付の実体を消すのは、全員が消して、最低の保持の日数を過ぎたときだけ（毎日の片付け）。
func TestMailContentPurgeNeedsAllAndRetention(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	mailExpect(t, e.a.do("PUT", "/api/mail/retention", map[string]any{"trash_days": 30, "min_retention_days": 10}),
		http.StatusForbidden, "保持の権限の無い人が保持の期間を変える")
	mailExpect(t, e.admin.do("PUT", "/api/mail/retention", map[string]any{"trash_days": 30, "min_retention_days": 10}),
		http.StatusOK, "保持の期間を変える")
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_retention_update'`); n != 1 {
		t.Errorf("保持の設定の変更の操作履歴: %d", n)
	}
	id, _ := e.sendWithFile(t, e.a, []int64{e.bID, e.cID}, "片付けの試験", "片付け.pdf")
	svc := mail.NewService(e.h.db, mail.NewFiles(e.h.mailDir(), e.h.mailVault(t), nil, 0, nil))
	now := timeutil.Now()
	purge := func(c *client) {
		t.Helper()
		c.mailBulk(t, mail.BulkTrash, id)
		c.mailBulk(t, mail.BulkPurge, id)
	}
	purge(e.a)
	purge(e.b)
	if res, err := svc.Cleanup(ctx, now.AddDate(0, 0, 20)); err != nil || res.Messages != 0 {
		t.Fatalf("C が残っているのに消しました: %+v %v", res, err)
	}
	purge(e.c)
	if res, _ := svc.Cleanup(ctx, now.AddDate(0, 0, 5)); res.Messages != 0 {
		t.Error("最低の保持の日数の前に消しました")
	}
	if e.h.mailCount(t, `SELECT COUNT(*) FROM mail_message WHERE id = ?`, id) != 1 || countTree(e.h.mailDir()) != 1 {
		t.Fatal("本文か添付の実体が早く消えました")
	}
	res, err := svc.Cleanup(ctx, now.AddDate(0, 0, 11))
	if err != nil || res.Messages != 1 || res.Attachments != 1 {
		t.Fatalf("片付け: %+v %v", res, err)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM mail_message WHERE id = ?`, `SELECT COUNT(*) FROM mail_box WHERE message_id = ?`,
		`SELECT COUNT(*) FROM mail_recipient WHERE message_id = ?`, `SELECT COUNT(*) FROM mail_attachment WHERE message_id = ?`,
	} {
		if n := e.h.mailCount(t, q, id); n != 0 {
			t.Errorf("行が残っています（%s）: %d", q, n)
		}
	}
	if n := countTree(e.h.mailDir()); n != 0 {
		t.Errorf("添付の実体が残っています: %d", n)
	}
}

// ---------------------------------------------------------------------------
// 権限・機能・お知らせ
// ---------------------------------------------------------------------------

// 権限を外すと次の操作から 403 になり、お知らせ・件数からも外れる。戻すと、また見える（消していないため）。
func TestMailPermissionRevokedThenRestored(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	id := e.a.mailSend(t, []int64{e.bID}, "権限の試験の件名")
	before := e.b.notices(t)
	if before.mailCount() != 1 || before.Unread != 1 {
		t.Fatalf("権限があるときのお知らせ: %+v", before)
	}
	for _, it := range before.Items {
		if it.Kind == mail.NotificationKind && (it.Title != "新しい社内メール" || !strings.Contains(it.Body, "mail_aさん") ||
			strings.Contains(it.Title+it.Body, "権限の試験の件名") || strings.Contains(it.Title+it.Body, "本文です")) {
			t.Errorf("お知らせに件名・本文を入れました、または差出人がありません: %+v", it)
		}
	}
	if n := e.b.bootUnreadMail(t); n == nil || *n != 1 {
		t.Fatalf("権限があるときの未読の社内メール: %v", n)
	}

	if err := rbac.SaveIndividual(ctx, e.h.db.Write(), e.bID, map[string]rbac.Source{}); err != nil {
		t.Fatal(err)
	}
	mailExpect(t, e.b.do("GET", "/api/mail/messages", nil), http.StatusForbidden, "権限を外した B の一覧")
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusForbidden, "権限を外した B の詳細")
	after := e.b.notices(t)
	if after.mailCount() != 0 || after.Unread != 0 {
		t.Errorf("権限を外したのに、お知らせ・未読の数に出ます: %+v", after)
	}
	if n := e.b.bootUnreadMail(t); n != nil {
		t.Errorf("権限を外したのに、未読の社内メールの数を返しました: %d", *n)
	}
	var dash struct {
		UnreadMail *int `json:"unread_mail"`
	}
	e.b.do("GET", "/api/dashboard", nil).decode(t, &dash)
	if dash.UnreadMail != nil {
		t.Error("権限を外したのに、ホームに未読の社内メールを出しました")
	}
	mailExpect(t, e.b.do("POST", "/api/notifications/read-all", nil), http.StatusOK, "すべて既読にする")
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM notification_recipient nr JOIN notification n ON n.id = nr.notification_id
        WHERE n.kind = 'mail' AND nr.user_id = ? AND nr.read_at IS NULL`, e.bID); n != 1 {
		t.Error("見えないお知らせまで既読にしました")
	}
	var cand struct {
		Items []mailPersonResp `json:"items"`
	}
	e.a.do("GET", "/api/mail/recipients?q=mail_b", nil).decode(t, &cand)
	if len(cand.Items) != 0 {
		t.Error("権限の無い人が宛先の候補に出ました")
	}

	if err := rbac.SetRoleMode(ctx, e.h.db.Write(), e.bID); err != nil {
		t.Fatal(err)
	}
	if again := e.b.notices(t); again.mailCount() != 1 || again.Unread != 1 {
		t.Errorf("権限を戻したのに、お知らせが見えません: %+v", again)
	}
	if n := e.b.bootUnreadMail(t); n == nil || *n != 1 {
		t.Errorf("権限を戻したのに、未読の社内メールの数が出ません: %v", n)
	}
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "権限を戻した B の詳細")
}

// 機能を止めた会社では、API も（止めた機能として）断り、お知らせ・件数にも出さない。止めてもデータは消さない。
func TestMailModuleDisabledHidesMailAndNotices(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	id := e.a.mailSend(t, []int64{e.bID}, "機能を止める試験")
	if _, err := modules.Disable(ctx, e.h.db, modules.Mail, nil); err != nil {
		t.Fatal(err)
	}
	res := e.b.do("GET", "/api/mail/messages", nil)
	if code, _, _ := mailErr(res); res.status != http.StatusNotFound || code != "module_disabled" {
		t.Errorf("止めた機能の API: %d %s", res.status, code)
	}
	if n := e.b.notices(t); n.mailCount() != 0 || n.Unread != 0 {
		t.Errorf("止めた機能のお知らせ: %+v", n)
	}
	if n := e.b.bootUnreadMail(t); n != nil {
		t.Error("止めた機能の未読の数を返しました")
	}
	if _, err := modules.Enable(ctx, e.h.db, modules.Mail, true, nil); err != nil {
		t.Fatal(err)
	}
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "使うに戻したあと")
}

// 全員宛て送信の権限の無い人は、送れる人全員（3 人以上）を手で選ぶ・宛先の上限を超える、のどちらでも送れない（403）。
func TestMailAllSendBypassBlockedWithoutPermission(t *testing.T) {
	e := newMailEnv(t) // A から見て送れる人: 管理者・B・C の 3 人
	d := e.a.mailDraft(t, []int64{e.adminID, e.bID, e.cID}, "手で全員を選ぶ")
	res := e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version})
	mailExpect(t, res, http.StatusForbidden, "送れる人全員を手で選んで送る")
	if code, _, _ := mailErr(res); code != "mail_limit" {
		t.Errorf("誤りの種類: %s", code)
	}
	mailExpect(t, e.a.do("POST", "/api/mail/drafts", map[string]any{"subject": "全員", "to_all": true}), http.StatusForbidden, "全員宛ての下書き")

	mailExpect(t, e.admin.do("PUT", "/api/mail/settings", map[string]any{"max_recipients": 2, "max_files": 10, "max_total_mb": 25}),
		http.StatusOK, "宛先の上限を 2 にする")
	e.h.userWithRole("mail_d", "employee", e.dept)
	e.h.userWithRole("mail_e", "employee", e.dept)
	dID := e.h.mailUserID(t, "mail_d")
	d2 := e.a.mailDraft(t, []int64{e.bID, e.cID, dID}, "上限を超える")
	res = e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d2.ID), map[string]any{"version": d2.Version})
	mailExpect(t, res, http.StatusForbidden, "宛先の上限を超えて送る")
	if _, _, msg := mailErr(res); !strings.Contains(msg, "2 人まで") {
		t.Errorf("上限の案内: %s", msg)
	}
	e.a.mailSend(t, []int64{e.bID, e.cID}, "上限まで")
	// 全員宛て送信の権限を持つ人は、上限を超えて選べる
	e.admin.mailSend(t, []int64{e.aID, e.bID, e.cID}, "管理者は上限を超えて送れる")
}

// ---------------------------------------------------------------------------
// 監査・書き出し・会社全体からの完全削除
// ---------------------------------------------------------------------------

// 管理者でも、監査の権限が無ければ他人の本文を読めない。明示的に付けると、理由を入れて読め、見るたびに理由つきで記録される（既読にはしない）。
func TestMailAuditNeedsExplicitPermissionAndReason(t *testing.T) {
	e := newMailEnv(t)
	id, attID := e.sendWithFile(t, e.a, []int64{e.bID}, "監査の試験の件名", "監査.pdf")
	path := fmt.Sprintf("/api/mail/audit/messages/%d", id)
	mailExpect(t, e.admin.do("POST", path, map[string]any{"reason": "調査"}), http.StatusForbidden, "監査の権限の無い管理者")
	mailExpect(t, e.admin.do("POST", "/api/mail/audit/search", map[string]any{"reason": "調査"}), http.StatusForbidden, "監査の権限の無い管理者の一覧")
	mailExpect(t, e.admin.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusNotFound, "管理者が通常の画面で開く")

	e.h.grantRolePermission(t, "admin", rbac.PermMailAudit)
	mailExpect(t, e.admin.do("POST", path, map[string]any{"reason": "  "}), http.StatusUnprocessableEntity, "理由の無い監査")
	res := e.admin.do("POST", path, map[string]any{"reason": "情報漏えいの調査のため"})
	mailExpect(t, res, http.StatusOK, "理由を入れた監査")
	var m struct {
		Subject  string `json:"subject"`
		Body     string `json:"body"`
		Receipts struct {
			Total int `json:"total"`
		} `json:"receipts"`
	}
	res.decode(t, &m)
	if m.Subject != "監査の試験の件名" || m.Receipts.Total != 1 {
		t.Errorf("監査の詳細: %+v", m)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_audit_view' AND target_id = ? AND detail_json LIKE '%情報漏えいの調査のため%'`, id); n != 1 {
		t.Errorf("監査での閲覧の記録（理由つき）: %d", n)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE summary LIKE '%監査の試験の件名%' OR detail_json LIKE '%監査の試験の件名%'`); n != 0 {
		t.Error("操作履歴に件名を写しました")
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND user_id = ? AND first_read_at IS NULL AND is_unread = 1`, id, e.bID); n != 1 {
		t.Error("監査で開いたのに、宛先の既読が付きました")
	}
	res = e.admin.do("POST", "/api/mail/audit/search", map[string]any{"reason": "定期の確認"})
	mailExpect(t, res, http.StatusOK, "監査の一覧")
	if !strings.Contains(string(res.body), fmt.Sprintf(`"id":%d`, id)) || strings.Contains(string(res.body), "監査の試験の件名") {
		t.Errorf("監査の一覧（差出人・宛先の数・日時だけ）: %s", res.body)
	}
	res = e.admin.do("POST", fmt.Sprintf("/api/mail/audit/attachments/%d/download", attID), map[string]any{"reason": "添付の確認"})
	mailExpect(t, res, http.StatusOK, "監査で添付を開く")
	if !bytes.Equal(res.body, mailPDF("監査の試験の件名")) {
		t.Error("監査で開いた添付の中身が違います")
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_audit_view'`); n != 3 {
		t.Errorf("監査での閲覧の記録の数（詳細・一覧・添付）: %d", n)
	}
}

func exportZip(t *testing.T, c *client) map[string][]byte {
	t.Helper()
	res := c.do("GET", "/api/export/all", nil)
	mailExpect(t, res, http.StatusOK, "全データの書き出し")
	zr, err := zip.NewReader(bytes.NewReader(res.body), int64(len(res.body)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		files[f.Name] = b
	}
	return files
}

// 全データの書き出しには、社内メールの監査の権限が無ければ、社内メール（表・添付・お知らせ・添付の検査の記録）を入れない。
func TestMailExportAllExcludesMailWithoutAudit(t *testing.T) {
	e := newMailEnv(t)
	e.sendWithFile(t, e.a, []int64{e.bID}, "書き出しの試験", "持ち出し禁止.pdf")
	files := exportZip(t, e.admin)
	for name := range files {
		if strings.HasPrefix(name, "データ/mail_") || strings.HasPrefix(name, "社内メールの添付/") {
			t.Errorf("監査の権限が無いのに社内メールを書き出しました: %s", name)
		}
	}
	if strings.Contains(string(files["データ/notification.csv"]), "新しい社内メール") {
		t.Error("社内メールのお知らせを書き出しました")
	}
	if strings.Contains(string(files["データ/file_scan.csv"]), "持ち出し禁止.pdf") {
		t.Error("社内メールの添付の名前（検査の記録）を書き出しました")
	}
	if !strings.Contains(string(files["はじめにお読みください.txt"]), "社内メールは含めていません（監査の権限が必要）") {
		t.Error("説明書きに、社内メールを含めていないことが書いてありません")
	}
	var info struct {
		MailIncluded bool   `json:"mail_included"`
		MailNote     string `json:"mail_note"`
	}
	if err := json.Unmarshal(files["export-info.json"], &info); err != nil || info.MailIncluded || info.MailNote == "" {
		t.Errorf("要約: %+v %v", info, err)
	}

	e.h.grantRolePermission(t, "admin", rbac.PermMailAudit)
	files = exportZip(t, e.admin)
	if !strings.Contains(string(files["データ/mail_message.csv"]), "書き出しの試験") {
		t.Error("監査の権限があるのに、社内メールの表が入っていません")
	}
	n := 0
	for name := range files {
		if strings.HasPrefix(name, "社内メールの添付/") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("社内メールの添付の実体: %d", n)
	}
	if c := e.h.mailCount(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'mail_audit_view' AND detail_json LIKE '%export_all%'`); c != 1 {
		t.Errorf("社内メールを含めた書き出しの記録: %d", c)
	}
}

// 会社全体からの完全削除は、専用の権限（管理者にも初期では無い）と、直前の再認証が要る（この版は再認証を持たないため、いつも断る）。
func TestMailCompanyPurgeNeedsPermissionAndReauth(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSend(t, []int64{e.bID}, "完全削除の試験")
	res := e.admin.do("POST", "/api/mail/admin/purge", map[string]any{"message_id": id, "reason": "誤送信"})
	mailExpect(t, res, http.StatusForbidden, "権限の無い完全削除")
	if code, _, _ := mailErr(res); code != "forbidden" {
		t.Errorf("権限の誤り: %s", code)
	}
	e.h.grantRolePermission(t, "admin", rbac.PermMailPurge)
	res = e.admin.do("POST", "/api/mail/admin/purge", map[string]any{"message_id": id, "reason": "誤送信"})
	mailExpect(t, res, http.StatusForbidden, "再認証の無い完全削除")
	if code, _, _ := mailErr(res); code != "reauth_required" {
		t.Errorf("再認証の誤り: %s", code)
	}
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "断ったあとも残っている")
}

// お知らせは宛先ごとに 1 つ（1 通で 1 回だけ）。差出人には出さない。件名・本文は入れない。
func TestMailNotificationOncePerRecipient(t *testing.T) {
	e := newMailEnv(t)
	d := e.a.mailDraft(t, []int64{e.bID, e.cID}, "お知らせの試験の件名")
	e.a.mailSendDraft(t, d)
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM notification WHERE source_type = 'mail_message' AND source_id = ?`, d.ID); n != 1 {
		t.Errorf("お知らせの数: %d", n)
	}
	rows, err := e.h.db.Read().QueryContext(context.Background(), `
        SELECT nr.user_id FROM notification_recipient nr JOIN notification n ON n.id = nr.notification_id
        WHERE n.source_type = 'mail_message' AND n.source_id = ? ORDER BY nr.user_id`, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		got = append(got, id)
	}
	_ = rows.Close()
	want := []int64{e.bID, e.cID}
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("お知らせの宛先: %v（期待 %v）", got, want)
	}
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM notification WHERE kind = 'mail' AND (title LIKE '%お知らせの試験の件名%' OR body LIKE '%お知らせの試験の件名%')`); n != 0 {
		t.Error("お知らせに件名を入れました")
	}
	mailExpect(t, e.a.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version}), http.StatusConflict, "もう一度送る")
	if n := e.h.mailCount(t, `SELECT COUNT(*) FROM notification WHERE source_type = 'mail_message' AND source_id = ?`, d.ID); n != 1 {
		t.Errorf("もう一度送ろうとしたあとのお知らせの数: %d", n)
	}
	if e.a.notices(t).mailCount() != 0 {
		t.Error("差出人にお知らせが出ました")
	}
}

// 500 人宛てでも、お知らせ 1 件＋宛先の行 500・添付の実体は 1 つ。
func TestMailSendAllTo500Recipients(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	if _, err := modules.Enable(ctx, h.db, modules.Mail, true, nil); err != nil {
		t.Fatal(err)
	}
	now := timeutil.NowString()
	if err := h.db.Tx(ctx, func(tx *sql.Tx) error {
		var roleID int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM role WHERE code = 'employee'`).Scan(&roleID); err != nil {
			return err
		}
		for i := 0; i < 500; i++ {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO app_user (login_id, display_name, password_hash, password_changed_at, created_at, updated_at, is_active)
                VALUES (?, ?, 'not-used', ?, ?, ?, 1)`, fmt.Sprintf("bulk%03d", i), fmt.Sprintf("社員%03d", i), now, now, now)
			if err != nil {
				return err
			}
			uid, _ := res.LastInsertId()
			if _, err := tx.ExecContext(ctx, `INSERT INTO user_role (user_id, role_id) VALUES (?, ?)`, uid, roleID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	admin := h.login("admin", adminPassword)
	res := admin.do("POST", "/api/mail/drafts", map[string]any{"subject": "全社のお知らせ（500 人）", "body": "全員へ", "to_all": true})
	mailExpect(t, res, http.StatusCreated, "全員宛ての下書き")
	var d mailDraftResp
	res.decode(t, &d)
	mailExpect(t, admin.mailUpload(d.ID, "全社通知.pdf", mailPDF("500 人")), http.StatusCreated, "添付")
	start := time.Now()
	res = admin.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version, "confirm_count": 500})
	elapsed := time.Since(start)
	mailExpect(t, res, http.StatusOK, "500 人へ送る")
	t.Logf("500 人宛ての送信（添付 1 つ）にかかった時間: %v", elapsed)
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM notification WHERE source_type = 'mail_message' AND source_id = ?`:                                                                   1,
		`SELECT COUNT(*) FROM notification_recipient nr JOIN notification n ON n.id = nr.notification_id WHERE n.source_type = 'mail_message' AND n.source_id = ?`: 500,
		`SELECT COUNT(*) FROM mail_box WHERE message_id = ? AND role = 'recipient'`:                                                                                500,
		`SELECT COUNT(*) FROM mail_recipient WHERE message_id = ?`:                                                                                                 500,
		`SELECT COUNT(*) FROM mail_attachment WHERE message_id = ?`:                                                                                                1,
	} {
		if n := h.mailCount(t, q, d.ID); n != want {
			t.Errorf("%s: %d（期待 %d）", q, n, want)
		}
	}
	if n := countTree(h.mailDir()); n != 1 {
		t.Errorf("添付の実体（宛先の人数だけ写さない）: %d", n)
	}
}

// バックアップ → 試しの復元に、社内メールの添付が入り、SHA-256 で照らされる。
func TestMailBackupAndTestRestoreIncludeMailAttachments(t *testing.T) {
	var backupDir string
	e := newMailEnvWith(t, func(o *server.Options) {
		backupDir = o.Config.Storage.BackupDir
		o.Backup = backup.NewManager(backup.Options{
			DB: o.DB, DataDir: o.Config.Storage.DataDir, DatabasePath: o.DB.Path(),
			AttachmentDir: filepath.Join(o.Config.Storage.DataDir, "data", "attachments"), MailAttachmentDir: o.Config.MailAttachmentDir(),
			BackupDir: backupDir, AppVersion: "test",
			// 書庫の中の内容の記録を読む試験のため、前の形式（1 つのファイル）で作る（世代の置き場の社内メールの添付は backup の試験で確かめる）
			Format: backup.FormatArchive,
		})
	})
	_, attID := e.sendWithFile(t, e.a, []int64{e.bID}, "バックアップの試験", "バックアップ.pdf")
	res := e.admin.do("POST", "/api/backups", map[string]any{"note": "社内メールの試験"})
	mailExpect(t, res, http.StatusCreated, "バックアップを作る")
	var archive struct {
		Name string `json:"name"`
	}
	res.decode(t, &archive)
	res = e.admin.do("POST", "/api/backups/"+archive.Name+"/test-restore", map[string]any{})
	mailExpect(t, res, http.StatusOK, "試しの復元")
	var tr struct {
		OK              bool     `json:"ok"`
		MailAttachments int      `json:"mail_attachments"`
		Problems        []string `json:"problems"`
		Steps           []string `json:"steps"`
	}
	res.decode(t, &tr)
	if !tr.OK || tr.MailAttachments != 1 {
		t.Fatalf("試しの復元に社内メールの添付が入っていません: %+v", tr)
	}
	var sum, stored string
	if err := e.h.db.Read().QueryRowContext(context.Background(), `SELECT sha256, stored_name FROM mail_attachment WHERE id = ?`, attID).Scan(&sum, &stored); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(filepath.Join(backupDir, archive.Name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = zr.Close() }()
	var mf struct {
		MailAttachments map[string]string `json:"mail_attachments"`
	}
	for _, f := range zr.File {
		if f.Name == "manifest.json" {
			rc, _ := f.Open()
			_ = json.NewDecoder(rc).Decode(&mf)
			_ = rc.Close()
		}
	}
	if mf.MailAttachments[stored] != sum {
		t.Errorf("書庫の記録の SHA-256（%s）が、添付の記録と違います: %v", stored, mf.MailAttachments)
	}
}
