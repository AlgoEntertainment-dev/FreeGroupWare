package server

import (
	"context"
	"net/http"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
)

// ---------------------------------------------------------------------------
// 発行した帳票の固定
//
// 発行した時点の内容は、発行（見積の確定・納品の登録・請求書の発行）と同じトランザクションで sales が固定する。
// ここでは、この仕組みの前に発行した帳票（発行した時点の内容を保存していない）を、管理者が明示して
// 「移行時点の情報で固定」する口を持つ。発行した時点の情報ではないことを、画面・PDF・操作履歴に残す。
// 範囲の外の帳票は、無い帳票と同じ「見つかりません」（404）。
// ---------------------------------------------------------------------------

// freezePerm は、移行時点の情報で固定するのに要る権限（会社情報を変えられる人＝管理者の操作）。
const freezePerm = rbac.PermCompanyUpdate

// limitFreeze は、「移行時点の情報で固定する」を、管理者で、その帳票を扱える人にだけ出す。
func (s *Server) limitFreeze(ctx context.Context, f *sales.FrozenDocument, k salesscope.Kind, id int64, read, op string) {
	if f == nil || !f.CanFreeze {
		return
	}
	p := principalFrom(ctx)
	if p == nil || !p.Has(freezePerm) || s.requireSalesRecord(ctx, k, id, read, op) != nil {
		f.CanFreeze = false
	}
}

type freezeReq struct {
	RequestKey string `json:"request_key"`
	// ConfirmNotIssueTime は、「発行した時点の情報ではない」ことを確かめたか（画面の確認を通さない要求を断る）
	ConfirmNotIssueTime bool `json:"confirm_not_issue_time"`
}

// 見積書・納品書・請求書の「移行時点の情報で固定」の口（routes.go から使う）。
func (s *Server) handleFreezeQuote() handlerFunc {
	return s.handleFreezeLegacy(salesscope.Quote, sales.DocQuote, rbac.PermQuoteRead, rbac.PermQuoteUpdate)
}

func (s *Server) handleFreezeDelivery() handlerFunc {
	return s.handleFreezeLegacy(salesscope.Delivery, sales.DocDelivery, rbac.PermDeliveryRead, rbac.PermDeliveryCreate)
}

func (s *Server) handleFreezeInvoice() handlerFunc {
	return s.handleFreezeLegacy(salesscope.Invoice, sales.DocInvoice, rbac.PermInvoiceRead, rbac.PermInvoiceIssue)
}

// handleFreezeLegacy は、この仕組みの前に発行した帳票を、いまのお客様・会社の情報で固定する。
func (s *Server) handleFreezeLegacy(k salesscope.Kind, docType, read, op string) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := pathID(r, "id")
		if err != nil {
			return err
		}
		var req freezeReq
		if err := httpx.DecodeJSON(w, r, &req); err != nil {
			return err
		}
		// 範囲の外は、無い帳票と同じ「見つかりません」（あることも知らせない）
		if err := s.requireSalesRecord(r.Context(), k, id, read, op); err != nil {
			return err
		}
		if !req.ConfirmNotIssueTime {
			return httpx.UnprocessableEntity("「発行した時点の情報ではない」ことを確かめてから固定してください。").
				WithField("confirm_not_issue_time", "確かめのチェックを入れてください。")
		}
		if _, err := s.actionOnce(r, req.RequestKey, "freeze_"+docType, id, func() error {
			return s.sales.FreezeLegacy(r.Context(), docType, id, salesActor(r))
		}); err != nil {
			return err
		}
		switch docType {
		case sales.DocQuote:
			return s.writeQuote(w, r, id, http.StatusOK)
		case sales.DocDelivery:
			d, err := s.deliveryView(r.Context(), id)
			if err != nil {
				return err
			}
			httpx.WriteJSON(w, http.StatusOK, d)
			return nil
		default:
			return s.writeInvoice(w, r, id, http.StatusOK)
		}
	}
}
