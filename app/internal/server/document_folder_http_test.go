package server_test

import (
	"fmt"
	"net/http"
	"testing"
)

// 共有資料のフォルダの API（/api/document-folders）を HTTP で確かめる:
// 階層（親 → 子 → 孫）・どの階層にも資料を置けること・名前の変更・移動・削除・自分の中への移動の断り・
// 会社をまたいだ閲覧と書き込みの分離（ほかの会社のフォルダ・資料は見えない・触れない）。

// docFolder は、フォルダを 1 つ作って番号を返す。
func docFolder(t *testing.T, c *client, name string, parent *int64) int64 {
	t.Helper()
	body := map[string]any{"name": name, "sort_order": 10}
	if parent != nil {
		body["parent_id"] = *parent
	}
	res := c.do("POST", "/api/document-folders", body)
	if res.status != http.StatusCreated {
		t.Fatalf("フォルダ「%s」を作れません: %d %s", name, res.status, res.errorMessage())
	}
	var out struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &out)
	return out.ID
}

// docFolderMeta は、画面が最初に読むもの（見られるフォルダと、いちばん上の資料の数）。
func docFolderMeta(t *testing.T, c *client) (map[string]folderMetaRow, int) {
	t.Helper()
	var out struct {
		Folders   []folderMetaRow `json:"folders"`
		RootCount int             `json:"root_count"`
	}
	res := c.do("GET", "/api/documents/meta", nil)
	if res.status != http.StatusOK {
		t.Fatalf("meta: %d %s", res.status, res.errorMessage())
	}
	res.decode(t, &out)
	byName := map[string]folderMetaRow{}
	for _, f := range out.Folders {
		byName[f.Name] = f
	}
	return byName, out.RootCount
}

type folderMetaRow struct {
	ID            int64  `json:"id"`
	ParentID      *int64 `json:"parent_id"`
	Name          string `json:"name"`
	Version       int    `json:"version"`
	DocumentCount int    `json:"document_count"`
}

// docTitlesIn は、その階層に直接入っている資料の名前（folder が 0 なら、いちばん上）。
func docTitlesIn(t *testing.T, c *client, folder int64) []string {
	t.Helper()
	path := "/api/documents?root=1"
	if folder != 0 {
		path = fmt.Sprintf("/api/documents?folder_id=%d", folder)
	}
	out := []string{}
	for _, it := range itemsOf(t, c.do("GET", path, nil)) {
		out = append(out, fmt.Sprint(it["title"]))
	}
	return out
}

// 階層を作り、どの階層にも資料を置き、それぞれの階層の一覧に、その階層のものだけが出る。
// 名前の変更・移動・削除もでき、自分自身や自分の中のフォルダへは移せない。
func TestDocumentFoldersHoldEveryLevelOverHTTP(t *testing.T) {
	e := newLibEnv(t)
	photos := docFolder(t, e.admin, "製品写真", nil)
	year := docFolder(t, e.admin, "2026年", &photos)
	spring := docFolder(t, e.admin, "春", &year)
	intro := docFolder(t, e.admin, "会社紹介資料", nil)

	// どの階層にも資料を置ける（いちばん上・親・子・孫）
	docIDs := map[string]int64{}
	for _, c := range []struct {
		folder any
		file   string
	}{{nil, "会社案内.pdf"}, {photos, "製品の一覧.pdf"}, {year, "2026年の新製品.pdf"}, {spring, "春の新製品.pdf"}} {
		meta := map[string]any{"target_all": true}
		if c.folder != nil {
			meta["folder_id"] = c.folder
		}
		res := e.admin.uploadDocs("/api/documents", meta, upFile{"files", c.file, httpPDF})
		mustStatus(t, res, http.StatusCreated, c.file)
		var out struct {
			ID int64 `json:"id"`
		}
		res.decode(t, &out)
		docIDs[c.file] = out.ID
	}

	for _, c := range []struct {
		name   string
		folder int64
		want   string
	}{
		{"いちばん上", 0, "会社案内"},
		{"製品写真の中", photos, "製品の一覧"},
		{"2026年の中", year, "2026年の新製品"},
		{"春の中", spring, "春の新製品"},
		{"会社紹介資料の中（空）", intro, ""},
	} {
		if got := fmt.Sprint(docTitlesIn(t, e.admin, c.folder)); got != "["+c.want+"]" {
			t.Errorf("%s: %s（[%s] のはず）", c.name, got, c.want)
		}
	}
	rows, rootCount := docFolderMeta(t, e.admin)
	if len(rows) != 4 || rootCount != 1 || rows["春"].ParentID == nil || *rows["春"].ParentID != year || rows["2026年"].DocumentCount != 1 {
		t.Fatalf("フォルダの一覧: %+v・いちばん上 %d 件", rows, rootCount)
	}

	// 名前を変える（上のフォルダと部署はそのまま送る）
	patch := func(id int64, body map[string]any) response {
		return e.admin.do("PATCH", fmt.Sprintf("/api/document-folders/%d", id), body)
	}
	mustStatus(t, patch(spring, map[string]any{"name": "春の写真", "parent_id": year, "sort_order": 10, "version": 1}), http.StatusOK, "名前の変更")
	// 自分自身・自分の子・自分の孫へは移せない
	for name, candidate := range map[string]int64{"自分自身": photos, "自分の子": year, "自分の孫": spring} {
		r := patch(photos, map[string]any{"name": "製品写真", "parent_id": candidate, "sort_order": 10, "version": 1})
		if r.status != http.StatusUnprocessableEntity {
			t.Errorf("%s への移動: %d %s", name, r.status, r.errorMessage())
		}
	}
	// 移動する（春の写真を、会社紹介資料の中へ）
	mustStatus(t, patch(spring, map[string]any{"name": "春の写真", "parent_id": intro, "sort_order": 10, "version": 2}), http.StatusOK, "移動")
	rows, _ = docFolderMeta(t, e.admin)
	if rows["春の写真"].ParentID == nil || *rows["春の写真"].ParentID != intro {
		t.Errorf("移動したあと: %+v", rows["春の写真"])
	}
	if got := fmt.Sprint(docTitlesIn(t, e.admin, spring)); got != "[春の新製品]" {
		t.Errorf("移動しても中の資料はそのまま: %s", got)
	}
	// 削除（中に資料・下位のフォルダが残っていれば断る）
	for name, id := range map[string]int64{"中にフォルダがある": photos, "中に資料がある": year} {
		r := e.admin.do("DELETE", fmt.Sprintf("/api/document-folders/%d?version=1", id), nil)
		if r.status != http.StatusConflict || errorCode(t, r) != "document_folder_not_empty" {
			t.Errorf("%sフォルダの削除: %d %s", name, r.status, r.errorMessage())
		}
	}
	// 中の資料をいちばん上へ移すと、空になったフォルダを削除できる
	mustStatus(t, e.admin.do("PATCH", fmt.Sprintf("/api/documents/%d", docIDs["2026年の新製品.pdf"]),
		map[string]any{"title": "2026年の新製品", "target_all": true, "folder_id": nil, "version": 1}),
		http.StatusOK, "資料をいちばん上へ移す")
	mustStatus(t, e.admin.do("DELETE", fmt.Sprintf("/api/document-folders/%d?version=1", year), nil), http.StatusOK, "空になったフォルダの削除")
	if r := e.admin.do("GET", fmt.Sprintf("/api/documents?folder_id=%d", year), nil); r.status != http.StatusNotFound {
		t.Errorf("削除したフォルダの一覧: %d", r.status)
	}
	// 部署の外の人には、フォルダの管理をさせない
	if r := e.sales.do("POST", "/api/document-folders", map[string]any{"name": "勝手に", "sort_order": 10}); r.status != http.StatusForbidden {
		t.Errorf("フォルダの管理の権限の無い人の追加: %d", r.status)
	}
	if r := e.sales.do("PATCH", fmt.Sprintf("/api/document-folders/%d", intro), map[string]any{"name": "勝手に", "sort_order": 10, "version": 1}); r.status != http.StatusForbidden {
		t.Errorf("フォルダの管理の権限の無い人の変更: %d", r.status)
	}
}

// 会社をまたいだ分離: ほかの会社のフォルダ・資料は、一覧にも出ず、番号を直に指しても見られず、変えられず、削除もできない
// （会社ごとに別のデータベース・別の置き場で動く）。
func TestDocumentFoldersAreSeparatePerCompanyOverHTTP(t *testing.T) {
	a := newLibEnv(t)
	b := newLibEnv(t)

	// 会社 A: フォルダを 4 つと、その中の資料を 2 件（会社 B の番号と重ならないようにする）
	photos := docFolder(t, a.admin, "A社の製品写真", nil)
	year := docFolder(t, a.admin, "A社の2026年", &photos)
	docFolder(t, a.admin, "A社の春", &year)
	secret := docFolder(t, a.admin, "A社の社外秘", nil)
	mustStatus(t, a.admin.uploadDocs("/api/documents", map[string]any{"target_all": true}, upFile{"files", "A社の会社案内.pdf", httpPDF}), http.StatusCreated, "A 社の資料")
	res := a.admin.uploadDocs("/api/documents", map[string]any{"target_all": true, "folder_id": secret}, upFile{"files", "A社の価格表.pdf", httpPDF})
	mustStatus(t, res, http.StatusCreated, "A 社の社外秘の資料")
	var created struct {
		ID int64 `json:"id"`
	}
	res.decode(t, &created)

	// 会社 B: 自分のフォルダだけ（番号は 1 から始まるので、A 社の 2 以上の番号は B には無い）
	own := docFolder(t, b.admin, "B社のフォルダ", nil)

	// 一覧に、ほかの会社のものが出ない
	rows, rootCount := docFolderMeta(t, b.admin)
	if len(rows) != 1 || rows["B社のフォルダ"].ID != own || rootCount != 0 {
		t.Fatalf("B 社のフォルダの一覧: %+v・いちばん上 %d 件", rows, rootCount)
	}
	for name := range rows {
		if name != "B社のフォルダ" {
			t.Errorf("B 社に、ほかの会社のフォルダが見えます: %s", name)
		}
	}
	if items := itemsOf(t, b.admin.do("GET", "/api/documents", nil)); len(items) != 0 {
		t.Errorf("B 社に、ほかの会社の資料が見えます: %v", items)
	}

	// 番号を直に指しても、見られない・変えられない・削除できない（有るかどうかも見せない）
	for _, p := range []string{
		fmt.Sprintf("/api/documents?folder_id=%d", secret),
		fmt.Sprintf("/api/documents?folder_id=%d", year),
		fmt.Sprintf("/api/documents/%d", created.ID),
		fmt.Sprintf("/api/documents/%d/versions/1/download", created.ID),
	} {
		if r := b.admin.do("GET", p, nil); r.status != http.StatusNotFound {
			t.Errorf("B 社から A 社のものを読めました %s: %d", p, r.status)
		}
	}
	if r := b.admin.do("PATCH", fmt.Sprintf("/api/document-folders/%d", secret),
		map[string]any{"name": "書き換え", "sort_order": 10, "version": 1}); r.status != http.StatusNotFound {
		t.Errorf("B 社から A 社のフォルダを変えられました: %d %s", r.status, r.errorMessage())
	}
	if r := b.admin.do("DELETE", fmt.Sprintf("/api/document-folders/%d?version=1", secret), nil); r.status != http.StatusNotFound {
		t.Errorf("B 社から A 社のフォルダを削除できました: %d %s", r.status, r.errorMessage())
	}
	if r := b.admin.do("DELETE", fmt.Sprintf("/api/documents/%d?version=1", created.ID), nil); r.status != http.StatusNotFound {
		t.Errorf("B 社から A 社の資料を削除できました: %d %s", r.status, r.errorMessage())
	}

	// A 社のものは、名前も版も中身もそのまま残っている
	rowsA, rootA := docFolderMeta(t, a.admin)
	if len(rowsA) != 4 || rootA != 1 || rowsA["A社の社外秘"].Version != 1 || rowsA["A社の社外秘"].DocumentCount != 1 {
		t.Errorf("A 社のフォルダ: %+v・いちばん上 %d 件", rowsA, rootA)
	}
	if got := fmt.Sprint(docTitlesIn(t, a.admin, secret)); got != "[A社の価格表]" {
		t.Errorf("A 社の社外秘の中: %s", got)
	}
	if r := a.admin.do("GET", fmt.Sprintf("/api/documents/%d/versions/1/download", created.ID), nil); r.status != http.StatusOK {
		t.Errorf("A 社の資料のダウンロード: %d", r.status)
	}
	// B 社の側も、自分のフォルダは使えるままであること
	if r := b.admin.do("PATCH", fmt.Sprintf("/api/document-folders/%d", own),
		map[string]any{"name": "B社のフォルダ（改）", "sort_order": 10, "version": 1}); r.status != http.StatusOK {
		t.Errorf("B 社が自分のフォルダを変えられません: %d %s", r.status, r.errorMessage())
	}
}
