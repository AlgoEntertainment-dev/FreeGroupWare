// Package deadline は期限通知（車検・保険・備品の点検・納期・入金予定日・クレームの対応期限・工程の終了予定など）を扱う。
//
// 仕組み
//   - 各モジュールが Register で「期限の連携元」（期限日のある記録を返す関数）を登録する
//   - Scan（起動時と 1 時間ごと）が連携元を調べ、事前通知の期間に入ったものを期限の一覧（deadline_item）へ載せ、
//     担当者と管理者へアプリ内通知を送る。同じものを同じ日に二度知らせない
//   - 完了・延期は一覧から操作する。元の記録が片付いた・期限が変わったものは、自動で一覧から外す
//   - 初期版はアプリ内通知のみ（メールなど社外への送信はしない）
package deadline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/notifyrule"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// KindDeadline は期限の通知の種類（notification.kind）。
const KindDeadline = "deadline"

// CodeInvalidState は、いまの状態ではできない操作。
const CodeInvalidState = "invalid_state"

var statusLabels = map[string]string{"open": "未対応", "snoozed": "延期中", "done": "完了"}

// Due は連携元が返す「期限のある記録」1 件。
type Due struct {
	SourceID           int64
	DueOn              string
	Title              string
	LinkPath           string
	AssigneeEmployeeID *int64
	// RoleCodes は、この期限を知らせる役割（通知の決まりの「役割あて」）。
	// その役割の人のうち、元の記録を見られる人（CanSeeItem）にだけ届ける。見られない人には件名も届けない。
	RoleCodes []string
}

// Source は期限の連携元。
type Source struct {
	Code  string
	Label string
	// Module はこの連携元を持つモジュール。無効なら調べず、一覧にも出さない。
	Module string
	// ReadPermission は一覧に出すのに必要な権限（元の記録を見られる人にだけ見せる）。
	ReadPermission    string
	DefaultLeadDays   int
	DefaultRepeatDays int
	SortOrder         int
	// AssigneeLabel は、「いつも届く人」に出す「担当の人」の説明（空なら「担当の人（元の記録の担当者）」）。
	AssigneeLabel string
	// Collect は、until（その日まで）に期限が来る、まだ片付いていない記録を返す。
	Collect func(ctx context.Context, q store.Queryer, until string) ([]Due, error)
	// Scope は、元の記録を見られる範囲が人によって違う連携元（販売の伝票など）の、その人の範囲の条件を返す。
	// 条件は期限の一覧の表（別名 i）の i.source_id に対する SQL。restricted が false なら絞らない。
	// nil なら ReadPermission だけで判断する。
	Scope func(ctx context.Context, q store.Queryer, p *rbac.Principal) (c Cond, restricted bool, err error)
}

// Cond は SQL の条件式とバインド引数。
type Cond struct {
	Clause string
	Args   []any
}

// Visible は、ある人が見られる期限（連携元と、連携元ごとの範囲の条件）。
type Visible struct {
	Sources []string
	Scopes  map[string]Cond
	// SelfOnly は、期限の一覧を見る権限（deadline.item:read）の範囲が「自分のみ」であること。そのときは、見られる連携元・範囲のうち、
	// 自分が担当の期限（Self はその人の社員 ID。社員にひも付いていなければ -1）だけ
	SelfOnly bool
	Self     int64
}

// Filter は、見られる期限（連携元・範囲・自分が担当の期限だけか）をそのまま入れた一覧の条件を返す。
func (v Visible) Filter() Filter {
	return Filter{Sources: v.Sources, Scopes: v.Scopes, SelfOnly: v.SelfOnly, Self: v.Self}
}

// selfWhere は、自分が担当の期限だけにする条件（SelfOnly でなければ 1=1）。
func selfWhere(only bool, self int64) (string, []any) {
	if !only {
		return "1=1", nil
	}
	return "i.assignee_employee_id = ?", []any{self}
}

// ScopesFor は、見られる連携元のうち範囲の条件を持つものについて、その人の条件を作る。
func ScopesFor(ctx context.Context, q store.Queryer, p *rbac.Principal, sources []string) (map[string]Cond, error) {
	out := map[string]Cond{}
	for _, code := range sources {
		src, ok := Lookup(code)
		if !ok || src.Scope == nil {
			continue
		}
		c, restricted, err := src.Scope(ctx, q, p)
		if err != nil {
			return nil, err
		}
		if restricted {
			out[code] = c
		}
	}
	return out, nil
}

// ItemsSQL は、見られる期限の ID を選ぶ副問い合わせ（SELECT i.id FROM deadline_item i WHERE …）と引数を返す。
// 期限のお知らせを、読むときに絞るのに使う（期限の一覧と同じ決まり。見られる連携元が無ければ何も選ばない）。
func (v Visible) ItemsSQL() (string, []any) {
	if len(v.Sources) == 0 {
		return "SELECT i.id FROM deadline_item i WHERE 1=0", nil
	}
	args := make([]any, 0, len(v.Sources))
	for _, x := range v.Sources {
		args = append(args, x)
	}
	sw, swArgs := scopeWhere(v.Scopes)
	me, meArgs := selfWhere(v.SelfOnly, v.Self)
	return "SELECT i.id FROM deadline_item i WHERE i.source IN (" + strings.TrimSuffix(strings.Repeat("?,", len(v.Sources)), ",") +
		") AND " + sw + " AND " + me, append(append(args, swArgs...), meArgs...)
}

// scopeWhere は、範囲の条件を持つ連携元について「その連携元のものは条件に入るものだけ」とする式を作る。
func scopeWhere(scopes map[string]Cond) (string, []any) {
	if len(scopes) == 0 {
		return "1=1", nil
	}
	codes := make([]string, 0, len(scopes))
	for code := range scopes {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	parts := make([]string, 0, len(codes))
	var args []any
	for _, code := range codes {
		c := scopes[code]
		parts = append(parts, "(i.source <> ? OR ("+c.Clause+"))")
		args = append(args, code)
		args = append(args, c.Args...)
	}
	return strings.Join(parts, " AND "), args
}

var (
	registryMu sync.RWMutex
	registry   = map[string]Source{}
)

// Register は期限の連携元を登録する（同じコードは置き換える）。各モジュールの init から呼ぶ。
//
// あわせて「お知らせの宛先」の種類（deadline.<コード>）として登録し、管理者が宛先を足せるようにする。
func Register(src Source) {
	registryMu.Lock()
	registry[src.Code] = src
	registryMu.Unlock()
	notifyrule.Register(category(src))
}

// CategoryPrefix は、期限の通知の「お知らせの宛先」の種類のコードの前置き（deadline.<連携元のコード>）。
const CategoryPrefix = "deadline."

// category は、連携元を「お知らせの宛先」の種類にする。
//
// 追加の宛先には、元の記録を見る権限（ReadPermission）があり、1 件ごとに元の記録を見られる範囲
// （Scope。販売の伝票の担当部署など）に入る人にだけ届ける（CanSeeItem）。
func category(src Source) notifyrule.Category {
	note := ""
	if src.Scope != nil {
		note = "1 件ごとに、元の記録を見られる範囲（担当部署など）に入るかも確かめます。範囲の外の人には届きません。"
	}
	code, assignee := src.Code, src.AssigneeLabel
	return notifyrule.Category{
		Code: CategoryPrefix + code, Label: src.Label, Group: notifyrule.GroupDeadline,
		Description: "期限が近づいたとき・期限を過ぎたとき（何日前から知らせるかは「期限通知」の設定で決めます）",
		DefaultsFn: func(ctx context.Context, q store.Queryer) (notifyrule.Defaults, error) {
			return ruleDefaults(ctx, q, code, assignee)
		},
		Modules:        []string{modules.Deadline, src.Module},
		ReadPermission: src.ReadPermission,
		CanSee: func(ctx context.Context, q store.Queryer, p *rbac.Principal, n notify.New) (bool, error) {
			if n.SourceType != "deadline_item" || n.SourceID == nil {
				return false, nil
			}
			return CanSeeItem(ctx, q, p, *n.SourceID)
		},
		ItemNote:  note,
		SortOrder: src.SortOrder,
	}
}

// ruleDefaults は、連携元の「いつも届く人」（担当の人・管理者）のいまの設定を返す。
// assigneeLabel は「担当の人」の説明（空なら「担当の人（元の記録の担当者）」）。
func ruleDefaults(ctx context.Context, q store.Queryer, code, assigneeLabel string) (notifyrule.Defaults, error) {
	d := notifyrule.Defaults{Link: "/deadlines", Labels: []string{},
		Note: "担当の人・管理者に届けるかは「期限通知」の画面の「知らせ方の設定」で変えられます。"}
	admins, assignee, enabled := 1, 1, 1
	err := q.QueryRowContext(ctx, `SELECT notify_admins, notify_assignee, enabled FROM deadline_rule WHERE source = ?`, code).
		Scan(&admins, &assignee, &enabled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	if assignee == 1 {
		if assigneeLabel == "" {
			assigneeLabel = "担当の人（元の記録の担当者）"
		}
		d.Labels = append(d.Labels, assigneeLabel)
	}
	if admins == 1 {
		d.Labels = append(d.Labels, "管理者")
	}
	if len(d.Labels) == 0 {
		d.Note = "担当の人にも管理者にも届かない設定です。追加の宛先が無いと、だれにも届きません。" + d.Note
	}
	d.Paused = enabled != 1
	return d, nil
}

// CanSeeItem は、ある人が期限の一覧の 1 件（の元の記録）を見られるかを返す。
// 期限の一覧と同じ決まり（連携元の権限と、連携元ごとの範囲 Scope）で決める。
func CanSeeItem(ctx context.Context, q store.Queryer, p *rbac.Principal, itemID int64) (bool, error) {
	var source string
	err := q.QueryRowContext(ctx, `SELECT source FROM deadline_item WHERE id = ?`, itemID).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	src, ok := Lookup(source)
	if !ok {
		return false, nil
	}
	if src.ReadPermission != "" && !p.Has(src.ReadPermission) {
		return false, nil
	}
	// 期限の一覧を見る権限の範囲が「自分のみ」の人は、自分が担当の期限だけ（期限の一覧と同じ決まり）
	if scope, has := p.Can(rbac.PermDeadlineRead); has && scope == rbac.ScopeSelf {
		var assignee sql.NullInt64
		if err := q.QueryRowContext(ctx, `SELECT assignee_employee_id FROM deadline_item WHERE id = ?`, itemID).Scan(&assignee); err != nil {
			return false, err
		}
		if !assignee.Valid || p.EmployeeID == nil || assignee.Int64 != *p.EmployeeID {
			return false, nil
		}
	}
	if src.Scope == nil {
		return true, nil
	}
	c, restricted, err := src.Scope(ctx, q, p)
	if err != nil {
		return false, err
	}
	if !restricted {
		return true, nil
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM deadline_item i WHERE i.id = ? AND (`+c.Clause+`)`,
		append([]any{itemID}, c.Args...)...).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// Sources は登録されている連携元を並び順に返す。
func Sources() []Source {
	registryMu.RLock()
	defer registryMu.RUnlock()
	out := make([]Source, 0, len(registry))
	for _, s := range registry {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// Lookup は連携元を返す。
func Lookup(code string) (Source, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	s, ok := registry[code]
	return s, ok
}

// CollectSQL は「ID・期限日・件名・画面の場所・担当の社員 ID」の 5 列を返す SQL から、期限の一覧を作る。
// SQL の ? には until を渡す。
func CollectSQL(ctx context.Context, q store.Queryer, query, until string) ([]Due, error) {
	rows, err := q.QueryContext(ctx, query, until)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Due{}
	for rows.Next() {
		var d Due
		var assignee sql.NullInt64
		if err := rows.Scan(&d.SourceID, &d.DueOn, &d.Title, &d.LinkPath, &assignee); err != nil {
			return nil, err
		}
		if assignee.Valid {
			v := assignee.Int64
			d.AssigneeEmployeeID = &v
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Service は期限通知の窓口。権限の確認は呼び出し側（HTTP 層）で行う。
type Service struct {
	db  *store.DB
	now func() time.Time
}

// NewService を作る。
func NewService(db *store.DB) *Service { return &Service{db: db, now: timeutil.Now} }

// SetClock はテスト用に時計を差し替える。
func (s *Service) SetClock(fn func() time.Time) { s.now = fn }

func (s *Service) today() string { return timeutil.DateIn(s.now(), timeutil.JST) }

func addDays(date string, n int) string {
	t, err := time.Parse(timeutil.DateLayout, date)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, n).Format(timeutil.DateLayout)
}

func daysBetween(from, to string) int {
	a, err1 := time.Parse(timeutil.DateLayout, from)
	b, err2 := time.Parse(timeutil.DateLayout, to)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int(b.Sub(a).Hours() / 24)
}

var weekdayJP = []string{"日", "月", "火", "水", "木", "金", "土"}

func jpDate(date string) string {
	t, err := time.Parse(timeutil.DateLayout, date)
	if err != nil {
		return date
	}
	return fmt.Sprintf("%d/%d(%s)", int(t.Month()), t.Day(), weekdayJP[t.Weekday()])
}

func nz(p *int64) any {
	if p == nil || *p == 0 {
		return nil
	}
	return *p
}

func itemKey(sourceID int64, due string) string { return fmt.Sprintf("%d|%s", sourceID, due) }

// ---------------------------------------------------------------------------
// 通知の設定
// ---------------------------------------------------------------------------

// Rule は連携元ごとの通知の設定。
type Rule struct {
	Source         string `json:"source"`
	Label          string `json:"label"`
	Module         string `json:"module"`
	ModuleEnabled  bool   `json:"module_enabled"`
	LeadDays       int    `json:"lead_days"`
	RepeatDays     int    `json:"repeat_days"`
	NotifyAdmins   bool   `json:"notify_admins"`
	NotifyAssignee bool   `json:"notify_assignee"`
	Enabled        bool   `json:"enabled"`
	Version        int    `json:"version"`
}

func loadRuleRows(ctx context.Context, q store.Queryer) (map[string]Rule, error) {
	rows, err := q.QueryContext(ctx, `SELECT source, lead_days, repeat_days, notify_admins, notify_assignee, enabled, version FROM deadline_rule`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]Rule{}
	for rows.Next() {
		var r Rule
		var admins, assignee, enabled int
		if err := rows.Scan(&r.Source, &r.LeadDays, &r.RepeatDays, &admins, &assignee, &enabled, &r.Version); err != nil {
			return nil, err
		}
		r.NotifyAdmins, r.NotifyAssignee, r.Enabled = admins == 1, assignee == 1, enabled == 1
		out[r.Source] = r
	}
	return out, rows.Err()
}

// ensureRules は、登録されている連携元の設定の行が無ければ既定値で作る（モジュールを増やしても設定を足さずに済む）。
func (s *Service) ensureRules(ctx context.Context) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		now := timeutil.NowString()
		for _, src := range Sources() {
			if _, err := tx.ExecContext(ctx, `
                INSERT OR IGNORE INTO deadline_rule (source, label, module_id, lead_days, repeat_days, sort_order, updated_at)
                VALUES (?, ?, ?, ?, ?, ?, ?)`, src.Code, src.Label, src.Module, src.DefaultLeadDays, src.DefaultRepeatDays, src.SortOrder, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// Rules は登録されている連携元ごとの通知の設定を返す（設定の行が無ければ既定値）。
func (s *Service) Rules(ctx context.Context) ([]Rule, error) {
	q := s.db.Read()
	rows, err := loadRuleRows(ctx, q)
	if err != nil {
		return nil, err
	}
	enabled, err := modules.EnabledSet(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []Rule{}
	for _, src := range Sources() {
		r, ok := rows[src.Code]
		if !ok {
			r = Rule{Source: src.Code, LeadDays: src.DefaultLeadDays, RepeatDays: src.DefaultRepeatDays,
				NotifyAdmins: true, NotifyAssignee: true, Enabled: true}
		}
		r.Label, r.Module, r.ModuleEnabled = src.Label, src.Module, enabled[src.Module]
		out = append(out, r)
	}
	return out, nil
}

// RuleInput は通知の設定の入力。
type RuleInput struct {
	Source         string
	LeadDays       int
	RepeatDays     int
	NotifyAdmins   bool
	NotifyAssignee bool
	Enabled        bool
	Version        int
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UpdateRule は連携元の通知の設定を変える。
func (s *Service) UpdateRule(ctx context.Context, in RuleInput, actor biz.Actor) error {
	src, ok := Lookup(in.Source)
	if !ok {
		return store.ErrNotFound
	}
	errs := map[string]string{}
	if in.LeadDays < 0 || in.LeadDays > 365 {
		errs["lead_days"] = "何日前から知らせるかは 0〜365 日で入力してください。"
	}
	if in.RepeatDays < 0 || in.RepeatDays > 30 {
		errs["repeat_days"] = "知らせ直す間隔は 0〜30 日で入力してください（0 は知らせ直さない）。"
	}
	if len(errs) > 0 {
		return biz.Invalid(errs)
	}
	if err := s.ensureRules(ctx); err != nil {
		return err
	}
	if in.Version == 0 {
		// 設定の行がまだ無かった連携元（既定値を表示していた）は、いま作った行（版 1）を変える
		in.Version = 1
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            UPDATE deadline_rule SET lead_days = ?, repeat_days = ?, notify_admins = ?, notify_assignee = ?, enabled = ?,
                updated_at = ?, updated_by = ?, version = version + 1
            WHERE source = ? AND version = ?`,
			in.LeadDays, in.RepeatDays, boolInt(in.NotifyAdmins), boolInt(in.NotifyAssignee), boolInt(in.Enabled),
			timeutil.NowString(), actor.UserID, in.Source, in.Version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrConflict
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "deadline_rule", 0,
			fmt.Sprintf("期限通知「%s」の設定を変更しました（%d 日前から）", src.Label, in.LeadDays),
			map[string]any{"source": in.Source, "lead_days": in.LeadDays, "repeat_days": in.RepeatDays,
				"notify_admins": in.NotifyAdmins, "notify_assignee": in.NotifyAssignee, "enabled": in.Enabled}))
	})
}

// ---------------------------------------------------------------------------
// 見回り
// ---------------------------------------------------------------------------

// ScanResult は 1 回の見回りの結果。
type ScanResult struct {
	Created  int `json:"created"`
	Notified int `json:"notified"`
	Closed   int `json:"closed"`
}

// Scan は連携元を調べて期限の一覧を更新し、担当者と管理者へ知らせる。
// 何度呼んでも、同じものを同じ日に二度知らせない。1 つの連携元で失敗しても、ほかの連携元は続ける。
func (s *Service) Scan(ctx context.Context) (ScanResult, error) {
	var total ScanResult
	enabled, err := modules.EnabledSet(ctx, s.db.Read())
	if err != nil {
		return total, err
	}
	if !enabled[modules.Deadline] {
		return total, nil
	}
	if err := s.ensureRules(ctx); err != nil {
		return total, err
	}
	rules, err := loadRuleRows(ctx, s.db.Read())
	if err != nil {
		return total, err
	}
	today := s.today()
	var errs []error
	for _, src := range Sources() {
		rule, ok := rules[src.Code]
		if !ok || !rule.Enabled || !enabled[src.Module] || src.Collect == nil {
			continue
		}
		var r ScanResult
		err := s.db.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			r, err = scanSource(ctx, tx, src, rule, today)
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src.Label, err))
			continue
		}
		total.Created += r.Created
		total.Notified += r.Notified
		total.Closed += r.Closed
	}
	return total, errors.Join(errs...)
}

type openItem struct {
	id       int64
	sourceID int64
	due      string
	title    string
	link     string
	assignee sql.NullInt64
	last     string
	status   string
	// roles は知らせる役割のコード（カンマ区切り。通知の決まりの「役割あて」）
	roles string
}

func loadOpenItems(ctx context.Context, tx *sql.Tx, source string) ([]openItem, error) {
	rows, err := tx.QueryContext(ctx, `
        SELECT id, source_id, due_on, title, link_path, assignee_employee_id, COALESCE(last_notified_on, ''), status, recipient_roles
        FROM deadline_item WHERE source = ? AND status IN ('open', 'snoozed') ORDER BY due_on, id`, source)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []openItem
	for rows.Next() {
		var o openItem
		if err := rows.Scan(&o.id, &o.sourceID, &o.due, &o.title, &o.link, &o.assignee, &o.last, &o.status, &o.roles); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func scanSource(ctx context.Context, tx *sql.Tx, src Source, rule Rule, today string) (ScanResult, error) {
	var res ScanResult
	dues, err := src.Collect(ctx, tx, addDays(today, rule.LeadDays))
	if err != nil {
		return res, err
	}
	now := timeutil.NowString()
	current := map[string]bool{}
	for _, d := range dues {
		current[itemKey(d.SourceID, d.DueOn)] = true
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM deadline_item WHERE source = ? AND source_id = ? AND due_on = ?`,
			src.Code, d.SourceID, d.DueOn).Scan(&id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO deadline_item (source, source_id, due_on, title, link_path, assignee_employee_id, recipient_roles, status, created_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, 'open', ?)`,
				src.Code, d.SourceID, d.DueOn, d.Title, d.LinkPath, nz(d.AssigneeEmployeeID), strings.Join(d.RoleCodes, ","), now); err != nil {
				return res, err
			}
			res.Created++
		case err != nil:
			return res, err
		default:
			// 件名・担当・知らせる役割は元の記録（と通知の決まり）に合わせる。自動で外したものが、再び期限の対象になったら戻す。
			//
			// **変わっていない行は書かない。**見回りは 1 時間ごとに動くので、
			// そのままでは開いている期限を毎回すべて書き直すことになる
			// （SQLite では書くほど WAL が伸び、同期も増える。2026-09-27 の軽量化）。
			// 書いたあとの中身は、条件を付ける前とまったく同じ
			roles := strings.Join(d.RoleCodes, ",")
			if _, err := tx.ExecContext(ctx, `
                UPDATE deadline_item SET title = ?, link_path = ?, assignee_employee_id = ?, recipient_roles = ?,
                    status = CASE WHEN status = 'done' AND completed_by IS NULL THEN 'open' ELSE status END,
                    completed_at = CASE WHEN status = 'done' AND completed_by IS NULL THEN NULL ELSE completed_at END
                WHERE id = ?
                  AND (title <> ? OR link_path <> ? OR assignee_employee_id IS NOT ? OR recipient_roles <> ?
                       OR (status = 'done' AND completed_by IS NULL))`,
				d.Title, d.LinkPath, nz(d.AssigneeEmployeeID), roles, id,
				d.Title, d.LinkPath, nz(d.AssigneeEmployeeID), roles); err != nil {
				return res, err
			}
		}
	}

	// 元の記録が片付いた・期限が変わったものは、一覧から外す（完了した人は空のまま = 自動）
	open, err := loadOpenItems(ctx, tx, src.Code)
	if err != nil {
		return res, err
	}
	for _, o := range open {
		if current[itemKey(o.sourceID, o.due)] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deadline_item SET status = 'done', completed_at = ?, completed_by = NULL, snoozed_until = NULL WHERE id = ?`,
			now, o.id); err != nil {
			return res, err
		}
		res.Closed++
	}

	// 延期の日が来たものを戻す
	if _, err := tx.ExecContext(ctx, `UPDATE deadline_item SET status = 'open', snoozed_until = NULL
        WHERE source = ? AND status = 'snoozed' AND snoozed_until <= ?`, src.Code, today); err != nil {
		return res, err
	}

	open, err = loadOpenItems(ctx, tx, src.Code)
	if err != nil {
		return res, err
	}
	for _, o := range open {
		if o.status != "open" || !needNotify(o.last, o.due, today, rule.RepeatDays) {
			continue
		}
		title, severity := noticeTitle(src.Label, o.title, o.due, today)
		id := o.id
		msg := notify.New{
			Kind: KindDeadline, Severity: severity, Title: title,
			Body:         fmt.Sprintf("期限は %s です。対応が済んだら「期限通知」の画面で「完了」にしてください。", jpDate(o.due)),
			LinkPath:     o.link,
			SourceModule: modules.Deadline, SourceType: "deadline_item", SourceID: &id,
			// 「お知らせの宛先」で追加した人にも届ける（見る権限と範囲は notifyrule / CanSeeItem で確かめる）
			Category: CategoryPrefix + src.Code,
		}
		if rule.NotifyAssignee && o.assignee.Valid {
			ids, err := userIDsOf(ctx, tx, o.assignee.Int64)
			if err != nil {
				return res, err
			}
			msg.UserIDs = ids
		}
		// 役割あて（通知の決まり）は「担当の人」と同じ扱い。その役割の人のうち、元の記録を見られる人にだけ届ける
		if rule.NotifyAssignee && o.roles != "" {
			ids, err := roleRecipients(ctx, tx, strings.Split(o.roles, ","), o.id)
			if err != nil {
				return res, err
			}
			msg.UserIDs = append(msg.UserIDs, ids...)
		}
		if rule.NotifyAdmins {
			msg.RoleCodes = []string{"admin"}
		}
		if _, err := notify.Create(ctx, tx, msg); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deadline_item SET last_notified_on = ? WHERE id = ?`, today, o.id); err != nil {
			return res, err
		}
		res.Notified++
	}
	return res, nil
}

// needNotify は、きょう知らせるかを決める。
//   - まだ一度も知らせていない
//   - 期限の当日を過ぎたのに、期限の日より前にしか知らせていない（当日・期限切れにもう一度）
//   - 知らせ直す間隔（日）が過ぎた
func needNotify(last, due, today string, repeatDays int) bool {
	if last == "" {
		return true
	}
	if last >= today {
		return false
	}
	if due <= today && last < due {
		return true
	}
	return repeatDays > 0 && last <= addDays(today, -repeatDays)
}

func noticeTitle(label, title, due, today string) (string, string) {
	days := daysBetween(today, due)
	switch {
	case days < 0:
		return fmt.Sprintf("【期限切れ】%s: %s（%s・%d 日過ぎています）", label, title, jpDate(due), -days), notify.SeverityCritical
	case days == 0:
		return fmt.Sprintf("【きょうまで】%s: %s", label, title), notify.SeverityWarn
	default:
		return fmt.Sprintf("【あと %d 日】%s: %s（%s まで）", days, label, title, jpDate(due)), notify.SeverityWarn
	}
}

func userIDsOf(ctx context.Context, q store.Queryer, employeeID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM app_user WHERE employee_id = ?`, employeeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// roleRecipients は、役割 codes を持つ有効な利用者のうち、期限の一覧の 1 件（itemID）の元の記録を見られる人を返す。
// 見られない人には、件名（台帳の名前・番号）も届けない。
func roleRecipients(ctx context.Context, q store.Queryer, codes []string, itemID int64) ([]int64, error) {
	placeholders := make([]string, 0, len(codes))
	args := make([]any, 0, len(codes))
	for _, c := range codes {
		if c = strings.TrimSpace(c); c != "" {
			placeholders = append(placeholders, "?")
			args = append(args, c)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `
        SELECT DISTINCT u.id FROM app_user u
        JOIN user_role ur ON ur.user_id = u.id
        JOIN role r ON r.id = ur.role_id AND r.deleted_at IS NULL
        WHERE u.is_active = 1 AND u.deleted_at IS NULL AND r.code IN (`+strings.Join(placeholders, ",")+`)
        ORDER BY u.id`, args...)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range ids {
		p, err := rbac.LoadPrincipal(ctx, q, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		ok, err := CanSeeItem(ctx, q, p, itemID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, id)
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 一覧と操作
// ---------------------------------------------------------------------------

// Item は期限の一覧の 1 件。
type Item struct {
	ID                 int64  `json:"id"`
	Source             string `json:"source"`
	SourceLabel        string `json:"source_label"`
	SourceID           int64  `json:"source_id"`
	DueOn              string `json:"due_on"`
	DueText            string `json:"due_text"`
	Title              string `json:"title"`
	LinkPath           string `json:"link_path"`
	Status             string `json:"status"`
	StatusLabel        string `json:"status_label"`
	SnoozedUntil       string `json:"snoozed_until"`
	LastNotifiedOn     string `json:"last_notified_on"`
	AssigneeEmployeeID *int64 `json:"assignee_employee_id"`
	AssigneeName       string `json:"assignee_name"`
	DaysLeft           int    `json:"days_left"`
	// Level は overdue（期限切れ）/ today（きょう）/ soon（7 日以内）/ later
	Level       string `json:"level"`
	CompletedAt string `json:"completed_at"`
	// AutoClosed は、元の記録が片付いた・期限が変わったため自動で外したもの
	AutoClosed bool `json:"auto_closed"`
}

// Filter は一覧の条件。
type Filter struct {
	// Sources は見られる連携元（空なら何も返さない）
	Sources []string
	// Scopes は連携元ごとの範囲の条件（ScopesFor で作る）
	Scopes map[string]Cond
	// Status は active（既定: 未対応と延期中）/ done / all
	Status             string
	AssigneeEmployeeID int64
	Limit              int
	// Offset は読み飛ばす件数（ページ送り。0 なら先頭から）
	Offset int
	// Sort は並べ替えの指定（ListSort の項目。ゼロ値は状態ごとのいつもの並び順）。見られる範囲の条件は変えない
	Sort SortSpec
	// SelfOnly・Self は Visible と同じ（期限の一覧を見る権限の範囲が「自分のみ」なら、自分が担当の期限だけ）
	SelfOnly bool
	Self     int64
}

func level(days int) string {
	switch {
	case days < 0:
		return "overdue"
	case days == 0:
		return "today"
	case days <= 7:
		return "soon"
	}
	return "later"
}

// query は一覧の条件（見られる連携元・連携元ごとの範囲・状態・担当）と並び順を返す（Items と Count で同じ条件を使う）。
// 並べ替えの指定（Sort）は ORDER BY だけを変え、見られる範囲の条件（WHERE）には触れない。
func (f Filter) query() (where string, args []any, order string) {
	ph := strings.TrimSuffix(strings.Repeat("?,", len(f.Sources)), ",")
	conds := []string{"i.source IN (" + ph + ")"}
	for _, x := range f.Sources {
		args = append(args, x)
	}
	order = ListSort.OrderBy(f.Sort)
	switch f.Status {
	case "done":
		conds = append(conds, "i.status = 'done'")
		order = doneListSort.OrderBy(f.Sort)
	case "all":
	default:
		conds = append(conds, "i.status IN ('open', 'snoozed')")
	}
	if f.AssigneeEmployeeID > 0 {
		conds = append(conds, "i.assignee_employee_id = ?")
		args = append(args, f.AssigneeEmployeeID)
	}
	sw, swArgs := scopeWhere(f.Scopes)
	conds = append(conds, sw)
	args = append(args, swArgs...)
	me, meArgs := selfWhere(f.SelfOnly, f.Self)
	conds = append(conds, me)
	args = append(args, meArgs...)
	return strings.Join(conds, " AND "), args, order
}

// Count は一覧の条件に合う期限の件数を返す（ページ送り用。並べ替え・Limit・Offset は見ない）。
func (s *Service) Count(ctx context.Context, f Filter) (int, error) {
	if len(f.Sources) == 0 {
		return 0, nil
	}
	where, args, _ := f.query()
	var n int
	err := s.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM deadline_item i LEFT JOIN employee e ON e.id = i.assignee_employee_id
        WHERE `+where, args...).Scan(&n)
	return n, err
}

// Items は期限の一覧を返す。並べ替え（Sort）とページ送り（Limit・Offset）は、見られる範囲の条件で絞ったうえで SQL で行う
// （同じ値が並んだときは ID で並べるので、ページをまたいでも抜けや重なりが出ない）。
func (s *Service) Items(ctx context.Context, f Filter) ([]Item, error) {
	out := []Item{}
	if len(f.Sources) == 0 {
		return out, nil
	}
	where, args, order := f.query()
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT i.id, i.source, i.source_id, i.due_on, i.title, i.link_path, i.status, COALESCE(i.snoozed_until, ''),
               COALESCE(i.last_notified_on, ''), i.assignee_employee_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               COALESCE(i.completed_at, ''), i.completed_by
        FROM deadline_item i LEFT JOIN employee e ON e.id = i.assignee_employee_id
        WHERE `+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	today := s.today()
	for rows.Next() {
		var it Item
		var assignee, completedBy sql.NullInt64
		if err := rows.Scan(&it.ID, &it.Source, &it.SourceID, &it.DueOn, &it.Title, &it.LinkPath, &it.Status, &it.SnoozedUntil,
			&it.LastNotifiedOn, &assignee, &it.AssigneeName, &it.CompletedAt, &completedBy); err != nil {
			return nil, err
		}
		if assignee.Valid {
			v := assignee.Int64
			it.AssigneeEmployeeID = &v
		}
		if src, ok := Lookup(it.Source); ok {
			it.SourceLabel = src.Label
		}
		it.StatusLabel = statusLabels[it.Status]
		it.DaysLeft = daysBetween(today, it.DueOn)
		it.Level = level(it.DaysLeft)
		it.DueText = jpDate(it.DueOn)
		it.AutoClosed = it.Status == "done" && !completedBy.Valid
		out = append(out, it)
	}
	return out, rows.Err()
}

// Counts は、見られる期限の未対応の件数と、そのうち期限切れの件数を返す（ホーム画面用）。
func (s *Service) Counts(ctx context.Context, v Visible) (open, overdue int, err error) {
	if len(v.Sources) == 0 {
		return 0, 0, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(v.Sources)), ",")
	args := []any{s.today()}
	for _, x := range v.Sources {
		args = append(args, x)
	}
	sw, swArgs := scopeWhere(v.Scopes)
	me, meArgs := selfWhere(v.SelfOnly, v.Self)
	err = s.db.Read().QueryRowContext(ctx, `
        SELECT COUNT(*), COALESCE(SUM(CASE WHEN i.due_on < ? THEN 1 ELSE 0 END), 0)
        FROM deadline_item i WHERE i.status = 'open' AND i.source IN (`+ph+`) AND `+sw+` AND `+me,
		append(append(args, swArgs...), meArgs...)...).Scan(&open, &overdue)
	return open, overdue, err
}

func loadItem(ctx context.Context, tx *sql.Tx, id int64, v Visible) (source, title, status string, err error) {
	var assignee sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT source, title, status, assignee_employee_id FROM deadline_item WHERE id = ?`, id).
		Scan(&source, &title, &status, &assignee)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", store.ErrNotFound
	}
	if err != nil {
		return "", "", "", err
	}
	// 自分が担当の期限だけを見られる人に、ほかの人の期限は「見つからない」とする
	if v.SelfOnly && (!assignee.Valid || assignee.Int64 != v.Self) {
		return "", "", "", store.ErrNotFound
	}
	for _, a := range v.Sources {
		if a != source {
			continue
		}
		// 元の記録を見られない人（ほかの部署の伝票など）には「見つからない」とする
		if c, ok := v.Scopes[source]; ok {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM deadline_item i WHERE i.id = ? AND (`+c.Clause+`)`,
				append([]any{id}, c.Args...)...).Scan(&n); err != nil {
				return "", "", "", err
			}
			if n == 0 {
				return "", "", "", store.ErrNotFound
			}
		}
		return source, title, status, nil
	}
	// 見られない連携元のものは「見つからない」とする
	return "", "", "", store.ErrNotFound
}

// Done は期限を完了にする（通知を止める）。
func (s *Service) Done(ctx context.Context, id int64, v Visible, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		_, title, status, err := loadItem(ctx, tx, id, v)
		if err != nil {
			return err
		}
		if status == "done" {
			return biz.State(CodeInvalidState, "この期限は、すでに完了になっています。", "画面を再読み込みしてください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deadline_item SET status = 'done', completed_at = ?, completed_by = ?, snoozed_until = NULL WHERE id = ?`,
			timeutil.NowString(), actor.UserID, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "deadline_item", id, "期限「"+title+"」を完了にしました", nil))
	})
}

// Snooze は期限の通知を until まで延ばす。
func (s *Service) Snooze(ctx context.Context, id int64, until string, v Visible, actor biz.Actor) error {
	today := s.today()
	if _, err := time.Parse(timeutil.DateLayout, until); err != nil || len(until) != 10 || until <= today || until > addDays(today, 90) {
		return biz.InvalidField("until", "延ばす日は、あすから 90 日後までで選んでください。")
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		_, title, status, err := loadItem(ctx, tx, id, v)
		if err != nil {
			return err
		}
		if status == "done" {
			return biz.State(CodeInvalidState, "完了した期限は延ばせません。", "「未対応に戻す」を使ってください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deadline_item SET status = 'snoozed', snoozed_until = ? WHERE id = ?`, until, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "deadline_item", id,
			fmt.Sprintf("期限「%s」の通知を %s まで延ばしました", title, jpDate(until)), nil))
	})
}

// Reopen は完了・延期した期限を未対応に戻す。
func (s *Service) Reopen(ctx context.Context, id int64, v Visible, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		_, title, status, err := loadItem(ctx, tx, id, v)
		if err != nil {
			return err
		}
		if status == "open" {
			return biz.State(CodeInvalidState, "この期限は、すでに未対応です。", "画面を再読み込みしてください。")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deadline_item SET status = 'open', snoozed_until = NULL, completed_at = NULL, completed_by = NULL WHERE id = ?`,
			id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionUpdate, "deadline_item", id, "期限「"+title+"」を未対応に戻しました", nil))
	})
}
