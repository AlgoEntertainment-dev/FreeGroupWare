package backup

// バックアップの保存先を選ぶ・確かめる・変える。
//
// 保存先は、この PC の内蔵のドライブ・外付けの HDD／SSD・USB メモリ・許可した NAS（ネットワークの場所）から選ぶ。
// 決める前に、次を確かめて画面に出す（確かめだけでは何も残さない。確かめのために作ったフォルダも片付ける）:
//   - 場所の形（ドライブ名から始まる場所か、\\サーバー\共有。ドライブの直下なら、その下のフォルダにする）
//   - 置けない場所（業務データのフォルダの中・OneDrive・一時フォルダ・Windows のフォルダ・ごみ箱）
//   - 媒体の種類（内蔵・外付け・取り外せる媒体・NAS。NAS は設定ファイルで許可した場所だけ。CD・DVD・RAM ディスクは使わない）
//   - 業務データと同じディスクか（注意として出す）・すでにあるバックアップ（消さずに、そのまま使う）
//   - 空きと、要る容量の見積もり（はじめのバックアップと、世代を残す決まりどおりに続けたときの多いとき）
//   - 書き込み・読み戻し・一時ファイル・上書きしない名前の付け替え（バックアップを置く仕組みがそのまま使えるか）
// 保存先を変えても、前の保存先のバックアップは消さない（片付けは、いまの保存先の中だけ）。

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gyomu/app/internal/datalocation"
	"gyomu/app/internal/timeutil"
)

// 確かめの結果の段階。
const (
	CheckOK   = "ok"
	CheckWarn = "warn"
	CheckNG   = "ng"
)

// 媒体の種類（画面の言葉は MediaLabel）。
const (
	MediaInternal = "internal" // この PC の内蔵のドライブ
	MediaExternal = "external" // 外付けの HDD・SSD・USB メモリ・SD カード
	MediaNetwork  = "network"  // NAS（ネットワークの場所）
	MediaOther    = "other"    // CD・DVD・RAM ディスク・分からない
)

// DefaultDestinationFolder は、ドライブの直下を選んだときに、その下に作るフォルダの名前（DestinationOptions.FolderName が空のとき）。
const DefaultDestinationFolder = "バックアップ"

// DestinationItem は、確かめた結果 1 つ。
type DestinationItem struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Level は ok・warn（使えるが気をつけること）・ng（使えない）
	Level   string `json:"level"`
	Message string `json:"message"`
}

// DestinationCheck は、バックアップの保存先に使えるかを確かめた結果（決める前に画面に出す）。
type DestinationCheck struct {
	// Requested は、選んだ・入れた場所のまま。Path は使う場所（整えたもの。ドライブの直下なら、その下のフォルダ）
	Requested string            `json:"requested"`
	Path      string            `json:"path"`
	OK        bool              `json:"ok"`
	Items     []DestinationItem `json:"items"`
	// Adjusted は、ドライブの直下を選んだので、その下のフォルダにしたこと
	Adjusted bool `json:"adjusted"`
	// Current は、いまの保存先と同じ場所であること
	Current bool       `json:"current"`
	Volume  VolumeInfo `json:"volume"`
	// Media は媒体の種類（MediaInternal など）。MediaLabel は画面に出す言葉
	Media      string `json:"media"`
	MediaLabel string `json:"media_label"`
	// NetworkTarget は、ネットワークの場所の元（\\サーバー\共有。ネットワークドライブのときは、つないだ先）
	NetworkTarget   string `json:"network_target,omitempty"`
	SameDisk        bool   `json:"same_disk"`
	SameDiskWarning string `json:"same_disk_warning,omitempty"`
	// FreeBytes は空き（分からなければ -1）
	FreeBytes int64 `json:"free_bytes"`
	// NeedFirstBytes は、はじめのバックアップに要る見込みの大きさ。NeedSteadyBytes は、世代を残す決まりどおりに作り続けたときの、多いときの大きさ
	NeedFirstBytes  int64               `json:"need_first_bytes"`
	NeedSteadyBytes int64               `json:"need_steady_bytes"`
	Prediction      *CapacityPrediction `json:"prediction,omitempty"`
	// ExistingGenerations・ExistingArchives は、選んだ場所にすでにあるバックアップ（世代・前の形式の書庫）の数。消さずに、そのまま使う
	ExistingGenerations int `json:"existing_generations"`
	ExistingArchives    int `json:"existing_archives"`
	// Tested は、書き込み・読み戻し・一時ファイル・名前の付け替えを試したこと
	Tested    bool   `json:"tested"`
	CheckedAt string `json:"checked_at"`
}

// Problems は、使えない理由（ng の確かめ）の文。
func (c DestinationCheck) Problems() []string {
	var out []string
	for _, it := range c.Items {
		if it.Level == CheckNG {
			out = append(out, it.Label+": "+it.Message)
		}
	}
	return out
}

// DestinationOptions は、保存先の確かめの指定。
type DestinationOptions struct {
	// AllowedNetwork は、保存先にしてよいネットワークの場所（\\サーバー\共有 の形。設定ファイルの backup.allowed_network_paths）
	AllowedNetwork []string
	// FolderName は、ドライブの直下を選んだときに、その下に作るフォルダの名前（空なら DefaultDestinationFolder）
	FolderName string
	// System は、置けない場所を決めるときの環境変数を読む（nil ならこの PC。試験で差し替える）
	System datalocation.System
	// NetworkTarget は、ドライブ（"Z:"）がネットワークの場所につないだドライブなら、つないだ先（\\サーバー\共有）と true を返す
	// （ネットワークの場所だが、つないだ先が分からなければ、空と true）。この PC の中の情報だけで決め、つないだ先へはつながない
	// （nil ならこの PC〈WNetGetConnection・QueryDosDevice〉。試験で差し替える）
	NetworkTarget func(drive string) (target string, network bool)
	// SkipTests は、書き込み・読み戻し・一時ファイル・名前の付け替えを試さない（何も書かないとき）
	SkipTests bool
}

func (o DestinationOptions) withDefaults() DestinationOptions {
	if strings.TrimSpace(o.FolderName) == "" || strings.ContainsAny(o.FolderName, `\/:*?"<>|`) {
		o.FolderName = DefaultDestinationFolder
	}
	if o.NetworkTarget == nil {
		o.NetworkTarget = networkDriveTarget
	}
	return o
}

// unknownNetworkTarget は、ネットワークの場所につないだドライブの、つないだ先が分からないときの文。
const unknownNetworkTarget = "ネットワークドライブのつないだ先（\\\\サーバー\\共有）が分かりません。NAS の場所を \\\\サーバー\\共有\\フォルダ の形で入れてください。"

// networkRedirectors は、ネットワークの場所へ転送する DOS デバイスの行き先の頭（小文字）。
var networkRedirectors = []string{`\device\lanmanredirector\`, `\device\mup\`, `\device\webdavredirector\`, `\device\rdpdr\`,
	`\device\nfsrdr\`, `\device\nfsredirector\`, `\device\vboxminirdr\`, `\device\p9rdr\`}

// dosTargetNetwork は、ドライブの DOS デバイスの行き先（QueryDosDevice）の名前から、ネットワークの場所かを決める（名前を見るだけ。つながない）。
//   - \??\UNC\サーバー\共有… は、\\サーバー\共有… へ subst したドライブ
//   - \Device\LanmanRedirector\;Z:0000000000012345\サーバー\共有 などは、ネットワークの場所につないだドライブ（; で始まる印を除く）
//   - 名前に redirector を含むほかの行き先も、ネットワークの場所とみなす（つないだ先は分からない）
//   - \??\X:\… は、ほかのドライブ（X:）のフォルダへ subst したドライブ（sub にその場所を返す。呼ぶ側が、そのドライブを見直す）
func dosTargetNetwork(t string) (unc string, network bool, sub string) {
	lower := strings.ToLower(t)
	switch {
	case strings.HasPrefix(lower, `\??\unc\`):
		return `\\` + t[len(`\??\UNC\`):], true, ""
	case strings.HasPrefix(t, `\??\`) && len(t) >= 6 && t[5] == ':':
		return "", false, t[len(`\??\`):]
	}
	for _, p := range networkRedirectors {
		if !strings.HasPrefix(lower, p) {
			continue
		}
		rest := t[len(p):]
		for strings.HasPrefix(rest, ";") {
			i := strings.IndexByte(rest, '\\')
			if i < 0 {
				rest = ""
				break
			}
			rest = rest[i+1:]
		}
		if rest == "" {
			return "", true, ""
		}
		return `\\` + rest, true, ""
	}
	if strings.Contains(lower, "redirector") {
		return "", true, ""
	}
	return "", false, ""
}

// isUNC は、\\サーバー\共有 の形か（\\?\・\\.\ の形は含めない）。
func isUNC(p string) bool {
	p = strings.ReplaceAll(p, "/", `\`)
	return strings.HasPrefix(p, `\\`) && !strings.HasPrefix(p, `\\?\`) && !strings.HasPrefix(p, `\\.\`)
}

// isDevicePath は、\\?\・\\.\ の形か。
func isDevicePath(p string) bool {
	p = strings.ReplaceAll(p, "/", `\`)
	return strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`)
}

// driveVolume は、ドライブ名から始まる場所なら、そのドライブ（"E:"）を返す（そうでなければ空）。
func driveVolume(p string) string {
	if v := filepath.VolumeName(p); len(v) == 2 && v[1] == ':' && filepath.IsAbs(p) {
		return strings.ToUpper(v)
	}
	return ""
}

// mediaOf は、ドライブの種類から、媒体の種類と画面の言葉を決める。
func mediaOf(v VolumeInfo) (string, string) {
	switch v.Kind {
	case "remote":
		return MediaNetwork, "NAS（ネットワークの場所）"
	case "removable":
		return MediaExternal, "取り外せる媒体（USB メモリ・SD カードなど）"
	case "fixed":
		if v.External {
			return MediaExternal, "外付けのドライブ（USB などでつないだ HDD・SSD）"
		}
		return MediaInternal, "この PC の内蔵のドライブ"
	case "cdrom":
		return MediaOther, "CD・DVD のドライブ"
	case "ramdisk":
		return MediaOther, "RAM ディスク"
	}
	return MediaOther, "分からない（ドライブが見つかりません）"
}

// allowedNetworkPlace は、ネットワークの場所 target が、許可した場所 allowed のどれかの中か。
func allowedNetworkPlace(target string, allowed []string) bool {
	if !isUNC(target) {
		return false
	}
	for _, a := range allowed {
		a = strings.TrimSpace(a)
		if a == "" || !isUNC(a) {
			continue
		}
		if within(filepath.Clean(target), filepath.Clean(a)) {
			return true
		}
	}
	return false
}

// notAllowedNetwork は、許可していないネットワークの場所（NAS）を断る文。
func notAllowedNetwork(target string) string {
	return "ネットワークの場所（NAS）は、設定ファイルの backup.allowed_network_paths に書いた場所だけ選べます（" + target +
		"）。NAS を使うときは、設定ファイル（config.yaml）に場所を書いてから、選び直してください。"
}

// onDestinationAccess は、保存先の確かめが、選んだ場所に触れ始める直前に呼ぶ（試験で差し替えて、触れたかを確かめる。ふだんは何もしない）。
var onDestinationAccess = func(string) {}

// CheckDestination は、raw をバックアップの保存先に使えるかを確かめる（決める前・変える前に呼ぶ。何も残さない）。
func (m *Manager) CheckDestination(ctx context.Context, raw string, o DestinationOptions) DestinationCheck {
	o = o.withDefaults()
	res := DestinationCheck{Requested: raw, FreeBytes: -1, Items: []DestinationItem{}, CheckedAt: timeutil.NowString()}
	add := func(key, label, level, msg string) {
		res.Items = append(res.Items, DestinationItem{Key: key, Label: label, Level: level, Message: msg})
	}
	finish := func() DestinationCheck {
		res.OK = len(res.Items) > 0
		for _, it := range res.Items {
			if it.Level == CheckNG {
				res.OK = false
			}
		}
		return res
	}
	hasNG := func() bool {
		for _, it := range res.Items {
			if it.Level == CheckNG {
				return true
			}
		}
		return false
	}

	// 1) 場所の形
	p := strings.TrimSpace(raw)
	unc := isUNC(p)
	switch {
	case p == "":
		add("place", "場所の形", CheckNG, "保存先のフォルダを選ぶか、入力してください。")
		return finish()
	case isDevicePath(p):
		add("place", "場所の形", CheckNG, `この形の場所（\\?\・\\.\ で始まるもの）は使えません。ドライブ名から始まる場所か、NAS なら \\サーバー\共有\フォルダ の形で指定してください。`)
		return finish()
	case !unc && driveVolume(p) == "":
		add("place", "場所の形", CheckNG, `ドライブ名から始まる場所（例: E:\バックアップ）か、NAS なら \\サーバー\共有\フォルダ の形で指定してください。`)
		return finish()
	}
	clean := filepath.Clean(p)
	if unc {
		if v := filepath.VolumeName(clean); v == "" || strings.Count(strings.Trim(v, `\`), `\`) < 1 {
			add("place", "場所の形", CheckNG, `NAS の場所は、共有の名前まで入れてください（例: \\nas01\backup\バックアップ）。`)
			return finish()
		}
	} else if vol := driveVolume(clean); clean == vol+`\` || clean == vol {
		// ドライブの直下には置かない（媒体の中がバックアップのファイルでいっぱいにならないように）。その下のフォルダを作って使う
		clean = filepath.Join(vol+`\`, o.FolderName)
		res.Adjusted = true
	}
	res.Path = clean
	res.Current = samePath(clean, m.BackupDir())
	if res.Adjusted {
		add("place", "場所の形", CheckOK, "ドライブの直下には置かず、「"+clean+"」を作って使います。")
	} else {
		add("place", "場所の形", CheckOK, clean)
	}

	// NAS（\\サーバー\共有）と、ネットワークの場所につないだドライブ（Z: など）は、許可した場所かを、その場所に触れる前に決める。
	// ドライブがネットワークの場所につないだものかと、つないだ先は、この PC の中の情報だけで求める（NetworkTarget。つないだ先へはつながない）。
	// 許可していない・つないだ先の分からない場所には、置けない場所・ドライブの種類・空き・すでにあるバックアップも調べない（触れると、
	// 名前の問い合わせ〈DNS〉と SMB の接続で、Windows がその機械へ、この PC の利用者の資格情報〈NTLM〉を送ってしまうため）。
	// 呼ぶ口は、この前に、親機の画面から・管理者・直前の再認証を確かめている（handlers_backup_destination.go）
	network, netTarget := unc, ""
	if unc {
		netTarget = clean
	} else if d := driveVolume(clean); d != "" {
		if t, ok := o.NetworkTarget(d); ok {
			network = true
			if t = strings.TrimSpace(t); t != "" {
				netTarget = filepath.Join(t, strings.TrimPrefix(clean, d))
			}
		}
	}
	if network && (netTarget == "" || !allowedNetworkPlace(netTarget, o.AllowedNetwork)) {
		res.Media, res.MediaLabel, res.NetworkTarget = MediaNetwork, "NAS（ネットワークの場所）", netTarget
		if netTarget == "" {
			add("media", "媒体の種類", CheckNG, unknownNetworkTarget)
		} else {
			add("media", "媒体の種類", CheckNG, notAllowedNetwork(netTarget))
		}
		return finish()
	}
	// ここから、選んだ場所に触れる（試験で差し替えて、触れたかを確かめる）
	onDestinationAccess(clean)

	// 2) 置けない場所
	sys := o.System
	if sys == nil {
		sys = datalocation.DefaultSystem()
	}
	if reason := m.forbiddenBackupDir(clean); reason != "" {
		add("forbidden", "置けない場所", CheckNG, reason)
	} else if reason := datalocation.ForbiddenPlace(clean, sys); reason != "" {
		add("forbidden", "置けない場所", CheckNG, strings.Replace(reason, "使えません", "バックアップの保存先にできません", 1))
	} else {
		add("forbidden", "置けない場所", CheckOK, "業務データのフォルダ・OneDrive・一時フォルダ・Windows のフォルダではありません。")
	}

	// 3) 媒体の種類
	vol := m.volume(clean)
	res.Volume = vol
	res.Media, res.MediaLabel = mediaOf(vol)
	switch vol.Kind {
	case "remote":
		// NAS・ネットワークドライブ（Z: など）: つないだ先の \\サーバー\共有 で決める（触れる前に求めたもの。ここで分からないのは、
		// この PC の中の情報では、ネットワークの場所につないだと分からなかったドライブ）
		target := netTarget
		res.NetworkTarget = target
		switch {
		case target == "":
			add("media", "媒体の種類", CheckNG, unknownNetworkTarget)
		case allowedNetworkPlace(target, o.AllowedNetwork):
			add("media", "媒体の種類", CheckOK, "NAS（ネットワークの場所。設定ファイルで許可した場所です）: "+target)
		default:
			add("media", "媒体の種類", CheckNG, notAllowedNetwork(target))
		}
	case "removable":
		add("media", "媒体の種類", CheckOK, res.MediaLabel+"です。書いたら外して、親機から離れた場所に保管できます。")
	case "fixed":
		add("media", "媒体の種類", CheckOK, res.MediaLabel+"です。")
	case "cdrom", "ramdisk":
		add("media", "媒体の種類", CheckNG, res.MediaLabel+"は、バックアップの保存先にできません。")
	default:
		msg := "ドライブが見つかりません（外付けの媒体なら、つないでから選び直してください）。"
		if vol.Problem != "" {
			msg += "（" + vol.Problem + "）"
		}
		add("media", "媒体の種類", CheckNG, msg)
	}

	// 4) 業務データと同じディスク（使えるが、パソコンの故障・ランサムウェアで一緒に失われる）
	if vol.Kind == "fixed" || vol.Kind == "removable" || vol.Kind == "remote" {
		pl := m.placementOf(clean)
		res.SameDisk, res.SameDiskWarning = pl.SameDisk, pl.Warning
		if pl.SameDisk {
			add("same_disk", "業務データとの関係", CheckWarn, pl.Warning)
		} else {
			add("same_disk", "業務データとの関係", CheckOK, "業務データと別のディスクです（パソコンが壊れても、バックアップは残ります）。")
		}
	}

	// 5) すでにあるバックアップ（消さずに、そのまま使う。同じ媒体へ 2 回めからは、増えた分だけを書く）
	if dirExists(clean) {
		res.ExistingGenerations = len(scanGens(clean))
		if list, err := scanDir(clean); err == nil {
			res.ExistingArchives = len(list)
		}
		if n := res.ExistingGenerations + res.ExistingArchives; n > 0 {
			add("existing", "すでにあるバックアップ", CheckOK, fmt.Sprintf(
				"この場所には、前のバックアップ（世代 %d 個・1 つのファイルの書庫 %d 個）があります。消さずに、そのまま使います。",
				res.ExistingGenerations, res.ExistingArchives))
		}
	}

	// 6) 空きと、要る容量の見積もり
	policy, _ := m.Retention()
	if pred, err := m.predictCapacityAt(ctx, clean, policy); err == nil && pred != nil {
		res.Prediction = pred
		res.NeedSteadyBytes = pred.SteadyBytes
		if len(pred.At) > 0 {
			res.NeedFirstBytes = pred.At[0].Bytes
		}
	}
	if res.NeedFirstBytes <= 0 {
		res.NeedFirstBytes = m.estimateBytes()
	}
	free, ferr := m.freeBytes(clean)
	if ferr == nil {
		res.FreeBytes = int64(free)
	}
	var stored int64
	if res.Prediction != nil {
		stored = res.Prediction.StoredBytes
	}
	switch {
	case ferr != nil:
		add("space", "空きと要る容量", CheckWarn, "空きを調べられませんでした（媒体がつながっているかを確かめてください）。")
	case res.FreeBytes < res.NeedFirstBytes+destReserve && res.ExistingGenerations == 0:
		add("space", "空きと要る容量", CheckNG, fmt.Sprintf("空きが足りません（空き %s・はじめのバックアップに要る見込み %s）。空きの多い媒体を選んでください。",
			humanBytes(uint64(res.FreeBytes)), humanBytes(uint64(res.NeedFirstBytes+destReserve))))
	case res.NeedSteadyBytes > 0 && res.FreeBytes+stored < res.NeedSteadyBytes:
		add("space", "空きと要る容量", CheckWarn, fmt.Sprintf(
			"はじめは足りますが、世代を残す決まり（%s）どおりに続けると、多いときでおよそ %s 要る見込みです（空き %s）。空きの多い媒体をおすすめします。",
			policyText(policy), humanBytes(uint64(res.NeedSteadyBytes)), humanBytes(uint64(res.FreeBytes))))
	default:
		msg := fmt.Sprintf("空き %s（はじめのバックアップ およそ %s", humanBytes(uint64(res.FreeBytes)), humanBytes(uint64(res.NeedFirstBytes)))
		if res.NeedSteadyBytes > 0 {
			msg += fmt.Sprintf("・続けたときの多いとき およそ %s", humanBytes(uint64(res.NeedSteadyBytes)))
		}
		add("space", "空きと要る容量", CheckOK, msg+"）")
	}

	// 7) 書き込み・読み戻し・一時ファイル・名前の付け替え（ここまでに使えない理由が無いときだけ試す）
	if !o.SkipTests && !hasNG() {
		res.Tested = true
		probeDestination(clean, add)
	}
	return finish()
}

// probeDestination は、保存先で、バックアップを置く仕組み（一時ファイルに書いて同期し、読み戻して照らしてから、上書きしない名前の付け替えで置く）が
// そのまま使えるかを試す。試したものと、試すために作ったフォルダは片付ける。
func probeDestination(dir string, add func(key, label, level, msg string)) {
	created, err := makeDirs(dir)
	if err != nil {
		f := writeFailure("保存先のフォルダを作る", err)
		add("write", "書き込み", CheckNG, f.Message+" "+f.Remedy)
		return
	}
	defer removeCreated(created)
	tmp, err := os.MkdirTemp(dir, ".gyomu-check-")
	if err != nil {
		f := writeFailure("作業用のフォルダを作る", err)
		add("temp", "一時ファイル", CheckNG, f.Message+" "+f.Remedy)
		return
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	add("temp", "一時ファイル", CheckOK, "作業用のフォルダを作れました（試したあとで片付けます）。")

	data := make([]byte, 64<<10)
	_, _ = rand.Read(data)
	want := sha256.Sum256(data)
	part := filepath.Join(tmp, "probe"+partialMarker+"check")
	if err := writeFileNew(part, data); err != nil {
		f := writeFailure("保存先に書き込む", err)
		add("write", "書き込み", CheckNG, f.Message+" "+f.Remedy)
		return
	}
	add("write", "書き込み", CheckOK, "試しのファイル（64 KB）を書いて、媒体へ書き切りました。")

	got, err := os.ReadFile(part)
	switch {
	case err != nil:
		f := writeFailure("書いたファイルを読み戻す", err)
		add("read", "読み戻し", CheckNG, f.Message+" "+f.Remedy)
		return
	case sha256.Sum256(got) != want || !bytes.Equal(got, data):
		add("read", "読み戻し", CheckNG, "書いた中身を読み戻すと、違っていました（媒体の故障の可能性があります）。別の媒体を選んでください。")
		return
	}
	add("read", "読み戻し", CheckOK, "書いた中身を読み戻して、同じであることを確かめました。")

	final := filepath.Join(tmp, "probe.bin")
	if err := renameNoReplace(part, final); err != nil {
		f := writeFailure("書き終えたファイルに名前を付ける", err)
		add("rename", "名前の付け替え", CheckNG, f.Message+" "+f.Remedy)
		return
	}
	if !isFile(final) || exists(part) {
		add("rename", "名前の付け替え", CheckNG, "名前を付け替えたファイルが見つかりません（この場所では、バックアップを安全に置けません）。")
		return
	}
	// 同じ名前のファイルがあるときは、上書きせずに断ること（書き終えたバックアップを、途中のもので上書きしないため）
	other := filepath.Join(tmp, "other"+partialMarker+"check")
	if err := writeFileNew(other, []byte("x")); err == nil {
		switch err := renameNoReplace(other, final); {
		case err == nil:
			add("rename", "名前の付け替え", CheckNG, "同じ名前のファイルを上書きしてしまいます（上書きしない名前の付け替えができない場所です）。別の場所を選んでください。")
			return
		case !isExistError(err):
			add("rename", "名前の付け替え", CheckWarn, "同じ名前のファイルがあるときの断り方を確かめられませんでした（"+err.Error()+"）。")
			return
		}
	}
	add("rename", "名前の付け替え", CheckOK, "書き終えたファイルに、上書きしない名前の付け替えで名前を付けられます（書いている途中のものを、できあがりと扱わないための仕組みです）。")
}

// writeFileNew は、新しいファイルに書いて同期する（同じ名前があれば誤り）。
func writeFileNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if serr != nil {
		return serr
	}
	return cerr
}

// policyText は、世代を残す決まりの書き方（例: 毎日 7・毎週 4・毎月 3）。
func policyText(p RetentionPolicy) string {
	return fmt.Sprintf("毎日 %d・毎週 %d・毎月 %d", p.Daily, p.Weekly, p.Monthly)
}

// SetDestination は、保存先を raw に変える（確かめをもう一度すべてしてから。通らなければ変えない）。
// 前の保存先のバックアップは消さない（片付けは、いまの保存先の中だけ）。
func (m *Manager) SetDestination(ctx context.Context, raw string, o DestinationOptions) (DestinationCheck, error) {
	o.SkipTests = false
	chk := m.CheckDestination(ctx, raw, o)
	if !chk.OK {
		return chk, &Error{Kind: KindInvalid, Message: "この場所は、バックアップの保存先にできません。", Remedy: strings.Join(chk.Problems(), " ")}
	}
	if err := os.MkdirAll(chk.Path, 0o700); err != nil {
		return chk, writeFailure("保存先のフォルダを作る", err)
	}
	h := probeDest(chk.Path)
	if !h.OK {
		return chk, &Error{Kind: h.Kind, Message: h.Problem, Remedy: h.Remedy}
	}
	m.mu.Lock()
	m.dir, m.health = chk.Path, h
	m.mu.Unlock()
	return chk, nil
}
