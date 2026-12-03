package server

// 営業日報の口（2026-09-25 の持ち主の指示）。
//
// **見える範囲は、既存の部署・権限の設定に合わせる。**
//   - 自分の日報      … sales.dailyreport:read
//   - ほかの人の日報  … sales.dailyreport:read_all（無ければ、権限の範囲の部署だけ）
//   - 確認・差し戻し  … sales.dailyreport:review
//
// **他人の日報の有無も知らせない。**見てよくないものは「見つかりません」を返す。

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/salesreport"
)

// salesReportViewer は、いま見ている人の範囲を組み立てる。
func (s *Server) salesReportViewer(r *http.Request) (salesreport.Viewer, error) {
	p := principalFrom(r.Context())
	if p == nil {
		return salesreport.Viewer{}, httpx.Unauthorized()
	}
	v := salesreport.Viewer{UserID: p.UserID}
	if p.EmployeeID != nil {
		v.EmployeeID = *p.EmployeeID
	}
	_, v.ReadAll = p.Can(rbac.PermSalesDailyReportReadAll)
	_, v.Review = p.Can(rbac.PermSalesDailyReportReview)
	if !v.ReadAll {
		// ほかの人の日報を見る権限が無くても、**自分の権限の範囲の部署**は見られる
		vis, err := s.visibilityFor(r.Context(), rbac.PermSalesDailyReportRead)
		if err == nil {
			if vis.All {
				v.ReadAll = true
			} else if !vis.SelfOnly {
				v.DeptIDs = vis.DepartmentIDs
			}
		}
	}
	return v, nil
}

func (s *Server) handleListSalesReports(w http.ResponseWriter, r *http.Request) error {
	v, err := s.salesReportViewer(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := salesreport.ListFilter{
		From:    strings.TrimSpace(q.Get("from")),
		To:      strings.TrimSpace(q.Get("to")),
		Status:  strings.TrimSpace(q.Get("status")),
		Keyword: strings.TrimSpace(q.Get("keyword")),
	}
	f.EmployeeID, _ = strconv.ParseInt(q.Get("employee_id"), 10, 64)
	f.CustomerID, _ = strconv.ParseInt(q.Get("customer_id"), 10, 64)
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	list, total, err := s.salesReport.List(r.Context(), v, f)
	if err != nil {
		return err
	}
	if list == nil {
		list = []salesreport.Report{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": list, "total": total,
		"can_review":     v.Review,
		"can_read_all":   v.ReadAll,
		"my_employee_id": v.EmployeeID,
	})
	return nil
}

func (s *Server) handleGetSalesReport(w http.ResponseWriter, r *http.Request) error {
	v, err := s.salesReportViewer(r)
	if err != nil {
		return err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	rep, err := s.salesReport.Get(r.Context(), v, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return httpx.NotFound("日報")
		}
		return err
	}
	hist, err := s.salesReport.History(r.Context(), v, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"report": rep, "history": hist})
	return nil
}

func (s *Server) handleSaveSalesReport(w http.ResponseWriter, r *http.Request) error {
	v, err := s.salesReportViewer(r)
	if err != nil {
		return err
	}
	var in salesreport.Input
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	var id int64
	if r.Method == http.MethodPut {
		if id, err = pathID(r, "id"); err != nil {
			return err
		}
	}
	newID, err := s.salesReport.Save(r.Context(), v, id, in, bizActor(r))
	if err != nil {
		return err
	}
	rep, err := s.salesReport.Get(r.Context(), v, newID)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"report": rep})
	return nil
}

func (s *Server) handleSubmitSalesReport(w http.ResponseWriter, r *http.Request) error {
	return s.salesReportAction(w, r, "submit")
}

func (s *Server) handleReviewSalesReport(w http.ResponseWriter, r *http.Request) error {
	return s.salesReportAction(w, r, "review")
}

func (s *Server) handleReturnSalesReport(w http.ResponseWriter, r *http.Request) error {
	return s.salesReportAction(w, r, "return")
}

func (s *Server) salesReportAction(w http.ResponseWriter, r *http.Request, action string) error {
	v, err := s.salesReportViewer(r)
	if err != nil {
		return err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var body struct {
		Comment string `json:"comment"`
	}
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			return err
		}
	}
	actor := bizActor(r)
	switch action {
	case "submit":
		err = s.salesReport.Submit(r.Context(), v, id, actor)
	case "review":
		err = s.salesReport.Review(r.Context(), v, id, body.Comment, actor)
	case "return":
		err = s.salesReport.Return(r.Context(), v, id, body.Comment, actor)
	}
	if err != nil {
		return err
	}
	rep, err := s.salesReport.Get(r.Context(), v, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"report": rep})
	return nil
}

func (s *Server) handleDeleteSalesReport(w http.ResponseWriter, r *http.Request) error {
	v, err := s.salesReportViewer(r)
	if err != nil {
		return err
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.salesReport.Delete(r.Context(), v, id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleSalesReportOpenActivities は、日報に取り込める活動記録（まだ日報に紐づいていないもの）。
//
// 顧客の画面から入れた活動を、その日の日報へ**取り込む**ための一覧。
func (s *Server) handleSalesReportOpenActivities(w http.ResponseWriter, r *http.Request) error {
	v, err := s.salesReportViewer(r)
	if err != nil {
		return err
	}
	on := strings.TrimSpace(r.URL.Query().Get("on"))
	if on == "" {
		return biz.InvalidField("on", "日付を指定してください。")
	}
	rows, err := s.db.Read().QueryContext(r.Context(), `
        SELECT a.id, a.customer_id, COALESCE(c.name,''), a.contact_id, a.kind, a.summary, a.detail
          FROM customer_activity a
          LEFT JOIN customer c ON c.id = a.customer_id
         WHERE a.occurred_on = ? AND a.employee_id = ? AND a.report_entry_id IS NULL
           AND a.deleted_at IS NULL
         ORDER BY a.id`, on, v.EmployeeID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type act struct {
		ID           int64  `json:"id"`
		CustomerID   int64  `json:"customer_id"`
		CustomerName string `json:"customer_name"`
		ContactID    *int64 `json:"contact_id"`
		Kind         string `json:"kind"`
		Summary      string `json:"summary"`
		Detail       string `json:"detail"`
	}
	list := []act{}
	for rows.Next() {
		var a act
		if err := rows.Scan(&a.ID, &a.CustomerID, &a.CustomerName, &a.ContactID, &a.Kind, &a.Summary, &a.Detail); err != nil {
			return err
		}
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}
