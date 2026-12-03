package filescan

import (
	"time"

	"gyomu/app/internal/config"
)

// FromConfig は、設定（file_scan）から検査器と時間の上限を作る。
// 検査を省く設定は無い（検査器が見つからない・止まっているときは、どのファイルも受け付けない）。
func FromConfig(c config.FileScanSection) (Scanner, time.Duration) {
	timeout := time.Duration(c.TimeoutSeconds) * time.Second
	if c.Scanner == config.ScannerCommand {
		return NewCommand(c.Name, c.Command, c.Args, c.CleanExitCodes, c.InfectedExitCodes, c.VersionArgs), timeout
	}
	return NewDefender(c.DefenderPath), timeout
}
