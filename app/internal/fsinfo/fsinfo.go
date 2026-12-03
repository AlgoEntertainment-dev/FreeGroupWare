// Package fsinfo は、保存先のドライブの空き容量と、容量不足による失敗を調べる。
//
// 共有資料の登録（空き容量が足りなければ、書き始める前に断る）と、業務データの保存場所の確かめに使う。
package fsinfo

import (
	"os"
	"path/filepath"
)

// NearestExisting は、path か、いちばん近い既存の上のフォルダを返す（まだ作っていない保存先の空き容量を調べるため）。
// どこも無ければ空。
func NearestExisting(path string) string {
	p := filepath.Clean(path)
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
		p = parent
	}
}
