package server

// ログインの失敗の記録。
//
//	GET /api/security/login-failures   ログイン ID ごと・接続元ごとの失敗のまとめと、ロックを解いた記録
//
//	決め
//	  - 出すのは、自分が「ユーザーの管理」を任されている範囲の人の分だけ（範囲の外の人は、ここにも出さない）
//	  - 登録の無いログイン ID への試みと、接続元ごとのまとめは、全社を任された人にだけ出す（会社全体のことのため）
//	  - 接続元は、丸めた形（IPv4 /24・IPv6 /48）だけを出す。生の IP も、まとめるための印も出さない

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"gyomu/app/internal/auth"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/timeutil"
)

// manageUserIDs は、自分が扱ってよい利用者の番号を返す（all が true なら全社）。
func (s *Server) manageUserIDs(ctx context.Context) (ids []int64, all bool, err error) {
	set, err := s.manageSet(ctx)
	if err != nil {
		return nil, false, err
	}
	if set.All {
		return nil, true, nil
	}
	cond, args := set.Clause("u.id", "e.department_id")
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT u.id FROM app_user u
        LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE u.deleted_at IS NULL AND `+cond, args...)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	ids = []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, false, err
		}
		ids = append(ids, id)
	}
	return ids, false, rows.Err()
}

// handleLoginFailures は、ログインの失敗の記録を返す。
func (s *Server) handleLoginFailures(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	days := 30
	if v, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && v > 0 {
		days = v
	}
	if maxDays := int(auth.FailureRetention / (24 * time.Hour)); days > maxDays {
		days = maxDays
	}
	since := timeutil.Now().AddDate(0, 0, -days)

	ids, all, err := s.manageUserIDs(ctx)
	if err != nil {
		return err
	}
	var only []int64
	if !all {
		only = ids
	}
	accounts, err := s.authn.ListAccountFailures(ctx, since, only, all, 50)
	if err != nil {
		return err
	}
	unlocks, err := s.authn.ListUnlocks(ctx, only, 50)
	if err != nil {
		return err
	}
	out := map[string]any{
		"days":          days,
		"since":         timeutil.Format(since),
		"accounts":      accounts,
		"unlocks":       unlocks,
		"whole_company": all,
		"policy": map[string]any{
			"max_failures":    s.authn.Policy().MaxFailures,
			"lockout_minutes": int(s.authn.Policy().Lockout / time.Minute),
			"per_source_rate": auth.LimitPerSource,
			"rate_window_sec": int(auth.LimitWindow / time.Second),
		},
		"retention_days":        int(auth.FailureRetention / (24 * time.Hour)),
		"unlock_retention_days": int(auth.UnlockRetention / (24 * time.Hour)),
		"max_rows":              auth.MaxFailureRows,
		"source_note": "接続元は、丸めた形（IPv4 は /24・IPv6 は /48）だけを残しています。" +
			"だれの端末かまでは分かりません（不正の調べのため、どのネットワークから来たかだけを残しています）。",
	}
	// 会社全体のこと（接続元ごとのまとめ・記録の量）は、全社を任された人にだけ
	if all {
		sources, err := s.authn.ListSourceFailures(ctx, since, 20)
		if err != nil {
			return err
		}
		out["sources"] = sources
		if n, err := s.authn.FailureRows(ctx); err == nil {
			out["rows"] = n
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}
