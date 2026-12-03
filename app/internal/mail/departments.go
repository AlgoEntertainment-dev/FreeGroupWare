package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 部署を宛先にする
//
//   - 部署そのものは宛先にしない。送る時点の所属で「その部署の人」へ展開し、宛先は利用者の行として残す
//     （送ったあとに部署の人が入れ替わっても、送ったメールの宛先は変わらない）
//   - 送れない人（無効・削除・社内メールの権限が無い人）は除いて、名前を返す
//   - 自分は宛先に入れない（1 人ずつ選ぶときと同じ）
//   - 同じ人を 1 人ずつの選びと部署の両方で選んでも、宛先は 1 人（1 人ずつ選んだ方として数える）
//   - 配下の部署を含めるかは選べる（既定は「その部署だけ」）
// ---------------------------------------------------------------------------

// maxDepartments は、1 通の宛先に入れられる部署の数。
const maxDepartments = 100

// DraftDepartment は、宛先に入れる部署の指定（下書きの入力）。
type DraftDepartment struct {
	ID int64 `json:"id"`
	// IncludeChildren は、配下の部署の人も含めるか（既定は「その部署だけ」）
	IncludeChildren bool `json:"include_children"`
}

// DepartmentItem は、宛先に選べる部署（宛先の候補の口が返す）。
type DepartmentItem struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"`
	// Count は、いまその部署に送れる人の数（自分を除く。配下の部署は含まない）
	Count int `json:"count"`
	// CountWithChildren は、配下の部署も含めて送れる人の数（自分を除く）
	CountWithChildren int `json:"count_with_children"`
}

// MessageDepartment は、メールに入れた部署 1 つ（下書きの画面と、送ったあとの「営業部（3 人）」の表示に使う）。
type MessageDepartment struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// IncludeChildren は、配下の部署の人も含めたか
	IncludeChildren bool `json:"include_children"`
	// Count は、この部署から入った宛先の人数（送ったあとは、送った時点の人数）
	Count int `json:"count"`
	// Sendable は、いまその部署に送れる人の数（ほかで選んだ人も含む。下書きの画面で出す）
	Sendable int `json:"sendable_count"`
	// ExcludedCount は、送れないので除いた人の数
	ExcludedCount int `json:"excluded_count"`
	// Found は、その部署がいまもあるか（消された部署は false。送ったメールでは、送った時点の名前を出す）
	Found bool `json:"found"`
}

// departmentTreeCTE は、その部署と配下の部署の ID（? は部署の ID。消した部署はたどらない）。
const departmentTreeCTE = `WITH RECURSIVE dept_tree(id) AS (
    SELECT id FROM department WHERE id = ? AND deleted_at IS NULL
    UNION ALL
    SELECT d.id FROM department d JOIN dept_tree t ON d.parent_id = t.id WHERE d.deleted_at IS NULL
)
`

// ListDepartments は、宛先に選べる部署の一覧（ID・名前・親・送れる人の数）を返す。
// 数は、いま送れる人（無効・削除・社内メールの権限が無い人と、自分を除く）。
func (s *Service) ListDepartments(ctx context.Context, viewerID int64) ([]DepartmentItem, error) {
	q := s.db.Read()
	rows, err := q.QueryContext(ctx, `
        SELECT id, name, parent_id, sort_order FROM department WHERE deleted_at IS NULL
        ORDER BY sort_order, name, id`)
	if err != nil {
		return nil, fmt.Errorf("部署の一覧を読めません: %w", err)
	}
	type node struct {
		id, parent int64
	}
	list := []DepartmentItem{}
	var nodes []node
	for rows.Next() {
		var it DepartmentItem
		var parent sql.NullInt64
		var sortOrder int
		if err := rows.Scan(&it.ID, &it.Name, &parent, &sortOrder); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if parent.Valid {
			p := parent.Int64
			it.ParentID = &p
		}
		nodes = append(nodes, node{id: it.ID, parent: parent.Int64})
		list = append(list, it)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 部署ごとの、送れる人の数（1 回の問い合わせで数える）
	counts := map[int64]int{}
	crows, err := q.QueryContext(ctx, `
        SELECT e.department_id, COUNT(*)
        FROM app_user u
        JOIN employee e ON e.id = u.employee_id AND e.deleted_at IS NULL
        WHERE e.department_id IS NOT NULL AND u.id <> ? AND `+eligibleCond+`
        GROUP BY e.department_id`, viewerID)
	if err != nil {
		return nil, fmt.Errorf("部署の人数を数えられません: %w", err)
	}
	for crows.Next() {
		var id int64
		var n int
		if err := crows.Scan(&id, &n); err != nil {
			_ = crows.Close()
			return nil, err
		}
		counts[id] = n
	}
	_ = crows.Close()
	if err := crows.Err(); err != nil {
		return nil, err
	}

	// 配下の部署の分を足し上げる（親をたどって、自分の数を先祖に足す。輪になっていても止まる）
	parentOf := map[int64]int64{}
	for _, n := range nodes {
		parentOf[n.id] = n.parent
	}
	withChildren := map[int64]int{}
	for _, n := range nodes {
		withChildren[n.id] += counts[n.id]
		seen := map[int64]bool{n.id: true}
		for p := parentOf[n.id]; p != 0 && !seen[p]; p = parentOf[p] {
			seen[p] = true
			if _, ok := parentOf[p]; !ok {
				break // 消した部署が親のときは、そこで止める
			}
			withChildren[p] += counts[n.id]
		}
	}
	for i := range list {
		list[i].Count = counts[list[i].ID]
		list[i].CountWithChildren = withChildren[list[i].ID]
	}
	return list, nil
}

// DepartmentMembers は、その部署に「いま送れる人」を並びの順に返す（自分は出さない）。
// 部署が無ければ ErrNotFound。
func (s *Service) DepartmentMembers(ctx context.Context, viewerID, deptID int64, includeChildren bool) ([]Person, error) {
	q := s.db.Read()
	m, err := departmentMembers(ctx, q, viewerID, deptID, includeChildren)
	if err != nil {
		return nil, err
	}
	if !m.found {
		return nil, store.ErrNotFound
	}
	return orderedPeople(ctx, q, m.sendable)
}

// departmentName は、部署の名前と、いまもあるかを返す。
func departmentName(ctx context.Context, q store.Queryer, deptID int64) (string, bool, error) {
	var name string
	err := q.QueryRowContext(ctx, `SELECT name FROM department WHERE id = ? AND deleted_at IS NULL`, deptID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("部署を読めません: %w", err)
	}
	return name, true, nil
}

// members は、1 つの部署を展開した結果。
type members struct {
	// found は、その部署がいまもあるか（消された部署は false）
	found bool
	// name は、いまの部署の名前
	name string
	// sendable は、いま送れる人（並びの順）。excluded は、送れないので除いた人
	sendable []int64
	excluded []Person
}

// departmentMembers は、部署の人を「いま送れる人」と「送れない人（無効・削除・社内メールの権限が無い人）」に分けて返す。
// 自分は含めない。配下の部署も含めるかは includeChildren で選ぶ。
func departmentMembers(ctx context.Context, q store.Queryer, viewerID, deptID int64, includeChildren bool) (*members, error) {
	m := &members{}
	name, found, err := departmentName(ctx, q, deptID)
	if err != nil || !found {
		return m, err
	}
	m.found, m.name = true, name
	query := `SELECT u.id, u.display_name, u.login_id, COALESCE(d.name, ''),
               CASE WHEN ` + eligibleCond + ` THEN 1 ELSE 0 END` + personJoin + `
        WHERE u.id <> ? AND e.department_id `
	args := []any{viewerID}
	if includeChildren {
		query = departmentTreeCTE + query + `IN (SELECT id FROM dept_tree)`
		args = append([]any{deptID}, args...)
	} else {
		query += `= ?`
		args = append(args, deptID)
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY `+personOrder, args...)
	if err != nil {
		return m, fmt.Errorf("部署の人を読めません: %w", err)
	}
	for rows.Next() {
		var p Person
		var ok int
		if err := rows.Scan(&p.ID, &p.Name, &p.LoginID, &p.Department, &ok); err != nil {
			_ = rows.Close()
			return m, err
		}
		if p.Name == "" {
			p.Name = deletedName
		}
		if ok == 1 {
			m.sendable = append(m.sendable, p.ID)
		} else {
			m.excluded = append(m.excluded, p)
		}
	}
	_ = rows.Close()
	return m, rows.Err()
}

// resolution は、1 人ずつ選んだ宛先と、部署を展開した宛先を合わせた結果（上限の判定も、この人数で行う）。
type resolution struct {
	// IDs は、送る人（1 人ずつ選んだ順 → 部署の順。重複は除く）
	IDs []int64
	// FromDept は、宛先 → その人を入れた部署（1 人ずつ選んだ人は入らない）
	FromDept map[int64]int64
	// Depts は、入れた部署（並びの順。Count は、その部署から入った人数）
	Depts []MessageDepartment
	// Invalid は、1 人ずつ選んだ人のうち、いまは送れない人
	Invalid []Person
	// Excluded は、部署から除いた人（無効・削除・社内メールの権限が無い人。重複は除く）
	Excluded []Person
	// Individual は、1 人ずつ選んだ宛先の人数
	Individual int
}

// resolveTargets は、1 人ずつ選んだ宛先と部署を、いまの所属で宛先の人へ展開する（自分・重複・送れない人は除く）。
func resolveTargets(ctx context.Context, q store.Queryer, viewerID int64, ids []int64, depts []DraftDepartment) (*resolution, error) {
	r := &resolution{FromDept: map[int64]int64{}, Depts: []MessageDepartment{}, Invalid: []Person{}, Excluded: []Person{}}
	ids = uniqueIDs(ids, viewerID)
	invalid, err := invalidRecipients(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	bad := map[int64]bool{}
	for _, p := range invalid {
		bad[p.ID] = true
		r.Invalid = append(r.Invalid, p)
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		if bad[id] {
			continue
		}
		seen[id] = true
		r.IDs = append(r.IDs, id)
	}
	r.Individual = len(r.IDs)

	seenExcluded := map[int64]bool{}
	for _, d := range uniqueDepartments(depts) {
		m, err := departmentMembers(ctx, q, viewerID, d.ID, d.IncludeChildren)
		if err != nil {
			return nil, err
		}
		item := MessageDepartment{ID: d.ID, Name: m.name, IncludeChildren: d.IncludeChildren,
			Sendable: len(m.sendable), ExcludedCount: len(m.excluded), Found: m.found}
		for _, uid := range m.sendable {
			if seen[uid] {
				continue // 1 人ずつの選びか、前の部署ですでに入っている（宛先は 1 人）
			}
			seen[uid] = true
			r.IDs = append(r.IDs, uid)
			r.FromDept[uid] = d.ID
			item.Count++
		}
		for _, p := range m.excluded {
			if seenExcluded[p.ID] {
				continue
			}
			seenExcluded[p.ID] = true
			r.Excluded = append(r.Excluded, p)
		}
		r.Depts = append(r.Depts, item)
	}
	return r, nil
}

// uniqueDepartments は、部署の重複と 0 以下を除き、元の順を保って返す（同じ部署を二重に選んでも 1 つ）。
func uniqueDepartments(list []DraftDepartment) []DraftDepartment {
	seen := map[int64]bool{}
	out := make([]DraftDepartment, 0, len(list))
	for _, d := range list {
		if d.ID <= 0 || seen[d.ID] {
			continue
		}
		seen[d.ID] = true
		out = append(out, d)
	}
	return out
}

// checkDepartments は、選んだ部署が多すぎないかを確かめる（下書きの入力）。
func checkDepartments(list []DraftDepartment) error {
	if len(list) > maxDepartments {
		return biz.InvalidField("departments", fmt.Sprintf("宛先に入れられる部署は %d 個までです。", maxDepartments))
	}
	return nil
}

// emptyDepartmentError は、選んだ部署に送れる人が 1 人もいない（または部署が消えている）こと。
func emptyDepartmentError(d MessageDepartment) error {
	if !d.Found {
		return biz.InvalidField("departments",
			"宛先に入れた部署が見つかりません（消された可能性があります）。宛先を選び直してください。")
	}
	return biz.InvalidField("departments",
		fmt.Sprintf("「%s」に送れる人がいません（無効・削除された人と、社内メールを使えない人しかいません）。宛先を選び直してください。", d.Name))
}

// messageDepartments は、メールに入れた部署を並びの順に読む。
// live なら、いまの部署の名前で出す（下書きの画面）。live でなければ、送った時点の名前で出す（送ったメールの表示は変えない）。
func messageDepartments(ctx context.Context, q store.Queryer, messageID int64, live bool) ([]MessageDepartment, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT md.department_id, md.name, md.include_children, md.recipient_count, d.name
        FROM mail_message_department md
        LEFT JOIN department d ON d.id = md.department_id AND d.deleted_at IS NULL
        WHERE md.message_id = ?
        ORDER BY md.sort_order, md.department_id`, messageID)
	if err != nil {
		return nil, fmt.Errorf("宛先の部署を読めません: %w", err)
	}
	out := []MessageDepartment{}
	for rows.Next() {
		var it MessageDepartment
		var inc int
		var now sql.NullString
		if err := rows.Scan(&it.ID, &it.Name, &inc, &it.Count, &now); err != nil {
			_ = rows.Close()
			return nil, err
		}
		it.IncludeChildren, it.Found = inc == 1, now.Valid
		if live && now.Valid {
			it.Name = now.String
		}
		out = append(out, it)
	}
	_ = rows.Close()
	return out, rows.Err()
}

// draftDepartments は、下書きに入れた部署を、入力の形（展開に使う）と、保存した形（名前の控え）で読む。
func draftDepartments(ctx context.Context, q store.Queryer, messageID int64) ([]DraftDepartment, []MessageDepartment, error) {
	list, err := messageDepartments(ctx, q, messageID, true)
	if err != nil {
		return nil, nil, err
	}
	out := make([]DraftDepartment, 0, len(list))
	for _, d := range list {
		out = append(out, DraftDepartment{ID: d.ID, IncludeChildren: d.IncludeChildren})
	}
	return out, list, nil
}

// fillStoredNames は、いまは無い部署の名前を、下書きに入れたときの名前で埋める（画面から名前が消えないように）。
func fillStoredNames(depts, stored []MessageDepartment) {
	names := map[int64]string{}
	for _, d := range stored {
		names[d.ID] = d.Name
	}
	for i, d := range depts {
		if d.Name == "" {
			depts[i].Name = names[d.ID]
		}
	}
}

// saveDraftDepartments は、下書きに入れた部署を確かめて保存する（いま無い部署は断る）。
// 人数は送る時点で決まるので、下書きのあいだは 0 のまま。保存した部署の数を返す。
func saveDraftDepartments(ctx context.Context, q store.Queryer, messageID int64, depts []DraftDepartment) (int, error) {
	list := make([]MessageDepartment, 0, len(depts))
	for _, d := range depts {
		name, found, err := departmentName(ctx, q, d.ID)
		if err != nil {
			return 0, err
		}
		if !found {
			return 0, biz.InvalidField("departments", "選んだ部署が見つかりません（消された可能性があります）。部署を選び直してください。")
		}
		list = append(list, MessageDepartment{ID: d.ID, Name: name, IncludeChildren: d.IncludeChildren, Found: true})
	}
	return len(list), replaceMessageDepartments(ctx, q, messageID, list)
}

// replaceMessageDepartments は、下書きの部署を入れ替える（送ったメールでは、DB の trigger が断る）。
// name は書いた時点の部署の名前、count は送る時点で入った人数（下書きのあいだは 0）。
func replaceMessageDepartments(ctx context.Context, q store.Queryer, messageID int64, list []MessageDepartment) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM mail_message_department WHERE message_id = ?`, messageID); err != nil {
		return fmt.Errorf("宛先の部署を保存できません: %w", err)
	}
	for i, d := range list {
		if _, err := q.ExecContext(ctx, `
            INSERT INTO mail_message_department (message_id, department_id, name, include_children, sort_order, recipient_count)
            VALUES (?, ?, ?, ?, ?, ?)`,
			messageID, d.ID, d.Name, boolInt(d.IncludeChildren), i, d.Count); err != nil {
			return fmt.Errorf("宛先の部署を保存できません: %w", err)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 宛先の人数の下見（画面の「○／100 人」）
// ---------------------------------------------------------------------------

// PreviewInput は、いま宛先になる人数を数えるための入力（下書きに保存する前の、選んでいる最中の宛先）。
type PreviewInput struct {
	RecipientIDs []int64           `json:"recipient_ids"`
	Departments  []DraftDepartment `json:"departments"`
}

// Preview は、いま宛先になる人数（送るときの上限の判定と、同じ数え方）。
type Preview struct {
	// Count は、重複を除いた実人数（1 人ずつ選んだ人＋部署を展開した人。自分と、送れない人は数えない）
	Count int `json:"count"`
	// Limit は、1 通の宛先の上限（会社の設定）
	Limit int `json:"limit"`
	// LimitApplies は、その人に上限が効くか（全員宛て送信の権限を持つ人には効かない）
	LimitApplies bool `json:"limit_applies"`
	// OverLimit は、上限を超えているか（超えたままでは送れない）
	OverLimit bool `json:"over_limit"`
	// IndividualCount は、1 人ずつ選んだ宛先の人数
	IndividualCount int                 `json:"individual_count"`
	Departments     []MessageDepartment `json:"departments"`
	// Invalid は、1 人ずつ選んだ人のうち、いまは送れない人（宛先から外してもらう）
	Invalid []Person `json:"invalid_recipients"`
	// Excluded は、部署から除いた人（無効・削除・社内メールの権限が無い人）
	Excluded []Person `json:"excluded"`
}

// PreviewRecipients は、選んでいる最中の宛先が、いま何人になるかを返す（画面の「○／100 人」に使う）。
func (s *Service) PreviewRecipients(ctx context.Context, viewerID int64, in PreviewInput, canSendAll bool) (*Preview, error) {
	if len(in.RecipientIDs) > maxRecipientIDs {
		return nil, biz.InvalidField("recipient_ids", fmt.Sprintf("宛先は %d 人までしか選べません。", maxRecipientIDs))
	}
	if err := checkDepartments(in.Departments); err != nil {
		return nil, err
	}
	q := s.db.Read()
	set, err := LoadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	r, err := resolveTargets(ctx, q, viewerID, in.RecipientIDs, in.Departments)
	if err != nil {
		return nil, err
	}
	out := &Preview{
		Count: len(r.IDs), Limit: set.MaxRecipients, LimitApplies: !canSendAll,
		OverLimit:       !canSendAll && len(r.IDs) > set.MaxRecipients,
		IndividualCount: r.Individual, Departments: r.Depts, Invalid: r.Invalid, Excluded: r.Excluded,
	}
	return out, nil
}

// limitError は、宛先の人数が上限を超えたときの断り（部署を入れたときは、どの部署で何人になったのかを示す）。
func limitError(max int, r *resolution) *LimitError {
	total := len(r.IDs)
	var parts []string
	for _, d := range r.Depts {
		if d.Count > 0 {
			parts = append(parts, fmt.Sprintf("%sの %d 人", d.Name, d.Count))
		}
	}
	if len(parts) == 0 {
		return &LimitError{
			Message: fmt.Sprintf("宛先は %d 人までです（いま %d 人）。", max, total),
			Remedy:  "宛先を減らしてください。多くの人へ知らせるときは、全員宛て送信の権限を持つ人（管理者など）に依頼してください。",
			Count:   total, Limit: max,
		}
	}
	return &LimitError{
		Message: fmt.Sprintf("部署を展開すると合計 %d 人となり、上限 %d 人を超えます（%s）。", total, max, strings.Join(parts, "・")),
		Remedy: "部署を外すか、宛先を選び直してください。部署の全員へ知らせるときは、" +
			"全員宛て送信の権限を持つ人（管理者など）に依頼してください（その権限があれば送れます）。",
		Count: total, Limit: max,
	}
}
