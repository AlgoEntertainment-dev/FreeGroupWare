package approval_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
	"gyomu/app/internal/testfixture"
	"gyomu/app/internal/timeutil"
)

// 代理承認の設定（期間の境目・自分を代理にしない・重なり・代理の代理・自分の申請・終了・変更・お知らせ・操作履歴）を、
// 時計を差し替えて確かめる（実際の時間は待たない）。

type clock struct {
	t   *testing.T
	now time.Time
}

// set は日本時間の「2006-01-02 15:04」にする。
func (c *clock) set(s string) {
	c.t.Helper()
	tm, err := time.ParseInLocation("2006-01-02 15:04", s, timeutil.JST)
	if err != nil {
		c.t.Fatal(err)
	}
	c.now = tm.UTC()
}

func (c *clock) fn() time.Time { return c.now }

func withClock(t *testing.T, s *scenario, start string) *clock {
	t.Helper()
	c := &clock{t: t}
	c.set(start)
	s.engine.SetClock(c.fn)
	return c
}

func actor(id int64, login string) biz.Actor { return biz.Actor{UserID: id, LoginID: login} }

// notices は、その人に届いた、ある種類のお知らせの件名。
func notices(t *testing.T, db *store.DB, userID int64, kind string) []string {
	t.Helper()
	rows, err := db.Read().QueryContext(context.Background(), `
        SELECT n.title FROM notification n JOIN notification_recipient r ON r.notification_id = n.id
        WHERE r.user_id = ? AND n.kind = ? ORDER BY n.id`, userID, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func submitTarget(t *testing.T, s *scenario, targetID, requester int64, title string) *approval.Request {
	t.Helper()
	req, err := s.engine.Submit(context.Background(), approval.SubmitInput{
		TargetType: "expense_request", TargetID: targetID, Title: title, Amount: 1000, RequesterUserID: requester,
	})
	if err != nil {
		t.Fatalf("申請に失敗しました: %v", err)
	}
	return req
}

func pendingIDs(t *testing.T, s *scenario, userID int64) map[int64][]string {
	t.Helper()
	uid := userID
	list, _, err := s.engine.List(context.Background(), approval.ListFilter{PendingForUserID: &uid, AllDepartments: true})
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64][]string{}
	for _, r := range list {
		out[r.ID] = r.DelegatedFrom
	}
	return out
}

func TestDelegationPeriodBoundaries(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)
	c := withClock(t, s, "2026-09-10 10:00")
	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "課長承認", ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})

	// 課長が、あす・あさっての 2 日間、高橋代理に代理を頼む
	d, err := s.engine.CreateDelegation(ctx, approval.DelegationInput{
		FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-11", EndsOn: "2026-09-12", Reason: "出張"}, actor(s.kacho, "kacho"))
	if err != nil {
		t.Fatalf("代理を頼めません: %v", err)
	}
	if d.Status != approval.DelegationScheduled || d.StatusLabel != "これから" || d.FromName != "佐藤課長" || d.ToName != "高橋代理" {
		t.Fatalf("頼んだ代理: %+v", d)
	}
	if got := notices(t, s.db, s.daiko, approval.KindDelegation); len(got) != 1 || !strings.Contains(got[0], "佐藤課長さんの代理") {
		t.Fatalf("代理の人へのお知らせ: %v", got)
	}

	reqA := submitTarget(t, s, 1, s.ippan, "交通費")
	// 期間の前の日（23:59）は、代理の人は承認できず、承認待ちにも出ない
	c.set("2026-09-10 23:59")
	if _, err := s.engine.Act(ctx, approval.ActInput{RequestID: reqA.ID, Action: approval.ActionApprove, ActorUserID: s.daiko}); !errors.Is(err, approval.ErrNotAssignee) {
		t.Fatalf("期間の前に代理で承認できました: %v", err)
	}
	if n, _ := s.engine.PendingCount(ctx, s.daiko); n != 0 {
		t.Fatalf("期間の前の代理の人の承認待ち: %d 件", n)
	}
	if len(pendingIDs(t, s, s.daiko)) != 0 {
		t.Fatal("期間の前に、代理の人の承認待ちに出ました")
	}
	// 期間の最初の日の 0 時から、代理の人の承認待ちに「（佐藤課長さんの代理）」として出る
	c.set("2026-09-11 00:00")
	if n, _ := s.engine.PendingCount(ctx, s.daiko); n != 1 {
		t.Fatalf("期間中の代理の人の承認待ち: %d 件", n)
	}
	if from := pendingIDs(t, s, s.daiko)[reqA.ID]; len(from) != 1 || from[0] != "佐藤課長" {
		t.Fatalf("代理として届いている申請の表示: %v", from)
	}
	inv, err := s.engine.Involvement(ctx, reqA.ID, s.daiko)
	if err != nil {
		t.Fatal(err)
	}
	if !inv.CanAct || len(inv.OnBehalfOf) != 1 || inv.OnBehalfOf[0] != "佐藤課長" {
		t.Fatalf("代理の人の関わり: %+v", inv)
	}
	// 本人の承認待ちも、そのまま残る（本人も操作できる）
	if n, _ := s.engine.PendingCount(ctx, s.kacho); n != 1 {
		t.Fatalf("課長本人の承認待ち: %d 件", n)
	}

	// 期間の最後の日の 23:59 までは、代理で承認できる。履歴と操作履歴に「代理」と残る
	c.set("2026-09-12 23:59")
	after, err := s.engine.Act(ctx, approval.ActInput{RequestID: reqA.ID, Action: approval.ActionApprove, ActorUserID: s.daiko, Comment: "代理で確認しました"})
	if err != nil {
		t.Fatalf("期間の最後の日に代理で承認できません: %v", err)
	}
	if after.Status != approval.StatusApproved {
		t.Fatalf("代理の承認後の状態: %s", after.Status)
	}
	last := after.Actions[len(after.Actions)-1]
	if last.ActorName != "高橋代理" || last.OnBehalfName != "佐藤課長" {
		t.Fatalf("承認の履歴: %+v", last)
	}
	var summary, detail string
	if err := s.db.Read().QueryRowContext(ctx, `SELECT summary, detail_json FROM audit_log WHERE action = 'approval_approve' ORDER BY id DESC LIMIT 1`).
		Scan(&summary, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "（佐藤課長さんの代理）") || !strings.Contains(detail, "on_behalf_of_user_id") {
		t.Fatalf("操作履歴: %s %s", summary, detail)
	}

	// 期間中に届いた申請は、代理の人にも「承認をお願いします（○○さんの代理）」と知らせる
	reqB := submitTarget(t, s, 2, s.ippan, "備品")
	got := notices(t, s.db, s.daiko, "approval_requested")
	if len(got) != 1 || !strings.Contains(got[0], "佐藤課長さんの代理") {
		t.Fatalf("代理の人への承認の依頼: %v", got)
	}
	// 期間の次の日の 0 時からは、代理で承認できず、承認待ちにも出ない
	c.set("2026-09-13 00:00")
	if _, err := s.engine.Act(ctx, approval.ActInput{RequestID: reqB.ID, Action: approval.ActionApprove, ActorUserID: s.daiko}); !errors.Is(err, approval.ErrNotAssignee) {
		t.Fatalf("期間の後に代理で承認できました: %v", err)
	}
	if n, _ := s.engine.PendingCount(ctx, s.daiko); n != 0 {
		t.Fatalf("期間の後の代理の人の承認待ち: %d 件", n)
	}
	if d, _ := s.engine.Delegation(ctx, d.ID); d.Status != approval.DelegationExpired {
		t.Fatalf("期間が終わった代理の状態: %+v", d)
	}
	// 期間の前に申請された分のお知らせは、代理の人には届いていない（本人に届いている）
	if got := notices(t, s.db, s.kacho, "approval_requested"); len(got) != 2 {
		t.Fatalf("課長本人への承認の依頼: %v", got)
	}
}

func TestDelegationValidation(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)
	withClock(t, s, "2026-09-10 10:00")
	kacho := actor(s.kacho, "kacho")
	create := func(in approval.DelegationInput) error {
		_, err := s.engine.CreateDelegation(ctx, in, kacho)
		return err
	}
	field := func(err error) string {
		var v *biz.ValidationError
		if !errors.As(err, &v) {
			return ""
		}
		for k := range v.Fields {
			return k
		}
		return ""
	}
	cases := []struct {
		name  string
		in    approval.DelegationInput
		field string
	}{
		{"自分を代理にする", approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.kacho, StartsOn: "2026-09-11", EndsOn: "2026-09-12"}, "to_user_id"},
		{"終了日が開始日より前", approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-12", EndsOn: "2026-09-11"}, "ends_on"},
		{"開始日がきのう", approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-09", EndsOn: "2026-09-12"}, "starts_on"},
		{"日付でない", approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "9/11", EndsOn: "2026-09-12"}, "starts_on"},
		{"1 年を超える", approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-11", EndsOn: "2027-09-11"}, "ends_on"},
		{"承認の権限の無い人を代理にする", approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.ippan, StartsOn: "2026-09-11", EndsOn: "2026-09-12"}, "to_user_id"},
		{"承認の権限の無い人が代理を立てる", approval.DelegationInput{FromUserID: s.ippan, ToUserID: s.daiko, StartsOn: "2026-09-11", EndsOn: "2026-09-12"}, "from_user_id"},
		{"理由が長すぎる", approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-11", EndsOn: "2026-09-12", Reason: strings.Repeat("あ", 201)}, "reason"},
	}
	for _, c := range cases {
		if got := field(create(c.in)); got != c.field {
			t.Errorf("%s: 項目 %q のエラーのはずが %q", c.name, c.field, got)
		}
	}
	// 無効な人は代理にできない
	if _, err := s.db.Write().ExecContext(ctx, `UPDATE app_user SET is_active = 0 WHERE id = ?`, s.bucho); err != nil {
		t.Fatal(err)
	}
	if got := field(create(approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.bucho, StartsOn: "2026-09-11", EndsOn: "2026-09-12"})); got != "to_user_id" {
		t.Errorf("無効な人を代理にできました: %q", got)
	}
	if _, err := s.db.Write().ExecContext(ctx, `UPDATE app_user SET is_active = 1 WHERE id = ?`, s.bucho); err != nil {
		t.Fatal(err)
	}

	// 1 日だけの代理（開始日と終了日が同じ）はできる
	if err := create(approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-11", EndsOn: "2026-09-11"}); err != nil {
		t.Fatalf("1 日だけの代理: %v", err)
	}
	// 期間が重なる代理は断る（黙って置き換えない）。重ならなければ頼める
	first, err := s.engine.CreateDelegation(ctx, approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-14", EndsOn: "2026-09-18"}, kacho)
	if err != nil {
		t.Fatal(err)
	}
	if err := create(approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.bucho, StartsOn: "2026-09-18", EndsOn: "2026-09-20"}); !biz.IsCode(err, approval.CodeDelegationOverlap) {
		t.Fatalf("重なる代理: %v", err)
	}
	if err := create(approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.bucho, StartsOn: "2026-09-19", EndsOn: "2026-09-20"}); err != nil {
		t.Fatalf("重ならない代理: %v", err)
	}
	// 代理の代理はできない: 代理を頼まれている期間に、自分の代理を立てる
	daiko := actor(s.daiko, "daiko")
	if _, err := s.engine.CreateDelegation(ctx, approval.DelegationInput{FromUserID: s.daiko, ToUserID: s.bucho, StartsOn: "2026-09-15", EndsOn: "2026-09-16"}, daiko); !biz.IsCode(err, approval.CodeDelegationChain) {
		t.Fatalf("代理を頼まれている人が自分の代理を立てられました: %v", err)
	}
	// 代理の代理はできない: 不在の予定の人（自分の代理を立てている人）を代理にする
	bucho := actor(s.bucho, "bucho")
	if _, err := s.engine.CreateDelegation(ctx, approval.DelegationInput{FromUserID: s.bucho, ToUserID: s.kacho, StartsOn: "2026-09-15", EndsOn: "2026-09-15"}, bucho); !biz.IsCode(err, approval.CodeDelegationChain) {
		t.Fatalf("不在の予定の人を代理にできました: %v", err)
	}
	// 課長の代理を終了すれば、高橋代理は自分の代理を立てられる
	if _, err := s.engine.EndDelegation(ctx, first.ID, first.Version, kacho); err != nil {
		t.Fatal(err)
	}
	if _, err := s.engine.CreateDelegation(ctx, approval.DelegationInput{FromUserID: s.daiko, ToUserID: s.bucho, StartsOn: "2026-09-15", EndsOn: "2026-09-16"}, daiko); err != nil {
		t.Fatalf("終了した後の代理: %v", err)
	}
}

func TestDelegateCannotApproveOwnRequest(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)
	withClock(t, s, "2026-09-10 10:00")
	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})
	if _, err := s.engine.CreateDelegation(ctx, approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-10", EndsOn: "2026-09-20"},
		actor(s.kacho, "kacho")); err != nil {
		t.Fatal(err)
	}
	// 代理の人（高橋代理）自身の申請
	req := submitTarget(t, s, 5, s.daiko, "高橋代理の経費")
	if _, err := s.engine.Act(ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.daiko}); !errors.Is(err, approval.ErrOwnRequest) {
		t.Fatalf("代理で自分の申請を承認できました: %v", err)
	}
	if n, _ := s.engine.PendingCount(ctx, s.daiko); n != 0 {
		t.Fatalf("自分の申請が代理の承認待ちに数えられています: %d", n)
	}
	if got := notices(t, s.db, s.daiko, "approval_requested"); len(got) != 0 {
		t.Fatalf("自分の申請の承認の依頼が届きました: %v", got)
	}
	if inv, _ := s.engine.Involvement(ctx, req.ID, s.daiko); inv.CanAct {
		t.Fatalf("自分の申請を代理で操作できる扱いです: %+v", inv)
	}
	// 本人（課長）は承認できる
	if _, err := s.engine.Act(ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.kacho}); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateAndEndDelegation(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)
	c := withClock(t, s, "2026-09-10 10:00")
	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})
	// 管理者の代わりに部長が、課長の代理を設定する（頼んだ人と設定した人が違う）
	admin := actor(s.bucho, "bucho")
	d, err := s.engine.CreateDelegation(ctx, approval.DelegationInput{FromUserID: s.kacho, ToUserID: s.daiko, StartsOn: "2026-09-10", EndsOn: "2026-09-11"}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if got := notices(t, s.db, s.kacho, approval.KindDelegation); len(got) != 1 || !strings.Contains(got[0], "代理: 高橋代理さん") {
		t.Fatalf("頼んだ人へのお知らせ: %v", got)
	}
	// 古い版での変更は競合
	if _, err := s.engine.UpdateDelegation(ctx, d.ID, approval.DelegationInput{ToUserID: s.daiko, StartsOn: "2026-09-10", EndsOn: "2026-09-15", Version: d.Version + 1}, admin); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("古い版で変更できました: %v", err)
	}
	// 始まっている代理の開始日は変えられない。終了日は延ばせる
	var verr *biz.ValidationError
	if _, err := s.engine.UpdateDelegation(ctx, d.ID, approval.DelegationInput{ToUserID: s.daiko, StartsOn: "2026-09-12", EndsOn: "2026-09-15", Version: d.Version}, admin); !errors.As(err, &verr) || verr.Fields["starts_on"] == "" {
		t.Fatalf("始まっている代理の開始日を変えられました: %v", err)
	}
	d, err = s.engine.UpdateDelegation(ctx, d.ID, approval.DelegationInput{ToUserID: s.daiko, StartsOn: "2026-09-10", EndsOn: "2026-09-15", Reason: "出張が延びた", Version: d.Version}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if d.EndsOn != "2026-09-15" || d.Reason != "出張が延びた" || d.Version != 2 {
		t.Fatalf("変更の結果: %+v", d)
	}
	req := submitTarget(t, s, 7, s.ippan, "交通費")
	c.set("2026-09-14 09:00")
	if n, _ := s.engine.PendingCount(ctx, s.daiko); n != 1 {
		t.Fatalf("延ばした期間の承認待ち: %d", n)
	}
	// 終了すると、期間中でも代理で承認できない
	d, err = s.engine.EndDelegation(ctx, d.ID, d.Version, admin)
	if err != nil {
		t.Fatal(err)
	}
	if d.IsActive || d.Status != approval.DelegationEnded {
		t.Fatalf("終了の結果: %+v", d)
	}
	if _, err := s.engine.Act(ctx, approval.ActInput{RequestID: req.ID, Action: approval.ActionApprove, ActorUserID: s.daiko}); !errors.Is(err, approval.ErrNotAssignee) {
		t.Fatalf("終了した代理で承認できました: %v", err)
	}
	if _, err := s.engine.EndDelegation(ctx, d.ID, d.Version, admin); !biz.IsCode(err, approval.CodeDelegationClosed) {
		t.Fatalf("終了した代理をもう一度終了できました: %v", err)
	}
	if _, err := s.engine.UpdateDelegation(ctx, d.ID, approval.DelegationInput{ToUserID: s.daiko, StartsOn: "2026-09-10", EndsOn: "2026-09-20", Version: d.Version}, admin); !biz.IsCode(err, approval.CodeDelegationClosed) {
		t.Fatalf("終了した代理を変更できました: %v", err)
	}
	got := notices(t, s.db, s.daiko, approval.KindDelegation)
	if len(got) != 3 || !strings.Contains(got[2], "終わりました") {
		t.Fatalf("代理の人へのお知らせ（頼まれた・変わった・終わった）: %v", got)
	}
	// 操作履歴: 設定・変更・終了の 3 件
	var n int
	if err := s.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target_type = 'approval_delegation' AND target_id = ?`, d.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("代理承認の操作履歴: %d 件", n)
	}
	// 一覧: 終わったものは既定では出さない
	if list, _ := s.engine.Delegations(ctx, approval.DelegationFilter{Mine: s.kacho}); len(list) != 0 {
		t.Fatalf("終わった代理が一覧に出ています: %+v", list)
	}
	if list, _ := s.engine.Delegations(ctx, approval.DelegationFilter{Mine: s.kacho, IncludeClosed: true}); len(list) != 1 || list[0].StatusLabel != "終了" {
		t.Fatalf("終わったものも含めた一覧: %+v", list)
	}
}

func TestInvolvementAndCandidates(t *testing.T) {
	ctx := context.Background()
	s := newScenario(t)
	withClock(t, s, "2026-09-10 10:00")
	testfixture.Route(t, s.db, "expense_request", "通常", 100, "",
		testfixture.RouteStep{StepNo: 1, ApproverKind: approval.ApproverUser, ApproverUserID: s.kacho})
	req := submitTarget(t, s, 9, s.ippan, "交通費")
	for name, c := range map[string]struct {
		uid    int64
		canAct bool
	}{"申請者": {s.ippan, false}, "承認者": {s.kacho, true}, "関係の無い人": {s.bucho, false}} {
		inv, err := s.engine.Involvement(ctx, req.ID, c.uid)
		if err != nil {
			t.Fatal(err)
		}
		if inv.CanAct != c.canAct {
			t.Errorf("%s: %+v", name, inv)
		}
	}
	// 代理の人・本来の承認者に選べるのは、ログインできて承認の権限（見る・承認する）がある人だけ
	list, err := s.engine.DelegationCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, c := range list {
		names = append(names, c.Name)
	}
	joined := strings.Join(names, ",")
	if strings.Contains(joined, "山田太郎") || !strings.Contains(joined, "高橋代理") || !strings.Contains(joined, "佐藤課長") {
		t.Fatalf("選べる人: %v", names)
	}
}
