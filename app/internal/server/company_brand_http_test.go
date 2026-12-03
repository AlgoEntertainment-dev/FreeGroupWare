package server_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gyomu/app/internal/testfixture"
)

// 画面の左上の表示（会社名か、会社の画像）を HTTP で確かめる:
// 選び方の切り替え・画像の登録と差し替えと削除・画像が無い／読めないときに会社名へ戻ること・
// 会社をまたいで会社名と画像が混ざらないこと・危ない形式を断ること・権限。

// 小さな PNG・JPEG（先頭の印だけ本物にしたもの。共有資料の試験の httpPDF と同じ考え方）。
const (
	httpPNGMagic  = "\x89PNG\r\n\x1a\n"
	httpJPEGMagic = "\xff\xd8\xff"
)

func testPNG(body string) string  { return httpPNGMagic + "\x00\x00\x00\rIHDR" + body }
func testJPEG(body string) string { return httpJPEGMagic + "\xe0\x00\x10JFIF" + body }

// brandState は GET /api/company/brand の応答。
type brandState struct {
	Display          string `json:"display"`
	CompanyName      string `json:"company_name"`
	HasLogo          bool   `json:"has_logo"`
	ShowsLogo        bool   `json:"shows_logo"`
	LogoVersion      string `json:"logo_version"`
	LogoOriginalName string `json:"logo_original_name"`
	LogoSizeBytes    int64  `json:"logo_size_bytes"`
	LogoContentType  string `json:"logo_content_type"`
	Limits           struct {
		MaxBytes    int64    `json:"max_bytes"`
		MaxLabel    string   `json:"max_label"`
		AllowedExt  []string `json:"allowed_ext"`
		AllowedText string   `json:"allowed_text"`
	} `json:"limits"`
}

func (c *client) brand() brandState {
	c.t.Helper()
	res := c.do("GET", "/api/company/brand", nil)
	if res.status != http.StatusOK {
		c.t.Fatalf("左上の表示を取れません: %d %s", res.status, res.errorMessage())
	}
	var out brandState
	res.decode(c.t, &out)
	return out
}

// uploadLogo は、会社の画像を multipart で送る。
func (c *client) uploadLogo(name, body string) response {
	c.t.Helper()
	buf, ct := multipartBody(c.t, nil, upFile{field: "file", name: name, body: body})
	res, _ := c.sendRaw("POST", "/api/company/logo", buf, ct)
	return res
}

// setCompanyName は、会社情報の会社名を変える（ほかの項目はそのまま）。
func (c *client) setCompanyName(name string) {
	c.t.Helper()
	res := c.do("GET", "/api/company", nil)
	if res.status != http.StatusOK {
		c.t.Fatalf("会社情報を取れません: %d %s", res.status, res.errorMessage())
	}
	var company map[string]any
	res.decode(c.t, &company)
	company["name"] = name
	if res := c.do("PATCH", "/api/company", company); res.status != http.StatusOK {
		c.t.Fatalf("会社名を変えられません: %d %s", res.status, res.errorMessage())
	}
}

// 選び方を切り替えると、左上に出るものが変わること。
func TestCompanyBrandHeaderSwitch(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	admin.setCompanyName("試験商事株式会社")

	// はじめは会社名（これまでと同じ見え方）
	got := admin.brand()
	if got.Display != "name" {
		t.Errorf("はじめの選び方が「会社名」ではありません: %q", got.Display)
	}
	if got.CompanyName != "試験商事株式会社" {
		t.Errorf("会社名が返りません: %q", got.CompanyName)
	}
	if got.HasLogo || got.ShowsLogo {
		t.Error("画像を登録していないのに、画像があることになっています")
	}
	if got.Limits.MaxBytes <= 0 || got.Limits.AllowedText == "" || len(got.Limits.AllowedExt) == 0 {
		t.Errorf("登録できる画像の決まりが返りません: %+v", got.Limits)
	}

	// 画像を登録していない状態で「画像を表示」を選べる（左上は会社名のまま）
	if res := admin.do("PUT", "/api/company/brand", map[string]any{"display": "logo"}); res.status != http.StatusOK {
		t.Fatalf("選び方を変えられません: %d %s", res.status, res.errorMessage())
	}
	got = admin.brand()
	if got.Display != "logo" {
		t.Errorf("選び方が「画像」になりません: %q", got.Display)
	}
	if got.ShowsLogo {
		t.Error("画像が無いのに、画像を出すことになっています（会社名へ戻すべきです）")
	}
	if res := admin.do("GET", "/api/company/logo", nil); res.status != http.StatusNotFound {
		t.Errorf("画像が無いときの取得は 404 であるべきですが %d でした", res.status)
	}

	// 画像を登録すると、画像が出る
	res := admin.uploadLogo("logo.png", testPNG("kaisha-logo"))
	if res.status != http.StatusOK {
		t.Fatalf("会社の画像を登録できません: %d %s", res.status, res.errorMessage())
	}
	got = admin.brand()
	if !got.HasLogo || !got.ShowsLogo {
		t.Fatalf("画像を登録したのに出ません: %+v", got)
	}
	if got.LogoOriginalName != "logo.png" || got.LogoContentType != "image/png" || got.LogoVersion == "" {
		t.Errorf("画像の情報が合いません: %+v", got)
	}

	img, hdr := admin.sendRaw("GET", "/api/company/logo", nil, "")
	if img.status != http.StatusOK {
		t.Fatalf("画像を取れません: %d %s", img.status, img.errorMessage())
	}
	if string(img.body) != testPNG("kaisha-logo") {
		t.Error("渡された画像の中身が、登録したものと違います")
	}
	if ct := hdr.Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type が合いません: %q", ct)
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("Content-Security-Policy") == "" {
		t.Errorf("画像の見出しが足りません: %v", hdr)
	}

	// 差し替えると、中身と印（logo_version）が変わる
	before := admin.brand()
	if res := admin.uploadLogo("new-logo.jpg", testJPEG("atarashii")); res.status != http.StatusOK {
		t.Fatalf("画像を差し替えられません: %d %s", res.status, res.errorMessage())
	}
	after := admin.brand()
	if after.LogoVersion == before.LogoVersion {
		t.Error("画像を差し替えたのに、印（logo_version）が変わりません")
	}
	if after.LogoContentType != "image/jpeg" || after.LogoOriginalName != "new-logo.jpg" {
		t.Errorf("差し替えた画像の情報が合いません: %+v", after)
	}
	img, _ = admin.sendRaw("GET", "/api/company/logo", nil, "")
	if string(img.body) != testJPEG("atarashii") {
		t.Error("差し替えた画像の中身が返りません")
	}

	// 「会社名を表示」に戻すと、画像は残ったまま会社名が出る
	if res := admin.do("PUT", "/api/company/brand", map[string]any{"display": "name"}); res.status != http.StatusOK {
		t.Fatalf("選び方を戻せません: %d %s", res.status, res.errorMessage())
	}
	got = admin.brand()
	if got.Display != "name" || !got.HasLogo || got.ShowsLogo {
		t.Errorf("会社名に戻したときの状態が合いません: %+v", got)
	}

	// 画像を削除すると、画像は無くなる（選び方は変えない）
	if res := admin.do("PUT", "/api/company/brand", map[string]any{"display": "logo"}); res.status != http.StatusOK {
		t.Fatalf("選び方を変えられません: %d %s", res.status, res.errorMessage())
	}
	if res := admin.do("DELETE", "/api/company/logo", nil); res.status != http.StatusOK {
		t.Fatalf("画像を削除できません: %d %s", res.status, res.errorMessage())
	}
	got = admin.brand()
	if got.HasLogo || got.ShowsLogo || got.LogoVersion != "" {
		t.Errorf("削除したのに画像が残っています: %+v", got)
	}
	if got.Display != "logo" {
		t.Errorf("画像の削除で選び方まで変わりました: %q", got.Display)
	}
	if res := admin.do("GET", "/api/company/logo", nil); res.status != http.StatusNotFound {
		t.Errorf("削除したあとの取得は 404 であるべきですが %d でした", res.status)
	}
	// もう一度削除しても、404 を返すだけ（画面が落ちない）
	if res := admin.do("DELETE", "/api/company/logo", nil); res.status != http.StatusNotFound {
		t.Errorf("二度目の削除は 404 であるべきですが %d でした", res.status)
	}

	// 選び方の値は決まったものだけ
	if res := admin.do("PUT", "/api/company/brand", map[string]any{"display": "みずいろ"}); res.status != http.StatusUnprocessableEntity {
		t.Errorf("知らない選び方は断るべきですが %d でした", res.status)
	}
}

// 画像が未登録・壊れている・読めないときは、会社名へ戻せること（左上が空白にならない）。
func TestCompanyLogoFallsBackToCompanyName(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	admin.setCompanyName("戻し確認株式会社")

	if res := admin.do("PUT", "/api/company/brand", map[string]any{"display": "logo"}); res.status != http.StatusOK {
		t.Fatalf("選び方を変えられません: %d %s", res.status, res.errorMessage())
	}
	// 1. 未登録: 画像は出さないと分かり、会社名が返る
	got := admin.brand()
	if got.ShowsLogo || got.CompanyName != "戻し確認株式会社" {
		t.Errorf("未登録のときに会社名へ戻せません: %+v", got)
	}

	if res := admin.uploadLogo("logo.png", testPNG("moto")); res.status != http.StatusOK {
		t.Fatalf("画像を登録できません: %d %s", res.status, res.errorMessage())
	}

	// 2. 実体が無くなった（バックアップから DB だけを戻した・ファイルを消されたなど）: 404 を返し、画面は会社名へ戻す
	removed := 0
	root := filepath.Join(h.dataDir, "data", "shared-documents")
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, ".png") {
			if os.Remove(p) == nil {
				removed++
			}
		}
		return nil
	})
	if err != nil || removed == 0 {
		t.Fatalf("置いた画像の実体を見つけられません（%s）: %v", root, err)
	}
	if res := admin.do("GET", "/api/company/logo", nil); res.status != http.StatusNotFound {
		t.Errorf("実体が無いときの取得は 404 であるべきですが %d でした", res.status)
	}
	// 会社名は、画像が読めなくてもそのまま返る（画面はこれを出す）
	if got := admin.brand(); got.CompanyName != "戻し確認株式会社" {
		t.Errorf("画像が読めないときに会社名が返りません: %+v", got)
	}

	// 3. 置いたファイルの記録が無い保存名を DB に入れた（DB だけが汚れた状態）: 404 を返す
	if _, err := h.db.Write().ExecContext(context.Background(),
		`UPDATE company_brand SET logo_stored_name = '209901/deadbeef.png', logo_format = 'png' WHERE company_id = 1`); err != nil {
		t.Fatal(err)
	}
	if res := admin.do("GET", "/api/company/logo", nil); res.status != http.StatusNotFound {
		t.Errorf("記録の無い保存名では 404 であるべきですが %d でした", res.status)
	}

	// 4. 形式の値が壊れている（画像として出せない形式）: 404 を返す（別の形式として出さない）
	if _, err := h.db.Write().ExecContext(context.Background(),
		`UPDATE company_brand SET logo_format = 'svg', logo_content_type = 'image/svg+xml' WHERE company_id = 1`); err != nil {
		t.Fatal(err)
	}
	if res := admin.do("GET", "/api/company/logo", nil); res.status != http.StatusNotFound {
		t.Errorf("出せない形式では 404 であるべきですが %d でした", res.status)
	}
	if got := admin.brand(); got.LogoContentType != "" {
		t.Errorf("出せない形式を Content-Type として返しています: %q", got.LogoContentType)
	}
}

// 危ない形式（SVG・実行できるもの・中身が形式と違うもの）と、大きすぎる画像を断ること。
func TestCompanyLogoRejectsDangerousFiles(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	cases := []struct{ what, name, body string }{
		// SVG は中に script を書ける（絵の形をした文書）ため受け付けない
		{"SVG", "logo.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`},
		{"実行ファイル", "logo.exe", "MZ\x90\x00\x03"},
		{"スクリプト", "logo.js", "alert(1)"},
		{"HTML", "logo.html", "<html><script>alert(1)</script></html>"},
		{"二重の拡張子", "logo.png.exe", "MZ\x90\x00\x03"},
		// 拡張子は PNG だが中身が SVG（形式の食い違い）
		{"中身の食い違い", "logo.png", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`},
		{"空のファイル", "logo.png", ""},
		{"上限を超える画像", "logo.png", testPNG(strings.Repeat("x", 3<<20))},
	}
	for _, c := range cases {
		res := admin.uploadLogo(c.name, c.body)
		if res.status != http.StatusUnprocessableEntity && res.status != http.StatusBadRequest {
			t.Errorf("%s（%s）は断るべきですが %d でした: %s", c.what, c.name, res.status, res.errorMessage())
		}
		if got := admin.brand(); got.HasLogo {
			t.Fatalf("%s を断ったのに、画像が登録されています", c.what)
		}
	}

	// 断ったファイルの実体は、どこにも残っていない（隔離の場所も空）
	entries, err := os.ReadDir(h.quarantine)
	if err == nil {
		for _, e := range entries {
			t.Errorf("隔離の場所にファイルが残っています: %s", e.Name())
		}
	}
}

// 会社をまたいで、会社名も画像も混ざらないこと（会社ごとに親機・データベース・置き場が分かれている）。
func TestCompanyBrandIsolationBetweenCompanies(t *testing.T) {
	first := newHarness(t)
	first.setup()
	firstAdmin := first.login("admin", adminPassword)
	firstAdmin.setCompanyName("いちばん商事")
	if res := firstAdmin.do("PUT", "/api/company/brand", map[string]any{"display": "logo"}); res.status != http.StatusOK {
		t.Fatalf("選び方を変えられません: %d %s", res.status, res.errorMessage())
	}
	if res := firstAdmin.uploadLogo("first.png", testPNG("ICHIBAN-IMAGE")); res.status != http.StatusOK {
		t.Fatalf("画像を登録できません: %d %s", res.status, res.errorMessage())
	}

	second := newHarness(t)
	second.setup()
	secondAdmin := second.login("admin", adminPassword)
	secondAdmin.setCompanyName("にばん工業")
	if res := secondAdmin.uploadLogo("second.png", testPNG("NIBAN-IMAGE")); res.status != http.StatusOK {
		t.Fatalf("画像を登録できません: %d %s", res.status, res.errorMessage())
	}

	// 会社名は、それぞれの会社のものだけ
	a, b := firstAdmin.brand(), secondAdmin.brand()
	if a.CompanyName != "いちばん商事" || b.CompanyName != "にばん工業" {
		t.Fatalf("会社名が混ざっています: %q / %q", a.CompanyName, b.CompanyName)
	}
	// 選び方も混ざらない
	if a.Display != "logo" || b.Display != "name" {
		t.Errorf("選び方が混ざっています: %q / %q", a.Display, b.Display)
	}
	// 画像も、それぞれの会社のものだけ
	imgA, _ := firstAdmin.sendRaw("GET", "/api/company/logo", nil, "")
	imgB, _ := secondAdmin.sendRaw("GET", "/api/company/logo", nil, "")
	if !strings.Contains(string(imgA.body), "ICHIBAN-IMAGE") || strings.Contains(string(imgA.body), "NIBAN-IMAGE") {
		t.Error("1 つめの会社の画像に、もう一方の画像が混ざっています")
	}
	if !strings.Contains(string(imgB.body), "NIBAN-IMAGE") || strings.Contains(string(imgB.body), "ICHIBAN-IMAGE") {
		t.Error("2 つめの会社の画像に、もう一方の画像が混ざっています")
	}

	// もう一方の会社の保存名を DB に入れても、その会社の記録が無いため渡さない
	// （保存名は要求で受け取らず、いつも自分の会社の記録から引く）
	var otherStored string
	if err := second.db.Read().QueryRowContext(context.Background(),
		`SELECT logo_stored_name FROM company_brand WHERE company_id = 1`).Scan(&otherStored); err != nil {
		t.Fatal(err)
	}
	if otherStored == "" {
		t.Fatal("2 つめの会社の保存名を読めません")
	}
	if _, err := first.db.Write().ExecContext(context.Background(),
		`UPDATE company_brand SET logo_stored_name = ? WHERE company_id = 1`, otherStored); err != nil {
		t.Fatal(err)
	}
	if res := firstAdmin.do("GET", "/api/company/logo", nil); res.status != http.StatusNotFound {
		t.Errorf("もう一方の会社の保存名では 404 であるべきですが %d でした", res.status)
	}

	// 実体も、会社ごとの置き場にしか無い
	if countFilesUnder(t, filepath.Join(first.dataDir, "data", "shared-documents")) != 1 {
		t.Error("1 つめの会社の置き場のファイルの数が合いません")
	}
	if countFilesUnder(t, filepath.Join(second.dataDir, "data", "shared-documents")) != 1 {
		t.Error("2 つめの会社の置き場のファイルの数が合いません")
	}
}

func countFilesUnder(t *testing.T, root string) int {
	t.Helper()
	n := 0
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// 左上の表示は、会社情報を変えられる人だけが変えられること（見るのはログインしていればだれでも）。
func TestCompanyBrandPermission(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)
	admin.setCompanyName("権限確認株式会社")
	if res := admin.uploadLogo("logo.png", testPNG("kengen")); res.status != http.StatusOK {
		t.Fatalf("画像を登録できません: %d %s", res.status, res.errorMessage())
	}

	dept := testfixture.Department(t, h.db, "SALES", "営業部", 0)
	staff := h.userWithRole("staff1", "employee", dept)

	// 会社情報そのものは見られない人でも、左上に出すもの（会社名・画像）は取れる
	if res := staff.do("GET", "/api/company", nil); res.status == http.StatusOK {
		t.Log("この役割は会社情報も見られる設定です（左上の確かめには差し支えありません）")
	}
	got := staff.brand()
	if got.CompanyName != "権限確認株式会社" || !got.HasLogo {
		t.Errorf("左上に出すものを取れません: %+v", got)
	}
	if res := staff.do("GET", "/api/company/logo", nil); res.status != http.StatusOK {
		t.Errorf("画像を取れません: %d %s", res.status, res.errorMessage())
	}

	// 変えることはできない
	if res := staff.do("PUT", "/api/company/brand", map[string]any{"display": "logo"}); res.status != http.StatusForbidden {
		t.Errorf("選び方の変更は断るべきですが %d でした", res.status)
	}
	if res := staff.uploadLogo("logo.png", testPNG("dame")); res.status != http.StatusForbidden {
		t.Errorf("画像の登録は断るべきですが %d でした", res.status)
	}
	if res := staff.do("DELETE", "/api/company/logo", nil); res.status != http.StatusForbidden {
		t.Errorf("画像の削除は断るべきですが %d でした", res.status)
	}
}
