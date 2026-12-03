//go:build windows

package winenv

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"syscall"
	"time"
)

// New は Windows 用の実装を返す。
func New() Environment { return &windowsEnv{} }

type windowsEnv struct{}

func (e *windowsEnv) Platform() string { return "windows" }
func (e *windowsEnv) Supported() bool  { return true }

// IsElevated は管理者権限で動作しているかを調べる。
//
// 確実な判定として、管理者にしか開けない領域への書き込みを試す。
// API を直接叩くより移植性が高く、実際の権限を反映する。
func (e *windowsEnv) IsElevated() bool {
	// \\.\PHYSICALDRIVE0 は管理者のみが開ける
	f, err := os.Open("\\\\.\\PHYSICALDRIVE0")
	if err == nil {
		_ = f.Close()
		return true
	}
	return false
}

// createNoWindow は、コンソールの窓を作らずに起動する印（CREATE_NO_WINDOW）。
const createNoWindow = 0x08000000

// run はコマンドを実行し、標準出力と標準エラーをまとめて返す。
func run(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	// アプリは窓を出さずに動くため、呼ぶコマンド（netsh・schtasks・PowerShell）の黒い画面も出さない（CREATE_NO_WINDOW）
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ---------------------------------------------------------------------------
// 自動起動
// ---------------------------------------------------------------------------

func (e *windowsEnv) AutostartStatus(ctx context.Context, name string) (AutostartInfo, error) {
	taskName := sanitizeName(name)

	out, err := run(ctx, "schtasks", "/Query", "/TN", taskName)
	if err == nil && strings.Contains(out, taskName) {
		return AutostartInfo{Enabled: true, Method: "task", Name: taskName}, nil
	}

	// タスクが無ければレジストリの Run を確認する
	out, err = run(ctx, "reg", "query",
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, "/v", taskName)
	if err == nil && strings.Contains(out, taskName) {
		return AutostartInfo{Enabled: true, Method: "registry", Name: taskName}, nil
	}

	return AutostartInfo{Enabled: false, Name: taskName}, nil
}

func (e *windowsEnv) EnableAutostart(ctx context.Context, name, exePath string) error {
	taskName := sanitizeName(name)
	if exePath == "" {
		return fmt.Errorf("実行ファイルの場所が分かりません")
	}

	// まずタスクスケジューラを試す（ログオン時に起動。通常の権限・実行の時間の上限なし。インストーラと同じ登録の仕方）。
	// schtasks /Create は実行の時間の上限を既定の 72 時間にするため、動き続けるアプリが 3 日で止まる。PowerShell で登録する
	out, err := run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", AutostartTaskScript(taskName, exePath))
	if err == nil {
		recordRegistration(RegTask, taskName)
		return nil
	}

	// 権限などで失敗した場合はレジストリの Run で代替する
	_, regErr := run(ctx, "reg", "add",
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`,
		"/v", taskName, "/t", "REG_SZ", "/d", `"`+exePath+`" `+AutostartArgument, "/f")
	if regErr == nil {
		// 利用者の Run はその利用者の HKCU にあるため、SID と一緒に記録する（アンインストールは HKU\<SID> から消す）
		if u, err := user.Current(); err == nil {
			recordRegistration(RegRun, u.Uid, taskName)
		}
		return nil
	}

	return fmt.Errorf("自動起動を設定できませんでした。\n"+
		"タスクスケジューラ: %v (%s)\nレジストリ: %v",
		err, strings.TrimSpace(out), regErr)
}

func (e *windowsEnv) DisableAutostart(ctx context.Context, name string) error {
	taskName := sanitizeName(name)

	// どちらも消す（片方だけ残ると自動起動が止まらない）
	_, taskErr := run(ctx, "schtasks", "/Delete", "/F", "/TN", taskName)
	_, regErr := run(ctx, "reg", "delete",
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, "/v", taskName, "/f")

	// もともと存在しない場合もエラーになるため、状態を見て判断する
	info, err := e.AutostartStatus(ctx, name)
	if err == nil && !info.Enabled {
		return nil
	}
	return fmt.Errorf("自動起動を解除できませんでした。タスク: %v / レジストリ: %v", taskErr, regErr)
}

// ---------------------------------------------------------------------------
// ファイアウォール
// ---------------------------------------------------------------------------

func (e *windowsEnv) FirewallRuleExists(ctx context.Context, name string) (bool, error) {
	ruleName := sanitizeName(name)
	out, err := run(ctx, "netsh", "advfirewall", "firewall", "show", "rule",
		"name="+ruleName)
	if err != nil {
		// 見つからない場合もエラー終了するため、出力で判断する
		return false, nil
	}
	return strings.Contains(out, ruleName), nil
}

// FirewallRuleRemoteIPs は、同じ名前の規則ごとの、受け付ける接続元を読む（読むだけ。管理者権限はいらない）。
func (e *windowsEnv) FirewallRuleRemoteIPs(ctx context.Context, name string) ([][]string, error) {
	out, err := run(ctx, "netsh", "advfirewall", "firewall", "show", "rule", "name="+sanitizeName(name))
	if err != nil {
		// 見つからない場合もエラー終了する
		return nil, nil
	}
	return ParseFirewallRemoteIPs(out), nil
}

// EnsureFirewallRule は、規則が無ければ作り、あれば受け付ける接続元・ポートを直す。
//
// 受け付けるのは、プライベートネットワークの、社内 LAN（LocalSubnet）と許可した VPN の範囲からの、アプリのポートだけ。
func (e *windowsEnv) EnsureFirewallRule(ctx context.Context, spec FirewallSpec) (FirewallResult, error) {
	ruleName := sanitizeName(spec.Name)
	// 作ろうとした規則の名前を記録する（管理者が画面のコマンドで作るときも。アンインストールで消す。registry.go）
	recordRegistration(RegFirewall, ruleName)
	exists, _ := e.FirewallRuleExists(ctx, ruleName)
	args := FirewallAddArgs(spec)
	if exists {
		args = FirewallUpdateArgs(spec)
	}
	res := FirewallResult{
		RuleName:      ruleName,
		RemoteIPs:     RemoteIPValue(spec.VPNRanges),
		ManualCommand: commandLine(args),
	}

	if !e.IsElevated() {
		res.Message = "ファイアウォールの設定には管理者権限が必要です。\n" +
			"下のコマンドを「管理者として実行」したコマンドプロンプトに貼り付けて実行してください。"
		return res, nil
	}

	out, err := run(ctx, "netsh", args...)
	if err != nil {
		res.Message = "ファイアウォールを自動設定できませんでした。\n" +
			"下のコマンドを管理者として実行してください。\n" + strings.TrimSpace(out)
		return res, nil
	}

	res.Applied = true
	res.Updated = exists
	if exists {
		res.Message = "ファイアウォールの規則を直しました。受け付けるのは、社内ネットワークと、許可した VPN の範囲からの接続だけです。"
	} else {
		res.Message = "社内ネットワーク（プライベート）と、許可した VPN の範囲からの接続を許可しました。"
	}
	return res, nil
}

// RemoveFirewallRule は規則を消す。管理者権限が無ければ、実行してもらうコマンドを返す。
func (e *windowsEnv) RemoveFirewallRule(ctx context.Context, name string) (FirewallResult, error) {
	ruleName := sanitizeName(name)
	res := FirewallResult{RuleName: ruleName, ManualCommand: FirewallRemoveCommand(ruleName)}
	if exists, _ := e.FirewallRuleExists(ctx, ruleName); !exists {
		res.Message = "ファイアウォールの規則はありません。"
		return res, nil
	}
	if !e.IsElevated() {
		res.Message = "ファイアウォールの規則を消すには管理者権限が必要です。\n" +
			"下のコマンドを「管理者として実行」したコマンドプロンプトに貼り付けて実行してください。"
		return res, nil
	}
	out, err := run(ctx, "netsh", FirewallDeleteArgs(ruleName)...)
	if err != nil {
		res.Message = "ファイアウォールの規則を消せませんでした。下のコマンドを管理者として実行してください。\n" + strings.TrimSpace(out)
		return res, nil
	}
	res.Applied = true
	res.Removed = true
	res.Message = "ファイアウォールの規則を消しました。"
	return res, nil
}
