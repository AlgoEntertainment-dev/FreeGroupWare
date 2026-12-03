package server

// 社員の招待のリンク（2026-09-28。マイグレーション 0104・app/internal/invite）。
//
// この会社へ社員が参加する道だけを受け持つ（会社は作らない）。
//
//	決め
//	  - 招待を作れるのは、利用者を作れる人（core.user:create）。任された範囲・付けてよい役割
//	    （privilege.go）の判定は、管理者による利用者の追加（handleCreateUser）とまったく同じものを当てる
//	  - 管理者の役割は、招待では付けられない（リンクが漏れたときの害が大きいため。参加したあとに「ユーザー」で付ける）
//	  - リンクを開いた人は、ログインなしの画面（/join）で、ログイン ID・表示名・パスワード（既存の決まり）を決める。
//	    作るのは**この会社の利用者だけ**（同じ DB の app_user）。会社は作らない
//	  - 参加のときに、招待した人がいまも利用者を作れて、その役割・社員を扱ってよいかをもう一度確かめる
//	    （招待のあとで権限を外された・辞めた人の招待で、利用者が作られないように）
//	  - 合言葉（リンクの code）は作った直後の応答で 1 回だけ返す。DB にはハッシュだけ。操作履歴・ログにも入れない
//	    （code は URL の問い合わせの部分に入れる。アクセスの記録は問い合わせの部分を残さない〈httpx.AccessLog〉。
//	    画面は開いたあとすぐに URL から消す）
//	  - 合言葉の違う・無い招待を試した回数は、送信元ごとと全体で数え、多すぎれば断る（failure_limiter.go の failureLimiter）。
//	    断った要求は業務の DB に 1 件ずつ残さず、種類ごとに数える〈refusals.go〉）
//	  - アプリには招待に使えるメールの送り方が無い（社内メールは登録した利用者どうし・帳票の社外送信は確定した帳票だけ）。
//	    リンクは画面でコピーして、管理者が本人へ渡す（「送りました」とは出さない）

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/config"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/invite"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// 招待の合言葉を試した失敗の数え方（長さ・数）。
const (
	joinFailuresPerClient = 20
	joinFailuresTotal     = 400
	joinFailureWindow     = 10 * time.Minute
)

// joinPath は、招待のリンクの画面（ログインなしで開く。app/web の /join）。
const joinPath = "/join"

// ---------------------------------------------------------------------------
// 管理者の口（作る・未使用の一覧・取り消す・有効期間の既定）
// ---------------------------------------------------------------------------

type invitationView struct {
	ID             int64    `json:"id"`
	Email          string   `json:"email"`
	Roles          []string `json:"roles"`
	RoleNames      []string `json:"role_names"`
	EmployeeID     *int64   `json:"employee_id"`
	EmployeeName   string   `json:"employee_name"`
	DepartmentName string   `json:"department_name"`
	ExpiresAt      string   `json:"expires_at"`
	CreatedAt      string   `json:"created_at"`
	CreatedByName  string   `json:"created_by_name"`
	// State は open（使える）か expired（期限切れ）。使った・取り消した招待は一覧に出さない
	State string `json:"state"`
}

type hourChoice struct {
	Hours int    `json:"hours"`
	Label string `json:"label"`
}

func hourChoices() []hourChoice {
	out := make([]hourChoice, 0, len(invite.HourChoices))
	for _, h := range invite.HourChoices {
		out = append(out, hourChoice{Hours: h, Label: invite.HoursLabel(h)})
	}
	return out
}

// employeeLink は、招待にひも付ける社員の名前と部署。
type employeeLink struct {
	Name           string
	DepartmentID   *int64
	DepartmentName string
}

// lookupEmployee は、生きている社員の名前と部署（無い・削除した社員は store.ErrNotFound）。
func lookupEmployee(ctx context.Context, q store.Queryer, id int64) (employeeLink, error) {
	var (
		out  employeeLink
		dept sql.NullInt64
	)
	err := q.QueryRowContext(ctx, `
        SELECT e.last_name || ' ' || e.first_name, e.department_id, COALESCE(d.name, '')
        FROM employee e LEFT JOIN department d ON d.id = e.department_id AND d.deleted_at IS NULL
        WHERE e.id = ? AND e.deleted_at IS NULL`, id).Scan(&out.Name, &dept, &out.DepartmentName)
	if errors.Is(err, sql.ErrNoRows) {
		return out, store.ErrNotFound
	}
	if err != nil {
		return out, err
	}
	if dept.Valid {
		v := dept.Int64
		out.DepartmentID = &v
	}
	return out, nil
}

// roleNames は、役割のコード → 名前（消した役割は入らない）。
func roleNames(ctx context.Context, q store.Queryer) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT code, name FROM role WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var code, name string
		if err := rows.Scan(&code, &name); err != nil {
			return nil, err
		}
		out[code] = name
	}
	return out, rows.Err()
}

func namesOf(codes []string, names map[string]string) []string {
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		if n, ok := names[c]; ok {
			out = append(out, n)
		}
	}
	return out
}

// invitationInScope は、いま操作している人の「ユーザーの管理」の範囲に、その招待が入るか
// （全社を任された人はすべて。部署を任された人は、ひも付ける社員の部署が範囲の中の招待と、自分が作った招待）。
func invitationInScope(set rbac.ManageSet, inv invite.Invitation, dept *int64) bool {
	if set.All || (set.SelfUserID > 0 && inv.CreatedBy == set.SelfUserID) {
		return true
	}
	return inv.EmployeeID != nil && set.AllowsDepartment(dept)
}

func (s *Server) handleListInvitations(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	set, err := s.manageSet(ctx)
	if err != nil {
		return err
	}
	list, err := invite.ListUnused(ctx, s.db.Read())
	if err != nil {
		return err
	}
	names, err := roleNames(ctx, s.db.Read())
	if err != nil {
		return err
	}
	now := timeutil.Now()
	items := []invitationView{}
	for _, inv := range list {
		v := invitationView{ID: inv.ID, Email: inv.Email, Roles: inv.Roles, RoleNames: namesOf(inv.Roles, names),
			EmployeeID: inv.EmployeeID, ExpiresAt: inv.ExpiresAt, CreatedAt: inv.CreatedAt, State: string(inv.State(now))}
		var dept *int64
		if inv.EmployeeID != nil {
			emp, err := lookupEmployee(ctx, s.db.Read(), *inv.EmployeeID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			v.EmployeeName, v.DepartmentName, dept = emp.Name, emp.DepartmentName, emp.DepartmentID
		}
		// 範囲の外の招待は送らない（画面で隠すのではなく）
		if !invitationInScope(set, inv, dept) {
			continue
		}
		_ = s.db.Read().QueryRowContext(ctx, `SELECT display_name FROM app_user WHERE id = ?`, inv.CreatedBy).Scan(&v.CreatedByName)
		items = append(items, v)
	}
	def, err := invite.DefaultHoursSetting(ctx, s.db.Read())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": len(items),
		"default_hours": def, "hour_choices": hourChoices(),
		// 会社の既定を変えられるのは、全社を任された人だけ
		"can_change_default": set.All,
	})
	return nil
}

type createInvitationRequest struct {
	Email      string   `json:"email"`
	Roles      []string `json:"roles"`
	EmployeeID *int64   `json:"employee_id"`
	// Hours は有効期間（0 なら会社の既定）
	Hours int `json:"hours"`
}

func (s *Server) handleCreateInvitation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req createInvitationRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	verr := httpx.UnprocessableEntity("入力内容を確認してください。")
	email, err := invite.NormalizeEmail(req.Email)
	if err != nil {
		verr.WithField("email", err.Error())
	}
	roles := uniqueCodes(req.Roles)
	switch {
	case len(roles) == 0:
		verr.WithField("roles", "役割を 1 つ以上選んでください。")
	case containsString(roles, rbac.RoleCodeAdmin):
		verr.WithField("roles", "管理者の役割は、招待では付けられません（リンクが漏れたときの害が大きいため）。"+
			"参加したあとに「ユーザー」の「編集」で付けてください。")
	}
	hours := req.Hours
	if hours == 0 {
		if hours, err = invite.DefaultHoursSetting(ctx, s.db.Read()); err != nil {
			return err
		}
	}
	if !invite.ValidHours(hours) {
		verr.WithField("hours", "有効期間は「24 時間」「3 日」「7 日」から選んでください。")
	}
	if len(verr.Fields) > 0 {
		return verr
	}

	now := timeutil.Now()
	var created invite.Created
	var empName string
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 利用者の追加と同じ判定: 任された範囲の中の社員だけ（社員にひも付けない招待は、全社を任された人だけ）
		if err := s.manageAllowsEmployee(ctx, req.EmployeeID, "招待"); err != nil {
			return err
		}
		// 利用者の追加と同じ判定: 自分が持っていない権限を含む役割は付けられない
		if err := refuseGrantBeyond(ctx, tx, p, roles); err != nil {
			return err
		}
		if err := rolesExist(ctx, tx, roles); err != nil {
			return err
		}
		if req.EmployeeID != nil {
			emp, err := lookupEmployee(ctx, tx, *req.EmployeeID)
			if err != nil {
				return err
			}
			empName = emp.Name
			if has, err := employeeHasUser(ctx, tx, *req.EmployeeID); err != nil {
				return err
			} else if has {
				return httpx.UnprocessableEntity("この社員には、すでにユーザーがあります。").
					WithField("employee_id", "この社員には、すでにユーザーがあります。ほかの社員を選ぶか、社員とひも付けずに招待してください。")
			}
			if open, err := invite.HasOpenForEmployee(ctx, tx, *req.EmployeeID, now); err != nil {
				return err
			} else if open {
				return httpx.UnprocessableEntity("この社員には、まだ使われていない招待があります。").
					WithField("employee_id", "この社員への招待がまだ使われずに残っています。作り直すときは、先に一覧からその招待を取り消してください。")
			}
		}
		var err error
		created, err = invite.Create(ctx, tx, invite.New{Email: email, Roles: roles, EmployeeID: req.EmployeeID, Hours: hours, CreatedBy: p.UserID}, now)
		if err != nil {
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionCreate
		e.TargetType = "user_invitation"
		e.TargetID = &created.ID
		e.Summary = fmt.Sprintf("招待のリンクを作りました（宛先: %s・有効期間: %s）", email, invite.HoursLabel(hours))
		// 合言葉（とそのハッシュ）は記録しない
		detail := map[string]any{"email": email, "roles": roles, "expires_at": created.ExpiresAt, "valid_hours": hours}
		if req.EmployeeID != nil {
			detail["employee_id"] = *req.EmployeeID
			detail["employee_name"] = empName
		}
		e.Detail = detail
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	out := map[string]any{
		"id":         created.ID,
		"code":       created.Token,
		"path":       joinPath + "?code=" + created.Token,
		"expires_at": created.ExpiresAt,
		"message":    "招待のリンクを作りました。リンクをコピーして、本人へ渡してください（この画面からは送りません）。",
	}
	// 社内 LAN のアドレス（親機のこのパソコンで開いている管理者が、ほかのパソコン向けのリンクを渡せるように）
	lan := []string{}
	if s.cfg.Network.Expose == config.ExposeLAN {
		if urls, err := netguard.ConnectionURLs(s.cfg.Network.Port); err == nil {
			if s.lanTLSActive() {
				urls = withHTTPS(urls)
			}
			for _, u := range urls {
				lan = append(lan, u.URL)
			}
		}
	}
	out["lan_urls"] = lan
	out["lan_exposed"] = s.cfg.Network.Expose == config.ExposeLAN
	httpx.WriteJSON(w, http.StatusCreated, out)
	return nil
}

func (s *Server) handleRevokeInvitation(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	notFound := httpx.NotFound("招待")
	inv, err := invite.Get(ctx, s.db.Read(), id)
	if errors.Is(err, invite.ErrNotFound) {
		return notFound
	}
	if err != nil {
		return err
	}
	set, err := s.manageSet(ctx)
	if err != nil {
		return err
	}
	var dept *int64
	if inv.EmployeeID != nil {
		if emp, err := lookupEmployee(ctx, s.db.Read(), *inv.EmployeeID); err == nil {
			dept = emp.DepartmentID
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	// 範囲の外の招待は、無い招待と同じ答え（有るかどうかを知らせない）
	if !invitationInScope(set, inv, dept) {
		return notFound
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := invite.Revoke(ctx, tx, id, p.UserID, timeutil.Now()); err != nil {
			switch {
			case errors.Is(err, invite.ErrUsed):
				return &httpx.APIError{Status: http.StatusConflict, Code: "invitation_used",
					Message: "この招待は、すでに使われています（取り消せません）。",
					Remedy:  "参加した人の利用を止めるときは、「ユーザー」でその人の「編集」を開き、利用を無効にしてください。"}
			case errors.Is(err, invite.ErrRevoked):
				return &httpx.APIError{Status: http.StatusConflict, Code: "invitation_revoked",
					Message: "この招待は、すでに取り消されています。", Remedy: "画面を読み込み直してください。"}
			}
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionDelete
		e.TargetType = "user_invitation"
		e.TargetID = &id
		e.Summary = fmt.Sprintf("招待のリンクを取り消しました（宛先: %s）", inv.Email)
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": "招待のリンクを取り消しました。このリンクでは、もう参加できません。"})
	return nil
}

type invitationSettingsRequest struct {
	DefaultHours int `json:"default_hours"`
}

func (s *Server) handleSaveInvitationSettings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	var req invitationSettingsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	set, err := s.manageSet(ctx)
	if err != nil {
		return err
	}
	if !set.All {
		return httpx.Forbidden("招待のリンクの有効期間の既定を変えられるのは、全社のユーザーの管理を任された人だけです。")
	}
	if !invite.ValidHours(req.DefaultHours) {
		return httpx.UnprocessableEntity("有効期間は「24 時間」「3 日」「7 日」から選んでください。").
			WithField("default_hours", "有効期間は「24 時間」「3 日」「7 日」から選んでください。")
	}
	before, err := invite.DefaultHoursSetting(ctx, s.db.Read())
	if err != nil {
		return err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := invite.SaveDefaultHours(ctx, tx, req.DefaultHours, p.UserID, timeutil.Now()); err != nil {
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionSettingUpdate
		e.TargetType = "app_setting"
		e.Summary = fmt.Sprintf("招待のリンクの有効期間の既定を「%s」から「%s」に変えました",
			invite.HoursLabel(before), invite.HoursLabel(req.DefaultHours))
		e.Detail = map[string]any{"before": before, "after": req.DefaultHours}
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"default_hours": req.DefaultHours, "message": "有効期間の既定を保存しました。"})
	return nil
}

// uniqueCodes は、役割のコードの並びから空白と重なりを取る（並び順は保つ）。
func uniqueCodes(in []string) []string {
	out := []string{}
	for _, c := range in {
		c = strings.TrimSpace(c)
		if c != "" && !containsString(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// rolesExist は、役割がどれも（消していない役割として）あるかを確かめる。
func rolesExist(ctx context.Context, q store.Queryer, roles []string) error {
	for _, code := range roles {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM role WHERE code = ? AND deleted_at IS NULL`, code).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return httpx.UnprocessableEntity(fmt.Sprintf("役割「%s」は存在しません。", code)).
				WithField("roles", "一覧から選び直してください。")
		}
	}
	return nil
}

// employeeHasUser は、その社員にひも付く（削除していない）利用者がいるか。
func employeeHasUser(ctx context.Context, q store.Queryer, employeeID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_user WHERE employee_id = ? AND deleted_at IS NULL`, employeeID).Scan(&n)
	return n > 0, err
}

// ---------------------------------------------------------------------------
// 招待のリンクを開いた人の口（ログインなし）
// ---------------------------------------------------------------------------

type joinPreviewRequest struct {
	Code string `json:"code"`
}

type joinRequest struct {
	Code        string `json:"code"`
	LoginID     string `json:"login_id"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

// joinTooMany は、試した回数が多すぎる送信元への答え。
func joinTooMany(w http.ResponseWriter) *httpx.APIError {
	w.Header().Set("Retry-After", fmt.Sprintf("%d", int(joinFailureWindow/time.Second)))
	return &httpx.APIError{Status: http.StatusTooManyRequests, Code: "join_too_many",
		Message: "招待のリンクを試した回数が多すぎます（同じ接続元から、正しくないリンクが続きました）。",
		Remedy:  "10 分ほど待ってから、受け取ったリンクをそのまま開き直してください。"}
}

// joinNotFound は、合言葉の違う・無い招待への答え（リンクが途中で切れたことが多い）。
func joinNotFound() *httpx.APIError {
	return &httpx.APIError{Status: http.StatusNotFound, Code: "join_not_found",
		Message: "この招待のリンクは使えません。",
		Remedy:  "受け取ったリンクが途中で切れていないか確かめて、リンクをそのまま開き直してください。直らないときは、招待した人に新しいリンクを作ってもらってください。"}
}

// joinUnusable は、期限切れ・使用済み・取り消し・招待した人の権限が変わった招待への答え。
func joinUnusable(err error) *httpx.APIError {
	e := &httpx.APIError{Status: http.StatusGone}
	switch {
	case errors.Is(err, invite.ErrExpired):
		e.Code, e.Message = "join_expired", "この招待のリンクは、期限が切れています。"
		e.Remedy = "招待した人に、新しいリンクを作ってもらってください。"
	case errors.Is(err, invite.ErrUsed):
		e.Code, e.Message = "join_used", "この招待のリンクは、すでに使われています。"
		e.Remedy = "参加が済んでいるときは、ログインの画面から、決めたログイン ID とパスワードでログインしてください。"
	case errors.Is(err, invite.ErrRevoked):
		e.Code, e.Message = "join_revoked", "この招待のリンクは、取り消されています。"
		e.Remedy = "招待した人に確かめてください。"
	default:
		e.Status, e.Code, e.Message = http.StatusConflict, "join_invalid", "この招待のリンクは、使えなくなりました。"
		e.Remedy = "招待した人に、新しいリンクを作ってもらってください。"
	}
	return e
}

// findInvitationForJoin は、送信元の試した回数を確かめてから、合言葉で招待を引く（無い・形の違う合言葉は失敗として数える）。
func (s *Server) findInvitationForJoin(w http.ResponseWriter, r *http.Request, code string) (invite.Invitation, error) {
	client := limitKey(netguard.RemoteIP(r))
	inv, err := invite.FindByToken(r.Context(), s.db.Read(), strings.TrimSpace(code))
	if errors.Is(err, invite.ErrNotFound) {
		// 全体の上限は、通らなかった要求にだけ当てる（多くの送信元からの総当たりで、正しいリンクの参加を止められないように）
		if !s.joinLimit.allowTotal() {
			s.joinLimit.fail(client)
			s.refusals.note("join.too_many_total")
			return invite.Invitation{}, joinTooMany(w)
		}
		s.joinLimit.fail(client)
		s.refusals.note("join.not_found")
		return invite.Invitation{}, joinNotFound()
	}
	if err != nil {
		return invite.Invitation{}, err
	}
	return inv, nil
}

// joinAllowedClient は、送信元が失敗を重ねていないか（重ねた送信元は、正しいリンクでも少しのあいだ断る）。
func (s *Server) joinAllowedClient(w http.ResponseWriter, r *http.Request) error {
	if !s.joinLimit.allowClient(limitKey(netguard.RemoteIP(r))) {
		s.refusals.note("join.too_many")
		return joinTooMany(w)
	}
	return nil
}

// invitationGrant は、参加のときに作る利用者の中身（招待した人が、いまも作ってよいと確かめたもの）。
type invitationGrant struct {
	Inviter  *rbac.Principal
	Roles    []string
	Employee *employeeLink
}

// checkInvitationGrant は、招待した人が、いまもこの招待の利用者を作ってよいかを確かめる（招待を作ったときと同じ判定）。
//   - 招待した人が、使える利用者のままで、利用者を作る権限を持つ
//   - 役割: 管理者の役割を含まず、招待した人が持っていない権限を含まず、どれも消していない
//   - 社員: 生きていて、まだ利用者が無く、招待した人の任された範囲の中（社員にひも付けない招待は、全社を任された人の招待だけ）
//
// どれかが崩れていれば joinUnusable（中身は知らせない）。
func (s *Server) checkInvitationGrant(ctx context.Context, q store.Queryer, inv invite.Invitation) (invitationGrant, error) {
	invalid := joinUnusable(nil)
	var active int
	err := q.QueryRowContext(ctx, `SELECT is_active FROM app_user WHERE id = ? AND deleted_at IS NULL`, inv.CreatedBy).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && active != 1) {
		return invitationGrant{}, invalid
	}
	if err != nil {
		return invitationGrant{}, err
	}
	inviter, err := rbac.LoadPrincipal(ctx, q, inv.CreatedBy)
	if errors.Is(err, store.ErrNotFound) {
		return invitationGrant{}, invalid
	}
	if err != nil {
		return invitationGrant{}, err
	}
	if !inviter.Has(rbac.PermUserCreate) || len(inv.Roles) == 0 || containsString(inv.Roles, rbac.RoleCodeAdmin) {
		return invitationGrant{}, invalid
	}
	if err := refuseGrantBeyond(ctx, q, inviter, inv.Roles); err != nil {
		return invitationGrant{}, invalid
	}
	if err := rolesExist(ctx, q, inv.Roles); err != nil {
		return invitationGrant{}, invalid
	}
	scope, err := rbac.LoadManageScope(ctx, q, inviter)
	if err != nil {
		return invitationGrant{}, err
	}
	set, err := scope.Resolve(ctx, q, inviter)
	if err != nil {
		return invitationGrant{}, err
	}
	g := invitationGrant{Inviter: inviter, Roles: inv.Roles}
	if inv.EmployeeID == nil {
		if !set.All {
			return invitationGrant{}, invalid
		}
		return g, nil
	}
	emp, err := lookupEmployee(ctx, q, *inv.EmployeeID)
	if errors.Is(err, store.ErrNotFound) {
		return invitationGrant{}, invalid
	}
	if err != nil {
		return invitationGrant{}, err
	}
	if !set.AllowsDepartment(emp.DepartmentID) {
		return invitationGrant{}, invalid
	}
	if has, err := employeeHasUser(ctx, q, *inv.EmployeeID); err != nil {
		return invitationGrant{}, err
	} else if has {
		return invitationGrant{}, invalid
	}
	g.Employee = &emp
	return g, nil
}

// handleJoinPreview は、招待のリンクを開いた人に、どの会社へ・どの役割で参加するかを見せる（利用者はまだ作らない）。
func (s *Server) handleJoinPreview(w http.ResponseWriter, r *http.Request) error {
	// 会社のデータの全消去を予約しているあいだは、参加を受け付けない（ログインの前の口のため、wrap の止めが効かない）
	if s.eraseScheduled.Load() {
		return eraseScheduledError()
	}
	if err := s.joinAllowedClient(w, r); err != nil {
		return err
	}
	var req joinPreviewRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	inv, err := s.findInvitationForJoin(w, r, req.Code)
	if err != nil {
		return err
	}
	if err := inv.Usable(timeutil.Now()); err != nil {
		return joinUnusable(err)
	}
	g, err := s.checkInvitationGrant(ctx, s.db.Read(), inv)
	if err != nil {
		return err
	}
	names, err := roleNames(ctx, s.db.Read())
	if err != nil {
		return err
	}
	company, err := s.companyName(ctx)
	if err != nil {
		return err
	}
	out := map[string]any{
		"company_name": company,
		"role_names":   namesOf(g.Roles, names),
		"expires_at":   inv.ExpiresAt,
		// 決まり（画面の案内に使う。既存の利用者の追加と同じ）
		"login_id_min": 3,
		"password_min": auth.MinPasswordLength,
	}
	if g.Employee != nil {
		out["employee_name"] = g.Employee.Name
		out["department_name"] = g.Employee.DepartmentName
		out["display_name"] = g.Employee.Name
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// handleJoin は、招待のリンクを開いた人を、この会社の利用者として作る（会社は作らない）。
func (s *Server) handleJoin(w http.ResponseWriter, r *http.Request) error {
	if s.eraseScheduled.Load() {
		return eraseScheduledError()
	}
	if err := s.joinAllowedClient(w, r); err != nil {
		return err
	}
	var req joinRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	ctx := r.Context()

	// ログインの前の口のため、バックアップから戻す準備のあいだの登録・変更の止め（ログインのあとの口は wrap が行う）を、ここで当てる
	if st := s.restoreStop.Load(); st != nil {
		return &httpx.APIError{Status: http.StatusServiceUnavailable, Code: "restore_pending",
			Message: "バックアップから戻す準備をしているため、登録・変更を止めています。",
			Remedy:  "戻し終えてから、もう一度リンクを開いてください。"}
	}

	inv, err := s.findInvitationForJoin(w, r, req.Code)
	if err != nil {
		return err
	}
	now := timeutil.Now()
	if err := inv.Usable(now); err != nil {
		return joinUnusable(err)
	}

	loginID := strings.TrimSpace(req.LoginID)
	displayName := strings.TrimSpace(req.DisplayName)
	verr := httpx.UnprocessableEntity("入力内容を確認してください。")
	checkNewUserInput(verr, loginID, displayName, req.Password)
	if len(verr.Fields) > 0 {
		return verr
	}
	if _, err := s.checkInvitationGrant(ctx, s.db.Read(), inv); err != nil {
		return err
	}
	// 使われているログイン ID は、パスワードのハッシュ（重い計算）の前に断る。続けて試すと、送信元ごとの上限に数える
	// （正しいリンクを持つ人が、ログイン ID を次々に試して、親機の力を使い切らないように）
	var taken int
	if err := s.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM app_user WHERE login_id = ? AND deleted_at IS NULL`, loginID).Scan(&taken); err != nil {
		return err
	}
	if taken > 0 {
		s.joinLimit.fail(limitKey(netguard.RemoteIP(r)))
		return httpx.UnprocessableEntity("このログインIDはすでに使われています。").
			WithField("login_id", "このログインIDはすでに使われています。ほかのログインIDにしてください。")
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		return err
	}

	var newID int64
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		// 取引の中で、もう一度確かめる（同じ社員の利用者が、そのあいだに作られていないか・招待した人の権限）
		g, err := s.checkInvitationGrant(ctx, tx, inv)
		if err != nil {
			return err
		}
		// 自分でパスワードを決めたので、最初のログインで決め直させない
		newID, err = insertNewUser(ctx, tx, newUserRow{
			LoginID: loginID, DisplayName: displayName, EmployeeID: inv.EmployeeID,
			PasswordHash: hash, MustChangePassword: false, Roles: g.Roles,
			CreatedBy: g.Inviter.UserID, CreatedByLogin: g.Inviter.LoginID,
		}, timeutil.Format(now))
		if err != nil {
			return err
		}
		// 1 回だけ: 使った印を、利用者を作るのと同じ取引で立てる（同時に 2 人が同じリンクで参加しても、作られるのは 1 人）
		if err := invite.MarkUsed(ctx, tx, inv.ID, newID, now); err != nil {
			return joinUnusable(err)
		}
		e := auditEntryBase(r)
		e.ActorUserID = &newID
		e.ActorLoginID = loginID
		e.Action = audit.ActionCreate
		e.TargetType = "app_user"
		e.TargetID = &newID
		e.Summary = fmt.Sprintf("招待のリンクから「%s」（%s）が参加しました（招待した人: %s）", displayName, loginID, g.Inviter.LoginID)
		// 合言葉（とそのハッシュ）・パスワードは記録しない
		detail := map[string]any{"invitation_id": inv.ID, "invited_by": g.Inviter.UserID, "invited_by_login": g.Inviter.LoginID, "roles": g.Roles}
		if inv.EmployeeID != nil {
			detail["employee_id"] = *inv.EmployeeID
		}
		e.Detail = detail
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"login_id": loginID,
		"message":  "参加しました。決めたログイン ID とパスワードでログインしてください。",
	})
	return nil
}
