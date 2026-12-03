package server

// 資金繰り（売掛の入金予定と買掛の支払予定をまとめて見る）の口。
//
// **新しい記録は作らない。**すでにある請求書・入金・買掛・支払を読んで並べるだけ。
//
// **銀行とはつながっていない。**出る残高は「記録した入出金から計算した見込み」で、
// 実際の銀行の残高ではない。開始残高は人が入れる。
//
// 見える範囲
//   - 売る側（入金予定・入金）は、請求書を見る権限のある人だけ
//   - 買う側（支払予定・支払）は、買掛を見る権限のある人だけ
//   - 片方しか見られない人には、その片方だけを出す（もう片方は 0 のままで、画面にも出さない）

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/cashflow"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/timeutil"
)

func (s *Server) handleCashflow(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if p == nil {
		return httpx.Unauthorized()
	}

	// 見られる側を決める（機能を使っていて、権限もある側だけ）
	in, err := s.moduleOn(ctx, modules.Invoice)
	if err != nil {
		return err
	}
	pur, err := s.moduleOn(ctx, modules.Purchase)
	if err != nil {
		return err
	}
	canIn := in && p.Has(rbac.PermInvoiceRead)
	canOut := pur && p.Has(rbac.PermPayableRead)
	if !canIn && !canOut {
		return httpx.Forbidden("請求書か買掛のどちらかを見る権限が要ります。")
	}

	q := r.URL.Query()
	from := strings.TrimSpace(q.Get("from"))
	to := strings.TrimSpace(q.Get("to"))
	if from == "" || to == "" {
		// 既定は、今月からの 6 か月
		today := timeutil.DateIn(timeutil.Now(), timeutil.JST)
		from = today[:8] + "01"
		to = addMonthsEnd(from, 5)
	}
	if from > to {
		return biz.InvalidField("from", "はじめの日を、終わりの日より前にしてください。")
	}
	opening, _ := strconv.ParseInt(q.Get("opening"), 10, 64)

	rep, err := s.cashflow.Build(ctx, cashflow.Input{
		From: from, To: to, Unit: q.Get("unit"),
		Opening:  opening,
		Forecast: q.Get("forecast") == "1",
		// **見られない側は数えない**（合計にも出さない）
		CanSeeIn: canIn, CanSeeOut: canOut,
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
	return nil
}

// addMonthsEnd は、その月から n か月後の月末の日付を返す。
func addMonthsEnd(firstOfMonth string, n int) string {
	t, err := timeutil.ParseDate(firstOfMonth, timeutil.JST)
	if err != nil {
		return firstOfMonth
	}
	// 翌月の 0 日 = その月の末日
	end := t.AddDate(0, n+1, 0).AddDate(0, 0, -1)
	return end.Format(timeutil.DateLayout)
}

// moduleOn は、その機能を会社が使っているかを返す。
func (s *Server) moduleOn(ctx context.Context, id string) (bool, error) {
	return modules.IsEnabled(ctx, s.db.Read(), id)
}

// handleCashflowDetail は、資金繰りの内訳（1 件ずつ）を返す（2026-09-26 の持ち主の指示）。
//
// 合計だけでは「どの請求・どの買掛でそうなったか」が分からないため。
// **読むだけ。**新しい記録は作らない。
func (s *Server) handleCashflowDetail(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	if p == nil {
		return httpx.Unauthorized()
	}
	inv, err := s.moduleOn(ctx, modules.Invoice)
	if err != nil {
		return err
	}
	pur, err := s.moduleOn(ctx, modules.Purchase)
	if err != nil {
		return err
	}
	canIn := inv && p.Has(rbac.PermInvoiceRead)
	canOut := pur && p.Has(rbac.PermPayableRead)
	if !canIn && !canOut {
		return httpx.Forbidden("請求書か買掛のどちらかを見る権限が要ります。")
	}

	q := r.URL.Query()
	from := strings.TrimSpace(q.Get("from"))
	to := strings.TrimSpace(q.Get("to"))
	if from == "" || to == "" {
		return biz.InvalidField("from", "期間を選んでください。")
	}
	if from > to {
		return biz.InvalidField("from", "はじめの日を、終わりの日より前にしてください。")
	}
	res, err := s.cashflow.Details(ctx, cashflow.DetailInput{
		From: from, To: to, CanSeeIn: canIn, CanSeeOut: canOut,
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}
