package approval_test

import (
	"context"
	"errors"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
)

// scenario は承認テストで共通に使う組織構成。
//
//	営業部（sales）─ 営業1課（sales1）
//	申請者   : ippan   （営業1課・一般社員）
//	1次承認  : kacho   （営業1課・承認者）
//	2次承認  : bucho   （営業部・承認者）
//	代理     : daiko   （営業部・承認者）
type scenario struct {
	db        *store.DB
	engine    *approval.Engine
	deptSales int64
	deptS1    int64
	ippan     int64
	kacho     int64
	bucho     int64
	daiko     int64
}

func newScenario(t *testing.T) *scenario {
	t.Helper()

	db := testfixture.NewDB(t)
	testfixture.Company(t, db, "テスト株式会社")

	sales := testfixture.Department(t, db, "SALES", "営業部", 0)
	s1 := testfixture.Department(t, db, "SALES1", "営業1課", sales)

	empIppan := testfixture.Employee(t, db, "0001", "山田", "太郎", s1)
	empKacho := testfixture.Employee(t, db, "0002", "佐藤", "課長", s1)
	empBucho := testfixture.Employee(t, db, "0003", "鈴木", "部長", sales)
	empDaiko := testfixture.Employee(t, db, "0004", "高橋", "代理", sales)

	s := &scenario{
		db:        db,
		engine:    approval.NewEngine(db),
		deptSales: sales,
		deptS1:    s1,
		ippan:     testfixture.User(t, db, "ippan", "山田太郎", empIppan, "employee"),
		kacho:     testfixture.User(t, db, "kacho", "佐藤課長", empKacho, "approver"),
		bucho:     testfixture.User(t, db, "bucho", "鈴木部長", empBucho, "approver"),
		daiko:     testfixture.User(t, db, "daiko", "高橋代理", empDaiko, "approver"),
	}
	testfixture.EnableApprovalTarget(t, db, "expense_request")
	return s
}

func (s *scenario) submit(t *testing.T, title string, amount int64) *approval.Request {
	t.Helper()
	req, err := s.engine.Submit(context.Background(), approval.SubmitInput{
		TargetType:      "expense_request",
		TargetID:        1,
		Title:           title,
		Amount:          amount,
		RequesterUserID: s.ippan,
		Comment:         "お願いします",
	})
	if err != nil {
		t.Fatalf("申請に失敗しました: %v", err)
	}
	return req
}

// 単段承認: 申請 → 承認 で承認済みになる。
func TestSubmitAndApproveSingleStep(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "課長承認", ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	req := s.submit(t, "交通費", 3000)
	if req.Status != approval.StatusPending {
		t.Fatalf("申請直後の状態が想定と異なります: %s", req.Status)
	}
	if req.CurrentStepNo != 1 {
		t.Errorf("現在の段階が 1 ではありません: %d", req.CurrentStepNo)
	}

	// 承認者に通知が届いていること
	if n, err := notify.UnreadCount(ctx, s.db.Read(), s.kacho); err != nil || n != 1 {
		t.Errorf("承認者への通知が届いていません: n=%d err=%v", n, err)
	}

	after, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.kacho, Comment: "確認しました",
	})
	if err != nil {
		t.Fatalf("承認に失敗しました: %v", err)
	}
	if after.Status != approval.StatusApproved {
		t.Errorf("承認後の状態が想定と異なります: %s", after.Status)
	}
	if after.DecidedAt == "" {
		t.Error("承認日時が記録されていません")
	}

	// 申請者へ承認の通知が届くこと
	if n, err := notify.UnreadCount(ctx, s.db.Read(), s.ippan); err != nil || n != 1 {
		t.Errorf("申請者への通知が届いていません: n=%d err=%v", n, err)
	}

	// 履歴が申請と承認の 2 件になること
	if len(after.Actions) != 2 {
		t.Errorf("承認履歴の件数が想定と異なります: %d", len(after.Actions))
	}
}

// 多段承認: 1 段目の承認では完了せず、2 段目の承認で完了する。
func TestMultiStepApproval(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "2段階", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "課長", ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho},
		testfixture.RouteStep{StepNo: 2, Name: "部長", ApproverKind: approval.ApproverUser, ApproverUserID: s.bucho})

	req := s.submit(t, "備品購入", 50000)

	// 1 段目
	after, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.kacho})
	if err != nil {
		t.Fatalf("1段目の承認に失敗しました: %v", err)
	}
	if after.Status != approval.StatusPending {
		t.Errorf("1段目の承認で完了してしまいました: %s", after.Status)
	}
	if after.CurrentStepNo != 2 {
		t.Errorf("2段目へ進んでいません: %d", after.CurrentStepNo)
	}

	// 2 段目の承認者にだけ、承認依頼の通知が届いていること
	if n, _ := notify.UnreadCount(ctx, s.db.Read(), s.bucho); n != 1 {
		t.Errorf("2段目の承認者へ通知が届いていません: %d", n)
	}

	// 2 段目
	final, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.bucho})
	if err != nil {
		t.Fatalf("2段目の承認に失敗しました: %v", err)
	}
	if final.Status != approval.StatusApproved {
		t.Errorf("2段目の承認で完了しませんでした: %s", final.Status)
	}
}

// 承認者でない人は承認できない。
func TestNonAssigneeCannotApprove(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	req := s.submit(t, "交通費", 1000)

	_, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.bucho})
	if !errors.Is(err, approval.ErrNotAssignee) {
		t.Errorf("承認者以外が承認できてしまいました: %v", err)
	}
}

// 申請者自身は承認できない（allow_self_approve = false のとき）。
func TestSelfApprovalBlocked(t *testing.T) {
	s := newScenario(t)

	// 申請者本人が唯一の承認者になる設定 → 承認者が居なくなるので申請時点で弾く
	testfixture.Route(t, s.db, "expense_request", "自己承認", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.ippan})

	_, err := s.engine.Submit(context.Background(), approval.SubmitInput{
		TargetType: "expense_request", TargetID: 1, Title: "自己承認テスト",
		Amount: 100, RequesterUserID: s.ippan,
	})
	if err == nil {
		t.Fatal("自己承認しかできないルートで申請できてしまいました")
	}
}

// 同じ人が同じ段階で二重に承認できない。
func TestDoubleApprovalPrevented(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "2名承認", 100, "",
		testfixture.RouteStep{
			StepNo: 1, ApproverKind: approval.ApproverRole, ApproverRoleCode: "approver",
			RequiredApprovals: 2,
		})

	req := s.submit(t, "高額備品", 500000)

	if _, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.kacho}); err != nil {
		t.Fatalf("1人目の承認に失敗しました: %v", err)
	}

	// 同じ人がもう一度承認しようとしても数が増えない
	_, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.kacho})
	if !errors.Is(err, approval.ErrAlreadyActed) {
		t.Errorf("同じ人が二重に承認できてしまいました: %v", err)
	}

	cur, err := s.engine.Load(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != approval.StatusPending {
		t.Errorf("2名承認が必要なのに完了しています: %s", cur.Status)
	}
	if cur.Steps[0].ApprovalsDone != 1 {
		t.Errorf("承認数が二重に計上されています: %d", cur.Steps[0].ApprovalsDone)
	}

	// 別の承認者が承認すると完了する
	final, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.bucho})
	if err != nil {
		t.Fatalf("2人目の承認に失敗しました: %v", err)
	}
	if final.Status != approval.StatusApproved {
		t.Errorf("2名の承認後も完了していません: %s", final.Status)
	}
}

// 差戻しののち、修正して再申請できる。
func TestReturnAndResubmit(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	req := s.submit(t, "交通費", 1000)

	returned, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionReturn, ActorUserID: s.kacho,
		Comment: "領収書を添付してください"})
	if err != nil {
		t.Fatalf("差戻しに失敗しました: %v", err)
	}
	if returned.Status != approval.StatusReturned {
		t.Errorf("差戻し後の状態が想定と異なります: %s", returned.Status)
	}

	// 差戻し中は変更可能（ロックされない）
	locked, err := s.engine.IsLocked(ctx, "expense_request", 1)
	if err != nil {
		t.Fatal(err)
	}
	if locked {
		t.Error("差戻し中なのに変更がロックされています")
	}

	// 再申請すると同じ申請が申請中へ戻る
	again := s.submit(t, "交通費（領収書添付）", 1000)
	if again.ID != req.ID {
		t.Errorf("再申請で別の申請が作られました: %d → %d", req.ID, again.ID)
	}
	if again.Status != approval.StatusPending {
		t.Errorf("再申請後の状態が想定と異なります: %s", again.Status)
	}
	if again.Steps[0].ApprovalsDone != 0 {
		t.Errorf("再申請時に承認数が初期化されていません: %d", again.Steps[0].ApprovalsDone)
	}
}

// 却下すると終了状態になる。
func TestReject(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	req := s.submit(t, "私的な支出", 9999)

	rejected, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionReject, ActorUserID: s.kacho, Comment: "対象外です"})
	if err != nil {
		t.Fatalf("却下に失敗しました: %v", err)
	}
	if rejected.Status != approval.StatusRejected {
		t.Errorf("却下後の状態が想定と異なります: %s", rejected.Status)
	}
	if rejected.DecidedAt == "" {
		t.Error("却下日時が記録されていません")
	}
}

// 取下げは申請者本人だけができる。
func TestWithdraw(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	req := s.submit(t, "取下げテスト", 100)

	// 他人は取り下げられない
	if _, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionWithdraw, ActorUserID: s.kacho}); err == nil {
		t.Error("申請者以外が取り下げられてしまいました")
	}

	got, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionWithdraw, ActorUserID: s.ippan, Comment: "やめます"})
	if err != nil {
		t.Fatalf("取下げに失敗しました: %v", err)
	}
	if got.Status != approval.StatusWithdrawn {
		t.Errorf("取下げ後の状態が想定と異なります: %s", got.Status)
	}
}

// 申請中は対象データの変更をロックする。
func TestPendingLocksTarget(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	if locked, _ := s.engine.IsLocked(ctx, "expense_request", 1); locked {
		t.Error("申請前なのにロックされています")
	}

	s.submit(t, "ロックテスト", 100)

	locked, err := s.engine.IsLocked(ctx, "expense_request", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !locked {
		t.Error("申請中なのにロックされていません")
	}
}

// 二重申請はできない。
func TestDuplicateSubmitRejected(t *testing.T) {
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	s.submit(t, "1回目", 100)

	_, err := s.engine.Submit(context.Background(), approval.SubmitInput{
		TargetType: "expense_request", TargetID: 1, Title: "2回目",
		Amount: 100, RequesterUserID: s.ippan,
	})
	if !errors.Is(err, approval.ErrInvalidState) {
		t.Errorf("二重申請できてしまいました: %v", err)
	}
}

// 金額によるルート分岐。
func TestRouteBranchingByAmount(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	// 50万円以上は 2 段階（優先度が小さい方を先に評価する）
	testfixture.Route(t, s.db, "expense_request", "高額", 10,
		`{"all":[{"field":"amount","op":">=","value":500000}]}`,
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho},
		testfixture.RouteStep{StepNo: 2, ApproverKind: approval.ApproverUser, ApproverUserID: s.bucho})
	// それ以外は 1 段階
	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	small, err := s.engine.Submit(ctx, approval.SubmitInput{
		TargetType: "expense_request", TargetID: 1, Title: "少額", Amount: 1000, RequesterUserID: s.ippan})
	if err != nil {
		t.Fatalf("少額の申請に失敗しました: %v", err)
	}
	if len(small.Steps) != 1 {
		t.Errorf("少額なのに段階数が %d です", len(small.Steps))
	}

	large, err := s.engine.Submit(ctx, approval.SubmitInput{
		TargetType: "expense_request", TargetID: 2, Title: "高額", Amount: 800000, RequesterUserID: s.ippan})
	if err != nil {
		t.Fatalf("高額の申請に失敗しました: %v", err)
	}
	if len(large.Steps) != 2 {
		t.Errorf("高額なのに段階数が %d です", len(large.Steps))
	}
}

// 上長（manager）指定は部署階層をさかのぼって承認者を見つける。
func TestManagerApproverWalksUpDepartments(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	// 営業1課には承認者が居る（kacho）ので、その人が選ばれる
	testfixture.Route(t, s.db, "expense_request", "上長", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverManager})

	req := s.submit(t, "上長承認", 1000)

	if _, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.kacho}); err != nil {
		t.Fatalf("上長として承認できませんでした: %v", err)
	}
}

// 代理承認: 委任された人が本人の代わりに承認できる。
func TestDelegatedApproval(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	// 課長 → 代理へ委任（期間内）
	testfixture.Delegation(t, s.db, s.kacho, s.daiko, "2000-01-01", "2999-12-31")

	req := s.submit(t, "代理承認テスト", 1000)

	after, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.daiko, Comment: "代理で承認"})
	if err != nil {
		t.Fatalf("代理承認に失敗しました: %v", err)
	}
	if after.Status != approval.StatusApproved {
		t.Errorf("代理承認後の状態が想定と異なります: %s", after.Status)
	}

	// 履歴に「誰の代理か」が残ること
	found := false
	for _, a := range after.Actions {
		if a.Action == approval.ActionApprove && a.OnBehalfName != "" {
			found = true
		}
	}
	if !found {
		t.Error("代理承認の履歴に本来の承認者が記録されていません")
	}
}

// 期間外の委任では代理承認できない。
func TestDelegationOutsidePeriodRejected(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	testfixture.Delegation(t, s.db, s.kacho, s.daiko, "2000-01-01", "2000-01-31")

	req := s.submit(t, "期間外の代理", 1000)

	_, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.daiko})
	if !errors.Is(err, approval.ErrNotAssignee) {
		t.Errorf("期間外の委任で承認できてしまいました: %v", err)
	}
}

// 承認ルートが無いと申請できない（黙って通さない）。
func TestSubmitWithoutRouteFails(t *testing.T) {
	s := newScenario(t)

	_, err := s.engine.Submit(context.Background(), approval.SubmitInput{
		TargetType: "expense_request", TargetID: 1, Title: "ルート無し",
		Amount: 100, RequesterUserID: s.ippan,
	})
	if !errors.Is(err, approval.ErrNoRoute) {
		t.Errorf("承認ルート無しで申請できてしまいました: %v", err)
	}
}

// 承認対象として無効な種別では申請できない。
func TestSubmitDisabledTargetFails(t *testing.T) {
	s := newScenario(t)

	// quote_confirm は既定で無効
	testfixture.Route(t, s.db, "quote_confirm", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	_, err := s.engine.Submit(context.Background(), approval.SubmitInput{
		TargetType: "quote_confirm", TargetID: 1, Title: "無効な対象",
		Amount: 100, RequesterUserID: s.ippan,
	})
	if err == nil {
		t.Error("無効な承認対象で申請できてしまいました")
	}
}

// 承認済みデータを変更したら再承認が必要になる。
func TestReopenAfterApproval(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	req := s.submit(t, "再承認テスト", 1000)
	if _, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.kacho}); err != nil {
		t.Fatalf("承認に失敗しました: %v", err)
	}

	if err := s.engine.Reopen(ctx, "expense_request", 1, s.ippan, "金額を修正しました"); err != nil {
		t.Fatalf("再承認の開始に失敗しました: %v", err)
	}

	cur, err := s.engine.Current(ctx, "expense_request", 1)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != approval.StatusDraft {
		t.Errorf("再承認後の状態が想定と異なります: %s", cur.Status)
	}
	if cur.Revision != 1 {
		t.Errorf("版番号が上がっていません: %d", cur.Revision)
	}
	if cur.PreviousApprovedAt == "" {
		t.Error("前回の承認日時が保持されていません")
	}
	if cur.ID == req.ID {
		t.Error("元の承認済み申請が上書きされています（履歴が失われます）")
	}
}

// 承認待ち件数が正しく数えられる。
func TestPendingCount(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	if n, _ := s.engine.PendingCount(ctx, s.kacho); n != 0 {
		t.Errorf("申請前の承認待ちが 0 ではありません: %d", n)
	}

	s.submit(t, "件数テスト", 100)

	if n, err := s.engine.PendingCount(ctx, s.kacho); err != nil || n != 1 {
		t.Errorf("承認待ち件数が想定と異なります: n=%d err=%v", n, err)
	}
	if n, _ := s.engine.PendingCount(ctx, s.bucho); n != 0 {
		t.Errorf("関係の無い人に承認待ちが計上されています: %d", n)
	}
}

// 更新競合を検知する。
func TestOptimisticLockOnAct(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)

	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	req := s.submit(t, "競合テスト", 100)

	_, err := s.engine.Act(ctx, approval.ActInput{
		RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.kacho,
		ExpectedVersion: req.Version + 99,
	})
	if !errors.Is(err, store.ErrConflict) {
		t.Errorf("更新競合を検知できませんでした: %v", err)
	}
}

// 条件式の評価。
func TestConditionMatches(t *testing.T) {
	tests := []struct {
		name string
		json string
		ec   approval.EvalContext
		want bool
	}{
		{"空の条件は常に成立", "", approval.EvalContext{Amount: 0}, true},
		{"金額が下限以上", `{"all":[{"field":"amount","op":">=","value":1000}]}`, approval.EvalContext{Amount: 1000}, true},
		{"金額が下限未満", `{"all":[{"field":"amount","op":">=","value":1000}]}`, approval.EvalContext{Amount: 999}, false},
		{
			"範囲指定（すべて満たす）",
			`{"all":[{"field":"amount","op":">=","value":1000},{"field":"amount","op":"<","value":5000}]}`,
			approval.EvalContext{Amount: 3000}, true,
		},
		{
			"範囲外",
			`{"all":[{"field":"amount","op":">=","value":1000},{"field":"amount","op":"<","value":5000}]}`,
			approval.EvalContext{Amount: 5000}, false,
		},
		{
			"いずれか満たす",
			`{"any":[{"field":"amount","op":"==","value":1},{"field":"amount","op":"==","value":2}]}`,
			approval.EvalContext{Amount: 2}, true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cond, err := approval.ParseCondition(tc.json)
			if err != nil {
				t.Fatalf("条件式を解釈できません: %v", err)
			}
			got, err := cond.Matches(tc.ec)
			if err != nil {
				t.Fatalf("条件を評価できません: %v", err)
			}
			if got != tc.want {
				t.Errorf("評価結果が想定と異なります: got=%v want=%v", got, tc.want)
			}
		})
	}
}

// 未知の項目を参照する条件式は拒否する（任意の値を読ませない）。
func TestConditionRejectsUnknownField(t *testing.T) {
	cond, err := approval.ParseCondition(`{"all":[{"field":"password","op":"==","value":"x"}]}`)
	if err != nil {
		t.Fatalf("条件式を解釈できません: %v", err)
	}
	if _, err := cond.Matches(approval.EvalContext{}); err == nil {
		t.Error("未知の項目を参照する条件式が通ってしまいました")
	}
}
