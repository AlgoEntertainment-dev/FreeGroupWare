// Package seed は「お試し用のデモデータ」を投入する。
//
// 重要: **管理者が明示的に選んだ場合にのみ**実行する。
// 初回設定で「お試し用のデータを入れる」を選ぶか、設定画面の「お試し用のデータ」で入れたときだけ。
// 実運用のデータに紛れ込まないよう、すべての名称へ「デモ」を含める。
//
// 入れるもの
//   - 部署・社員・ユーザー・経費の承認ルート（このファイル。1 つのトランザクションで入れる）
//   - 販売（お客様・見積・受注・納品・請求・入金）、案件と工程、在庫（品目・入出庫・引当）の練習用の取引（practice.go）。
//     金額・伝票番号・操作履歴がふだんの操作と同じになるよう、各業務の窓口（sales・project・inventory）を通して作る
//   - 入れたデータを見るための機能（見積・受注・案件・在庫など）を「使う」にする
//
// 取り除くとき（remove.go）は論理削除だけを行い、伝票番号は巻き戻さない（同じ番号を二度使わない）。
package seed

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// DemoPassword はデモ用アカウントの共通パスワード。
//
// お試し用と分かるようにしてある。実運用では使わない。
const DemoPassword = "demo-password-2026"

// Options は、お試し用のデータの入れ方。
type Options struct {
	// RandomPasswords が true なら、お試し用アカウントに共通のパスワードを付けず、1 人ずつ推測できない
	// パスワード（だれにも知らせない）を付ける。
	// ほかの立場で試すときは、管理者が「ユーザー」の画面でパスワードを再設定する
	RandomPasswords bool
}

// Actor は、お試し用データを入れる・消す人（操作履歴に残す）。
type Actor struct {
	UserID    int64
	LoginID   string
	IP        string
	UserAgent string
	RequestID string
}

// by は、作成者・更新者の欄に入れる値（利用者が分からなければ NULL）。
func (a Actor) by() any {
	if a.UserID == 0 {
		return nil
	}
	return a.UserID
}

// entry は操作履歴の 1 行を組み立てる（targetID が 0 なら対象なし）。
func (a Actor) entry(action, targetType string, targetID int64, summary string, detail any) audit.Entry {
	e := audit.Entry{
		ActorLoginID: a.LoginID, Action: action, TargetType: targetType, Summary: summary, Detail: detail,
		IP: a.IP, UserAgent: a.UserAgent, RequestID: a.RequestID,
	}
	if a.UserID != 0 {
		uid := a.UserID
		e.ActorUserID = &uid
	}
	if targetID != 0 {
		tid := targetID
		e.TargetID = &tid
	}
	return e
}

// withLoginID は、ログインID が空なら利用者の ID から補う（操作履歴に出すため）。
func withLoginID(ctx context.Context, q store.Queryer, a Actor) Actor {
	if a.LoginID == "" && a.UserID != 0 {
		_ = q.QueryRowContext(ctx, `SELECT login_id FROM app_user WHERE id = ?`, a.UserID).Scan(&a.LoginID)
	}
	return a
}

// Result は投入結果。
type Result struct {
	Departments int `json:"departments"`
	Employees   int `json:"employees"`
	Users       int `json:"users"`
	Routes      int `json:"routes"`
	Customers   int `json:"customers"`
	Quotes      int `json:"quotes"`
	Orders      int `json:"orders"`
	Deliveries  int `json:"deliveries"`
	Invoices    int `json:"invoices"`
	Payments    int `json:"payments"`
	Projects    int `json:"projects"`
	Tasks       int `json:"tasks"`
	Items       int `json:"items"`
	StockMoves  int `json:"stock_moves"`
	Allocations int `json:"allocations"`
	// EnabledModules は、今回「使う」にした機能の名前（もともと使っていたものは含めない）
	EnabledModules []string `json:"enabled_modules"`
	Accounts       []string `json:"accounts"`
	// Password はお試し用アカウントの共通のパスワード（RandomPasswords のときは空）
	Password string `json:"password,omitempty"`
	Message  string `json:"message"`
}

// ErrAlreadySeeded は既に投入済みであることを表す。
var ErrAlreadySeeded = errors.New("デモデータはすでに投入されています")

// InstallError は、お試し用データを入れる途中で失敗したことを表す。
//
// 途中まで入れたものは取り除いてある（取り除けなかったときは CleanupErr に理由が入る）。
type InstallError struct {
	Cause      error
	CleanupErr error
}

func (e *InstallError) Error() string {
	msg := "お試し用のデータを入れられませんでした（" + reason(e.Cause) + "）。"
	if e.CleanupErr != nil {
		return msg + "途中まで入れたデータを消せませんでした。「お試し用データを消す」を押してから、もう一度入れてください。"
	}
	return msg + "途中まで入れたデータは消しました。"
}

func (e *InstallError) Unwrap() error { return e.Cause }

// RetainedError は、前に入れたお試し用のデータの発行済みの帳票が残っているため、入れ直せないことを表す。
//
// 発行した帳票は消せない。同じお客様のコード・同じ番号で入れ直すことはできないため、
// きれいな状態に戻すには、データベースを作り直す。
type RetainedError struct {
	Retained RetainedResult
}

func (e *RetainedError) Error() string {
	return "前に入れたお試し用のデータの発行した帳票（" + e.Retained.Note() + "）が残っているため、もう一度は入れられません。" +
		RetainedNotice
}

// reason は、利用者に見せる失敗の理由（入力の誤りなら項目ごとの説明も付ける）。
func reason(err error) string {
	msg := err.Error()
	var verr *biz.ValidationError
	if errors.As(err, &verr) && len(verr.Fields) > 0 {
		fields := make([]string, 0, len(verr.Fields))
		for _, v := range verr.Fields {
			fields = append(fields, v)
		}
		sort.Strings(fields)
		msg += " " + strings.Join(fields, " ")
	}
	return msg
}

// mu は、入れる・消すを同時に行わないようにする
// （入れている途中のものを別の操作が消すと、残りが中途半端に残るため）。
var mu sync.Mutex

// IsSeeded は投入済みかを返す。
func IsSeeded(ctx context.Context, q store.Queryer) (bool, error) {
	var v string
	err := q.QueryRowContext(ctx,
		`SELECT value FROM app_setting WHERE key = 'demo.seeded'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return v == "true", nil
}

type demoEmployee struct {
	no        string
	last      string
	first     string
	lastKana  string
	firstKana string
	dept      string
	position  string
	loginID   string
	roles     []string
}

// demoDepartments は作る部署（コードは「DEMO-」で始める。消すときの目印）。
var demoDepartments = []struct{ code, name, parent string }{
	{"DEMO-EIGYO", "デモ営業部", ""},
	{"DEMO-EIGYO1", "デモ営業1課", "DEMO-EIGYO"},
	{"DEMO-SEIZO", "デモ製造部", ""},
	{"DEMO-KANRI", "デモ管理部", ""},
}

// demoEmployees は作る社員とユーザー（メールは ログインID@example.invalid。消すときの目印）。
var demoEmployees = []demoEmployee{
	{"D001", "佐藤", "健一", "サトウ", "ケンイチ", "DEMO-EIGYO", "部長", "demo-bucho", []string{"approver"}},
	{"D002", "鈴木", "美咲", "スズキ", "ミサキ", "DEMO-EIGYO1", "課長", "demo-kacho", []string{"approver"}},
	{"D003", "改善", "太郎", "カイゼン", "タロウ", "DEMO-EIGYO1", "", "demo-eigyo", []string{"employee"}},
	{"D004", "田中", "由紀", "タナカ", "ユキ", "DEMO-SEIZO", "主任", "demo-seizo", []string{"employee"}},
	{"D005", "伊藤", "大輔", "イトウ", "ダイスケ", "DEMO-KANRI", "", "demo-kanri", []string{"employee"}},
	{"D006", "渡辺", "彩", "ワタナベ", "アヤ", "DEMO-KANRI", "", "demo-viewer", []string{"viewer"}},
}

type demoRouteStep struct {
	no    int
	name  string
	login string
}

// demoRoutes は経費申請の承認ルート（名前は「デモ:」で始める）。
// 少額は課長のみ、高額は課長→部長。分岐の例として入れておく。
var demoRoutes = []struct {
	name      string
	priority  int
	condition string
	steps     []demoRouteStep
}{
	{"デモ: 経費（5万円未満）", 10, `{"all":[{"field":"amount","op":"<","value":50000}]}`,
		[]demoRouteStep{{1, "課長の承認", "demo-kacho"}}},
	{"デモ: 経費（5万円以上）", 20, `{"all":[{"field":"amount","op":">=","value":50000}]}`,
		[]demoRouteStep{{1, "課長の承認", "demo-kacho"}, {2, "部長の承認", "demo-bucho"}}},
}

// peopleIDs は、作った部署・社員・ユーザー・承認ルートの ID。
type peopleIDs struct {
	depts  map[string]int64 // 部署コード → ID
	emps   map[string]int64 // 社員番号 → ID
	users  map[string]int64 // ログインID → ID
	routes []int64
}

// records は、お試し用データとして作ったものの ID（app_setting の demo.records に JSON で残す）。
//
// 消すときは、これと「デモ」の目印（コード・名前）の両方で探す。名前を変えられても取りこぼさないため。
type records struct {
	Departments []int64 `json:"departments"`
	Employees   []int64 `json:"employees"`
	Users       []int64 `json:"users"`
	Routes      []int64 `json:"routes"`
	Customers   []int64 `json:"customers"`
	Items       []int64 `json:"items"`
	Projects    []int64 `json:"projects"`
}

func (p peopleIDs) records() records {
	return records{
		Departments: sortedIDs(p.depts), Employees: sortedIDs(p.emps), Users: sortedIDs(p.users),
		Routes: append([]int64{}, p.routes...),
	}
}

func sortedIDs(m map[string]int64) []int64 {
	out := make([]int64, 0, len(m))
	for _, id := range m {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Install はデモデータを投入する。
//
// 既に投入済みなら ErrAlreadySeeded を返し、二重投入しない。
func Install(ctx context.Context, db *store.DB, actorUserID int64) (*Result, error) {
	return InstallAs(ctx, db, Actor{UserID: actorUserID})
}

// InstallAs は、操作した人（接続元など）を指定してデモデータを投入する。
//
// 部署・社員・ユーザー・承認ルートを 1 つのトランザクションで入れ（ここで「投入済み」の印も付ける）、
// そのあと練習用の取引を各業務の窓口で 1 件ずつ入れる。途中で失敗したら、それまでに入れたものを
// 取り除いて InstallError を返す（中途半端な状態を残さない）。
func InstallAs(ctx context.Context, db *store.DB, a Actor) (*Result, error) {
	return InstallWith(ctx, db, a, Options{})
}

// InstallWith は、入れ方（Options）を指定してデモデータを投入する（InstallAs と同じ流れ）。
func InstallWith(ctx context.Context, db *store.DB, a Actor, opts Options) (*Result, error) {
	mu.Lock()
	defer mu.Unlock()

	seeded, err := IsSeeded(ctx, db.Read())
	if err != nil {
		return nil, err
	}
	// 前に入れた分が残っているか（途中で止まったときなど）と、前に消したときに残した発行済みの帳票
	left, err := hasLeftovers(ctx, db.Read())
	if err != nil {
		return nil, err
	}
	switch {
	case seeded && left:
		return nil, ErrAlreadySeeded
	case !left:
		// 消したあとに発行した帳票だけが残っているときは、同じお客様のコード・同じ番号で入れ直せない
		kept, kerr := Retained(ctx, db.Read())
		if kerr != nil {
			return nil, kerr
		}
		if kept.Documents() > 0 {
			return nil, &RetainedError{Retained: kept}
		}
		if seeded {
			return nil, ErrAlreadySeeded
		}
	case seeded:
		return nil, ErrAlreadySeeded
	}
	a = withLoginID(ctx, db.Read(), a)

	// 残っていれば、先に取り除く（同じコード・ログインIDで作り直すため）
	if left {
		if _, err := removeLocked(ctx, db, a); err != nil {
			return nil, err
		}
	}

	res := &Result{EnabledModules: []string{}, Accounts: []string{}}
	people, err := installPeople(ctx, db, a, res, opts)
	if err != nil {
		return nil, err
	}

	rec := people.records()
	err = installPractice(ctx, db, a, people, res, &rec)
	if err == nil {
		err = enableModules(ctx, db, a, res)
	}
	if err == nil {
		err = saveRecords(ctx, db.Write(), rec, a)
	}
	if err != nil {
		_, cerr := removeLocked(ctx, db, a)
		return nil, &InstallError{Cause: err, CleanupErr: cerr}
	}

	if !opts.RandomPasswords {
		res.Password = DemoPassword
	}
	res.Message = installMessage(res, opts)
	return res, nil
}

// installPeople は部署・社員・ユーザー・経費の承認ルートを入れ、「投入済み」の印を付ける（1 つのトランザクション）。
func installPeople(ctx context.Context, db *store.DB, a Actor, res *Result, opts Options) (peopleIDs, error) {
	ppl := peopleIDs{depts: map[string]int64{}, emps: map[string]int64{}, users: map[string]int64{}}
	now := timeutil.NowString()
	by := a.by()

	// パスワードのハッシュ化はトランザクションの外で行う（時間がかかるため）
	hashes, err := demoPasswordHashes(opts)
	if err != nil {
		return ppl, err
	}
	mustChange := 0
	if opts.RandomPasswords {
		mustChange = 1
	}

	err = db.Tx(ctx, func(tx *sql.Tx) error {
		// 二重投入をトランザクション内で再確認する
		var flag string
		_ = tx.QueryRowContext(ctx,
			`SELECT value FROM app_setting WHERE key = 'demo.seeded'`).Scan(&flag)
		if flag == "true" {
			return ErrAlreadySeeded
		}
		// --- 部署 ---
		for i, d := range demoDepartments {
			var parent any
			if d.parent != "" {
				parent = ppl.depts[d.parent]
			}
			r, err := tx.ExecContext(ctx, `
                INSERT INTO department (code, name, parent_id, sort_order, created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				d.code, d.name, parent, (i+1)*10, now, by, now, by)
			if err != nil {
				return fmt.Errorf("デモ部署 %s を作成できません: %w", d.name, err)
			}
			id, err := r.LastInsertId()
			if err != nil {
				return err
			}
			ppl.depts[d.code] = id
			res.Departments++
		}

		// --- 社員とユーザー ---
		for _, e := range demoEmployees {
			r, err := tx.ExecContext(ctx, `
                INSERT INTO employee
                    (employee_no, last_name, first_name, last_name_kana, first_name_kana,
                     department_id, position, email, hired_on, employment_type, status,
                     created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'fulltime', 'active', ?, ?, ?, ?)`,
				e.no, e.last, e.first, e.lastKana, e.firstKana,
				ppl.depts[e.dept], e.position,
				e.loginID+"@example.invalid", "2020-04-01",
				now, by, now, by)
			if err != nil {
				return fmt.Errorf("デモ社員 %s を作成できません: %w", e.last, err)
			}
			empID, err := r.LastInsertId()
			if err != nil {
				return err
			}
			ppl.emps[e.no] = empID
			res.Employees++

			ur, err := tx.ExecContext(ctx, `
                INSERT INTO app_user
                    (login_id, display_name, employee_id, password_hash, password_changed_at,
                     must_change_password, created_at, created_by, updated_at, updated_by)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				e.loginID, e.last+" "+e.first, empID, hashes[e.loginID], now,
				mustChange, now, by, now, by)
			if err != nil {
				return fmt.Errorf("デモユーザー %s を作成できません: %w", e.loginID, err)
			}
			userID, err := ur.LastInsertId()
			if err != nil {
				return err
			}
			ppl.users[e.loginID] = userID
			res.Users++
			res.Accounts = append(res.Accounts, e.loginID)

			for _, role := range e.roles {
				if _, err := tx.ExecContext(ctx, `
                    INSERT INTO user_role (user_id, role_id)
                    SELECT ?, id FROM role WHERE code = ?`, userID, role); err != nil {
					return err
				}
			}
		}

		// --- 承認ルート（経費申請の 2 段階） ---
		for _, rt := range demoRoutes {
			r, err := tx.ExecContext(ctx, `
                INSERT INTO approval_route
                    (target_type, name, priority, condition_json, is_active,
                     created_at, created_by, updated_at, updated_by)
                VALUES ('expense_request', ?, ?, ?, 1, ?, ?, ?, ?)`,
				rt.name, rt.priority, rt.condition, now, by, now, by)
			if err != nil {
				return fmt.Errorf("デモ承認ルートを作成できません: %w", err)
			}
			routeID, err := r.LastInsertId()
			if err != nil {
				return err
			}
			ppl.routes = append(ppl.routes, routeID)
			res.Routes++

			for _, st := range rt.steps {
				// 承認者は今回作ったユーザー（前に消したデモのユーザーと同じログインIDでも取り違えない）
				approverID, ok := ppl.users[st.login]
				if !ok {
					return fmt.Errorf("デモ承認者 %s が見つかりません", st.login)
				}
				if _, err := tx.ExecContext(ctx, `
                    INSERT INTO approval_route_step
                        (route_id, step_no, name, approver_kind, approver_user_id,
                         required_approvals, allow_self_approve)
                    VALUES (?, ?, ?, ?, ?, 1, 0)`,
					routeID, st.no, st.name, approval.ApproverUser, approverID); err != nil {
					return err
				}
			}
		}

		// 経費申請の承認を有効にする（ルートができたので有効化できる）
		if _, err := tx.ExecContext(ctx,
			`UPDATE approval_target_type SET enabled = 1, updated_at = ? WHERE code = 'expense_request'`,
			now); err != nil {
			return err
		}

		// 投入済みの印と、作ったものの控え
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO app_setting (key, value, updated_at, updated_by)
            VALUES ('demo.seeded', 'true', ?, ?)
            ON CONFLICT(key) DO UPDATE SET value = 'true', updated_at = excluded.updated_at`,
			now, by); err != nil {
			return err
		}
		return saveRecords(ctx, tx, ppl.records(), a)
	})
	return ppl, err
}

// demoPasswordHashes は、お試し用アカウントごとのパスワードのハッシュを作る（ログインID → ハッシュ）。
func demoPasswordHashes(opts Options) (map[string]string, error) {
	out := make(map[string]string, len(demoEmployees))
	if !opts.RandomPasswords {
		hash, err := auth.HashPassword(DemoPassword)
		if err != nil {
			return nil, err
		}
		for _, e := range demoEmployees {
			out[e.loginID] = hash
		}
		return out, nil
	}
	for _, e := range demoEmployees {
		// だれにも知らせないパスワード（管理者が再設定するまで、このアカウントではログインできない）
		buf := make([]byte, 24)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("乱数を作れません: %w", err)
		}
		hash, err := auth.HashPassword(base64.RawURLEncoding.EncodeToString(buf))
		if err != nil {
			return nil, err
		}
		out[e.loginID] = hash
	}
	return out, nil
}

// saveRecords は、作ったものの ID の控えを保存する。
func saveRecords(ctx context.Context, q store.Queryer, r records, a Actor) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `
        INSERT INTO app_setting (key, value, updated_at, updated_by) VALUES ('demo.records', ?, ?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		string(raw), timeutil.NowString(), a.by())
	return err
}

// demoModules は、お試し用のデータを見るために使う機能（依存する機能もあわせて有効にする）。
var demoModules = []string{
	modules.Employee, modules.Customer, modules.Quote, modules.Order, modules.Delivery, modules.Invoice,
	modules.Sales, modules.Project, modules.Process, modules.Inventory,
}

// enableModules は、お試し用のデータを見るための機能を「使う」にする（すでに使っているものはそのまま）。
//
// 管理者が、お試し用のデータを入れると明示的に選んだときだけ呼ばれる。有効にした機能は結果のメッセージで知らせる。
func enableModules(ctx context.Context, db *store.DB, a Actor, res *Result) error {
	var uid *int64
	if a.UserID != 0 {
		v := a.UserID
		uid = &v
	}
	var changed []string
	seen := map[string]bool{}
	for _, id := range demoModules {
		cr, err := modules.Enable(ctx, db, id, true, uid)
		if err != nil {
			return fmt.Errorf("「%s」を使うようにできません: %w", modules.Name(id), err)
		}
		for _, m := range cr.Changed {
			if !seen[m] {
				seen[m] = true
				changed = append(changed, m)
				res.EnabledModules = append(res.EnabledModules, modules.Name(m))
			}
		}
	}
	if len(changed) == 0 {
		return nil
	}
	return audit.Write(ctx, db.Write(), a.entry(audit.ActionModuleEnable, "module", 0,
		"お試し用のデータを見られるよう、"+quoteNames(res.EnabledModules)+"を使うようにしました",
		map[string]any{"modules": changed}))
}

// quoteNames は名前を「」で囲んで並べる。
func quoteNames(names []string) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteString("「" + n + "」")
	}
	return b.String()
}

func installMessage(r *Result, opts Options) string {
	var b strings.Builder
	b.WriteString("お試し用のデータを入れました。\n")
	fmt.Fprintf(&b, "・部署 %d件・社員 %d件・ユーザー %d件・経費の承認ルート %d件\n",
		r.Departments, r.Employees, r.Users, r.Routes)
	fmt.Fprintf(&b, "・お客様 %d件と、見積 %d件・受注 %d件・納品 %d件・請求書 %d件・入金 %d件"+
		"（見積から一部の入金まで進んだ取引と、作成中の見積・まだ納品していない受注）\n",
		r.Customers, r.Quotes, r.Orders, r.Deliveries, r.Invoices, r.Payments)
	fmt.Fprintf(&b, "・案件 %d件と工程 %d件（1件は予定より遅れています）\n", r.Projects, r.Tasks)
	fmt.Fprintf(&b, "・品目 %d件と、入出庫の記録 %d件・引当 %d件\n", r.Items, r.StockMoves, r.Allocations)
	if len(r.EnabledModules) > 0 {
		fmt.Fprintf(&b, "見られるように、%sも使うようにしました。\n", quoteNames(r.EnabledModules))
	}
	if opts.RandomPasswords {
		b.WriteString("お試し用アカウント（demo-kacho など）には、共通のパスワードを付けていません。" +
			"ほかの立場で試すときは、「ユーザー」の画面で、そのアカウントのパスワードを再設定してください。")
		return b.String()
	}
	fmt.Fprintf(&b, "デモ用アカウントのパスワードはすべて「%s」です。", DemoPassword)
	return b.String()
}
