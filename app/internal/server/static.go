package server

import (
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"gyomu/app/web"
)

// staticHandler は React のビルド成果物を配信する。
//
// 単一ページアプリのため、存在しないパスは index.html へ返す
// （画面側のルーターが処理する）。ただし /api/ 配下は対象外。
func (s *Server) staticHandler() http.Handler {
	if !web.Built() {
		return http.HandlerFunc(s.notBuiltHandler)
	}

	assets, err := web.Assets()
	if err != nil {
		return http.HandlerFunc(s.notBuiltHandler)
	}
	fileServer := http.FileServer(http.FS(assets))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// API のパスに一致しなかった要求は 404 にする。
		// index.html を返すと、綴り違いの API 呼び出しが HTML を受け取って
		// 原因の分かりにくい不具合になるため。
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}

		clean := path.Clean(r.URL.Path)
		if clean == "/" {
			s.serveIndex(w, r, assets)
			return
		}

		// 実ファイルがあればそれを返す
		if f, err := assets.Open(strings.TrimPrefix(clean, "/")); err == nil {
			st, statErr := f.Stat()
			_ = f.Close()
			if statErr == nil && !st.IsDir() {
				// ハッシュ付きの資産は長期キャッシュしてよい
				if strings.HasPrefix(clean, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		// それ以外は画面側のルーティングに任せる
		s.serveIndex(w, r, assets)
	})
}

// serveIndex は index.html を返す。
func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request, assets fs.FS) {
	f, err := assets.Open("index.html")
	if err != nil {
		s.notBuiltHandler(w, r)
		return
	}
	defer func() { _ = f.Close() }()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// 画面の入り口はキャッシュさせない（更新が反映されなくなるため）
	w.Header().Set("Cache-Control", "no-cache")
	if r.URL.Path == "/join" {
		// 社員の招待のリンク（/join?code=…）は、URL に合言葉が入る。ブラウザのキャッシュに URL を鍵として残さない
		// （共有の端末で、まだ使っていない招待を別の人が使えないように。2026-09-28 の確かめ）
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
	}
	_, _ = io.Copy(w, f)
}

// notBuiltHandler はフロントエンド未ビルド時の案内を返す。
//
// 開発者が「白い画面」で悩まないよう、原因と対処を明示する。
func (s *Server) notBuiltHandler(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><title>画面が未ビルドです</title>
<style>
  body{font-family:"Yu Gothic UI","Meiryo",sans-serif;max-width:44rem;margin:3rem auto;padding:0 1.5rem;line-height:1.9;color:#222}
  h1{font-size:1.4rem;border-bottom:2px solid #1f6f3f;padding-bottom:.5rem}
  code{background:#f2f2f2;padding:.15rem .4rem;border-radius:4px}
  pre{background:#1e1e1e;color:#eee;padding:1rem;border-radius:6px;overflow-x:auto}
</style></head><body>
<h1>画面（フロントエンド）がまだビルドされていません</h1>
<p>サーバー自体は正常に動作しています。API は利用できます。</p>
<p>画面を表示するには、次のコマンドでフロントエンドをビルドしてから、アプリを再ビルドしてください。</p>
<pre>cd app/web
npm ci
npm run build</pre>
<p>開発中は、代わりに Vite の開発サーバーを使えます（<code>npm run dev</code> → <code>http://localhost:5173</code>）。</p>
</body></html>`)
}
