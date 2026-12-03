package mail

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// eligibleCond は、宛先にできる利用者の条件（u は app_user の別名）。
// ログインできる有効な利用者（無効・削除した人は除く）で、社内メールを見る権限を持つ人。権限は、権限の判定と同じ v_user_permission で決める
// （役割の設定を引き継ぐ人も、この人だけ個別に設定した人も同じ）。
const eligibleCond = `u.is_active = 1 AND u.deleted_at IS NULL
    AND EXISTS (SELECT 1 FROM v_user_permission vp WHERE vp.user_id = u.id AND vp.permission = '` + rbac.PermMailRead + `')`

// personJoin は、利用者の名前・ログイン ID・部署を読むための結合。
const personJoin = `
    FROM app_user u
    LEFT JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
    LEFT JOIN department d ON d.id = e.department_id AND d.deleted_at IS NULL`

// personOrder は、宛先の候補・全員宛ての並び（部署の並び → 部署の名前 → 名前）。
const personOrder = `COALESCE(d.sort_order, 999999), COALESCE(d.name, ''), u.display_name, u.id`

// chunkSize は、IN に一度に入れる ID の数。
const chunkSize = 500

// SearchRecipients は、宛先の候補を、氏名・部署・ログイン ID で探す（自分は出さない）。
func (s *Service) SearchRecipients(ctx context.Context, viewerID int64, q string, limit int) ([]Person, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	key := strings.Join(strings.Fields(q), "")
	like := "%" + likeEscape(key) + "%"
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT u.id, u.display_name, u.login_id, COALESCE(d.name, '')`+personJoin+`
        WHERE `+eligibleCond+` AND u.id <> ?
          AND (? = ''
            OR REPLACE(REPLACE(u.display_name, ' ', ''), '　', '') LIKE ? ESCAPE '\'
            OR u.login_id LIKE ? ESCAPE '\'
            OR COALESCE(d.name, '') LIKE ? ESCAPE '\'
            OR (COALESCE(e.last_name, '') || COALESCE(e.first_name, '')) LIKE ? ESCAPE '\'
            OR (COALESCE(e.last_name_kana, '') || COALESCE(e.first_name_kana, '')) LIKE ? ESCAPE '\')
        ORDER BY `+personOrder+`
        LIMIT ?`, viewerID, key, like, like, like, like, like, limit)
	if err != nil {
		return nil, fmt.Errorf("宛先の候補を探せません: %w", err)
	}
	return scanPeople(rows)
}

// CountEligible は、送れる人全員（自分を除く）の人数（全員宛ての確かめに出す）。
func (s *Service) CountEligible(ctx context.Context, viewerID int64) (int, error) {
	var n int
	err := s.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM app_user u WHERE `+eligibleCond+` AND u.id <> ?`, viewerID).Scan(&n)
	return n, err
}

// eligibleUsers は、送れる人全員（exclude を除く）を、集合と並び（全員宛ての宛先の順）で返す。
func eligibleUsers(ctx context.Context, q store.Queryer, exclude int64) (map[int64]bool, []int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT u.id`+personJoin+` WHERE `+eligibleCond+` AND u.id <> ? ORDER BY `+personOrder, exclude)
	if err != nil {
		return nil, nil, fmt.Errorf("送れる人を読めません: %w", err)
	}
	set := map[int64]bool{}
	var order []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, nil, err
		}
		set[id] = true
		order = append(order, id)
	}
	_ = rows.Close()
	return set, order, rows.Err()
}

// invalidRecipients は、ids のうち、いまは宛先にできない人（無効・削除・権限の無い人）を、名前つきで ids の順に返す。
func invalidRecipients(ctx context.Context, q store.Queryer, ids []int64) ([]Person, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ok := map[int64]bool{}
	for start := 0; start < len(ids); start += chunkSize {
		chunk := ids[start:min(start+chunkSize, len(ids))]
		rows, err := q.QueryContext(ctx, `SELECT u.id FROM app_user u WHERE u.id IN (`+placeholders(len(chunk))+`) AND `+eligibleCond, idArgs(chunk)...)
		if err != nil {
			return nil, fmt.Errorf("宛先を確かめられません: %w", err)
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, err
			}
			ok[id] = true
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	var bad []int64
	for _, id := range ids {
		if !ok[id] {
			bad = append(bad, id)
		}
	}
	if len(bad) == 0 {
		return nil, nil
	}
	return orderedPeople(ctx, q, bad)
}

// peopleByID は、利用者の名前・ログイン ID・部署を読む（見つからない人は「削除された利用者」）。
func peopleByID(ctx context.Context, q store.Queryer, ids []int64) (map[int64]Person, error) {
	out := map[int64]Person{}
	for start := 0; start < len(ids); start += chunkSize {
		chunk := ids[start:min(start+chunkSize, len(ids))]
		rows, err := q.QueryContext(ctx, `SELECT u.id, u.display_name, u.login_id, COALESCE(d.name, '')`+personJoin+`
            WHERE u.id IN (`+placeholders(len(chunk))+`)`, idArgs(chunk)...)
		if err != nil {
			return nil, fmt.Errorf("利用者の名前を読めません: %w", err)
		}
		list, err := scanPeople(rows)
		if err != nil {
			return nil, err
		}
		for _, p := range list {
			out[p.ID] = p
		}
	}
	for _, id := range ids {
		if _, ok := out[id]; !ok {
			out[id] = Person{ID: id, Name: deletedName}
		}
	}
	return out, nil
}

// orderedPeople は、ids の順に利用者を返す。
func orderedPeople(ctx context.Context, q store.Queryer, ids []int64) ([]Person, error) {
	m, err := peopleByID(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Person, 0, len(ids))
	for _, id := range ids {
		out = append(out, m[id])
	}
	return out, nil
}

// personOf は、1 人の名前などを読む。
func personOf(ctx context.Context, q store.Queryer, id int64) (Person, error) {
	m, err := peopleByID(ctx, q, []int64{id})
	if err != nil {
		return Person{}, err
	}
	return m[id], nil
}

func scanPeople(rows *sql.Rows) ([]Person, error) {
	out := []Person{}
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.Name, &p.LoginID, &p.Department); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	_ = rows.Close()
	return out, rows.Err()
}

// recipientIDs は、メールの宛先を並びの順に返す。
func recipientIDs(ctx context.Context, q store.Queryer, messageID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT user_id FROM mail_recipient WHERE message_id = ? ORDER BY sort_order, user_id`, messageID)
	if err != nil {
		return nil, err
	}
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, id)
	}
	_ = rows.Close()
	return out, rows.Err()
}

// replaceRecipients は、下書きの宛先を入れ替える（送ったメールでは、DB の trigger が断る）。
// fromDept は、その人を入れた部署（送る時点で部署を展開したときだけ渡す。1 人ずつ選んだ人は入れない）。
func replaceRecipients(ctx context.Context, q store.Queryer, messageID int64, ids []int64, fromDept map[int64]int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM mail_recipient WHERE message_id = ?`, messageID); err != nil {
		return fmt.Errorf("宛先を保存できません: %w", err)
	}
	for i, id := range ids {
		var dept any
		if d, ok := fromDept[id]; ok {
			dept = d
		}
		if _, err := q.ExecContext(ctx,
			`INSERT INTO mail_recipient (message_id, user_id, sort_order, department_id) VALUES (?, ?, ?, ?)`,
			messageID, id, i, dept); err != nil {
			return fmt.Errorf("宛先を保存できません: %w", err)
		}
	}
	return nil
}

// firstRecipientNames は、メールごとに、宛先の初めの n 人の名前を返す（一覧の「宛先」に出す）。
func firstRecipientNames(ctx context.Context, q store.Queryer, ids []int64, n int) (map[int64][]string, error) {
	out := map[int64][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `
        SELECT message_id, name FROM (
            SELECT r.message_id, COALESCE(u.display_name, '') AS name,
                   ROW_NUMBER() OVER (PARTITION BY r.message_id ORDER BY r.sort_order, r.user_id) AS rn
            FROM mail_recipient r LEFT JOIN app_user u ON u.id = r.user_id
            WHERE r.message_id IN (`+placeholders(len(ids))+`)
        ) WHERE rn <= ? ORDER BY message_id, rn`, append(idArgs(ids), n)...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var mid int64
		var name string
		if err := rows.Scan(&mid, &name); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if name == "" {
			name = deletedName
		}
		out[mid] = append(out[mid], name)
	}
	_ = rows.Close()
	return out, rows.Err()
}

// likeEscape は、LIKE の特別な文字（% _ \）を、ただの文字として探せるようにする。
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
