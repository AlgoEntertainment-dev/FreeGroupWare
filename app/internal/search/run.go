package search

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/rbac"
)

// Request は検索の依頼（POST /api/search の本文。検索語は URL に載せない）。
type Request struct {
	Q string `json:"q"`
	// Kinds は探す種類（空ならすべて）
	Kinds []string `json:"kinds"`
	// Page・PerPage は種類ごとのページ（どの種類にも同じページを使う）
	Page    int     `json:"page"`
	PerPage int     `json:"per_page"`
	Filters Filters `json:"filters"`
}

// Filters は絞り込み。
type Filters struct {
	DepartmentID    int64  `json:"department_id"`
	StaffEmployeeID int64  `json:"staff_employee_id"`
	CreatorUserID   int64  `json:"creator_user_id"`
	DateFrom        string `json:"date_from"`
	DateTo          string `json:"date_to"`
	Status          string `json:"status"`
	IncludeDeleted  bool   `json:"include_deleted"`
	HasAttachment   bool   `json:"has_attachment"`
	AmountMin       *int64 `json:"amount_min"`
	AmountMax       *int64 `json:"amount_max"`
	Number          string `json:"number"`
	// Unread は未読のものだけ（未読のある種類だけを探す。お知らせ・掲示板・社内メール）
	Unread bool `json:"unread"`
}

// Result は検索の結果。
type Result struct {
	Terms   []string   `json:"terms"`
	Ignored []string   `json:"ignored_terms"`
	Index   IndexState `json:"index"`
	Groups  []Group    `json:"groups"`
	// Total は、見られるものの件数の合計（種類ごとの件数の和）
	Total int `json:"total"`
}

// Group は、1 つの種類の結果。
type Group struct {
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Total   int    `json:"total"`
	Capped  bool   `json:"capped"`
	Page    int    `json:"page"`
	PerPage int    `json:"per_page"`
	Items   []Item `json:"items"`
}

// Item は結果の 1 件（業務の DB のいまの記録から作る）。
type Item struct {
	Kind          string    `json:"kind"`
	ID            int64     `json:"id"`
	Number        string    `json:"number"`
	Title         string    `json:"title"`
	TitleSegments []Segment `json:"title_segments"`
	Counterparty  string    `json:"counterparty"`
	Staff         string    `json:"staff"`
	Department    string    `json:"department"`
	Date          string    `json:"date"`
	Status        string    `json:"status"`
	StatusLabel   string    `json:"status_label"`
	Amount        *int64    `json:"amount"`
	Deleted       bool      `json:"deleted"`
	HasAttachment bool      `json:"has_attachment"`
	UpdatedAt     string    `json:"updated_at"`
	Link          string    `json:"link"`
	MatchedFields []string  `json:"matched_fields"`
	SnippetField  string    `json:"snippet_field"`
	Snippet       []Segment `json:"snippet"`
}

// InputError は、依頼の中身の誤り（400）。
type InputError struct {
	Field   string
	Message string
	Remedy  string
}

func (e *InputError) Error() string { return e.Message }

func inputError(err error) error {
	switch {
	case errors.Is(err, ErrQueryEmpty):
		return &InputError{"q", "検索する言葉を入れてください。", "2 文字以上の言葉を入れて、もう一度探してください。"}
	case errors.Is(err, ErrQueryTooLong):
		return &InputError{"q", "検索する言葉が長すぎます（200 文字まで）。", "言葉を短くして、もう一度探してください。"}
	case errors.Is(err, ErrQueryTooMany):
		return &InputError{"q", "検索する言葉が多すぎます（空白で区切って 8 つまで）。", "言葉を減らして、もう一度探してください。"}
	case errors.Is(err, ErrQueryTooShort):
		return &InputError{"q", "1 文字の言葉では探せません。", "2 文字以上の言葉で探してください（例: 「山田」「見積」）。"}
	}
	return err
}

var dateRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// normalize は、依頼の値を確かめ、既定値を入れる。
func (r *Request) normalize() error {
	for _, name := range r.Kinds {
		if kindByName(name) == nil {
			return &InputError{"kinds", "探す種類の指定が正しくありません。", "画面を読み込み直してから、もう一度探してください。"}
		}
	}
	if r.Page == 0 {
		r.Page = 1
	}
	if r.Page < 1 || r.Page > 1000 {
		return &InputError{"page", "ページの指定が正しくありません。", "最初のページから探し直してください。"}
	}
	if r.PerPage == 0 {
		r.PerPage = 5
		if len(r.Kinds) == 1 {
			r.PerPage = 20
		}
	}
	if r.PerPage < 1 || r.PerPage > 50 {
		return &InputError{"per_page", "1 ページの件数は 1〜50 件にしてください。", ""}
	}
	f := &r.Filters
	for _, d := range []*string{&f.DateFrom, &f.DateTo} {
		*d = strings.TrimSpace(*d)
		if *d == "" {
			continue
		}
		if _, err := time.Parse("2006-01-02", *d); err != nil || !dateRE.MatchString(*d) {
			return &InputError{"date", "日付の範囲が正しくありません。", "カレンダーから日付を選び直してください。"}
		}
	}
	if f.DateFrom != "" && f.DateTo != "" && f.DateFrom > f.DateTo {
		return &InputError{"date", "日付の範囲の始めが、終わりより後になっています。", "始めと終わりを入れ替えてください。"}
	}
	const maxAmount = 1_000_000_000_000_0
	for _, a := range []*int64{f.AmountMin, f.AmountMax} {
		if a != nil && (*a < -maxAmount || *a > maxAmount) {
			return &InputError{"amount", "金額の範囲が正しくありません。", ""}
		}
	}
	if f.AmountMin != nil && f.AmountMax != nil && *f.AmountMin > *f.AmountMax {
		return &InputError{"amount", "金額の範囲の下限が、上限より大きくなっています。", "下限と上限を入れ替えてください。"}
	}
	if f.DepartmentID < 0 || f.StaffEmployeeID < 0 || f.CreatorUserID < 0 {
		return &InputError{"filters", "絞り込みの指定が正しくありません。", ""}
	}
	f.Status = strings.TrimSpace(f.Status)
	f.Number = strings.TrimSpace(f.Number)
	if utf8.RuneCountInString(f.Status) > 40 || utf8.RuneCountInString(f.Number) > 60 {
		return &InputError{"filters", "絞り込みの値が長すぎます。", ""}
	}
	return nil
}

// matchDoc は、いまの記録が絞り込みに合うか（索引の値が古いときのために、結果に出す前にもう一度確かめる）。
func (f Filters) matchDoc(d *Doc) bool {
	eq := func(want int64, got *int64) bool { return want <= 0 || (got != nil && *got == want) }
	switch {
	case !eq(f.DepartmentID, d.DeptID), !eq(f.StaffEmployeeID, d.StaffID), !eq(f.CreatorUserID, d.CreatorID):
		return false
	case f.DateFrom != "" && (d.Date == "" || d.Date < f.DateFrom), f.DateTo != "" && (d.Date == "" || d.Date > f.DateTo):
		return false
	case f.Status != "" && d.Status != f.Status, f.HasAttachment && !d.HasAttach:
		return false
	case f.AmountMin != nil && (d.Amount == nil || *d.Amount < *f.AmountMin), f.AmountMax != nil && (d.Amount == nil || *d.Amount > *f.AmountMax):
		return false
	case f.Number != "" && !strings.Contains(Fold(d.Number), Fold(f.Number)):
		return false
	case !f.IncludeDeleted && d.Deleted:
		return false
	}
	return true
}

// Search は、見る人 p が見てよい記録だけを探す。
func (s *Service) Search(ctx context.Context, p *rbac.Principal, req Request) (*Result, error) {
	if p == nil {
		return nil, ErrUnavailable
	}
	q, err := ParseQuery(req.Q)
	if err != nil {
		return nil, inputError(err)
	}
	if err := req.normalize(); err != nil {
		return nil, err
	}
	j, err := s.open(ctx)
	if err != nil {
		return nil, err
	}
	s.launch(j)
	if s.disabledReason() != "" {
		return nil, ErrUnavailable
	}
	// 待ち時間＋処理時間の上限（過ぎたら、走っている問い合わせも context で止まる）。
	// **ここが総計 30 秒の数え始め**。枠を待つ前なので、待っていた時間もこの 30 秒に入る
	// （枠を待つ 5 秒は、この下の admit の中で、並んだところから数える）
	ctx, cancel := context.WithTimeout(ctx, maxTotal)
	defer cancel()
	tr := newTrace()
	ctx = withTrace(ctx, tr)
	// 同時に動かす検索は CPU の数まで（越えた分は来た順に待つ。同時に動かしすぎると、SQLite の中の鍵で待ち合って全体が遅くなる）
	t0 := tr.mark()
	release, err := s.admit(ctx)
	tr.addWait(t0)
	if err != nil {
		return nil, err
	}
	defer release()
	env, err := s.newEnv(ctx, p)
	if err != nil {
		return nil, err
	}
	kinds := s.searchKinds(env, req)
	// 「削除済みを含む」: 削除済み（ごみ箱）の記録は trash.item:read（rbac.PermTrashRead）を持つ人だけ。
	// ごみ箱を人ごとに持つ種類（社内メール。OwnTrash）は本人のごみ箱なので、その権限が無くても選べる。
	// 権限の無い人が選んだときは、本人のごみ箱の分だけを足し、SoftDelete の種類の削除済みは出さない
	canTrash := env.can(rbac.PermTrashRead)
	if req.Filters.IncludeDeleted && !canTrash && !anyOwnTrash(kinds) {
		return nil, ErrDeletedNotAllowed
	}
	env.includeDeleted = req.Filters.IncludeDeleted
	req.Filters.IncludeDeleted = req.Filters.IncludeDeleted && canTrash
	res := &Result{Terms: q.Terms, Ignored: q.Ignored, Groups: []Group{}, Index: s.indexState()}
	if res.Ignored == nil {
		res.Ignored = []string{}
	}
	if len(kinds) == 0 {
		return res, nil
	}
	t0 = tr.mark()
	if err := s.flush(ctx); err != nil {
		s.indexFailed(err)
		return nil, err
	}
	tr.addFlush(t0)
	// 反映のあとに、いま使っている索引を使い始める（切り替わっていても、新しい索引は切り替えの前の変更をすべて持つ）。
	// 1 回の検索は 1 つの索引だけを読む（作り直しの前後の索引の結果を混ぜない）
	ix := s.acquire()
	if ix == nil {
		if st := s.indexState(); st.State == "rebuilding" {
			res.Index = st
			return res, nil
		}
		return nil, ErrUnavailable
	}
	defer ix.release()
	cands, err := s.candidates(ctx, ix, q, kinds, req.Filters)
	if err != nil {
		s.indexFailed(err)
		return nil, scrub(err, q)
	}
	// 見る権限の確かめと結果は、1 つの読み取りの取引で読む（種類のあいだで、業務の DB の同じ時点を見る）
	tx, err := s.readPool().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	env.q = tx
	for _, k := range kinds {
		ids := cands[k.Name]
		if len(ids) == 0 {
			continue
		}
		t1 := tr.mark()
		allowed, capped, err := s.authorize(env, k, ids, req.Filters)
		if err != nil {
			return nil, err
		}
		tr.addAuthorize(k.Name, t1, len(ids), len(allowed), k.VisibleIDs != nil && len(ids) >= idSetMinCandidates)
		if len(allowed) == 0 {
			continue
		}
		g := Group{Kind: k.Name, Label: k.Label, Total: len(allowed), Capped: capped, Page: req.Page, PerPage: req.PerPage, Items: []Item{}}
		if start := (req.Page - 1) * req.PerPage; start < len(allowed) {
			t1 = tr.mark()
			if g.Items, err = s.present(env, k, q, allowed[start:min(start+req.PerPage, len(allowed))], req.Filters); err != nil {
				return nil, err
			}
			tr.addPresent(t1)
		}
		res.Groups = append(res.Groups, g)
		res.Total += g.Total
	}
	tr.log(len(res.Groups))
	return res, nil
}

// searchKinds は、依頼のうち見る人が探せる種類（機能・権限・未読の絞り込み）。
func (s *Service) searchKinds(env *Env, req Request) []*Kind {
	want := map[string]bool{}
	for _, k := range req.Kinds {
		want[k] = true
	}
	var out []*Kind
	for _, k := range Kinds() {
		if len(want) > 0 && !want[k.Name] {
			continue
		}
		if !env.canSearch(k) || (req.Filters.Unread && k.Unread == nil) {
			continue
		}
		out = append(out, k)
	}
	return out
}

// anyOwnTrash は、ごみ箱を人ごとに持つ種類（OwnTrash）が kinds にあるか。
func anyOwnTrash(kinds []*Kind) bool {
	for _, k := range kinds {
		if k.OwnTrash {
			return true
		}
	}
	return false
}

// authQuery は、候補の ID（json_each の ? 1 つで渡す）のうち、見る権限の条件 cond に合うものを返す問い合わせ（cond.Args はそのあとに渡す）。
// IDOnly の種類は、表の行を読まず、候補の ID をそのまま別名の id として条件に通す（大きな行を 1 件ずつ読まない）。
func authQuery(k *Kind, cond Pred, f Filters) string {
	a := k.Alias
	if k.IDOnly {
		return "SELECT " + a + ".id FROM (SELECT value AS id FROM json_each(?)) " + a + " WHERE (" + cond.Where + ")"
	}
	return authWhere(k, cond, f, a+".id IN (SELECT value FROM json_each(?))")
}

// authRangeQuery は、authQuery の「候補の ID を 1 件ずつ渡す」ところだけを「ID の範囲」に替えたもの
// （多くの記録に当たる語では、候補が ID の範囲にぎっしり詰まる）。
// 見る権限の条件（cond）・削除済みの扱いは authQuery とまったく同じで、絞り方だけが違う。
// 範囲に入るだけの余分な ID が返るので、呼ぶ側が候補と突き合わせて、候補にあるものだけを残す。
func authRangeQuery(k *Kind, cond Pred, f Filters) string {
	return authWhere(k, cond, f, k.Alias+".id BETWEEN ? AND ?")
}

// authWhere は、見る権限を確かめる問い合わせ（IDOnly でない種類。ID の絞り方 idCond だけが違う）。
func authWhere(k *Kind, cond Pred, f Filters, idCond string) string {
	a := k.Alias
	query := "SELECT " + a + ".id FROM " + k.Table + " " + a + " " + k.AuthFrom + " WHERE " + idCond
	if k.SoftDelete && !f.IncludeDeleted {
		query += " AND " + a + ".deleted_at IS NULL"
	}
	return query + " AND (" + cond.Where + ")"
}

// candidates は、索引から候補（種類ごとの元の ID。更新の新しい順）を出す。見る権限は、このあと業務の DB で確かめる。
// 語に当たる行（FTS）から先に読み、1 件ずつ doc（小さい表）を引く。並べ替え（更新日時の新しい順・ID の大きい順）は Go で行う
// （前は doc の元の文の入った大きな行を引き、SQLite の一時の B-tree で文字の並べ替えをしていて、多くの記録に当たる語で 1 回 0.2 秒かかっていた）。
func (s *Service) candidates(ctx context.Context, ix *indexDB, q Query, kinds []*Kind, f Filters) (map[string][]int64, error) {
	tr := traceFrom(ctx)
	out := map[string][]int64{}
	query, args, names := candidateQuery(ix, q, kinds, f)
	if query == "" {
		return out, nil
	}
	t0 := tr.mark()
	rows, err := ix.r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type cand struct{ ord, rec int64 }
	lists := map[int64][]cand{}
	for rows.Next() {
		var kid int64
		var c cand
		if err := rows.Scan(&kid, &c.rec, &c.ord); err != nil {
			return nil, err
		}
		lists[kid] = append(lists[kid], c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	tr.addCandQuery(t0)
	t0 = tr.mark()
	for kid, l := range lists {
		slices.SortFunc(l, func(a, b cand) int {
			if a.ord != b.ord {
				return cmp.Compare(b.ord, a.ord)
			}
			return cmp.Compare(b.rec, a.rec)
		})
		ids := make([]int64, len(l))
		for i, c := range l {
			ids[i] = c.rec
		}
		out[names[kid]] = ids
		tr.addCandidates(len(ids))
	}
	tr.addCandSort(t0)
	return out, nil
}

// candidateQuery は、候補を出す問い合わせ（種類の番号・元の ID・並びの値を返す。実行計画の確かめにも使う）。語は必ず別の値で渡す。
func candidateQuery(ix *indexDB, q Query, kinds []*Kind, f Filters) (string, []any, map[int64]string) {
	tri, bi := q.trigramMatch(), q.bigramMatch()
	var match string
	var args []any
	switch {
	case tri != "" && bi != "":
		match = `SELECT rowid AS id FROM fts WHERE fts MATCH ? INTERSECT SELECT rowid FROM fts2 WHERE fts2 MATCH ?`
		args = []any{tri, bi}
	case tri != "":
		match, args = `SELECT rowid AS id FROM fts WHERE fts MATCH ?`, []any{tri}
	default:
		match, args = `SELECT rowid AS id FROM fts2 WHERE fts2 MATCH ?`, []any{bi}
	}
	names := map[int64]string{}
	var ph []string
	for _, k := range kinds {
		if id, ok := ix.kindID(k.Name); ok {
			names[id] = k.Name
			ph = append(ph, "?")
			args = append(args, id)
		}
	}
	if len(ph) == 0 {
		return "", nil, nil
	}
	where := []string{"d.kind_id IN (" + strings.Join(ph, ",") + ")"}
	add := func(cond string, v ...any) {
		where = append(where, cond)
		args = append(args, v...)
	}
	if !f.IncludeDeleted {
		add("d.deleted = 0")
	}
	if f.DepartmentID > 0 {
		add("d.dept_id = ?", f.DepartmentID)
	}
	if f.StaffEmployeeID > 0 {
		add("d.staff_id = ?", f.StaffEmployeeID)
	}
	if f.CreatorUserID > 0 {
		add("d.creator_id = ?", f.CreatorUserID)
	}
	if f.DateFrom != "" {
		add("d.date <> '' AND d.date >= ?", f.DateFrom)
	}
	if f.DateTo != "" {
		add("d.date <> '' AND d.date <= ?", f.DateTo)
	}
	if f.Status != "" {
		add("d.status = ?", f.Status)
	}
	if f.HasAttachment {
		add("d.has_attach = 1")
	}
	if f.AmountMin != nil {
		add("d.amount >= ?", *f.AmountMin)
	}
	if f.AmountMax != nil {
		add("d.amount <= ?", *f.AmountMax)
	}
	if f.Number != "" {
		add("instr(d.number, ?) > 0", Fold(f.Number))
	}
	// 語に当たる行を外側にし（CROSS JOIN で順を決める）、doc は主キーで 1 件ずつ引く
	return `SELECT d.kind_id, d.rec_id, d.ord FROM (` + match + `) m CROSS JOIN doc d ON d.id = m.id WHERE ` +
		strings.Join(where, " AND "), args, names
}

// idSetMinCandidates は、見てよい ID の一覧（Kind.VisibleIDs）と、ID の範囲で確かめる形に切り替える候補の数
// （これより少なければ、これまでどおり 1 件ずつ確かめる。少ないうちは、どの形でも差が出ないため。試験で小さくする）。
// 1 件ずつの確かめは 1 件 約 0.8µs、行を順に読むのは 1 行 約 0.2〜0.3µs（測った値）。
//
// 見てよい ID の一覧は、候補の数までしか読まない（LIMIT）。それを超えるほど見てよい ID が多い人では、
// 1 件ずつ確かめる形に戻す（読む方が損になる場合を、実際に読んだ行数で見分ける。前は候補 2 万件からにしていた）。
var idSetMinCandidates = 500

// idRangeMinDensity は、ID の範囲で確かめる形に切り替える「詰まり具合」の下限（候補の数 × これ ≧ ID の幅）。
// 範囲で読むと、候補でない行も読むことになるので、詰まっているときだけ使う。
const idRangeMinDensity = 4

// authorize は、候補を新しいものから順に、業務の DB で見る権限の条件（その種類の一覧と同じ決まり）に通し、
// 見てよいものだけを残す。見てよいものが AuthorizedCap に届いたら、残りは確かめずに capped を返す。
func (s *Service) authorize(env *Env, k *Kind, cands []int64, f Filters) ([]int64, bool, error) {
	pred, err := env.pred(k)
	if err != nil {
		return nil, false, err
	}
	if pred.Where == "1=0" {
		return nil, false, nil
	}
	if f.Unread && k.Unread == nil {
		return nil, false, nil
	}
	if len(cands) >= idSetMinCandidates {
		if k.VisibleIDs != nil {
			allowed, capped, used, err := s.authorizeBySet(env, k, cands, f, len(cands))
			if err != nil || used {
				return allowed, capped, err
			}
		} else if !k.IDOnly && idRange(cands) {
			return s.authorizeByRange(env, k, pred, cands, f)
		}
	}
	return s.authorizeByProbe(env, k, pred, cands, f)
}

// idRange は、候補が ID の範囲に詰まっているか（範囲で読む方が、余分に読む行を入れても得か）。
func idRange(cands []int64) bool {
	lo, hi := minMaxID(cands)
	width := hi - lo + 1
	return width > 0 && width <= int64(len(cands))*idRangeMinDensity
}

func minMaxID(cands []int64) (int64, int64) {
	lo, hi := cands[0], cands[0]
	for _, id := range cands[1:] {
		lo, hi = min(lo, id), max(hi, id)
	}
	return lo, hi
}

// pick は、見てよいと分かった ID（ok）のうち候補にあるものを、候補の順のまま残す（上限は authorizeByProbe と同じ）。
func pick(cands []int64, ok map[int64]struct{}) ([]int64, bool) {
	var allowed []int64
	for i, id := range cands {
		if _, yes := ok[id]; !yes {
			continue
		}
		allowed = append(allowed, id)
		if len(allowed) >= authorizedCap {
			return allowed, i < len(cands)-1
		}
	}
	return allowed, false
}

// authorizeBySet は、見る人が見てよい ID を 1 回で読み（Kind.VisibleIDs）、候補と突き合わせる。
// 読むのは候補の数までにして（LIMIT）、それより多いときは使わない（used=false）。読む行が候補より多ければ、
// 1 件ずつ確かめる方が軽いため。見る権限の決まりは Visible・Unread と同じ（TestMailVisibleIDsMatchVisible で確かめている）。
func (s *Service) authorizeBySet(env *Env, k *Kind, cands []int64, f Filters, limit int) (allowed []int64, capped, used bool, err error) {
	q, err := k.VisibleIDs(env, f.Unread)
	if err != nil {
		return nil, false, false, err
	}
	rows, err := env.q.QueryContext(env.ctx, "SELECT id FROM ("+q.SQL+") LIMIT ?", append(append([]any{}, q.Args...), limit)...)
	if err != nil {
		return nil, false, false, err
	}
	ok := make(map[int64]struct{}, min(limit, 4096))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, false, false, err
		}
		ok[id] = struct{}{}
	}
	if err := rows.Close(); err != nil {
		return nil, false, false, err
	}
	if len(ok) >= limit {
		// 見てよい ID が候補より多い（読み切れていないので、この一覧では決められない）
		return nil, false, false, nil
	}
	allowed, capped = pick(cands, ok)
	return allowed, capped, true, nil
}

// authorizeByRange は、候補が ID の範囲に詰まっているとき（多くの記録に当たる語）、候補の ID を 1 件ずつ渡す代わりに、
// ID の範囲で見る権限の条件に通し、返った ID を候補と突き合わせる（範囲の外は読まない）。
// 使う条件（cond）・削除済みの扱いは authorizeByProbe とまったく同じで、結果も同じになる（TestAuthorizePathsAgree）。
func (s *Service) authorizeByRange(env *Env, k *Kind, pred Pred, cands []int64, f Filters) ([]int64, bool, error) {
	cond, err := authCond(env, k, pred, f)
	if err != nil {
		return nil, false, err
	}
	lo, hi := minMaxID(cands)
	rows, err := env.q.QueryContext(env.ctx, authRangeQuery(k, cond, f), append([]any{lo, hi}, cond.Args...)...)
	if err != nil {
		return nil, false, err
	}
	want := make(map[int64]struct{}, len(cands))
	for _, id := range cands {
		want[id] = struct{}{}
	}
	ok := make(map[int64]struct{}, min(len(cands), 4096))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, false, err
		}
		if _, yes := want[id]; yes {
			ok[id] = struct{}{}
		}
	}
	if err := rows.Close(); err != nil {
		return nil, false, err
	}
	allowed, capped := pick(cands, ok)
	return allowed, capped, nil
}

// authCond は、見る権限の条件（未読で絞るときは、それも重ねる）。
func authCond(env *Env, k *Kind, pred Pred, f Filters) (Pred, error) {
	if !f.Unread {
		return pred, nil
	}
	up, err := k.Unread(env)
	if err != nil {
		return Pred{}, err
	}
	return pred.and(up), nil
}

// authorizeByProbe は、候補を authChunk 件ずつ業務の DB に渡し、見る権限の条件（Visible・Unread）に合うものを残す。
func (s *Service) authorizeByProbe(env *Env, k *Kind, pred Pred, cands []int64, f Filters) ([]int64, bool, error) {
	cond, err := authCond(env, k, pred, f)
	if err != nil {
		return nil, false, err
	}
	query := authQuery(k, cond, f)
	var allowed []int64
	for start := 0; start < len(cands); start += authChunk {
		part := cands[start:min(start+authChunk, len(cands))]
		rows, err := env.q.QueryContext(env.ctx, query, append([]any{idsJSON(part)}, cond.Args...)...)
		if err != nil {
			return nil, false, err
		}
		ok := make(map[int64]bool, len(part))
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, false, err
			}
			ok[id] = true
		}
		if err := rows.Close(); err != nil {
			return nil, false, err
		}
		for i, id := range part {
			if !ok[id] {
				continue
			}
			allowed = append(allowed, id)
			if len(allowed) >= authorizedCap {
				return allowed, start+i < len(cands)-1, nil
			}
		}
	}
	return allowed, false, nil
}

// present は、1 ページ分の結果を、業務の DB のいまの記録から作る（索引の古い文・消えた記録は出さない）。
func (s *Service) present(env *Env, k *Kind, q Query, ids []int64, f Filters) ([]Item, error) {
	docs, err := k.Build(env.ctx, env.q, Selector{IDs: ids})
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*Doc, len(docs))
	for _, d := range docs {
		byID[d.ID] = d
	}
	items := []Item{}
	for _, id := range ids {
		d := byID[id]
		if d == nil || d.Skip || !q.matchesAll(d.foldedBody()) || !f.matchDoc(d) {
			continue
		}
		if k.Adjust != nil {
			k.Adjust(env, d)
		}
		matched, sf, snip, title := describe(d, q.Terms)
		if matched == nil {
			matched = []string{}
		}
		if snip == nil {
			snip = []Segment{}
		}
		if title == nil {
			title = []Segment{}
		}
		items = append(items, Item{Kind: k.Name, ID: d.ID, Number: d.Number, Title: d.Title, TitleSegments: title,
			Counterparty: d.Counterparty, Staff: d.Staff, Department: d.Department, Date: d.Date, Status: d.Status,
			StatusLabel: d.StatusLabel, Amount: d.Amount, Deleted: d.Deleted, HasAttachment: d.HasAttach, UpdatedAt: d.UpdatedAt,
			Link: resultLink(env, d), MatchedFields: matched, SnippetField: sf, Snippet: snip})
	}
	return items, nil
}

// trashPagePath は、ごみ箱の画面（削除済みの結果のリンク先）。
const trashPagePath = "/settings/trash"

// resultLink は、結果のリンク先。削除済み（ごみ箱の中）のものは、ふつうの画面では開けないため、ごみ箱を見られる人には
// ごみ箱の画面を、ほかの人にはリンクを付けない。
func resultLink(env *Env, d *Doc) string {
	if !d.Deleted {
		return d.Link
	}
	if env.can(rbac.PermTrashRead) {
		return trashPagePath
	}
	return ""
}

// scrub は、誤りの文から検索語を取り除く（検索語をログに残さない）。
func scrub(err error, q Query) error {
	msg := err.Error()
	for _, t := range q.Terms {
		msg = strings.ReplaceAll(msg, t, "＊")
	}
	return errors.New("検索の索引を読めません: " + msg)
}
