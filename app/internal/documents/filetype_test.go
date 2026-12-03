package documents_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"testing"

	"gyomu/app/internal/documents"
)

const (
	typesXLSX = `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/></Types>`
	typesMacro = `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.ms-powerpoint.presentation.macroEnabled.main+xml"/></Types>`
)

// ooxml は、Office の新しい形式（ZIP）の小さな試験用のファイルを作る。
func ooxml(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func detect(name string, body []byte) (documents.Format, error) {
	return documents.Detect(name, bytes.NewReader(body), int64(len(body)))
}

// 登録できる形式は、拡張子と中身の両方が合うときだけ受け付ける。
func TestDetectAcceptsAllowedFormatsByContent(t *testing.T) {
	webp := append([]byte("RIFF\x10\x00\x00\x00WEBP"), make([]byte, 8)...)
	cases := []struct {
		name, want string
		body       []byte
	}{
		{"規程.pdf", "pdf", []byte("%PDF-1.7\n%âãÏÓ\n1 0 obj\n")},
		{"写真.PNG", "png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")},
		{"写真.jpg", "jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F'}},
		{"図.gif", "gif", []byte("GIF89a\x01\x00\x01\x00")},
		{"図.webp", "webp", webp},
		{"名簿.csv", "csv", []byte("社員番号,氏名\r\nE001,山田\r\n")},
		{"名簿_sjis.csv", "csv", []byte{0x8E, 0xD0, 0x88, 0xF5, ',', 0x96, 0xBC, '\r', '\n'}},
		{"集計.xlsx", "xlsx", ooxml(t, map[string]string{"[Content_Types].xml": typesXLSX, "xl/workbook.xml": "<workbook/>"})},
		{"手順.docx", "docx", ooxml(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<document/>"})},
		{"説明.pptx", "pptx", ooxml(t, map[string]string{"[Content_Types].xml": "<Types/>", "ppt/presentation.xml": "<presentation/>"})},
	}
	for _, c := range cases {
		f, err := detect(c.name, c.body)
		if err != nil || f.Key != c.want {
			t.Errorf("%s: %+v %v（%s のはず）", c.name, f, err, c.want)
		}
	}
}

// 実行ファイル・スクリプト・HTML・SVG・マクロ付き・古い Office の形式は、拡張子の段階で断る。
func TestDetectRejectsForbiddenExtensions(t *testing.T) {
	for name, want := range map[string]error{
		"setup.exe": documents.ErrDangerous, "run.bat": documents.ErrDangerous, "a.ps1": documents.ErrDangerous,
		"page.html": documents.ErrDangerous, "page.htm": documents.ErrDangerous, "icon.svg": documents.ErrDangerous,
		"tool.js": documents.ErrDangerous, "x.pdf.exe": documents.ErrDangerous, "link.lnk": documents.ErrDangerous,
		"計算.xlsm": documents.ErrMacro, "文書.docm": documents.ErrMacro, "発表.pptm": documents.ErrMacro, "b.xlsb": documents.ErrMacro,
		"古い.xls": documents.ErrFormatNotAllowed, "古い.doc": documents.ErrFormatNotAllowed, "古い.ppt": documents.ErrFormatNotAllowed,
		"まとめ.zip": documents.ErrFormatNotAllowed, "拡張子なし": documents.ErrFormatNotAllowed,
	} {
		if _, err := detect(name, []byte("%PDF-1.7")); !errors.Is(err, want) {
			t.Errorf("%s: %v（%v のはず）", name, err, want)
		}
	}
}

// 拡張子と中身が合わないもの・マクロや ActiveX を含む Office・文字でない CSV・HTML の CSV は断る。
func TestDetectRejectsMismatchedOrDangerousContent(t *testing.T) {
	exe := append([]byte("MZ\x90\x00\x03\x00"), make([]byte, 64)...)
	cases := []struct {
		name string
		body []byte
		want error
	}{
		{"規程.pdf", exe, documents.ErrFormatMismatch},
		{"写真.png", []byte("%PDF-1.7"), documents.ErrFormatMismatch},
		{"写真.jpg", []byte("GIF89a"), documents.ErrFormatMismatch},
		{"集計.xlsx", []byte("PK\x03\x04 broken"), documents.ErrFormatMismatch},
		{"集計.xlsx", ooxml(t, map[string]string{"[Content_Types].xml": typesXLSX}), documents.ErrFormatMismatch},
		{"手順.docx", ooxml(t, map[string]string{"[Content_Types].xml": "<Types/>", "xl/workbook.xml": "<workbook/>"}), documents.ErrFormatMismatch},
		{"手順.docx", ooxml(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": "<d/>", "word/vbaProject.bin": "x"}), documents.ErrMacro},
		{"説明.pptx", ooxml(t, map[string]string{"[Content_Types].xml": typesMacro, "ppt/presentation.xml": "<p/>"}), documents.ErrMacro},
		{"集計.xlsx", ooxml(t, map[string]string{"[Content_Types].xml": typesXLSX, "xl/workbook.xml": "<w/>", "xl/activeX/activeX1.bin": "x"}), documents.ErrMacro},
		{"名簿.csv", []byte("a,b\x00c"), documents.ErrFormatMismatch},
		{"名簿.csv", []byte("<html><script>alert(1)</script>"), documents.ErrDangerous},
		{"名簿.csv", []byte("\xEF\xBB\xBF  <SCRIPT>x</SCRIPT>"), documents.ErrDangerous},
		{"名簿.csv", exe, documents.ErrFormatMismatch},
	}
	for _, c := range cases {
		if _, err := detect(c.name, c.body); !errors.Is(err, c.want) {
			t.Errorf("%s（%d バイト）: %v（%v のはず）", c.name, len(c.body), err, c.want)
		}
	}
}
