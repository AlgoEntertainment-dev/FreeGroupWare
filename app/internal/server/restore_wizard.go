package server

// 同じ PC での復元の案内（専門でない人向け）。
//
//	GET  /api/restore-wizard           手順の状態（準備した復元・止めている書き込み・最後の復元の結果と比べたもの・この PC のもの・検索の索引）
//	POST /api/restore-wizard/inspect   戻す時点を選んで、中身・大きさ・確かめの結果を見る（何も変えない）
//	POST /api/restore-wizard/prepare   確かめる → 新しい書き込みを止める → 試しの復元（まだなら）→ いまの状態を退避 → すべての塊を確かめて
//	                                   作業領域へ出し、戻すファイルをウイルスの検査に通す → 作業領域の DB の整合性（直前の再認証が要る）
//	POST /api/restore-wizard/cancel    準備を取り消す（書き込みを戻す）
//
// 置く・件数とファイルを比べる・起動を確かめる・失敗したら戻すは、次の起動（.replaced- で戻す）。
// 準備のどこかで失敗したら、いまのデータには触らずに止め、書き込みを戻す（退避のあとで失敗したときは、作業領域を片付ける）。

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/backup"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/recovery"
	"gyomu/app/internal/search"
)

// contentGroup は、戻すものの、分かりやすいまとまり（表の件数の合計）。
type contentGroup struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Rows   int64  `json:"rows"`
	Tables int    `json:"tables"`
}

// contentGroupRules は、表の名前から、まとまりを決める（上から順に。最後は「設定・そのほか」）。
var contentGroupRules = []struct {
	key, label string
	prefixes   []string
}{
	{"company", "会社・部署・社員", []string{"company", "department", "employee"}},
	{"users", "ユーザー・役割と権限", []string{"app_user", "role", "user_role", "user_permission", "user_home_shortcut"}},
	{"sales", "販売（顧客・見積・受注・納品・請求・入金）", []string{"customer", "quote", "sales_order", "order_line", "delivery", "invoice", "payment", "document_tax_summary"}},
	{"attendance", "勤怠・休暇", []string{"attendance", "leave", "company_calendar", "legal_rule"}},
	{"schedule", "予定・会議室（参加者・代理を含む）", []string{"schedule", "room"}},
	{"projects", "案件・工程・原価", []string{"project", "process_task", "work_log", "cost_", "labor_rate"}},
	{"inventory", "在庫", []string{"item", "stock_"}},
	{"ops", "経費・備品・車両・クレーム・期限", []string{"expense", "equipment", "vehicle", "claim", "deadline"}},
	{"mail", "社内メール（宛先・既読・スレッドを含む）", []string{"mail_"}},
	{"library", "共有資料・リンク（過去の版を含む）", []string{"document", "link"}},
	{"files", "添付ファイル・置いたファイルの記録", []string{"attachment", "stored_file", "storage_usage", "file_scan"}},
	{"approval", "承認", []string{"approval"}},
	{"board", "掲示板・お知らせ", []string{"board_", "notification"}},
	{"trash", "ごみ箱・削除の状態", []string{"trash_", "purge_"}},
	{"audit", "操作履歴", []string{"audit_log"}},
	{"custom", "前の版の自社の台帳・AI の記録（この版では使いません）", []string{"custom_", "ai_"}},
}

// groupCounts は、表ごとの件数を、まとまりごとにする（件数の多い順ではなく、決まった順）。
func groupCounts(counts map[string]int64) []contentGroup {
	sums := map[string]*contentGroup{}
	get := func(key, label string) *contentGroup {
		if g, ok := sums[key]; ok {
			return g
		}
		g := &contentGroup{Key: key, Label: label}
		sums[key] = g
		return g
	}
	names := make([]string, 0, len(counts))
	for n := range counts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		key, label := "system", "設定・そのほか"
	rules:
		for _, r := range contentGroupRules {
			for _, p := range r.prefixes {
				if strings.HasPrefix(n, p) {
					key, label = r.key, r.label
					break rules
				}
			}
		}
		g := get(key, label)
		g.Rows += counts[n]
		g.Tables++
	}
	out := []contentGroup{}
	for _, r := range contentGroupRules {
		if g, ok := sums[r.key]; ok {
			out = append(out, *g)
		}
	}
	if g, ok := sums["system"]; ok {
		out = append(out, *g)
	}
	return out
}

// wizardContents は、戻す時点の中身と確かめの結果（手順の 2）。
type wizardContents struct {
	Name                string                     `json:"name"`
	CreatedAt           string                     `json:"created_at"`
	Note                string                     `json:"note"`
	Format              string                     `json:"format"`
	AppVersion          string                     `json:"app_version"`
	SchemaVersion       int                        `json:"schema_version"`
	SizeBytes           int64                      `json:"size_bytes"`
	Encrypted           bool                       `json:"encrypted"`
	Authenticity        string                     `json:"authenticity"`
	AuthenticityMessage string                     `json:"authenticity_message"`
	OK                  bool                       `json:"ok"`
	Problems            []string                   `json:"problems"`
	SchemaTooNew        bool                       `json:"schema_too_new"`
	Restorable          bool                       `json:"restorable"`
	TestRestore         *backup.TestRestoreSummary `json:"test_restore,omitempty"`
	OtherPlace          bool                       `json:"other_place"`
	DatabaseOnly        bool                       `json:"database_only"`
	Groups              []contentGroup             `json:"groups"`
	Attachments         int                        `json:"attachments"`
	SharedDocuments     int                        `json:"shared_documents"`
	MailAttachments     int                        `json:"mail_attachments"`
	Blobs               int                        `json:"blobs"`
	Message             string                     `json:"message"`
}

func contentsOf(vr *backup.VerifyResult) wizardContents {
	mf := vr.Manifest
	problems := vr.Problems
	if problems == nil {
		problems = []string{}
	}
	return wizardContents{
		Name: vr.Name, CreatedAt: mf.CreatedAt, Note: mf.Note, Format: vr.Format, AppVersion: mf.AppVersion, SchemaVersion: mf.SchemaVersion,
		SizeBytes: vr.SizeBytes, Encrypted: vr.Encrypted, Authenticity: vr.Authenticity, AuthenticityMessage: vr.AuthenticityMessage,
		OK: vr.OK, Problems: problems, SchemaTooNew: vr.SchemaTooNew, Restorable: vr.Restorable, TestRestore: vr.TestRestore,
		OtherPlace: vr.OtherPlace, DatabaseOnly: mf.DatabaseOnly, Groups: groupCounts(mf.Counts),
		Attachments: mf.AttachmentCount, SharedDocuments: mf.SharedDocumentCount, MailAttachments: mf.MailAttachmentCount,
		Blobs: vr.Blobs, Message: vr.Message,
	}
}

type wizardNameRequest struct {
	Name       string `json:"name"`
	Passphrase string `json:"passphrase"`
}

// quickVerify は、速い確かめ（世代は、書き終えた印・内容の記録・REFS と、塊があること・大きさ。前の形式の書庫は、中身の SHA-256 まで）。
func (s *Server) quickVerify(r *http.Request, name, passphrase string) (*backup.VerifyResult, error) {
	if backup.IsGenerationName(name) {
		return s.backup.VerifyGeneration(r.Context(), name, passphrase, false)
	}
	return s.backup.Verify(r.Context(), name, passphrase)
}

// handleRestoreWizardInspect は、戻す時点の中身・大きさ・確かめの結果を返す（何も変えない）。
func (s *Server) handleRestoreWizardInspect(w http.ResponseWriter, r *http.Request) error {
	var req wizardNameRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	allowLongResponse(w, time.Hour)
	vr, err := s.quickVerify(r, strings.TrimSpace(req.Name), req.Passphrase)
	if err != nil {
		return backupAPIError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, contentsOf(vr))
	return nil
}

type wizardPrepareRequest struct {
	Name             string `json:"name"`
	Passphrase       string `json:"passphrase"`
	AcceptUnverified bool   `json:"accept_unverified"`
	Confirm          bool   `json:"confirm"`
}

// wizardStep は、準備で済ませた手順 1 つ（画面に並べる）。
type wizardStep struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

// handleRestoreWizardPrepare は、戻す準備をする（手順の 3〜5。置くのは次の起動）。
func (s *Server) handleRestoreWizardPrepare(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req wizardPrepareRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if !req.Confirm {
		return httpx.BadRequest("戻す前の確認がありません。", "中身と確かめの結果を見てから、確認のうえで「戻す準備を始める」を押してください。")
	}
	if err := s.requireFreshAuth(r); err != nil {
		return err
	}
	if s.backup.HasPendingRestore() || s.restoreStop.Load() != nil {
		return &httpx.APIError{Status: http.StatusConflict, Code: "restore_already_prepared",
			Message: "戻す準備が、もう始まっているか、できています。", Remedy: "画面を読み直してください。やめるときは「準備を取り消す」を押してください。"}
	}
	name := strings.TrimSpace(req.Name)
	allowLongResponse(w, 3*time.Hour)
	steps := []wizardStep{}
	fail := func(err error, what string) error {
		e := auditEntryBase(r)
		e.Action = audit.ActionBackupRestore
		e.TargetType = "backup"
		e.Summary = fmt.Sprintf("復元の案内: 戻す準備を止めました（%s・%s）", name, what)
		e.Detail = map[string]any{"error": err.Error(), "steps": steps}
		audit.Record(ctx, s.db.Write(), e)
		return err
	}

	// 4) 確かめる（速い確かめ・真正性）。ここで止まるときは、いまのデータには何も触っていない
	vr, err := s.quickVerify(r, name, req.Passphrase)
	if err != nil {
		return fail(backupAPIError(err), "確かめられませんでした")
	}
	switch {
	case !vr.OK:
		return fail(&httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "backup_broken",
			Message: "このバックアップは、壊れているか、足りないものがあるため、戻しません（いまのデータには触っていません）。",
			Remedy:  strings.Join(vr.Problems, "\n")}, "壊れている")
	case vr.Authenticity == backup.AuthUnverifiable && !req.AcceptUnverified:
		return &httpx.APIError{Status: http.StatusConflict, Code: "backup_unverified",
			Message: "このバックアップの真正性は確かめられません。" + vr.AuthenticityMessage,
			Remedy:  "自分たちが作って保管したバックアップに間違いないことを確かめたうえで、「確かめたうえで進める」を選んでください。"}
	}
	steps = append(steps, wizardStep{Key: "verify", Label: "バックアップを確かめました",
		Detail: "書き終えた印・内容の記録・塊がそろっていること、署名（真正性）を確かめました。"})

	// 5) 新しい書き込みを止める（退避を取る前から。退避のあとに入れたデータが、戻したときに失われないように）
	by := ""
	if p := principalFrom(ctx); p != nil {
		by = p.DisplayName
	}
	s.beginRestoreStop(name, by)
	keep := false
	defer func() {
		if !keep {
			s.endRestoreStop()
		}
	}()
	steps = append(steps, wizardStep{Key: "stop_writes", Label: "新しい登録・変更を止めました",
		Detail: "戻し終えるまで、登録・変更はできません（見ること・書き出すことはできます）。"})

	fctx := filescan.ContextWithActor(ctx, fileActor(r))
	// 4') 試しの復元（まだ戻せることを確かめていなければ）: DB の整合性・件数・DB の移行・ファイルの SHA-256・ウイルスの検査
	if !vr.Restorable {
		tr, err := s.backup.TestRestore(fctx, name, req.Passphrase)
		if err != nil {
			return fail(backupAPIError(err), "試しの復元をできませんでした")
		}
		if !tr.OK {
			return fail(&httpx.APIError{Status: http.StatusUnprocessableEntity, Code: "restore_test_failed",
				Message: "試しの復元で問題が見つかったため、戻しません（いまのデータには触っていません）。",
				Remedy:  strings.Join(tr.Problems, "\n")}, "試しの復元で問題")
		}
		steps = append(steps, wizardStep{Key: "test_restore", Label: "試しの復元で、戻せることを確かめました", Detail: tr.Message})
	} else {
		at := ""
		if vr.TestRestore != nil {
			at = "（" + vr.TestRestore.At + "）"
		}
		steps = append(steps, wizardStep{Key: "test_restore", Label: "試しの復元で、戻せることを確かめてあります",
			Detail: "前に試しの復元に通っています" + at + "。"})
	}

	// 3) いまの状態を自動で保存し、4'') すべての塊・ファイルの SHA-256 を確かめて作業領域へ出し、戻すファイルをウイルスの検査に通す
	prep, err := s.backup.PrepareRestore(fctx, name, backup.RestoreOptions{Passphrase: req.Passphrase, AcceptUnverified: req.AcceptUnverified})
	if err != nil {
		return fail(backupAPIError(err), "準備できませんでした")
	}
	steps = append(steps,
		wizardStep{Key: "safety_backup", Label: "いまの状態を保存しました", Detail: "「" + prep.SafetyBackup + "」として保存しました（戻したあとで元に戻したいときに使えます）。"},
		wizardStep{Key: "hashes", Label: "中身を確かめて、作業用の場所へ出しました", Detail: "すべてのファイルの SHA-256 を記録と照らしました。"},
		wizardStep{Key: "scan", Label: "戻すファイルを検査しました", Detail: "添付ファイル・共有資料・社内メールの添付を、受け取りと同じ検査（形式・ウイルス）に通しました。"},
	)
	// 4''') 作業用の場所のデータベースの整合性（置く前の最後の確かめ）
	if err := backup.VerifyPendingDatabase(ctx, s.backup.DataDir()); err != nil {
		_ = s.backup.CancelPendingRestore()
		return fail(backupAPIError(err), "データベースの整合性")
	}
	steps = append(steps, wizardStep{Key: "db_integrity", Label: "データベースの整合性を確かめました", Detail: "作業用の場所のデータベースで integrity_check に通りました。"})
	keep = true

	e := auditEntryBase(r)
	e.Action = audit.ActionBackupRestore
	e.TargetType = "backup"
	e.Summary = fmt.Sprintf("復元の案内: バックアップ「%s」から戻す準備をしました（登録・変更を止めています。起動し直すと戻します）", name)
	e.Detail = map[string]any{"safety_backup": prep.SafetyBackup, "authenticity": prep.Authenticity, "tested": prep.Tested,
		"accept_unverified": req.AcceptUnverified, "database_only": prep.DatabaseOnly, "steps": steps}
	audit.Record(ctx, s.db.Write(), e)

	phase, view := wizardSteps(s.backup.PendingRestore(), s.restoreStop.Load(), nil, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "restart_required": true, "safety_backup": prep.SafetyBackup, "steps": steps,
		"phase": phase, "wizard_steps": view,
		"pending": s.backup.PendingRestore(), "write_stop": s.restoreStop.Load(),
		"message": "戻す準備ができました。親機のアプリを起動し直すと戻します（置いたあとで件数・ファイルを比べ、起動を確かめます。どこかで通らなければ、自動で元に戻します）。",
	})
	return nil
}

// handleRestoreWizardCancel は、準備を取り消す（次の起動で戻さない。止めていた登録・変更を戻す）。
func (s *Server) handleRestoreWizardCancel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	info := s.backup.PendingRestore()
	if info == nil && s.restoreStop.Load() == nil {
		return &httpx.APIError{Status: http.StatusConflict, Code: "no_pending_restore", Message: "準備している復元はありません。"}
	}
	if info != nil {
		if err := s.backup.CancelPendingRestore(); err != nil {
			return err
		}
	}
	s.endRestoreStop()
	e := auditEntryBase(r)
	e.Action = audit.ActionBackupRestore
	e.TargetType = "backup"
	name := ""
	if info != nil {
		name = info.Archive
	}
	e.Summary = fmt.Sprintf("復元の案内: バックアップ「%s」から戻す準備を取り消しました（登録・変更を戻しました）", name)
	audit.Record(ctx, s.db.Write(), e)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "戻す準備を取り消しました。いつもどおり使えます（いまのデータのままです）。"})
	return nil
}

// handleRestoreWizard は、手順の状態を返す（準備した復元・止めている書き込み・最後の復元の結果と比べたもの・この PC のもの・検索の索引）。
func (s *Server) handleRestoreWizard(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	lr := s.backup.LastRestore(ctx)
	out := map[string]any{
		"pending":      s.backup.PendingRestore(),
		"write_stop":   s.restoreStop.Load(),
		"last_restore": lr,
		"recovery":     recovery.LastReport(ctx, s.db.Read()),
		"activity":     s.backup.Activity(),
	}
	if lr != nil && lr.OK {
		out["restored_groups"] = groupCounts(lr.Counts)
	}
	var index *search.Status
	if st, err := s.search.Status(ctx); err == nil {
		index = st
		out["search_index"] = st
	}
	out["phase"], out["steps"] = wizardSteps(s.backup.PendingRestore(), s.restoreStop.Load(), lr, index)
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---------------------------------------------------------------------------
// 10 の手順の状態（画面に同じ順で並べる）
//
// 実際には、新しい登録・変更の止め（5）は、いまの状態の保存（3）の前から始める（保存したあとに入れたデータが、戻したときに失われないように）。
// 3〜5 は画面の「戻す準備を始める」、6〜10 は親機のアプリを起動し直したとき（DB を開く前に置き、確かめ、起動を確かめ、通らなければ戻す）。
// ---------------------------------------------------------------------------

var wizardStepDefs = []struct{ key, label string }{
	{"choose", "戻す時点を選ぶ"},
	{"contents", "中身・大きさ・確かめの結果を見る"},
	{"safety_backup", "いまの状態を自動で保存する"},
	{"verify", "署名・暗号・ハッシュ・ウイルスの検査・データベースの整合性を確かめる"},
	{"stop_writes", "新しい登録・変更を止める"},
	{"restore", "戻す（親機のアプリを起動し直したとき）"},
	{"compare", "件数・ファイル・関連するデータを比べる"},
	{"start_check", "ふつうに起動できることを確かめる"},
	{"resume", "いつもどおり使えるようにする"},
	{"rollback", "どこかで通らなければ、戻す前の状態に自動で戻す"},
}

// 手順の状態。
const (
	stepTodo    = "todo"    // まだ
	stepCurrent = "current" // いまの手順
	stepDone    = "done"    // 済み
	stepFailed  = "failed"  // 通らなかった
	stepSkipped = "skipped" // 要らなかった・進めなかった
)

// 案内の段階。
const (
	phaseIdle       = "idle"        // まだ始めていない（戻す時点を選ぶ）
	phasePreparing  = "preparing"   // 戻す準備をしている（登録・変更を止めた）
	phasePrepared   = "prepared"    // 準備ができた（親機のアプリを起動し直すと戻す）
	phaseRestored   = "restored"    // 最後の復元で戻せた
	phaseRolledBack = "rolled_back" // 最後の復元は通らなかったため、戻す前の状態に戻した
)

// wizardStepView は、手順 1 つの状態。
type wizardStepView struct {
	No     int    `json:"no"`
	Key    string `json:"key"`
	Label  string `json:"label"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// authenticityLabel は、真正性の画面の言葉。
func authenticityLabel(a string) string {
	switch a {
	case backup.AuthVerified:
		return "この PC の署名と一致"
	case backup.AuthPassphrase:
		return "パスフレーズの暗号で守られています"
	case backup.AuthUnverifiable:
		return "確かめられないため、管理者が確かめたうえで進めました"
	case "":
		return "確かめました"
	}
	return a
}

// contentsText は、戻すものの数の説明（表の数・件数・ファイルの数）。
func contentsText(counts map[string]int64, attachments, shared, mail int) string {
	var rows int64
	for _, n := range counts {
		rows += n
	}
	return fmt.Sprintf("表 %d 個（%d 件）・添付ファイル %d・共有資料 %d・社内メールの添付 %d", len(counts), rows, attachments, shared, mail)
}

// wizardSteps は、準備した復元・止めている書き込み・最後の復元の結果・検索の索引から、案内の段階と 10 の手順の状態を決める。
func wizardSteps(pending *backup.PendingRestoreInfo, stop *restoreStopState, last *backup.RestoreResult,
	index *search.Status) (string, []wizardStepView) {
	steps := make([]wizardStepView, len(wizardStepDefs))
	for i, d := range wizardStepDefs {
		steps[i] = wizardStepView{No: i + 1, Key: d.key, Label: d.label, State: stepTodo}
	}
	set := func(key, state, detail string) {
		for i := range steps {
			if steps[i].Key == key {
				steps[i].State, steps[i].Detail = state, detail
			}
		}
	}
	const rollbackPlan = "どこかで通らなければ、自動で戻す前の状態に戻します（業務はそのまま続けられます）。"

	switch {
	case pending != nil:
		set("choose", stepDone, "バックアップ「"+pending.Archive+"」を選びました。")
		set("contents", stepDone, contentsText(pending.Counts, pending.AttachmentCount, pending.SharedDocumentCount, pending.MailAttachmentCount)+"を戻します。")
		if pending.SafetyBackup != "" {
			set("safety_backup", stepDone, "「"+pending.SafetyBackup+"」として保存しました（戻したあとで元に戻したいときに使えます）。")
		} else {
			set("safety_backup", stepSkipped, "保存するいまの状態はありません。")
		}
		set("verify", stepDone, "署名（真正性: "+authenticityLabel(pending.Authenticity)+"）・暗号・すべての塊とファイルの SHA-256・ウイルスの検査・作業用の場所のデータベースの整合性を確かめました。")
		set("stop_writes", stepDone, "戻し終えるまで、登録・変更を止めています（見ること・書き出すことはできます）。")
		set("restore", stepCurrent, "親機のアプリを起動し直すと、データベースを開く前に戻します（戻す前のデータは、名前を変えて残します）。")
		set("rollback", stepTodo, rollbackPlan)
		return phasePrepared, steps

	case stop != nil:
		set("choose", stepDone, "バックアップ「"+stop.Archive+"」を選びました。")
		set("contents", stepDone, "")
		set("safety_backup", stepCurrent, "いまの状態を保存して、戻すものを確かめています…")
		set("stop_writes", stepDone, "準備のあいだから、登録・変更を止めています。")
		set("rollback", stepTodo, rollbackPlan)
		return phasePreparing, steps

	case last != nil && last.OK:
		set("choose", stepDone, "バックアップ「"+last.Archive+"」から戻しました（"+last.At+"）。")
		set("contents", stepDone, contentsText(last.Counts, 0, 0, 0))
		switch {
		case last.SafetyBackup != "":
			set("safety_backup", stepDone, "戻す前の状態を「"+last.SafetyBackup+"」として保存してあります。")
		case last.StartFromBackup:
			set("safety_backup", stepSkipped, "新しい PC（はじめての起動）のため、保存するいまの状態はありませんでした。")
		default:
			set("safety_backup", stepDone, "")
		}
		set("verify", stepDone, "署名（真正性: "+authenticityLabel(last.Authenticity)+"）・暗号・ハッシュ・ウイルスの検査・データベースの整合性を確かめました。")
		set("stop_writes", stepDone, "戻し終えるまで、登録・変更を止めました。")
		restored := "戻すものを置きました。"
		if last.AsideSuffix != "" {
			restored += "戻す前のデータは「…" + last.AsideSuffix + "」の名前で残してあります。"
		}
		set("restore", stepDone, restored)
		if c := last.Compared; c != nil {
			set("compare", stepDone, fmt.Sprintf("整合性と、表 %d 個（%d 件）・添付ファイル %d・共有資料 %d・社内メールの添付 %d が記録と一致しました。",
				c.Tables, c.Rows, c.Attachments, c.SharedDocuments, c.MailAttachments))
		} else {
			set("compare", stepDone, "整合性と、表ごとの件数・ファイルの数が記録と一致しました。")
		}
		if last.StartConfirmed {
			set("start_check", stepDone, "戻したデータで、ふつうに起動できることを確かめました。")
		} else {
			set("start_check", stepCurrent, "戻したデータで起動を確かめています…")
		}
		resume := "登録・変更の止めを解きました。いつもどおり使えます。"
		switch {
		case index != nil && index.Job != nil:
			resume += "検索の索引は、戻したデータから作り直しています（終わるまで、検索の結果が足りないことがあります）。"
		case index != nil:
			resume += "検索の索引も、戻したデータから作り直しました。"
		}
		set("resume", stepDone, resume)
		set("rollback", stepSkipped, "通らないところが無かったため、戻す必要はありませんでした。")
		return phaseRestored, steps

	case last != nil && last.RolledBack:
		failed := last.FailedStep
		if failed == "" {
			failed = backup.FailedAtRestore
		}
		set("choose", stepDone, "バックアップ「"+last.Archive+"」から戻そうとしました（"+last.At+"）。")
		set("contents", stepDone, "")
		if last.SafetyBackup != "" {
			set("safety_backup", stepDone, "戻す前の状態を「"+last.SafetyBackup+"」として保存してあります。")
		} else {
			set("safety_backup", stepSkipped, "")
		}
		set("verify", stepDone, "")
		set("stop_writes", stepDone, "")
		problems := strings.Join(last.Problems, " ")
		reached := true
		for _, key := range []string{"restore", "compare", "start_check"} {
			switch {
			case key == failed:
				set(key, stepFailed, problems)
				reached = false
			case reached:
				set(key, stepDone, "")
			default:
				set(key, stepSkipped, "通らなかったため、進めませんでした。")
			}
		}
		set("resume", stepDone, "戻す前のデータのまま、いつもどおり使えます（登録・変更の止めも解きました）。")
		set("rollback", stepDone, "戻す前の状態に自動で戻しました。"+last.Message)
		return phaseRolledBack, steps
	}
	steps[0].State = stepCurrent
	return phaseIdle, steps
}
