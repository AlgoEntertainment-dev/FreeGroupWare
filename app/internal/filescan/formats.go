package filescan

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Format は、中身を確かめた実際のファイルの形式。
type Format struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Exts        []string `json:"exts"`
	ContentType string   `json:"-"`
	// Preview は、ブラウザの中で見られる形式（PDF・画像）。ほかはダウンロードして開く
	Preview bool `json:"preview"`
}

// known は、中身を確かめられる形式。ここに無い形式は、設定で許しても受け付けない（確かめられないものは通さない）。
var known = []Format{
	{Key: "pdf", Label: "PDF", Exts: []string{".pdf"}, ContentType: "application/pdf", Preview: true},
	{Key: "xlsx", Label: "Excel", Exts: []string{".xlsx"}, ContentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
	{Key: "docx", Label: "Word", Exts: []string{".docx"}, ContentType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
	{Key: "pptx", Label: "PowerPoint", Exts: []string{".pptx"}, ContentType: "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
	{Key: "csv", Label: "CSV", Exts: []string{".csv"}, ContentType: "text/csv"},
	{Key: "txt", Label: "テキスト", Exts: []string{".txt"}, ContentType: "text/plain"},
	{Key: "png", Label: "画像（PNG）", Exts: []string{".png"}, ContentType: "image/png", Preview: true},
	{Key: "jpeg", Label: "画像（JPEG）", Exts: []string{".jpg", ".jpeg"}, ContentType: "image/jpeg", Preview: true},
	{Key: "gif", Label: "画像（GIF）", Exts: []string{".gif"}, ContentType: "image/gif", Preview: true},
	{Key: "webp", Label: "画像（WebP）", Exts: []string{".webp"}, ContentType: "image/webp", Preview: true},
	// 次の 3 つは、管理者が設定で明示したときだけ受け付ける（添付ファイルの既定には入れない。受け付けるときも検査は省かない）
	{Key: "zip", Label: "ZIP（圧縮ファイル）", Exts: []string{".zip"}, ContentType: "application/zip"},
	{Key: "xls", Label: "Excel（古い形式）", Exts: []string{".xls"}, ContentType: "application/vnd.ms-excel"},
	{Key: "doc", Label: "Word（古い形式）", Exts: []string{".doc"}, ContentType: "application/msword"},
}

// FormatByKey は形式の定義を返す。
func FormatByKey(key string) (Format, bool) {
	for _, f := range known {
		if f.Key == key {
			return f, true
		}
	}
	return Format{}, false
}

// FormatsByKey は、鍵の順に形式の定義を並べる（知らない鍵は入れない）。
func FormatsByKey(keys ...string) []Format {
	out := make([]Format, 0, len(keys))
	for _, k := range keys {
		if f, ok := FormatByKey(k); ok {
			out = append(out, f)
		}
	}
	return out
}

func formatByExt(ext string) (Format, bool) {
	for _, f := range known {
		for _, e := range f.Exts {
			if e == ext {
				return f, true
			}
		}
	}
	return Format{}, false
}

var (
	// execExts は、開くと動くもの（プログラム・スクリプト・インストーラー・ショートカット・設定を書き換えるファイル）。
	execExts = setOf(".exe", ".dll", ".com", ".bat", ".cmd", ".ps1", ".psm1", ".psd1", ".ps1xml", ".psc1", ".vbs", ".vbe", ".vb",
		".js", ".jse", ".mjs", ".cjs", ".wsf", ".wsh", ".ws", ".wsc", ".msi", ".msp", ".mst", ".scr", ".cpl", ".pif", ".scf", ".msc",
		".jar", ".jnlp", ".sh", ".bash", ".zsh", ".csh", ".ksh", ".py", ".pyw", ".pl", ".rb", ".php", ".hta", ".lnk", ".url", ".reg",
		".inf", ".ins", ".isp", ".chm", ".hlp", ".appx", ".appxbundle", ".msix", ".msixbundle", ".application", ".appref-ms", ".gadget",
		".settingcontent-ms", ".library-ms", ".searchconnector-ms", ".xll", ".wll", ".apk", ".app", ".command", ".run", ".sct", ".ocx",
		".sys", ".drv", ".efi", ".diagcab", ".website", ".xbap")
	// webExts は、ブラウザなどで開くと中の仕掛け（スクリプト）が動くことがある形式。
	webExts = setOf(".html", ".htm", ".xhtml", ".shtml", ".mht", ".mhtml", ".svg", ".svgz", ".xml", ".xsl", ".xslt")
	// diskExts は、中に何でも入れられるディスクの写し。
	diskExts = setOf(".iso", ".img", ".vhd", ".vhdx")
	// macroExts は、マクロ付き・マクロを入れる前提の Office の形式。
	macroExts = setOf(".xlsm", ".xltm", ".xlam", ".xlsb", ".docm", ".dotm", ".pptm", ".potm", ".ppsm", ".ppam", ".sldm")
	// legacyExts は、マクロを入れられる古い Office の形式（管理者が明示したときだけ受け付ける .xls・.doc を含む）。
	legacyExts = setOf(".xls", ".xlt", ".xla", ".doc", ".dot", ".ppt", ".pot", ".pps", ".rtf")
)

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

// isDangerousExt は、どこでも受け付けない拡張子か（実行ファイル・スクリプト・HTML・SVG・ディスクの写し）。
func isDangerousExt(ext string) bool { return execExts[ext] || webExts[ext] || diskExts[ext] }

// hiddenDangerous は、名前の途中に隠れていたら断る拡張子（請求書.exe.pdf の .exe など）。
func hiddenDangerous(ext string) bool {
	return execExts[ext] || (webExts[ext] && ext != ".xml") || macroExts[ext]
}

// innerDangerous は、圧縮ファイルの中にあったら断る拡張子（取り出して開くと動くもの）。
func innerDangerous(ext string) bool {
	return execExts[ext] || (webExts[ext] && ext != ".xml") || diskExts[ext] || macroExts[ext]
}

// Policy は、受け付ける形式の決まり（どの拡張子を、どの形式として受け付けるか）。
type Policy struct {
	byExt map[string]Format
	exts  []string
	text  string
}

// NewPolicy は、許す拡張子の一覧から決まりを作る。危険な形式・マクロ付き・中身を確かめられない形式は入れず、
// 入れなかった拡張子を ignored で返す（設定の誤りを管理者に知らせるため）。
func NewPolicy(exts []string) (p Policy, ignored []string) {
	p.byExt = map[string]Format{}
	seen := map[string]bool{}
	for _, raw := range exts {
		e := strings.ToLower(strings.TrimSpace(raw))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if seen[e] {
			continue
		}
		seen[e] = true
		f, ok := formatByExt(e)
		if !ok || isDangerousExt(e) || macroExts[e] {
			ignored = append(ignored, e)
			continue
		}
		p.byExt[e] = f
		p.exts = append(p.exts, e)
	}
	p.text = strings.Join(p.exts, " / ")
	return p, ignored
}

// PolicyOf は、形式の一覧をすべて受け付ける決まりを作る。
func PolicyOf(formats []Format) Policy {
	var exts []string
	for _, f := range formats {
		exts = append(exts, f.Exts...)
	}
	p, _ := NewPolicy(exts)
	return p
}

// AllKnown は、中身を確かめられる形式をすべて受け付ける決まり（復元で戻すファイル・圧縮ファイルの中の確かめに使う）。
func AllKnown() Policy { return PolicyOf(known) }

// WithText は、画面とエラーの文に出す「登録できる形式」の説明を差し替えた決まりを返す。
func (p Policy) WithText(text string) Policy {
	p.text = text
	return p
}

// AllowedExts は、受け付ける拡張子（設定の順）。
func (p Policy) AllowedExts() []string { return append([]string{}, p.exts...) }

// Text は、「登録できる形式」の説明。
func (p Policy) Text() string { return p.text }

// Allows は、拡張子 ext（小文字・先頭の「.」つき）を受け付けるかと、その形式を返す。
func (p Policy) Allows(ext string) (Format, bool) {
	f, ok := p.byExt[ext]
	return f, ok
}

// CheckExt は、拡張子だけで分かる「受け付けない形式」を、中身を受け取る前に断る。受け付ける形式ならその定義を返す。
func CheckExt(name string, p Policy) (Format, error) {
	ext := strings.ToLower(filepath.Ext(name))
	switch {
	case ext == "":
		return Format{}, fmt.Errorf("%w（拡張子がありません）。登録できるのは %s です", ErrFormatNotAllowed, p.text)
	case isDangerousExt(ext):
		return Format{}, fmt.Errorf("%w（%s）", ErrDangerous, ext)
	case macroExts[ext]:
		return Format{}, fmt.Errorf("%w（%s）。マクロを含まない形式（.xlsx・.docx・.pptx）で保存し直してから登録してください", ErrMacro, ext)
	}
	if f, ok := p.byExt[ext]; ok {
		return f, nil
	}
	if legacyExts[ext] {
		return Format{}, fmt.Errorf("%w（%s）。古い形式はマクロを入れられるため、初期の状態では登録できません。新しい形式（.xlsx・.docx・.pptx）か PDF で保存し直してください",
			ErrFormatNotAllowed, ext)
	}
	return Format{}, fmt.Errorf("%w（%s）。登録できるのは %s です", ErrFormatNotAllowed, ext, p.text)
}
