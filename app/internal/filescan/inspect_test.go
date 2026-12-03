package filescan_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"gyomu/app/internal/filescan"
)

func inspect(name string, body []byte, p filescan.Policy) (filescan.Format, error) {
	return filescan.Inspect(name, bytes.NewReader(body), int64(len(body)), p)
}

// 無害な PDF・Office・CSV・テキスト・画像は、中身を確かめて通す。
func TestInspectAcceptsHarmlessFiles(t *testing.T) {
	all := filescan.AllKnown()
	sjis := []byte("\x8e\x81\x96\xbc,\x95\x94\x8f\x90\r\n\x8e\x52\x93\x63,\x89\x63\x8b\xc6\r\n") // 氏名,部署／山田,営業（Shift_JIS）
	for _, c := range []struct {
		name string
		body []byte
		key  string
	}{
		{"規程.pdf", []byte(goodPDF), "pdf"},
		{"手順.docx", goodDocx(t), "docx"},
		{"集計.xlsx", ooxml(t, map[string]string{"[Content_Types].xml": typesXlsx, "xl/workbook.xml": "<workbook/>"}), "xlsx"},
		{"説明.pptx", ooxml(t, map[string]string{"[Content_Types].xml": typesPptx, "ppt/presentation.xml": "<p/>"}), "pptx"},
		{"名簿.csv", []byte("氏名,部署\r\n山田,営業\r\n"), "csv"},
		{"名簿（SJIS）.csv", sjis, "csv"},
		{"メモ.txt", []byte("打ち合わせのメモ"), "txt"},
		{"写真.png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), "png"},
		{"写真.jpg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10}, "jpeg"},
		{"図.gif", []byte("GIF89a\x01\x00\x01\x00"), "gif"},
		{"図.webp", []byte("RIFF\x10\x00\x00\x00WEBPVP8 "), "webp"},
		{"古い.xls", buildCFB(t, []cfbEnt{{name: "Workbook", typ: 2, data: biff(0)}}), "xls"},
		{"まとめ.zip", zipOf(t, zipEnt{name: "a/規程.pdf", body: []byte(goodPDF)}, zipEnt{name: "a/メモ.txt", body: []byte("x")}), "zip"},
	} {
		f, err := inspect(c.name, c.body, all)
		if err != nil || f.Key != c.key {
			t.Errorf("%s: 通るはずが %v（%q）", c.name, err, f.Key)
		}
	}
}

// 偽装 PDF・二重拡張子・マクロ付き・暗号化した Office・パスワード付き ZIP・ZIP bomb・PDF の JavaScript などは断る。
func TestInspectRejectsDangerousFiles(t *testing.T) {
	all := filescan.AllKnown()
	lim := filescan.DefaultLimits
	encOffice := buildCFB(t, []cfbEnt{{name: "EncryptionInfo", typ: 2}, {name: "EncryptedPackage", typ: 2}})
	nest := func(inner []byte, name string) []byte { return zipOf(t, zipEnt{name: name, body: inner}) }
	deep := nest(nest(nest(nest([]byte("x"), "a.txt"), "3.zip"), "2.zip"), "1.zip")
	bomb := zipOf(t, zipEnt{name: "big.txt", body: make([]byte, 20<<20)})
	for _, c := range []struct {
		label, name string
		body        []byte
		want        error
	}{
		{"偽装 PDF（HTML）", "請求書.pdf", []byte("<html><script>alert(1)</script></html>"), filescan.ErrFormatMismatch},
		{"偽装 PDF（印の前に HTML）", "請求書.pdf", []byte("<html>%PDF-1.7"), filescan.ErrFormatMismatch},
		{"偽装 PDF（実行ファイル）", "請求書.pdf", []byte("MZ\x90\x00\x03"), filescan.ErrFormatMismatch},
		{"実行ファイル", "setup.exe", []byte("MZ"), filescan.ErrDangerous},
		{"SVG", "図.svg", []byte("<svg onload=alert(1)>"), filescan.ErrDangerous},
		{"HTML", "案内.html", []byte("<html>"), filescan.ErrDangerous},
		{"マクロ付きの拡張子", "計算.xlsm", []byte("PK"), filescan.ErrMacro},
		{"マクロ（vbaProject.bin）", "手順.docx", ooxml(t, map[string]string{"[Content_Types].xml": typesDocx, "word/document.xml": "<d/>", "word/vbaProject.bin": "x"}), filescan.ErrMacro},
		{"マクロ付きの宣言", "手順.docx", ooxml(t, map[string]string{"[Content_Types].xml": typesMacroDocx, "word/document.xml": "<d/>"}), filescan.ErrMacro},
		{"外のテンプレートを読み込む", "手順.docx", ooxml(t, map[string]string{"[Content_Types].xml": typesDocx, "word/document.xml": "<d/>", "word/_rels/document.xml.rels": relsTemplate}), filescan.ErrActiveContent},
		{"暗号化した Office", "機密.xlsx", encOffice, filescan.ErrEncrypted},
		{"古い Excel のマクロのシート", "古い.xls", buildCFB(t, []cfbEnt{{name: "Workbook", typ: 2, data: biff(1)}}), filescan.ErrMacro},
		{"古い Word の VBA", "古い.doc", buildCFB(t, []cfbEnt{{name: "WordDocument", typ: 2, data: make([]byte, 4096)}, {name: "Macros", typ: 1}}), filescan.ErrMacro},
		{"パスワード付き ZIP", "まとめ.zip", zipOf(t, zipEnt{name: "a.txt", body: []byte("x"), method: 0x8, flags: 0x1}), filescan.ErrEncrypted},
		{"ZIP bomb（圧縮率）", "まとめ.zip", bomb, filescan.ErrArchive},
		{"入れ子が深い ZIP", "まとめ.zip", deep, filescan.ErrArchive},
		{"外の場所を指す ZIP", "まとめ.zip", zipOf(t, zipEnt{name: "../../Windows/evil.txt", body: []byte("x")}), filescan.ErrArchive},
		{"ZIP の中の実行ファイル", "まとめ.zip", zipOf(t, zipEnt{name: "setup.exe", body: []byte("MZ")}), filescan.ErrDangerous},
		{"ZIP の中の二重拡張子", "まとめ.zip", zipOf(t, zipEnt{name: "写真.exe.jpg", body: []byte{0xFF, 0xD8, 0xFF}}), filescan.ErrDangerous},
		{"ZIP の中の偽装 PDF", "まとめ.zip", zipOf(t, zipEnt{name: "規程.pdf", body: []byte("<html>")}), filescan.ErrFormatMismatch},
		{"PDF の JavaScript", "規程.pdf", []byte("%PDF-1.7\n1 0 obj\n<< /OpenAction << /S /JavaScript /JS (app.alert(1)) >> >>\nendobj\n"), filescan.ErrActiveContent},
		{"PDF の JavaScript（#xx の書き方）", "規程.pdf", []byte("%PDF-1.7\n1 0 obj\n<< /S /J#61vaScript >>\nendobj\n"), filescan.ErrActiveContent},
		{"PDF の Launch", "規程.pdf", []byte("%PDF-1.7\n1 0 obj\n<< /S /Launch /F (cmd.exe) >>\nendobj\n"), filescan.ErrActiveContent},
		{"PDF の圧縮の中の JS", "規程.pdf", pdfWithObjStm(t, "1 0 << /S /JavaScript /JS (x) >>"), filescan.ErrActiveContent},
		{"暗号化した PDF", "規程.pdf", []byte("%PDF-1.7\ntrailer\n<< /Encrypt 5 0 R >>\n"), filescan.ErrEncrypted},
		{"CSV の中身が HTML", "名簿.csv", []byte("<script>alert(1)</script>"), filescan.ErrDangerous},
		{"CSV に NUL", "名簿.csv", []byte("a,b\x00c"), filescan.ErrFormatMismatch},
	} {
		_, err := filescan.InspectWith(c.name, bytes.NewReader(c.body), int64(len(c.body)), all, lim)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v を期待しましたが %v", c.label, c.want, err)
		}
		if err != nil && !filescan.IsRejection(err) {
			t.Errorf("%s: 形式で断ったことにならないエラーです: %v", c.label, err)
		}
	}
}

// 展開後の合計の上限・中の数の上限・見出しより大きく展開されるものは、ZIP bomb の疑いとして断る。
func TestInspectZipLimits(t *testing.T) {
	all := filescan.AllKnown()
	small := filescan.Limits{MaxEntries: 3, MaxTotal: 1 << 20, MaxRatio: 100, RatioGrace: 1 << 20, MaxDepth: 3, MaxNested: 1 << 20, MaxPDFInflate: 1 << 20}
	body := bytes.Repeat([]byte("0123456789abcdef"), 40<<10) // 640KB（圧縮率は低い）
	two := zipOf(t, zipEnt{name: "a.txt", body: body, method: 0}, zipEnt{name: "b.txt", body: body, method: 0})
	if _, err := filescan.InspectWith("a.zip", bytes.NewReader(two), int64(len(two)), all, small); !errors.Is(err, filescan.ErrArchive) {
		t.Errorf("展開後の合計の上限を超えても断りませんでした: %v", err)
	}
	many := zipOf(t, zipEnt{name: "1.txt", body: []byte("1")}, zipEnt{name: "2.txt", body: []byte("2")},
		zipEnt{name: "3.txt", body: []byte("3")}, zipEnt{name: "4.txt", body: []byte("4")})
	if _, err := filescan.InspectWith("a.zip", bytes.NewReader(many), int64(len(many)), all, small); !errors.Is(err, filescan.ErrArchive) {
		t.Errorf("中の数の上限を超えても断りませんでした: %v", err)
	}
}

// 名前: 見えない書式の文字（RLO など）・二重拡張子・名前の部分が無いものは断り、表示の名前はパスにならない形に整える。
func TestCleanName(t *testing.T) {
	for _, c := range []struct {
		name string
		want error
	}{
		{"請求書‮fdp.exe", filescan.ErrBadName},
		{"写真​.jpg", filescan.ErrBadName},
		{"請求書.exe.pdf", filescan.ErrDangerous},
		{"写真.js .jpg", filescan.ErrDangerous},
		{"マクロ.docm.pdf", filescan.ErrDangerous},
		{".pdf", filescan.ErrBadName},
		{"   .pdf", filescan.ErrBadName},
	} {
		if _, err := filescan.CleanName(c.name); !errors.Is(err, c.want) {
			t.Errorf("%q: %v を期待しましたが %v", c.name, c.want, err)
		}
	}
	for in, want := range map[string]string{
		`..\..\Windows\規程 第1版.pdf`: "規程 第1版.pdf",
		"con.pdf":                  "con_.pdf",
		"a:b*c?.pdf":               "a_b_c_.pdf",
		"報告.2026.09.pdf":           "報告.2026.09.pdf",
	} {
		got, err := filescan.CleanName(in)
		if err != nil || got != want {
			t.Errorf("%q: %q を期待しましたが %q（%v）", in, want, got, err)
		}
	}
	if d := filescan.DisplayName("a‮b.pdf"); strings.ContainsRune(d, '‮') {
		t.Errorf("表示の名前に書式の文字が残っています: %q", d)
	}
}

// 設定で許しても、実行ファイル・スクリプト・HTML・マクロ付き・中身を確かめられない形式は、決まりに入れない。
func TestNewPolicyIgnoresDangerousExtensions(t *testing.T) {
	p, ignored := filescan.NewPolicy([]string{".pdf", "exe", ".HTML", ".xlsm", ".bin", ".zip", ".pdf"})
	if got := strings.Join(p.AllowedExts(), " "); got != ".pdf .zip" {
		t.Errorf("受け付ける拡張子: %q", got)
	}
	if got := strings.Join(ignored, " "); got != ".exe .html .xlsm .bin" {
		t.Errorf("入れなかった拡張子: %q", got)
	}
	if _, err := filescan.CheckExt("古い.xls", p); !errors.Is(err, filescan.ErrFormatNotAllowed) {
		t.Errorf("許していない古い形式を断りませんでした: %v", err)
	}
}
