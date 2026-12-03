package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
)

// ---------------------------------------------------------------------------
// 横断検索の社内メールと予定の代理を、HTTP から確かめる。
//   - 社内メールは、本人の箱の行（完全に消していない）があるメールと、本人の下書きだけ。管理者・監査の権限でも広がらない
//   - ごみ箱は「削除済みを含む」でだけ（本人のごみ箱なので、ごみ箱を見る権限 trash.item:read は要らない）
//   - 未読の絞り込みは、本人の受信の行の未読の印
//   - 権限・機能を外すと、次の検索から出ない
//   - 予定の代理: 非公開の予定の中身も任された人だけに、持ち主の非公開の予定が出る（取り消し・期限切れ・無効は次の検索から）
// ---------------------------------------------------------------------------

type mailSearchItem struct {
	ID            int64    `json:"id"`
	Title         string   `json:"title"`
	Counterparty  string   `json:"counterparty"`
	Staff         string   `json:"staff"`
	Status        string   `json:"status"`
	StatusLabel   string   `json:"status_label"`
	HasAttachment bool     `json:"has_attachment"`
	Deleted       bool     `json:"deleted"`
	Link          string   `json:"link"`
	MatchedFields []string `json:"matched_fields"`
}

// mailItems は、社内メールだけを探し、社内メールの結果（1 ページ目）と件数を返す（失敗なら止める）。
func mailItems(t *testing.T, c *client, q string, filters map[string]any) ([]mailSearchItem, int) {
	t.Helper()
	body := map[string]any{"q": q, "kinds": []string{"mail_message"}}
	if filters != nil {
		body["filters"] = filters
	}
	res := c.do("POST", "/api/search", body)
	if res.status != http.StatusOK {
		t.Fatalf("社内メールを探せません: %d %s", res.status, res.errorMessage())
	}
	var out struct {
		Groups []struct {
			Kind  string           `json:"kind"`
			Total int              `json:"total"`
			Items []mailSearchItem `json:"items"`
		} `json:"groups"`
	}
	res.decode(t, &out)
	for _, g := range out.Groups {
		if g.Kind == "mail_message" {
			return g.Items, g.Total
		}
	}
	return nil, 0
}

func findMailItem(items []mailSearchItem, id int64) *mailSearchItem {
	for i := range items {
		if items[i].ID == id {
			return &items[i]
		}
	}
	return nil
}

// mailFound は、社内メールだけを探して id が出るか。
func mailFound(t *testing.T, c *client, q string, id int64, filters map[string]any) bool {
	t.Helper()
	items, _ := mailItems(t, c, q, filters)
	return findMailItem(items, id) != nil
}

// mailSendText は、c の人から to へ、件名と本文を指定して送り、メールの ID を返す。
func (c *client) mailSendText(t *testing.T, to []int64, subject, body string) int64 {
	t.Helper()
	res := c.do("POST", "/api/mail/drafts", map[string]any{"subject": subject, "body": body, "recipient_ids": to})
	mailExpect(t, res, http.StatusCreated, "下書きを作る")
	var d mailDraftResp
	res.decode(t, &d)
	c.mailSendDraft(t, d)
	return d.ID
}

// mailIndexDocuments は、検索の索引に入っている社内メールの数（管理の画面の索引の状況）。
func mailIndexDocuments(t *testing.T, admin *client) int64 {
	t.Helper()
	var st struct {
		Kinds []struct {
			Kind      string `json:"kind"`
			Documents int64  `json:"documents"`
		} `json:"kinds"`
	}
	res := admin.do("GET", "/api/admin/search/status", nil)
	mailExpect(t, res, http.StatusOK, "索引の状況")
	res.decode(t, &st)
	for _, k := range st.Kinds {
		if k.Kind == "mail_message" {
			return k.Documents
		}
	}
	t.Fatal("索引の状況に社内メールがありません")
	return 0
}

type searchMetaKinds struct {
	Kinds []struct {
		Kind     string `json:"kind"`
		OwnTrash bool   `json:"own_trash"`
		Unread   bool   `json:"unread"`
	} `json:"kinds"`
	CanIncludeDeleted bool `json:"can_include_deleted"`
}

func searchMeta(t *testing.T, c *client) searchMetaKinds {
	t.Helper()
	var m searchMetaKinds
	res := c.do("GET", "/api/search/meta", nil)
	mailExpect(t, res, http.StatusOK, "検索の画面の種類")
	res.decode(t, &m)
	return m
}

func (m searchMetaKinds) has(kind string) bool {
	for _, k := range m.Kinds {
		if k.Kind == kind {
			return true
		}
	}
	return false
}

// A から B へ送ったメールは、B と A だけが見つける（2 文字・3 文字以上の語、件名・本文）。宛先でない人・参加していない管理者は
// 見つけられず、件数にも入らない。社内メールの監査の権限を付けても、横断検索では広がらない。
func TestSearchMailOnlyParticipantsFindIt(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSendText(t, []int64{e.bID}, "来週の定例会議の資料", "資材の発注は金曜日までにお願いします。倉庫の棚卸しも予定しています。")
	for _, q := range []string{"定例", "会議", "資材", "棚卸", "定例会議", "棚卸し", "発注は金曜", "定例 資材"} {
		if !mailFound(t, e.b, q, id, nil) {
			t.Errorf("宛先の人が「%s」で見つけられません", q)
		}
	}
	if !mailFound(t, e.a, "定例会議", id, nil) || !mailFound(t, e.a, "資材", id, nil) {
		t.Error("差出人が見つけられません")
	}
	// 宛先でない人（C）は見つけられず、件数にも入らない（自分のメールだけが数えられる）
	own := e.c.mailSendText(t, []int64{e.aID}, "定例の議題の相談", "C から A への相談です。")
	items, total := mailItems(t, e.c, "定例", nil)
	if findMailItem(items, id) != nil || findMailItem(items, own) == nil || total != 1 {
		t.Errorf("宛先でない人の結果・件数が違います（件数 %d）: %+v", total, items)
	}
	for _, q := range []string{"資材", "定例会議"} {
		if body := string(e.c.do("POST", "/api/search", map[string]any{"q": q}).body); strings.Contains(body, "来週の定例会議") || strings.Contains(body, "資材の発注") {
			t.Errorf("宛先でない人の応答に、ほかの人のメールの件名・本文が出ました: %s", body)
		}
	}
	// 管理者（参加していない）は、監査の権限を付けても横断検索では見つけられない（監査は専用の画面で理由を入れて見る）
	for _, grant := range []bool{false, true} {
		if grant {
			e.h.grantRolePermission(t, "admin", rbac.PermMailAudit)
		}
		body := string(e.admin.do("POST", "/api/search", map[string]any{"q": "定例会議"}).body)
		if strings.Contains(body, "来週の定例会議") {
			t.Errorf("参加していない管理者に見つかりました（監査の権限: %v）: %s", grant, body)
		}
		if mailFound(t, e.admin, "資材", id, nil) {
			t.Errorf("参加していない管理者が、本文の語で見つけました（監査の権限: %v）", grant)
		}
	}
	// 結果の中身: 行き先は詳細の画面。受け取った人には「受信」、差出人には「送信済み」。担当者は差出人、相手先は宛先
	items, _ = mailItems(t, e.b, "定例会議", nil)
	it := findMailItem(items, id)
	if it == nil || it.Link != fmt.Sprintf("/mail/messages/%d", id) || it.StatusLabel != "受信" || it.Status != "sent" ||
		it.Staff != "mail_aさん" || it.Counterparty != "mail_bさん" {
		t.Errorf("宛先の人の結果の中身が違います: %+v", it)
	}
	items, _ = mailItems(t, e.a, "定例会議", nil)
	if it := findMailItem(items, id); it == nil || it.StatusLabel != "送信済み" {
		t.Errorf("差出人の結果の状態が違います: %+v", it)
	}
	// 宛先の人が開いて既読にしても、差出人の結果は変わらない（開いただけで出なくなることはない）
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "開く")
	if !mailFound(t, e.b, "定例会議", id, nil) {
		t.Error("開いたメールが見つかりません")
	}
}

// B が自分の箱から完全に消すと、B は（削除済みを含めても）見つけられず、A と C は見つけられる。
// 全員が消すと、索引からも外れる。
func TestSearchMailPurgedCopyAndIndex(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSendText(t, []int64{e.bID, e.cID}, "工場見学の案内", "来月の工場見学の集合場所です。")
	if !mailFound(t, e.b, "工場見学", id, nil) {
		t.Fatal("消す前に見つかりません")
	}
	before := mailIndexDocuments(t, e.admin)
	e.b.mailBulk(t, "trash", id)
	e.b.mailBulk(t, "purge", id)
	if mailFound(t, e.b, "工場見学", id, nil) || mailFound(t, e.b, "工場見学", id, map[string]any{"include_deleted": true}) {
		t.Error("自分の箱から完全に消した人に、まだ見つかります")
	}
	if !mailFound(t, e.a, "工場見学", id, nil) || !mailFound(t, e.c, "集合場所", id, nil) {
		t.Error("ひとりが消しただけで、ほかの人が探せなくなりました")
	}
	for _, c := range []*client{e.a, e.c} {
		c.mailBulk(t, "trash", id)
		c.mailBulk(t, "purge", id)
	}
	if mailFound(t, e.a, "工場見学", id, map[string]any{"include_deleted": true}) {
		t.Error("全員が消したのに見つかります")
	}
	if after := mailIndexDocuments(t, e.admin); after != before-1 {
		t.Errorf("全員が消したメールが索引に残っています: 前 %d・後 %d", before, after)
	}
}

// ごみ箱のメールは、「削除済みを含む」を選んだときだけ、本人に出る（本人のごみ箱なので、ごみ箱を見る権限は要らない）。
func TestSearchMailTrashOnlyWithIncludeDeleted(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSendText(t, []int64{e.bID}, "健康診断の日程", "健康診断は第二会議室で行います。")
	e.b.mailBulk(t, "trash", id)
	inc := map[string]any{"include_deleted": true}
	if mailFound(t, e.b, "健康診断", id, nil) {
		t.Error("ごみ箱のメールが、ふつうの検索に出ました")
	}
	items, _ := mailItems(t, e.b, "健康診断", inc)
	if it := findMailItem(items, id); it == nil || it.StatusLabel != "受信（ごみ箱）" || it.Deleted || it.Link != fmt.Sprintf("/mail/messages/%d", id) {
		t.Errorf("本人のごみ箱のメールが、「削除済みを含む」で正しく出ません: %+v", it)
	}
	if mailFound(t, e.c, "健康診断", id, inc) {
		t.Error("宛先でない人に、ほかの人のごみ箱のメールが出ました")
	}
	if !mailFound(t, e.a, "健康診断", id, nil) {
		t.Error("宛先の人がごみ箱へ移しただけで、差出人が探せなくなりました")
	}
	// 検索の画面: 社内メールは本人のごみ箱を探せる種類。ごみ箱の中身を見る権限は無いまま
	m := searchMeta(t, e.b)
	ownTrash := false
	for _, k := range m.Kinds {
		if k.Kind == "mail_message" {
			ownTrash = k.OwnTrash && k.Unread
		}
	}
	if !ownTrash || m.CanIncludeDeleted {
		t.Errorf("検索の画面の種類の印が違います: %+v", m)
	}
	// 削除のある種類だけを探すときは、これまでどおりごみ箱を見る権限が要る（403）
	if res := e.b.do("POST", "/api/search", map[string]any{"q": "健康診断", "kinds": []string{"customer"}, "filters": inc}); res.status != http.StatusForbidden {
		t.Errorf("削除のある種類だけを「削除済みを含む」で探せました: %d", res.status)
	}
	// 戻すと、ふつうの検索に出る
	e.b.mailBulk(t, "restore", id)
	if !mailFound(t, e.b, "健康診断", id, nil) {
		t.Error("ごみ箱から戻したメールが、ふつうの検索に出ません")
	}
}

// 未読の絞り込みは、本人の受信の行の未読の印（開くと外れ、未読に戻すとまた出る。差出人の送信済みは未読にならない）。
func TestSearchMailUnreadFilter(t *testing.T) {
	e := newMailEnv(t)
	id := e.a.mailSendText(t, []int64{e.bID}, "備品の発注のお願い", "コピー用紙の発注をお願いします。")
	unread := map[string]any{"unread": true}
	if !mailFound(t, e.b, "備品", id, unread) {
		t.Error("未読のメールが、未読の絞り込みに出ません")
	}
	if mailFound(t, e.a, "備品", id, unread) {
		t.Error("差出人の送信済みが、未読の絞り込みに出ました")
	}
	mailExpect(t, e.b.do("GET", fmt.Sprintf("/api/mail/messages/%d", id), nil), http.StatusOK, "開く")
	if mailFound(t, e.b, "備品", id, unread) {
		t.Error("開いた（既読の）メールが、未読の絞り込みに出ました")
	}
	if !mailFound(t, e.b, "備品", id, nil) {
		t.Error("既読のメールが、ふつうの検索に出ません")
	}
	e.b.mailBulk(t, "unread", id)
	if !mailFound(t, e.b, "コピー用紙", id, unread) {
		t.Error("未読に戻したメールが、未読の絞り込みに出ません")
	}
	// 種類を選ばずに未読で絞っても出る（未読の無い種類は探さない）
	if res := doSearch(t, e.b, map[string]any{"q": "備品", "filters": unread}); !res.has("mail_message", id) {
		t.Errorf("種類を選ばない未読の絞り込みに出ません: %+v", res.Groups)
	}
	// ごみ箱の中は、「削除済みを含む」を選んだときだけ
	e.b.mailBulk(t, "trash", id)
	if mailFound(t, e.b, "備品", id, unread) {
		t.Error("ごみ箱のメールが、未読の絞り込みに出ました")
	}
	if !mailFound(t, e.b, "備品", id, map[string]any{"unread": true, "include_deleted": true}) {
		t.Error("ごみ箱の未読のメールが、「削除済みを含む」の未読の絞り込みに出ません")
	}
}

// 社内メールを見る権限を外す・社内メールの機能を止めると、次の検索から出ない（戻すとまた出る）。
func TestSearchMailFollowsPermissionAndModule(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	id := e.a.mailSendText(t, []int64{e.bID}, "出張旅費の精算", "名古屋出張の旅費です。")
	if !mailFound(t, e.b, "出張旅費", id, nil) {
		t.Fatal("権限を外す前に見つかりません")
	}
	gone := func(what string) {
		t.Helper()
		// 応答の terms には探した言葉がそのまま入るので、件名・本文の文で確かめる
		res := e.b.do("POST", "/api/search", map[string]any{"q": "出張旅費"})
		if res.status != http.StatusOK || strings.Contains(string(res.body), "出張旅費の精算") || strings.Contains(string(res.body), "名古屋出張") {
			t.Errorf("%s: 社内メールが出ました: %d %s", what, res.status, res.body)
		}
		if searchMeta(t, e.b).has("mail_message") {
			t.Errorf("%s: 検索の画面の種類に社内メールが出ています", what)
		}
	}
	e.h.mailExec(t, `DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = 'employee')`, rbac.PermMailRead)
	gone("社内メールを見る権限を外したあと")
	e.h.mailExec(t, `INSERT INTO role_permission (role_id, permission, scope) SELECT id, ?, 'self' FROM role WHERE code = 'employee'`, rbac.PermMailRead)
	if !mailFound(t, e.b, "出張旅費", id, nil) {
		t.Error("権限を戻しても出ません")
	}
	disableModule(t, e.h, modules.Mail)
	gone("社内メールの機能を止めたあと")
	if _, err := modules.Enable(ctx, e.h.db, modules.Mail, true, nil); err != nil {
		t.Fatal(err)
	}
	if !mailFound(t, e.b, "出張旅費", id, nil) {
		t.Error("機能を戻しても出ません")
	}
}

// 下書きは本人だけ（下書きの一覧と同じく、社内メールを書く権限も要る）。送ると宛先の人も見つける。
func TestSearchMailDraftsOnlyForTheAuthor(t *testing.T) {
	e := newMailEnv(t)
	d := e.a.mailDraft(t, []int64{e.bID}, "書きかけの提案書")
	items, _ := mailItems(t, e.a, "提案書", nil)
	if it := findMailItem(items, d.ID); it == nil || it.Link != fmt.Sprintf("/mail/compose?draft=%d", d.ID) || it.Status != "draft" || it.StatusLabel != "下書き" {
		t.Errorf("本人の下書きが正しく出ません: %+v", it)
	}
	if mailFound(t, e.b, "提案書", d.ID, nil) || mailFound(t, e.admin, "提案書", d.ID, nil) {
		t.Error("ほかの人の下書きが出ました")
	}
	if !mailFound(t, e.a, "提案書", d.ID, map[string]any{"status": "draft"}) || mailFound(t, e.a, "提案書", d.ID, map[string]any{"status": "sent"}) {
		t.Error("状態の絞り込みが違います")
	}
	e.h.mailExec(t, `DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = 'employee')`, rbac.PermMailCreate)
	if mailFound(t, e.a, "提案書", d.ID, nil) {
		t.Error("社内メールを書く権限が無い人に、下書きが出ました（下書きの一覧は見られない）")
	}
	e.h.mailExec(t, `INSERT INTO role_permission (role_id, permission, scope) SELECT id, ?, 'self' FROM role WHERE code = 'employee'`, rbac.PermMailCreate)
	e.a.mailSendDraft(t, d)
	if !mailFound(t, e.b, "提案書", d.ID, nil) {
		t.Error("送ったメールが、宛先の人に見つかりません")
	}
}

// 添付のファイル名で探せる（中身は入れない）。全員宛てのメールは、宛先の名前を並べない（詳細の画面と同じ）。
func TestSearchMailAttachmentNamesAndToAll(t *testing.T) {
	e := newMailEnv(t)
	id, _ := e.sendWithFile(t, e.a, []int64{e.bID}, "図面の送付", "設計図面_最終版.pdf")
	plain := e.a.mailSendText(t, []int64{e.bID}, "図面の打ち合わせ", "添付はありません。")
	items, _ := mailItems(t, e.b, "設計図面", nil)
	if it := findMailItem(items, id); it == nil || !it.HasAttachment || !contains(it.MatchedFields, "添付ファイル名") {
		t.Errorf("添付のファイル名で見つかりません: %+v", it)
	}
	attach := map[string]any{"has_attachment": true}
	if !mailFound(t, e.b, "図面", id, attach) || mailFound(t, e.b, "図面", plain, attach) {
		t.Error("添付ありの絞り込みが違います")
	}
	var cnt struct {
		Count int `json:"count"`
	}
	e.admin.do("GET", "/api/mail/recipients?all=1", nil).decode(t, &cnt)
	res := e.admin.do("POST", "/api/mail/drafts", map[string]any{"subject": "全社の避難訓練", "body": "来週の金曜日に避難訓練を行います。", "to_all": true})
	mailExpect(t, res, http.StatusCreated, "全員宛ての下書き")
	var d mailDraftResp
	res.decode(t, &d)
	mailExpect(t, e.admin.do("POST", fmt.Sprintf("/api/mail/drafts/%d/send", d.ID), map[string]any{"version": d.Version, "confirm_count": cnt.Count}),
		http.StatusOK, "全員宛てに送る")
	items, _ = mailItems(t, e.b, "避難訓練", nil)
	if it := findMailItem(items, d.ID); it == nil || it.Counterparty != fmt.Sprintf("全員宛て（%d 人）", cnt.Count) {
		t.Errorf("全員宛ての相手先が違います: %+v", it)
	}
	// ほかの宛先の人の名前では見つからない（名前を索引に入れていない）
	if mailFound(t, e.b, "mail_cさん", d.ID, nil) {
		t.Error("全員宛てのメールが、ほかの宛先の人の名前で見つかりました")
	}
	if !mailFound(t, e.c, "避難訓練", d.ID, nil) || !mailFound(t, e.admin, "避難訓練", d.ID, nil) {
		t.Error("全員宛てのメールが、宛先の人・差出人に見つかりません")
	}
}

// 試験の世界の全員で: 「削除済みを含む」で見える社内メール ⊆ 受信・送信済み・下書き・ごみ箱の一覧（逆向きも）。
// ごみ箱を見る権限の無い人が「削除済みを含む」を選んでも、削除のある種類（見積など）の削除済みは出ない。
func TestSearchMailIncludeDeletedMatchesMailLists(t *testing.T) {
	w := newSearchWorld(t)
	w.exec(`UPDATE quote SET deleted_at = ? WHERE id = ?`, w.now, w.rec("qt", "A"))
	inc := map[string]any{"include_deleted": true}
	res := doSearch(t, w.c["empA"], map[string]any{"q": commonTerm, "filters": inc, "per_page": 50})
	if !res.has("mail_message", w.rec("ml", "T")) {
		t.Error("本人のごみ箱のメールが、「削除済みを含む」で出ません")
	}
	if res.has("mail_message", w.rec("ml", "P")) {
		t.Error("自分の箱から完全に消したメールが出ました")
	}
	if res.has("quote", w.rec("qt", "A")) || strings.Contains(string(w.c["empA"].do("POST", "/api/search",
		map[string]any{"q": mark("qt", "A"), "filters": inc}).body), mark("qt", "A")) {
		t.Error("ごみ箱を見る権限の無い人に、削除した見積が出ました")
	}
	checked := 0
	for login, c := range w.c {
		r := c.do("POST", "/api/search", map[string]any{"q": commonTerm, "kinds": []string{"mail_message"}, "filters": inc, "per_page": 50})
		listed := mailListedIDs(t, c, true)
		if r.status == http.StatusForbidden {
			// 社内メールを探せない人（個別の設定で社内メールの権限の無い人）は、一覧も見られない
			if len(listed) > 0 {
				t.Errorf("%s: 社内メールを探せないのに、一覧で見えます", login)
			}
			continue
		}
		if r.status != http.StatusOK {
			t.Fatalf("%s: %d %s", login, r.status, r.errorMessage())
		}
		var out searchResp
		r.decode(t, &out)
		hits := map[int64]bool{}
		if g := out.group("mail_message"); g != nil {
			for _, it := range g.Items {
				hits[it.ID] = true
				checked++
				if !listed[it.ID] {
					t.Errorf("%s: 社内メール %d は、「削除済みを含む」で見えるのに一覧で見えません", login, it.ID)
				}
			}
		}
		for label, id := range w.id["ml"] {
			if listed[id] && !hits[id] {
				t.Errorf("%s: 一覧で見える社内メール（印ml%s）が、「削除済みを含む」で見つかりません", login, label)
			}
		}
	}
	if checked < 8 {
		t.Errorf("確かめた結果が少なすぎます: %d", checked)
	}
}

// 予定の代理: 非公開の予定の中身も任された人だけに、持ち主の非公開の予定が出る（予定の画面で中身が見えるのと同じ）。
// 中身を任されていない代理・ほかの人・管理者には出ない。期限切れ・持ち主の無効・取り消しは、次の検索から効く。
func TestSearchScheduleDelegationFollowsGrants(t *testing.T) {
	d := newSDHarness(t)
	eid := createdID(t, d.a.do("POST", "/api/schedule/events", sdEvent("歯科の予約", "10:00", "11:00", map[string]any{"is_private": true})), "非公開の予定")
	find := func(c *client) bool {
		t.Helper()
		return doSearch(t, c, map[string]any{"q": "歯科", "kinds": []string{"schedule_event"}}).has("schedule_event", eid)
	}
	masked := func(c *client) bool {
		t.Helper()
		var ev struct {
			Masked bool `json:"masked"`
		}
		c.do("GET", fmt.Sprintf("/api/schedule/events/%d", eid), nil).decode(t, &ev)
		return ev.Masked
	}
	if !find(d.a) {
		t.Fatal("持ち主が、自分の非公開の予定を探せません")
	}
	for name, c := range map[string]*client{"代理でない人": d.b, "ほかの人": d.c, "管理者": d.admin} {
		if find(c) {
			t.Errorf("%sに、非公開の予定が出ました", name)
		}
	}
	// 見るだけ・中身は任せない → 代理の人にも出ない（予定の画面でも「予定あり」）
	gid := sdGrantedID(t, sdGrant(d.a, d.bUser, "view", false, ""))
	if find(d.b) || !masked(d.b) {
		t.Error("非公開の中身を任されていない代理の人に、非公開の予定が出ました")
	}
	// 非公開の中身も任せる → 代理の人に出る（予定の画面でも中身が見える）
	if r := sdGrant(d.a, d.bUser, "view", true, ""); r.status != http.StatusOK && r.status != http.StatusCreated {
		t.Fatalf("代理の内容を変えられません: %d %s", r.status, r.errorMessage())
	}
	if !find(d.b) || masked(d.b) {
		t.Error("非公開の中身も任された代理の人に、非公開の予定が出ません")
	}
	if find(d.c) || find(d.admin) {
		t.Error("代理でない人・管理者に、非公開の予定が出ました")
	}
	// 期限を過ぎると、次の検索から出ない
	d.exec(t, `UPDATE schedule_delegation SET expires_at = '2020-01-01T00:00:00Z' WHERE id = ?`, gid)
	if find(d.b) {
		t.Error("期限切れの代理の人に、非公開の予定が出ました")
	}
	d.exec(t, `UPDATE schedule_delegation SET expires_at = NULL WHERE id = ?`, gid)
	if !find(d.b) {
		t.Error("期限を戻しても出ません")
	}
	// 持ち主を無効にすると止まる（有効に戻すとまた出る）
	d.exec(t, `UPDATE app_user SET is_active = 0 WHERE id = ?`, d.aUser)
	if find(d.b) {
		t.Error("持ち主が無効なのに、代理の人に非公開の予定が出ました")
	}
	d.exec(t, `UPDATE app_user SET is_active = 1 WHERE id = ?`, d.aUser)
	if !find(d.b) {
		t.Error("持ち主を有効に戻しても出ません")
	}
	// 予定の機能を止めると、予定そのものを探さない
	disableModule(t, d.harness, modules.Schedule)
	if res := d.b.do("POST", "/api/search", map[string]any{"q": "歯科"}); strings.Contains(string(res.body), "歯科の予約") {
		t.Error("予定の機能を止めたのに、非公開の予定が出ました")
	}
	if _, err := modules.Enable(context.Background(), d.db, modules.Schedule, true, nil); err != nil {
		t.Fatal(err)
	}
	// 取り消すと、次の検索から出ない
	mailExpect(t, d.a.do("DELETE", fmt.Sprintf("/api/schedule/delegations/%d", gid), nil), http.StatusOK, "代理を取り消す")
	if find(d.b) || !masked(d.b) {
		t.Error("取り消したあとも、代理だった人に非公開の予定が出ました")
	}
	if !find(d.a) {
		t.Error("持ち主が探せなくなりました")
	}
	// 結果には中身の見えない予定の件名を出さない（件数にも入らない）
	res := d.b.do("POST", "/api/search", map[string]any{"q": "歯科"})
	var out map[string]json.RawMessage
	res.decode(t, &out)
	if strings.Contains(string(res.body), "歯科の予約") {
		t.Errorf("取り消したあとの応答に件名が出ました: %s", res.body)
	}
}
