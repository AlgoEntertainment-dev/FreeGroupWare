package filescan

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode"
)

// zipEntry は、ZIP の中のファイル 1 つ。
type zipEntry struct {
	file *zip.File
	// name は元の名前（「\」は「/」にしたもの）、lower はその小文字
	name, lower string
	// base は最後の部分、ext はその拡張子（小文字）
	base, ext string
}

// zipBomb は、展開すると大きすぎる（ZIP bomb の疑い）ときのエラー。
func zipBomb(detail string) error {
	return fmt.Errorf("%w（%s）。展開すると大きくなりすぎるファイル（ZIP bomb）の疑いがあります", ErrArchive, detail)
}

func brokenEntry(e zipEntry) error {
	return fmt.Errorf("%w（中のファイル「%s」が壊れています）", ErrArchive, DisplayName(e.base))
}

// walkZip は、ZIP の中を確かめながら 1 つずつ展開する。数・名前（外の場所を指すもの）・暗号化・圧縮の方式・
// 展開後の大きさ（見出しの大きさと、実際に展開した大きさ）・圧縮率を確かめ、pick が返した大きさまでの中身を visit に渡す。
// pick が 0 を返したファイルも、大きさを確かめるために展開して捨てる（visit には nil を渡す）。
func (in *inspection) walkZip(zr *zip.Reader, pick func(e zipEntry) (int64, error), visit func(e zipEntry, data []byte) error) error {
	if len(zr.File) > in.lim.MaxEntries {
		return zipBomb(fmt.Sprintf("中のファイルが %d 個あります。%d 個までにしてください", len(zr.File), in.lim.MaxEntries))
	}
	var declared uint64
	for _, zf := range zr.File {
		declared += zf.UncompressedSize64
		if declared < zf.UncompressedSize64 || declared > uint64(max(in.left, 0)) {
			return zipBomb("展開したあとの大きさの合計が上限を超えます")
		}
	}
	for _, zf := range zr.File {
		e := zipEntry{file: zf, name: strings.ReplaceAll(zf.Name, "\\", "/")}
		e.lower = strings.ToLower(e.name)
		e.base = path.Base(strings.TrimSuffix(e.name, "/"))
		e.ext = path.Ext(strings.ToLower(e.base))
		if err := checkEntryName(e.name); err != nil {
			return err
		}
		if zf.Flags&0x1 != 0 || zf.Flags&0x40 != 0 || zf.Method == 99 {
			return fmt.Errorf("%w（パスワード付きの圧縮ファイルです）。パスワードを外して圧縮し直してから登録してください", ErrEncrypted)
		}
		mode := zf.Mode()
		if mode&(^mode.Perm()&^0x80000000) != 0 && !mode.IsDir() {
			return fmt.Errorf("%w（中に、ふつうのファイルではないもの（シンボリックリンクなど）「%s」があります）", ErrArchive, DisplayName(e.base))
		}
		if strings.HasSuffix(e.name, "/") || mode.IsDir() {
			if zf.UncompressedSize64 > 0 {
				return brokenEntry(e)
			}
			continue
		}
		if zf.Method != zip.Store && zf.Method != zip.Deflate {
			return fmt.Errorf("%w（中のファイル「%s」が、確かめられない方式で圧縮されています）", ErrArchive, DisplayName(e.base))
		}
		if zf.UncompressedSize64 > uint64(in.lim.RatioGrace) &&
			(zf.CompressedSize64 == 0 || zf.UncompressedSize64/zf.CompressedSize64 > uint64(in.lim.MaxRatio)) {
			return zipBomb(fmt.Sprintf("中のファイル「%s」の圧縮率が高すぎます", DisplayName(e.base)))
		}
		var keep int64
		if pick != nil {
			k, err := pick(e)
			if err != nil {
				return err
			}
			keep = k
		}
		if keep > 0 && zf.UncompressedSize64 > uint64(keep) {
			return fmt.Errorf("%w（中のファイル「%s」が大きすぎて、中を確かめられません）", ErrArchive, DisplayName(e.base))
		}
		data, err := in.readEntry(e, keep > 0)
		if err != nil {
			return err
		}
		if visit != nil {
			if err := visit(e, data); err != nil {
				return err
			}
		}
	}
	return nil
}

// readEntry は、中のファイルを展開する（見出しの大きさより長く展開されるもの・壊れたものは断る）。展開した大きさを残りから引く。
func (in *inspection) readEntry(e zipEntry, keep bool) ([]byte, error) {
	size := int64(e.file.UncompressedSize64)
	if size > in.left {
		return nil, zipBomb("展開したあとの大きさの合計が上限を超えます")
	}
	rc, err := e.file.Open()
	if err != nil {
		return nil, brokenEntry(e)
	}
	defer func() { _ = rc.Close() }()
	var buf *bytes.Buffer
	var w io.Writer = io.Discard
	if keep {
		buf = bytes.NewBuffer(make([]byte, 0, size))
		w = buf
	}
	n, err := io.Copy(w, io.LimitReader(rc, size+1))
	in.left -= n
	if n > size || errors.Is(err, zip.ErrFormat) {
		return nil, zipBomb(fmt.Sprintf("中のファイル「%s」が、見出しに書かれた大きさより大きく展開されます", DisplayName(e.base)))
	}
	if err != nil {
		return nil, brokenEntry(e)
	}
	if buf == nil {
		return nil, nil
	}
	return buf.Bytes(), nil
}

// checkEntryName は、中のファイルの名前が、取り出したときに外の場所を指さないか（../・ドライブ名・先頭の /）と、
// 見えない書式の文字を含まないかを確かめる。
func checkEntryName(name string) error {
	outside := func() error {
		return fmt.Errorf("%w（中のファイル名「%s」が、取り出す場所の外を指しています）", ErrArchive, DisplayName(name))
	}
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, ":") {
		return outside()
	}
	for _, seg := range strings.Split(name, "/") {
		s := strings.TrimRight(seg, " ")
		if len(s) >= 2 && strings.Trim(s, ".") == "" {
			return outside()
		}
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || unicode.Is(unicode.Cf, r) {
			return fmt.Errorf("%w（中のファイル名に、見えない書式の文字などが入っています）", ErrArchive)
		}
	}
	return nil
}

// legacyInner は、圧縮ファイルの中にあったら断る、中を確かめられない古い Office の形式（.xls・.doc は中を確かめる）。
var legacyInner = setOf(".xlt", ".xla", ".dot", ".ppt", ".pot", ".pps", ".rtf")

// zipArchive は、圧縮ファイル（ZIP）の中を確かめる。取り出して開くと動くもの・二重の拡張子・中を確かめられない古い Office は断り、
// 中を確かめられる形式（PDF・Office・画像・CSV・入れ子の ZIP など）は、入れ子として同じ決まりで確かめる。
func (in *inspection) zipArchive(ra io.ReaderAt, size int64, depth int, mismatch func(string) error) error {
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return mismatch("ZIP として開けません。ファイルが壊れているか、別の形式です")
	}
	return in.walkZip(zr, func(e zipEntry) (int64, error) {
		switch {
		case innerDangerous(e.ext):
			return 0, fmt.Errorf("%w（圧縮ファイルの中に「%s」があります）", ErrDangerous, DisplayName(e.base))
		case hiddenExt(strings.ToLower(e.base)) != "":
			return 0, fmt.Errorf("%w（圧縮ファイルの中の「%s」は、拡張子が 2 つ重なった名前です）", ErrDangerous, DisplayName(e.base))
		case legacyInner[e.ext]:
			return 0, fmt.Errorf("%w（圧縮ファイルの中に、マクロを入れられる古い形式のファイル「%s」があります）", ErrFormatNotAllowed, DisplayName(e.base))
		}
		if _, ok := formatByExt(e.ext); ok {
			if depth+1 > in.lim.MaxDepth {
				return 0, fmt.Errorf("%w（圧縮ファイルの入れ子が深すぎます）", ErrArchive)
			}
			return in.lim.MaxNested, nil
		}
		return 0, nil
	}, func(e zipEntry, data []byte) error {
		f, ok := formatByExt(e.ext)
		if !ok || data == nil {
			return nil
		}
		if err := in.content(f, bytes.NewReader(data), int64(len(data)), depth+1); err != nil {
			return fmt.Errorf("圧縮ファイルの中の「%s」: %w", DisplayName(e.base), err)
		}
		return nil
	})
}

// ooxmlMain は、Office の形式ごとに必ずある中のファイル。
var ooxmlMain = map[string]string{"xlsx": "xl/workbook.xml", "docx": "word/document.xml", "pptx": "ppt/presentation.xml"}

// ooxml は、Office の新しい形式（ZIP）の中を確かめる。マクロ（vbaProject.bin・マクロのシート）・ActiveX・埋め込まれたプログラム・
// 開いたときに外のファイルを読み込む設定（外のテンプレート・OLE の部品など）を含むものは断る。
// 埋め込まれた OLE の部品・Office・PDF なども、入れ子として確かめる。
func (in *inspection) ooxml(ra io.ReaderAt, size int64, f Format, depth int, mismatch func(string) error) error {
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return mismatch("開けません。ファイルが壊れているか、別の形式です")
	}
	var types []byte
	hasMain := false
	err = in.walkZip(zr, func(e zipEntry) (int64, error) {
		n := e.lower
		switch {
		case n == "[content_types].xml":
			return 1 << 20, nil
		case strings.HasSuffix(n, "vbaproject.bin") || strings.Contains(n, "/macrosheets/") || strings.HasSuffix(n, "vbadata.xml") ||
			strings.Contains(n, "/dialogsheets/"):
			return 0, fmt.Errorf("%w（マクロが入っています）。マクロを消した形式で保存し直してから登録してください", ErrMacro)
		case strings.Contains(n, "/activex/"):
			return 0, fmt.Errorf("%w（ActiveX の部品が入っています）", ErrMacro)
		case execExts[e.ext]:
			return 0, fmt.Errorf("%w（Office の中に「%s」が埋め込まれています）", ErrDangerous, DisplayName(e.base))
		case macroExts[e.ext]:
			return 0, fmt.Errorf("%w（Office の中に、マクロ付きのファイル「%s」が埋め込まれています）", ErrMacro, DisplayName(e.base))
		case e.ext == ".rels":
			return 4 << 20, nil
		}
		if strings.Contains(n, "embeddings/") {
			if _, ok := formatByExt(e.ext); ok || e.ext == ".bin" {
				if depth+1 > in.lim.MaxDepth {
					return 0, fmt.Errorf("%w（埋め込みの入れ子が深すぎます）", ErrArchive)
				}
				return in.lim.MaxNested, nil
			}
			if legacyInner[e.ext] {
				return 0, fmt.Errorf("%w（Office の中に、マクロを入れられる古い形式のファイル「%s」が埋め込まれています）", ErrFormatNotAllowed, DisplayName(e.base))
			}
		}
		return 0, nil
	}, func(e zipEntry, data []byte) error {
		switch {
		case e.lower == "[content_types].xml":
			types = data
		case e.lower == ooxmlMain[f.Key]:
			hasMain = true
		case e.ext == ".rels":
			return checkRels(data)
		case data != nil && strings.Contains(e.lower, "embeddings/"):
			return in.embedded(e, data, depth)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if types == nil || !hasMain {
		return mismatch(f.Label + " の中の構成がありません")
	}
	decl := bytes.ToLower(types)
	if bytes.Contains(decl, []byte("macroenabled")) || bytes.Contains(decl, []byte("vbaproject")) || bytes.Contains(decl, []byte("macrosheet")) {
		return fmt.Errorf("%w（マクロ付きの形式として作られています）", ErrMacro)
	}
	return nil
}

// embedded は、Office の中に埋め込まれた部品（OLE の部品・Office・PDF など）を確かめる。
func (in *inspection) embedded(e zipEntry, data []byte, depth int) error {
	wrap := func(err error) error {
		return fmt.Errorf("Office の中に埋め込まれた「%s」: %w", DisplayName(e.base), err)
	}
	if e.ext == ".bin" {
		if !isCFB(data) {
			return nil
		}
		c, err := openCFB(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return wrap(fmt.Errorf("%w（埋め込まれた部品が壊れています）", ErrFormatMismatch))
		}
		if err := c.checkCommon(); err != nil {
			return wrap(err)
		}
		return nil
	}
	f, ok := formatByExt(e.ext)
	if !ok {
		return nil
	}
	if err := in.content(f, bytes.NewReader(data), int64(len(data)), depth+1); err != nil {
		return wrap(err)
	}
	return nil
}

// autoLoadRels は、開いたときに外の場所から自動で読み込む関係（外のテンプレート・OLE の部品・フレームなど）。
var autoLoadRels = setOf("attachedtemplate", "oleobject", "frame", "subdocument", "package", "control")

// checkRels は、Office の中の関係の定義（*.rels）に、開いたときに外の場所のファイルを読み込む設定が無いかを確かめる。
// 外のテンプレート・OLE の部品は、Word の脆弱性（Follina など）で使われた手口。ふつうのリンク（押したときだけ開く）は許す。
func checkRels(data []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w（Office の中の構成（関係の定義）が壊れています）", ErrFormatMismatch)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Relationship" {
			continue
		}
		var typ, target, mode string
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "Type":
				typ = a.Value
			case "Target":
				target = a.Value
			case "TargetMode":
				mode = a.Value
			}
		}
		if !strings.EqualFold(strings.TrimSpace(mode), "External") {
			continue
		}
		kind := strings.ToLower(typ[strings.LastIndex(typ, "/")+1:])
		if autoLoadRels[kind] {
			return fmt.Errorf("%w（開いたときに、外の場所のファイルを読み込む設定（%s）が入っています）", ErrActiveContent, kind)
		}
		if kind == "image" && !isWebURL(target) {
			return fmt.Errorf("%w（開いたときに、外の場所の画像を読み込む設定が入っています）", ErrActiveContent)
		}
	}
}

func isWebURL(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://")
}
