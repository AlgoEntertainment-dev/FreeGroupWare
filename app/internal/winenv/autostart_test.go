package winenv

import (
	"strings"
	"testing"
)

// ログオンのときの自動起動のタスクは、実行の時間の上限を付けず（既定の 72 時間で止めない）、その利用者だけ・通常の権限で動かす。
// 名前と場所は PowerShell の文字どおりの文字列として渡す（' を含んでも、命令の続きにならない）。
func TestAutostartTaskScript(t *testing.T) {
	s := AutostartTaskScript("試験の製品", `C:\Program Files\試験の会社\試験の製品\gyomu.exe`)
	for _, want := range []string{
		"-ExecutionTimeLimit ([TimeSpan]::Zero)", "-RunLevel Limited", "-LogonType Interactive", "-AtLogOn -User $u",
		"-TaskName '試験の製品'", `-Execute 'C:\Program Files\試験の会社\試験の製品\gyomu.exe'`, "-Force", "$ErrorActionPreference='Stop'",
		// 窓もブラウザも開かずに動き始める
		"-Argument '-background'",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("%q が入っていません: %s", want, s)
		}
	}
	q := AutostartTaskScript("a'b", `C:\x'y\gyomu.exe`)
	if !strings.Contains(q, "-TaskName 'a''b'") || !strings.Contains(q, `-Execute 'C:\x''y\gyomu.exe'`) {
		t.Errorf("' を '' にしていません: %s", q)
	}
}
