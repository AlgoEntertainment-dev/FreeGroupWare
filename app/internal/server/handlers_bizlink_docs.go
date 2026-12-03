package server

// 営業日報 → 見積・受注、クレーム → 返品・返還請求の口（2026-09-25 の持ち主の指示 §4-④⑥）。
//
// **「これから新しく結ぶのを止める」と「すでにある結びを解除する」は別のこと。**
//
//	連携を「使わない」に戻したら、**新しく結ぶのは断る**（口を直に叩かれても結ばない）。
//	でも、**すでに結んであるものは見えたままにする**。見えなくなると、
//	「この見積はどの訪問から出たのか」が分からなくなり、あとから直せなくなるため。
//	解除したいときは、画面から 1 件ずつ「結びを外す」（そのときだけ結びが消える）。
//
// **相手を見る権限が無い人には、結び先を見せない。**
// 見積・受注・請求書・返還請求書は、それぞれ見る権限の要る書類なので、
// 権限が無いときは「無い」として空で返す（件数も出さない）。

import (
	"net/http"

	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
)

// canSeeSalesDoc は、その種類の書類を見てよいか。
func canSeeSalesDoc(r *http.Request, docType string) bool {
	p := principalFrom(r.Context())
	if p == nil {
		return false
	}
	switch docType {
	case bizlink.DocQuote:
		return p.Has(rbac.PermQuoteRead)
	case bizlink.DocOrder:
		return p.Has(rbac.PermOrderRead)
	}
	return false
}

// handleActivityDocs は、営業の記録に結んだ見積・受注を返す。
//
// 見る権限の無い種類は落とす（件数にも入れない）。
func (s *Server) handleActivityDocs(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	use := s.integrationUse(r, bizlink.ReportQuote)
	list, err := s.bizlink.DocsOfActivity(r.Context(), id)
	if err != nil {
		return err
	}
	out := make([]any, 0, len(list))
	for _, d := range list {
		if canSeeSalesDoc(r, d.DocType) {
			out = append(out, d)
		}
	}
	// 連携を使わない設定でも、**すでに結んであるものは見せる**（外すこともできる）。
	// 新しく結ぶことだけを止める（can_link = false）。
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": out, "available": use || len(out) > 0, "integration_on": use,
		"can_link": use && (canSeeSalesDoc(r, bizlink.DocQuote) || canSeeSalesDoc(r, bizlink.DocOrder)),
	})
	return nil
}

// handleActivityDocCandidates は、その顧客の見積・受注を、結ぶ相手の候補として返す。
func (s *Server) handleActivityDocCandidates(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireIntegration(r, bizlink.ReportQuote, "営業日報と見積・受注を結ぶ"); err != nil {
		return err
	}
	list, err := s.bizlink.DocCandidates(r.Context(), id)
	if err != nil {
		return err
	}
	out := make([]any, 0, len(list))
	for _, c := range list {
		if canSeeSalesDoc(r, c.DocType) {
			out = append(out, c)
		}
	}
	// お客様も返す（「この訪問から見積を作る」で、見積の画面に渡すため）
	custID, custName, summary, err := s.bizlink.ActivityCustomer(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": out, "customer_id": custID, "customer_name": custName, "summary": summary,
	})
	return nil
}

// handleLinkActivityDoc は、営業の記録と見積・受注を結ぶ。
func (s *Server) handleLinkActivityDoc(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireIntegration(r, bizlink.ReportQuote, "営業日報と見積・受注を結ぶ"); err != nil {
		return err
	}
	var in struct {
		DocType string `json:"doc_type"`
		DocID   int64  `json:"doc_id"`
	}
	if err := httpx.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	if !canSeeSalesDoc(r, in.DocType) {
		return httpx.Forbidden("その書類を見る権限がありません。")
	}
	created, err := s.bizlink.LinkDoc(r.Context(), id, in.DocType, in.DocID, bizActor(r))
	if err != nil {
		return err
	}
	msg := "結びました。"
	if !created {
		msg = "すでに結んでいます。"
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"created": created, "message": msg})
	return nil
}

// handleUnlinkActivityDoc は、結びを外す（**書類も記録も消さない**）。
// 結びを外すのは、連携を「使わない」に戻したあとでもできる。
// 「新しく結ぶのを止める」ことと「すでにある結びを解除する」ことは別なので、
// 止めたあとに片付けられなくなっては困る。
func (s *Server) handleUnlinkActivityDoc(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.bizlink.UnlinkDoc(r.Context(), id, bizActor(r)); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "message": "結びを外しました（書類はそのまま残っています）。",
	})
	return nil
}

// handleQuoteActivities / handleOrderActivities は、見積・受注の側から
// 「元になった営業の記録」を返す。
func (s *Server) handleQuoteActivities(w http.ResponseWriter, r *http.Request) error {
	return s.docActivities(w, r, bizlink.DocQuote)
}

func (s *Server) handleOrderActivities(w http.ResponseWriter, r *http.Request) error {
	return s.docActivities(w, r, bizlink.DocOrder)
}

func (s *Server) docActivities(w http.ResponseWriter, r *http.Request, docType string) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	empty := map[string]any{"items": []any{}, "available": false}
	on, err := modules.IsEnabled(r.Context(), s.db.Read(), modules.SalesReport)
	p := principalFrom(r.Context())
	if err != nil || !on || p == nil || !p.Has(rbac.PermSalesDailyReportRead) {
		httpx.WriteJSON(w, http.StatusOK, empty)
		return nil
	}
	// 連携を「使わない」に戻しても、**すでに結んであるものは見せる**
	list, err := s.bizlink.ActivitiesOfDoc(r.Context(), docType, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "available": len(list) > 0})
	return nil
}

// handleClaimCredits は、クレームの画面に出す返品・返還請求のまとめを返す。
//
// 請求書を見る権限の無い人には、空で返す（顧客の請求の中身が漏れないように）。
func (s *Server) handleClaimCredits(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	empty := map[string]any{"available": false, "credit_notes": []any{}, "invoices": []any{}}
	on, err := modules.IsEnabled(r.Context(), s.db.Read(), modules.Invoice)
	p := principalFrom(r.Context())
	if err != nil || !on || p == nil || !p.Has(rbac.PermInvoiceRead) {
		httpx.WriteJSON(w, http.StatusOK, empty)
		return nil
	}
	v, err := s.bizlink.ClaimCredits(r.Context(), id)
	if err != nil {
		return err
	}
	// 発行の権限が無い人には、請求書の候補を出さない（出せないものを見せない）
	if !p.Has(rbac.PermInvoiceIssue) {
		v.Invoices = nil
	}
	// 連携を「使わない」に戻しても、**すでに出した返還請求書は見せる**。
	// 新しく出す入口（請求書の候補）だけを止める。
	if !s.integrationUse(r, bizlink.ClaimCredit) {
		v.Invoices = nil
		v.Available = len(v.CreditNotes) > 0
	}
	httpx.WriteJSON(w, http.StatusOK, v)
	return nil
}
