package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/testfixture"
)

// Phase 4 の業務の決まりのうち、実画面ではボタンを出さない・押せないようにしてある操作も、
// API を直接呼ばれたときにサーバーが止めることを確かめる（削除できない条件・状態の順序・理由の必須・予約の重なり）。

func succeeded(res response) bool {
	return res.status == http.StatusOK || res.status == http.StatusCreated
}

func TestProjectAndTaskWithRecordsCannotBeDeleted(t *testing.T) {
	oh := newOpsHarness(t)
	pid := createdID(t, oh.admin.do("POST", "/api/projects", map[string]any{"name": "社内の改修", "revenue_amount": 100000, "status": "active"}), "案件")
	taskID := createdID(t, oh.admin.do("POST", fmt.Sprintf("/api/projects/%d/tasks", pid), map[string]any{
		"name": "下地", "planned_start_on": todayPlus(-3), "planned_end_on": todayPlus(3),
	}), "工程")
	createdID(t, oh.emp.do("POST", "/api/work-logs", map[string]any{"work_date": todayPlus(-1), "project_id": pid, "task_id": taskID, "minutes": 60}), "作業の記録")

	// 作業の記録がある工程・案件は消せない（案件は「中止」にする）
	if code := errorCode(t, oh.admin.do("DELETE", fmt.Sprintf("/api/projects/%d/tasks/%d", pid, taskID), nil)); code != "has_records" {
		t.Errorf("作業の記録がある工程を消せました: %s", code)
	}
	if code := errorCode(t, oh.admin.do("DELETE", fmt.Sprintf("/api/projects/%d", pid), nil)); code != "has_records" {
		t.Errorf("作業の記録がある案件を消せました: %s", code)
	}
	// 記録の無い案件は消せる。閲覧専用は消せない
	empty := createdID(t, oh.admin.do("POST", "/api/projects", map[string]any{"name": "見込みの案件"}), "案件")
	if res := oh.viewer.do("DELETE", fmt.Sprintf("/api/projects/%d", empty), nil); res.status != http.StatusForbidden {
		t.Errorf("閲覧専用が案件を消せました: %d", res.status)
	}
	if res := oh.admin.do("DELETE", fmt.Sprintf("/api/projects/%d", empty), nil); !succeeded(res) {
		t.Errorf("記録の無い案件を消せません: %d %s", res.status, res.errorMessage())
	}
}

func TestStockCancelAdjustAndReleaseRules(t *testing.T) {
	oh := newOpsHarness(t)
	ctx := context.Background()
	itemID := createdID(t, oh.admin.do("POST", "/api/items", map[string]any{"name": "鋼板", "unit": "枚", "unit_cost": 1500}), "品目")
	move := func(kind string, qty int64) int64 {
		t.Helper()
		return createdID(t, oh.emp.do("POST", "/api/stock/moves", map[string]any{"item_id": itemID, "kind": kind, "quantity_milli": qty, "moved_on": todayPlus(0)}), kind)
	}
	cancel := func(id int64, reason string) response {
		return oh.emp.do("POST", fmt.Sprintf("/api/stock/moves/%d/cancel", id), map[string]any{"reason": reason})
	}
	recv := move("receive", 5000)
	issue := move("issue", 3000)

	// 取消は理由が必須。入庫を取り消すと手元がマイナスになる（先に出庫している）ときは止める
	if res := cancel(issue, " "); res.status != http.StatusUnprocessableEntity {
		t.Errorf("理由の無い取消: %d", res.status)
	}
	if code := errorCode(t, cancel(recv, "数え間違い")); code != "insufficient_stock" {
		t.Errorf("手元がマイナスになる取消: %s", code)
	}
	// 同じ記録は一度しか取り消せない
	if res := cancel(issue, "出していなかった"); !succeeded(res) {
		t.Fatalf("出庫を取り消せません: %d %s", res.status, res.errorMessage())
	}
	if code := errorCode(t, cancel(issue, "もう一度")); code != "already_cancelled" {
		t.Errorf("二度目の取消: %s", code)
	}

	// 引当の分には、引当の無い出庫で手を付けられない。引当を解除すると使える数量に戻る
	pid := createdID(t, oh.admin.do("POST", "/api/projects", map[string]any{"name": "棚の製作", "status": "active"}), "案件")
	allocID := createdID(t, oh.emp.do("POST", "/api/stock/allocations", map[string]any{"item_id": itemID, "project_id": pid, "quantity_milli": 4000}), "引当")
	res := oh.emp.do("POST", "/api/stock/moves", map[string]any{"item_id": itemID, "kind": "issue", "quantity_milli": 2000, "moved_on": todayPlus(0)})
	if code := errorCode(t, res); code != "insufficient_available" {
		t.Errorf("引当の分に手を付ける出庫: %s", code)
	}
	if res := oh.emp.do("POST", fmt.Sprintf("/api/stock/allocations/%d/release", allocID), map[string]any{}); !succeeded(res) {
		t.Fatalf("引当を解除できません: %d %s", res.status, res.errorMessage())
	}
	var detail struct {
		Item struct {
			OnHand    int64 `json:"on_hand_milli"`
			Allocated int64 `json:"allocated_milli"`
		} `json:"item"`
		Moves []struct {
			ID   int64  `json:"id"`
			Kind string `json:"kind"`
		} `json:"moves"`
	}
	oh.emp.do("GET", fmt.Sprintf("/api/items/%d", itemID), nil).decode(t, &detail)
	if detail.Item.OnHand != 5000 || detail.Item.Allocated != 0 {
		t.Errorf("引当の解除の後: %+v", detail.Item)
	}

	// 承認を使わない設定では、棚卸の差をその場で反映する。棚卸の調整の記録は取り消せない
	if _, err := oh.db.Write().ExecContext(ctx, `UPDATE approval_target_type SET enabled = 0 WHERE code = 'stock_adjustment'`); err != nil {
		t.Fatal(err)
	}
	if res := oh.emp.do("POST", "/api/stock/adjustments", map[string]any{"item_id": itemID, "counted_milli": 4000, "counted_on": todayPlus(0), "reason": "破損 1 枚"}); !succeeded(res) {
		t.Fatalf("棚卸の調整: %d %s", res.status, res.errorMessage())
	}
	oh.emp.do("GET", fmt.Sprintf("/api/items/%d", itemID), nil).decode(t, &detail)
	var adjust int64
	for _, m := range detail.Moves {
		if m.Kind == "adjust" {
			adjust = m.ID
		}
	}
	if detail.Item.OnHand != 4000 || adjust == 0 {
		t.Fatalf("棚卸の調整の後: 手元 %d・記録 %+v", detail.Item.OnHand, detail.Moves)
	}
	if code := errorCode(t, cancel(adjust, "やり直し")); code != "invalid_state" {
		t.Errorf("棚卸の調整の記録を取り消せました: %s", code)
	}
}

func TestExpenseWithdrawSettleAndUnsettle(t *testing.T) {
	oh := newOpsHarness(t)
	ctx := context.Background()
	var bossUser int64
	if err := oh.db.Read().QueryRowContext(ctx, `SELECT id FROM app_user WHERE login_id = 'boss'`).Scan(&bossUser); err != nil {
		t.Fatal(err)
	}
	testfixture.EnableApprovalTarget(t, oh.db, "expense_request")
	testfixture.Route(t, oh.db, "expense_request", "部長の承認", 100, "",
		testfixture.RouteStep{StepNo: 1, Name: "部長承認", ApproverKind: approval.ApproverUser, ApproverUserID: bossUser})

	lines := []map[string]any{{"spent_on": todayPlus(-1), "category": "transport", "description": "電車", "amount": 1200, "tax_rate": 10}}
	id := createdID(t, oh.emp.do("POST", "/api/expenses", map[string]any{"title": "交通費", "lines": lines}), "経費")
	path := fmt.Sprintf("/api/expenses/%d", id)
	var d struct {
		Claim struct {
			Status  string `json:"status"`
			Version int    `json:"version"`
		} `json:"claim"`
	}
	state := func() string {
		t.Helper()
		oh.emp.do("GET", path, nil).decode(t, &d)
		return d.Claim.Status
	}
	edit := func(title string) response {
		state()
		return oh.emp.do("PUT", path, map[string]any{"title": title, "lines": lines, "version": d.Claim.Version})
	}

	// 申請中は直せない。取り下げると直せる
	if res := oh.emp.do("POST", path+"/submit", map[string]any{}); !succeeded(res) || state() != "pending" {
		t.Fatalf("申請: %d %s（状態 %s）", res.status, res.errorMessage(), d.Claim.Status)
	}
	if res := edit("書き換え"); res.status != http.StatusConflict {
		t.Errorf("申請中の経費を直せました: %d", res.status)
	}
	if res := oh.emp.do("POST", path+"/withdraw", map[string]any{}); !succeeded(res) || state() != "withdrawn" {
		t.Fatalf("取下げ: %d %s（状態 %s）", res.status, res.errorMessage(), d.Claim.Status)
	}
	if res := edit("交通費（訂正）"); !succeeded(res) {
		t.Errorf("取り下げた経費を直せません: %d %s", res.status, res.errorMessage())
	}

	// 承認を使わない設定にして申請し直すと精算待ち → 精算。精算済みは本人でも直せない・消せない
	if _, err := oh.db.Write().ExecContext(ctx, `UPDATE approval_target_type SET enabled = 0 WHERE code = 'expense_request'`); err != nil {
		t.Fatal(err)
	}
	if res := oh.emp.do("POST", path+"/submit", map[string]any{}); !succeeded(res) || state() != "approved" {
		t.Fatalf("申請し直し: %d %s（状態 %s）", res.status, res.errorMessage(), d.Claim.Status)
	}
	if res := oh.admin.do("POST", "/api/expenses/settle", map[string]any{"ids": []int64{id}, "paid_on": todayPlus(0)}); !succeeded(res) || state() != "paid" {
		t.Fatalf("精算: %d %s（状態 %s）", res.status, res.errorMessage(), d.Claim.Status)
	}
	if res := edit("精算の後の書き換え"); res.status != http.StatusConflict {
		t.Errorf("精算済みの経費を直せました: %d", res.status)
	}
	if res := oh.emp.do("DELETE", path, nil); res.status != http.StatusConflict {
		t.Errorf("精算済みの経費を消せました: %d", res.status)
	}
	// 精算の取消は、精算の権限がある人が理由を書いて行う。取り消すと精算待ちに戻る
	if res := oh.emp.do("POST", path+"/unsettle", map[string]any{"reason": "間違えた"}); res.status != http.StatusForbidden {
		t.Errorf("一般社員が精算を取り消せました: %d", res.status)
	}
	if res := oh.admin.do("POST", path+"/unsettle", map[string]any{"reason": ""}); res.status != http.StatusUnprocessableEntity {
		t.Errorf("理由の無い精算の取消: %d", res.status)
	}
	if res := oh.admin.do("POST", path+"/unsettle", map[string]any{"reason": "振込の先を間違えた"}); !succeeded(res) || state() != "approved" {
		t.Errorf("精算の取消: %d %s（状態 %s）", res.status, res.errorMessage(), d.Claim.Status)
	}
}

func TestVehicleReservationsConflictAndBlockDeletion(t *testing.T) {
	oh := newOpsHarness(t)
	if _, err := modules.Enable(context.Background(), oh.db, modules.Schedule, true, nil); err != nil {
		t.Fatal(err)
	}
	vid := createdID(t, oh.admin.do("POST", "/api/vehicles", map[string]any{"name": "営業車 1 号", "plate_no": "品川 500 あ 12-34", "capacity": 5}), "車")
	day := todayPlus(3)
	reserve := func(c *client, title, from, to string, private bool) response {
		return c.do("POST", "/api/schedule/events", map[string]any{
			"title": title, "start_date": day, "start_time": from, "end_date": day, "end_time": to,
			"scope": "personal", "vehicle_id": vid, "is_private": private,
		})
	}
	createdID(t, reserve(oh.emp, "山田工業へ納品", "10:00", "12:00", true), "車の予約")
	// 同じ車・重なる時間は予約できない。相手の予定が非公開なら、件名は伏せる
	res := reserve(oh.other, "下見", "11:00", "13:00", false)
	if code := errorCode(t, res); code != "vehicle_conflict" {
		t.Fatalf("重なる予約: %d %s", res.status, code)
	}
	if msg := res.errorMessage(); strings.Contains(msg, "山田工業") || !strings.Contains(msg, "予定あり") {
		t.Errorf("非公開の予定の件名が見えます: %s", msg)
	}
	// 境目（12:00 から）は予約できる。閲覧専用は予約できない
	createdID(t, reserve(oh.other, "下見", "12:00", "13:00", false), "続けての予約")
	if res := reserve(oh.viewer, "私用", "14:00", "15:00", false); res.status != http.StatusForbidden {
		t.Errorf("閲覧専用が車を予約できました: %d", res.status)
	}
	// これからの予約がある車は削除できない
	if code := errorCode(t, oh.admin.do("DELETE", fmt.Sprintf("/api/vehicles/%d", vid), nil)); code != "has_reservations" {
		t.Errorf("予約のある車を削除できました: %s", code)
	}
	// 運転の記録は本人が付けられ、走行距離が進む。消せるのは車両を管理する人だけ
	logID := createdID(t, oh.emp.do("POST", fmt.Sprintf("/api/vehicles/%d/logs", vid), map[string]any{
		"driven_on": todayPlus(0), "start_km": 12000, "end_km": 12048, "purpose": "納品の下見",
	}), "運転の記録")
	var v struct {
		Vehicle struct {
			OdometerKm int64 `json:"odometer_km"`
		} `json:"vehicle"`
	}
	oh.emp.do("GET", fmt.Sprintf("/api/vehicles/%d", vid), nil).decode(t, &v)
	if v.Vehicle.OdometerKm != 12048 {
		t.Errorf("運転の記録の後の走行距離: %d", v.Vehicle.OdometerKm)
	}
	logPath := fmt.Sprintf("/api/vehicles/%d/logs/%d", vid, logID)
	if res := oh.emp.do("DELETE", logPath, nil); res.status != http.StatusForbidden {
		t.Errorf("一般社員が運転の記録を消せました: %d", res.status)
	}
	if res := oh.admin.do("DELETE", logPath, nil); !succeeded(res) {
		t.Errorf("管理者が運転の記録を消せません: %d %s", res.status, res.errorMessage())
	}
}

func TestClaimResolutionAndDeletionRules(t *testing.T) {
	oh := newOpsHarness(t)
	id := createdID(t, oh.emp.do("POST", "/api/claims", map[string]any{"title": "部品の傷", "received_on": todayPlus(0), "assignee_employee_id": oh.empID}), "クレーム")
	path := fmt.Sprintf("/api/claims/%d", id)
	var d struct {
		Claim struct {
			Status  string `json:"status"`
			Version int    `json:"version"`
		} `json:"claim"`
	}
	state := func() string {
		t.Helper()
		oh.emp.do("GET", path, nil).decode(t, &d)
		return d.Claim.Status
	}
	save := func(status, countermeasure string) response {
		state()
		return oh.emp.do("PUT", path, map[string]any{
			"title": "部品の傷", "received_on": todayPlus(0), "assignee_employee_id": oh.empID,
			"status": status, "countermeasure": countermeasure, "version": d.Claim.Version,
		})
	}
	action := func(c *client) response {
		return c.do("POST", path+"/actions", map[string]any{"acted_on": todayPlus(0), "kind": "contact", "note": "お客様に電話した"})
	}

	// 解決・完了にするには対応内容（再発防止策）が必須
	if res := save("resolved", ""); res.status != http.StatusUnprocessableEntity {
		t.Errorf("対応内容なしで解決にできました: %d", res.status)
	}
	// 経過を記録すると「対応中」になる。閲覧専用は記録できない
	if res := action(oh.viewer); res.status != http.StatusForbidden {
		t.Errorf("閲覧専用が経過を記録できました: %d", res.status)
	}
	if res := action(oh.emp); !succeeded(res) {
		t.Fatalf("経過を記録できません: %d %s", res.status, res.errorMessage())
	}
	if s := state(); s != "in_progress" {
		t.Errorf("経過の後の状態: %s", s)
	}
	// 経過のあるクレームは、受付に戻しても削除できない（削除は二重に登録したときのため）
	if res := save("open", ""); !succeeded(res) {
		t.Fatalf("受付に戻せません: %d %s", res.status, res.errorMessage())
	}
	if code := errorCode(t, oh.admin.do("DELETE", path, nil)); code != "has_actions" {
		t.Errorf("経過のあるクレームを削除できました: %s", code)
	}
	// 完了にしたクレームには経過を足せない
	if res := save("closed", "交換品を納めた。梱包に角の保護材を入れる。"); !succeeded(res) {
		t.Fatalf("完了にできません: %d %s", res.status, res.errorMessage())
	}
	if code := errorCode(t, action(oh.emp)); code != "invalid_state" {
		t.Errorf("完了したクレームに経過を足せました: %s", code)
	}
}

func TestEquipmentInspectionControlsLending(t *testing.T) {
	oh := newOpsHarness(t)
	eid := createdID(t, oh.admin.do("POST", "/api/equipment", map[string]any{"name": "測定器", "inspection_due_on": todayPlus(10)}), "備品")
	base := fmt.Sprintf("/api/equipment/%d", eid)
	inspect := func(c *client, result, next string) response {
		return c.do("POST", base+"/inspections", map[string]any{"inspected_on": todayPlus(0), "result": result, "next_due_on": next})
	}
	var d struct {
		Equipment struct {
			Status          string `json:"status"`
			InspectionDueOn string `json:"inspection_due_on"`
		} `json:"equipment"`
	}
	// 点検の記録は備品を管理する人だけ
	if res := inspect(oh.emp, "ok", ""); res.status != http.StatusForbidden {
		t.Errorf("一般社員が点検を記録できました: %d", res.status)
	}
	// 不具合があれば「修理・点検中」になり、貸し出せない
	if res := inspect(oh.admin, "ng", ""); !succeeded(res) {
		t.Fatalf("点検を記録できません: %d %s", res.status, res.errorMessage())
	}
	oh.admin.do("GET", base, nil).decode(t, &d)
	if d.Equipment.Status != "repair" {
		t.Errorf("不具合の後の状態: %s", d.Equipment.Status)
	}
	if code := errorCode(t, oh.emp.do("POST", base+"/lend", map[string]any{})); code != "not_available" {
		t.Errorf("修理中の備品を借りられました: %s", code)
	}
	// 問題なしで使える状態に戻り、次の期限が変わる
	next := todayPlus(180)
	if res := inspect(oh.admin, "ok", next); !succeeded(res) {
		t.Fatalf("点検を記録できません: %d %s", res.status, res.errorMessage())
	}
	oh.admin.do("GET", base, nil).decode(t, &d)
	if d.Equipment.Status != "available" || d.Equipment.InspectionDueOn != next {
		t.Errorf("問題なしの後: %+v", d.Equipment)
	}
	createdID(t, oh.emp.do("POST", base+"/lend", map[string]any{}), "点検の後の貸出")
}
