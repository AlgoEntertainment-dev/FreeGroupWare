// Package web は React のビルド成果物を実行ファイルへ埋め込む。
//
// これにより配布物が 1 つの exe で済む（要件 2）。
// ビルド手順は README を参照。開発時は Vite の dev server を使い、
// /api をこのサーバーへ転送する。
package web

import (
	"embed"
	"io/fs"
)

// dist は `npm run build` の出力。
//
// all: を付けることで、先頭が . や _ のファイルも含める。
// リポジトリには .gitkeep だけを置いてあるため、フロントエンドを
// ビルドしていない状態でも Go のビルドは通る。
//
//go:embed all:dist
var dist embed.FS

// Assets はビルド成果物のファイルシステムを返す。
func Assets() (fs.FS, error) {
	return fs.Sub(dist, "dist")
}

// Built はフロントエンドがビルド済みかを返す。
//
// 未ビルドの場合は分かりやすい案内を表示するため、
// 静かに 404 を返すのではなくこの判定を使う。
func Built() bool {
	f, err := dist.Open("dist/index.html")
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
