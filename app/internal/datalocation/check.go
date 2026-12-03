package datalocation

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gyomu/app/internal/fsinfo"
)

// DriveKind はドライブの種類。
type DriveKind string

const (
	DriveFixed     DriveKind = "fixed"
	DriveRemovable DriveKind = "removable"
	DriveRemote    DriveKind = "remote"
	DriveCDROM     DriveKind = "cdrom"
	DriveRAM       DriveKind = "ramdisk"
	DriveUnknown   DriveKind = "unknown"
)

// System は、ドライブ・フォルダを調べる OS の機能（試験で差し替える）。
type System interface {
	// DriveType は、ドライブ（例 "D:\"）の種類
	DriveType(root string) (DriveKind, error)
	// ExternalBus は、ドライブ（例 "D:"）が USB・SD カードなどで接続されているか（取り外せるドライブ）
	ExternalBus(volume string) (bool, error)
	// FileSystem は、ドライブ（例 "D:\"）のファイルシステムの名前（NTFS・ReFS・FAT32・exFAT など）
	FileSystem(root string) (string, error)
	// FreeBytes は、path があるドライブの空き容量
	FreeBytes(path string) (uint64, error)
	// SharedFolders は、この PC の共有フォルダの場所
	SharedFolders() ([]string, error)
	// Env は環境変数
	Env(key string) string
}

// Item は、確かめた結果 1 つ。
type Item struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// Result は、保存場所を確かめた結果。
type Result struct {
	Path       string `json:"path"`
	OK         bool   `json:"ok"`
	Items      []Item `json:"items"`
	FreeBytes  uint64 `json:"free_bytes"`
	NeedBytes  uint64 `json:"need_bytes"`
	FileSystem string `json:"file_system"`
}

// Problems は、使えない理由（通らなかった確かめ）の文。
func (r Result) Problems() []string {
	var out []string
	for _, it := range r.Items {
		if !it.OK {
			out = append(out, it.Label+": "+it.Message)
		}
	}
	return out
}

// Options は確かめの指定。
type Options struct {
	System System
	// NeedBytes は要る空き容量（既定・最低 1 GiB）
	NeedBytes uint64
	// Current はいまの置き場（移すとき。中にも外側にも入れ子にしない）
	Current string
	// Existing は、前に使っていた業務データのフォルダを引き継ぐこと（空でなくてよい。はじめての起動で、入れ直す前のデータを使うとき）
	Existing bool
}

const minFree = 1 << 30

// within は、path が base の中（同じ場所を含む）かを返す（大文字・小文字を区別しない）。
func within(path, base string) bool {
	if base == "" || path == "" {
		return false
	}
	b := strings.ToLower(filepath.Clean(base))
	p := strings.ToLower(filepath.Clean(path))
	rel, err := filepath.Rel(b, p)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// forbiddenReason は、置けない場所（OneDrive・一時フォルダ・Windows のシステムのフォルダ）なら、その理由を返す。
func forbiddenReason(path string, sys System) string {
	for _, seg := range strings.Split(strings.ToLower(filepath.Clean(path)), string(filepath.Separator)) {
		switch {
		case strings.HasPrefix(seg, "onedrive"):
			return "OneDrive の中は使えません（同期のしくみでデータベースが壊れるおそれがあります）。"
		case seg == "$recycle.bin" || seg == "system volume information":
			return "Windows のシステムのフォルダは使えません。"
		}
	}
	for _, k := range []string{"OneDrive", "OneDriveConsumer", "OneDriveCommercial"} {
		if within(path, sys.Env(k)) {
			return "OneDrive の中は使えません（同期のしくみでデータベースが壊れるおそれがあります）。"
		}
	}
	temps := []string{sys.Env("TEMP"), sys.Env("TMP")}
	if sr := sys.Env("SystemRoot"); sr != "" {
		temps = append(temps, filepath.Join(sr, "Temp"))
	}
	if la := sys.Env("LOCALAPPDATA"); la != "" {
		temps = append(temps, filepath.Join(la, "Temp"))
	}
	for _, t := range temps {
		if within(path, t) {
			return "一時フォルダの中は使えません（片付けで消えるおそれがあります）。"
		}
	}
	for _, k := range []string{"SystemRoot", "windir", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
		if v := sys.Env(k); within(path, v) {
			return fmt.Sprintf("Windows のシステムのフォルダ（%s）の中は使えません。", v)
		}
	}
	return ""
}

// ForbiddenPlace は、置けない場所（OneDrive・一時フォルダ・Windows のシステムのフォルダ・ごみ箱）なら、その理由を返す（無ければ空）。
// バックアップの保存先を選ぶときの確かめ（internal/backup の CheckDestination）でも、同じ決まりを使う。sys が nil ならこの PC。
func ForbiddenPlace(path string, sys System) string {
	if sys == nil {
		sys = DefaultSystem()
	}
	return forbiddenReason(filepath.Clean(path), sys)
}

func humanBytes(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	}
	return fmt.Sprintf("%d KB", n>>10)
}

// Check は、業務データの保存場所に使えるかを確かめる（決める前・移す前に呼ぶ）。
// ほかの確かめがすべて通ったときだけ、フォルダを作って書き込みを試し、作ったものは消す（確かめだけでは何も残さない）。
func Check(raw string, opt Options) Result {
	sys := opt.System
	if sys == nil {
		sys = DefaultSystem()
	}
	need := opt.NeedBytes
	if need < minFree {
		need = minFree
	}
	res := Result{Path: strings.TrimSpace(raw), NeedBytes: need}
	add := func(key, label string, ok bool, msg string) {
		res.Items = append(res.Items, Item{Key: key, Label: label, OK: ok, Message: msg})
	}
	finish := func() Result {
		res.OK = len(res.Items) > 0
		for _, it := range res.Items {
			if !it.OK {
				res.OK = false
			}
		}
		return res
	}

	p := res.Path
	vol := filepath.VolumeName(p)
	switch {
	case p == "":
		add("place", "場所の形", false, "保存場所を入力してください。")
		return finish()
	case strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//"):
		add("place", "場所の形", false, "ネットワークの場所（\\\\サーバー\\共有）は使えません。この PC の内蔵ドライブのフォルダを選んでください。")
		return finish()
	case !filepath.IsAbs(p) || len(vol) != 2 || vol[1] != ':':
		add("place", "場所の形", false, "ドライブ名から始まる場所で指定してください（例: D:\\業務データ）。")
		return finish()
	}
	clean := filepath.Clean(p)
	if clean == vol+string(filepath.Separator) || clean == vol {
		add("place", "場所の形", false, "ドライブの直下ではなく、フォルダを選んでください（例: D:\\業務データ）。")
		return finish()
	}
	res.Path = clean
	add("place", "場所の形", true, clean)

	if reason := forbiddenReason(clean, sys); reason != "" {
		add("forbidden", "置けない場所", false, reason)
	} else {
		add("forbidden", "置けない場所", true, "OneDrive・一時フォルダ・Windows のシステムのフォルダではありません。")
	}

	root := vol + string(filepath.Separator)
	kind, err := sys.DriveType(root)
	switch {
	case err != nil:
		add("drive", "ドライブの種類", false, "ドライブを調べられません（ドライブがありません）: "+err.Error())
	case kind == DriveRemote:
		add("drive", "ドライブの種類", false, "ネットワークドライブは使えません（通信が切れるとデータベースが壊れるおそれがあります）。")
	case kind == DriveRemovable:
		add("drive", "ドライブの種類", false, "USB メモリ・SD カードなどの取り外せるドライブは使えません。")
	case kind != DriveFixed:
		add("drive", "ドライブの種類", false, fmt.Sprintf("このドライブの種類（%s）は使えません。内蔵ドライブを選んでください。", kind))
	default:
		external, err := sys.ExternalBus(vol)
		switch {
		case err == nil && external:
			add("drive", "ドライブの種類", false, "USB などで外付けしたドライブは使えません（外すとデータベースが壊れるおそれがあります）。内蔵ドライブを選んでください。")
		case err != nil:
			add("drive", "ドライブの種類", true, "内蔵ドライブです（接続のしかたは確かめられませんでした。外付けのドライブなら選ばないでください）。")
		default:
			add("drive", "ドライブの種類", true, "内蔵ドライブです。")
		}
	}

	shares, err := sys.SharedFolders()
	shared := ""
	for _, s := range shares {
		if within(clean, s) || within(s, clean) {
			shared = s
		}
	}
	switch {
	case err != nil:
		add("shared", "共有フォルダ", false, "共有フォルダを調べられません: "+err.Error())
	case shared != "":
		add("shared", "共有フォルダ", false, fmt.Sprintf("共有フォルダ（%s）と重なる場所は使えません（ほかの PC から触れてしまいます）。", shared))
	default:
		add("shared", "共有フォルダ", true, "共有フォルダではありません。")
	}

	fs, err := sys.FileSystem(root)
	res.FileSystem = fs
	switch {
	case err != nil:
		add("filesystem", "ファイルシステム", false, "ファイルシステムを調べられません: "+err.Error())
	case strings.EqualFold(fs, "NTFS") || strings.EqualFold(fs, "ReFS"):
		add("filesystem", "ファイルシステム", true, fs)
	default:
		add("filesystem", "ファイルシステム", false, fmt.Sprintf("ファイルシステムが %s です。NTFS か ReFS のドライブを選んでください。", fs))
	}

	free, err := sys.FreeBytes(clean)
	res.FreeBytes = free
	switch {
	case err != nil:
		add("space", "空き容量", false, "空き容量を調べられません: "+err.Error())
	case free < need:
		add("space", "空き容量", false, fmt.Sprintf("空き容量が足りません（空き %s・必要 %s）。", humanBytes(free), humanBytes(need)))
	default:
		add("space", "空き容量", true, fmt.Sprintf("空き %s（必要 %s）", humanBytes(free), humanBytes(need)))
	}

	if st, err := os.Stat(clean); err == nil {
		switch {
		case !st.IsDir():
			add("empty", "空のフォルダ", false, "ファイルです。フォルダを選んでください。")
		case opt.Existing:
			add("empty", "前の業務データ", true, "前に使っていた業務データのフォルダです（中身はそのまま使います）。")
		default:
			if entries, err := os.ReadDir(clean); err != nil || len(entries) > 0 {
				add("empty", "空のフォルダ", false, "空ではないフォルダです。新しいフォルダか、空のフォルダを選んでください（別のデータと混ざらないように）。")
			} else {
				add("empty", "空のフォルダ", true, "空のフォルダです。")
			}
		}
	} else if opt.Existing {
		add("empty", "前の業務データ", false, "フォルダがありません。")
	} else {
		add("empty", "空のフォルダ", true, "新しいフォルダを作ります。")
	}

	if opt.Current != "" {
		if within(clean, opt.Current) || within(opt.Current, clean) {
			add("nesting", "いまの保存場所との重なり", false, "いまの保存場所の中・外側には移せません。別のフォルダを選んでください。")
		} else {
			add("nesting", "いまの保存場所との重なり", true, "いまの保存場所とは重なりません。")
		}
	}

	allOK := true
	for _, it := range res.Items {
		allOK = allOK && it.OK
	}
	if allOK {
		if msg, ok := probeWrite(clean); ok {
			add("write", "書き込み", true, msg)
		} else {
			add("write", "書き込み", false, msg)
		}
	}
	return finish()
}

// probeWrite は、フォルダを作ってファイルを書き、読み戻して消す。作ったフォルダも消す。
func probeWrite(dir string) (string, bool) {
	existing := fsinfo.NearestExisting(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "フォルダを作れません（書き込みの権限を確かめてください）: " + err.Error(), false
	}
	defer func() {
		if existing != "" && !strings.EqualFold(filepath.Clean(existing), filepath.Clean(dir)) {
			// いちばん上に作ったフォルダから消す（もともとあったフォルダには触らない）
			rel, err := filepath.Rel(existing, dir)
			if err == nil {
				top := filepath.Join(existing, strings.Split(rel, string(filepath.Separator))[0])
				_ = os.RemoveAll(top)
			}
		}
	}()
	probe := filepath.Join(dir, ".write-test-"+newID()[:8])
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "ファイルを書けません（書き込みの権限を確かめてください）: " + err.Error(), false
	}
	_, werr := f.Write([]byte("ok"))
	serr := f.Sync()
	cerr := f.Close()
	defer func() { _ = os.Remove(probe) }()
	if werr != nil || serr != nil || cerr != nil {
		return "ファイルを書けません（空き容量と書き込みの権限を確かめてください）。", false
	}
	if got, err := os.ReadFile(probe); err != nil || string(got) != "ok" {
		return "書いたファイルを読み戻せません。", false
	}
	return "書き込めます。", true
}
