// Package integration は、業務どうしの連携の「使うかどうか」を持つ。
//
// 考え方（2026-09-25 の持ち主の指示）
//
//   - 会社によって仕事の進め方が違う。**連携は選べるようにし、連携しなくても
//     各機能を単独で使える状態を保つ。**
//   - 画面には「結果が分かる短い選択肢」（例:「期限通知にも登録」）だけを出す。
//     使わない会社には、その選択肢自体を出さない（追加の入力を求めない）。
//   - **新しい連携を、既存の会社に黙って有効にしない。**既定は「使わない」。
//     管理者が設定で使うようにしてから、はじめて画面に出る。
//   - 連携の相手の機能を会社が使っていなければ、選択肢を出さない（勝手に有効化しない）。
//
// 連携ごとの「どちらを正とするか」は、それぞれの実装のコメントに書く。
// **何でも双方向に写さない。**
package bizlink

import (
	"context"
	"database/sql"
	"errors"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 連携の種類（integration_setting.code）。
const (
	// ScheduleDeadline は、予定と期限通知をつなぐ。
	ScheduleDeadline = "schedule_deadline"
	// PurchaseCost は、購買を案件の原価につなぐ。
	PurchaseCost = "purchase_cost"
	// StockPurchase は、在庫の不足から発注の下書きを作る。
	StockPurchase = "stock_purchase"
	// OrderPurchase は、受注から発注の下書きを作る。
	OrderPurchase = "order_purchase"
	// ReportQuote は、営業日報と見積・受注を結ぶ。
	ReportQuote = "report_quote"
	// ClaimCredit は、クレームから返品・返還請求につなぐ。
	ClaimCredit = "claim_credit"
	// AttendanceCost は、勤怠と案件の作業時間を突き合わせる。
	AttendanceCost = "attendance_cost"
)

// Setting は連携 1 つの設定。
type Setting struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
	FromModule  string `json:"from_module"`
	ToModule    string `json:"to_module"`
	Enabled     bool   `json:"enabled"`
	// DefaultOn は、使うときに作成・編集の画面で最初からチェックを入れておくか
	DefaultOn bool `json:"default_on"`
	// Available は、両側の機能を会社が使っているか。
	// 使っていなければ、設定の画面で「先に〇〇を使うようにしてください」と案内する
	Available bool `json:"available"`
	// UnavailableReason は、使えないときの理由（利用者に見せる文）
	UnavailableReason string `json:"unavailable_reason"`
	SortOrder         int    `json:"sort_order"`
	Version           int    `json:"version"`
}

// Service は連携の設定を読み書きする。
type Service struct{ db *store.DB }

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db} }

// List は連携の設定を並び順に返す。
func (s *Service) List(ctx context.Context) ([]Setting, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT code, name, description, from_module, to_module, enabled, default_on, sort_order, version
          FROM integration_setting ORDER BY sort_order, code`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Setting{}
	for rows.Next() {
		var t Setting
		var enabled, defaultOn int
		if err := rows.Scan(&t.Code, &t.Name, &t.Description, &t.FromModule, &t.ToModule,
			&enabled, &defaultOn, &t.SortOrder, &t.Version); err != nil {
			return nil, err
		}
		t.Enabled, t.DefaultOn = enabled == 1, defaultOn == 1
		list = append(list, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 両側の機能を使っているかを見る（使っていない連携は、画面で案内する）
	for i := range list {
		ok, why, err := s.available(ctx, list[i])
		if err != nil {
			return nil, err
		}
		list[i].Available, list[i].UnavailableReason = ok, why
	}
	return list, nil
}

// Active は、いま使える連携の短い一覧を返す（だれでも読める）。
//
// **設定の一覧（List）とは別にする。**設定の一覧は管理者だけが読めるが、
// それぞれの画面は「この連携を使う会社かどうか」を、ふつうの利用者にも知らせないと
// 「使わない設定です」と誤って表示してしまう。ここでは**名前と状態だけ**を返し、
// 説明・使えない理由・版などの設定の中身は返さない。
func (s *Service) Active(ctx context.Context) ([]Active, error) {
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	out := []Active{}
	for _, t := range list {
		if !t.Enabled || !t.Available {
			continue
		}
		out = append(out, Active{Code: t.Code, Name: t.Name, DefaultOn: t.DefaultOn})
	}
	return out, nil
}

// Active は、いま使える連携 1 つ（画面が選択肢を出すかどうかを決めるためだけのもの）。
type Active struct {
	Code      string `json:"code"`
	Name      string `json:"name"`
	DefaultOn bool   `json:"default_on"`
}

// available は、連携の両側の機能を会社が使っているかを返す。
func (s *Service) available(ctx context.Context, t Setting) (bool, string, error) {
	for _, id := range []string{t.FromModule, t.ToModule} {
		on, err := modules.IsEnabled(ctx, s.db.Read(), id)
		if err != nil {
			return false, "", err
		}
		if !on {
			return false, "「" + modules.Name(id) + "」を使う設定にすると、この連携を使えます。", nil
		}
	}
	return true, "", nil
}

// Use は、その連携を「いま使えるか」を返す（設定が有効で、両側の機能も使っている）。
//
// 画面に選択肢を出すかどうか、口で受け付けるかどうかの両方で使う。
func (s *Service) Use(ctx context.Context, code string) (bool, error) {
	var enabled int
	var from, to string
	switch err := s.db.Read().QueryRowContext(ctx,
		`SELECT enabled, from_module, to_module FROM integration_setting WHERE code = ?`, code).
		Scan(&enabled, &from, &to); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	if enabled != 1 {
		return false, nil
	}
	ok, _, err := s.available(ctx, Setting{FromModule: from, ToModule: to})
	return ok, err
}

// DefaultOn は、作成・編集の画面で最初からチェックを入れておくかを返す。
// 連携を使わない設定なら、常に false。
func (s *Service) DefaultOn(ctx context.Context, code string) (bool, error) {
	use, err := s.Use(ctx, code)
	if err != nil || !use {
		return false, err
	}
	var on int
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT default_on FROM integration_setting WHERE code = ?`, code).Scan(&on); err != nil {
		return false, err
	}
	return on == 1, nil
}

// Update は連携の設定を変える。
//
// **有効にしても、これまでの記録に予定や通知をさかのぼって作らない。**
// さかのぼりが要るときは、対象と件数を確かめられる管理者の操作を別に用意する。
func (s *Service) Update(ctx context.Context, code string, enabled, defaultOn bool, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var name, from, to string
		switch err := tx.QueryRowContext(ctx,
			`SELECT name, from_module, to_module FROM integration_setting WHERE code = ?`, code).
			Scan(&name, &from, &to); {
		case errors.Is(err, sql.ErrNoRows):
			return biz.InvalidField("code", "その連携はありません。")
		case err != nil:
			return err
		}
		if enabled {
			for _, id := range []string{from, to} {
				on, err := modules.IsEnabled(ctx, tx, id)
				if err != nil {
					return err
				}
				if !on {
					return biz.State("module_disabled",
						"「"+modules.Name(id)+"」を使っていないため、この連携は使えません。",
						"設定の「使う機能の選択」で、先に「"+modules.Name(id)+"」を使うようにしてください。")
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `
            UPDATE integration_setting SET enabled = ?, default_on = ?, updated_at = ?, updated_by = ?,
                   version = version + 1 WHERE code = ?`,
			boolInt(enabled), boolInt(defaultOn && enabled), timeutil.NowString(), actor.UserID, code); err != nil {
			return err
		}
		what := "使わない"
		if enabled {
			what = "使う"
			if defaultOn {
				what = "使う（はじめからチェックを入れる）"
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "integration_setting", 0,
			"連携「"+name+"」を「"+what+"」にしました", map[string]any{"code": code}))
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
