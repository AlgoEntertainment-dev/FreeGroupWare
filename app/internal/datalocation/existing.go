package datalocation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Existing は、選んだフォルダにある、前に使っていた業務データ（入れ直す前のデータを引き継げるか）。
type Existing struct {
	// Found は、この製品の保存場所の目印（data-location.json）があること
	Found bool `json:"found"`
	// Usable は、目印とデータベースがそろっていて、引き継いで使えること
	Usable  bool   `json:"usable"`
	Root    string `json:"root"`
	Layout  string `json:"layout,omitempty"`
	Message string `json:"message,omitempty"`
}

// Inspect は、フォルダに、この製品の業務データ（目印とデータベース）があるかを調べる（何も書かない）。
// Windows を入れ直した・記録を消してしまったあとで、はじめての起動の画面から前のデータを引き継ぐために使う。
func (s Store) Inspect(root string) Existing {
	root = strings.TrimSpace(root)
	if root == "" {
		return Existing{}
	}
	root = filepath.Clean(root)
	ex := Existing{Root: root}
	m, err := readMarker(root)
	switch {
	case err != nil:
		ex.Found = true
		ex.Message = "保存場所の目印（" + markerFile + "）を読めません: " + err.Error()
		return ex
	case m == nil:
		return ex
	}
	ex.Found = true
	ex.Layout = m.Layout
	switch {
	case m.Product != "" && s.Product != "" && m.Product != s.Product:
		ex.Message = "別の製品の保存場所です。"
	case m.MovedTo != "":
		ex.Message = "このフォルダのデータは " + m.MovedTo + " へ移してあります。移した先のフォルダを選んでください。"
	case m.Layout != LayoutLegacy && m.Layout != LayoutV2:
		ex.Message = "保存場所の並び（" + m.Layout + "）が分かりません。"
	case m.ID == "":
		ex.Message = "保存場所の目印に識別子がありません。"
	default:
		db := PathsFor(root, m.Layout, s.DBFile).Database
		if st, err := os.Stat(db); err != nil || st.IsDir() {
			ex.Message = "データベース（" + db + "）がありません。"
		} else {
			ex.Usable = true
			ex.Message = "前に使っていた業務データ（データベース・添付ファイル・共有資料・バックアップ）があります。引き継いで使えます。"
		}
	}
	return ex
}

// Reconnect は、入れ直す前の保存場所（目印とデータベースがそろったもの）を記録して、そのまま使う（データは動かさない）。
// root は Check（Existing: true）で確かめたもの。
func (s Store) Reconnect(root string) (Location, error) {
	ex := s.Inspect(root)
	if !ex.Usable {
		msg := ex.Message
		if msg == "" {
			msg = "この製品の業務データのフォルダではありません（" + markerFile + " がありません）。"
		}
		return Location{}, errors.New(msg)
	}
	m, err := readMarker(ex.Root)
	if err != nil || m == nil {
		return Location{}, errors.New("保存場所の目印を読めません")
	}
	if err := s.writePointer(Pointer{Root: ex.Root, Layout: m.Layout, ID: m.ID, DatabaseReady: true}); err != nil {
		return Location{}, err
	}
	return Location{Paths: PathsFor(ex.Root, m.Layout, s.DBFile), Layout: m.Layout, ID: m.ID, Adopted: true}, nil
}

// UsedBytes は、置き場の中の業務データ（データベース・添付ファイル・共有資料・社内メールの添付・バックアップ）の大きさ。
func UsedBytes(p Paths) int64 {
	var n int64
	for _, x := range []string{p.Database, p.Attachments, p.SharedDocuments, p.MailAttachments, p.Backups} {
		n += treeSize(x)
	}
	return n
}

// Within は、path が base の中（同じ場所を含む）かを返す（大文字・小文字を区別しない）。
func Within(path, base string) bool { return within(path, base) }
