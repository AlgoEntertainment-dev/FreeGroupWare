package filescan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

// Limits は、圧縮ファイル（Office の新しい形式を含む）と PDF の中を確かめるときの上限（ZIP bomb などで止まらないように）。
type Limits struct {
	// MaxEntries は、圧縮ファイルの中のファイルの数の上限
	MaxEntries int
	// MaxTotal は、展開したあとの大きさの合計の上限（入れ子の中も合わせて数える）
	MaxTotal int64
	// MaxRatio は、圧縮率（展開後÷圧縮後）の上限。展開後が RatioGrace 以下の小さな部品には当てない
	MaxRatio   int64
	RatioGrace int64
	// MaxDepth は、入れ子の深さの上限（外のファイルが 1。中に入った圧縮ファイル・埋め込まれた Office が 2）
	MaxDepth int
	// MaxNested は、中を確かめるために読む、入れ子のファイル 1 つの大きさの上限
	MaxNested int64
	// MaxPDFInflate は、PDF の中の圧縮された入れ物（ObjStm）を展開する大きさの上限
	MaxPDFInflate int64
}

// DefaultLimits は既定の上限。
var DefaultLimits = Limits{MaxEntries: 10000, MaxTotal: 1 << 30, MaxRatio: 100, RatioGrace: 1 << 20, MaxDepth: 3,
	MaxNested: 32 << 20, MaxPDFInflate: 256 << 20}

// inspection は、ファイル 1 つの確かめ（入れ子の中も合わせて、展開してよい残りの大きさを数える）。
type inspection struct {
	lim  Limits
	left int64
}

// Inspect は、拡張子と中身（先頭の印・内部の形式）を、決まり p で確かめる。受け付けられないときは理由つきのエラーを返す。
func Inspect(name string, ra io.ReaderAt, size int64, p Policy) (Format, error) {
	return InspectWith(name, ra, size, p, DefaultLimits)
}

// InspectWith は、上限 lim で Inspect を行う。
func InspectWith(name string, ra io.ReaderAt, size int64, p Policy, lim Limits) (Format, error) {
	f, err := CheckExt(name, p)
	if err != nil {
		return Format{}, err
	}
	in := &inspection{lim: lim, left: lim.MaxTotal}
	if err := in.content(f, ra, size, 1); err != nil {
		return Format{}, err
	}
	return f, nil
}

func readHead(ra io.ReaderAt, size int64, n int) ([]byte, error) {
	if size < int64(n) {
		n = int(size)
	}
	head := make([]byte, n)
	got, err := ra.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return head[:got], nil
}

// content は、形式 f として中身を確かめる（depth は入れ子の深さ。外のファイルが 1）。
func (in *inspection) content(f Format, ra io.ReaderAt, size int64, depth int) error {
	head, err := readHead(ra, size, 1024)
	if err != nil {
		return err
	}
	mismatch := func(detail string) error {
		return fmt.Errorf("%w（%s として登録しようとしましたが、%s）", ErrFormatMismatch, f.Label, detail)
	}
	switch f.Key {
	case "pdf":
		return in.pdf(ra, size, head, mismatch)
	case "png":
		if !bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")) {
			return mismatch("PNG の印がありません")
		}
	case "jpeg":
		if !bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}) {
			return mismatch("JPEG の印がありません")
		}
	case "gif":
		if !bytes.HasPrefix(head, []byte("GIF87a")) && !bytes.HasPrefix(head, []byte("GIF89a")) {
			return mismatch("GIF の印がありません")
		}
	case "webp":
		if len(head) < 12 || !bytes.Equal(head[0:4], []byte("RIFF")) || !bytes.Equal(head[8:12], []byte("WEBP")) {
			return mismatch("WebP の印がありません")
		}
	case "xlsx", "docx", "pptx":
		// パスワード付きの Office は、ZIP ではなく CFB の入れ物に暗号化した中身を入れる
		if isCFB(head) {
			return encryptedOOXML(ra, size, mismatch)
		}
		return in.ooxml(ra, size, f, depth, mismatch)
	case "zip":
		return in.zipArchive(ra, size, depth, mismatch)
	case "csv", "txt":
		return checkText(ra, size, head, f)
	case "doc", "xls":
		return in.legacyOffice(ra, size, head, f, mismatch)
	default:
		return fmt.Errorf("%w（%s）", ErrUninspectable, f.Label)
	}
	return nil
}

// dangerousText は、文字のファイルの先頭にあれば断る印（HTML・スクリプト・SVG・実行ファイルの印）。
var dangerousText = [][]byte{[]byte("<!doctype html"), []byte("<html"), []byte("<script"), []byte("<svg"), []byte("<?xml"),
	[]byte("<iframe"), []byte("#!"), []byte("mz"), []byte("\x7felf")}

// checkText は、CSV・テキストが文字のファイル（NUL を含まない）で、HTML・スクリプトではないことを確かめる。
// 文字コードは UTF-8 と Shift_JIS のどちらでもよい（どちらも NUL を含まない）。
func checkText(ra io.ReaderAt, size int64, head []byte, f Format) error {
	buf := make([]byte, 64<<10)
	for off := int64(0); off < size; off += int64(len(buf)) {
		n, err := ra.ReadAt(buf, off)
		if bytes.IndexByte(buf[:n], 0) >= 0 {
			return fmt.Errorf("%w（%s として登録しようとしましたが、文字のファイルではありません。UTF-8 か Shift_JIS で保存し直してください）",
				ErrFormatMismatch, f.Label)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	t := bytes.TrimPrefix(head, []byte("\xEF\xBB\xBF"))
	t = bytes.ToLower(bytes.TrimLeft(t, " \t\r\n"))
	for _, sig := range dangerousText {
		if bytes.HasPrefix(t, sig) {
			return fmt.Errorf("%w（%s の中身が HTML・スクリプトでした）", ErrDangerous, f.Label)
		}
	}
	return nil
}
