// Package datalocation は、業務データの保存場所（データの置き場）を決め、確かめ、移す。
//
//   - 置き場の場所は、置き場とは別の決まった場所（%ProgramData%\Gyomu\storage.json。技術の識別子の場所で、製品名が変わっても動かない）に記録する
//   - 置き場には目印（data-location.json）を置き、記録の ID と目印の ID が合うときだけ使う。ドライブの文字が変わった・別のフォルダを指した・
//     置き場が消えたときは、空の DB を勝手に作らず、「データの保存場所が見つかりません」と止める
//   - 新しい置き場の並びは database・attachments・shared-documents・backups（前の版の置き場は data\gyomu.db などのまま使い、移すときに並べ直す）
//   - 置き場にできないのは、OneDrive の中・ネットワークドライブ・共有フォルダ・USB のドライブ・一時フォルダ・Windows のシステムのフォルダ。
//     決める前に、書き込み・空き容量・ファイルシステム（NTFS・ReFS）を確かめる（check.go）
//   - 置き場を移すときは、確かめる → アプリを止める（次の起動の、DB を開く前に行う）→ 写す → 件数と SHA-256 で確かめる →
//     記録を切り替える → 新しい置き場で開けるか確かめる → どこかで失敗したら元の置き場のまま（写したものは片付ける）（move.go）
package datalocation

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// 置き場の中の並び。
const (
	// LayoutLegacy は前の版の並び（<root>\data\gyomu.db・<root>\data\attachments・<root>\backups）
	LayoutLegacy = "legacy"
	// LayoutV2 は新しい並び（<root>\database\gyomu.db・<root>\attachments・<root>\shared-documents・<root>\backups）
	LayoutV2 = "v2"
)

const (
	pointerFile = "storage.json"
	// pointerText は、インストーラ（アンインストールのときの案内）と人が読むための、置き場の場所だけの文字のファイル
	pointerText = "data-location.txt"
	markerFile  = "data-location.json"
	movePending = "move-pending.json"
	moveResult  = "move-result.json"
	moveLast    = "move-last.json"
)

// Paths は、置き場の中の場所。
type Paths struct {
	Root            string `json:"root"`
	Database        string `json:"database"`
	Attachments     string `json:"attachments"`
	SharedDocuments string `json:"shared_documents"`
	// MailAttachments は社内メールの添付（config.Config.MailAttachmentDir と同じ場所）
	MailAttachments string `json:"mail_attachments"`
	Backups         string `json:"backups"`
}

// PathsFor は、置き場と並びから中の場所を求める。dbFile は DB のファイル名。
func PathsFor(root, layout, dbFile string) Paths {
	if layout == LayoutLegacy {
		return Paths{Root: root, Database: filepath.Join(root, "data", dbFile), Attachments: filepath.Join(root, "data", "attachments"),
			SharedDocuments: filepath.Join(root, "data", "shared-documents"), MailAttachments: filepath.Join(root, "data", "mail-attachments"),
			Backups: filepath.Join(root, "backups")}
	}
	return Paths{Root: root, Database: filepath.Join(root, "database", dbFile), Attachments: filepath.Join(root, "attachments"),
		SharedDocuments: filepath.Join(root, "shared-documents"), MailAttachments: filepath.Join(root, "mail-attachments"),
		Backups: filepath.Join(root, "backups")}
}

// Pointer は、置き場の記録（storage.json）。
type Pointer struct {
	Version int    `json:"version"`
	Root    string `json:"root"`
	Layout  string `json:"layout"`
	ID      string `json:"id"`
	// DatabaseReady は、この置き場に DB を作り終えたこと（作り終える前に止まったときだけ、DB が無くても続けられる）
	DatabaseReady bool   `json:"database_ready"`
	UpdatedAt     string `json:"updated_at"`
}

// Marker は、置き場の目印（data-location.json）。
type Marker struct {
	Version   int    `json:"version"`
	ID        string `json:"id"`
	Product   string `json:"product"`
	Layout    string `json:"layout"`
	CreatedAt string `json:"created_at"`
	// MovedTo は、この置き場から移したあとの新しい置き場（ここはもう使わない）
	MovedTo string `json:"moved_to,omitempty"`
}

// Location は、決まった置き場。
type Location struct {
	Paths
	Layout string `json:"layout"`
	ID     string `json:"id"`
	// Adopted は、前の版の置き場を、この起動で記録して使い始めたこと
	Adopted bool `json:"adopted"`
	// Fresh は、はじめて決めた置き場で、まだ DB を作っていないこと
	Fresh bool `json:"fresh"`
}

var (
	// ErrMissing は、記録した置き場が見つからない・使えないこと（空の DB を作らずに止める）。
	ErrMissing = errors.New("データの保存場所が見つかりません")
	// ErrNotChosen は、はじめての起動で、まだ置き場を決めていないこと。
	ErrNotChosen = errors.New("業務データの保存場所がまだ決まっていません")
)

// MissingError は、置き場が見つからない理由。
type MissingError struct {
	Root   string
	Reason string
}

func (e *MissingError) Error() string {
	return fmt.Sprintf("データの保存場所が見つかりません（%s）。%s", e.Root, e.Reason)
}

// Is は errors.Is(err, ErrMissing) を満たす。
func (e *MissingError) Is(target error) bool { return target == ErrMissing }

// Store は、置き場の記録を持つ場所（置き場とは別。製品名が変わっても動かない、技術の識別子の場所）。
type Store struct {
	// ControlDir は記録を置くフォルダ（例: %ProgramData%\Gyomu）
	ControlDir string
	// DBFile は DB のファイル名
	DBFile string
	// Product は目印に書く製品の技術の識別子
	Product string
	Now     func() time.Time
	// Secure は、作ったフォルダの権限を絞る（親の権限を引き継がない。SYSTEM・Administrators はフル・アプリを動かす利用者は変更・
	// Users には与えない）。nil なら何もしない。できなくても止めない（呼んだ側でログに残す）
	Secure func(dir string)
}

// secure は、Secure があれば、フォルダの権限を絞る。
func (s Store) secure(dir string) {
	if s.Secure != nil {
		s.Secure(dir)
	}
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s Store) ts() string { return s.now().UTC().Format(time.RFC3339) }

// PointerPath は記録のファイルの場所。
func (s Store) PointerPath() string { return filepath.Join(s.ControlDir, pointerFile) }

// ReadPointer は記録を読む（無ければ nil）。
func (s Store) ReadPointer() (*Pointer, error) {
	var p Pointer
	ok, err := readJSON(s.PointerPath(), &p)
	if err != nil || !ok {
		return nil, err
	}
	if p.Root == "" || (p.Layout != LayoutLegacy && p.Layout != LayoutV2) || p.ID == "" {
		return nil, fmt.Errorf("保存場所の記録（%s）の中身が正しくありません", s.PointerPath())
	}
	return &p, nil
}

// writePointer は記録を書く（書きかけのファイルを残さない）。インストーラのための文字のファイルも書く。
func (s Store) writePointer(p Pointer) error {
	p.Version = 1
	p.UpdatedAt = s.ts()
	if err := os.MkdirAll(s.ControlDir, 0o700); err != nil {
		return fmt.Errorf("保存場所の記録の置き場（%s）を作れません: %w", s.ControlDir, err)
	}
	s.secure(s.ControlDir)
	if err := writeJSONAtomic(s.PointerPath(), p); err != nil {
		return fmt.Errorf("保存場所の記録を書けません: %w", err)
	}
	// UTF-8（BOM つき）の 1 行（インストーラのアンインストールの案内が読む）
	_ = os.WriteFile(filepath.Join(s.ControlDir, pointerText), append([]byte("\xEF\xBB\xBF"), []byte(p.Root+"\r\n")...), 0o600)
	return nil
}

func readMarker(root string) (*Marker, error) {
	var m Marker
	ok, err := readJSON(filepath.Join(root, markerFile), &m)
	if err != nil || !ok {
		return nil, err
	}
	return &m, nil
}

func writeMarker(root string, m Marker) error {
	m.Version = 1
	return writeJSONAtomic(filepath.Join(root, markerFile), m)
}

// Resolve は、記録から置き場を決めて確かめる。legacyRoot は前の版の置き場（%ProgramData%\Gyomu）。
//   - 記録がある: 置き場・目印・DB（作り終えたあと）があれば使う。どれか無ければ ErrMissing（空の DB を作らない）
//   - 記録が無く、前の版の置き場に DB がある: その置き場を記録して使い始める（前の版からの更新。並びはそのまま）
//   - どちらも無い: ErrNotChosen（はじめての起動。保存場所を選んでもらう）
func (s Store) Resolve(legacyRoot string) (Location, error) {
	p, err := s.ReadPointer()
	if err != nil {
		return Location{}, fmt.Errorf("データの保存場所の記録を読めません: %w", err)
	}
	if p != nil {
		return s.verify(*p)
	}
	legacy := PathsFor(legacyRoot, LayoutLegacy, s.DBFile)
	if st, err := os.Stat(legacy.Database); err == nil && !st.IsDir() {
		return s.adopt(legacyRoot)
	}
	return Location{}, ErrNotChosen
}

// verify は、記録した置き場が使えるかを確かめる。
func (s Store) verify(p Pointer) (Location, error) {
	loc := Location{Paths: PathsFor(p.Root, p.Layout, s.DBFile), Layout: p.Layout, ID: p.ID, Fresh: !p.DatabaseReady}
	if st, err := os.Stat(p.Root); err != nil || !st.IsDir() {
		return loc, &MissingError{Root: p.Root, Reason: "保存場所のフォルダがありません（ドライブが外れている・名前が変わった・消えた可能性があります）。"}
	}
	m, err := readMarker(p.Root)
	switch {
	case err != nil:
		return loc, &MissingError{Root: p.Root, Reason: "保存場所の目印（" + markerFile + "）を読めません: " + err.Error()}
	case m == nil:
		return loc, &MissingError{Root: p.Root, Reason: "保存場所の目印（" + markerFile + "）がありません。別のフォルダを指している可能性があります。"}
	case m.ID != p.ID:
		return loc, &MissingError{Root: p.Root, Reason: "保存場所の目印が記録と合いません（別の置き場です）。"}
	case m.MovedTo != "":
		return loc, &MissingError{Root: p.Root, Reason: "この置き場は " + m.MovedTo + " へ移しました（記録が古いままです）。"}
	}
	if p.DatabaseReady {
		if st, err := os.Stat(loc.Database); err != nil || st.IsDir() {
			return loc, &MissingError{Root: p.Root, Reason: "データベース（" + loc.Database + "）がありません。"}
		}
	}
	return loc, nil
}

// adopt は、前の版の置き場を記録して使い始める（目印を置く。データは動かさない）。
func (s Store) adopt(root string) (Location, error) {
	m, err := readMarker(root)
	if err != nil {
		return Location{}, err
	}
	if m == nil {
		m = &Marker{ID: newID(), Product: s.Product, Layout: LayoutLegacy, CreatedAt: s.ts()}
		if err := writeMarker(root, *m); err != nil {
			return Location{}, fmt.Errorf("前の版の保存場所に目印を置けません: %w", err)
		}
	}
	if err := s.writePointer(Pointer{Root: root, Layout: LayoutLegacy, ID: m.ID, DatabaseReady: true}); err != nil {
		return Location{}, err
	}
	return Location{Paths: PathsFor(root, LayoutLegacy, s.DBFile), Layout: LayoutLegacy, ID: m.ID, Adopted: true}, nil
}

// Initialize は、はじめての起動で選んだ置き場を作る（新しい並びのフォルダ・目印・記録）。root は Check で確かめたもの。
func (s Store) Initialize(root string) (Location, error) {
	root = filepath.Clean(root)
	paths := PathsFor(root, LayoutV2, s.DBFile)
	for _, d := range []string{filepath.Dir(paths.Database), paths.Attachments, paths.SharedDocuments, paths.MailAttachments, paths.Backups} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return Location{}, fmt.Errorf("保存場所のフォルダ（%s）を作れません: %w", d, err)
		}
	}
	// 作ったばかりの保存場所の権限を絞る（中のフォルダ・ファイルは、この権限を引き継ぐ）
	s.secure(root)
	m := Marker{ID: newID(), Product: s.Product, Layout: LayoutV2, CreatedAt: s.ts()}
	if err := writeMarker(root, m); err != nil {
		return Location{}, fmt.Errorf("保存場所に目印を置けません: %w", err)
	}
	if err := s.writePointer(Pointer{Root: root, Layout: LayoutV2, ID: m.ID}); err != nil {
		return Location{}, err
	}
	return Location{Paths: paths, Layout: LayoutV2, ID: m.ID, Fresh: true}, nil
}

// MarkDatabaseReady は、置き場に DB を作り終えたことを記録する（次の起動から、DB が無ければ止める）。
func (s Store) MarkDatabaseReady() error {
	p, err := s.ReadPointer()
	if err != nil || p == nil || p.DatabaseReady {
		return err
	}
	p.DatabaseReady = true
	return s.writePointer(*p)
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("乱数を作れません: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func readJSON(path string, v any) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return false, fmt.Errorf("%s を読めません: %w", path, err)
	}
	return true, nil
}

// writeJSONAtomic は、一時ファイルに書いて確かめてから置き換える（書きかけのファイルを残さない）。
func writeJSONAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp-" + newID()[:8]
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmp)
		return errors.Join(werr, serr, cerr)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
