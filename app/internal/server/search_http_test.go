package server_test

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/search"
)

// すべての種類が索引に入り、記録ごとの目印の語で見つかる（管理者。本人あてのお知らせは本人で）。
func TestSearchFindsEveryKind(t *testing.T) {
	w := newSearchWorld(t)
	who := map[string]string{"nt": "empA"}
	seen := map[string]bool{}
	for code, kind := range worldKinds {
		login := "admin"
		if l, ok := who[code]; ok {
			login = l
		}
		res := doSearch(t, w.c[login], map[string]any{"q": mark(code, "A")})
		if !res.has(kind, w.rec(code, "A")) {
			t.Errorf("%s（%s）が見つかりません: %+v", kind, mark(code, "A"), res.Groups)
			continue
		}
		seen[kind] = true
	}
	for _, k := range search.Kinds() {
		if !seen[k.Name] {
			t.Errorf("種類 %s（%s）を試していません", k.Name, k.Label)
		}
	}
}

// 日本語の部分一致: 2 文字・3 文字・長い語句・全角と半角・半角のカタカナ・大文字と小文字。
func TestSearchJapanesePartialMatch(t *testing.T) {
	w := newSearchWorld(t)
	id := w.exec(`INSERT INTO quote (quote_no, customer_id, subject, quoted_on, status, department_id, total, note, created_at, created_by, updated_at)
        VALUES ('Q-7001', ?, '精密アルミ加工の見積', '2026-09-03', 'draft', ?, 1000, 'ｱﾙﾐﾆｳﾑ ＡＢＣ部品 Widget', ?, 1, ?)`,
		w.rec("cu", "A"), w.deptA, w.now, w.now)
	admin := w.c["admin"]
	for _, q := range []string{
		"精密", "部品", // 2 文字
		"アルミ", "精密ア", // 3 文字
		"精密アルミ加工の見積",   // 長い語句
		"アルミニウム",       // 半角のカタカナの記録を全角で
		"ｱﾙﾐ加工",        // 全角の記録を半角のカタカナで
		"ABC部品", "ａｂｃ", // 全角の英字の記録を半角・全角の小文字で
		"WIDGET", "widget", "WiDgEt", // 大文字と小文字
		"精密 加工", "加工 Widget", // すべての語を含むもの
	} {
		if res := doSearch(t, admin, map[string]any{"q": q, "kinds": []string{"quote"}}); !res.has("quote", id) {
			t.Errorf("「%s」で見つかりません", q)
		}
	}
	for _, q := range []string{"精密 存在しない語", "あるみ", "アルミ缶"} {
		if res := doSearch(t, admin, map[string]any{"q": q, "kinds": []string{"quote"}}); res.has("quote", id) {
			t.Errorf("「%s」で見つかってしまいました", q)
		}
	}
	// 1 文字の語は使わない（ほかの語で探し、使わなかった語を返す）
	res := doSearch(t, admin, map[string]any{"q": "精密 の", "kinds": []string{"quote"}})
	if !res.has("quote", id) || len(res.Ignored) != 1 || res.Ignored[0] != "の" {
		t.Errorf("1 文字の語の扱いが違います: %+v", res)
	}
}

// 番号（伝票番号・電話番号）・金額（12000 と 12,000）・日付の範囲などの絞り込み。
func TestSearchNumbersAmountsAndFilters(t *testing.T) {
	w := newSearchWorld(t)
	admin := w.c["admin"]
	qa, qb, qc := w.rec("qt", "A"), w.rec("qt", "B"), w.rec("qt", "C")
	find := func(body map[string]any) searchResp {
		body["kinds"] = []string{"quote"}
		return doSearch(t, admin, body)
	}
	for _, q := range []string{"Q-9001", "q-9001", "Ｑ－９００１", "9001"} {
		if res := find(map[string]any{"q": q}); !res.has("quote", qa) {
			t.Errorf("伝票番号「%s」で見つかりません", q)
		}
	}
	for _, q := range []string{"12000", "12,000", "12,000円", "１２，０００"} {
		res := find(map[string]any{"q": q})
		if !res.has("quote", qa) || res.has("quote", qb) {
			t.Errorf("金額「%s」の結果が違います: %+v", q, res.Groups)
		}
	}
	if res := doSearch(t, admin, map[string]any{"q": "0312345678", "kinds": []string{"customer"}}); !res.has("customer", w.rec("cu", "A")) {
		t.Error("電話番号を数字だけで探せません")
	}

	expect := func(name string, filters map[string]any, want ...int64) {
		t.Helper()
		hits, _ := allHits(t, admin, commonTerm, "quote", filters)
		if len(hits) != len(want) {
			t.Errorf("%s: %v（%v のはず）", name, hits, want)
		}
		for _, id := range want {
			if !hits[id] {
				t.Errorf("%s: %d がありません（%v）", name, id, hits)
			}
		}
	}
	expect("日付の範囲", map[string]any{"date_from": "2026-08-15", "date_to": "2026-12-31"}, qa, qc)
	expect("日付の終わり", map[string]any{"date_to": "2026-08-15"}, qb)
	expect("金額の下限", map[string]any{"amount_min": 30000}, qb)
	expect("金額の上限", map[string]any{"amount_max": 10000}, qc)
	expect("番号", map[string]any{"number": "9002"}, qb)
	expect("部署", map[string]any{"department_id": w.deptB}, qb, qc)
	expect("担当者", map[string]any{"staff_employee_id": w.emp["A1"]}, qa)
	expect("作成者", map[string]any{"creator_user_id": w.user["admin"]}, qa, qb, qc)
	expect("添付あり", map[string]any{"has_attachment": true}, qa, qb)
	w.exec(`UPDATE quote SET status = 'confirmed' WHERE id = ?`, qb)
	expect("状態", map[string]any{"status": "confirmed"}, qb)

	// 誤った絞り込みは 400
	for _, f := range []map[string]any{
		{"date_from": "2026/09/01"}, {"date_from": "2026-09-10", "date_to": "2026-09-01"}, {"amount_min": 5, "amount_max": 1},
	} {
		if res := admin.do("POST", "/api/search", map[string]any{"q": commonTerm, "filters": f}); res.status != http.StatusBadRequest {
			t.Errorf("誤った絞り込み %v が受け付けられました: %d", f, res.status)
		}
	}
}

// SQL・FTS の構文を入れても、安全に扱う（500 にならない・ほかの記録が見えない）。長すぎる・多すぎる語は 400。
func TestSearchRejectsInjectionAndBadQueries(t *testing.T) {
	w := newSearchWorld(t)
	admin := w.c["admin"]
	known := map[string]bool{}
	for _, k := range search.Kinds() {
		known[k.Name] = true
	}
	for _, q := range []string{
		`" OR 1=1 --`, `NEAR(`, `NEAR(印qtA 印qtB)`, `*`, `^`, `"`, `""`, `') OR ('1'='1`, `'; DROP TABLE quote; --`,
		`a" OR "b`, `印qtA" OR "印qtB`, `印qtA*`, `^印qtA`, `{印qtA 印qtB}`, `-印qtB`, `col:印qtA`, `印qtA AND`, "印qtA\x00印qtB",
		`%_%`, `\\`, `' OR ''='`, `" OR "" = "`, `印qtA OR 印qtB`,
	} {
		res := admin.do("POST", "/api/search", map[string]any{"q": q})
		if res.status != http.StatusOK && res.status != http.StatusBadRequest {
			t.Errorf("「%s」で %d になりました: %s", q, res.status, res.errorMessage())
			continue
		}
		if res.status != http.StatusOK {
			continue
		}
		var out searchResp
		res.decode(t, &out)
		for _, g := range out.Groups {
			if !known[g.Kind] {
				t.Errorf("「%s」で知らない種類 %s が返りました", q, g.Kind)
			}
		}
		// OR・NEAR などの構文は効かない（すべての語を含むものだけ）
		if (strings.Contains(q, "OR 印qtB") || strings.Contains(q, `"印qtB`) || strings.Contains(q, "NEAR")) && out.has("quote", w.rec("qt", "B")) {
			t.Errorf("「%s」で FTS の構文が効いてしまいました", q)
		}
	}
	var n int
	if err := w.h.db.Read().QueryRow(`SELECT COUNT(*) FROM quote`).Scan(&n); err != nil || n != 3 {
		t.Errorf("見積の表が変わっています: %d %v", n, err)
	}
	for name, body := range map[string]map[string]any{
		"長すぎる":   {"q": strings.Repeat("あ", 201)},
		"多すぎる":   {"q": "あa いi うu えe おo かk きk くk けk"},
		"1 文字だけ": {"q": "a あ"},
		"空":      {"q": "   "},
		"件数":     {"q": commonTerm, "per_page": 51},
		"ページ":    {"q": commonTerm, "page": -1},
		"知らない種類": {"q": commonTerm, "kinds": []string{"nope"}},
		"知らない項目": {"q": commonTerm, "foo": 1},
	} {
		if res := admin.do("POST", "/api/search", body); res.status != http.StatusBadRequest {
			t.Errorf("%s: 400 のはずが %d でした", name, res.status)
		}
	}
	if res := admin.do("POST", "/api/search", map[string]any{"q": strings.Repeat("あ", 200)}); res.status != http.StatusOK {
		t.Errorf("200 文字ちょうどは受け付けるはず: %d", res.status)
	}
}

// 削除（ごみ箱）した記録は次の検索から出ず、戻すと次の検索でまた出る（索引の反映に遅れが無い）。
func TestSearchDeleteAndRestoreAreImmediate(t *testing.T) {
	w := newSearchWorld(t)
	admin := w.c["admin"]
	qa := w.rec("qt", "A")
	if !doSearch(t, admin, map[string]any{"q": mark("qt", "A")}).has("quote", qa) {
		t.Fatal("削除の前に見つかりません")
	}
	w.exec(`UPDATE quote SET deleted_at = ? WHERE id = ?`, w.now, qa)
	if res := doSearch(t, admin, map[string]any{"q": mark("qt", "A")}); res.has("quote", qa) || res.group("quote") != nil {
		t.Error("削除した見積が、次の検索に出ました")
	}
	w.exec(`UPDATE quote SET deleted_at = NULL WHERE id = ?`, qa)
	if !doSearch(t, admin, map[string]any{"q": mark("qt", "A")}).has("quote", qa) {
		t.Error("戻した見積が、次の検索に出ません")
	}
	// 画面の API で削除（会議室）→ 次の検索から出ない
	rm := w.rec("rm", "A")
	if res := admin.do("DELETE", fmt.Sprintf("/api/rooms/%d", rm), nil); res.status != http.StatusOK {
		t.Fatalf("会議室を削除できません: %d %s", res.status, res.errorMessage())
	}
	if doSearch(t, admin, map[string]any{"q": mark("rm", "A")}).has("room", rm) {
		t.Error("API で削除した会議室が、次の検索に出ました")
	}
	// 中身の変更も次の検索に出る（古い語では見つからない）
	w.exec(`UPDATE quote SET subject = '差し替えた件名 新しい語句' WHERE id = ?`, qa)
	if !doSearch(t, admin, map[string]any{"q": "新しい語句"}).has("quote", qa) {
		t.Error("変えた件名で見つかりません")
	}
	if doSearch(t, admin, map[string]any{"q": mark("qt", "A")}).has("quote", qa) {
		t.Error("変える前の件名で見つかりました")
	}
	// 名前の変わったお客様は、そのお客様の伝票の検索にも反映する
	w.exec(`UPDATE customer SET name = '改名後の青葉ホールディングス' WHERE id = ?`, w.rec("cu", "A"))
	if !doSearch(t, admin, map[string]any{"q": "青葉ホールディングス", "kinds": []string{"sales_order"}}).has("sales_order", w.rec("so", "A")) {
		t.Error("お客様の名前の変更が、受注の検索に反映していません")
	}
}

// 「削除済みを含む」は、削除済み（ごみ箱）を見る権限を持ち、その種類を見られる人だけ。削除済みの結果は、ごみ箱の画面へのリンクになる。
func TestSearchIncludeDeletedNeedsTrashPermission(t *testing.T) {
	w := newSearchWorld(t)
	qa, qb, qc := w.rec("qt", "A"), w.rec("qt", "B"), w.rec("qt", "C")
	w.exec(`UPDATE quote SET deleted_at = ? WHERE id IN (?, ?, ?)`, w.now, qa, qb, qc)
	body := map[string]any{"q": commonTerm, "kinds": []string{"quote"}, "filters": map[string]any{"include_deleted": true}}
	// 管理者の役割には、ごみ箱を見る権限（trash.item:read）が初めから付いている。管理者だからではなく、この権限で決まる:
	// いったん外すと、管理者でも削除済みを探せない
	w.exec(`DELETE FROM role_permission WHERE permission = ? AND role_id = (SELECT id FROM role WHERE code = 'admin')`, rbac.PermTrashRead)
	for _, login := range []string{"admin", "empA", "indiv"} {
		if res := w.c[login].do("POST", "/api/search", body); res.status != http.StatusForbidden {
			t.Errorf("%s: 権限が無いのに削除済みを探せました: %d", login, res.status)
		}
	}
	w.exec(`INSERT OR IGNORE INTO role_permission (role_id, permission, scope) SELECT id, ?, 'all' FROM role WHERE code = 'admin'`, rbac.PermTrashRead)
	w.exec(`INSERT INTO user_permission (user_id, permission, scope, source) VALUES (?, ?, 'all', 'chosen')`, w.user["indiv"], rbac.PermTrashRead)
	res := doSearch(t, w.c["admin"], body)
	if g := res.group("quote"); g == nil || g.Total != 3 || !g.Items[0].Deleted {
		t.Errorf("削除済みが「削除済み」の印つきで出ません: %+v", res.Groups)
	} else {
		// 削除済みは、ふつうの画面では開けないため、ごみ箱の画面（/settings/trash）へのリンクになる
		for _, it := range g.Items {
			if it.Deleted && it.Link != "/settings/trash" {
				t.Errorf("削除済みの結果のリンクが、ごみ箱の画面ではありません: %+v", it)
			}
		}
	}
	if res := doSearch(t, w.c["admin"], map[string]any{"q": commonTerm, "kinds": []string{"quote"}}); res.group("quote") != nil {
		t.Error("「削除済みを含む」を選ばないのに、削除済みが出ました")
	}
	// ごみ箱の権限があっても、見積を見る範囲（自分の分）の外の削除済みは出ない
	res = doSearch(t, w.c["indiv"], body)
	if !res.has("quote", qc) || res.has("quote", qa) || res.has("quote", qb) {
		t.Errorf("見る範囲の外の削除済みが出ました: %+v", res.Groups)
	}
}

// 機能を止めた種類は探さない（検索の画面の種類からも消える）。戻すとまた探せる。
func TestSearchSkipsDisabledModules(t *testing.T) {
	w := newSearchWorld(t)
	admin := w.c["admin"]
	ctx := context.Background()
	disableModule(t, w.h, modules.Quote)
	res := doSearch(t, admin, map[string]any{"q": commonTerm})
	if res.group("quote") != nil {
		t.Error("止めた機能（見積）の記録が出ました")
	}
	if doSearch(t, admin, map[string]any{"q": mark("at", "A")}).has("attachment", w.rec("at", "A")) {
		t.Error("止めた機能（見積）の添付ファイルが出ました")
	}
	var meta struct {
		Kinds []struct {
			Kind string `json:"kind"`
		} `json:"kinds"`
	}
	admin.do("GET", "/api/search/meta", nil).decode(t, &meta)
	for _, k := range meta.Kinds {
		if k.Kind == "quote" {
			t.Error("止めた機能の種類が、検索の画面の種類に出ています")
		}
	}
	if _, err := modules.Enable(ctx, w.h.db, modules.Quote, true, nil); err != nil {
		t.Fatal(err)
	}
	if !doSearch(t, admin, map[string]any{"q": mark("qt", "A")}).has("quote", w.rec("qt", "A")) {
		t.Error("機能を戻しても見積が出ません")
	}
}

// disableModule は、機能を止める（その機能を使っている機能から先に止める）。
func disableModule(t *testing.T, h *harness, id string) {
	t.Helper()
	ctx := context.Background()
	enabled, err := modules.EnabledSet(ctx, h.db.Read())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range modules.Registry {
		if !enabled[d.ID] || d.ID == id {
			continue
		}
		for _, dep := range d.DependsOn {
			if dep == id {
				disableModule(t, h, d.ID)
			}
		}
	}
	if _, err := modules.Disable(ctx, h.db, id, nil); err != nil {
		t.Fatalf("機能 %s を止められません: %v", id, err)
	}
}

// 権限を外すと、次の検索から出ない（権限は毎回 DB から読む）。戻すとまた出る。
func TestSearchFollowsPermissionChanges(t *testing.T) {
	w := newSearchWorld(t)
	emp := w.c["empA"]
	ca := w.rec("cu", "A")
	if !doSearch(t, emp, map[string]any{"q": mark("cu", "A")}).has("customer", ca) {
		t.Fatal("権限を外す前に見つかりません")
	}
	w.exec(`DELETE FROM role_permission WHERE permission = 'sales.customer:read' AND role_id = (SELECT id FROM role WHERE code = 'employee')`)
	res := emp.do("POST", "/api/search", map[string]any{"q": mark("cu", "A")})
	if res.status != http.StatusOK || strings.Contains(string(res.body), mark("cu", "A")) {
		t.Errorf("権限を外したのに、お客様が出ました: %d %s", res.status, res.body)
	}
	w.exec(`INSERT INTO role_permission (role_id, permission, scope) SELECT id, 'sales.customer:read', 'department' FROM role WHERE code = 'employee'`)
	if !doSearch(t, emp, map[string]any{"q": mark("cu", "A")}).has("customer", ca) {
		t.Error("権限を戻しても出ません")
	}
	// 部署を移ると、見える範囲も次の検索から変わる
	w.exec(`UPDATE employee SET department_id = ? WHERE id = ?`, w.deptB, w.emp["A1"])
	w.exec(`UPDATE customer SET staff_employee_id = NULL WHERE id = ?`, ca)
	moved := doSearch(t, emp, map[string]any{"q": commonTerm, "kinds": []string{"customer"}})
	if moved.has("customer", ca) || !moved.has("customer", w.rec("cu", "B")) {
		t.Errorf("部署を移ったあとの見える範囲が違います: %+v", moved.Groups)
	}
}

// お知らせは宛先の人だけ。未読で絞れる。添付ファイルは、添付先を見られて、添付ファイルを見る権限のある人だけ。
func TestSearchNotificationAndAttachmentVisibility(t *testing.T) {
	w := newSearchWorld(t)
	empA, empB := w.c["empA"], w.c["empB"]
	na, atA := w.rec("nt", "A"), w.rec("at", "A")
	if !doSearch(t, empA, map[string]any{"q": mark("nt", "A")}).has("notification", na) {
		t.Error("宛先の人が、お知らせを探せません")
	}
	if res := empB.do("POST", "/api/search", map[string]any{"q": mark("nt", "A")}); strings.Contains(string(res.body), mark("nt", "A")) {
		t.Error("宛先でない人に、お知らせが出ました")
	}
	unread := map[string]any{"q": commonTerm, "filters": map[string]any{"unread": true}}
	if res := doSearch(t, empA, unread); !res.has("notification", na) || !res.has("board_post", w.rec("bp", "A")) {
		t.Errorf("未読で絞ると、未読のお知らせ・掲示が出るはず: %+v", res.Groups)
	}
	if res := empA.do("POST", fmt.Sprintf("/api/notifications/%d/read", na), map[string]any{}); res.status != http.StatusOK {
		t.Fatalf("既読にできません: %d", res.status)
	}
	if res := doSearch(t, empA, unread); res.has("notification", na) {
		t.Error("既読にしたお知らせが、未読の絞り込みに出ました")
	}
	if res := doSearch(t, empA, unread); res.group("quote") != nil {
		t.Error("未読の無い種類が、未読の絞り込みに出ました")
	}
	if !doSearch(t, empA, map[string]any{"q": mark("nt", "A")}).has("notification", na) {
		t.Error("既読のお知らせが、ふつうの検索に出ません")
	}

	if !doSearch(t, empA, map[string]any{"q": mark("at", "A")}).has("attachment", atA) {
		t.Error("添付先を見られる人が、添付ファイルを探せません")
	}
	if strings.Contains(string(empB.do("POST", "/api/search", map[string]any{"q": mark("at", "A")}).body), mark("at", "A")) {
		t.Error("添付先を見られない人に、添付ファイルが出ました")
	}
	// 添付先（見積 A）を部署 B へ移すと、部署 A の人には出ず、部署 B の人に出る
	w.exec(`UPDATE quote SET department_id = ?, staff_employee_id = ? WHERE id = ?`, w.deptB, w.emp["B1"], w.rec("qt", "A"))
	if doSearch(t, empA, map[string]any{"q": mark("at", "A")}).has("attachment", atA) {
		t.Error("添付先を見られなくなったのに、添付ファイルが出ました")
	}
	if !doSearch(t, empB, map[string]any{"q": mark("at", "A")}).has("attachment", atA) {
		t.Error("添付先を見られるようになったのに、添付ファイルが出ません")
	}
	// 添付先を削除すると、添付ファイルも出ない
	w.exec(`UPDATE quote SET deleted_at = ? WHERE id = ?`, w.now, w.rec("qt", "B"))
	if doSearch(t, empB, map[string]any{"q": mark("at", "B")}).has("attachment", w.rec("at", "B")) {
		t.Error("削除した見積の添付ファイルが出ました")
	}
}

// ほかの人の非公開の予定は、中身を見られない人（予定を管理する人・管理者を含む）には出さない。
func TestSearchNeverReturnsOthersPrivateEvents(t *testing.T) {
	w := newSearchWorld(t)
	evB := w.rec("ev", "B")
	if !doSearch(t, w.c["empB"], map[string]any{"q": mark("ev", "B")}).has("schedule_event", evB) {
		t.Error("持ち主が、自分の非公開の予定を探せません")
	}
	for _, login := range []string{"admin", "empA", "viewerA", "approverA", "indiv"} {
		res := w.c[login].do("POST", "/api/search", map[string]any{"q": mark("ev", "B")})
		if res.status != http.StatusOK || strings.Contains(string(res.body), mark("ev", "B")) || strings.Contains(string(res.body), "通院") {
			t.Errorf("%s に、ほかの人の非公開の予定が出ました: %s", login, res.body)
		}
	}
	w.exec(`INSERT INTO schedule_attendee (event_id, employee_id) VALUES (?, ?)`, evB, w.emp["A1"])
	if !doSearch(t, w.c["empA"], map[string]any{"q": mark("ev", "B")}).has("schedule_event", evB) {
		t.Error("参加者が、非公開の予定を探せません")
	}
	if doSearch(t, w.c["admin"], map[string]any{"q": mark("ev", "B")}).has("schedule_event", evB) {
		t.Error("参加者でない管理者に、非公開の予定が出ました")
	}
}

// 結果には、一致した項目と、語に印を付けた抜粋・件名が付く（HTML ではなく区切りの並び）。
func TestSearchSnippetsAndMatchedFields(t *testing.T) {
	w := newSearchWorld(t)
	res := doSearch(t, w.c["admin"], map[string]any{"q": "アルミ部品", "kinds": []string{"quote"}})
	g := res.group("quote")
	if g == nil || len(g.Items) == 0 {
		t.Fatal("見つかりません")
	}
	it := g.Items[0]
	hit := ""
	for _, s := range it.Snippet {
		if s.Hit {
			hit += s.Text
		}
	}
	if hit != "アルミ部品" || it.SnippetField != "明細" || !contains(it.MatchedFields, "明細") {
		t.Errorf("抜粋・一致した項目が違います: %+v", it)
	}
	res = doSearch(t, w.c["admin"], map[string]any{"q": mark("qt", "A")})
	it = res.group("quote").Items[0]
	titleHit := false
	for _, s := range it.TitleSegments {
		titleHit = titleHit || (s.Hit && s.Text == mark("qt", "A"))
	}
	if !titleHit || it.Number != "Q-9001" || it.Link != fmt.Sprintf("/quotes/%d", w.rec("qt", "A")) || it.Counterparty != "青葉商事" {
		t.Errorf("件名の印・番号・行き先・相手先が違います: %+v", it)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// 検索語は、ログ・操作履歴に残さない（アクセスのログは経路だけ）。
func TestSearchTermsAreNotLogged(t *testing.T) {
	w := newSearchWorld(t)
	var buf bytes.Buffer
	var mu sync.Mutex
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	secret := "秘密の検索語ほげ"
	doSearch(t, w.c["admin"], map[string]any{"q": secret + " 見積"})
	w.c["admin"].do("POST", "/api/search", map[string]any{"q": secret + strings.Repeat("あ", 300)})
	w.c["empA"].do("POST", "/api/search", map[string]any{"q": secret, "filters": map[string]any{"include_deleted": true}})
	mu.Lock()
	logged := buf.String()
	mu.Unlock()
	if strings.Contains(logged, secret) || strings.Contains(logged, "ほげ") {
		t.Errorf("検索語がログに残りました: %s", logged)
	}
	if !strings.Contains(logged, "/api/search") {
		t.Errorf("アクセスのログ（経路）が残っていません: %s", logged)
	}
	var n int
	if err := w.h.db.Read().QueryRow(`SELECT COUNT(*) FROM audit_log WHERE summary LIKE ? OR detail_json LIKE ?`, "%ほげ%", "%ほげ%").Scan(&n); err != nil || n != 0 {
		t.Errorf("検索語が操作履歴に残りました: %d %v", n, err)
	}
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// 20 人が同時に探しても、どれも正しく返る。
func TestSearchConcurrentSearches(t *testing.T) {
	w := newSearchWorld(t)
	logins := []string{"admin", "empA", "empB", "viewerA", "approverA", "indiv"}
	var wg sync.WaitGroup
	errs := make(chan string, 40)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := w.c[logins[i%len(logins)]]
			res := c.do("POST", "/api/search", map[string]any{"q": commonTerm})
			if res.status != http.StatusOK {
				errs <- fmt.Sprintf("%d: %d %s", i, res.status, res.errorMessage())
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

// 作り直しのあいだも検索は使え、結果が欠けない。作り直しと状況は search.index:manage の人だけ。
func TestSearchReindexWhileSearching(t *testing.T) {
	w := newSearchWorld(t)
	admin := w.c["admin"]
	doSearch(t, admin, map[string]any{"q": commonTerm})
	for _, login := range []string{"empA", "viewerA"} {
		if res := w.c[login].do("POST", "/api/admin/search/reindex", map[string]any{}); res.status != http.StatusForbidden {
			t.Errorf("%s が作り直しを始められました: %d", login, res.status)
		}
		if res := w.c[login].do("GET", "/api/admin/search/status", nil); res.status != http.StatusForbidden {
			t.Errorf("%s が索引の状況を見られました: %d", login, res.status)
		}
	}
	res := admin.do("POST", "/api/admin/search/reindex", map[string]any{})
	if res.status != http.StatusAccepted {
		t.Fatalf("作り直しを始められません: %d %s", res.status, res.errorMessage())
	}
	var errs []string
	var mu sync.Mutex
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				c := admin
				if i%2 == 1 {
					c = w.c["empA"]
				}
				r := c.do("POST", "/api/search", map[string]any{"q": mark("qt", "A")})
				var out searchResp
				if r.status == http.StatusOK {
					_ = jsonDecode(r.body, &out)
				}
				if r.status != http.StatusOK || !out.has("quote", w.rec("qt", "A")) {
					mu.Lock()
					errs = append(errs, fmt.Sprintf("%d-%d: %d %v", i, n, r.status, out.Groups))
					mu.Unlock()
				}
				if n > 200 {
					return
				}
			}
		}(i)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		var st struct {
			State   string `json:"state"`
			LastJob *struct {
				Percent int    `json:"percent"`
				Error   string `json:"error"`
				Reason  string `json:"reason"`
			} `json:"last_job"`
			Documents int64 `json:"documents"`
		}
		admin.do("GET", "/api/admin/search/status", nil).decode(t, &st)
		if st.State == "ready" && st.LastJob != nil && strings.Contains(st.LastJob.Reason, "管理者") {
			if st.LastJob.Percent != 100 || st.LastJob.Error != "" || st.Documents == 0 {
				t.Errorf("作り直しの結果が違います: %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("作り直しが終わりません: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	for _, e := range errs {
		t.Error("作り直しのあいだの検索:", e)
	}
	if !doSearch(t, admin, map[string]any{"q": mark("qt", "A")}).has("quote", w.rec("qt", "A")) {
		t.Error("作り直しのあとに見つかりません")
	}
}

// 索引はバックアップに入らない（作り直せる派生データ）。
func TestBackupExcludesSearchIndex(t *testing.T) {
	w := newSearchWorld(t)
	admin := w.c["admin"]
	doSearch(t, admin, map[string]any{"q": commonTerm})
	indexPath := w.h.srv.Search().IndexPath()
	if indexPath == "" || filepath.Dir(indexPath) != w.h.srv.Search().Dir() {
		t.Fatalf("索引のファイルが索引の置き場にありません: %q", indexPath)
	}
	if _, err := os.Stat(indexPath); err != nil {
		t.Fatalf("索引のファイルがありません: %v", err)
	}
	if !strings.HasPrefix(indexPath, w.h.dataDir) {
		t.Errorf("索引が業務データの場所の中にありません: %s", indexPath)
	}
	res := admin.do("POST", "/api/backups", map[string]any{"note": "検索の試験"})
	if res.status != http.StatusCreated {
		t.Fatalf("バックアップを作れません: %d %s", res.status, res.errorMessage())
	}
	var archive struct {
		Name string `json:"name"`
	}
	res.decode(t, &archive)
	if strings.HasSuffix(archive.Name, ".gen") {
		// 世代の置き場（いまの既定）: 世代に入るのは DB・DB の外のファイルと、添付・共有資料・社内メールの添付の場所だけ
		var vr struct {
			OK       bool     `json:"ok"`
			Areas    []string `json:"areas"`
			Manifest struct {
				Attachments     map[string]string `json:"attachments"`
				SharedDocuments map[string]string `json:"shared_documents"`
				MailAttachments map[string]string `json:"mail_attachments"`
				Extras          map[string]any    `json:"extras"`
			} `json:"manifest"`
		}
		admin.do("POST", "/api/backups/"+archive.Name+"/verify", map[string]any{}).decode(t, &vr)
		if !vr.OK {
			t.Fatalf("世代を確かめられません: %+v", vr)
		}
		for _, a := range vr.Areas {
			if a != "attachments" && a != "shared-documents" && a != "mail-attachments" {
				t.Errorf("世代に知らない場所が入っています: %s", a)
			}
		}
		for _, m := range []map[string]string{vr.Manifest.Attachments, vr.Manifest.SharedDocuments, vr.Manifest.MailAttachments} {
			for name := range m {
				if isSearchIndexName(name) {
					t.Errorf("バックアップに索引が入っています: %s", name)
				}
			}
		}
		for name := range vr.Manifest.Extras {
			if isSearchIndexName(name) {
				t.Errorf("バックアップに索引が入っています: %s", name)
			}
		}
		return
	}
	zr, err := zip.OpenReader(filepath.Join(w.h.backupDir, archive.Name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if strings.Contains(f.Name, "search") || strings.Contains(f.Name, filepath.Base(indexPath)) {
			t.Errorf("バックアップに索引が入っています: %s", f.Name)
		}
	}
}

// 検索の画面の種類は、見る人が探せる種類だけ。削除済みの権限の有無も返す。
func TestSearchMetaListsOnlySearchableKinds(t *testing.T) {
	w := newSearchWorld(t)
	kinds := func(login string) (map[string]bool, bool) {
		var meta struct {
			Kinds []struct {
				Kind string `json:"kind"`
			} `json:"kinds"`
			CanIncludeDeleted bool `json:"can_include_deleted"`
		}
		w.c[login].do("GET", "/api/search/meta", nil).decode(t, &meta)
		out := map[string]bool{}
		for _, k := range meta.Kinds {
			out[k.Kind] = true
		}
		return out, meta.CanIncludeDeleted
	}
	emp, del := kinds("empA")
	if !emp["quote"] || emp["audit_log"] || emp["ai_change_set"] || emp["cost_entry"] || emp["backup_archive"] || del {
		t.Errorf("一般社員の種類が違います: %v %v", emp, del)
	}
	adm, _ := kinds("admin")
	if len(adm) != len(search.Kinds()) {
		t.Errorf("管理者はすべての種類を探せるはず: %d / %d", len(adm), len(search.Kinds()))
	}
}
