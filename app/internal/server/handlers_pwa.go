package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/httpx"
)

// スマートフォンの「ホーム画面に追加」（PWA）で使う、画面の名前と絵。
//
//   - 名前も基調色も HTML やファイルに焼き込まず、ここで設定（branding）から組み立てる。
//     製品名を変えても、設定を変えるだけで済む
//   - 業務データは何も入らない。ログインの前でも取れる（/api/branding と同じ扱い）
//   - 絵はここで描く（配布物にアイコンのファイルを持たない）。基調色の角丸の四角に、白い書類の印

// handleWebManifest は、ホーム画面に追加したときの名前・絵・開き方を返す。
func (s *Server) handleWebManifest(w http.ResponseWriter, r *http.Request) error {
	b := s.cfg.Brand
	short := b.ShortName
	if short == "" {
		short = b.DisplayName
	}
	out := map[string]any{
		"name":       b.DisplayName,
		"short_name": short,
		"lang":       "ja",
		"dir":        "ltr",
		// ホーム画面から開いたときは、いつもホームから始める（前に開いていた画面は残さない。共有の端末の配慮）
		"start_url": "/",
		"scope":     "/",
		"display":   "standalone",
		// 画面の向きは、利用者の端末の設定に任せる（横にしたい画面もあるため）
		"orientation":      "any",
		"background_color": "#f5f7f6",
		"theme_color":      b.ThemeColor,
		"icons": []map[string]any{
			{"src": "/icons/app-192.png", "sizes": "192x192", "type": "image/png", "purpose": "any"},
			{"src": "/icons/app-512.png", "sizes": "512x512", "type": "image/png", "purpose": "any"},
			{"src": "/icons/maskable-512.png", "sizes": "512x512", "type": "image/png", "purpose": "maskable"},
		},
	}
	if b.Tagline != "" {
		out["description"] = b.Tagline
	}
	body, err := json.Marshal(out)
	if err != nil {
		return httpx.Internal(err)
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	// 製品名・基調色は設定で変わる。古い名前が残らないよう、毎回確かめてもらう
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
	return nil
}

// iconSpec は、返す絵の大きさと形。
type iconSpec struct {
	size int
	// maskable が true なら、端末が好きな形に切り抜くため、絵を内側に寄せて四隅まで色を塗る
	maskable bool
}

// pwaIcons は返す絵の一覧（経路の名前 → 大きさと形）。
var pwaIcons = map[string]iconSpec{
	"app-192.png":      {size: 192},
	"app-512.png":      {size: 512},
	"maskable-512.png": {size: 512, maskable: true},
	// iOS の「ホーム画面に追加」が読む絵（角丸は iOS が付けるため、四隅まで塗る）
	"apple-touch-icon.png": {size: 180, maskable: true},
}

// handleAppleTouchIcon は、iOS の「ホーム画面に追加」が決まった場所から読む絵を返す。
func (s *Server) handleAppleTouchIcon(w http.ResponseWriter, r *http.Request) error {
	return s.writeAppIcon(w, "apple-touch-icon.png")
}

// handleAppIcon は、ホーム画面に追加したときの絵を返す。
func (s *Server) handleAppIcon(w http.ResponseWriter, r *http.Request) error {
	return s.writeAppIcon(w, r.PathValue("name"))
}

func (s *Server) writeAppIcon(w http.ResponseWriter, name string) error {
	spec, ok := pwaIcons[name]
	if !ok {
		return httpx.NotFound("画面の絵")
	}
	img := drawAppIcon(spec, s.cfg.Brand.ThemeColor)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return httpx.Internal(err)
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	_, _ = w.Write(buf.Bytes())
	return nil
}

// AppIconImage は、画面と同じアプリの絵（通知領域のアイコンに使う。size は一辺の画素の数）。
func AppIconImage(size int, themeColor string) image.Image {
	return drawAppIcon(iconSpec{size: size}, themeColor)
}

// drawAppIcon は、基調色の四角に白い書類の印を描く（外部のファイル・字体を使わない）。
func drawAppIcon(spec iconSpec, themeColor string) image.Image {
	s := spec.size
	if s <= 0 {
		s = 192
	}
	bg := parseHexColor(themeColor, color.NRGBA{R: 0x1f, G: 0x6f, B: 0x3f, A: 0xff})
	img := image.NewNRGBA(image.Rect(0, 0, s, s))

	f := func(v float64) int { return int(v * float64(s)) }
	// 四隅の丸み。maskable は端末が切り抜くため、四隅まで塗る
	radius := 0
	if !spec.maskable {
		radius = f(0.18)
	}
	for y := 0; y < s; y++ {
		for x := 0; x < s; x++ {
			if insideRounded(x, y, 0, 0, s, s, radius) {
				img.SetNRGBA(x, y, bg)
			}
		}
	}

	white := color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	// 書類（白い紙）。maskable は、切り抜かれても消えないよう内側に寄せる
	x0, y0, x1, y1 := f(0.28), f(0.20), f(0.72), f(0.80)
	if spec.maskable {
		x0, y0, x1, y1 = f(0.33), f(0.27), f(0.67), f(0.73)
	}
	fillRounded(img, x0, y0, x1, y1, f(0.035), white)

	// 紙の上の 3 本の行（基調色）
	lineH := (y1 - y0) / 9
	if lineH < 1 {
		lineH = 1
	}
	gap := (y1 - y0) / 5
	for i := 0; i < 3; i++ {
		ly := y0 + gap + i*gap
		lx1 := x1 - (x1-x0)/6
		if i == 2 {
			lx1 = x0 + (x1-x0)/2
		}
		fillRounded(img, x0+(x1-x0)/6, ly, lx1, ly+lineH, lineH/2, bg)
	}
	return img
}

// fillRounded は角の丸い四角を塗る。
func fillRounded(img *image.NRGBA, x0, y0, x1, y1, radius int, c color.NRGBA) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if insideRounded(x, y, x0, y0, x1, y1, radius) {
				img.SetNRGBA(x, y, c)
			}
		}
	}
}

// insideRounded は、角の丸い四角の内側かを返す。
func insideRounded(x, y, x0, y0, x1, y1, radius int) bool {
	if x < x0 || y < y0 || x >= x1 || y >= y1 {
		return false
	}
	if radius <= 0 {
		return true
	}
	cx, cy := x, y
	switch {
	case x < x0+radius:
		cx = x0 + radius
	case x >= x1-radius:
		cx = x1 - radius - 1
	default:
		return true
	}
	switch {
	case y < y0+radius:
		cy = y0 + radius
	case y >= y1-radius:
		cy = y1 - radius - 1
	default:
		return true
	}
	dx, dy := x-cx, y-cy
	return dx*dx+dy*dy <= radius*radius
}

// parseHexColor は "#rrggbb" を色に変える（読めなければ既定の色）。
func parseHexColor(s string, fallback color.NRGBA) color.NRGBA {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "#"))
	if len(s) != 6 {
		return fallback
	}
	var rgb [3]uint8
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseUint(s[i*2:i*2+2], 16, 8)
		if err != nil {
			return fallback
		}
		rgb[i] = uint8(v)
	}
	return color.NRGBA{R: rgb[0], G: rgb[1], B: rgb[2], A: 0xff}
}
