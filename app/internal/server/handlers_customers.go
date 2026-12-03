package server

import (
	"fmt"
	"net/http"
	"strings"

	"gyomu/app/internal/export"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/trash"
)

// ---------------------------------------------------------------------------
// 顧客
//
// 見てよい範囲（担当部署）は internal/salesscope で決める。範囲の外のお客様は、
// ID を直接指定しても「見つかりません」とし、担当者・対応履歴・添付・関連の伝票も返さない。
// ---------------------------------------------------------------------------

type customerReq struct {
	RequestKey         string     `json:"request_key"`
	Code               string     `json:"code"`
	Name               string     `json:"name"`
	NameKana           string     `json:"name_kana"`
	CustomerType       string     `json:"customer_type"`
	PostalCode         string     `json:"postal_code"`
	Address1           string     `json:"address1"`
	Address2           string     `json:"address2"`
	Phone              string     `json:"phone"`
	Fax                string     `json:"fax"`
	Email              string     `json:"email"`
	ContactDepartment  string     `json:"contact_department"`
	StaffEmployeeID    *int64     `json:"staff_employee_id"`
	DepartmentID       optionalID `json:"department_id"`
	ClosingDay         int        `json:"closing_day"`
	PaymentMonthOffset int        `json:"payment_month_offset"`
	PaymentDay         int        `json:"payment_day"`
	Note               string     `json:"note"`
	IsActive           bool       `json:"is_active"`
	Version            int        `json:"version"`
}

func (req customerReq) input(id int64) sales.SaveCustomerInput {
	return sales.SaveCustomerInput{
		ID: id, Code: req.Code, Name: req.Name, NameKana: req.NameKana, CustomerType: req.CustomerType,
		PostalCode: req.PostalCode, Address1: req.Address1, Address2: req.Address2,
		Phone: req.Phone, Fax: req.Fax, Email: req.Email, ContactDepartment: req.ContactDepartment,
		StaffEmployeeID: req.StaffEmployeeID, DepartmentID: req.DepartmentID.Value, DepartmentSet: req.DepartmentID.Set,
		ClosingDay: req.ClosingDay, PaymentMonthOffset: req.PaymentMonthOffset, PaymentDay: req.PaymentDay,
		Note: req.Note, IsActive: req.IsActive, Version: req.Version,
	}
}

// customerFilter は、一覧と出力で同じ条件・同じ範囲を使うための絞り込み条件を作る。
// 一覧に出す「進行中の受注」「未入金の額」も、見られる伝票の分だけにする。
func (s *Server) customerFilter(r *http.Request) (sales.CustomerFilter, error) {
	ctx := r.Context()
	q := r.URL.Query()
	f := sales.CustomerFilter{Keyword: q.Get("q"), OnlyActive: q.Get("all") != "1", DepartmentID: deptFilter(r)}
	var err error
	if f.Sort, err = listSort(r, sales.CustomerSort); err != nil {
		return f, err
	}
	if f.Access, err = s.salesAccess(ctx, rbac.PermCustomerRead); err != nil {
		return f, err
	}
	if f.OrderAccess, err = s.salesAccess(ctx, rbac.PermOrderRead); err != nil {
		return f, err
	}
	f.InvoiceAccess, err = s.salesAccess(ctx, rbac.PermInvoiceRead)
	return f, err
}

func (s *Server) handleListCustomers(w http.ResponseWriter, r *http.Request) error {
	pq := readPage(r)
	f, err := s.customerFilter(r)
	if err != nil {
		return err
	}
	f.Limit, f.Offset = pq.limit(), pq.offset()
	list, total, err := s.sales.Customers(r.Context(), f)
	if err != nil {
		return err
	}
	writePage(w, list, total, pq)
	return nil
}

type activityDTO struct {
	sales.CustomerActivity
	KindLabel string `json:"kind_label"`
}

func (s *Server) handleGetCustomer(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.requireSalesRecord(ctx, salesscope.Customer, id, rbac.PermCustomerRead); err != nil {
		return err
	}
	c, err := s.sales.Customer(ctx, id)
	if err != nil {
		return err
	}
	contacts, err := s.sales.Contacts(ctx, id)
	if err != nil {
		return err
	}
	acts, err := s.sales.Activities(ctx, id, 50)
	if err != nil {
		return err
	}
	activities := make([]activityDTO, 0, len(acts))
	for _, a := range acts {
		activities = append(activities, activityDTO{CustomerActivity: a, KindLabel: sales.ActivityKindLabel(a.Kind)})
	}

	// このお客様との最近の取引（見られる権限・範囲と、有効なモジュールの分だけ）
	p := principalFrom(ctx)
	enabled, _ := modules.EnabledSet(ctx, s.db.Read())
	access := func(perm, module string) (salesscope.Access, bool) {
		if !p.Has(perm) || !enabled[module] {
			return salesscope.None(), false
		}
		a, err := s.salesAccess(ctx, perm)
		return a, err == nil
	}
	recent := map[string]any{}
	if a, ok := access(rbac.PermQuoteRead, modules.Quote); ok {
		if list, _, err := s.sales.ListQuotes(ctx, sales.QuoteFilter{CustomerID: id, Limit: 5, Access: a}); err == nil {
			recent["quotes"] = list
		}
	}
	if a, ok := access(rbac.PermOrderRead, modules.Order); ok {
		if list, _, err := s.sales.ListOrders(ctx, sales.OrderFilter{CustomerID: id, Limit: 5, Access: a}); err == nil {
			recent["orders"] = list
		}
	}
	if a, ok := access(rbac.PermDeliveryRead, modules.Delivery); ok {
		if list, _, err := s.sales.ListDeliveries(ctx, sales.DeliveryFilter{CustomerID: id, Limit: 5, Access: a}); err == nil {
			recent["deliveries"] = list
		}
	}
	if a, ok := access(rbac.PermInvoiceRead, modules.Invoice); ok {
		if list, _, err := s.sales.ListInvoices(ctx, sales.InvoiceFilter{CustomerID: id, Limit: 5, Access: a}); err == nil {
			recent["invoices"] = list
		}
	}
	if p.Has(rbac.PermClaimRead) && enabled[modules.Claim] {
		if list, err := s.recentClaimsOf(ctx, id); err == nil {
			recent["claims"] = list
		}
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"customer": c, "contacts": contacts, "activities": activities, "recent": recent,
	})
	return nil
}

func (s *Server) handleCreateCustomer(w http.ResponseWriter, r *http.Request) error {
	var req customerReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermCustomerCreate, "")
	if err != nil {
		return err
	}
	id, replay, err := s.sales.CreateCustomer(r.Context(), req.input(0), req.RequestKey, actor)
	if err != nil {
		return err
	}
	c, err := s.sales.Customer(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "replay": replay, "customer": c})
	return nil
}

func (s *Server) handleUpdateCustomer(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req customerReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Customer, id, rbac.PermCustomerRead, rbac.PermCustomerUpdate); err != nil {
		return err
	}
	actor, err := s.salesActorWith(r, rbac.PermCustomerUpdate, "")
	if err != nil {
		return err
	}
	if err := s.sales.SaveCustomer(r.Context(), req.input(id), actor); err != nil {
		return err
	}
	c, err := s.sales.Customer(r.Context(), id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

// handleDeleteCustomer はお客様を削除する（ごみ箱へ。見られる範囲・削除の範囲は、削除の処理〔handlers_trash.go の deleterFor〕で確かめる）。
func (s *Server) handleDeleteCustomer(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindCustomer, id)
}

// handleCustomerDuplicates は「同じ会社を二重に登録しようとしていないか」を調べる。
// 登録は止めず、画面で確認を促すために使う。見られる範囲の外のお客様は、件数（hidden_count）だけを返す。
func (s *Server) handleCustomerDuplicates(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	a, err := s.salesAccess(r.Context(), rbac.PermCustomerRead)
	if err != nil {
		return err
	}
	list, hidden, err := s.sales.DuplicateCandidates(r.Context(), q.Get("name"), q.Get("phone"), queryID(r, "exclude_id"), a)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "hidden_count": hidden})
	return nil
}

// --- 先方の担当者 ---------------------------------------------------------

type contactReq struct {
	Name       string `json:"name"`
	NameKana   string `json:"name_kana"`
	Title      string `json:"title"`
	Department string `json:"department"`
	Phone      string `json:"phone"`
	Mobile     string `json:"mobile"`
	Email      string `json:"email"`
	IsPrimary  bool   `json:"is_primary"`
	Note       string `json:"note"`
	Version    int    `json:"version"`
	RequestKey string `json:"request_key"`
}

func (s *Server) handleSaveContact(w http.ResponseWriter, r *http.Request) error {
	customerID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var contactID int64
	if r.PathValue("cid") != "" {
		if contactID, err = pathID(r, "cid"); err != nil {
			return err
		}
	}
	var req contactReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Customer, customerID, rbac.PermCustomerRead, rbac.PermCustomerUpdate); err != nil {
		return err
	}
	// 変更は読み込んだときの版を必ず確かめる（版の無い変更で、ほかの人の変更を上書きしない）
	if contactID != 0 {
		if err := requireVersion(req.Version); err != nil {
			return err
		}
	}
	id, err := s.sales.SaveContact(r.Context(), sales.ContactInput{
		ID: contactID, CustomerID: customerID, Name: req.Name, NameKana: req.NameKana, Title: req.Title,
		Department: req.Department, Phone: req.Phone, Mobile: req.Mobile, Email: req.Email,
		IsPrimary: req.IsPrimary, Note: req.Note, Version: req.Version, RequestKey: req.RequestKey,
	}, salesActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if contactID == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, createdBody(r.Context(), map[string]any{"id": id}))
	return nil
}

func (s *Server) handleDeleteContact(w http.ResponseWriter, r *http.Request) error {
	customerID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	contactID, err := pathID(r, "cid")
	if err != nil {
		return err
	}
	_ = customerID // お客様の範囲は、削除の処理（deleterFor）が経路の {id} から確かめる
	return s.trashDelete(w, r, trash.KindCustomerContact, contactID)
}

// --- 対応履歴 -------------------------------------------------------------

type activityReq struct {
	OccurredOn string `json:"occurred_on"`
	Kind       string `json:"kind"`
	Summary    string `json:"summary"`
	Detail     string `json:"detail"`
	ContactID  *int64 `json:"contact_id"`
	EmployeeID *int64 `json:"employee_id"`
	RequestKey string `json:"request_key"`
}

func (s *Server) handleAddActivity(w http.ResponseWriter, r *http.Request) error {
	customerID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req activityReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := s.requireSalesRecord(r.Context(), salesscope.Customer, customerID, rbac.PermCustomerRead, rbac.PermCustomerUpdate); err != nil {
		return err
	}
	id, err := s.sales.AddActivity(r.Context(), sales.ActivityInput{
		CustomerID: customerID, ContactID: req.ContactID, OccurredOn: req.OccurredOn, Kind: req.Kind,
		Summary: req.Summary, Detail: req.Detail, EmployeeID: req.EmployeeID, RequestKey: req.RequestKey,
	}, salesActor(r))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, createdBody(r.Context(), map[string]any{"id": id}))
	return nil
}

// --- 出力 -----------------------------------------------------------------

// handleExportCustomers は顧客の一覧を出力する（一覧と同じ条件・同じ範囲）。
func (s *Server) handleExportCustomers(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	f, err := s.customerFilter(r)
	if err != nil {
		return err
	}
	var rows [][]string
	for off := 0; off < maxExportRows; off += 500 {
		f.Limit, f.Offset = 500, off
		list, _, err := s.sales.Customers(ctx, f)
		if err != nil {
			return err
		}
		for _, c := range list {
			active := "取引中"
			if !c.IsActive {
				active = "取引停止"
			}
			rows = append(rows, []string{
				c.Code, c.Name, c.NameKana, customerTypeLabel(c.CustomerType), c.PostalCode,
				strings.TrimSpace(c.Address1 + " " + c.Address2), c.Phone, c.Fax, c.Email, c.ContactDepartment,
				c.StaffName, deptLabel(c.DepartmentName), dayLabel(c.ClosingDay) + "締め",
				paymentTermLabel(c.PaymentMonthOffset, c.PaymentDay), active, c.Note,
			})
		}
		if len(list) < 500 {
			break
		}
	}
	return s.writeTableDownload(w, r, "顧客一覧", export.Table{
		Name: "顧客一覧", Title: "顧客一覧",
		Headers: []string{"顧客コード", "会社名・氏名", "フリガナ", "区分", "郵便番号", "住所", "電話", "FAX",
			"メール", "先方の部署", "自社の担当者", "担当部署（自社）", "締日", "入金予定", "状態", "備考"},
		Rows: rows,
	})
}

// deptLabel は担当部署の表示（決めていなければ「全社共通」）。
func deptLabel(name string) string {
	if name == "" {
		return "全社共通"
	}
	return name
}

func customerTypeLabel(t string) string {
	switch t {
	case "corporate":
		return "法人"
	case "individual":
		return "個人"
	default:
		return "その他"
	}
}

func dayLabel(d int) string {
	if d >= 31 {
		return "月末"
	}
	return fmt.Sprintf("%d日", d)
}

func paymentTermLabel(offset, day int) string {
	m := map[int]string{0: "当月", 1: "翌月", 2: "翌々月"}[offset]
	switch {
	case m == "":
		return fmt.Sprintf("%dか月後の%s", offset, dayLabel(day))
	case day >= 31:
		return m + "末" // 「翌月月末」ではなく「翌月末」
	default:
		return m + dayLabel(day)
	}
}
