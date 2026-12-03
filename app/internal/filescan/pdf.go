package filescan

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// pdfActive は、PDF の中にあれば断る名前と、その説明（開くと動く仕掛け・ほかのファイルを開く仕掛け・埋め込まれたファイル）。
var pdfActive = map[string]string{
	"javascript":    "JavaScript（開くと動くプログラム）",
	"js":            "JavaScript（開くと動くプログラム）",
	"launch":        "ほかのプログラムやファイルを開く仕掛け（Launch）",
	"embeddedfile":  "埋め込まれたファイル（EmbeddedFile）",
	"embeddedfiles": "埋め込まれたファイル（EmbeddedFiles）",
	"richmedia":     "動画などを動かす部品（RichMedia）",
	"xfa":           "動くフォーム（XFA）",
	"submitform":    "入力した内容を外へ送る仕掛け（SubmitForm）",
	"importdata":    "外のデータを読み込む仕掛け（ImportData）",
	"gotoe":         "埋め込まれたファイルを開く仕掛け（GoToE）",
	"gotor":         "ほかのファイルを開く仕掛け（GoToR）",
}

// pdfMaxObjStm は、確かめる圧縮の入れ物（ObjStm）の数の上限。
const pdfMaxObjStm = 10000

// pdfNames は、PDF の中の名前（/JavaScript など）を 1 バイトずつ読んで見つける。#xx の書き方（/J#61vaScript）も戻して比べる。
// 区切りをまたぐ名前も見落とさないよう、読んだところまでの状態を持つ。
type pdfNames struct {
	pos    int64
	in     bool
	start  int64
	buf    []byte
	hex    int
	hexVal byte
	over   bool

	found     string
	encrypted bool
	objStms   []int64
	tooMany   bool
}

func (s *pdfNames) Write(p []byte) (int, error) {
	for i, b := range p {
		s.feed(b, s.pos+int64(i))
	}
	s.pos += int64(len(p))
	return len(p), nil
}

// pdfRegular は、名前に使える文字か（空白・区切りの文字でないか）。
func pdfRegular(b byte) bool {
	switch b {
	case 0, '\t', '\n', '\f', '\r', ' ', '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return false
	}
	return true
}

func unhex(b byte) (byte, bool) {
	switch {
	case '0' <= b && b <= '9':
		return b - '0', true
	case 'a' <= b && b <= 'f':
		return b - 'a' + 10, true
	case 'A' <= b && b <= 'F':
		return b - 'A' + 10, true
	}
	return 0, false
}

func (s *pdfNames) feed(b byte, at int64) {
	if s.in {
		if s.hex > 0 {
			if v, ok := unhex(b); ok {
				if s.hex == 1 {
					s.hexVal, s.hex = v<<4, 2
				} else {
					s.add(s.hexVal | v)
					s.hex = 0
				}
				return
			}
			s.hex = 0
		}
		if pdfRegular(b) {
			if b == '#' {
				s.hex = 1
			} else {
				s.add(b)
			}
			return
		}
		s.end()
	}
	if b == '/' {
		s.in, s.start, s.buf, s.over, s.hex = true, at, s.buf[:0], false, 0
	}
}

func (s *pdfNames) add(b byte) {
	if len(s.buf) >= 127 {
		s.over = true
		return
	}
	if 'A' <= b && b <= 'Z' {
		b += 'a' - 'A'
	}
	s.buf = append(s.buf, b)
}

func (s *pdfNames) end() {
	s.in = false
	if s.over {
		return
	}
	name := string(s.buf)
	if label, ok := pdfActive[name]; ok && s.found == "" {
		s.found = label
	}
	switch name {
	case "encrypt":
		s.encrypted = true
	case "objstm":
		if len(s.objStms) < pdfMaxObjStm {
			s.objStms = append(s.objStms, s.start)
		} else {
			s.tooMany = true
		}
	}
}

// finish は、ファイルの終わりで終わる名前を終える。
func (s *pdfNames) finish() {
	if s.in {
		s.end()
	}
}

func (s *pdfNames) activeErr() error {
	if s.found != "" {
		return fmt.Errorf("%w（PDF の中に %s が入っています）", ErrActiveContent, s.found)
	}
	return nil
}

func uninspectablePDF(detail string) error {
	return fmt.Errorf("%w（PDF の中に、%s）", ErrUninspectable, detail)
}

// pdf は、PDF の印（偽装 PDF でないか）と、開くと動く仕掛け（JavaScript・Launch など）・暗号化を確かめる。
// 名前は、ファイル全体と、圧縮された入れ物（ObjStm）を展開した中の両方で探す。
func (in *inspection) pdf(ra io.ReaderAt, size int64, head []byte, mismatch func(string) error) error {
	idx := bytes.Index(head, []byte("%PDF-"))
	if idx < 0 {
		return mismatch("PDF の印がありません")
	}
	if pre := bytes.ToLower(head[:idx]); bytes.ContainsAny(pre, "<>") || bytes.Contains(pre, []byte("script")) {
		return mismatch("PDF の印の前に、HTML などが入っています")
	}
	s := &pdfNames{}
	if _, err := io.Copy(s, io.NewSectionReader(ra, 0, size)); err != nil {
		return err
	}
	s.finish()
	if err := s.activeErr(); err != nil {
		return err
	}
	if s.encrypted {
		return fmt.Errorf("%w（暗号化された PDF です。パスワードや、印刷・コピーの制限が付いたものは、中を確かめられません）。"+
			"制限を外して保存し直してから登録してください", ErrEncrypted)
	}
	if s.tooMany {
		return uninspectablePDF("圧縮された部分が多すぎます")
	}
	budget := min(in.lim.MaxPDFInflate, in.left)
	for _, pos := range s.objStms {
		n, err := pdfObjStm(ra, size, pos, budget)
		budget -= n
		in.left -= n
		if err != nil {
			return err
		}
	}
	return nil
}

var (
	pdfFilterRe = regexp.MustCompile(`/Filter\s*(?:\[\s*((?:/[^\s/\[\]<>()]+\s*)*)\]|(/[^\s/\[\]<>()]+))`)
	pdfLengthRe = regexp.MustCompile(`/Length\s+(\d+)(\s+\d+\s+R)?`)
)

// decodePDFHex は、名前の #xx の書き方を戻す（/Fl#61teDecode → /FlateDecode）。
func decodePDFHex(b []byte) []byte {
	if bytes.IndexByte(b, '#') < 0 {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] == '#' && i+2 < len(b) {
			if h, ok := unhex(b[i+1]); ok {
				if l, ok := unhex(b[i+2]); ok {
					out = append(out, h<<4|l)
					i += 2
					continue
				}
			}
		}
		out = append(out, b[i])
	}
	return out
}

// pdfFilters は、入れ物の辞書の /Filter（圧縮の方式）を小文字で返す。読めない書き方なら「?」を返す。
func pdfFilters(dict []byte) []string {
	m := pdfFilterRe.FindSubmatch(dict)
	if m == nil {
		if bytes.Contains(dict, []byte("/Filter")) {
			return []string{"?"}
		}
		return nil
	}
	raw := string(m[1])
	if m[2] != nil {
		raw = string(m[2])
	}
	var out []string
	for _, f := range strings.Fields(strings.ReplaceAll(raw, "/", " /")) {
		out = append(out, strings.ToLower(strings.TrimPrefix(f, "/")))
	}
	return out
}

// pdfObjStm は、名前 /ObjStm がある位置 pos の入れ物（ほかのオブジェクトをまとめて圧縮したもの）を展開して、中の名前を確かめる。
// 展開した大きさを返す。確かめられない圧縮の方式・壊れた圧縮は、中を確かめられないため断る。
func pdfObjStm(ra io.ReaderAt, size, pos, budget int64) (int64, error) {
	const win = 8 << 10
	from := max(pos-win, 0)
	buf := make([]byte, min(size, pos+win)-from)
	if _, err := ra.ReadAt(buf, from); err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	rel := int(pos - from)
	dictStart := 0
	if i := bytes.LastIndex(buf[:rel], []byte("obj")); i >= 0 {
		dictStart = i + 3
	}
	k := bytes.Index(buf[rel:], []byte("stream"))
	if k < 0 {
		return 0, uninspectablePDF("読めない圧縮の部分があります")
	}
	kw := rel + k
	dict := decodePDFHex(buf[dictStart:kw])
	dataStart := kw + len("stream")
	if dataStart < len(buf) && buf[dataStart] == '\r' {
		dataStart++
	}
	if dataStart < len(buf) && buf[dataStart] == '\n' {
		dataStart++
	}
	abs := from + int64(dataStart)
	filters := pdfFilters(dict)
	switch {
	case len(filters) == 0:
		// 圧縮していない入れ物（中の名前は、ファイル全体の確かめで見ている）
		return 0, nil
	case len(filters) == 1 && (filters[0] == "flatedecode" || filters[0] == "fl"):
	default:
		return 0, uninspectablePDF("確かめられない方式で圧縮された部分があります")
	}
	length := size - abs
	if m := pdfLengthRe.FindSubmatch(dict); m != nil && len(m[2]) == 0 {
		if n, err := strconv.ParseInt(string(m[1]), 10, 64); err == nil && n >= 0 && n <= size-abs {
			length = n
		}
	}
	zr, err := zlib.NewReader(io.NewSectionReader(ra, abs, length))
	if err != nil {
		return 0, uninspectablePDF("壊れた圧縮の部分があります")
	}
	defer func() { _ = zr.Close() }()
	s := &pdfNames{}
	n, err := io.Copy(s, io.LimitReader(zr, budget+1))
	s.finish()
	if n > budget {
		return n, fmt.Errorf("%w（PDF の中の圧縮された部分が、展開すると大きすぎます）", ErrArchive)
	}
	if err := s.activeErr(); err != nil {
		return n, err
	}
	// 検査の合計（Adler-32）の食い違いは、中身はすべて読めているため断らない。途中で壊れているものは断る
	if err != nil && !errors.Is(err, zlib.ErrChecksum) {
		return n, uninspectablePDF("壊れた圧縮の部分があります")
	}
	return n, nil
}
