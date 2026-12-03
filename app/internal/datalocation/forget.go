package datalocation

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// ForgetUnused は、DB を作り終える前の保存場所（はじめての起動の「バックアップから始める」を置けなかったとき）の記録を消し、
// 置き場の中の、アプリが作った空のフォルダと目印（と ours に挙げたファイル）だけを片付ける。ほかのファイルが 1 つでもあれば、
// 置き場には触らない。次の起動は、はじめての起動の画面になる。DB を作り終えた保存場所・別の保存場所の記録は消さない。
func (s Store) ForgetUnused(root string, ours ...string) error {
	p, err := s.ReadPointer()
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	if p.DatabaseReady || !within(p.Root, root) || !within(root, p.Root) {
		return errors.New("DB を作り終えた保存場所・別の保存場所の記録は消しません")
	}
	if err := os.Remove(s.PointerPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = os.Remove(filepath.Join(s.ControlDir, pointerText))
	cleanupUnused(filepath.Clean(root), ours)
	return nil
}

// ForgetErased は、会社のデータの全消去で業務データを消し終えた保存場所の、目印と記録を消す
// （次の起動は、はじめての起動の画面になる）。記録が別の場所・別の目印を指していれば、記録は消さない（目印だけを確かめて消す）。
// 置き場のフォルダは、空になったときだけ消す（バックアップ・知らないファイルが残っていれば、そのまま）。
func (s Store) ForgetErased(root, id string) error {
	root = filepath.Clean(root)
	if m, err := readMarker(root); err != nil {
		return err
	} else if m != nil {
		if m.ID != id {
			return errors.New("目印が全消去を予約したときと違うため、片付けません")
		}
		if err := os.Remove(filepath.Join(root, markerFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	p, err := s.ReadPointer()
	if err != nil {
		return err
	}
	if p != nil && p.ID == id && within(p.Root, root) && within(root, p.Root) {
		if err := os.Remove(s.PointerPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		_ = os.Remove(filepath.Join(s.ControlDir, pointerText))
	}
	_ = os.Remove(root) // 空のときだけ消える
	return nil
}

// cleanupUnused は、置き場の中が、目印・ours のファイル・空のフォルダだけなら、それらを片付ける（空になれば置き場のフォルダも消す）。
func cleanupUnused(root string, ours []string) {
	allowed := map[string]bool{markerFile: true}
	for _, n := range ours {
		allowed[n] = true
	}
	onlyOurs := true
	var dirs, files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			onlyOurs = false
			return filepath.SkipAll
		case d.IsDir():
			dirs = append(dirs, p)
		case filepath.Dir(p) == root && allowed[d.Name()] && d.Type().IsRegular():
			files = append(files, p)
		default:
			onlyOurs = false
			return filepath.SkipAll
		}
		return nil
	})
	if !onlyOurs {
		return
	}
	for _, f := range files {
		_ = os.Remove(f)
	}
	// 深いほうから消す（中身があれば消えない）
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i])
	}
}
