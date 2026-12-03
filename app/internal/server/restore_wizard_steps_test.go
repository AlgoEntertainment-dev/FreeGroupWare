package server

import (
	"strings"
	"testing"

	"gyomu/app/internal/backup"
	"gyomu/app/internal/search"
)

// states は、10 の手順の状態を「,」でつないだもの。
func states(steps []wizardStepView) string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.State)
	}
	return strings.Join(out, ",")
}

func stepDetail(steps []wizardStepView, key string) string {
	for _, s := range steps {
		if s.Key == key {
			return s.Detail
		}
	}
	return ""
}

// 復元の案内の 10 の手順の状態は、準備した復元・止めている書き込み・最後の復元の結果から決まる。
// どこで通らなかったか（置く・比べる・起動の確かめ）で、通らなかった手順と、戻す前の状態に戻したこと（10）を示す。
func TestWizardStepsFollowTheRestore(t *testing.T) {
	phase, steps := wizardSteps(nil, nil, nil, nil)
	if phase != phaseIdle || len(steps) != 10 || states(steps) != "current,todo,todo,todo,todo,todo,todo,todo,todo,todo" {
		t.Errorf("まだ始めていない: %s %s", phase, states(steps))
	}
	for i, s := range steps {
		if s.No != i+1 || s.Label == "" {
			t.Errorf("手順 %d: %+v", i+1, s)
		}
	}

	phase, steps = wizardSteps(nil, &restoreStopState{Archive: "backup-a.gen"}, nil, nil)
	if phase != phasePreparing || states(steps) != "done,done,current,todo,done,todo,todo,todo,todo,todo" {
		t.Errorf("準備している: %s %s", phase, states(steps))
	}

	pending := &backup.PendingRestoreInfo{Archive: "backup-a.gen", SafetyBackup: "pre-restore-20260915-100000.gen", Authenticity: backup.AuthVerified,
		Counts: map[string]int64{"customer": 3, "invoice": 2}, AttachmentCount: 4}
	phase, steps = wizardSteps(pending, &restoreStopState{Archive: "backup-a.gen"}, nil, nil)
	if phase != phasePrepared || states(steps) != "done,done,done,done,done,current,todo,todo,todo,todo" ||
		!strings.Contains(stepDetail(steps, "contents"), "5 件") || !strings.Contains(stepDetail(steps, "safety_backup"), "pre-restore-20260915-100000.gen") {
		t.Errorf("準備ができた: %s %s %+v", phase, states(steps), steps)
	}

	ok := &backup.RestoreResult{Archive: "backup-a.gen", OK: true, SafetyBackup: "pre-restore-x.gen", StartConfirmed: true, AsideSuffix: ".replaced-20260915-100500",
		Compared: &backup.RestoreComparison{Tables: 2, Rows: 5, Attachments: 4}}
	phase, steps = wizardSteps(nil, nil, ok, &search.Status{Job: &search.JobStatus{}})
	if phase != phaseRestored || states(steps) != "done,done,done,done,done,done,done,done,done,skipped" ||
		!strings.Contains(stepDetail(steps, "compare"), "5 件") || !strings.Contains(stepDetail(steps, "resume"), "作り直しています") ||
		!strings.Contains(stepDetail(steps, "restore"), ".replaced-20260915-100500") {
		t.Errorf("戻せた: %s %s %+v", phase, states(steps), steps)
	}
	if _, steps = wizardSteps(nil, nil, ok, &search.Status{State: "ready"}); !strings.Contains(stepDetail(steps, "resume"), "作り直しました") {
		t.Errorf("索引を作り直したあと: %+v", steps)
	}

	for _, c := range []struct {
		failed, want string
	}{
		{backup.FailedAtCompare, "done,done,done,done,done,done,failed,skipped,done,done"},
		{backup.FailedAtStartCheck, "done,done,done,done,done,done,done,failed,done,done"},
		{backup.FailedAtRestore, "done,done,done,done,done,failed,skipped,skipped,done,done"},
		{"", "done,done,done,done,done,failed,skipped,skipped,done,done"},
	} {
		rb := &backup.RestoreResult{Archive: "backup-b.gen", RolledBack: true, FailedStep: c.failed, SafetyBackup: "pre-restore-y.gen",
			Problems: []string{"表「customer」の件数が記録と違います（記録 3・戻したもの 2）。"}, Message: "復元の前のデータに戻しました。"}
		phase, steps = wizardSteps(nil, nil, rb, nil)
		if phase != phaseRolledBack || states(steps) != c.want || !strings.Contains(stepDetail(steps, "rollback"), "戻す前の状態に自動で戻しました") {
			t.Errorf("通らずに戻した（%q）: %s %s", c.failed, phase, states(steps))
		}
	}

	fresh := &backup.RestoreResult{Archive: "backup-c.gen", OK: true, StartFromBackup: true, StartConfirmed: true}
	if _, steps = wizardSteps(nil, nil, fresh, nil); states(steps) != "done,done,skipped,done,done,done,done,done,done,skipped" {
		t.Errorf("新しい PC（はじめての起動）: %s", states(steps))
	}
	// 準備した復元があれば、前の復元の結果より、いまの準備を示す
	if phase, _ = wizardSteps(pending, nil, ok, nil); phase != phasePrepared {
		t.Errorf("準備と前の結果があるとき: %s", phase)
	}
}
