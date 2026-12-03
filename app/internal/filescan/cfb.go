package filescan

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf16"
)

// CFB（Compound File Binary。古い Office・OLE の部品・パスワード付きの Office の入れ物）を読む小さな仕組み。
// 中のファイル（ストリーム）の名前と中身を読むだけで、書き込みはしない。壊れたファイルでも止まらないよう、範囲と回数を必ず確かめる。

var cfbMagic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}

const (
	cfbEndOfChain = 0xFFFFFFFE
	cfbMaxRegSect = 0xFFFFFFFA
	cfbStorage    = 1
	cfbStream     = 2
	cfbRoot       = 5
	// cfbMaxDir は、読む目次（ディレクトリ）の大きさの上限
	cfbMaxDir = 16 << 20
)

var errCFB = errors.New("CFB の構成が壊れています")

func isCFB(head []byte) bool { return bytes.HasPrefix(head, cfbMagic) }

type cfbEntry struct {
	// name は小文字にした名前（\x01Ole10Native などの印の文字も含む）
	name  string
	typ   byte
	start uint32
	size  uint64
}

type cfbFile struct {
	ra         io.ReaderAt
	size       int64
	sectorSize int64
	nSectors   uint32
	fat        []uint32
	miniFat    []uint32
	entries    []cfbEntry
	mini       []byte
	miniLoaded bool
}

func le16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }
func le64(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

// openCFB は、CFB の見出し・FAT・目次・ミニ FAT を読む。
func openCFB(ra io.ReaderAt, size int64) (*cfbFile, error) {
	if size < 512 {
		return nil, errCFB
	}
	hdr := make([]byte, 512)
	if _, err := ra.ReadAt(hdr, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, errCFB
	}
	if !bytes.Equal(hdr[:8], cfbMagic) || le16(hdr[28:]) != 0xFFFE {
		return nil, errCFB
	}
	shift := le16(hdr[30:])
	if shift != 9 && shift != 12 {
		return nil, errCFB
	}
	if le16(hdr[32:]) != 6 || le32(hdr[56:]) != 4096 {
		return nil, errCFB
	}
	c := &cfbFile{ra: ra, size: size, sectorSize: int64(1) << shift}
	// 見出しは最初の 1 区画ぶんを使う。区画 s は (s+1)×区画の大きさ の位置にある（最後の区画は切れていてもよい）
	n := (size - 1) / c.sectorSize
	if n <= 0 {
		return nil, errCFB
	}
	c.nSectors = uint32(min(n, cfbMaxRegSect))
	numFat := le32(hdr[44:])
	firstDir := le32(hdr[48:])
	firstMiniFat, numMiniFat := le32(hdr[60:]), le32(hdr[64:])
	firstDifat, numDifat := le32(hdr[68:]), le32(hdr[72:])
	if numFat == 0 || numFat > c.nSectors || numMiniFat > c.nSectors || numDifat > c.nSectors {
		return nil, errCFB
	}
	fatSects := make([]uint32, 0, numFat)
	for i := 0; i < 109 && uint32(len(fatSects)) < numFat; i++ {
		fatSects = append(fatSects, le32(hdr[76+4*i:]))
	}
	per := int(c.sectorSize/4) - 1
	next := firstDifat
	for i := uint32(0); i < numDifat && uint32(len(fatSects)) < numFat; i++ {
		buf, err := c.sector(next)
		if err != nil {
			return nil, err
		}
		for j := 0; j < per && uint32(len(fatSects)) < numFat; j++ {
			fatSects = append(fatSects, le32(buf[4*j:]))
		}
		next = le32(buf[4*per:])
	}
	if uint32(len(fatSects)) != numFat {
		return nil, errCFB
	}
	c.fat = make([]uint32, 0, len(fatSects)*(per+1))
	for _, s := range fatSects {
		buf, err := c.sector(s)
		if err != nil {
			return nil, err
		}
		for j := 0; j+4 <= len(buf); j += 4 {
			c.fat = append(c.fat, le32(buf[j:]))
		}
	}
	dir, complete, err := c.chain(firstDir, cfbMaxDir)
	if err != nil || !complete {
		return nil, errCFB
	}
	for off := 0; off+128 <= len(dir); off += 128 {
		ent := dir[off : off+128]
		e := cfbEntry{typ: ent[66]}
		if e.typ != 0 {
			nl := int(le16(ent[64:]))
			if nl > 64 || nl%2 != 0 {
				return nil, errCFB
			}
			if nl >= 2 {
				e.name = strings.ToLower(decodeUTF16(ent[:nl-2]))
			}
			e.start = le32(ent[116:])
			e.size = le64(ent[120:])
			if shift == 9 {
				e.size &= 0xFFFFFFFF
			}
		}
		c.entries = append(c.entries, e)
	}
	if len(c.entries) == 0 || c.entries[0].typ != cfbRoot {
		return nil, errCFB
	}
	if numMiniFat > 0 {
		data, _, err := c.chain(firstMiniFat, int64(numMiniFat)*c.sectorSize)
		if err != nil {
			return nil, err
		}
		for j := 0; j+4 <= len(data); j += 4 {
			c.miniFat = append(c.miniFat, le32(data[j:]))
		}
	}
	return c, nil
}

func decodeUTF16(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = le16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

// sector は区画 s を読む（ファイルの終わりで切れた最後の区画は、足りない分を 0 にする）。
func (c *cfbFile) sector(s uint32) ([]byte, error) {
	if s >= c.nSectors {
		return nil, errCFB
	}
	buf := make([]byte, c.sectorSize)
	n, err := c.ra.ReadAt(buf, (int64(s)+1)*c.sectorSize)
	if err != nil && !(errors.Is(err, io.EOF) && n > 0) {
		return nil, errCFB
	}
	return buf, nil
}

// chain は、FAT をたどって、start から続く区画を want バイトまで読む。complete は、鎖の終わりまで読めたか。
func (c *cfbFile) chain(start uint32, want int64) (out []byte, complete bool, err error) {
	s := start
	for steps := 0; s != cfbEndOfChain; steps++ {
		if int64(len(out)) >= want {
			return out, false, nil
		}
		if steps > len(c.fat) || s >= uint32(len(c.fat)) {
			return nil, false, errCFB
		}
		buf, err := c.sector(s)
		if err != nil {
			return nil, false, err
		}
		out = append(out, buf...)
		s = c.fat[s]
	}
	return out, true, nil
}

func (c *cfbFile) miniStream() ([]byte, error) {
	if c.miniLoaded {
		return c.mini, nil
	}
	root := c.entries[0]
	if root.size > uint64(c.size) {
		return nil, errCFB
	}
	data, _, err := c.chain(root.start, int64(root.size))
	if err != nil || int64(len(data)) < int64(root.size) {
		return nil, errCFB
	}
	c.mini, c.miniLoaded = data[:root.size], true
	return c.mini, nil
}

// read は、ストリームの中身を先頭から max バイトまで読む。
func (c *cfbFile) read(e *cfbEntry, max int64) ([]byte, error) {
	if e.size > uint64(c.size) {
		return nil, errCFB
	}
	want := min(int64(e.size), max)
	if want <= 0 {
		return nil, nil
	}
	if e.size < 4096 && e.typ != cfbRoot {
		mini, err := c.miniStream()
		if err != nil {
			return nil, err
		}
		var out []byte
		s := e.start
		for steps := 0; s != cfbEndOfChain && int64(len(out)) < want; steps++ {
			if steps > len(c.miniFat) || s >= uint32(len(c.miniFat)) {
				return nil, errCFB
			}
			off := int64(s) * 64
			if off+64 > int64(len(mini)) {
				return nil, errCFB
			}
			out = append(out, mini[off:off+64]...)
			s = c.miniFat[s]
		}
		if int64(len(out)) < want {
			return nil, errCFB
		}
		return out[:want], nil
	}
	out, _, err := c.chain(e.start, want)
	if err != nil || int64(len(out)) < want {
		return nil, errCFB
	}
	return out[:want], nil
}

// find は、名前（小文字）が name の入れ物・ストリームを探す（木の形はたどらず、目次を端から見る）。
func (c *cfbFile) find(name string) *cfbEntry {
	for i := range c.entries {
		e := &c.entries[i]
		if (e.typ == cfbStream || e.typ == cfbStorage) && e.name == name {
			return e
		}
	}
	return nil
}

func (c *cfbFile) has(name string) bool { return c.find(name) != nil }

// hasVBA は、VBA のマクロの入れ物（Excel の _VBA_PROJECT_CUR・Word の Macros・VBA）があるか。
func (c *cfbFile) hasVBA() bool {
	return c.has("vba") || c.has("_vba_project_cur") || c.has("_vba_project") || c.has("macros")
}

// checkCommon は、CFB の入れ物に共通の確かめ: マクロ（VBA）・パスワード・埋め込まれたプログラム（OLE のパッケージ）。
func (c *cfbFile) checkCommon() error {
	if c.hasVBA() {
		return fmt.Errorf("%w（マクロ（VBA）が入っています）。マクロを消した形式で保存し直してから登録してください", ErrMacro)
	}
	if c.has("encryptedpackage") || c.has("encryptioninfo") {
		return fmt.Errorf("%w（パスワード付きの Office のファイルです）。パスワードを外して保存し直してから登録してください", ErrEncrypted)
	}
	for i := range c.entries {
		e := &c.entries[i]
		if e.typ != cfbStream || e.name != "\x01ole10native" {
			continue
		}
		data, err := c.read(e, 64<<10)
		if err != nil {
			return fmt.Errorf("%w（埋め込まれた部品が壊れています）", ErrFormatMismatch)
		}
		for _, n := range ole10NativeNames(data) {
			if ext := extOf(n); innerDangerous(ext) || legacyInner[ext] {
				return fmt.Errorf("%w（プログラムなど「%s」を埋め込んだ部品が入っています）", ErrDangerous, DisplayName(baseOf(n)))
			}
		}
	}
	return nil
}

// ole10NativeNames は、埋め込みのパッケージ（\x01Ole10Native）に入っているファイルの名前（表示名と元の場所）を返す。
// 形: 4 バイトの大きさ・2 バイトの印・表示名（0 で終わる）・元の場所（0 で終わる）…
func ole10NativeNames(b []byte) []string {
	if len(b) < 7 {
		return nil
	}
	p := b[6:]
	var out []string
	for i := 0; i < 2 && len(p) > 0; i++ {
		j := bytes.IndexByte(p, 0)
		if j < 0 {
			j = len(p)
		}
		if j > 0 {
			out = append(out, string(p[:min(j, 1024)]))
		}
		if j >= len(p) {
			break
		}
		p = p[j+1:]
	}
	return out
}

// baseOf は、Windows の場所（\ 区切り）でも最後の部分を返す。
func baseOf(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// extOf は、Windows の場所でも使える、小文字の拡張子。
func extOf(name string) string {
	return strings.ToLower(path.Ext(strings.TrimRight(baseOf(name), " .")))
}

// encryptedOOXML は、新しい形式の拡張子なのに CFB の入れ物だったファイルを確かめる（パスワード付きの Office か、古い形式の取り違え）。
func encryptedOOXML(ra io.ReaderAt, size int64, mismatch func(string) error) error {
	c, err := openCFB(ra, size)
	if err != nil {
		return mismatch("開けません。ファイルが壊れているか、別の形式です")
	}
	if c.has("encryptedpackage") || c.has("encryptioninfo") {
		return fmt.Errorf("%w（パスワード付きの Office のファイルです）。パスワードを外して保存し直してから登録してください", ErrEncrypted)
	}
	return mismatch("古い形式の Office のファイルに、新しい形式の拡張子が付いています。新しい形式で保存し直してください")
}

// legacyOffice は、古い Office の形式（.doc・.xls。管理者が明示したときだけ受け付ける）の中を確かめる:
// マクロ（VBA・Excel 4.0 のマクロのシート）・パスワード・埋め込まれたプログラム。
func (in *inspection) legacyOffice(ra io.ReaderAt, size int64, head []byte, f Format, mismatch func(string) error) error {
	if !isCFB(head) {
		if bytes.HasPrefix(head, []byte("PK\x03\x04")) {
			return mismatch("新しい形式のファイルに、古い形式の拡張子が付いています。拡張子を直してください")
		}
		return mismatch(f.Label + " の印がありません")
	}
	c, err := openCFB(ra, size)
	if err != nil {
		return mismatch("開けません。ファイルが壊れているか、別の形式です")
	}
	if err := c.checkCommon(); err != nil {
		return err
	}
	switch f.Key {
	case "doc":
		e := c.find("worddocument")
		if e == nil || e.typ != cfbStream {
			return mismatch("Word の本体がありません")
		}
		fib, err := c.read(e, 32)
		if err != nil || len(fib) < 12 || le16(fib) != 0xA5EC {
			return mismatch("Word の本体の印がありません")
		}
		// FIB の fEncrypted（パスワード付き）
		if le16(fib[10:])&0x0100 != 0 {
			return fmt.Errorf("%w（パスワード付きの Word のファイルです）。パスワードを外して保存し直してから登録してください", ErrEncrypted)
		}
	case "xls":
		e := c.find("workbook")
		if e == nil {
			e = c.find("book")
		}
		if e == nil || e.typ != cfbStream {
			return mismatch("Excel の本体がありません")
		}
		data, err := c.read(e, 64<<20)
		if err != nil {
			return mismatch("Excel の本体を読めません")
		}
		return checkBIFF(data)
	}
	return nil
}

// checkBIFF は、Excel の古い形式の本体（BIFF のレコードの並び）のうち、ブック全体の部分を確かめる:
// パスワード（FILEPASS）と、Excel 4.0 のマクロのシート・VBA のモジュールのシート（BOUNDSHEET の種類）。
func checkBIFF(data []byte) error {
	for pos := 0; pos+4 <= len(data); {
		typ, ln := le16(data[pos:]), int(le16(data[pos+2:]))
		body := pos + 4
		if body+ln > len(data) {
			break
		}
		switch typ {
		case 0x002F: // FILEPASS
			return fmt.Errorf("%w（パスワード付きの Excel のファイルです）。パスワードを外して保存し直してから登録してください", ErrEncrypted)
		case 0x0085: // BOUNDSHEET（シートの種類: 0x01 は Excel 4.0 のマクロのシート、0x06 は VBA のモジュール）
			if ln >= 6 && (data[body+5] == 0x01 || data[body+5] == 0x06) {
				return fmt.Errorf("%w（Excel 4.0 のマクロのシートが入っています）", ErrMacro)
			}
		case 0x000A: // EOF（ブック全体の部分の終わり）
			if pos > 0 {
				return nil
			}
		}
		pos = body + ln
	}
	return nil
}
