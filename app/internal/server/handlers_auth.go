package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/audit"
	"gyomu/app/internal/auth"
	"gyomu/app/internal/config"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/mail"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/netguard"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 製品名（ブランド）
// ---------------------------------------------------------------------------

// handleBranding は画面に表示する製品名などを返す。
//
// 業務データを一切含まないため、ログイン前でも取得できる。
// HTML へ製品名を焼き込まず、常にここから読むことで
// 設定変更だけで改名できるようにしている。
func (s *Server) handleBranding(w http.ResponseWriter, r *http.Request) error {
	b := s.cfg.Brand
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"display_name": b.DisplayName,
		"short_name":   b.ShortName,
		"tagline":      b.Tagline,
		"copyright":    b.Copyright,
		"support_url":  b.SupportURL,
		"theme_color":  b.ThemeColor,
		// ログインの前に見せる版に、コミットの印は入れない
		"version": publicVersion(s.version),
	})
	return nil
}

// ---------------------------------------------------------------------------
// 起動時の状態
// ---------------------------------------------------------------------------

// handleBootstrap は画面の初期化に必要な情報をまとめて返す。
//
// 未ログインでも呼べるが、ログインしている場合だけ利用者情報を含める。
func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	setupDone, err := s.setupCompleted(ctx)
	if err != nil {
		return err
	}

	// CSRF トークンを確実に発行する（画面はこれを読んでヘッダへ載せる）
	httpx.EnsureCSRFCookie(w, r)

	out := map[string]any{
		"setup_completed": setupDone,
		"authenticated":   false,
		"branding": map[string]any{
			"display_name": s.cfg.Brand.DisplayName,
			"short_name":   s.cfg.Brand.ShortName,
			"theme_color":  s.cfg.Brand.ThemeColor,
			"tagline":      s.cfg.Brand.Tagline,
		},
		"version": publicVersion(s.version),
	}
	// 親機の時計（画面は、パソコンの時計ではなく親機の時計から「今日」を決め、ずれていれば知らせる）
	for k, v := range serverClock() {
		out[k] = v
	}
	// 会社のデータの全消去を予約しているあいだ（ほかの操作は断る。画面は案内だけを出す。handlers_erase.go）
	if s.eraseScheduled.Load() {
		out["erase_scheduled"] = true
	}
	// 開発・検証のテスト用の時計で動いているとき（gyomu -test-clock。本番では出ない）。画面の上に案内を出す
	if timeutil.TestClockActive() {
		out["test_clock"] = true
		out["test_clock_now"] = timeutil.NowString()
	}

	if !setupDone {
		httpx.WriteJSON(w, http.StatusOK, out)
		return nil
	}

	principal, sess, _, err := s.authenticateSession(r)
	if err != nil {
		// 未ログインは正常な状態。エラーにしない。
		httpx.WriteJSON(w, http.StatusOK, out)
		return nil
	}

	// パスワードの変更を求められている間は、パスワードの変更の画面だけを出す（ほかの API もサーバーが断る）。
	// 権限・使う機能・件数は返さない
	if sess.MustChangePassword {
		user := userSummary(principal)
		user["must_change_password"] = true
		out["authenticated"] = true
		out["user"] = user
		out["must_change_password"] = true
		out["permissions"] = map[string]string{}
		out["enabled_modules"] = []string{}
		out["unread_notifications"] = 0
		out["pending_approvals"] = 0
		httpx.WriteJSON(w, http.StatusOK, out)
		return nil
	}

	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return err
	}
	enabledList := make([]string, 0, len(enabled))
	for id := range enabled {
		enabledList = append(enabledList, id)
	}

	// 未読の件数は、いまの権限で見られるお知らせだけで数える（お知らせの一覧と同じ決まり）
	unread := 0
	if nf, err := s.notificationFilter(ctx, principal); err == nil {
		unread, _ = notify.UnreadCountVisible(ctx, s.db.Read(), principal.UserID, nf)
	}
	pending, _ := s.approval.PendingCount(ctx, principal.UserID)
	// 未読の社内メール（機能を使っていて、見る権限がある人だけ。お知らせの数とは別に出す）
	if enabled[modules.Mail] && principal.Has(rbac.PermMailRead) {
		if n, err := mail.UnreadCount(ctx, s.db.Read(), principal.UserID); err == nil {
			out["unread_mail"] = n
		}
	}

	out["authenticated"] = true
	out["user"] = userSummary(principal)
	out["permissions"] = principal.Permissions()
	// 権限・会社で使う機能の印（API の応答の X-Gyomu-Access と同じ。変わったら画面が読み直す）
	if stamp, err := s.accessStamp(ctx, principal); err == nil {
		out["access_stamp"] = stamp
	}
	out["enabled_modules"] = enabledList
	out["unread_notifications"] = unread
	out["pending_approvals"] = pending
	// 上のメニューの大分類の並び（本人が並べ替えた順。空なら決まった順）
	out["nav_order"] = s.navOrderOf(ctx, principal.UserID)
	// バックアップから戻す準備をしているあいだ（登録・変更を止めている。restore_stop.go）。画面の上に案内を出す
	if st := s.restoreStop.Load(); st != nil {
		out["restore_pending"] = st
	}

	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

// companyTimeZone は、記録と表示に使う時間帯。勤怠・休暇・祝日・36 協定の決まりが日本の法令と日本時間を前提に
// しているため、日本時間に固定する（会社情報の「タイムゾーン」は表示だけ）。
const companyTimeZone = "Asia/Tokyo"

// serverClock は、画面へ渡す親機の時計（いまの時刻・今日の日付・時間帯）。
// server_time はミリ秒まで（画面が通信にかかった時間を差し引いて、パソコンの時計とのずれを求める）。
func serverClock() map[string]any {
	now := timeutil.Now()
	return map[string]any{
		"server_time":  now.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
		"server_today": timeutil.DateIn(now, timeutil.JST),
		"time_zone":    companyTimeZone,
	}
}

func userSummary(p *rbac.Principal) map[string]any {
	return map[string]any{
		"id":            p.UserID,
		"login_id":      p.LoginID,
		"display_name":  p.DisplayName,
		"employee_id":   p.EmployeeID,
		"department_id": p.DepartmentID,
		"roles":         p.Roles,
		"is_admin":      p.IsAdmin(),
	}
}

// ---------------------------------------------------------------------------
// 初回セットアップ
// ---------------------------------------------------------------------------

type setupRequest struct {
	CompanyName    string `json:"company_name"`
	Representative string `json:"representative"`
	Phone          string `json:"phone"`
	AdminLoginID   string `json:"admin_login_id"`
	AdminName      string `json:"admin_name"`
	AdminPassword  string `json:"admin_password"`
}

// handleSetup は初回の会社情報と管理者を登録する。
//
// 既定の管理者アカウントをあらかじめ作らないのは、
// 初期パスワードが製品に埋め込まれることを避けるため
// 。
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	// 初期設定（会社情報と最初の管理者の登録）は、アプリを入れたパソコン（親機）からだけ受け付ける
	// （同じ LAN のほかの人に、最初の管理者を先取りされないように。業務データの保存場所の設定と同じ。転送のヘッダーは見ない）
	if fromLocal, localName := loopbackRequest(r); !fromLocal || !localName {
		return &httpx.APIError{
			Status: http.StatusForbidden, Code: "local_only",
			Message: "初期設定（会社情報と最初の管理者の登録）は、アプリを入れたパソコン（親機）からだけできます。",
			Remedy:  "親機のブラウザで http://localhost を開いてください。",
		}
	}

	done, err := s.setupCompleted(ctx)
	if err != nil {
		return err
	}
	if done {
		return httpx.Forbidden("初期設定はすでに完了しています。ログイン画面からお進みください。")
	}

	var req setupRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if _, err := CompleteSetup(ctx, s.db, s.cfg.CompanyDefaults.Timezone, SetupInput{
		CompanyName: req.CompanyName, Representative: req.Representative, Phone: req.Phone,
		AdminLoginID: req.AdminLoginID, AdminName: req.AdminName, AdminPassword: req.AdminPassword,
	}, SetupMeta{IP: netguard.RemoteIP(r), UserAgent: r.UserAgent(), RequestID: httpx.RequestIDFrom(ctx)}); err != nil {
		return err
	}

	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"ok":      true,
		"message": "初期設定が完了しました。登録したログインIDとパスワードでログインしてください。",
	})
	return nil
}

// SetupInput は、初回の会社情報と管理者（画面の初期設定で使う）。
type SetupInput struct {
	CompanyName    string
	Representative string
	Phone          string
	AdminLoginID   string
	AdminName      string
	AdminPassword  string
	// MustChangePassword が true なら、管理者は最初のログインでパスワードを決め直す
	MustChangePassword bool
}

// SetupMeta は、操作履歴に残す接続の情報。
type SetupMeta struct {
	IP, UserAgent, RequestID string
}

// CompleteSetup は初回の会社情報と管理者を登録し、管理者のユーザー ID を返す。
//
// 入力の誤りは項目つきの 422、すでに済んでいれば 403（どちらも *httpx.APIError）を返す。
func CompleteSetup(ctx context.Context, db *store.DB, timezone string, in SetupInput, meta SetupMeta) (int64, error) {
	in.CompanyName = strings.TrimSpace(in.CompanyName)
	in.AdminLoginID = strings.TrimSpace(in.AdminLoginID)
	in.AdminName = strings.TrimSpace(in.AdminName)

	verr := httpx.UnprocessableEntity("入力内容を確認してください。")
	if in.CompanyName == "" {
		verr.WithField("company_name", "会社名を入力してください。")
	}
	if in.AdminLoginID == "" {
		verr.WithField("admin_login_id", "管理者のログインIDを入力してください。")
	} else if len(in.AdminLoginID) < 3 {
		verr.WithField("admin_login_id", "ログインIDは3文字以上にしてください。")
	} else if strings.ContainsAny(in.AdminLoginID, " \t\n") {
		verr.WithField("admin_login_id", "ログインIDに空白は使えません。")
	}
	if in.AdminName == "" {
		verr.WithField("admin_name", "管理者の氏名を入力してください。")
	}
	if err := auth.ValidatePasswordPolicy(in.AdminPassword); err != nil {
		verr.WithField("admin_password", err.Error())
	}
	if len(verr.Fields) > 0 {
		return 0, verr
	}

	hash, err := auth.HashPassword(in.AdminPassword)
	if err != nil {
		return 0, err
	}
	now := timeutil.NowString()

	var userID int64
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		// トランザクション内で再確認する（同時に 2 回送られた場合の対策）
		var flag string
		if err := tx.QueryRowContext(ctx,
			`SELECT value FROM app_setting WHERE key = 'setup.completed'`).Scan(&flag); err != nil {
			return err
		}
		if flag == "true" {
			return httpx.Forbidden("初期設定はすでに完了しています。")
		}

		if _, err := tx.ExecContext(ctx, `
            INSERT INTO company (id, name, representative, phone, timezone, created_at, updated_at)
            VALUES (1, ?, ?, ?, ?, ?, ?)`,
			in.CompanyName, in.Representative, in.Phone,
			timezone, now, now); err != nil {
			return fmt.Errorf("会社情報を登録できません: %w", err)
		}

		res, err := tx.ExecContext(ctx, `
            INSERT INTO app_user (login_id, display_name, password_hash, password_changed_at, created_at, updated_at)
            VALUES (?, ?, ?, ?, ?, ?)`,
			in.AdminLoginID, in.AdminName, hash, now, now, now)
		if err != nil {
			return fmt.Errorf("管理者を登録できません: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		userID = id
		if in.MustChangePassword {
			if _, err := tx.ExecContext(ctx,
				`UPDATE app_user SET must_change_password = 1 WHERE id = ?`, userID); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, `
            INSERT INTO user_role (user_id, role_id)
            SELECT ?, id FROM role WHERE code = ?`, userID, rbac.RoleCodeAdmin); err != nil {
			return fmt.Errorf("管理者の役割を割り当てられません: %w", err)
		}

		if _, err := tx.ExecContext(ctx,
			`UPDATE app_setting SET value = 'true', updated_at = ? WHERE key = 'setup.completed'`,
			now); err != nil {
			return err
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID:  &userID,
			ActorLoginID: in.AdminLoginID,
			Action:       audit.ActionSetupComplete,
			TargetType:   "company",
			Summary:      fmt.Sprintf("初期設定を完了しました（会社名: %s）", in.CompanyName),
			IP:           meta.IP,
			UserAgent:    meta.UserAgent,
			RequestID:    meta.RequestID,
		})
	})
	if err != nil {
		return 0, err
	}
	return userID, nil
}

// ---------------------------------------------------------------------------
// ログイン / ログアウト
// ---------------------------------------------------------------------------

type loginRequest struct {
	LoginID  string `json:"login_id"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	var req loginRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	req.LoginID = strings.TrimSpace(req.LoginID)

	if req.LoginID == "" || req.Password == "" {
		return httpx.BadRequest(
			"ログインIDとパスワードを入力してください。",
			"どちらも入力してから「ログイン」を押してください。")
	}

	ip := netguard.RemoteIP(r)
	// 短い時間に集まりすぎた試みは、少しのあいだ断る（アカウントはロックしない）
	if ok, retry := s.authn.Limiter().Allow(ip); !ok {
		s.authn.RecordFailure(ctx, req.LoginID, ip, auth.FailRateLimited)
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(retry)))
		return &httpx.APIError{
			Status:  http.StatusTooManyRequests,
			Code:    "too_many_attempts",
			Message: "ログインの試みが短い時間に集まりすぎました。少し待ってからお試しください。",
			Remedy:  fmt.Sprintf("約 %d 秒後にもう一度お試しください。", retryAfterSeconds(retry)),
		}
	}
	res, err := s.authn.Login(ctx, req.LoginID, req.Password, ip, r.UserAgent())
	if err != nil {
		// 失敗は認証の記録（auth_failure）に数えてある。業務の操作履歴には残さない
		s.authn.Limiter().Fail(ip)
		s.warnAdminsOfLoginFailures(ctx, req.LoginID, ip, err)

		var locked *auth.ErrLocked
		switch {
		case errors.As(err, &locked):
			return &httpx.APIError{
				Status:  http.StatusTooManyRequests,
				Code:    "locked",
				Message: err.Error(),
				Remedy:  "時間をおいてからお試しください。お急ぎの場合は管理者にロック解除を依頼してください。",
			}
		case errors.Is(err, auth.ErrUserInactive):
			return &httpx.APIError{
				Status:  http.StatusForbidden,
				Code:    "user_inactive",
				Message: "このユーザーは現在利用できません。",
				Remedy:  "管理者にお問い合わせください。",
			}
		case errors.Is(err, auth.ErrInvalidCredentials):
			return &httpx.APIError{
				Status:  http.StatusUnauthorized,
				Code:    "invalid_credentials",
				Message: "ログインIDまたはパスワードが違います。",
				Remedy:  "大文字と小文字、入力モードをご確認ください。何度も失敗すると一時的にロックされます。",
			}
		}
		return err
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    res.Token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		// HTTP 運用のときは Secure は付けない（LAN の HTTPS で開かれたときは付ける）。
		Secure: httpx.SecureCookies(r),
	})
	httpx.EnsureCSRFCookie(w, r)

	audit.Record(ctx, s.db.Write(), audit.Entry{
		ActorUserID:  &res.UserID,
		ActorLoginID: res.LoginID,
		Action:       audit.ActionLoginSuccess,
		TargetType:   "app_user",
		TargetID:     &res.UserID,
		Summary:      fmt.Sprintf("%s がログインしました", res.DisplayName),
		IP:           ip,
		UserAgent:    r.UserAgent(),
		RequestID:    httpx.RequestIDFrom(ctx),
	})

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"must_change_password": res.MustChangePassword,
		"user": map[string]any{
			"id":           res.UserID,
			"login_id":     res.LoginID,
			"display_name": res.DisplayName,
		},
	})
	return nil
}

// retryAfterSeconds は、待ってもらう秒数（1 秒未満でも 1 秒、上限は 60 秒）。
func retryAfterSeconds(d time.Duration) int {
	sec := int(d.Seconds())
	if sec < 1 {
		sec = 1
	}
	if sec > 60 {
		sec = 60
	}
	return sec
}

// warnAdminsOfLoginFailures は、ログインの失敗が続いたときに管理者へ知らせる。
//
//   - アカウントがロックされたとき（本人が困っている・だれかが試している）
//   - 同じ接続元から、短い時間に多くの失敗があったとき
//
// 知らせは、同じ内容がまだ読まれていなければ作らない（お知らせを積み重ねない）。
// 登録の無いログイン ID は、そのまま画面に出さない（接続元が決めた文字列のため）。
func (s *Server) warnAdminsOfLoginFailures(ctx context.Context, loginID, ip string, cause error) {
	var locked *auth.ErrLocked
	if errors.As(cause, &locked) {
		who := "（登録の無いログインID）"
		var name string
		if err := s.db.Read().QueryRowContext(ctx,
			`SELECT display_name || '（' || login_id || '）' FROM app_user WHERE login_id = ? AND deleted_at IS NULL`,
			loginID).Scan(&name); err == nil {
			who = name
		}
		_, _ = notify.CreateUnlessUnread(ctx, s.db.Write(), notify.New{
			Kind:     notify.KindSystem,
			Severity: notify.SeverityWarn,
			Title:    "ログインの失敗が続き、一時的にロックされました",
			Body: fmt.Sprintf("%s のログインが、繰り返しの失敗で一時的にロックされました（接続元 %s）。"+
				"本人のお困りごとなら、ユーザーの画面からロックを解除してください。心当たりが無ければ、ログインの失敗の記録をご確認ください。",
				who, auth.SourceNet(ip)),
			LinkPath:  "/settings/security",
			RoleCodes: []string{rbac.RoleCodeAdmin},
		}, time.Hour)
		return
	}
	// 同じ接続元からの山（10 分で 20 回以上）
	count, accounts, err := s.authn.SourceBurst(ctx, ip, timeutil.Now().Add(-10*time.Minute))
	if err != nil || count < 20 {
		return
	}
	_, _ = notify.CreateUnlessUnread(ctx, s.db.Write(), notify.New{
		Kind:     notify.KindSystem,
		Severity: notify.SeverityWarn,
		Title:    "同じ接続元から、ログインの失敗が続いています",
		Body: fmt.Sprintf("接続元 %s から、10 分のあいだに %d 回（%d 件のログインID）の失敗がありました。"+
			"社外から使える環境では、接続元の制限もご検討ください。", auth.SourceNet(ip), count, accounts),
		LinkPath:  "/settings/security",
		RoleCodes: []string{rbac.RoleCodeAdmin},
	}, time.Hour)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		if info, err := s.authn.Sessions().Lookup(ctx, cookie.Value); err == nil {
			audit.Record(ctx, s.db.Write(), audit.Entry{
				ActorUserID:  &info.UserID,
				ActorLoginID: info.LoginID,
				Action:       audit.ActionLogout,
				TargetType:   "app_user",
				TargetID:     &info.UserID,
				Summary:      "ログアウトしました",
				IP:           netguard.RemoteIP(r),
				RequestID:    httpx.RequestIDFrom(ctx),
			})
		}
		_ = s.authn.Sessions().Revoke(ctx, cookie.Value)
	}

	// Cookie を確実に消す
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/",
		MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: httpx.SecureCookies(r),
	})

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// ---------------------------------------------------------------------------
// 本人の操作
// ---------------------------------------------------------------------------

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) error {
	p := principalFrom(r.Context())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":        userSummary(p),
		"permissions": p.Permissions(),
	})
	return nil
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// handleChangeOwnPassword は本人がパスワードを変更する。
//
// 変更後は自分の全セッションを失効させ、もう一度ログインしてもらう。
// 乗っ取られたセッションを残さないため。
func (s *Server) handleChangeOwnPassword(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	var req changePasswordRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}

	if err := auth.ValidatePasswordPolicy(req.NewPassword); err != nil {
		return httpx.UnprocessableEntity("新しいパスワードが要件を満たしていません。").
			WithField("new_password", err.Error())
	}
	if req.CurrentPassword == req.NewPassword {
		return httpx.UnprocessableEntity("新しいパスワードが現在のものと同じです。").
			WithField("new_password", "現在と異なるパスワードを設定してください。")
	}

	var currentHash string
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT password_hash FROM app_user WHERE id = ? AND deleted_at IS NULL`, p.UserID).
		Scan(&currentHash); err != nil {
		return err
	}
	ok, err := auth.VerifyPassword(currentHash, req.CurrentPassword)
	if err != nil || !ok {
		return httpx.UnprocessableEntity("現在のパスワードが違います。").
			WithField("current_password", "現在お使いのパスワードを入力してください。")
	}

	newHash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		return err
	}
	now := timeutil.NowString()

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
            UPDATE app_user
            SET password_hash = ?, password_changed_at = ?, must_change_password = 0,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE id = ?`, newHash, now, now, p.UserID, p.UserID); err != nil {
			return err
		}
		if err := auth.RevokeAllForUser(ctx, tx, p.UserID); err != nil {
			return err
		}
		e := auditEntryBase(r)
		e.Action = audit.ActionPasswordChange
		e.TargetType = "app_user"
		e.TargetID = &p.UserID
		e.Summary = "自分のパスワードを変更しました"
		return audit.Write(ctx, tx, e)
	})
	if err != nil {
		return err
	}

	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/",
		MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: httpx.SecureCookies(r),
	})

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "パスワードを変更しました。安全のため、もう一度ログインしてください。",
	})
	return nil
}

// ---------------------------------------------------------------------------
// ホーム画面
// ---------------------------------------------------------------------------

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p := principalFrom(ctx)

	// お知らせは、いまの権限で見られる元の記録のものだけ（お知らせの一覧と同じ決まり）
	nf, err := s.notificationFilter(ctx, p)
	if err != nil {
		return err
	}
	unread, err := notify.UnreadCountVisible(ctx, s.db.Read(), p.UserID, nf)
	if err != nil {
		return err
	}
	pending, err := s.approval.PendingCount(ctx, p.UserID)
	if err != nil {
		return err
	}

	// 自分の申請のうち、未決のもの
	myOpen := 0
	_ = s.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*) FROM approval_request
        WHERE requester_user_id = ? AND status IN ('draft','pending','returned')`,
		p.UserID).Scan(&myOpen)

	notifications, _, err := notify.ListVisible(ctx, s.db.Read(), p.UserID, nf, false, notify.SortSpec{}, 5, 0)
	if err != nil {
		return err
	}

	approvals := []approval.Request{}
	if p.Has(rbac.PermApprovalApprove) {
		id := p.UserID
		queue, _, err := s.approval.List(ctx, approval.ListFilter{
			PendingForUserID: &id, AllDepartments: true, Limit: 5,
		})
		if err != nil {
			return err
		}
		if queue != nil {
			approvals = queue
		}
	}

	// 一覧は必ず配列で返す（null を返すと画面側で毎回の判定が必要になる）
	if notifications == nil {
		notifications = []notify.Item{}
	}

	out := map[string]any{
		"unread_notifications": unread,
		"pending_approvals":    pending,
		"my_open_requests":     myOpen,
		"recent_notifications": notifications,
		"approval_queue":       approvals,
	}
	// 自分の対応の「未読の社内メール」（機能を使っていて、見る権限がある人だけ。お知らせの数とは別）
	if on, err := modules.IsEnabled(ctx, s.db.Read(), modules.Mail); err == nil && on && p.Has(rbac.PermMailRead) {
		if n, err := mail.UnreadCount(ctx, s.db.Read(), p.UserID); err == nil {
			out["unread_mail"] = n
		}
	}

	// 管理者にはシステムの状態も見せる（バックアップは会社全体のデータのため、見る権限の範囲が「全社」の人だけ）
	if scope, ok := p.Can(rbac.PermBackupRead); ok && scope == rbac.ScopeAll {
		if list, err := s.backup.List(); err == nil {
			out["backup_count"] = len(list)
			if len(list) > 0 {
				out["last_backup_at"] = list[0].CreatedAt
			}
		}
		out["restore_pending"] = s.backup.HasPendingRestore()
		// 保存先の不具合（書き込めない等）はここで管理者に知らせる
		out["backup_health"] = s.backup.Health()
		// 暗号化の決め・業務データと同じディスク・最後の実行・復元の結果・別の媒体へ取った日
		out["backup_warnings"] = s.backupWarnings(ctx)
	}
	if p.Has(rbac.PermNetworkRead) {
		out["lan_exposed"] = s.cfg.Network.Expose == config.ExposeLAN
	}
	// 販売の「次にやること」（見られる権限・有効なモジュールの分だけ）
	if sum := s.salesDashboard(ctx, p); len(sum) > 0 {
		out["sales"] = sum
	}
	// 勤怠・休暇の要点（打刻の状態は画面が /api/attendance/today で読む）
	if sum := s.peopleDashboard(ctx, p); len(sum) > 0 {
		if enabled, err := modules.EnabledSet(ctx, s.db.Read()); err == nil {
			for k, v := range s.boardAndScheduleDashboard(r, enabled) {
				sum[k] = v
			}
		}
		out["people"] = sum
	} else if enabled, err := modules.EnabledSet(ctx, s.db.Read()); err == nil {
		if bs := s.boardAndScheduleDashboard(r, enabled); len(bs) > 0 {
			out["people"] = bs
		}
	}
	// 案件・在庫・経費・備品・クレーム・期限の要点
	if sum := s.operationsDashboard(ctx, p); len(sum) > 0 {
		out["operations"] = sum
	}
	// 承認する人が未設定の手続きは、ホームでまとめて知らせず、その手続きの画面・操作の近くで知らせる
	// （/api/approval-readiness。承認設定の画面にも、未設定の手続きを出す）

	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}
