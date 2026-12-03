// Package config は設定ファイルと環境変数から実行時設定を読み込む。
//
// 設定は、組み込みの既定値 → 設定ファイル（config.yaml）→ 環境変数（GYOMU_*）の順に重ねる。
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"gyomu/app/internal/branding"
)

// Config はアプリ全体の設定。
type Config struct {
	Branding        BrandingSection `yaml:"branding"`
	Network         NetworkSection  `yaml:"network"`
	Session         SessionSection  `yaml:"session"`
	Storage         StorageSection  `yaml:"storage"`
	Backup          BackupSection   `yaml:"backup"`
	FileScan        FileScanSection `yaml:"file_scan"` // 受け取るファイルのウイルスの検査
	CompanyDefaults CompanySection  `yaml:"company_defaults"`
	// 前の版の config.yaml にある cloud:・ai:・ads: と file_scan.clamd_address などの、無くした設定の項目は、読み飛ばす（エラーにしない）
	Log LogSection `yaml:"log"`

	// DrainSeconds は、止めるとき（Ctrl+C・終了の合図）に、受け付け済みの登録・変更と長い作業の終わりを待つ長さ（秒。0〜600）。
	// GYOMU_DRAIN_SECONDS。書いていなければ DefaultDrainSeconds。DrainSecondsRaw は読んだままの値
	DrainSeconds    int    `yaml:"-"`
	DrainSecondsRaw string `yaml:"-"`

	// 以下は読み込み後に組み立てる派生値（YAML には現れない）
	Brand      branding.Branding `yaml:"-"`
	SourcePath string            `yaml:"-"`
}

type BrandingSection struct {
	DisplayName string `yaml:"display_name"`
	ShortName   string `yaml:"short_name"`
	ThemeColor  string `yaml:"theme_color"`
}

type NetworkSection struct {
	Port int `yaml:"port"`
	// "localhost"（親機のみ）または "lan"（社内 LAN へ公開）
	Expose                string `yaml:"expose"`
	RestrictToLocalSubnet bool   `yaml:"restrict_to_local_subnet"`
	HTTPSEnabled          bool   `yaml:"https_enabled"`

	// ExposeSource は、Expose をどこで決めたか（ExposeFrom*。読み込みの後に決まる。YAML には現れない）。
	ExposeSource string `yaml:"-"`
}

// 公開範囲（network.expose）をどこで決めたか。優先順位は 環境変数 ＞ 管理者が画面で保存した値 ＞ config.yaml ＞ 既定値。
const (
	ExposeFromDefault = "default"
	ExposeFromConfig  = "config"
	ExposeFromAdmin   = "admin"
	ExposeFromEnv     = "env"
)

type SessionSection struct {
	IdleTimeoutMinutes int `yaml:"idle_timeout_minutes"`
	MaxLoginFailures   int `yaml:"max_login_failures"`
	LockoutMinutes     int `yaml:"lockout_minutes"`
}

type StorageSection struct {
	DataDir              string   `yaml:"data_dir"`
	BackupDir            string   `yaml:"backup_dir"`
	AttachmentMaxMB      int      `yaml:"attachment_max_mb"`
	AttachmentAllowedExt []string `yaml:"attachment_allowed_ext"`
	// SharedDocumentMaxMB は共有資料 1 ファイルの上限（MB。既定 50・最大 500）。形式は共有資料の決まり（documents）で決める
	SharedDocumentMaxMB int `yaml:"shared_document_max_mb"`

	// 以下は読み込みの後に決まる（YAML には現れない）
	// DataDirExplicit は、置き場を設定ファイルか環境変数（GYOMU_DATA_DIR）で決めていること（開発・試験）。
	// このときは保存場所の記録（datalocation）を使わず、画面からも移さない）
	DataDirExplicit bool `yaml:"-"`
	// BackupDirExplicit は、バックアップの保存先を設定ファイルで決めていること
	BackupDirExplicit bool `yaml:"-"`
	// Layout は置き場の中の並び（"" は前の版の並び: data\gyomu.db・data\attachments。"v2" は database・attachments・shared-documents・backups）。
	// datalocation.LayoutV2 と同じ値
	Layout string `yaml:"-"`
}

// LayoutV2 は、新しい置き場の並び（datalocation.LayoutV2 と同じ値）。
const LayoutV2 = "v2"

type BackupSection struct {
	Enabled bool   `yaml:"enabled"`
	DailyAt string `yaml:"daily_at"`
	// KeepGenerations は、前の形式（1 つのファイルの書庫）で作るときの世代の数（いまの世代の置き場では Retention を使う）
	KeepGenerations int  `yaml:"keep_generations"`
	Encrypt         bool `yaml:"encrypt"`
	// Retention は、世代を残す決まり（毎日・毎週・毎月にいくつ残すか。既定 7・4・3。画面で決めたら、画面の決めが優先）
	Retention BackupRetentionSection `yaml:"retention"`
	// AllowedNetworkPaths は、バックアップの保存先に選んでよいネットワークの場所（NAS。\\サーバー\共有 の形）。
	// ここに書いた場所（とその下）だけを、画面から保存先に選べる。空なら、ネットワークの場所は選べない。画面・API からは変えられない
	AllowedNetworkPaths []string `yaml:"allowed_network_paths"`
}

// BackupRetentionSection は、世代を残す決まり。
type BackupRetentionSection struct {
	Daily   int `yaml:"daily"`
	Weekly  int `yaml:"weekly"`
	Monthly int `yaml:"monthly"`
}

// FileScanSection は、受け取るファイル（添付・共有資料・復元で戻すファイル）のウイルスの検査の設定。
//
// 検査を省く設定は無い。検査器が無い・止まっている・時間切れ・失敗のときは、ファイルを受け付けない。
type FileScanSection struct {
	// Scanner は検査器: "defender"（既定。Microsoft Defender の MpCmdRun.exe）・"command"（ほかのウイルス対策ソフトの検査の命令）
	Scanner string `yaml:"scanner"`
	// DefenderPath は MpCmdRun.exe の場所（任意。空なら、いちばん新しい版の場所を探す）
	DefenderPath string `yaml:"defender_path"`
	// Name は、scanner: command のときの検査器の名前（画面と記録に出す。例 ClamAV）
	Name string `yaml:"name"`
	// Command は、scanner: command のときの検査の命令（実行ファイルの絶対パス）
	Command string `yaml:"command"`
	// Args は検査の命令の引数。{file} を、検査するファイル（またはフォルダ）の場所に置き換える（シェルは通さない）
	Args []string `yaml:"args"`
	// CleanExitCodes・InfectedExitCodes は、安全・見つけたを表す終了コード（既定 [0]・[1]）。ほかの終了コードは失敗として受け付けない
	CleanExitCodes    []int `yaml:"clean_exit_codes"`
	InfectedExitCodes []int `yaml:"infected_exit_codes"`
	// VersionArgs は、エンジンと定義の版を表示するための引数（任意。例 ["--version"]）
	VersionArgs []string `yaml:"version_args"`
	// TimeoutSeconds は、1 回の検査の時間の上限（秒。既定 60・最大 600）。超えたら受け付けない
	TimeoutSeconds int `yaml:"timeout_seconds"`
}

// 検査器の種類（file_scan.scanner）。
const (
	ScannerDefender = "defender"
	ScannerCommand  = "command"
)

// normalize は、ウイルスの検査の設定を確かめて整える。誤りは起動の前に止める。
func (f *FileScanSection) normalize() error {
	f.Scanner = strings.ToLower(strings.TrimSpace(f.Scanner))
	switch f.Scanner {
	case "":
		f.Scanner = ScannerDefender
	case ScannerDefender, ScannerCommand:
	case "clamd":
		return fmt.Errorf("file_scan.scanner が clamd になっています。この版は clamd を使えません。"+
			"%q（Microsoft Defender。おすすめ）か %q（ほかのウイルス対策ソフトの命令）に直してください", ScannerDefender, ScannerCommand)
	default:
		return fmt.Errorf("file_scan.scanner が正しくありません: %q（%q か %q を指定してください。検査を省く設定はありません）",
			f.Scanner, ScannerDefender, ScannerCommand)
	}
	if f.TimeoutSeconds <= 0 {
		f.TimeoutSeconds = 60
	}
	if f.TimeoutSeconds > 600 {
		return fmt.Errorf("file_scan.timeout_seconds が大きすぎます: %d（600 以下で指定してください）", f.TimeoutSeconds)
	}
	if len(f.CleanExitCodes) == 0 {
		f.CleanExitCodes = []int{0}
	}
	if len(f.InfectedExitCodes) == 0 {
		f.InfectedExitCodes = []int{1}
	}
	if f.Scanner != ScannerCommand {
		return nil
	}
	if !filepath.IsAbs(f.Command) {
		return fmt.Errorf("file_scan.command には、検査の命令（実行ファイル）の絶対パスを指定してください")
	}
	hasFile := false
	for _, a := range f.Args {
		hasFile = hasFile || strings.Contains(a, "{file}")
	}
	if !hasFile {
		return fmt.Errorf("file_scan.args に、検査するファイルの場所を表す {file} を入れてください")
	}
	for _, c := range f.CleanExitCodes {
		for _, i := range f.InfectedExitCodes {
			if c == i {
				return fmt.Errorf("file_scan の clean_exit_codes と infected_exit_codes に、同じ終了コード %d があります", c)
			}
		}
	}
	return nil
}

type CompanySection struct {
	Timezone   string `yaml:"timezone"`
	Currency   string `yaml:"currency"`
	DateFormat string `yaml:"date_format"`
}

type LogSection struct {
	Level    string `yaml:"level"`
	KeepDays int    `yaml:"keep_days"`
}

// 止めるときに、受け付け済みの作業の終わりを待つ長さ（秒）の既定と上限（GYOMU_DRAIN_SECONDS）。
const (
	DefaultDrainSeconds = 20
	MaxDrainSeconds     = 600
)

// 公開範囲の定数
const (
	ExposeLocalhost = "localhost"
	ExposeLAN       = "lan"
)

// Default は設定ファイルが無い場合の既定値を返す。
func Default() Config {
	return Config{
		Network: NetworkSection{
			Port:                  8765,
			Expose:                ExposeLocalhost,
			RestrictToLocalSubnet: true,
			HTTPSEnabled:          false,
			ExposeSource:          ExposeFromDefault,
		},
		Session: SessionSection{
			IdleTimeoutMinutes: 720,
			MaxLoginFailures:   5,
			LockoutMinutes:     15,
		},
		Storage: StorageSection{
			AttachmentMaxMB: 20,
			// マクロを入れられる古い Office（.xls・.doc）と、中に何でも入れられる圧縮ファイル（.zip）は、初期の状態では受け付けない
			// （足すのは管理者が設定ファイルで明示したときだけ。そのときも中身とウイルスの検査は省かない）
			AttachmentAllowedExt: []string{
				".pdf", ".jpg", ".jpeg", ".png", ".gif",
				".xlsx", ".docx", ".csv", ".txt",
			},
		},
		FileScan: FileScanSection{Scanner: ScannerDefender, TimeoutSeconds: 60},
		Backup: BackupSection{
			Enabled:         true,
			DailyAt:         "22:00",
			KeepGenerations: 14,
			Encrypt:         false,
			Retention:       BackupRetentionSection{Daily: 7, Weekly: 4, Monthly: 3},
		},
		CompanyDefaults: CompanySection{
			Timezone:   "Asia/Tokyo",
			Currency:   "JPY",
			DateFormat: "YYYY/MM/DD",
		},
		Log: LogSection{Level: "info", KeepDays: 30},
	}
}

// Load は設定を読み込む。
//
// 優先順位（後のものが勝つ）:
//  1. 組み込みの既定値
//  2. 設定ファイル config.yaml
//  3. 環境変数（GYOMU_*）
//
// 設定ファイルが見つからない場合はエラーにしない。既定値で起動できることを重視する
// （初回起動時に設定ファイルが無いのは正常な状態のため）。
func Load(explicitPath string) (Config, error) {
	cfg := Default()

	path := explicitPath
	if path == "" {
		path = os.Getenv(branding.EnvPrefix + "CONFIG")
	}
	if path == "" {
		path = findConfigFile()
	}

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return cfg, fmt.Errorf("設定ファイル %s を読み込めません: %w", path, err)
		}
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return cfg, fmt.Errorf("設定ファイル %s の書式が正しくありません: %w", path, err)
		}
		cfg.SourcePath = path
		if yamlSetsExpose(data) {
			cfg.Network.ExposeSource = ExposeFromConfig
		}
	}
	cfg.Storage.DataDirExplicit = strings.TrimSpace(cfg.Storage.DataDir) != ""
	cfg.Storage.BackupDirExplicit = strings.TrimSpace(cfg.Storage.BackupDir) != ""

	cfg.applyEnv()
	if err := cfg.normalize(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// findConfigFile は既定の場所から設定ファイルを探す。
func findConfigFile() string {
	candidates := []string{}

	// 1) 実行ファイルと同じ場所（可搬な使い方）
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "config.yaml"))
	}
	// 2) カレントディレクトリ（開発時）
	candidates = append(candidates, "config.yaml")
	// 3) %ProgramData%\Gyomu\config\config.yaml（インストール時の正規の場所）
	if pd := os.Getenv("ProgramData"); pd != "" {
		candidates = append(candidates, filepath.Join(pd, branding.DataDirName, "config", "config.yaml"))
	}

	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// applyEnv は環境変数による上書きを適用する。
func (c *Config) applyEnv() {
	env := func(key string) string {
		return strings.TrimSpace(os.Getenv(branding.EnvPrefix + key))
	}

	if v := env("PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Network.Port = n
		}
	}
	if v := env("EXPOSE"); v != "" {
		c.Network.Expose = v
		c.Network.ExposeSource = ExposeFromEnv
	}
	if v := env("DATA_DIR"); v != "" {
		c.Storage.DataDir = v
		c.Storage.DataDirExplicit = true
	}
	if v := env("LOG_LEVEL"); v != "" {
		c.Log.Level = v
	}

	// 止めるときに、受け付け済みの登録・変更と長い作業（書き出し・ファイルの取り出し）の終わりを待つ長さ（秒）
	c.DrainSecondsRaw = env("DRAIN_SECONDS")

	// ウイルスの検査器
	if v := env("FILESCAN_SCANNER"); v != "" {
		c.FileScan.Scanner = v
	}
}

// yamlSetsExpose は、設定ファイルに network.expose が書かれているかを返す（既定値と同じ値でも「書いた」と扱う）。
func yamlSetsExpose(data []byte) bool {
	var probe struct {
		Network struct {
			Expose *string `yaml:"expose"`
		} `yaml:"network"`
	}
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return false
	}
	return probe.Network.Expose != nil
}

// ApplyAdminExpose は、管理者が「接続設定」の画面で保存した公開範囲（DB の network.expose）を反映する。起動のときに呼ぶ。
//
// 優先順位は 環境変数 GYOMU_EXPOSE ＞ 管理者が画面で保存した値 ＞ config.yaml ＞ 既定値（この端末のみ）。
// 待ち受ける場所は起動のときに決まるため、画面で変えたら起動し直す（画面と起動の表示で案内する）。
// 値が空（まだ保存していない）・正しくないときは何もしない（起動は止めない）。
// 反映したら true を返す。
func (c *Config) ApplyAdminExpose(saved string) bool {
	if c.Network.ExposeSource == ExposeFromEnv {
		return false
	}
	switch saved {
	case ExposeLocalhost, ExposeLAN:
		c.Network.Expose = saved
		c.Network.ExposeSource = ExposeFromAdmin
		return true
	}
	return false
}

// ApplyAdminHTTPS は、管理者が「接続設定」の画面で保存した「社内 LAN の HTTPS を使う」（"true"・"false"）を入れる。
// 入れたら true。
func (c *Config) ApplyAdminHTTPS(saved string) bool {
	switch saved {
	case "true":
		c.Network.HTTPSEnabled = true
		return true
	case "false":
		c.Network.HTTPSEnabled = false
		return true
	}
	return false
}

// LANHTTPS は、社内 LAN の待ち受けを HTTPS にするかを返す（社内 LAN へ公開していて、HTTPS を使うと決めているとき。
// この端末〈localhost〉の http はそのまま）。
func (c Config) LANHTTPS() bool {
	return c.Network.Expose == ExposeLAN && c.Network.HTTPSEnabled
}

// normalize は値の検証と派生値の組み立てを行う。
func (c *Config) normalize() error {
	if c.Network.Port <= 0 || c.Network.Port > 65535 {
		return fmt.Errorf("network.port が正しくありません: %d（1〜65535 で指定してください）", c.Network.Port)
	}

	switch c.Network.Expose {
	case ExposeLocalhost, ExposeLAN:
	case "":
		c.Network.Expose = ExposeLocalhost
	default:
		return fmt.Errorf("network.expose が正しくありません: %q（%q または %q を指定してください）",
			c.Network.Expose, ExposeLocalhost, ExposeLAN)
	}

	c.DrainSeconds = DefaultDrainSeconds
	if raw := strings.TrimSpace(c.DrainSecondsRaw); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > MaxDrainSeconds {
			return fmt.Errorf("GYOMU_DRAIN_SECONDS は 0〜%d（秒）にしてください（指定: %q）", MaxDrainSeconds, raw)
		}
		c.DrainSeconds = n
	}

	if c.Session.IdleTimeoutMinutes <= 0 {
		c.Session.IdleTimeoutMinutes = 720
	}
	if c.Session.MaxLoginFailures <= 0 {
		c.Session.MaxLoginFailures = 5
	}
	if c.Session.LockoutMinutes <= 0 {
		c.Session.LockoutMinutes = 15
	}
	if c.Storage.AttachmentMaxMB <= 0 {
		c.Storage.AttachmentMaxMB = 20
	}
	if c.Storage.SharedDocumentMaxMB <= 0 {
		c.Storage.SharedDocumentMaxMB = 50
	}
	if c.Storage.SharedDocumentMaxMB > 500 {
		return fmt.Errorf("storage.shared_document_max_mb が大きすぎます: %d（500 以下で指定してください）", c.Storage.SharedDocumentMaxMB)
	}
	if c.Backup.KeepGenerations <= 0 {
		c.Backup.KeepGenerations = 14
	}
	// 世代を残す決まり（毎日は 1 以上。0・負の数は既定に戻す。毎週・毎月の 0 は「残さない」）
	if c.Backup.Retention.Daily <= 0 {
		c.Backup.Retention.Daily = 7
	}
	if c.Backup.Retention.Weekly < 0 {
		c.Backup.Retention.Weekly = 4
	}
	if c.Backup.Retention.Monthly < 0 {
		c.Backup.Retention.Monthly = 3
	}

	// 添付ファイルの拡張子は小文字・先頭ドット付きに揃える
	for i, ext := range c.Storage.AttachmentAllowedExt {
		e := strings.ToLower(strings.TrimSpace(ext))
		if e != "" && !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		c.Storage.AttachmentAllowedExt[i] = e
	}
	if err := c.FileScan.normalize(); err != nil {
		return err
	}

	// 保存先の解決
	if c.Storage.DataDir == "" {
		c.Storage.DataDir = DefaultDataDir()
	}
	abs, err := filepath.Abs(c.Storage.DataDir)
	if err != nil {
		return fmt.Errorf("storage.data_dir を解決できません: %w", err)
	}
	c.Storage.DataDir = abs

	if c.Storage.BackupDir == "" {
		c.Storage.BackupDir = filepath.Join(c.Storage.DataDir, "backups")
	} else if abs, err := filepath.Abs(c.Storage.BackupDir); err == nil {
		c.Storage.BackupDir = abs
	}

	// 表示名の組み立て（既定値 → 設定ファイルの順に重ねる）
	c.Brand = branding.Defaults().Apply(
		c.Branding.DisplayName,
		c.Branding.ShortName,
		c.Branding.ThemeColor,
	)

	return nil
}

// DefaultDataDir はデータの既定の保存先を返す。
//
// フォルダ名に製品名を使わないのは意図的。
// 製品名が変わってもここが動かないため、既存インストールのデータ移行が起きない。
func DefaultDataDir() string {
	if pd := os.Getenv("ProgramData"); pd != "" {
		return filepath.Join(pd, branding.DataDirName)
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "."+branding.TechnicalID)
	}
	return filepath.Join(".", branding.DataDirName)
}

// ControlDir は、保存場所の記録・設定ファイル・ログを置く決まった場所（%ProgramData%\Gyomu。技術の識別子の場所で、製品名が変わっても動かない）。
func ControlDir() string { return DefaultDataDir() }

// DefaultNewDataRoot は、はじめての起動で勧める業務データの保存場所（%ProgramData%\<会社>\<製品>\data）。
// 一度決めたら、場所は記録（datalocation）で持つため、製品名が変わってもデータは動かない。
func DefaultNewDataRoot(b branding.Branding) string {
	base := os.Getenv("ProgramData")
	if base == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = home
		} else {
			base = "."
		}
	}
	return filepath.Join(base, NewDataRootSuffix(b))
}

// NewDataRootSuffix は、勧める保存場所の、ドライブ・%ProgramData% の下の部分（<会社>\<製品>\data）。
// ほかの内蔵ドライブを選ぶときの候補（D:\<会社>\<製品>\data）にも使う。
func NewDataRootSuffix(b branding.Branding) string {
	vendor, product := strings.TrimSpace(b.VendorDirName), strings.TrimSpace(b.ProductDirName)
	if vendor == "" {
		vendor = branding.DataDirName
	}
	if product == "" {
		product = branding.DataDirName
	}
	return filepath.Join(vendor, product, "data")
}

// UseLocation は、決まった業務データの保存場所（datalocation）を使う。
// バックアップの保存先を設定ファイルで決めていなければ、置き場の backups にする。
func (c *Config) UseLocation(root, layout string) {
	c.Storage.DataDir = root
	if layout == LayoutV2 {
		c.Storage.Layout = LayoutV2
	} else {
		c.Storage.Layout = ""
	}
	if !c.Storage.BackupDirExplicit {
		c.Storage.BackupDir = filepath.Join(root, "backups")
	}
}

// DatabasePath は SQLite ファイルのパスを返す。
func (c Config) DatabasePath() string {
	if c.Storage.Layout == LayoutV2 {
		return filepath.Join(c.Storage.DataDir, "database", branding.DatabaseFileName)
	}
	return filepath.Join(c.Storage.DataDir, "data", branding.DatabaseFileName)
}

// AttachmentDir は添付ファイルの保存先を返す。
func (c Config) AttachmentDir() string {
	if c.Storage.Layout == LayoutV2 {
		return filepath.Join(c.Storage.DataDir, "attachments")
	}
	return filepath.Join(c.Storage.DataDir, "data", "attachments")
}

// SharedDocumentDir は共有資料のファイルの保存先を返す（版はすべてここに残る）。
func (c Config) SharedDocumentDir() string {
	if c.Storage.Layout == LayoutV2 {
		return filepath.Join(c.Storage.DataDir, "shared-documents")
	}
	return filepath.Join(c.Storage.DataDir, "data", "shared-documents")
}

// MailAttachmentDir は社内メールの添付の保存先を返す（メール 1 通に 1 つの実体）。
func (c Config) MailAttachmentDir() string {
	if c.Storage.Layout == LayoutV2 {
		return filepath.Join(c.Storage.DataDir, "mail-attachments")
	}
	return filepath.Join(c.Storage.DataDir, "data", "mail-attachments")
}

// QuarantineDir は、受け取ったファイルを検査が終わるまで置く隔離の場所を返す（HTTP では配らない。バックアップにも入れない）。
func (c Config) QuarantineDir() string {
	if c.Storage.Layout == LayoutV2 {
		return filepath.Join(c.Storage.DataDir, "quarantine")
	}
	return filepath.Join(c.Storage.DataDir, "data", "quarantine")
}

// SearchIndexDir は、横断検索の索引（search/index-<世代>.db）の置き場を返す。
// 業務の DB から作り直せる派生データなので、バックアップ・保存場所の移動には入れない（無ければ作り直す）。
func (c Config) SearchIndexDir() string {
	if c.Storage.Layout == LayoutV2 {
		return filepath.Join(c.Storage.DataDir, "search")
	}
	return filepath.Join(c.Storage.DataDir, "data", "search")
}

// SharedDocumentMaxBytes は共有資料 1 ファイルの上限をバイト数で返す。
func (c Config) SharedDocumentMaxBytes() int64 {
	return int64(c.Storage.SharedDocumentMaxMB) * 1024 * 1024
}

// LogDir はログの保存先を返す（新しい並びでは、業務データではないため、決まった場所に置く）。
func (c Config) LogDir() string {
	if c.Storage.Layout == LayoutV2 {
		return filepath.Join(ControlDir(), "logs")
	}
	return filepath.Join(c.Storage.DataDir, "logs")
}

// ListenAddress は待ち受けアドレスを返す。
//
// 既定では 127.0.0.1 にのみ束ねる。社内 LAN へ公開するのは、
// 管理者が危険性を理解したうえで明示的に有効化した場合だけ。
func (c Config) ListenAddress() string {
	if c.Network.Expose == ExposeLAN {
		return fmt.Sprintf("0.0.0.0:%d", c.Network.Port)
	}
	return fmt.Sprintf("127.0.0.1:%d", c.Network.Port)
}

// AttachmentMaxBytes は添付ファイルの上限をバイト数で返す。
func (c Config) AttachmentMaxBytes() int64 {
	return int64(c.Storage.AttachmentMaxMB) * 1024 * 1024
}

// IsExtensionAllowed は添付ファイルの拡張子が許可されているかを返す。
func (c Config) IsExtensionAllowed(ext string) bool {
	e := strings.ToLower(strings.TrimSpace(ext))
	for _, allowed := range c.Storage.AttachmentAllowedExt {
		if allowed == e {
			return true
		}
	}
	return false
}
