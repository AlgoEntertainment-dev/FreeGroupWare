package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"

	"gyomu/app/internal/search"
)

// ---------------------------------------------------------------------------
// 見る権限: 役割ごと・種類ごとに「検索で見える ⊆ その種類の一覧（または詳細）の API で見える」ことを確かめる。
// あわせて、見てはいけない記録の目印が、件数・抜粋・応答のどこにも出ないことを確かめる。
// ---------------------------------------------------------------------------

func jsonDecode(b []byte, dst any) error { return json.Unmarshal(b, dst) }

// listIDs は、一覧の API の field の配列から id を集める（200 でなければ空）。
func listIDs(t *testing.T, c *client, path, field string) map[int64]bool {
	t.Helper()
	out := map[int64]bool{}
	res := c.do("GET", path, nil)
	if res.status != http.StatusOK {
		return out
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(res.body, &body); err != nil {
		t.Fatalf("%s の応答を読めません: %v", path, err)
	}
	parts := strings.Split(field, ".")
	for _, part := range parts[:len(parts)-1] {
		var inner map[string]json.RawMessage
		_ = json.Unmarshal(body[part], &inner)
		body = inner
	}
	raw := body[parts[len(parts)-1]]
	var items []struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(raw, &items)
	for _, it := range items {
		out[it.ID] = true
	}
	return out
}

func (w *sworld) allIDs(table string) []int64 {
	w.t.Helper()
	rows, err := w.h.db.Read().Query(`SELECT id FROM ` + table)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

func union(sets ...map[int64]bool) map[int64]bool {
	out := map[int64]bool{}
	for _, s := range sets {
		for k := range s {
			out[k] = true
		}
	}
	return out
}

// oracle は、その人に一覧（または詳細）の API で見える記録の ID（検索の結果 hits の分を確かめる）。
type oracle func(t *testing.T, w *sworld, c *client, hits map[int64]bool) map[int64]bool

func list(path string) oracle {
	return func(t *testing.T, _ *sworld, c *client, _ map[int64]bool) map[int64]bool {
		return listIDs(t, c, path, "items")
	}
}

// detail は、結果の 1 件ずつ、詳細の API で見られるかを確かめる（一覧の無い種類）。
func detail(path string, ok func(body []byte) bool) oracle {
	return func(t *testing.T, _ *sworld, c *client, hits map[int64]bool) map[int64]bool {
		out := map[int64]bool{}
		for id := range hits {
			res := c.do("GET", fmt.Sprintf(path, id), nil)
			if res.status == http.StatusOK && (ok == nil || ok(res.body)) {
				out[id] = true
			}
		}
		return out
	}
}

// perParent は、親の記録ごとの一覧（案件の工程・備品の点検など）を合わせる。
func perParent(table, path, field string) oracle {
	return func(t *testing.T, w *sworld, c *client, _ map[int64]bool) map[int64]bool {
		out := map[int64]bool{}
		for _, id := range w.allIDs(table) {
			out = union(out, listIDs(t, c, fmt.Sprintf(path, id), field))
		}
		return out
	}
}

var oracles = map[string]oracle{
	"customer":    list("/api/customers?all=1&per_page=500"),
	"quote":       list("/api/quotes?per_page=500"),
	"sales_order": list("/api/orders?per_page=500"),
	"delivery":    list("/api/deliveries?per_page=500"),
	"invoice":     list("/api/invoices?per_page=500"),
	"payment":     list("/api/payments?per_page=500&include_cancelled=1"),
	"approval_request": func(t *testing.T, _ *sworld, c *client, _ map[int64]bool) map[int64]bool {
		return union(listIDs(t, c, "/api/approvals?per_page=200", "items"), listIDs(t, c, "/api/approvals?per_page=200&view=mine", "items"),
			listIDs(t, c, "/api/approvals?per_page=200&view=pending", "items"))
	},
	"notification": list("/api/notifications?per_page=200"),
	"schedule_event": detail("/api/schedule/events/%d", func(b []byte) bool {
		var e struct {
			Masked bool `json:"masked"`
		}
		return jsonDecode(b, &e) == nil && !e.Masked
	}),
	"room":                  list("/api/rooms?all=1"),
	"board_post":            list("/api/board/posts?expired=1&per_page=200"),
	"leave_request":         list("/api/leave/requests?per_page=500"),
	"attendance_correction": detail("/api/attendance/corrections/%d", nil),
	"project":               list("/api/projects?per_page=500"),
	"process_task":          perParent("project", "/api/projects/%d/tasks", "items"),
	"work_log": func(t *testing.T, w *sworld, c *client, _ map[int64]bool) map[int64]bool {
		out := listIDs(t, c, "/api/work-logs?from=2000-01-01&to=2100-12-31", "items")
		for _, id := range w.allIDs("employee") {
			out = union(out, listIDs(t, c, fmt.Sprintf("/api/work-logs?employee_id=%d&from=2000-01-01&to=2100-12-31", id), "items"))
		}
		return out
	},
	"cost_entry":           perParent("project", "/api/projects/%d/cost", "report.entries"),
	"item":                 list("/api/items?all=1"),
	"stock_move":           list("/api/stock/moves?per_page=1000"),
	"stock_allocation":     list("/api/stock/allocations"),
	"stock_adjustment":     list("/api/stock/adjustments"),
	"expense_claim":        list("/api/expenses?per_page=500"),
	"equipment":            list("/api/equipment?all=1"),
	"equipment_inspection": perParent("equipment", "/api/equipment/%d", "inspections"),
	"vehicle":              list("/api/vehicles?all=1"),
	"vehicle_log":          perParent("vehicle", "/api/vehicles/%d", "logs"),
	"claim":                list("/api/claims?per_page=500"),
	"deadline_item":        list("/api/deadlines?status=all"),
	"employee":             list("/api/employees?per_page=200"),
	"department":           list("/api/departments"),
	"company": func(t *testing.T, _ *sworld, c *client, _ map[int64]bool) map[int64]bool {
		if c.do("GET", "/api/company", nil).status == http.StatusOK {
			return map[int64]bool{1: true}
		}
		return map[int64]bool{}
	},
	"approval_route": list("/api/approval-routes"),
	"document":       list("/api/documents?per_page=200"),
	"link":           list("/api/links"),
	"attachment":     perParent("quote", "/api/attachments?owner_type=quote&owner_id=%d", "items"),
	"audit_log":      list("/api/audit-logs?per_page=200&q=" + url.QueryEscape(commonTerm)),
	"backup_archive": func(t *testing.T, w *sworld, c *client, _ map[int64]bool) map[int64]bool {
		out := map[int64]bool{}
		if c.do("GET", "/api/backups", nil).status == http.StatusOK {
			for _, id := range w.allIDs("backup_archive") {
				out[id] = true
			}
		}
		return out
	},
}

// searchStricter は、検索のほうを一覧（詳細）より狭くすると決めているもの（逆向きの確かめから外す）。
// ほかの人の非公開の予定は、予定の詳細では予定を管理する人（管理者）に中身が見えるが、検索では持ち主・参加者にしか出さない。
func searchStricter(w *sworld, login, kind string, id int64) bool {
	return kind == "schedule_event" && id == w.rec("ev", "B") && login != "empB"
}

// 役割ごと・種類ごとに、検索で見えるもの ⊆ 一覧（詳細）で見えるもの。
// 逆向きも確かめる: 試験で入れた記録（どれも共通の語を含む）が一覧（詳細）で見えるなら、検索でも見つかる（出なさすぎない）。
func TestSearchVisibleIsSubsetOfListsForEveryRole(t *testing.T) {
	w := newSearchWorld(t)
	var kinds []string
	for _, k := range search.Kinds() {
		kinds = append(kinds, k.Name)
	}
	checkSearchMatchesLists(t, w, kinds, 150)
}

// checkSearchMatchesLists は、試験の世界のすべての人について、種類 kinds ごとに「検索で見える ⊆ 一覧（詳細）で見える」と、
// その逆（一覧（詳細）で見える試験の記録は、検索でも見つかる）を確かめる。least は確かめた件数の下限（試験のデータが検索に入っているか）。
func checkSearchMatchesLists(t *testing.T, w *sworld, kinds []string, least int) {
	t.Helper()
	logins := make([]string, 0, len(w.c))
	for l := range w.c {
		logins = append(logins, l)
	}
	sort.Strings(logins)
	codesOf := map[string][]string{}
	for code, kind := range worldKinds {
		codesOf[kind] = append(codesOf[kind], code)
	}
	checked, reverse := 0, 0
	for _, name := range kinds {
		or, ok := oracles[name]
		if !ok {
			t.Errorf("種類 %s の一覧の確かめがありません", name)
			continue
		}
		seeded := map[int64]bool{}
		for _, code := range codesOf[name] {
			for _, id := range w.id[code] {
				seeded[id] = true
			}
		}
		for _, login := range logins {
			c := w.c[login]
			hits, _ := allHits(t, c, commonTerm, name, nil)
			listed := or(t, w, c, union(hits, seeded))
			for id := range hits {
				checked++
				if !listed[id] {
					t.Errorf("%s: %s の %d は、検索で見えるのに一覧（詳細）で見えません", login, name, id)
				}
			}
			for id := range seeded {
				if !listed[id] || searchStricter(w, login, name, id) {
					continue
				}
				reverse++
				if !hits[id] {
					t.Errorf("%s: %s の %d は、一覧（詳細）で見えるのに検索で見つかりません", login, name, id)
				}
			}
		}
	}
	if checked < least || reverse < least {
		t.Errorf("確かめた結果が少なすぎます（%d 件・%d 件）。試験のデータが検索に入っていない可能性があります", checked, reverse)
	}
}

// 見てはいけない記録の目印は、件数・抜粋・応答のどこにも出ない（役割ごとに、見えないはずの記録を名指しする）。
func TestSearchNeverLeaksOtherDepartments(t *testing.T) {
	w := newSearchWorld(t)
	codes := func(list string) []string { return strings.Fields(list) }
	denied := map[string][]string{
		"empA":      codes("cuB qtB qtC soB dvB ivB pmB apB ntB evB rmB bpB lrB acB wlB ceA exB dlB emB rtA dcB lkB atB lgA baA"),
		"empB":      codes("cuA qtA soA dvA ivA pmA apA ntA rmB bpA lrA acA wlA ceA exA dlA emA rtA dcA lkA atA lgA baA"),
		"viewerA":   codes("ntA ntB evB rmB bpB lrA lrB acA acB wlA wlB ceA exA exB dcB lkB rtA lgA baA"),
		"approverA": codes("apB ntA ntB evB rmB lrB acB wlA wlB exB emB dcB lkB lgA baA"),
		"indiv":     codes("cuA cuB qtA qtB soA soB dvA ivA pmA apA apB ntA ntB evB bpB emA emB dcB lkA lkB atA atB ceA wlA lgA baA"),
		"admin":     codes("ntA ntB evB"),
	}
	allowed := map[string][]string{
		"empA":      codes("cuA qtA soA dvA ivA pmA apA ntA evA rmA bpA lrA acA wlA exA dlA emA dcA lkA atA"),
		"empB":      codes("cuB qtB qtC soB dvB ivB pmB apB ntB evA evB bpB lrB acB wlB exB dlB emB dcB lkB atB"),
		"viewerA":   codes("cuA cuB qtA qtB apA apB evA bpA emA emB dcA lkA atA atB"),
		"approverA": codes("apA lrA acA exA emA dcA lkA ceA"),
		"indiv":     codes("qtC dcA bpA pjA pjB"),
		"admin":     codes("cuA cuB qtA qtB qtC apA apB evA rmA rmB bpA bpB lrA lrB acA acB wlA wlB ceA exA exB dcA dcB lkA lkB atA atB lgA baA"),
	}
	checkSearchNeverLeaks(t, w, denied, allowed)
}

// checkSearchNeverLeaks は、denied の人ごとに、見てはいけない記録の目印（「印」＋種類の略号＋A・B など）が、すべての種類の検索の
// 件数・抜粋・応答のどこにも出ず、目印そのもので探しても見つからないことと、allowed の記録が結果に出ることを確かめる。
func checkSearchNeverLeaks(t *testing.T, w *sworld, denied, allowed map[string][]string) {
	t.Helper()
	for login, list := range denied {
		c := w.c[login]
		var body strings.Builder
		visible := 0
		seen := map[string]bool{}
		for page := 1; page <= 3; page++ {
			res := c.do("POST", "/api/search", map[string]any{"q": commonTerm, "per_page": 50, "page": page})
			if res.status != http.StatusOK {
				t.Fatalf("%s: %d %s", login, res.status, res.errorMessage())
			}
			body.Write(res.body)
			var out searchResp
			res.decode(t, &out)
			for _, g := range out.Groups {
				visible += len(g.Items)
				for _, it := range g.Items {
					seen[fmt.Sprintf("%s/%d", g.Kind, it.ID)] = true
				}
				if page == 1 && g.Total > 50 {
					t.Errorf("%s: %s の件数が多すぎます: %d", login, g.Kind, g.Total)
				}
			}
		}
		text := body.String()
		for _, code := range list {
			m := "印" + code
			if strings.Contains(text, m) {
				t.Errorf("%s に、見てはいけない %s（%s）が出ました", login, m, worldKinds[code[:2]])
			}
			// 目印そのもので探しても、件数に出ない
			res := c.do("POST", "/api/search", map[string]any{"q": m})
			var out searchResp
			res.decode(t, &out)
			if g := out.group(worldKinds[code[:2]]); g != nil {
				for _, it := range g.Items {
					if it.ID == w.rec(code[:2], code[2:]) {
						t.Errorf("%s が、目印 %s で %s を探せました", login, m, g.Kind)
					}
				}
			}
		}
		// 見えるはずのものは、記録の ID で確かめる（抜粋は最初に一致した項目なので、目印が出るとは限らない）
		for _, code := range allowed[login] {
			if !seen[fmt.Sprintf("%s/%d", worldKinds[code[:2]], w.rec(code[:2], code[2:]))] {
				t.Errorf("%s に、見えるはずの 印%s（%s）が出ません", login, code, worldKinds[code[:2]])
			}
		}
		if visible == 0 {
			t.Errorf("%s: 何も見つかりません", login)
		}
	}
}
