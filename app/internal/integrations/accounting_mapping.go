package integrations

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/branding"
	"gyomu/app/internal/store"
)

// ---------------------------------------------------------------------------
// 会社ごとの対応表（利用者の依頼 §14）
// ---------------------------------------------------------------------------
//
// 「勘定科目や税区分をシステムが勝手に確定せず、初期設定と送信前確認を必要にしてください」という
// 依頼どおり、**対応表に無い区分の仕訳は作らない**（候補は作るが「未設定」の印を付け、承認も書き出しもさせない）。
// 画面には**参考の案**を出すが、人が保存して初めて使う。

// 取引区分（本製品の側）。
const (
	SourceSales          = "sales"           // 売上（請求書の発行）
	SourcePayment        = "payment"         // 入金
	SourceCreditReturn   = "credit_return"   // 返品
	SourceCreditDiscount = "credit_discount" // 値引き
	SourceCreditRebate   = "credit_rebate"   // 割戻し・販売奨励金
	SourceCreditOther    = "credit_other"    // その他の対価の返還
	SourceExpense        = "expense"         // 経費
	SourceFee            = "fee"             // 振込手数料など
)

// SourceLabel は取引区分の表示名。
func SourceLabel(s string) string {
	switch s {
	case SourceSales:
		return "売上（請求書の発行）"
	case SourcePayment:
		return "入金"
	case SourceCreditReturn:
		return "返品"
	case SourceCreditDiscount:
		return "値引き"
	case SourceCreditRebate:
		return "割戻し・販売奨励金"
	case SourceCreditOther:
		return "その他の対価の返還"
	case SourceExpense:
		return "経費"
	case SourceFee:
		return "手数料"
	}
	return s
}

// SourceDefs は、画面に出す取引区分の一覧と、細目の意味。
var SourceDefs = []struct {
	Source string `json:"source"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
	Note   string `json:"note"`
}{
	{SourceSales, "売上（請求書の発行）", "税率（10 / 8r〈軽減〉/ 8 / 0）",
		"発行した請求書 1 通につき、売掛金と売上・仮受消費税の候補を作ります"},
	{SourcePayment, "入金", "入金の方法（振込・現金・小切手・相殺・その他）",
		"入金 1 件につき、預金・現金と売掛金の候補を作ります"},
	{SourceCreditReturn, "返品", "税率", "返還請求書（返品）1 通につき、売上返品と売掛金の候補を作ります"},
	{SourceCreditDiscount, "値引き", "税率", "返還請求書（値引き）1 通につき、売上値引と売掛金の候補を作ります"},
	{SourceCreditRebate, "割戻し・販売奨励金", "税率", "返還請求書（割戻し）1 通につき作ります"},
	{SourceCreditOther, "その他の対価の返還", "税率", "返還請求書（その他）1 通につき作ります"},
	{SourceExpense, "経費", "経費の科目（旅費・交通費・食事・消耗品・通信費・交際費・その他）",
		"精算した経費 1 件につき、経費の科目と未払金・現金の候補を作ります"},
	{SourceFee, "手数料", "（細目なし）", "振込手数料などを分けて仕訳にするときに使います"},
}

// MappingRow は対応表の 1 行。
type MappingRow struct {
	ID            int64  `json:"id"`
	Source        string `json:"source"`
	SourceLabel   string `json:"source_label"`
	Detail        string `json:"detail"`
	DetailLabel   string `json:"detail_label"`
	Label         string `json:"label"`
	DebitAccount  string `json:"debit_account"`
	DebitSub      string `json:"debit_sub"`
	DebitTax      string `json:"debit_tax"`
	CreditAccount string `json:"credit_account"`
	CreditSub     string `json:"credit_sub"`
	CreditTax     string `json:"credit_tax"`
	Department    string `json:"department"`
	Partner       string `json:"partner"`
	MemoRule      string `json:"memo_rule"`
	Enabled       bool   `json:"enabled"`
	Note          string `json:"note"`
	Version       int    `json:"version"`
	// Configured は、借方と貸方の勘定科目がそろっているか
	Configured bool `json:"configured"`
}

// MappingNeed は、実際に使われている区分のうち、対応表に無いもの。
type MappingNeed struct {
	Source      string `json:"source"`
	SourceLabel string `json:"source_label"`
	Detail      string `json:"detail"`
	DetailLabel string `json:"detail_label"`
	Count       int    `json:"count"`
	// Suggestion は参考の案（保存するまで使いません）
	Suggestion MappingSuggestion `json:"suggestion"`
}

// MappingSuggestion は、対応表を作るときの参考の案。
//
// **この案は、人が保存するまで仕訳には使わない。**
// 会社の勘定科目の呼び方・税区分の名前は会社と会計ソフトで違うため、必ず確かめてもらう。
type MappingSuggestion struct {
	DebitAccount  string `json:"debit_account"`
	CreditAccount string `json:"credit_account"`
	DebitTax      string `json:"debit_tax"`
	CreditTax     string `json:"credit_tax"`
	MemoRule      string `json:"memo_rule"`
	Caution       string `json:"caution"`
}

// DetailLabel は細目の表示名。
func DetailLabel(source, detail string) string {
	switch source {
	case SourcePayment:
		switch detail {
		case "transfer":
			return "振込"
		case "cash":
			return "現金"
		case "check":
			return "小切手"
		case "offset":
			return "相殺"
		case "other":
			return "その他"
		}
	case SourceExpense:
		switch detail {
		case "travel":
			return "旅費"
		case "transport":
			return "交通費"
		case "meal":
			return "食事"
		case "supplies":
			return "消耗品"
		case "communication":
			return "通信費"
		case "entertainment":
			return "交際費"
		case "other":
			return "その他"
		}
	default:
		switch detail {
		case "10":
			return "税率 10%"
		case "8r":
			return "税率 8%（軽減）"
		case "8":
			return "税率 8%"
		case "0":
			return "税率なし・不課税"
		}
	}
	if detail == "" {
		return "（既定）"
	}
	return detail
}

// suggestFor は参考の案を返す（保存するまで使わない）。
func suggestFor(source, detail string) MappingSuggestion {
	caution := "この案は参考です。会社の勘定科目の呼び方と、会計ソフトに登録してある税区分の名前に直してから保存してください。"
	switch source {
	case SourceSales:
		return MappingSuggestion{DebitAccount: "売掛金", CreditAccount: "売上高",
			CreditTax: suggestedSalesTax(detail), MemoRule: "{取引先} {伝票番号}", Caution: caution}
	case SourcePayment:
		debit := "普通預金"
		switch detail {
		case "cash":
			debit = "現金"
		case "offset":
			debit = "買掛金"
		}
		return MappingSuggestion{DebitAccount: debit, CreditAccount: "売掛金",
			MemoRule: "{取引先} 入金 {日付}", Caution: caution}
	case SourceCreditReturn, SourceCreditDiscount, SourceCreditRebate, SourceCreditOther:
		name := map[string]string{SourceCreditReturn: "売上返品高", SourceCreditDiscount: "売上値引高",
			SourceCreditRebate: "売上割戻高", SourceCreditOther: "売上値引高"}[source]
		return MappingSuggestion{DebitAccount: name, CreditAccount: "売掛金",
			DebitTax: suggestedReturnTax(detail), MemoRule: "{取引先} {伝票番号} {区分}", Caution: caution}
	case SourceExpense:
		name := map[string]string{"travel": "旅費交通費", "transport": "旅費交通費", "meal": "会議費",
			"supplies": "消耗品費", "communication": "通信費", "entertainment": "接待交際費"}[detail]
		if name == "" {
			name = "雑費"
		}
		return MappingSuggestion{DebitAccount: name, CreditAccount: "未払金",
			MemoRule: "{件名} {日付}", Caution: caution}
	case SourceFee:
		return MappingSuggestion{DebitAccount: "支払手数料", CreditAccount: "普通預金",
			MemoRule: "{取引先} 手数料", Caution: caution}
	}
	return MappingSuggestion{Caution: caution}
}

// suggestedSalesTax は、売上の税区分の名前の案。
//
// freee 会計の仕訳インポート（汎用形式）では「税区分名 + 税率」（例:「課税売上10%」「課税売上8%（軽）」）で書く、
// と公開ページで確かめた。ほかの会計ソフトでは呼び方が違うため、会社が直せるようにする。
func suggestedSalesTax(detail string) string {
	switch detail {
	case "10":
		return "課税売上10%"
	case "8r":
		return "課税売上8%（軽）"
	case "8":
		return "課税売上8%"
	case "0":
		return "対象外"
	}
	return ""
}

func suggestedReturnTax(detail string) string {
	switch detail {
	case "10":
		return "課税売上返還10%"
	case "8r":
		return "課税売上返還8%（軽）"
	case "8":
		return "課税売上返還8%"
	case "0":
		return "対象外"
	}
	return ""
}

// taxKey は税率を対応表の細目のキーに直す。
func taxKey(rate int, reduced bool) string {
	switch {
	case rate == 0:
		return "0"
	case rate == 8 && reduced:
		return "8r"
	default:
		return fmt.Sprintf("%d", rate)
	}
}

// MappingOverview は、対応表の一覧と、足りない対応。
type MappingOverview struct {
	Rows  []MappingRow  `json:"rows"`
	Needs []MappingNeed `json:"needs"`
	// Ready は、いまあるデータを仕訳にできる状態か
	Ready bool `json:"ready"`
	// Notice は、画面に出す説明
	Notice string `json:"notice"`
}

// MappingOverview は、対応表と「まだ決めていない区分」を返す。
func (s *Service) MappingOverview(ctx context.Context) (*MappingOverview, error) {
	rows, err := s.mappingRows(ctx)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, r := range rows {
		have[r.Source+"\x1f"+r.Detail] = true
	}
	needs, err := s.mappingNeeds(ctx, have)
	if err != nil {
		return nil, err
	}
	ov := &MappingOverview{Rows: rows, Needs: needs, Ready: len(needs) == 0,
		Notice: "勘定科目・補助科目・税区分・部門・取引先の名前は、会計ソフトに登録してある名前と" +
			"同じにしてください。" + branding.Defaults().DisplayName + "が勝手に決めることはありません。"}
	for _, r := range rows {
		if r.Enabled && !r.Configured {
			ov.Ready = false
		}
	}
	return ov, nil
}

func (s *Service) mappingRows(ctx context.Context) ([]MappingRow, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT id, source, detail, label, debit_account, debit_sub, debit_tax,
               credit_account, credit_sub, credit_tax, department, partner, memo_rule, enabled, note, version
        FROM accounting_mapping ORDER BY source, detail`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []MappingRow{}
	for rows.Next() {
		var r MappingRow
		var enabled int
		if err := rows.Scan(&r.ID, &r.Source, &r.Detail, &r.Label, &r.DebitAccount, &r.DebitSub, &r.DebitTax,
			&r.CreditAccount, &r.CreditSub, &r.CreditTax, &r.Department, &r.Partner, &r.MemoRule,
			&enabled, &r.Note, &r.Version); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		r.SourceLabel, r.DetailLabel = SourceLabel(r.Source), DetailLabel(r.Source, r.Detail)
		r.Configured = r.DebitAccount != "" && r.CreditAccount != ""
		out = append(out, r)
	}
	return out, rows.Err()
}

// mappingNeeds は、いま業務データで使われている区分のうち、対応表に無いものを数える。
func (s *Service) mappingNeeds(ctx context.Context, have map[string]bool) ([]MappingNeed, error) {
	type q struct {
		source string
		sql    string
	}
	queries := []q{
		{SourceSales, `SELECT CAST(l.tax_rate AS TEXT), COUNT(*) FROM invoice_line l
                       JOIN invoice i ON i.id = l.invoice_id
                       WHERE i.status = 'issued' AND i.deleted_at IS NULL GROUP BY l.tax_rate`},
		{SourcePayment, `SELECT method, COUNT(*) FROM payment WHERE deleted_at IS NULL GROUP BY method`},
		{SourceExpense, `SELECT l.category, COUNT(*) FROM expense_line l
                         JOIN expense_claim c ON c.id = l.claim_id
                         WHERE c.status IN ('approved','paid') AND c.deleted_at IS NULL GROUP BY l.category`},
	}
	out := []MappingNeed{}
	add := func(source, detail string, count int) {
		if detail == "" || have[source+"\x1f"+detail] {
			return
		}
		out = append(out, MappingNeed{Source: source, SourceLabel: SourceLabel(source), Detail: detail,
			DetailLabel: DetailLabel(source, detail), Count: count, Suggestion: suggestFor(source, detail)})
	}
	for _, item := range queries {
		rows, err := s.db.Read().QueryContext(ctx, item.sql)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var detail string
			var n int
			if err := rows.Scan(&detail, &n); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if item.source == SourceSales {
				// 軽減税率は請求書の明細からは分からないため、8% は「8」と「8r」の両方を求める
				if detail == "8" {
					add(item.source, "8r", n)
				}
			}
			add(item.source, detail, n)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	// 返還請求書は種類ごとに区分が変わる
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT c.kind, CAST(t.tax_rate AS TEXT), COUNT(*)
        FROM credit_note c JOIN credit_note_tax t ON t.credit_note_id = c.id
        WHERE c.status = 'issued' AND c.deleted_at IS NULL GROUP BY c.kind, t.tax_rate`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var kind, rate string
		var n int
		if err := rows.Scan(&kind, &rate, &n); err != nil {
			return nil, err
		}
		add(creditSource(kind), rate, n)
	}
	return out, rows.Err()
}

// creditSource は返還請求書の種類を取引区分に直す。
func creditSource(kind string) string {
	switch kind {
	case "return":
		return SourceCreditReturn
	case "discount":
		return SourceCreditDiscount
	case "rebate":
		return SourceCreditRebate
	}
	return SourceCreditOther
}

// SaveMapping は対応表の 1 行を保存する。
func (s *Service) SaveMapping(ctx context.Context, r MappingRow, actor biz.Actor) (int64, error) {
	r.Source, r.Detail = strings.TrimSpace(r.Source), strings.TrimSpace(r.Detail)
	if SourceLabel(r.Source) == r.Source {
		return 0, biz.InvalidField("source", "取引区分が正しくありません。")
	}
	for field, v := range map[string]string{
		"debit_account": r.DebitAccount, "credit_account": r.CreditAccount,
	} {
		if strings.TrimSpace(v) == "" {
			return 0, biz.InvalidField(field, "会計ソフトに登録してある勘定科目の名前を入れてください。")
		}
	}
	for field, v := range map[string]string{
		"debit_account": r.DebitAccount, "credit_account": r.CreditAccount,
		"debit_tax": r.DebitTax, "credit_tax": r.CreditTax,
		"department": r.Department, "partner": r.Partner,
	} {
		if len([]rune(v)) > 100 {
			return 0, biz.InvalidField(field, "100 文字以内にしてください。")
		}
	}
	if len([]rune(r.MemoRule)) > 200 {
		return 0, biz.InvalidField("memo_rule", "摘要の規則は 200 文字以内にしてください。")
	}
	now := s.now()
	id := r.ID
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if id == 0 {
			res, err := tx.ExecContext(ctx, `
                INSERT INTO accounting_mapping
                    (source, detail, label, debit_account, debit_sub, debit_tax, credit_account, credit_sub,
                     credit_tax, department, partner, memo_rule, enabled, note, created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
                ON CONFLICT (source, detail) DO UPDATE SET
                    label = excluded.label, debit_account = excluded.debit_account, debit_sub = excluded.debit_sub,
                    debit_tax = excluded.debit_tax, credit_account = excluded.credit_account,
                    credit_sub = excluded.credit_sub, credit_tax = excluded.credit_tax,
                    department = excluded.department, partner = excluded.partner, memo_rule = excluded.memo_rule,
                    enabled = excluded.enabled, note = excluded.note, updated_at = excluded.updated_at,
                    updated_by = excluded.updated_by, version = accounting_mapping.version + 1`,
				r.Source, r.Detail, r.Label, r.DebitAccount, r.DebitSub, r.DebitTax, r.CreditAccount, r.CreditSub,
				r.CreditTax, r.Department, r.Partner, r.MemoRule, boolInt(r.Enabled || r.ID == 0), r.Note,
				now, actor.UserID, now, actor.UserID)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		} else {
			res, err := tx.ExecContext(ctx, `
                UPDATE accounting_mapping SET label = ?, debit_account = ?, debit_sub = ?, debit_tax = ?,
                    credit_account = ?, credit_sub = ?, credit_tax = ?, department = ?, partner = ?, memo_rule = ?,
                    enabled = ?, note = ?, updated_at = ?, updated_by = ?, version = version + 1
                WHERE id = ? AND version = ?`,
				r.Label, r.DebitAccount, r.DebitSub, r.DebitTax, r.CreditAccount, r.CreditSub, r.CreditTax,
				r.Department, r.Partner, r.MemoRule, boolInt(r.Enabled), r.Note, now, actor.UserID, id, r.Version)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return store.ErrConflict
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "accounting_mapping", id,
			fmt.Sprintf("会計の対応表「%s / %s」を保存しました（借方 %s・貸方 %s）",
				SourceLabel(r.Source), DetailLabel(r.Source, r.Detail), r.DebitAccount, r.CreditAccount),
			map[string]any{"debit_tax": r.DebitTax, "credit_tax": r.CreditTax}))
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// DeleteMapping は対応表の 1 行を消す（その区分の仕訳は「未設定」に戻る）。
func (s *Service) DeleteMapping(ctx context.Context, id int64, actor biz.Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var source, detail string
		if err := tx.QueryRowContext(ctx,
			`SELECT source, detail FROM accounting_mapping WHERE id = ?`, id).Scan(&source, &detail); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM accounting_mapping WHERE id = ?`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionDelete, "accounting_mapping", id,
			fmt.Sprintf("会計の対応表「%s / %s」を消しました", SourceLabel(source), DetailLabel(source, detail)), nil))
	})
}

// loadMappings は対応表を引きやすい形で読む。
func loadMappings(ctx context.Context, q store.Queryer) (map[string]MappingRow, error) {
	rows, err := q.QueryContext(ctx, `
        SELECT id, source, detail, label, debit_account, debit_sub, debit_tax,
               credit_account, credit_sub, credit_tax, department, partner, memo_rule, enabled, note, version
        FROM accounting_mapping WHERE enabled = 1`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]MappingRow{}
	for rows.Next() {
		var r MappingRow
		var enabled int
		if err := rows.Scan(&r.ID, &r.Source, &r.Detail, &r.Label, &r.DebitAccount, &r.DebitSub, &r.DebitTax,
			&r.CreditAccount, &r.CreditSub, &r.CreditTax, &r.Department, &r.Partner, &r.MemoRule,
			&enabled, &r.Note, &r.Version); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		r.Configured = r.DebitAccount != "" && r.CreditAccount != ""
		out[r.Source+"\x1f"+r.Detail] = r
	}
	return out, rows.Err()
}

// lookupMapping は、区分と細目から対応表を引く（細目が無ければ区分の既定へ落とす）。
func lookupMapping(m map[string]MappingRow, source, detail string) (MappingRow, bool) {
	if r, ok := m[source+"\x1f"+detail]; ok && r.Configured {
		return r, true
	}
	if r, ok := m[source+"\x1f"]; ok && r.Configured {
		return r, true
	}
	return MappingRow{}, false
}

// ---------------------------------------------------------------------------
// 部門・取引先・税区分の名前の対応
// ---------------------------------------------------------------------------

// NameMap は名前の対応 1 件。
type NameMap struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	LocalKey   string `json:"local_key"`
	LocalName  string `json:"local_name"`
	RemoteName string `json:"remote_name"`
	RemoteCode string `json:"remote_code"`
	Note       string `json:"note"`
}

// NameMaps は、部署・取引先・税区分の名前の対応を返す（まだ決めていないものも並べる）。
func (s *Service) NameMaps(ctx context.Context, kind string) ([]NameMap, error) {
	saved := map[string]NameMap{}
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT id, kind, local_key, local_name, remote_name, remote_code, note
         FROM accounting_name_map WHERE kind = ?`, kind)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var m NameMap
		if err := rows.Scan(&m.ID, &m.Kind, &m.LocalKey, &m.LocalName, &m.RemoteName, &m.RemoteCode, &m.Note); err != nil {
			_ = rows.Close()
			return nil, err
		}
		saved[m.LocalKey] = m
	}
	_ = rows.Close()

	out := []NameMap{}
	appendRow := func(key, name string) {
		if m, ok := saved[key]; ok {
			m.LocalName = name
			out = append(out, m)
			return
		}
		out = append(out, NameMap{Kind: kind, LocalKey: key, LocalName: name})
	}
	switch kind {
	case "department":
		r, err := s.db.Read().QueryContext(ctx,
			`SELECT id, name FROM department WHERE deleted_at IS NULL ORDER BY sort_order, id`)
		if err != nil {
			return nil, err
		}
		defer func() { _ = r.Close() }()
		for r.Next() {
			var id int64
			var name string
			if err := r.Scan(&id, &name); err != nil {
				return nil, err
			}
			appendRow(fmt.Sprintf("%d", id), name)
		}
		return out, r.Err()
	case "partner":
		r, err := s.db.Read().QueryContext(ctx,
			`SELECT id, name FROM customer WHERE deleted_at IS NULL ORDER BY code, id`)
		if err != nil {
			return nil, err
		}
		defer func() { _ = r.Close() }()
		for r.Next() {
			var id int64
			var name string
			if err := r.Scan(&id, &name); err != nil {
				return nil, err
			}
			appendRow(fmt.Sprintf("%d", id), name)
		}
		return out, r.Err()
	case "tax":
		for _, k := range []string{"10", "8r", "8", "0"} {
			appendRow(k, DetailLabel(SourceSales, k))
		}
		return out, nil
	}
	return nil, biz.InvalidField("kind", "対応の種類が正しくありません。")
}

// SaveNameMaps は名前の対応をまとめて保存する。
func (s *Service) SaveNameMaps(ctx context.Context, kind string, maps []NameMap, actor biz.Actor) error {
	switch kind {
	case "department", "partner", "tax":
	default:
		return biz.InvalidField("kind", "対応の種類が正しくありません。")
	}
	now := s.now()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, m := range maps {
			remote := strings.TrimSpace(m.RemoteName)
			code := strings.TrimSpace(m.RemoteCode)
			if remote == "" && code == "" {
				if _, err := tx.ExecContext(ctx,
					`DELETE FROM accounting_name_map WHERE kind = ? AND local_key = ?`, kind, m.LocalKey); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `
                INSERT INTO accounting_name_map (kind, local_key, local_name, remote_name, remote_code, note,
                    created_at, created_by, updated_at, updated_by)
                VALUES (?,?,?,?,?,?,?,?,?,?)
                ON CONFLICT (kind, local_key) DO UPDATE SET
                    local_name = excluded.local_name, remote_name = excluded.remote_name,
                    remote_code = excluded.remote_code, note = excluded.note,
                    updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
				kind, m.LocalKey, m.LocalName, remote, code, m.Note, now, actor.UserID, now, actor.UserID); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, actor.Entry(audit.ActionSettingUpdate, "accounting_name_map", 0,
			fmt.Sprintf("会計の名前の対応（%s）を保存しました（%d 件）", nameMapKindLabel(kind), len(maps)), nil))
	})
}

func nameMapKindLabel(kind string) string {
	switch kind {
	case "department":
		return "部門"
	case "partner":
		return "取引先"
	case "tax":
		return "税区分"
	}
	return kind
}

// loadNameMaps は名前の対応を引きやすい形で読む。
func loadNameMaps(ctx context.Context, q store.Queryer) (map[string]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT kind, local_key, remote_name FROM accounting_name_map WHERE remote_name <> ''`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var kind, key, name string
		if err := rows.Scan(&kind, &key, &name); err != nil {
			return nil, err
		}
		out[kind+"\x1f"+key] = name
	}
	return out, rows.Err()
}
