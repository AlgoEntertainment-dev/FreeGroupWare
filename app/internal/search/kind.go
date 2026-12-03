package search

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gyomu/app/internal/approval"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/documents"
	"gyomu/app/internal/links"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/notify"
	"gyomu/app/internal/opsscope"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// ---------------------------------------------------------------------------
// 種類（検索の対象の業務の記録）の登録
//
// 種類を足すとき（社内メールなど）は、次の 2 つだけでよい:
//   1. Register(Kind{...}) … 索引に入れる列（Build）と、見る権限の条件（Visible）を名指しする
//   2. マイグレーションで、その表に AFTER INSERT/UPDATE/DELETE の trigger を置き、search_queue(kind, record_id) に積む
// 索引に無い種類（Version が記録と違う種類）は、起動のときに、その種類だけ作り直す。
// ---------------------------------------------------------------------------

// Kind は検索の対象の 1 種類。
type Kind struct {
	// Name は種類の名前（表の名前と同じにする。search_queue.kind・attachment.owner_type と同じ値）
	Name string
	// Label は画面に出す名前
	Label string
	// Table・Alias は、見る権限を確かめる表と、その別名（Visible の条件はこの別名で書く）
	Table string
	Alias string
	// Order は画面の並び（小さいほど先）
	Order int
	// Modules は、この種類を探すのに有効でなければならない機能（すべて）
	Modules []string
	// Perms は、この種類を探すのに要る権限（どれか 1 つ）。細かい範囲は Visible で絞る
	Perms []string
	// Version は、索引に入れる内容の版。Build を変えたら上げる（その種類だけ作り直す）
	Version int
	// SoftDelete は、表に deleted_at があり、削除済み（ごみ箱）を探せる種類
	SoftDelete bool
	// OwnTrash は、ごみ箱を人ごとに持つ種類（社内メールの箱の行）。SoftDelete は使わず（索引の deleted は使わない）、
	// Visible が Env.IncludeDeleted() を見て本人のごみ箱の分を足す。本人のごみ箱は本人のデータなので、「削除済みを含む」は
	// trash.item:read が無くても選べる（そのときも、SoftDelete の種類の削除済みは出さない）
	OwnTrash bool
	// IDOnly は、見る権限の条件（Visible・Unread）を元の ID（Alias.id）だけで書ける種類。確かめるときに Table の行を読まず、
	// 候補の ID をそのまま別名の id として条件に通す（本文のような大きな行を 1 件ずつ読まない。社内メールの箱の行の索引だけで確かめる）。
	// SoftDelete・AuthFrom とは使えない
	IDOnly bool
	// AuthFrom は、見る権限の条件で使う結合（引数を持たない。例: JOIN employee e ON e.id = x.employee_id）
	AuthFrom string
	// Visible は、見る人が見てよい記録の条件（Alias の表について。その種類の一覧の API と同じ決まり）
	Visible func(env *Env) (Pred, error)
	// Unread は、未読のものだけに絞る条件（未読の無い種類は nil。未読で絞るときは、nil の種類を探さない）
	Unread func(env *Env) (Pred, error)
	// VisibleIDs は、Visible（unread なら Unread も合わせた条件）と同じ決まりを、見る人が見てよい元の ID の一覧を返す問い合わせで書いたもの
	// （IDOnly の種類だけ。nil なら使わない）。候補がとても多いとき（多くのメールに当たる語）に、候補を 1 件ずつ確かめる代わりに、
	// 見る人の分を 1 回で読んで候補と突き合わせる（見る人の箱の行の索引を順に読むだけ）。
	// Visible・Unread と同じ結果になることを、試験で確かめる（TestMailVisibleIDsMatchVisible）
	VisibleIDs func(env *Env, unread bool) (IDSetQuery, error)
	// Build は、sel の記録を読み、索引に入れる形にする（列は名指しで選ぶ。秘密の列を読まない）
	Build func(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error)
	// Adjust は、見る人に合わせて、結果の行き先などを直す（nil なら直さない）
	Adjust func(env *Env, d *Doc)
	// Refs は、ほかの表の名前（お客様・社員など）が変わったときに、作り直すこの種類の記録の探し方
	Refs []Ref
	// Statuses は、状態の絞り込みの選択肢
	Statuses []Option
	// Facets は、この種類で意味のある絞り込み（department・staff・date・status・amount・creator・attachment・number・unread）
	Facets []string
}

// Ref は、参照している表の名前が変わったときの作り直しの探し方。
// SQL は、参照している表の ID の JSON の配列（? 1 つ）から、この種類の記録の ID を返す。
type Ref struct {
	Source string
	SQL    string
}

// Option は選択肢。
type Option struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// Pred は、見る権限の条件（SQL の式と引数）。
type Pred struct {
	Where string
	Args  []any
}

// IDSetQuery は、元の ID を 1 列で返す問い合わせ（引数は Args で別に渡す）。
type IDSetQuery struct {
	SQL  string
	Args []any
}

func allRows() Pred { return Pred{Where: "1=1"} }
func noRows() Pred  { return Pred{Where: "1=0"} }
func (p Pred) and(o Pred) Pred {
	return Pred{Where: "(" + p.Where + ") AND (" + o.Where + ")", Args: append(append([]any{}, p.Args...), o.Args...)}
}

var (
	regMu    sync.RWMutex
	registry = map[string]*Kind{}
	// ordered は Kinds() の控え（画面の並び。登録で作り直す。検索のたびに並べ直さない）
	ordered []*Kind
	nameRE  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Register は種類を登録する（パッケージの初期化で呼ぶ）。定義の誤りは起動の前に止める。
func Register(k Kind) {
	if !nameRE.MatchString(k.Name) || !nameRE.MatchString(k.Table) || !nameRE.MatchString(k.Alias) {
		panic("search: 種類の名前・表・別名が正しくありません: " + k.Name)
	}
	if k.Build == nil || k.Visible == nil || k.Label == "" {
		panic("search: 種類の定義が足りません: " + k.Name)
	}
	if k.IDOnly && (k.SoftDelete || k.AuthFrom != "") {
		panic("search: IDOnly の種類は SoftDelete・AuthFrom と使えません: " + k.Name)
	}
	if k.VisibleIDs != nil && !k.IDOnly {
		panic("search: VisibleIDs は IDOnly の種類だけで使えます: " + k.Name)
	}
	if k.Version <= 0 {
		k.Version = 1
	}
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := registry[k.Name]; dup {
		panic("search: 種類が重なっています: " + k.Name)
	}
	kk := k
	registry[k.Name] = &kk
	ordered = nil
}

// Kinds は、登録されている種類を画面の並びで返す（返した並びは、呼び出し側で変えてよい写し）。
func Kinds() []*Kind {
	regMu.RLock()
	o := ordered
	regMu.RUnlock()
	if o == nil {
		regMu.Lock()
		if ordered == nil {
			out := make([]*Kind, 0, len(registry))
			for _, k := range registry {
				out = append(out, k)
			}
			sort.Slice(out, func(i, j int) bool {
				if out[i].Order != out[j].Order {
					return out[i].Order < out[j].Order
				}
				return out[i].Name < out[j].Name
			})
			ordered = out
		}
		o = ordered
		regMu.Unlock()
	}
	return append([]*Kind(nil), o...)
}

// kindByName は種類を名前で探す（無ければ nil）。
func kindByName(name string) *Kind {
	regMu.RLock()
	defer regMu.RUnlock()
	return registry[name]
}

// ---------------------------------------------------------------------------
// 索引に入れる形
// ---------------------------------------------------------------------------

// Doc は、索引に入れる業務の記録 1 件と、結果に出す項目。
type Doc struct {
	Kind         string
	ID           int64
	Number       string
	Title        string
	Counterparty string
	Staff        string
	StaffID      *int64
	DeptID       *int64
	Department   string
	Date         string
	Status       string
	StatusLabel  string
	Amount       *int64
	CreatorID    *int64
	HasAttach    bool
	Deleted      bool
	UpdatedAt    string
	Link         string
	// Skip は、索引に入れない記録（削除済みの記録など。索引にあれば消す）
	Skip bool
	// Ref は、行き先を見る人で変えるときなどに使う補助の ID（案件の ID など）
	Ref int64
	// Fields は、探せる項目（名前と元の文）。ここに無い列は索引に入らない
	Fields []Field
}

// Field は探せる項目 1 つ。
type Field struct {
	Label string `json:"l"`
	Text  string `json:"t"`
}

// add は、空でない文を空白でつないで項目を足す。
func (d *Doc) add(label string, parts ...string) {
	var keep []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			keep = append(keep, p)
		}
	}
	if len(keep) == 0 {
		return
	}
	text := strings.Join(keep, " ")
	if len(text) > maxFieldBytes {
		text = cutBytes(text, maxFieldBytes)
	}
	d.Fields = append(d.Fields, Field{Label: label, Text: text})
}

// maxFieldBytes は、1 つの項目の文の長さの上限（とても長いメモで索引を大きくしすぎない）。
const maxFieldBytes = 32 << 10

func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// foldedBody は、索引に入れる文（そろえた項目を改行でつないだもの）。
func (d *Doc) foldedBody() string {
	parts := make([]string, 0, len(d.Fields))
	for _, f := range d.Fields {
		parts = append(parts, Fold(f.Text))
	}
	return strings.Join(parts, "\n")
}

// ---------------------------------------------------------------------------
// 読む記録の選び方
// ---------------------------------------------------------------------------

// Selector は、Build で読む記録（IDs のもの、または After より大きい ID を Limit 件）。
type Selector struct {
	IDs   []int64
	After int64
	Limit int
}

// sql は、別名 alias の表を選ぶ条件と、末尾（並び・件数）と引数を返す。
func (s Selector) sql(alias string) (where, tail string, args []any) {
	if s.Limit > 0 {
		return alias + ".id > ?", " ORDER BY " + alias + ".id LIMIT ?", []any{s.After, s.Limit}
	}
	return alias + ".id IN (SELECT value FROM json_each(?))", "", []any{idsJSON(s.IDs)}
}

// idsJSON は ID の JSON の配列を作る（SQL の値は、この 1 つの引数で渡す）。
func idsJSON(ids []int64) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	b.WriteByte(']')
	return b.String()
}

// selectDocs は、Build の元になる 1 つの問い合わせを実行する。query の WHERE に {SEL} を 1 つだけ書く（ほかの ? は使わない）。
func selectDocs(ctx context.Context, q store.Queryer, query, alias string, sel Selector, scan func(sc scanner) (*Doc, error)) ([]*Doc, error) {
	if sel.Limit <= 0 && len(sel.IDs) == 0 {
		return nil, nil
	}
	where, tail, args := sel.sql(alias)
	rows, err := q.QueryContext(ctx, strings.Replace(query, "{SEL}", where, 1)+tail, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Doc
	for rows.Next() {
		d, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(dest ...any) error }

// children は、子の表の行を、親の ID ごとにまとめて返す。query は「親の ID, 文の列…」を返し、? は json_each の 1 つだけ。
func children(ctx context.Context, q store.Queryer, query string, ids []int64, cols int) (map[int64][][]string, error) {
	out := map[int64][][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, query, idsJSON(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var parent int64
		vals := make([]sql.NullString, cols)
		dest := []any{&parent}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make([]string, cols)
		for i, v := range vals {
			row[i] = v.String
		}
		out[parent] = append(out[parent], row)
	}
	return out, rows.Err()
}

// joinRows は、子の行を 1 つの文にする（列は空白、行は「／」でつなぐ。長すぎれば切る）。
func joinRows(rows [][]string, f func(row []string) []string) string {
	var parts []string
	size := 0
	for _, r := range rows {
		cols := r
		if f != nil {
			cols = f(r)
		}
		var keep []string
		for _, c := range cols {
			if c = strings.TrimSpace(c); c != "" {
				keep = append(keep, c)
			}
		}
		if len(keep) == 0 {
			continue
		}
		s := strings.Join(keep, " ")
		size += len(s)
		if size > maxFieldBytes {
			break
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ／ ")
}

// docIDs は Doc の ID の並び。
func docIDs(docs []*Doc) []int64 {
	out := make([]int64, len(docs))
	for i, d := range docs {
		out[i] = d.ID
	}
	return out
}

// markAttachments は、添付ファイルのある記録に印を付ける（ownerType は attachment.owner_type）。
func markAttachments(ctx context.Context, q store.Queryer, ownerType string, docs []*Doc) error {
	if len(docs) == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT owner_id FROM attachment
        WHERE owner_type = ? AND deleted_at IS NULL AND owner_id IN (SELECT value FROM json_each(?))`, ownerType, idsJSON(docIDs(docs)))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	has := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		has[id] = true
	}
	for _, d := range docs {
		d.HasAttach = has[d.ID]
	}
	return rows.Err()
}

// nid は NULL にもなる ID を *int64 にする。
func nid(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}

func i64p(v int64) *int64 { return &v }

// jstDate は、UTC の日時（RFC3339）を日本時間の日付にする（日付だけの値はそのまま）。
func jstDate(ts string) string {
	ts = strings.TrimSpace(ts)
	if len(ts) == 10 {
		return ts
	}
	if t, err := timeutil.Parse(ts); err == nil {
		return t.In(timeutil.JST).Format(timeutil.DateLayout)
	}
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

// safeLink は、画面の中の行き先（/ で始まり、// で始まらない）だけを通す。ほかは fallback。
func safeLink(p, fallback string) string {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.ContainsAny(p, "\\\r\n") {
		return p
	}
	return fallback
}

func linkf(format string, a ...any) string { return fmt.Sprintf(format, a...) }

// ---------------------------------------------------------------------------
// 見る人（1 回の検索の中で、権限から作った範囲を覚えておく）
// ---------------------------------------------------------------------------

// Providers は、見る権限の条件のうち、HTTP 層（server）が持っている決まりを渡す口。
// どれも一覧・詳細・お知らせで使っているものと同じ関数を渡す（同じ決まりにするため）。nil なら、その種類は何も見せない。
type Providers struct {
	// ApprovalViewer は、申請の一覧・詳細・お知らせで使う「見る人」（server.approvalViewer）
	ApprovalViewer func(ctx context.Context, p *rbac.Principal) (approval.Viewer, error)
	// NotificationFilter は、お知らせの一覧で使う条件（server.notificationFilter。n は notification の別名）
	NotificationFilter func(ctx context.Context, p *rbac.Principal) (notify.Filter, error)
	// DeadlineVisible は、期限の一覧で使う条件（server.deadlineVisibleFor）
	DeadlineVisible func(ctx context.Context, p *rbac.Principal) (deadline.Visible, error)
	// ScheduleDelegation は、予定の代理で、p が中身を見られる他人の非公開の予定の条件
	// （ev は schedule_event の別名）。統合のときに入れる。nil なら代理は無い（privateEventDelegation を参照）
	ScheduleDelegation func(ctx context.Context, p *rbac.Principal) (Pred, error)
}

// Env は、1 回の検索での見る人と、権限から作った範囲。
type Env struct {
	ctx     context.Context
	q       store.Queryer
	p       *rbac.Principal
	enabled map[string]bool
	svc     *Service
	memo    map[string]any
	now     time.Time
	// includeDeleted は、この検索で「削除済みを含む」を選んだか（選べるかは Search が先に確かめる）
	includeDeleted bool
}

// IncludeDeleted は、この検索で「削除済みを含む」を選んだか。
// 本人ごとのごみ箱を持つ種類（OwnTrash。社内メール）は SoftDelete を使わず、Visible の中でこれを見て、本人のごみ箱の分を足す。
// 本人のごみ箱は本人のデータなので、trash.item:read が無くても true になる（SoftDelete の種類の削除済みは、その権限がある人だけ）。
func (e *Env) IncludeDeleted() bool { return e.includeDeleted }

// Principal は見る人を返す。
func (e *Env) Principal() *rbac.Principal { return e.p }

// Context は検索の context を返す。
func (e *Env) Context() context.Context { return e.ctx }

// Queryer は業務の DB（読み取り）を返す。
func (e *Env) Queryer() store.Queryer { return e.q }

// can は権限を持つか。
func (e *Env) can(perm string) bool { return e.p != nil && e.p.Has(perm) }

// selfEmployee は見る人の社員 ID（ひも付いていなければ -1。どの行とも一致しない）。
func (e *Env) selfEmployee() int64 {
	if e.p != nil && e.p.EmployeeID != nil {
		return *e.p.EmployeeID
	}
	return -1
}

func (e *Env) remember(key string, fn func() (any, error)) (any, error) {
	if v, ok := e.memo[key]; ok {
		return v, nil
	}
	v, err := fn()
	if err != nil {
		return nil, err
	}
	e.memo[key] = v
	return v, nil
}

// sales は、販売のデータを perm の権限で扱える範囲（salesscope。一覧と同じ）。
func (e *Env) sales(perm string) (salesscope.Access, error) {
	v, err := e.remember("sales:"+perm, func() (any, error) { return salesscope.For(e.ctx, e.q, e.p, perm) })
	if err != nil {
		return salesscope.None(), err
	}
	return v.(salesscope.Access), nil
}

// ops は、ものづくり・管理の記録を perm の権限で扱える範囲（opsscope。一覧と同じ）。
func (e *Env) ops(perm string) (opsscope.Access, error) {
	v, err := e.remember("ops:"+perm, func() (any, error) { return opsscope.For(e.ctx, e.q, e.p, perm) })
	if err != nil {
		return opsscope.None(), err
	}
	return v.(opsscope.Access), nil
}

// projectRefs は、ほかの記録（作業時間など）に載せる案件の番号・名前を見てよい範囲
// （案件の機能を会社で使っていて、案件を見る権限の範囲。一覧・詳しい画面と同じ）。
func (e *Env) projectRefs() (opsscope.Access, error) {
	if !e.enabled[modules.Project] {
		return opsscope.None(), nil
	}
	return e.ops(rbac.PermProjectRead)
}

// opsPred は、ものづくり・管理の記録（別名 alias の k の種類）を perm の範囲に絞る条件。
func (e *Env) opsPred(perm string, k opsscope.Kind, alias string) (Pred, error) {
	a, err := e.ops(perm)
	if err != nil {
		return Pred{}, err
	}
	c, args := a.Clause(k, alias)
	return Pred{Where: c, Args: args}, nil
}

// vis は、perm の範囲（自分・部署・全社）を部署の条件にしたもの（権限が無ければ何も見えない範囲）。
func (e *Env) vis(perm string) (rbac.Visibility, error) {
	v, err := e.remember("vis:"+perm, func() (any, error) {
		scope, ok := e.p.Can(perm)
		if !ok {
			return rbac.Visibility{UserID: e.p.UserID}, nil
		}
		return e.p.Resolve(e.ctx, e.q, scope)
	})
	if err != nil {
		return rbac.Visibility{}, err
	}
	return v.(rbac.Visibility), nil
}

// documents は、共有資料の見える範囲（一覧と同じ documents.ResolveAccess）。
func (e *Env) documents() (documents.Access, error) {
	v, err := e.remember("documents", func() (any, error) { return documents.ResolveAccess(e.ctx, e.q, e.p) })
	if err != nil {
		return documents.Access{}, err
	}
	return v.(documents.Access), nil
}

// links は、リンクの見える範囲（一覧と同じ links.ResolveAccess）。
func (e *Env) links() (links.Access, error) {
	v, err := e.remember("links", func() (any, error) { return links.ResolveAccess(e.ctx, e.q, e.p) })
	if err != nil {
		return links.Access{}, err
	}
	return v.(links.Access), nil
}

// pred は、種類の見る権限の条件（1 回の検索で 1 回だけ作る）。
func (e *Env) pred(k *Kind) (Pred, error) {
	v, err := e.remember("pred:"+k.Name, func() (any, error) { return k.Visible(e) })
	if err != nil {
		return Pred{}, err
	}
	return v.(Pred), nil
}
