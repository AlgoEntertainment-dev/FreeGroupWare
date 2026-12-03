package server

// 定期請求の口（2026-09-25 の持ち主の指示）。
//
// **作るのは既存の請求書。**ここは、ひな型の出し入れと、
// 「まだ作っていない期間ぶん」を作らせるだけ。発行・承認・取消は請求書の口を使う。
//
// **勝手にメールを送らない・口座引落しもしない。**作るのは下書きの請求書だけで、
// そこから先は、これまでどおり発行の承認の道を通る。

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/timeutil"
)

func (s *Server) handleListRecurring(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	customerID, _ := strconv.ParseInt(q.Get("customer_id"), 10, 64)
	list, err := s.sales.ListRecurring(r.Context(), strings.TrimSpace(q.Get("status")), customerID)
	if err != nil {
		return err
	}
	// 親機が止まっていたぶんも含めて、**まだ作っていない期間**を一緒に返す
	due, err := s.sales.DueRecurring(r.Context(), timeutil.DateIn(timeutil.Now(), timeutil.JST))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "due": due})
	return nil
}

func (s *Server) handleGetRecurring(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	rec, err := s.sales.GetRecurring(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return httpx.NotFound("定期請求")
		}
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"recurring": rec})
	return nil
}

func (s *Server) handleSaveRecurring(w http.ResponseWriter, r *http.Request) error {
	var in sales.RecurringInput
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id int64
	var err error
	if r.Method == http.MethodPut {
		if id, err = pathID(r, "id"); err != nil {
			return err
		}
	}
	actor, err := s.salesActorWith(r, rbac.PermRecurringWrite, rbac.PermCustomerRead)
	if err != nil {
		return err
	}
	newID, err := s.sales.SaveRecurring(r.Context(), id, in, actor)
	if err != nil {
		return err
	}
	rec, err := s.sales.GetRecurring(r.Context(), newID)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"recurring": rec})
	return nil
}

func (s *Server) handleSetRecurringStatus(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermRecurringRun, "")
	if err != nil {
		return err
	}
	if err := s.sales.SetRecurringStatus(r.Context(), id, body.Status, actor); err != nil {
		return err
	}
	rec, err := s.sales.GetRecurring(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"recurring": rec})
	return nil
}

// handleGenerateRecurring は、その期間ぶんの請求書を作る。
//
// **同じ期間ぶんは 1 回だけ。**すでに作られていれば、作らずに「作りました」とも言わない。
func (s *Server) handleGenerateRecurring(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		PeriodKey string `json:"period_key"`
		// All が true なら、いまより前の未作成ぶんを全部作る
		All bool `json:"all"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermRecurringRun, rbac.PermInvoiceCreate)
	if err != nil {
		return err
	}
	periods := []string{}
	if body.All {
		due, err := s.sales.DueRecurring(r.Context(), timeutil.DateIn(timeutil.Now(), timeutil.JST))
		if err != nil {
			return err
		}
		for _, d := range due {
			if d.RecurringID == id {
				periods = append(periods, d.PeriodKey)
			}
		}
	} else {
		if strings.TrimSpace(body.PeriodKey) == "" {
			return biz.InvalidField("period_key", "どの期間ぶんかを指定してください（例: 2026-09）。")
		}
		periods = append(periods, body.PeriodKey)
	}

	type made struct {
		PeriodKey string `json:"period_key"`
		InvoiceID int64  `json:"invoice_id"`
		Created   bool   `json:"created"`
	}
	out := []made{}
	for _, p := range periods {
		invID, created, err := s.sales.GenerateRecurring(r.Context(), id, p, actor)
		if err != nil {
			return err
		}
		out = append(out, made{PeriodKey: p, InvoiceID: invID, Created: created})
	}
	rec, err := s.sales.GetRecurring(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"results": out, "recurring": rec})
	return nil
}
