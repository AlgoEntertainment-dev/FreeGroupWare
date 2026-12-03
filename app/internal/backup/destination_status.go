package backup

// バックアップの保存先の状態（画面の「バックアップの保存先」）。
//
// いまの保存先・媒体の種類・最後に作れた日時・次の予定・使っている大きさ・空き・状態（保存中・接続されていない・容量不足・書き込み不可）・
// 最後の試しの復元と、戻せることを確かめた世代を返す。何も書かない（媒体に試しのファイルも書かない）。

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"gyomu/app/internal/timeutil"
)

// settingLastSuccess は、最後にバックアップを作れた記録（app_setting。失敗が続いても、最後に作れた日時を出すため）。
const settingLastSuccess = "backup.last_success"

func (m *Manager) saveLastSuccess(ctx context.Context, r RunRecord) {
	b, _ := json.Marshal(r)
	m.setSetting(ctx, settingLastSuccess, string(b))
}

// LastSuccess は、最後にバックアップを作れた記録を返す（まだなら nil）。
func (m *Manager) LastSuccess(ctx context.Context) *RunRecord {
	raw := m.setting(ctx, settingLastSuccess)
	if raw == "" {
		return nil
	}
	var r RunRecord
	if json.Unmarshal([]byte(raw), &r) != nil {
		return nil
	}
	return &r
}

// 保存先の状態。
const (
	DestOK           = "ok"
	DestRunning      = "running"      // 保存中
	DestDisconnected = "disconnected" // 接続されていない
	DestNoSpace      = "no_space"     // 容量不足
	DestNotWritable  = "not_writable" // 書き込み不可
	DestProblem      = "problem"      // そのほかの問題
)

// ScheduleInfo は、自動のバックアップの予定（設定ファイルの backup.enabled・daily_at と、会社のタイムゾーン）。
type ScheduleInfo struct {
	Enabled  bool
	DailyAt  string
	Location *time.Location
}

// DestinationStatus は、バックアップの保存先の状態。
type DestinationStatus struct {
	Dir string `json:"dir"`
	// State は DestOK など。StateLabel は画面の言葉（正常・保存中・接続されていない・容量不足・書き込み不可・問題があります）
	State      string     `json:"state"`
	StateLabel string     `json:"state_label"`
	Message    string     `json:"message,omitempty"`
	Remedy     string     `json:"remedy,omitempty"`
	Volume     VolumeInfo `json:"volume"`
	Media      string     `json:"media"`
	MediaLabel string     `json:"media_label"`
	// Connected は、保存先のフォルダが見つかること（外付けの媒体がつながっている）
	Connected       bool   `json:"connected"`
	SameDisk        bool   `json:"same_disk"`
	SameDiskWarning string `json:"same_disk_warning,omitempty"`
	// FreeBytes は空き（分からなければ -1）。UsedBytes は、保存先でバックアップが使っている大きさ（世代の置き場と前の形式の書庫）
	FreeBytes   int64 `json:"free_bytes"`
	UsedBytes   int64 `json:"used_bytes"`
	Generations int   `json:"generations"`
	Archives    int   `json:"archives"`
	// NextNeedBytes は、次のバックアップに要る見込みの大きさ（空きと比べる）
	NextNeedBytes int64 `json:"next_need_bytes"`
	// LastSuccess は、最後にバックアップを作れた記録。LastSuccessFromList は、記録が無いため、保存先のいちばん新しいバックアップから出したこと
	LastSuccess         *RunRecord `json:"last_success,omitempty"`
	LastSuccessFromList bool       `json:"last_success_from_list,omitempty"`
	LastRun             *RunRecord `json:"last_run,omitempty"`
	AutoEnabled         bool       `json:"auto_enabled"`
	NextRunAt           string     `json:"next_run_at,omitempty"`
	// RetryWhenConnected は、失敗した自動のバックアップを、保存先がつながり直したら自動で作り直す待ちであること
	RetryWhenConnected bool      `json:"retry_when_connected"`
	Activity           *Activity `json:"activity,omitempty"`
	// LastTestRestore・LastTestRestoreName は、最後の試しの復元の結果と、その世代
	LastTestRestore     *TestRestoreSummary `json:"last_test_restore,omitempty"`
	LastTestRestoreName string              `json:"last_test_restore_name,omitempty"`
	// NewestName・NewestAt・Restorable は、いちばん新しいバックアップ（復元の前の退避・データベースだけの写しを除く）と、それが戻せると確かめてあるか
	NewestName string `json:"newest_name,omitempty"`
	NewestAt   string `json:"newest_at,omitempty"`
	Restorable bool   `json:"restorable"`
	// LatestRestorable・LatestRestorableAt は、戻せることを確かめた、いちばん新しいバックアップ
	LatestRestorable   string `json:"latest_restorable,omitempty"`
	LatestRestorableAt string `json:"latest_restorable_at,omitempty"`
	CheckedAt          string `json:"checked_at"`
}

// retryableKind は、つながり直したら作り直してよい失敗か（媒体が外れた・途中で抜いた・書き込み禁止のスイッチ）。
func retryableKind(k string) bool { return k == KindMissing || k == KindMedia || k == KindDenied }

// retryPending は、失敗した自動のバックアップを、保存先がつながり直したら作り直す待ちか。
func retryPending(lr *RunRecord) bool {
	return lr != nil && !lr.OK && lr.Kind == "auto" && retryableKind(lr.ErrorKind)
}

// DestinationStatus は、いまの保存先の状態を返す（何も書かない）。
func (m *Manager) DestinationStatus(ctx context.Context, sched ScheduleInfo) DestinationStatus {
	dir := m.BackupDir()
	st := DestinationStatus{Dir: dir, FreeBytes: -1, AutoEnabled: sched.Enabled, CheckedAt: timeutil.NowString()}
	vol := m.volume(dir)
	st.Volume = vol
	st.Media, st.MediaLabel = mediaOf(vol)
	st.Connected = dirExists(dir)
	if st.Connected {
		pl := m.placementOf(dir)
		st.SameDisk, st.SameDiskWarning = pl.SameDisk, pl.Warning
		if free, err := m.freeBytes(dir); err == nil {
			st.FreeBytes = int64(free)
		}
		if stats, err := storeStats(dir); err == nil {
			st.UsedBytes, st.Generations, st.Archives = stats.StoredBytes+stats.ArchiveBytes, stats.GenerationCount, stats.ArchiveCount
		}
		st.NextNeedBytes = m.nextBackupNeed(dir, st.Generations)
	}
	st.LastRun = m.LastRun(ctx)
	st.LastSuccess = m.LastSuccess(ctx)
	st.RetryWhenConnected = retryPending(st.LastRun)
	st.Activity = m.Activity()
	if sched.Enabled {
		st.NextRunAt = timeutil.Format(NextRunAt(timeutil.Now(), sched.DailyAt, sched.Location))
	}
	if st.Connected {
		if list, err := m.List(); err == nil {
			for _, a := range list { // 新しい順
				if a.PreRestore || a.DatabaseOnly || a.State == StateBroken {
					continue
				}
				if st.NewestName == "" {
					st.NewestName, st.NewestAt, st.Restorable = a.Name, a.CreatedAt, a.Restorable
				}
				if a.Restorable && st.LatestRestorable == "" {
					st.LatestRestorable, st.LatestRestorableAt = a.Name, a.CreatedAt
				}
			}
			for _, a := range list {
				if a.TestRestore != nil && (st.LastTestRestore == nil || a.TestRestore.At > st.LastTestRestore.At) {
					tr := *a.TestRestore
					st.LastTestRestore, st.LastTestRestoreName = &tr, a.Name
				}
			}
			if st.LastSuccess == nil && st.NewestName != "" {
				st.LastSuccess = &RunRecord{At: st.NewestAt, OK: true, Name: st.NewestName}
				st.LastSuccessFromList = true
			}
		}
	}

	h := m.Health()
	switch {
	case st.Activity != nil && st.Activity.Kind == ActivityCreate:
		st.State, st.StateLabel = DestRunning, "保存中"
		st.Message = "バックアップを作っています。終わるまで、保存先の媒体を外さないでください（業務はそのまま続けられます）。"
	case !st.Connected || vol.Kind == "unknown":
		st.State, st.StateLabel = DestDisconnected, "接続されていない"
		st.Message = "保存先（" + dir + "）が見つかりません。外付けの媒体が外れているか、ドライブの文字が変わった可能性があります。業務はそのまま続けられます。"
		st.Remedy = "保存先の媒体をつないでください。"
		if st.RetryWhenConnected {
			st.Remedy += "つなぐと、失敗した自動のバックアップを自動で作り直します。"
		}
	case !h.OK && h.Kind == KindDenied:
		st.State, st.StateLabel = DestNotWritable, "書き込み不可"
		st.Message, st.Remedy = h.Problem, h.Remedy
		if st.RetryWhenConnected {
			st.Remedy += "書けるようになると、失敗した自動のバックアップを自動で作り直します。"
		}
	case (!h.OK && h.Kind == KindNoSpace) || (st.FreeBytes >= 0 && st.FreeBytes < st.NextNeedBytes):
		st.State, st.StateLabel = DestNoSpace, "容量不足"
		st.Message = fmt.Sprintf("保存先の空き（%s）が、次のバックアップに要る見込み（%s）より少ないです。", humanBytes(uint64(max(st.FreeBytes, 0))),
			humanBytes(uint64(st.NextNeedBytes)))
		if !h.OK && h.Problem != "" {
			st.Message = h.Problem + " " + st.Message
		}
		st.Remedy = "保存先の空きを増やすか、空きの多い媒体を保存先にしてください。世代を残す決まりを減らすと、古い世代が片付いて空きます。"
	case !h.OK && (h.Kind == KindMissing || h.Kind == KindMedia):
		// 前は見つからなかったが、いまはフォルダがある（つながり直した）。次のバックアップ・見張りで書けることを確かめる
		st.State, st.StateLabel = DestOK, "正常"
		st.Message = "保存先がつながりました。次のバックアップのときに、書き込めることを確かめます。"
	case !h.OK:
		st.State, st.StateLabel = DestProblem, "問題があります"
		st.Message, st.Remedy = h.Problem, h.Remedy
	default:
		st.State, st.StateLabel = DestOK, "正常"
	}
	return st
}

// nextBackupNeed は、次のバックアップで保存先に要る見込みの大きさ（まだ世代が無ければ、すべて。あれば、いちばん新しい世代で増えた分の 2 倍）。
func (m *Manager) nextBackupNeed(dir string, gens int) int64 {
	if gens == 0 {
		return m.estimateBytes() + destReserve
	}
	var newest genCommit
	if list, err := openStore(dir).listGens(); err == nil {
		for _, g := range list {
			if !g.Incomplete && g.Problem == "" && g.Commit.CreatedAt > newest.CreatedAt {
				newest = g.Commit
			}
		}
	}
	return 2*newest.NewStoredBytes + destReserve
}
