package server_test

// スマートフォンの「ホーム画面に追加」（PWA）の試験。
//   - 名前・基調色は設定（branding）から組み立てる。HTML にもファイルにも焼き込まない
//   - ログインの前・初期設定の前でも取れる（業務データは入らない）
//   - 絵は決まった大きさの PNG を返す。知らない名前は 404

import (
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"testing"
)

func TestWebManifestUsesBrandingAndNeedsNoLogin(t *testing.T) {
	h := newHarness(t)
	c := h.newClient()

	// 初期設定の前でも取れる（ホーム画面に追加してから初期設定する道を塞がない）
	res := c.do("GET", "/manifest.webmanifest", nil)
	mustStatus(t, res, http.StatusOK, "ホーム画面に追加の情報")

	var m struct {
		Name       string `json:"name"`
		ShortName  string `json:"short_name"`
		StartURL   string `json:"start_url"`
		Scope      string `json:"scope"`
		Display    string `json:"display"`
		ThemeColor string `json:"theme_color"`
		Icons      []struct {
			Src     string `json:"src"`
			Sizes   string `json:"sizes"`
			Type    string `json:"type"`
			Purpose string `json:"purpose"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(res.body, &m); err != nil {
		t.Fatalf("ホーム画面に追加の情報を解釈できません: %v\n%s", err, string(res.body))
	}
	if m.Name == "" || m.ShortName == "" {
		t.Errorf("名前が入っていません: %+v", m)
	}
	if m.StartURL != "/" || m.Scope != "/" {
		t.Errorf("始まりの画面は、いつもホームにしてください: %+v", m)
	}
	if m.Display != "standalone" {
		t.Errorf("ホーム画面から開いたときの見え方が違います: %q", m.Display)
	}
	if m.ThemeColor == "" {
		t.Error("基調色が入っていません")
	}
	var maskable bool
	for _, ic := range m.Icons {
		if ic.Type != "image/png" {
			t.Errorf("絵の種類が違います: %+v", ic)
		}
		if ic.Purpose == "maskable" {
			maskable = true
		}
	}
	if len(m.Icons) < 2 || !maskable {
		t.Errorf("絵がそろっていません（192・512・切り抜き用）: %+v", m.Icons)
	}
	// 業務データを入れない（会社名・利用者は返さない）
	if bytes.Contains(res.body, []byte("company")) || bytes.Contains(res.body, []byte("user")) {
		t.Errorf("ホーム画面に追加の情報に、業務データが混じっています: %s", string(res.body))
	}
}

func TestAppIconsArePNGOfTheAskedSize(t *testing.T) {
	h := newHarness(t)
	c := h.newClient()

	for path, want := range map[string]int{
		"/icons/app-192.png":      192,
		"/icons/app-512.png":      512,
		"/icons/maskable-512.png": 512,
		"/apple-touch-icon.png":   180,
	} {
		res := c.do("GET", path, nil)
		mustStatus(t, res, http.StatusOK, path)
		img, err := png.Decode(bytes.NewReader(res.body))
		if err != nil {
			t.Fatalf("%s を PNG として読めません: %v", path, err)
		}
		b := img.Bounds()
		if b.Dx() != want || b.Dy() != want {
			t.Errorf("%s の大きさが違います: %dx%d（%d を期待）", path, b.Dx(), b.Dy(), want)
		}
		// 四隅ではなく中ほどに色が置かれていること（真っ白・真っ透明の絵を返していない）
		if _, _, _, a := img.At(b.Dx()/2, b.Dy()/2).RGBA(); a == 0 {
			t.Errorf("%s の中ほどが透けています", path)
		}
	}

	mustStatus(t, c.do("GET", "/icons/knowhere.png", nil), http.StatusNotFound, "知らない絵")
}
