package seed

import (
	"context"
	"fmt"
	"time"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/numbering"
	"gyomu/app/internal/project"
	"gyomu/app/internal/sales"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 練習用の取引（販売・案件と工程・在庫）。
//
// 金額（税率ごとの消費税・値引きの行）・伝票番号・操作履歴がふだんの操作と同じになるよう、
// 画面と同じ業務の窓口（sales・project・inventory の Service）を通して 1 件ずつ作る。
// 合計を手で書いたり、番号を決め打ちしたりしない。
//
// 見積の確定と請求書の発行は、承認を使う設定でも承認を通さずに行う（架空の取引を練習用に進めておくため。
// 操作履歴には、入れた管理者の操作として残る）。
//
// 日付は入れた日を基準にする（見積は 20 日前、入金は 2 日前など）。

// demoCustomer は練習用のお客様。コードは「DEMO-」で始め、名前に「デモ」を含める（消すときの目印）。
type demoCustomer struct {
	code, name, kana, address string
	dept, staff               string // 担当部署のコード・担当者の社員番号
}

var demoCustomers = []demoCustomer{
	{"DEMO-C01", "デモ商事株式会社", "デモショウジ", "東京都千代田区（架空の住所）", "DEMO-EIGYO1", "D003"},
	{"DEMO-C02", "株式会社デモ工業", "デモコウギョウ", "埼玉県さいたま市（架空の住所）", "DEMO-EIGYO1", "D003"},
	{"DEMO-C03", "デモ建設株式会社", "デモケンセツ", "神奈川県横浜市（架空の住所）", "DEMO-EIGYO", "D001"},
}

// demoItem は練習用の品目。コードは「DEMO-」で始め、名前に「デモ」を含める。
type demoItem struct {
	code, name, unit, location string
	unitCost                   int64 // 単価（円・税抜）
	reorder, received          int64 // 発注点・入庫した数量（個数）
	receivedDaysAgo            int
}

var demoItems = []demoItem{
	{"DEMO-Z01", "【デモ】フローリング材", "㎡", "デモ倉庫 A-1", 3800, 20, 60, 12},
	{"DEMO-Z02", "【デモ】石こうボード", "枚", "デモ倉庫 A-2", 900, 30, 80, 12},
	{"DEMO-Z03", "【デモ】ビス（1箱）", "箱", "デモ倉庫 B-1", 1200, 5, 10, 10},
	// 発注点を下回る品目の例（ホームの「発注点を下回った品目」に出る）
	{"DEMO-Z04", "【デモ】LED照明器具", "台", "デモ倉庫 B-2", 8500, 4, 3, 6},
}

// calendar は、入れた日を基準にした日付を作る。
type calendar struct {
	today       time.Time
	fiscalStart time.Time
}

func newCalendar(ctx context.Context, q store.Queryer) calendar {
	fiscal, err := numbering.FiscalYearStartMonth(ctx, q)
	if err != nil || fiscal < 1 || fiscal > 12 {
		fiscal = 4
	}
	now := timeutil.Now().In(timeutil.JST)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, timeutil.JST)
	year := today.Year()
	if int(today.Month()) < fiscal {
		year--
	}
	return calendar{today: today, fiscalStart: time.Date(year, time.Month(fiscal), 1, 0, 0, 0, 0, timeutil.JST)}
}

// day は今日から days 日の日付（工程・在庫・期限に使う）。
func (c calendar) day(days int) string {
	return c.today.AddDate(0, 0, days).Format(timeutil.DateLayout)
}

// doc は伝票の日付（今日から days 日）。売上の集計の既定の期間（今年度の初めから今日まで）に入るよう、
// 今年度の初めより前にはしない（伝票どうしの日付の前後は変わらない）。
func (c calendar) doc(days int) string {
	d := c.today.AddDate(0, 0, days)
	if d.Before(c.fiscalStart) {
		d = c.fiscalStart
	}
	return d.Format(timeutil.DateLayout)
}

func line(item, spec string, qty int64, unit string, price int64, rate int) sales.DocLine {
	return sales.DocLine{ItemName: item, Spec: spec, QuantityMilli: qty * sales.QuantityScale, Unit: unit,
		UnitPrice: price, TaxRate: rate}
}

// installPractice は練習用の取引を入れる。作ったお客様・品目・案件の ID を rec に足す。
func installPractice(ctx context.Context, db *store.DB, a Actor, ppl peopleIDs, res *Result, rec *records) error {
	cal := newCalendar(ctx, db.Read())
	// 承認の設定に左右されずに「確定」「発行」まで進める（承認の仕組みを渡さない）
	svc := sales.NewService(db, nil)
	sa := sales.Actor{UserID: a.UserID, LoginID: a.LoginID, IP: a.IP, UserAgent: a.UserAgent, RequestID: a.RequestID,
		Guard: sales.FullGuard()}
	ba := biz.Actor{UserID: a.UserID, LoginID: a.LoginID, IP: a.IP, UserAgent: a.UserAgent, RequestID: a.RequestID}
	dept := func(code string) *int64 { v := ppl.depts[code]; return &v }
	emp := func(no string) *int64 { v := ppl.emps[no]; return &v }

	// --- お客様（担当部署はデモの営業の部署。部署ごとの見られる範囲も試せる） ---
	cust := map[string]int64{}
	for _, c := range demoCustomers {
		id, _, err := svc.CreateCustomer(ctx, sales.SaveCustomerInput{
			Code: c.code, Name: c.name, NameKana: c.kana, CustomerType: "corporate", Address1: c.address,
			StaffEmployeeID: emp(c.staff), DepartmentID: dept(c.dept), DepartmentSet: true,
			ClosingDay: 31, PaymentMonthOffset: 1, PaymentDay: 31, IsActive: true,
			Note: "お試し用の架空のお客様です。",
		}, "", sa)
		if err != nil {
			return fmt.Errorf("お客様「%s」: %w", c.name, err)
		}
		cust[c.code] = id
		rec.Customers = append(rec.Customers, id)
		res.Customers++
	}
	mainCustomer := cust["DEMO-C01"]

	contact, err := svc.SaveContact(ctx, sales.ContactInput{CustomerID: mainCustomer, Name: "山田 花子", NameKana: "ヤマダ ハナコ",
		Title: "総務課長", Department: "総務課", IsPrimary: true, Note: "お試し用の架空の担当者です。"}, sa)
	if err != nil {
		return fmt.Errorf("先方の担当者: %w", err)
	}
	if _, err := svc.AddActivity(ctx, sales.ActivityInput{CustomerID: mainCustomer, ContactID: &contact,
		OccurredOn: cal.doc(-22), Kind: "visit", Summary: "事務所の改装の相談で訪問", Detail: "お試し用の対応履歴です。",
		EmployeeID: emp("D003")}, sa); err != nil {
		return fmt.Errorf("対応履歴: %w", err)
	}

	// --- 一連の取引: 見積（確定）→ 受注 → 一部の納品 → 請求書（発行）→ 一部の入金 ---
	// 見積の値引きは、受注にするとき税率ごとの「値引き」の行になる。10% と軽減税率 8% を混ぜておく
	quoteID, _, err := svc.CreateQuote(ctx, sales.QuoteInput{
		CustomerID: mainCustomer, ContactID: &contact, Subject: "【デモ】事務所の改装工事",
		QuotedOn: cal.doc(-20), ValidUntil: cal.day(10),
		StaffEmployeeID: emp("D003"), DepartmentID: dept("DEMO-EIGYO1"), DepartmentSet: true,
		Discount: 10000, Note: "お試し用の見積です。",
		Lines: []sales.DocLine{
			line("内装工事（前半）", "床・壁の張り替え", 1, "式", 250000, 10),
			line("内装工事（後半）", "照明・仕上げ", 1, "式", 200000, 10),
			line("フローリング材", "12mm", 30, "㎡", 6500, 10),
			line("作業員の飲み物", "軽減税率の例", 20, "本", 150, 8),
		},
	}, sa)
	if err != nil {
		return fmt.Errorf("見積: %w", err)
	}
	res.Quotes++
	if err := svc.ConfirmQuote(ctx, quoteID, 0, sa); err != nil {
		return fmt.Errorf("見積の確定: %w", err)
	}
	orderID, _, err := svc.ConvertQuoteToOrder(ctx, quoteID, sales.ConvertInput{OrderedOn: cal.doc(-15), DueOn: cal.day(20)}, sa)
	if err != nil {
		return fmt.Errorf("見積から受注: %w", err)
	}
	res.Orders++

	orderLines, err := sales.LoadOrderLines(ctx, db.Read(), orderID)
	if err != nil {
		return err
	}
	lineOf := func(name string) (int64, error) {
		for _, l := range orderLines {
			if l.ItemName == name {
				return l.ID, nil
			}
		}
		return 0, fmt.Errorf("受注の明細「%s」が見つかりません", name)
	}
	firstHalf, err := lineOf("内装工事（前半）")
	if err != nil {
		return err
	}
	flooring, err := lineOf("フローリング材")
	if err != nil {
		return err
	}
	drinks, err := lineOf("作業員の飲み物")
	if err != nil {
		return err
	}
	deliveryID, _, err := svc.CreateDelivery(ctx, sales.DeliveryInput{OrderID: orderID, DeliveredOn: cal.doc(-7),
		Note: "前半の工事の分です（お試し用）。",
		Lines: []sales.DeliveryLineInput{
			{OrderLineID: firstHalf, QuantityMilli: 1 * sales.QuantityScale},
			{OrderLineID: flooring, QuantityMilli: 15 * sales.QuantityScale},
			{OrderLineID: drinks, QuantityMilli: 20 * sales.QuantityScale},
		}}, sa)
	if err != nil {
		return fmt.Errorf("納品: %w", err)
	}
	res.Deliveries++

	deliveryLines, err := sales.LoadDeliveryLines(ctx, db.Read(), deliveryID)
	if err != nil {
		return err
	}
	ids := make([]int64, 0, len(deliveryLines))
	for _, l := range deliveryLines {
		ids = append(ids, l.ID)
	}
	invoiceID, _, err := svc.CreateInvoice(ctx, sales.InvoiceInput{CustomerID: mainCustomer, InvoicedOn: cal.doc(-5),
		DeliveryLineIDs: ids, Note: "お試し用の請求書です。"}, sa)
	if err != nil {
		return fmt.Errorf("請求書: %w", err)
	}
	res.Invoices++
	if err := svc.IssueInvoice(ctx, invoiceID, 0, sa); err != nil {
		return fmt.Errorf("請求書の発行: %w", err)
	}
	if _, _, err := svc.CreatePayment(ctx, sales.PaymentInput{CustomerID: mainCustomer, PaidOn: cal.doc(-2), Amount: 200000,
		Method: "transfer", Note: "一部の入金です（お試し用）。",
		Allocations: []sales.AllocationInput{{InvoiceID: invoiceID, Amount: 200000}}}, sa); err != nil {
		return fmt.Errorf("入金: %w", err)
	}
	res.Payments++

	// --- ホームの「次にやること」に出るもの: 作成中の見積と、まだ納品していない受注 ---
	if _, _, err := svc.CreateQuote(ctx, sales.QuoteInput{
		CustomerID: cust["DEMO-C02"], Subject: "【デモ】倉庫の棚の取り付け", QuotedOn: cal.doc(-3), ValidUntil: cal.day(27),
		StaffEmployeeID: emp("D003"), DepartmentID: dept("DEMO-EIGYO1"), DepartmentSet: true,
		Note: "作成中の見積です（お試し用）。確定して受注にする練習ができます。",
		Lines: []sales.DocLine{
			line("スチール棚", "幅1800", 6, "台", 18000, 10),
			line("取り付け作業", "", 1, "式", 45000, 10),
		},
	}, sa); err != nil {
		return fmt.Errorf("作成中の見積: %w", err)
	}
	res.Quotes++
	if _, _, err := svc.CreateOrder(ctx, sales.OrderInput{
		CustomerID: cust["DEMO-C03"], Subject: "【デモ】会議室の照明の交換", OrderedOn: cal.doc(-4), DueOn: cal.day(14),
		StaffEmployeeID: emp("D001"), DepartmentID: dept("DEMO-EIGYO"), DepartmentSet: true,
		Note: "まだ納品していない受注です（お試し用）。納品の登録を練習できます。",
		Lines: []sales.DocLine{
			line("LED照明器具", "", 4, "台", 12000, 10),
			line("交換作業", "", 1, "式", 30000, 10),
		},
	}, sa); err != nil {
		return fmt.Errorf("まだ納品していない受注: %w", err)
	}
	res.Orders++

	// --- 案件と工程（受注から作る。1 つは予定より遅れている） ---
	psvc := project.NewService(db)
	projectID, err := psvc.CreateFromOrder(ctx, orderID, ba)
	if err != nil {
		return fmt.Errorf("案件: %w", err)
	}
	rec.Projects = append(rec.Projects, projectID)
	res.Projects++
	tasks := []project.TaskInput{
		{Name: "現場の下見・採寸", AssigneeEmployeeID: emp("D003"), PlannedStartOn: cal.day(-16), PlannedEndOn: cal.day(-14),
			ActualStartOn: cal.day(-16), ActualEndOn: cal.day(-14), Progress: 100, SortOrder: 10,
			Note: "終わった工程の例です（お試し用）。"},
		{Name: "床材・資材の手配", AssigneeEmployeeID: emp("D003"), PlannedStartOn: cal.day(-13), PlannedEndOn: cal.day(-2),
			ActualStartOn: cal.day(-13), Progress: 70, SortOrder: 20,
			Note: "予定より遅れている工程の例です（お試し用）。"},
		{Name: "内装工事（前半）", AssigneeEmployeeID: emp("D004"), PlannedStartOn: cal.day(-9), PlannedEndOn: cal.day(3),
			ActualStartOn: cal.day(-8), Progress: 50, SortOrder: 30},
		{Name: "内装工事（後半）・引き渡し", AssigneeEmployeeID: emp("D004"), PlannedStartOn: cal.day(4), PlannedEndOn: cal.day(18),
			SortOrder: 40},
	}
	for _, t := range tasks {
		t.ProjectID = projectID
		if _, err := psvc.SaveTask(ctx, t, ba); err != nil {
			return fmt.Errorf("工程「%s」: %w", t.Name, err)
		}
		res.Tasks++
	}

	// --- 在庫: 品目・入庫・案件への引当・案件での使用（増減はすべて記録に追記される） ---
	isvc := inventory.NewService(db, nil)
	itemIDs := map[string]int64{}
	for _, it := range demoItems {
		id, err := isvc.SaveItem(ctx, inventory.ItemInput{Code: it.code, Name: it.name, Unit: it.unit, UnitCost: it.unitCost,
			ReorderPointMilli: it.reorder * 1000, Location: it.location, IsActive: true, Note: "お試し用の架空の品目です。"}, ba)
		if err != nil {
			return fmt.Errorf("品目「%s」: %w", it.name, err)
		}
		itemIDs[it.code] = id
		rec.Items = append(rec.Items, id)
		res.Items++
		if _, err := isvc.Move(ctx, inventory.MoveInput{ItemID: id, MovedOn: cal.day(-it.receivedDaysAgo), Kind: "receive",
			QuantityMilli: it.received * 1000, Note: "仕入れ（お試し用）"}, ba); err != nil {
			return fmt.Errorf("品目「%s」の入庫: %w", it.name, err)
		}
		res.StockMoves++
	}
	floorItem := itemIDs["DEMO-Z01"]
	allocID, err := isvc.Allocate(ctx, inventory.AllocationInput{ItemID: floorItem, OrderLineID: &flooring, ProjectID: &projectID,
		QuantityMilli: 30000, Note: "事務所の改装工事で使う分（お試し用）"}, ba)
	if err != nil {
		return fmt.Errorf("引当: %w", err)
	}
	res.Allocations++
	if _, err := isvc.Move(ctx, inventory.MoveInput{ItemID: floorItem, MovedOn: cal.day(-7), Kind: "use", QuantityMilli: 15000,
		ProjectID: &projectID, AllocationID: &allocID, Note: "前半の工事で使いました（お試し用）"}, ba); err != nil {
		return fmt.Errorf("案件での使用: %w", err)
	}
	res.StockMoves++
	return nil
}
