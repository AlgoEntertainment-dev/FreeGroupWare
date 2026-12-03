package server

// ごみ箱。
//
//   - 通常の削除（各機能の DELETE の経路）: 理由（任意）を受け取り、同じ記録がすでにごみ箱にあれば 409、削除したらごみ箱の記録を応答に添える（trashDelete）
//   - 削除の確かめ（GET /api/trash/check）: 本当の削除と同じ道を「確かめだけ」（取引を確定しない。store.WithDryRun）で通し、
//     削除できるか・できない理由・代わりの手続き・関連データを返す。取消・削除不可の種類は、理由と代わりの手続きを返す
//   - まとめての削除: 先に確かめ（消すもの・残るもの・変わる集計と、その内容の印 token）を返し、同じ内容のときだけ行う（変わっていれば 409）
//   - ごみ箱の一覧・戻す・完全削除（再認証・会社名）・戻せる期間
//
// 戻す権限（決め）: 「ごみ箱から戻す」（trash.item:restore）と、その種類を見る権限を持つ人は、見られる記録を戻せる。
// そのほか、自分で削除した記録は、その種類の削除の権限を持つあいだは戻せる（削除の直後の「元に戻す」）。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
	"gyomu/app/internal/trash"
)

// ---------------------------------------------------------------------------
// 種類ごとの削除（各機能の削除の経路と同じ処理）
// ---------------------------------------------------------------------------

// deleteCall は、1 件の削除の呼び出し。
type deleteCall struct {
	r  *http.Request
	id int64
	// fromRoute は、削除の経路から呼んだこと（{id} 以外の経路の値・?version・?apply を経路から読む）。
	// false は、ごみ箱の確かめ・まとめての削除（それらの値は DB のいまの値から決める）
	fromRoute bool
}

// deleter は、ある種類の記録を 1 件削除する（ごみ箱へ）。戻り値は画面に出す文。
type deleter func(c deleteCall) (string, error)

func (s *Server) lookupID(ctx context.Context, query string, id int64) (int64, error) {
	var v int64
	err := s.db.Read().QueryRowContext(ctx, query, id).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, httpx.NotFound("")
	}
	return v, err
}

func (s *Server) lookupText(ctx context.Context, query string, id int64) (string, error) {
	var v string
	err := s.db.Read().QueryRowContext(ctx, query, id).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", httpx.NotFound("")
	}
	return v, err
}

// routeOrLookup は、経路の値（name）か、DB から引いた値を返す。
func (s *Server) routeOrLookup(c deleteCall, name, query string) (int64, error) {
	if c.fromRoute {
		return pathID(c.r, name)
	}
	return s.lookupID(c.r.Context(), query, c.id)
}

// versionFor は、楽観ロックの版（経路からは ?version、確かめ・まとめての削除では DB のいまの版）。
func (s *Server) versionFor(c deleteCall, table string) (int, error) {
	if c.fromRoute {
		return queryVersion(c.r)
	}
	v, err := s.lookupID(c.r.Context(), `SELECT version FROM `+table+` WHERE id = ? AND deleted_at IS NULL`, c.id)
	return int(v), err
}

// deleterFor は、種類ごとの削除（その種類の DELETE の経路と同じ確かめと処理）。
func (s *Server) deleterFor(kind string) deleter {
	switch kind {
	case trash.KindCustomer:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			if err := s.requireSalesRecord(ctx, salesscope.Customer, c.id, rbac.PermCustomerRead, rbac.PermCustomerDelete); err != nil {
				return "", err
			}
			return "お客様を削除しました。", s.sales.DeleteCustomer(ctx, c.id, salesActor(c.r))
		}
	case trash.KindCustomerContact:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			customerID, err := s.routeOrLookup(c, "id", `SELECT customer_id FROM customer_contact WHERE id = ? AND deleted_at IS NULL`)
			if err != nil {
				return "", err
			}
			if err := s.requireSalesRecord(ctx, salesscope.Customer, customerID, rbac.PermCustomerRead, rbac.PermCustomerUpdate); err != nil {
				return "", err
			}
			return "担当者を一覧から外しました。", s.sales.DeleteContact(ctx, customerID, c.id, salesActor(c.r))
		}
	case trash.KindEmployee:
		return func(c deleteCall) (string, error) {
			return "社員を削除しました。", s.deleteEmployee(c.r, c.id)
		}
	case trash.KindDepartment:
		return func(c deleteCall) (string, error) {
			return "部署を削除しました。", s.deleteDepartment(c.r, c.id)
		}
	case trash.KindUser:
		return func(c deleteCall) (string, error) {
			return "ユーザーを削除しました。", s.deleteUser(c.r, c.id)
		}
	case trash.KindScheduleEvent:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			apply, date := "", ""
			if c.fromRoute {
				apply, date = strings.TrimSpace(c.r.URL.Query().Get("apply")), dateParam(c.r, "date")
			} else {
				freq, err := s.lookupText(ctx, `SELECT COALESCE(repeat_freq, '') FROM schedule_event WHERE id = ? AND deleted_at IS NULL`, c.id)
				if err != nil {
					return "", err
				}
				if freq != "" {
					apply = schedule.ApplyAll
				}
			}
			// 見る人は、代理（任された予定）を含めて毎回 DB から読む。断るときは予定の画面と同じ応答（403 not_editable・not_delegated など）
			v, err := s.scheduleViewer(c.r)
			if err != nil {
				return "", err
			}
			msg, err := s.schedule.DeleteScoped(ctx, v, c.id, apply, date, bizActor(c.r))
			if err != nil {
				return "", scheduleError(err)
			}
			return msg, nil
		}
	case trash.KindRoom:
		return func(c deleteCall) (string, error) {
			return "部屋を削除しました。", s.schedule.DeleteRoom(c.r.Context(), c.id, bizActor(c.r))
		}
	case trash.KindBoardPost:
		return func(c deleteCall) (string, error) {
			return "投稿を削除しました。", s.board.Delete(c.r.Context(), s.boardViewer(c.r), c.id, bizActor(c.r))
		}
	case trash.KindProject:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			// 見られない案件は「見つかりません」、見られるが削除の権限の範囲の外なら 403（削除の確かめも同じ道を通る）
			if err := s.requireOpsRecord(ctx, opsscope.Project, c.id, rbac.PermProjectRead, rbac.PermProjectDelete); err != nil {
				return "", err
			}
			return "案件を削除しました。", s.project.Delete(ctx, c.id, bizActor(c.r))
		}
	case trash.KindTask:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			projectID, err := s.routeOrLookup(c, "id", `SELECT project_id FROM process_task WHERE id = ? AND deleted_at IS NULL`)
			if err != nil {
				return "", err
			}
			if err := s.requireOpsRecord(ctx, opsscope.Project, projectID, rbac.PermTaskRead, rbac.PermTaskUpdate); err != nil {
				if isNotFound(err) {
					return "", httpx.NotFound("工程")
				}
				return "", err
			}
			return "工程を削除しました。", s.project.DeleteTask(ctx, projectID, c.id, bizActor(c.r))
		}
	case trash.KindWorkLog:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			// 本人の分と、作業の記録の権限の範囲の社員の分のうち見られる案件のもの（一覧と同じ決まり）だけ。ほかは「見つかりません」
			if err := s.requireWorkLog(ctx, c.id); err != nil {
				return "", err
			}
			return "作業の記録を取り消しました。", s.cost.DeleteWorkLog(ctx, c.id, 0, bizActor(c.r))
		}
	case trash.KindCostEntry:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			projectID, err := s.routeOrLookup(c, "id", `SELECT project_id FROM cost_entry WHERE id = ? AND deleted_at IS NULL`)
			if err != nil {
				return "", err
			}
			if err := s.requireOpsRecord(ctx, opsscope.Project, projectID, rbac.PermCostRead, rbac.PermCostEntry); err != nil {
				if isNotFound(err) {
					return "", httpx.NotFound("原価")
				}
				return "", err
			}
			return "原価を取り消しました。", s.cost.DeleteEntry(ctx, projectID, c.id, bizActor(c.r))
		}
	case trash.KindLaborRate:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			// 単価を管理する権限の範囲の社員の単価だけ（範囲の外は「見つかりません」）
			emp, err := s.lookupID(ctx, `SELECT employee_id FROM labor_rate WHERE id = ? AND deleted_at IS NULL`, c.id)
			if err != nil {
				return "", httpx.NotFound("単価")
			}
			if err := s.employeeInScope(ctx, rbac.PermLaborRate, emp); err != nil {
				if isNotFound(err) {
					return "", httpx.NotFound("単価")
				}
				return "", err
			}
			return "単価を削除しました。", s.cost.DeleteRate(ctx, c.id, bizActor(c.r))
		}
	case trash.KindExpense:
		return func(c deleteCall) (string, error) {
			_, own, err := s.expenseAccess(c.r, c.id)
			if err != nil {
				return "", err
			}
			if !own {
				return "", httpx.Forbidden("申請した本人だけが操作できます。")
			}
			return "経費を削除しました。", s.expense.Delete(c.r.Context(), c.id, bizActor(c.r))
		}
	case trash.KindEquipment:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			if err := s.requireOpsRecord(ctx, opsscope.Equipment, c.id, rbac.PermEquipmentRead, rbac.PermEquipmentManage); err != nil {
				return "", err
			}
			return "備品を削除しました。", s.equipment.Delete(ctx, c.id, bizActor(c.r))
		}
	case trash.KindVehicle:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			if err := s.requireOpsRecord(ctx, opsscope.Vehicle, c.id, rbac.PermVehicleRead, rbac.PermVehicleManage); err != nil {
				return "", err
			}
			return "車を削除しました。", s.vehicle.Delete(ctx, c.id, bizActor(c.r))
		}
	case trash.KindVehicleLog:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			vehicleID, err := s.routeOrLookup(c, "id", `SELECT vehicle_id FROM vehicle_log WHERE id = ? AND deleted_at IS NULL`)
			if err != nil {
				return "", err
			}
			// 車と運転の記録の両方が、車両を見る権限の範囲に入るときだけ（運転の記録は運転した人の部署で判定する）
			if err := s.requireOpsRecord(ctx, opsscope.Vehicle, vehicleID, rbac.PermVehicleRead, rbac.PermVehicleManage); err != nil {
				if isNotFound(err) {
					return "", httpx.NotFound("運転の記録")
				}
				return "", err
			}
			if err := s.requireOpsRecord(ctx, opsscope.VehicleLog, c.id, rbac.PermVehicleRead); err != nil {
				return "", err
			}
			return "運転の記録を削除しました。", s.vehicle.DeleteLog(ctx, vehicleID, c.id, bizActor(c.r))
		}
	case trash.KindClaim:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			if err := s.requireOpsRecord(ctx, opsscope.Claim, c.id, rbac.PermClaimRead, rbac.PermClaimDelete); err != nil {
				return "", err
			}
			return "クレームを削除しました。", s.claim.Delete(ctx, c.id, bizActor(c.r))
		}
	case trash.KindDocument:
		return func(c deleteCall) (string, error) {
			version, err := s.versionFor(c, "document")
			if err != nil {
				return "", err
			}
			a, err := s.documentAccess(c.r)
			if err != nil {
				return "", err
			}
			return "資料を削除しました。", s.documents.Delete(c.r.Context(), a, bizActor(c.r), c.id, version)
		}
	case trash.KindDocumentFolder:
		return func(c deleteCall) (string, error) {
			version, err := s.versionFor(c, "document_folder")
			if err != nil {
				return "", err
			}
			a, err := s.documentAccess(c.r)
			if err != nil {
				return "", err
			}
			return "フォルダを削除しました。", s.documents.DeleteFolder(c.r.Context(), a, bizActor(c.r), c.id, version)
		}
	case trash.KindDocumentCategory:
		return func(c deleteCall) (string, error) {
			version, err := s.versionFor(c, "document_category")
			if err != nil {
				return "", err
			}
			a, err := s.documentAccess(c.r)
			if err != nil {
				return "", err
			}
			return "資料の種類を削除しました。", s.documents.DeleteCategory(c.r.Context(), a, bizActor(c.r), c.id, version)
		}
	case trash.KindLink:
		return func(c deleteCall) (string, error) {
			version, err := s.versionFor(c, "link")
			if err != nil {
				return "", err
			}
			a, err := s.linkAccess(c.r)
			if err != nil {
				return "", err
			}
			return "リンクを削除しました。", s.links.Delete(c.r.Context(), a, bizActor(c.r), c.id, version)
		}
	case trash.KindLinkCategory:
		return func(c deleteCall) (string, error) {
			version, err := s.versionFor(c, "link_category")
			if err != nil {
				return "", err
			}
			a, err := s.linkAccess(c.r)
			if err != nil {
				return "", err
			}
			return "リンクの分類を削除しました。", s.links.DeleteCategory(c.r.Context(), a, bizActor(c.r), c.id, version)
		}
	case trash.KindAttachment:
		return func(c deleteCall) (string, error) {
			return "添付ファイルを削除しました。", s.deleteAttachment(c.r, c.id)
		}
	case trash.KindApprovalRoute:
		return func(c deleteCall) (string, error) {
			return "承認ルートを削除しました。", s.deleteApprovalRoute(c.r, c.id)
		}
	// 電子取引データ。理由が要る（ごみ箱の確かめ・まとめての削除からも、経路と同じ決まりで通す）
	case trash.KindElectronicTransaction:
		return func(c deleteCall) (string, error) {
			ctx := c.r.Context()
			a, err := s.etransAccess(c.r)
			if err != nil {
				return "", err
			}
			reason := trash.ReasonFrom(ctx)
			if reason == "" && store.IsDryRun(ctx) {
				// 削除の確かめ（本当には消さない）では、理由をまだ入れていない。画面は削除のときに理由を求める
				reason = "（確かめ）"
			}
			return "電子取引データをごみ箱へ入れました。", s.etrans.Delete(ctx, a, bizActor(c.r), c.id, reason)
		}
	}
	return nil
}

// runDeleter は、種類の機能・削除の権限を確かめてから、その種類の削除を行う（経路の外から呼ぶときも、経路と同じ権限を求める）。
func (s *Server) runDeleter(r *http.Request, kind string, id int64, fromRoute bool) (string, error) {
	k, ok := trash.Default().Get(kind)
	d := s.deleterFor(kind)
	if !ok || k.Class != trash.ClassTrash || d == nil {
		return "", httpx.NotFound("種類")
	}
	ctx := r.Context()
	if k.Module != "" {
		if err := s.requireModule(ctx, k.Module); err != nil {
			return "", err
		}
	}
	if !principalFrom(ctx).Has(k.DeletePerm) {
		return "", httpx.Forbidden("")
	}
	return d(deleteCall{r: r, id: id, fromRoute: fromRoute})
}

// readTrashReason は、削除の要求の本文（任意）から理由を読む（本文が無ければ空）。
func readTrashReason(r *http.Request) (string, error) {
	if r.Body == nil {
		return "", nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		return "", httpx.BadRequest("送信内容を読み取れませんでした。", "もう一度お試しください。")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", nil
	}
	var req struct {
		Reason string `json:"reason"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return "", httpx.BadRequest("送信内容を読み取れませんでした。", "入力内容を確認して、もう一度お試しください。").WithCause(err)
	}
	return trash.CheckReason(req.Reason)
}

func alreadyTrashed() *httpx.APIError {
	return &httpx.APIError{
		Status: http.StatusConflict, Code: trash.CodeAlreadyTrashed,
		Message: "すでにごみ箱に入っています。",
		Remedy:  "戻すときは、ごみ箱から戻してください（ごみ箱を見られない方は、管理者に依頼してください）。",
	}
}

// trashDelete は、各機能の DELETE の経路の共通の処理（理由・同じ記録の二度目の削除は 409・応答にごみ箱の記録を添える）。
func (s *Server) trashDelete(w http.ResponseWriter, r *http.Request, kind string, id int64) error {
	ctx := r.Context()
	reason, err := readTrashReason(r)
	if err != nil {
		return err
	}
	if it, err := trash.OpenFor(ctx, s.db.Read(), kind, id); err != nil {
		return err
	} else if it != nil {
		return alreadyTrashed()
	}
	r = r.WithContext(trash.WithReason(ctx, reason))
	msg, err := s.runDeleter(r, kind, id, true)
	if err != nil {
		return err
	}
	out := map[string]any{"ok": true, "message": msg}
	if it, err := trash.OpenFor(ctx, s.db.Read(), kind, id); err == nil && it != nil {
		days, _ := trash.RetentionDays(ctx, s.db.Read())
		out["trash"] = map[string]any{
			"id": it.ID, "restore_until": it.RestoreUntil, "retention_days": days,
			"note": fmt.Sprintf("ごみ箱に入れました。%d 日のあいだ戻せます。", days),
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---------------------------------------------------------------------------
// 削除の確かめ
// ---------------------------------------------------------------------------

// trashCheck は、削除の確かめの結果。
type trashCheck struct {
	Kind          string              `json:"kind"`
	KindLabel     string              `json:"kind_label"`
	Class         string              `json:"class"`
	ClassLabel    string              `json:"class_label"`
	ID            int64               `json:"id"`
	Allowed       bool                `json:"allowed"`
	CanDelete     bool                `json:"can_delete"`
	Code          string              `json:"code,omitempty"`
	Reason        string              `json:"reason,omitempty"`
	Remedy        string              `json:"remedy,omitempty"`
	Alternatives  []trash.Alternative `json:"alternatives"`
	Related       []trash.Related     `json:"related"`
	RetentionDays int                 `json:"retention_days"`
	RestoreUntil  string              `json:"restore_until,omitempty"`
	TrashItemID   int64               `json:"trash_item_id,omitempty"`

	fingerprint string
}

// refusalOf は、削除を断った誤りから、理由・対処・種類を取り出す（項目ごとの説明も理由に足す）。
func refusalOf(err error) (status int, code, reason, remedy string) {
	var api *httpx.APIError
	if !errors.As(translateError(err), &api) {
		return http.StatusInternalServerError, "internal_error", "処理中に問題が発生しました。", ""
	}
	reason, remedy = api.Message, api.Remedy
	if len(api.Fields) > 0 {
		keys := make([]string, 0, len(api.Fields))
		for k := range api.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, api.Fields[k])
		}
		remedy = strings.Join(parts, " ")
	}
	return api.Status, api.Code, reason, remedy
}

// checkDelete は、記録（kind・id）を削除できるかを、本当の削除と同じ道で確かめる（取引は確定しない）。
// 見つからない・見る権限の範囲の外・見られないごみ箱にある記録は、どれも同じ「見つかりません」（状態・コード・文が同じ）にする
// （ほかの部署の記録が有るか・ごみ箱にあるかを知らせない。R-25）。まとめての削除の確かめも、これを通る。
func (s *Server) checkDelete(r *http.Request, k *trash.Kind, id int64, days int) (*trashCheck, error) {
	out, err := s.checkDeleteRecord(r, k, id, days)
	if err != nil && isRecordNotFound(err) {
		return nil, trashRecordNotFound(k)
	}
	return out, err
}

// isRecordNotFound は、記録が見つからない（見られない）ことの誤りか（機能を使っていない〈module_disabled〉などの 404 は含めない）。
func isRecordNotFound(err error) bool {
	var api *httpx.APIError
	return errors.As(translateError(err), &api) && api.Status == http.StatusNotFound && api.Code == "not_found"
}

// trashRecordNotFound は、削除の確かめの「見つかりません」（種類ごとに 1 つ。無い記録・範囲の外・見られないごみ箱の記録で同じ）。
func trashRecordNotFound(k *trash.Kind) *httpx.APIError { return httpx.NotFound(k.Label) }

// trashItemNotFound は、ごみ箱の記録の「見つかりません」（無いごみ箱の記録と、見られないごみ箱の記録で同じ）。
func trashItemNotFound() *httpx.APIError { return httpx.NotFound("ごみ箱の記録") }

// checkDeleteRecord は、checkDelete の本体（見つからないときの誤りは、呼ぶ側で 1 つにそろえる）。
func (s *Server) checkDeleteRecord(r *http.Request, k *trash.Kind, id int64, days int) (*trashCheck, error) {
	ctx := r.Context()
	p := principalFrom(ctx)
	if k.Module != "" {
		if err := s.requireModule(ctx, k.Module); err != nil {
			return nil, err
		}
	}
	if k.ReadPerm != "" && !p.Has(k.ReadPerm) {
		return nil, httpx.Forbidden("")
	}
	out := &trashCheck{
		Kind: k.Key, KindLabel: k.Label, Class: string(k.Class), ClassLabel: k.Class.Label(), ID: id,
		Alternatives: []trash.Alternative{}, Related: []trash.Related{}, RetentionDays: days,
	}
	if k.Class != trash.ClassTrash {
		// 取消・削除不可: 理由と代わりの手続き（記録ごとの状態は、全社を見られる人にだけ出す）
		var ref *trash.Refusal
		var err error
		if scope, _ := p.Can(k.ReadPerm); scope == rbac.ScopeAll || k.ReadPerm == "" {
			ref, err = k.RefusalFor(ctx, s.db.Read(), id)
		} else {
			ref, err = (&trash.Kind{Class: k.Class, Note: k.Note, Alternatives: k.Alternatives}).RefusalFor(ctx, s.db.Read(), id)
		}
		if err != nil {
			return nil, err
		}
		if ref != nil {
			out.Reason, out.Remedy = ref.Reason, ref.Remedy
			if ref.Alternatives != nil {
				out.Alternatives = ref.Alternatives
			}
		}
		out.Code = "not_deletable"
		return out, nil
	}
	// Allowed は、この種類を削除する権限があること。CanDelete は、いま削除できること（権限・記録の状態・関連データを確かめた結果）
	out.Allowed = p.Has(k.DeletePerm)
	if it, err := trash.OpenFor(ctx, s.db.Read(), k.Key, id); err != nil {
		return nil, err
	} else if it != nil {
		// ごみ箱にあることは、そのごみ箱の記録を見られる人（その種類を全社の範囲で見る人・自分で削除した人）にだけ知らせる
		all, own, err := s.trashKindsFor(ctx, p)
		if err != nil {
			return nil, err
		}
		if !canSeeTrashItem(it, p, all, own) {
			return nil, trashRecordNotFound(k)
		}
		out.Code, out.Reason, out.TrashItemID = trash.CodeAlreadyTrashed, "すでにごみ箱に入っています。", it.ID
		out.Remedy = "戻すときは、ごみ箱から戻してください。"
		return out, nil
	}
	// 見る権限の範囲の外の記録（と無い記録）は「見つかりません」。削除できない理由・状態・関連データを知らせない
	if err := s.visibleForTrash(r, k.Key, id); err != nil {
		return nil, err
	}
	// 確定・連携した状態（精算済みの経費 など）なら、記録ごとの理由と代わりの手続きを返す（削除の道は通さない）
	var finalized *trash.Refusal
	if k.Finalized != nil {
		ref, err := k.Finalized(ctx, s.db.Read(), id)
		if err != nil {
			return nil, err
		}
		finalized = ref
	}
	switch {
	case finalized != nil:
		out.Code, out.Reason, out.Remedy = "finalized", finalized.Reason, finalized.Remedy
		if finalized.Alternatives != nil {
			out.Alternatives = finalized.Alternatives
		}
	case !out.Allowed:
		out.Code, out.Reason = "forbidden", "この種類を削除する権限がありません。"
		out.Alternatives = pathAlternatives(k, id)
		return out, nil
	default:
		// 本当の削除と同じ道を、確かめだけで通す（最後まで通れば ErrDryRun）
		_, err := s.runDeleter(r.WithContext(store.WithDryRun(ctx)), k.Key, id, false)
		switch {
		case errors.Is(err, store.ErrDryRun):
			out.CanDelete = true
			out.RestoreUntil = timeutil.Format(trash.RestoreUntil(timeutil.Now(), days))
		case err != nil:
			status, code, reason, remedy := refusalOf(err)
			if status == http.StatusNotFound || status == http.StatusForbidden || status >= 500 {
				return nil, err
			}
			out.Code, out.Reason, out.Remedy = code, reason, remedy
			out.Alternatives = pathAlternatives(k, id)
		}
	}
	if k.Related != nil {
		rel, err := k.Related(ctx, s.db.Read(), id)
		if err != nil {
			return nil, err
		}
		out.Related = rel
	}
	return out, nil
}

// visibleForTrash は、削除の確かめで記録の中身（削除できない理由・状態・関連データ）を返す前に、見る人がその記録を見られるかを
// 確かめる（それぞれの一覧・詳しい画面と同じ範囲。範囲の外と無い記録は「見つかりません」）。
// 記録ごとの見る範囲を持たない種類（部署・会議室・承認ルートなど）は、これまでどおり確かめない。
func (s *Server) visibleForTrash(r *http.Request, kind string, id int64) error {
	ctx := r.Context()
	// notFoundAs は、親の記録が見られないときの「見つかりません」を、確かめている記録の名前に直す
	notFoundAs := func(err error, what string) error {
		if isNotFound(err) {
			return httpx.NotFound(what)
		}
		return err
	}
	// missing は、親の記録が無いときの「見つかりません」。記録が無くても、見る範囲を求める仕事（役割と部署の解決）は同じだけ行い、
	// 答えの速さから「有るが見られない」と「無い」を見分けにくくする（best effort）
	missing := func(what string, perms ...string) error {
		for _, perm := range perms {
			_, _ = s.visibilityFor(ctx, perm)
		}
		return httpx.NotFound(what)
	}
	switch kind {
	case trash.KindProject:
		return s.requireOpsRecord(ctx, opsscope.Project, id, rbac.PermProjectRead)
	case trash.KindTask:
		projectID, err := s.lookupID(ctx, `SELECT project_id FROM process_task WHERE id = ? AND deleted_at IS NULL`, id)
		if err != nil {
			return missing("工程", rbac.PermTaskRead)
		}
		return notFoundAs(s.requireOpsRecord(ctx, opsscope.Project, projectID, rbac.PermTaskRead), "工程")
	case trash.KindWorkLog:
		return s.requireWorkLog(ctx, id)
	case trash.KindCostEntry:
		projectID, err := s.lookupID(ctx, `SELECT project_id FROM cost_entry WHERE id = ? AND deleted_at IS NULL`, id)
		if err != nil {
			return missing("原価", rbac.PermCostRead)
		}
		return notFoundAs(s.requireOpsRecord(ctx, opsscope.Project, projectID, rbac.PermCostRead), "原価")
	case trash.KindLaborRate:
		emp, err := s.lookupID(ctx, `SELECT employee_id FROM labor_rate WHERE id = ? AND deleted_at IS NULL`, id)
		if err != nil {
			return missing("単価", rbac.PermLaborRate)
		}
		return notFoundAs(s.employeeInScope(ctx, rbac.PermLaborRate, emp), "単価")
	case trash.KindEquipment:
		return s.requireOpsRecord(ctx, opsscope.Equipment, id, rbac.PermEquipmentRead)
	case trash.KindVehicle:
		return s.requireOpsRecord(ctx, opsscope.Vehicle, id, rbac.PermVehicleRead)
	case trash.KindVehicleLog:
		vehicleID, err := s.lookupID(ctx, `SELECT vehicle_id FROM vehicle_log WHERE id = ? AND deleted_at IS NULL`, id)
		if err != nil {
			return missing("運転の記録", rbac.PermVehicleRead)
		}
		if err := s.requireOpsRecord(ctx, opsscope.Vehicle, vehicleID, rbac.PermVehicleRead); err != nil {
			return notFoundAs(err, "運転の記録")
		}
		return s.requireOpsRecord(ctx, opsscope.VehicleLog, id, rbac.PermVehicleRead)
	case trash.KindClaim:
		return s.requireOpsRecord(ctx, opsscope.Claim, id, rbac.PermClaimRead)
	case trash.KindExpense:
		// 経費の詳しい画面と同じ（本人・経費を見る権限の範囲の人・承認を頼まれた人。ほかの人の下書きは見られない）
		_, _, _, err := s.expenseReadAccess(r, id)
		return err
	case trash.KindCustomer:
		return s.requireSalesRecord(ctx, salesscope.Customer, id, rbac.PermCustomerRead)
	case trash.KindCustomerContact:
		customerID, err := s.lookupID(ctx, `SELECT customer_id FROM customer_contact WHERE id = ? AND deleted_at IS NULL`, id)
		if err != nil {
			return missing("担当者", rbac.PermCustomerRead)
		}
		return notFoundAs(s.requireSalesRecord(ctx, salesscope.Customer, customerID, rbac.PermCustomerRead), "担当者")
	case trash.KindEmployee:
		return s.employeeInScope(ctx, rbac.PermEmployeeRead, id)
	}
	return nil
}

// pathAlternatives は、種類の代わりの手続き（画面の場所に ID を入れたもの）。
func pathAlternatives(k *trash.Kind, id int64) []trash.Alternative {
	out := []trash.Alternative{}
	for _, a := range k.Alternatives {
		if strings.Contains(a.Path, "%d") {
			a.Path = fmt.Sprintf(a.Path, id)
		}
		out = append(out, a)
	}
	return out
}

// handleTrashCheck は、削除できるか（関連データ・削除できない理由・代わりの手続き）を返す（GET /api/trash/check?kind=&id=）。
func (s *Server) handleTrashCheck(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, ok := trash.Default().Get(strings.TrimSpace(r.URL.Query().Get("kind")))
	if !ok {
		return httpx.NotFound("種類")
	}
	id := queryID(r, "id")
	if id <= 0 {
		return httpx.BadRequest("記録の番号が指定されていません。", "一覧から選び直してください。")
	}
	days, err := trash.RetentionDays(ctx, s.db.Read())
	if err != nil {
		return err
	}
	out, err := s.checkDelete(r, k, id, days)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// ---------------------------------------------------------------------------
// まとめての削除（先に確かめ、その内容のまま行う）
// ---------------------------------------------------------------------------

type bulkItem struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
}

type bulkRequest struct {
	Items  []bulkItem `json:"items"`
	Token  string     `json:"token"`
	Reason string     `json:"reason"`
}

type bulkPreview struct {
	Token         string          `json:"token"`
	ToDelete      []*trashCheck   `json:"to_delete"`
	WillRemain    []*trashCheck   `json:"will_remain"`
	Affected      []trash.Related `json:"affected"`
	RetentionDays int             `json:"retention_days"`
}

const maxBulkItems = 200

// rowFingerprint は、記録の行のいまの値（全部の列）の印（確かめたあとに変わっていないかを見る）。
func (s *Server) rowFingerprint(ctx context.Context, table string, id int64) (string, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT * FROM `+table+` WHERE id = ?`, id)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return "", err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			fmt.Fprintf(h, "%s=%v;", cols[i], v)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), rows.Err()
}

// bulkPreviewFor は、選んだものを 1 件ずつ確かめ、消すもの・残るもの・変わる集計と、その内容の印（token）を作る。
func (s *Server) bulkPreviewFor(r *http.Request, items []bulkItem) (*bulkPreview, error) {
	ctx := r.Context()
	if len(items) == 0 {
		return nil, biz.InvalidField("items", "削除するものを選んでください。")
	}
	if len(items) > maxBulkItems {
		return nil, biz.InvalidField("items", fmt.Sprintf("1 回にまとめて削除できるのは %d 件までです。", maxBulkItems))
	}
	days, err := trash.RetentionDays(ctx, s.db.Read())
	if err != nil {
		return nil, err
	}
	seen := map[bulkItem]bool{}
	var list []bulkItem
	for _, it := range items {
		if it.ID > 0 && !seen[it] {
			seen[it] = true
			list = append(list, it)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Kind != list[j].Kind {
			return list[i].Kind < list[j].Kind
		}
		return list[i].ID < list[j].ID
	})
	out := &bulkPreview{ToDelete: []*trashCheck{}, WillRemain: []*trashCheck{}, Affected: []trash.Related{}, RetentionDays: days}
	type sig struct {
		Kind    string `json:"k"`
		ID      int64  `json:"i"`
		Allowed bool   `json:"a"`
		Reason  string `json:"r"`
		Row     string `json:"f"`
		Related []int  `json:"c"`
	}
	sigs := []sig{}
	affected := map[string]*trash.Related{}
	var order []string
	for _, it := range list {
		k, ok := trash.Default().Get(it.Kind)
		var c *trashCheck
		if !ok {
			c = &trashCheck{Kind: it.Kind, KindLabel: it.Kind, ID: it.ID, Code: "not_found", Reason: "この種類はありません。",
				Alternatives: []trash.Alternative{}, Related: []trash.Related{}}
		} else {
			c, err = s.checkDelete(r, k, it.ID, days)
			if err != nil {
				_, code, reason, _ := refusalOf(err)
				c = &trashCheck{Kind: k.Key, KindLabel: k.Label, Class: string(k.Class), ClassLabel: k.Class.Label(), ID: it.ID,
					Code: code, Reason: reason, Alternatives: []trash.Alternative{}, Related: []trash.Related{}}
			}
			if c.CanDelete && k.Table != "" {
				if c.fingerprint, err = s.rowFingerprint(ctx, k.Table, it.ID); err != nil {
					return nil, err
				}
			}
		}
		sg := sig{Kind: c.Kind, ID: c.ID, Allowed: c.CanDelete, Reason: c.Reason, Row: c.fingerprint}
		for _, rel := range c.Related {
			sg.Related = append(sg.Related, rel.Count)
		}
		sigs = append(sigs, sg)
		if !c.CanDelete {
			out.WillRemain = append(out.WillRemain, c)
			continue
		}
		out.ToDelete = append(out.ToDelete, c)
		for _, rel := range c.Related {
			key := rel.Label + "|" + rel.Effect
			if a, ok := affected[key]; ok {
				a.Count += rel.Count
				continue
			}
			cp := rel
			cp.Examples = nil
			affected[key] = &cp
			order = append(order, key)
		}
	}
	for _, key := range order {
		out.Affected = append(out.Affected, *affected[key])
	}
	raw, _ := json.Marshal(struct {
		User  int64 `json:"u"`
		Items []sig `json:"s"`
	}{principalFrom(ctx).UserID, sigs})
	sum := sha256.Sum256(raw)
	out.Token = hex.EncodeToString(sum[:16])
	return out, nil
}

// handleTrashBulkCheck は、まとめての削除の前の確かめ（消すもの・残るもの・変わる集計と、その内容の印）を返す。
func (s *Server) handleTrashBulkCheck(w http.ResponseWriter, r *http.Request) error {
	var req bulkRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	pv, err := s.bulkPreviewFor(r, req.Items)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, pv)
	return nil
}

// handleTrashBulk は、確かめた内容（token）のまま、まとめて削除する（確かめたあとに変わっていれば 409）。
// 1 件ずつそれぞれの取引で削除する（途中で断られたものは、結果に理由を出す。削除したものは、ごみ箱から戻せる）。
func (s *Server) handleTrashBulk(w http.ResponseWriter, r *http.Request) error {
	var req bulkRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	reason, err := trash.CheckReason(req.Reason)
	if err != nil {
		return err
	}
	pv, err := s.bulkPreviewFor(r, req.Items)
	if err != nil {
		return err
	}
	if req.Token == "" || req.Token != pv.Token {
		return &httpx.APIError{
			Status: http.StatusConflict, Code: "bulk_changed",
			Message: "確かめたあとに、選んだものの内容が変わりました（ほかの人が変えた・関連データが増えた など）。",
			Remedy:  "もう一度確かめてから、削除してください。",
		}
	}
	type result struct {
		Kind        string `json:"kind"`
		ID          int64  `json:"id"`
		TrashItemID int64  `json:"trash_item_id,omitempty"`
		Reason      string `json:"reason,omitempty"`
	}
	deleted, failed := []result{}, []result{}
	rr := r.WithContext(trash.WithReason(r.Context(), reason))
	for _, c := range pv.ToDelete {
		if _, err := s.runDeleter(rr, c.Kind, c.ID, false); err != nil {
			_, _, msg, _ := refusalOf(err)
			failed = append(failed, result{Kind: c.Kind, ID: c.ID, Reason: msg})
			continue
		}
		res := result{Kind: c.Kind, ID: c.ID}
		if it, err := trash.OpenFor(r.Context(), s.db.Read(), c.Kind, c.ID); err == nil && it != nil {
			res.TrashItemID = it.ID
		}
		deleted = append(deleted, res)
	}
	remain := []result{}
	for _, c := range pv.WillRemain {
		remain = append(remain, result{Kind: c.Kind, ID: c.ID, Reason: c.Reason})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": len(failed) == 0, "deleted": deleted, "failed": failed, "remained": remain,
		"message": fmt.Sprintf("%d 件をごみ箱に入れました。%d 日のあいだ戻せます。", len(deleted), pv.RetentionDays),
	})
	return nil
}

// ---------------------------------------------------------------------------
// ごみ箱の一覧・戻す
// ---------------------------------------------------------------------------

// trashKindsFor は、この人がごみ箱で見られる種類（すべて見られる種類と、自分で削除したものだけ見られる種類）を返す。
// 見られるのは、その種類の機能を使っていて、その種類を見る権限を持つときだけ。範囲が全社でなければ、自分で削除したものだけ。
func (s *Server) trashKindsFor(ctx context.Context, p *rbac.Principal) (all, own []string, err error) {
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return nil, nil, err
	}
	for _, k := range trash.Default().OfClass(trash.ClassTrash) {
		if k.Module != "" && !enabled[k.Module] {
			continue
		}
		scope, ok := p.Can(k.ReadPerm)
		if !ok {
			continue
		}
		if scope == rbac.ScopeAll {
			all = append(all, k.Key)
		} else {
			own = append(own, k.Key)
		}
	}
	return all, own, nil
}

// canSeeTrashItem は、この人がごみ箱の記録を見られるか。
func canSeeTrashItem(it *trash.Item, p *rbac.Principal, all, own []string) bool {
	for _, k := range all {
		if k == it.Kind {
			return true
		}
	}
	for _, k := range own {
		if k == it.Kind && it.DeletedBy != nil && *it.DeletedBy == p.UserID {
			return true
		}
	}
	return false
}

// canRestoreTrashItem は、戻せるか（ごみ箱から戻す権限と見る権限、または自分で削除した記録で、その種類の削除の権限があるとき）。
func canRestoreTrashItem(it *trash.Item, p *rbac.Principal, all, own []string) bool {
	k, ok := trash.Default().Get(it.Kind)
	if !ok {
		return false
	}
	if p.Has(rbac.PermTrashRestore) && canSeeTrashItem(it, p, all, own) {
		return true
	}
	return it.DeletedBy != nil && *it.DeletedBy == p.UserID && p.Has(k.DeletePerm)
}

type trashKindOption struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// handleListTrash は、ごみ箱の一覧（見られる種類の分だけ）を返す。
func (s *Server) handleListTrash(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	all, own, err := s.trashKindsFor(ctx, p)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	pg := readPage(r)
	items, total, err := trash.List(ctx, s.db.Read(), trash.Filter{
		All: all, Own: own, UserID: p.UserID, Kind: q.Get("kind"), State: q.Get("state"), DeletedBy: queryID(r, "deleted_by"),
		From: dateParam(r, "from"), To: dateParam(r, "to"), Q: q.Get("q"), Blocked: q.Get("blocked") == "1", Expired: q.Get("expired") == "1",
		Limit: pg.limit(), Offset: pg.offset(),
	})
	if err != nil {
		return err
	}
	for i := range items {
		items[i].CanRestore = items[i].State == trash.StateTrashed && canRestoreTrashItem(&items[i], p, all, own)
	}
	// 完全削除の申請に入っているものに「承認待ち」を付ける（purgeapproval.go）
	ids := make([]int64, 0, len(items))
	for i := range items {
		ids = append(ids, items[i].ID)
	}
	reqs, err := s.trash.PendingPurgeRequests(ctx, ids)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].PurgeRequest = reqs[items[i].ID]
	}
	days, err := trash.RetentionDays(ctx, s.db.Read())
	if err != nil {
		return err
	}
	kinds := []trashKindOption{}
	seen := map[string]bool{}
	for _, key := range append(append([]string{}, all...), own...) {
		if k, ok := trash.Default().Get(key); ok && !seen[key] {
			seen[key] = true
			kinds = append(kinds, trashKindOption{Key: k.Key, Label: k.Label})
		}
	}
	out := map[string]any{
		"items": items, "total": total, "page": pg.page, "per_page": pg.perPage, "retention_days": days, "kinds": kinds,
		"can": map[string]bool{"restore": p.Has(rbac.PermTrashRestore), "purge": p.Has(rbac.PermTrashPurge), "setting": p.Has(rbac.PermTrashSetting)},
	}
	// **完全削除に承認が要る会社か**（画面のボタンの文字が変わる）
	needsApproval, err := s.trash.PurgeApprovalRequired(ctx, s.approval)
	if err != nil {
		return err
	}
	out["purge_requires_approval"] = needsApproval
	if p.Has(rbac.PermTrashPurge) {
		jobs, err := s.trash.RecentJobs(ctx, 5)
		if err != nil {
			return err
		}
		out["jobs"] = jobs
		// **戻せる期限がもうすぐ切れる件数**（毎日の片付けは承認を通さないので、
		//   「知らないうちに消えていた」を減らすために見えるようにする）
		soon, err := s.trash.ExpiringSoon(ctx, expiringSoonWindow)
		if err != nil {
			return err
		}
		out["expiring_soon"] = soon
		out["expiring_soon_days"] = int(expiringSoonWindow / (24 * time.Hour))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// expiringSoonWindow は、「もうすぐ戻せなくなる」と知らせる長さ。
//
// 毎日の片付けは承認を通さない（人の操作ではないため）。その代わり、
// **消える前に気づける**ように、この期間に入ったものの件数を出す。
const expiringSoonWindow = 7 * 24 * time.Hour

// handleRestoreTrash は、ごみ箱の記録を元に戻す。
func (s *Server) handleRestoreTrash(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 無いごみ箱の記録と、見られないごみ箱の記録は、同じ「見つかりません」（ごみ箱にあるかを知らせない。R-25）。
	// 見られる種類を先に求めてから探す（記録が無くても同じ仕事をし、答えの速さから、ごみ箱にあるかを見分けにくくする）
	all, own, err := s.trashKindsFor(ctx, p)
	if err != nil {
		return err
	}
	it, err := trash.Get(ctx, s.db.Read(), id)
	if errors.Is(err, store.ErrNotFound) {
		return trashItemNotFound()
	}
	if err != nil {
		return err
	}
	k, ok := trash.Default().Get(it.Kind)
	if !ok {
		return trashItemNotFound()
	}
	if !canSeeTrashItem(it, p, all, own) && !(it.DeletedBy != nil && *it.DeletedBy == p.UserID) {
		return trashItemNotFound()
	}
	if k.Module != "" {
		if err := s.requireModule(ctx, k.Module); err != nil {
			return err
		}
	}
	if !canRestoreTrashItem(it, p, all, own) {
		return httpx.Forbidden("ごみ箱から戻す権限がありません（自分で削除したものは、その種類の削除の権限があれば戻せます）。")
	}
	// ユーザーを戻しても、人数で断らない（人数の上限は無い）
	restored, err := s.trash.Restore(ctx, id, bizActor(r))
	if err != nil {
		return err
	}
	path := k.ListPath
	if k.RecordPath != "" {
		path = fmt.Sprintf(k.RecordPath, it.RecordID)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "item": restored, "path": path,
		"message": fmt.Sprintf("%s「%s」を元に戻しました。", k.Label, it.Label),
	})
	return nil
}

// ---------------------------------------------------------------------------
// 完全削除
// ---------------------------------------------------------------------------

type purgeIDs struct {
	IDs []int64 `json:"ids"`
}

// visibleTrashIDs は、この人が見られるごみ箱の記録だけを返す（見られないものがあれば 404）。
func (s *Server) visibleTrashIDs(ctx context.Context, p *rbac.Principal, ids []int64) error {
	all, own, err := s.trashKindsFor(ctx, p)
	if err != nil {
		return err
	}
	for _, id := range ids {
		// 無いごみ箱の記録と、見られないごみ箱の記録は、同じ「見つかりません」（ごみ箱にあるかを知らせない。R-25）
		it, err := trash.Get(ctx, s.db.Read(), id)
		if errors.Is(err, store.ErrNotFound) {
			return trashItemNotFound()
		}
		if err != nil {
			return err
		}
		if !canSeeTrashItem(it, p, all, own) {
			return trashItemNotFound()
		}
	}
	return nil
}

// handlePurgePreview は、完全削除の前の確かめ（消せるか・消せない理由・一緒に消えるファイル・関連データ）を返す。
func (s *Server) handlePurgePreview(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req purgeIDs
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if len(req.IDs) == 0 || len(req.IDs) > 1000 {
		return biz.InvalidField("ids", "完全に削除するものを選んでください（1 回に 1,000 件まで）。")
	}
	if err := s.visibleTrashIDs(ctx, principalFrom(ctx), req.IDs); err != nil {
		return err
	}
	list, err := s.trash.PreviewPurge(ctx, req.IDs, bizActor(r))
	if err != nil {
		return err
	}
	// 確かめの入力（会社名）の案内に使う
	company, err := s.companyName(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "company_name": company})
	return nil
}

type purgeRequest struct {
	IDs         []int64 `json:"ids"`
	ConfirmText string  `json:"confirm_text"`
	JobID       string  `json:"job_id"`
	// Reason は、完全削除の理由（**承認が要る会社では必須**。承認する方が読む）
	Reason string `json:"reason"`
}

// handlePurge は、選んだものを完全に削除する（元に戻せない）。直前（5 分以内）の再認証と、会社名の入力が要る。
// 処理 ID（job_id）ごとに 1 回だけ走らせ、裏で進める（進み具合は GET /api/trash/purge/{job}）。同じ処理 ID で送り直すと、続きから行う。
func (s *Server) handlePurge(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if err := s.requireFreshAuth(r); err != nil {
		return err
	}
	var req purgeRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.checkCompanyName(ctx, req.ConfirmText); err != nil {
		return err
	}
	if err := s.visibleTrashIDs(ctx, principalFrom(ctx), req.IDs); err != nil {
		return err
	}
	// **承認が要る会社では、その場で消さずに申請を作る**（purgeapproval.go）
	needsApproval, err := s.trash.PurgeApprovalRequired(ctx, s.approval)
	if err != nil {
		return err
	}
	if needsApproval {
		pr, err := s.trash.RequestPurge(ctx, s.approval, req.IDs, req.Reason, bizActor(r))
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
			"purge_request": pr,
			"message":       "完全削除の承認を申請しました。承認されるまで消しません。",
		})
		return nil
	}
	job, err := s.trash.StartPurge(ctx, req.JobID, req.IDs, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusAccepted
	if job.State == "done" {
		status = http.StatusOK
	}
	httpx.WriteJSON(w, status, job)
	return nil
}

// handlePurgeJob は、完全削除の処理の進み具合と結果を返す。
func (s *Server) handlePurgeJob(w http.ResponseWriter, r *http.Request) error {
	job, err := s.trash.Job(r.Context(), r.PathValue("job"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, job)
	return nil
}

// ---------------------------------------------------------------------------
// 戻せる期間
// ---------------------------------------------------------------------------

func (s *Server) handleTrashSettings(w http.ResponseWriter, r *http.Request) error {
	days, err := trash.RetentionDays(r.Context(), s.db.Read())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"retention_days": days, "min": trash.MinRetentionDays, "max": trash.MaxRetentionDays, "default": trash.DefaultRetentionDays,
		"can_update": principalFrom(r.Context()).Has(rbac.PermTrashSetting),
	})
	return nil
}

type trashSettingsRequest struct {
	RetentionDays int `json:"retention_days"`
}

func (s *Server) handleUpdateTrashSettings(w http.ResponseWriter, r *http.Request) error {
	var req trashSettingsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := trash.ValidateRetentionDays(req.RetentionDays); err != nil {
		return err
	}
	var before, updated int
	err := s.db.Tx(r.Context(), func(tx *sql.Tx) error {
		var err error
		before, updated, err = trash.SetRetentionDays(r.Context(), tx, req.RetentionDays, bizActor(r))
		return err
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true, "retention_days": req.RetentionDays, "before": before, "updated_items": updated,
		"message": fmt.Sprintf("ごみ箱から戻せる期間を %d 日にしました。", req.RetentionDays),
	})
	return nil
}

// ---------------------------------------------------------------------------
// 毎日の片付け（起動の組み立てから呼ぶ）
// ---------------------------------------------------------------------------

// StartTrashJobs は、ごみ箱の毎日の片付け（戻せる期限を過ぎたものの完全削除）を裏で動かす（起動の 5 分後と、1 日ごと）。止める関数を返す。
func (s *Server) StartTrashJobs(ctx context.Context) func() {
	return s.trash.StartDaily(ctx, 5*time.Minute, 24*time.Hour)
}

// RunTrashAutoPurge は、毎日の片付けを 1 回行う（試験と、止まっていた分をすぐに片付けたいとき）。
func (s *Server) RunTrashAutoPurge(ctx context.Context) (*trash.Job, error) {
	return s.trash.RunAuto(ctx)
}

// WaitTrashJobs は、走っている完全削除の処理が終わるのを待つ（試験と、止めるとき）。
func (s *Server) WaitTrashJobs() { s.trash.Wait() }
