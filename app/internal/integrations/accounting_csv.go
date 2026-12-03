package integrations

import (
	"strconv"

	"gyomu/app/internal/branding"
)

// ---------------------------------------------------------------------------
// 会計 CSV の項目とひな型（利用者の依頼 §14）
// ---------------------------------------------------------------------------

// PresetFreeeAcc は freee 会計の仕訳インポート「その他の会計ソフト（汎用形式）」。
const PresetFreeeAcc = "freee_accounting"

// 会計 CSV の項目のコード。
const (
	AccEntryDate       = "entry_date"
	AccVoucherNo       = "voucher_no"
	AccAdjustment      = "adjustment"
	AccDebitAccount    = "debit_account"
	AccDebitCode       = "debit_code"
	AccDebitSub        = "debit_sub"
	AccDebitPartner    = "debit_partner"
	AccDebitPartnerNo  = "debit_partner_code"
	AccDebitDepartment = "debit_department"
	AccDebitItem       = "debit_item"
	AccDebitTag        = "debit_tag"
	AccDebitAmount     = "debit_amount"
	AccDebitTax        = "debit_tax"
	AccDebitTaxAmount  = "debit_tax_amount"

	AccCreditAccount    = "credit_account"
	AccCreditCode       = "credit_code"
	AccCreditSub        = "credit_sub"
	AccCreditPartner    = "credit_partner"
	AccCreditPartnerNo  = "credit_partner_code"
	AccCreditDepartment = "credit_department"
	AccCreditItem       = "credit_item"
	AccCreditTag        = "credit_tag"
	AccCreditAmount     = "credit_amount"
	AccCreditTax        = "credit_tax"
	AccCreditTaxAmount  = "credit_tax_amount"

	AccMemo       = "memo"
	AccSourceNo   = "source_no"
	AccSourceKind = "source_kind"
	AccCustomer   = "customer"
	AccTaxRate    = "tax_rate"
	// AccSide・AccAccount・AccAmount は「借方・貸方を別の行に書く」ひな型で使う
	AccSide    = "side"
	AccAccount = "account"
	AccSub     = "sub_account"
	AccTax     = "tax_category"
	AccAmount  = "amount"
	AccTaxAmt  = "tax_amount"
	AccDept    = "department"
	AccPartner = "partner"
)

// AccountingItem は会計 CSV に出せる項目。
type AccountingItem struct {
	Code  string `json:"code"`
	Label string `json:"label"`
	// Layout は、その項目が使えるひな型の書き方（pair / side / both）
	Layout string `json:"layout"`
	Note   string `json:"note"`
}

var accountingItems = []AccountingItem{
	{Code: AccEntryDate, Label: "日付", Layout: "both"},
	{Code: AccVoucherNo, Label: "伝票番号", Layout: "both", Note: "同じ番号の行が 1 組の仕訳になります"},
	{Code: AccAdjustment, Label: "決算整理仕訳", Layout: "both", Note: "決算整理のときだけ「1」を出します（いまは常に空）"},
	{Code: AccDebitAccount, Label: "借方勘定科目", Layout: "pair"},
	{Code: AccDebitCode, Label: "借方科目コード", Layout: "pair"},
	{Code: AccDebitSub, Label: "借方補助科目", Layout: "pair"},
	{Code: AccDebitPartner, Label: "借方取引先", Layout: "pair"},
	{Code: AccDebitPartnerNo, Label: "借方取引先コード", Layout: "pair"},
	{Code: AccDebitDepartment, Label: "借方部門", Layout: "pair"},
	{Code: AccDebitItem, Label: "借方品目", Layout: "pair"},
	{Code: AccDebitTag, Label: "借方メモタグ", Layout: "pair"},
	{Code: AccDebitAmount, Label: "借方金額", Layout: "pair"},
	{Code: AccDebitTax, Label: "借方税区分", Layout: "pair"},
	{Code: AccDebitTaxAmount, Label: "借方税額", Layout: "pair"},
	{Code: AccCreditAccount, Label: "貸方勘定科目", Layout: "pair"},
	{Code: AccCreditCode, Label: "貸方科目コード", Layout: "pair"},
	{Code: AccCreditSub, Label: "貸方補助科目", Layout: "pair"},
	{Code: AccCreditPartner, Label: "貸方取引先", Layout: "pair"},
	{Code: AccCreditPartnerNo, Label: "貸方取引先コード", Layout: "pair"},
	{Code: AccCreditDepartment, Label: "貸方部門", Layout: "pair"},
	{Code: AccCreditItem, Label: "貸方品目", Layout: "pair"},
	{Code: AccCreditTag, Label: "貸方メモタグ", Layout: "pair"},
	{Code: AccCreditAmount, Label: "貸方金額", Layout: "pair"},
	{Code: AccCreditTax, Label: "貸方税区分", Layout: "pair"},
	{Code: AccCreditTaxAmount, Label: "貸方税額", Layout: "pair"},
	{Code: AccSide, Label: "貸借の別", Layout: "side"},
	{Code: AccAccount, Label: "勘定科目", Layout: "side"},
	{Code: AccSub, Label: "補助科目", Layout: "side"},
	{Code: AccTax, Label: "税区分", Layout: "side"},
	{Code: AccAmount, Label: "金額", Layout: "side"},
	{Code: AccTaxAmt, Label: "税額", Layout: "side"},
	{Code: AccDept, Label: "部門", Layout: "side"},
	{Code: AccPartner, Label: "取引先", Layout: "side"},
	{Code: AccMemo, Label: "摘要", Layout: "both"},
	{Code: AccSourceNo, Label: "元の伝票番号", Layout: "both", Note: branding.Defaults().DisplayName + "の請求書番号など（証憑の手がかり）"},
	{Code: AccSourceKind, Label: "元の種類", Layout: "both"},
	{Code: AccCustomer, Label: "取引先（" + branding.Defaults().DisplayName + "）", Layout: "both"},
	{Code: AccTaxRate, Label: "税率", Layout: "both"},
	{Code: ItemFixed, Label: "決まった値", Layout: "both"},
}

var accountingItemByCode = func() map[string]AccountingItem {
	m := make(map[string]AccountingItem, len(accountingItems))
	for _, it := range accountingItems {
		m[it.Code] = it
	}
	return m
}()

// AccountingItems は会計 CSV の項目の一覧。
func AccountingItems() []AccountingItem { return append([]AccountingItem(nil), accountingItems...) }

// KnownAccountingItem は、その項目のコードが分かるか。
func KnownAccountingItem(code string) bool {
	if code == ItemBlank {
		return true
	}
	_, ok := accountingItemByCode[code]
	return ok
}

// AccountingItemLabel は項目の表示名。
func AccountingItemLabel(code string) string {
	if code == ItemBlank {
		return "（空欄）"
	}
	if it, ok := accountingItemByCode[code]; ok {
		return it.Label
	}
	return code
}

// ---------------------------------------------------------------------------
// 名前つきのひな型
// ---------------------------------------------------------------------------

// freeeAccPreset は freee 会計の仕訳インポート「その他の会計ソフト（汎用形式）」。
//
// 出典: https://support.freee.co.jp/hc/ja/articles/204847430 と
// https://support.freee.co.jp/hc/ja/articles/14687912396825 （2026-09-16 に画面で確かめた）
//
//   - テンプレートは「仕訳インポート（Shift-JIS）.csv」「仕訳インポート（UTF-8）.csv」の 2 つ
//     （どちらの文字コードも使える）
//   - 1 行目の先頭に「[表題行]」、2 行目から各行の先頭に「[明細行]」を付ける
//   - 日付は YYYY/MM/DD。マイナスは「-1000」（▲やかっこは使えない）
//   - 伝票番号は半角数字 20 文字以内。同じ番号の行が 1 組の仕訳になる
//   - 税区分は「税区分名 + 税率」（例:「課税売上10%」「課税売上8%（軽）」。5% は付けない）
//   - 勘定科目・取引先・部門は、freee に登録してある名前と一致させる。
//     **無ければ取り込みのときに作られてしまう**ため、本製品では対応表で必ず人が決める
var freeeAccPreset = PresetDef{
	Code: PresetFreeeAcc,
	Name: "freee会計 仕訳インポート（汎用形式）",
	Kind: "accounting",
	Source: PresetSource{
		Product: "freee会計", Screen: "各種設定 → データの移行 → 他社会計ソフトインポート（その他の会計ソフト・汎用形式）",
		URL: "https://support.freee.co.jp/hc/ja/articles/204847430", ConfirmedOn: "2026-09-16",
		Caution: "勘定科目・取引先・部門の名前は、freee に登録してある名前と同じにしてください。" +
			"無い名前を書くと、取り込みのときに freee 側で新しく作られます。" +
			"税区分は「税区分名 + 税率」（例: 課税売上10%）で書きます。",
	},
	Format: PresetFormat{
		Encoding: EncodingUTF8BOM, Delimiter: DelimiterComma, Newline: NewlineCRLF, HeaderRow: true,
		DateFormat: DateSlash, Layout: "pair", HeaderMarker: "[表題行]", RowMarker: "[明細行]",
		NegativeStyle: "minus",
	},
	Columns: []PresetColumn{
		{Header: "日付", Item: AccEntryDate, Required: true, Note: "YYYY/MM/DD"},
		{Header: "伝票番号", Item: AccVoucherNo, Required: true, Note: "半角数字 20 文字以内。同じ番号の行が 1 組の仕訳になります"},
		{Header: "決算整理仕訳", Item: AccAdjustment, Note: "決算整理のときだけ「1」。ふだんは空"},
		{Header: "借方勘定科目", Item: AccDebitAccount, Required: true, Note: "30 文字以内。freee に登録してある名前と一致させます"},
		{Header: "借方科目コード", Item: AccDebitCode, Note: "20 文字以内。使うときは対応表の補助科目の欄などに入れてください"},
		{Header: "借方補助科目", Item: AccDebitSub},
		{Header: "借方取引先", Item: AccDebitPartner, Note: "255 文字以内"},
		{Header: "借方取引先コード", Item: AccDebitPartnerNo},
		{Header: "借方部門", Item: AccDebitDepartment, Note: "30 文字以内。末端の部門だけを書きます"},
		{Header: "借方品目", Item: AccDebitItem},
		{Header: "借方メモタグ", Item: AccDebitTag},
		{Header: "借方セグメント1", Item: ItemBlank},
		{Header: "借方セグメント2", Item: ItemBlank},
		{Header: "借方セグメント3", Item: ItemBlank},
		{Header: "借方金額", Item: AccDebitAmount, Required: true},
		{Header: "借方税区分", Item: AccDebitTax, Note: "「課税売上10%」のように、税区分名と税率をつなげて書きます"},
		{Header: "借方税額", Item: AccDebitTaxAmount, Note: "12 桁まで"},
		{Header: "貸方勘定科目", Item: AccCreditAccount, Required: true},
		{Header: "貸方科目コード", Item: AccCreditCode},
		{Header: "貸方補助科目", Item: AccCreditSub},
		{Header: "貸方取引先", Item: AccCreditPartner},
		{Header: "貸方取引先コード", Item: AccCreditPartnerNo},
		{Header: "貸方部門", Item: AccCreditDepartment},
		{Header: "貸方品目", Item: AccCreditItem},
		{Header: "貸方メモタグ", Item: AccCreditTag},
		{Header: "貸方セグメント1", Item: ItemBlank},
		{Header: "貸方セグメント2", Item: ItemBlank},
		{Header: "貸方セグメント3", Item: ItemBlank},
		{Header: "貸方金額", Item: AccCreditAmount, Required: true},
		{Header: "貸方税区分", Item: AccCreditTax},
		{Header: "貸方税額", Item: AccCreditTaxAmount},
		{Header: "摘要", Item: AccMemo, Note: "1,024 文字以内。借方と貸方で 1 つです"},
	},
}

// genericAccountingPreset は、名前を付けない汎用のひな型（どのソフトの正式対応でもない）。
var genericAccountingPreset = PresetDef{
	Code: "",
	Name: "汎用（" + branding.Defaults().DisplayName + "の標準）",
	Kind: "accounting",
	Source: PresetSource{
		Product: "（汎用）",
		Caution: "どの会計ソフトの正式な形でもありません。相手のソフトのサンプル CSV に合わせて、" +
			"見出しと並びを直してから使ってください。",
	},
	Format: PresetFormat{
		Encoding: EncodingUTF8BOM, Delimiter: DelimiterComma, Newline: NewlineCRLF, HeaderRow: true,
		DateFormat: DateSlash, Layout: "pair", NegativeStyle: "minus",
	},
	Columns: []PresetColumn{
		{Header: "取引日", Item: AccEntryDate, Required: true},
		{Header: "伝票番号", Item: AccVoucherNo, Required: true},
		{Header: "借方勘定科目", Item: AccDebitAccount, Required: true},
		{Header: "借方補助科目", Item: AccDebitSub},
		{Header: "借方部門", Item: AccDebitDepartment},
		{Header: "借方取引先", Item: AccDebitPartner},
		{Header: "借方税区分", Item: AccDebitTax},
		{Header: "借方金額", Item: AccDebitAmount, Required: true},
		{Header: "貸方勘定科目", Item: AccCreditAccount, Required: true},
		{Header: "貸方補助科目", Item: AccCreditSub},
		{Header: "貸方部門", Item: AccCreditDepartment},
		{Header: "貸方取引先", Item: AccCreditPartner},
		{Header: "貸方税区分", Item: AccCreditTax},
		{Header: "貸方金額", Item: AccCreditAmount, Required: true},
		{Header: "摘要", Item: AccMemo},
		{Header: "証憑（元の伝票番号）", Item: AccSourceNo},
	},
}

var accountingPresets = []PresetDef{genericAccountingPreset, freeeAccPreset}

// AccountingPresets は会計のひな型の一覧。
func AccountingPresets() []PresetDef { return append([]PresetDef(nil), accountingPresets...) }

// AccountingPreset はコードから会計のひな型を返す。
func AccountingPreset(code string) (PresetDef, bool) {
	for _, p := range accountingPresets {
		if p.Code == code {
			return p, true
		}
	}
	return PresetDef{}, false
}

// ---------------------------------------------------------------------------
// 仕訳 1 件を、ひな型の列の並びに直す
// ---------------------------------------------------------------------------

// accRow は、CSV の 1 行分の元（借方 1 行と貸方 1 行の組、または片側だけ）。
type accRow struct {
	entry  *JournalEntry
	debit  *JournalLine
	credit *JournalLine
	// side は「借方・貸方を別の行に書く」ひな型のときの行
	side *JournalLine
}

// splitEntry は、仕訳の行を CSV の行に分ける。
func splitEntry(e *JournalEntry, layout string) []accRow {
	var out []accRow
	if layout == "side" {
		for i := range e.Lines {
			out = append(out, accRow{entry: e, side: &e.Lines[i]})
		}
		return out
	}
	var pending []*JournalLine
	for i := range e.Lines {
		pending = append(pending, &e.Lines[i])
	}
	var debits, credits []*JournalLine
	for _, l := range pending {
		if l.Side == "debit" {
			debits = append(debits, l)
		} else {
			credits = append(credits, l)
		}
	}
	n := len(debits)
	if len(credits) > n {
		n = len(credits)
	}
	for i := 0; i < n; i++ {
		r := accRow{entry: e}
		if i < len(debits) {
			r.debit = debits[i]
		}
		if i < len(credits) {
			r.credit = credits[i]
		}
		out = append(out, r)
	}
	return out
}

// renderAccountingCell は、会計 CSV の 1 つの値を文字にする。
func renderAccountingCell(item, fixed string, r accRow, dateFormat, negative string) string {
	e := r.entry
	get := func(l *JournalLine, f func(*JournalLine) string) string {
		if l == nil {
			return ""
		}
		return f(l)
	}
	amount := func(l *JournalLine) string {
		if l == nil {
			return ""
		}
		return FormatAmount(l.Amount, negative)
	}
	taxAmount := func(l *JournalLine) string {
		if l == nil || l.TaxAmount == 0 {
			return ""
		}
		return FormatAmount(l.TaxAmount, negative)
	}
	switch item {
	case ItemBlank:
		return ""
	case ItemFixed:
		return fixed
	case AccEntryDate:
		return FormatDate(e.EntryDate, dateFormat)
	case AccVoucherNo:
		return strconv.FormatInt(e.ID, 10)
	case AccAdjustment:
		return ""
	case AccMemo:
		return e.Memo
	case AccSourceNo:
		return e.SourceNo
	case AccSourceKind:
		return e.SourceLabel
	case AccCustomer:
		return e.CustomerName
	case AccTaxRate:
		for _, l := range []*JournalLine{r.debit, r.credit, r.side} {
			if l != nil && l.TaxRate > 0 {
				return strconv.Itoa(l.TaxRate)
			}
		}
		return ""

	case AccDebitAccount:
		return get(r.debit, func(l *JournalLine) string { return l.Account })
	case AccDebitCode:
		return ""
	case AccDebitSub:
		return get(r.debit, func(l *JournalLine) string { return l.SubAccount })
	case AccDebitPartner:
		return get(r.debit, func(l *JournalLine) string { return l.Partner })
	case AccDebitPartnerNo:
		return ""
	case AccDebitDepartment:
		return get(r.debit, func(l *JournalLine) string { return l.Department })
	case AccDebitItem, AccDebitTag:
		return ""
	case AccDebitAmount:
		return amount(r.debit)
	case AccDebitTax:
		return get(r.debit, func(l *JournalLine) string { return l.TaxCategory })
	case AccDebitTaxAmount:
		return taxAmount(r.debit)

	case AccCreditAccount:
		return get(r.credit, func(l *JournalLine) string { return l.Account })
	case AccCreditCode:
		return ""
	case AccCreditSub:
		return get(r.credit, func(l *JournalLine) string { return l.SubAccount })
	case AccCreditPartner:
		return get(r.credit, func(l *JournalLine) string { return l.Partner })
	case AccCreditPartnerNo:
		return ""
	case AccCreditDepartment:
		return get(r.credit, func(l *JournalLine) string { return l.Department })
	case AccCreditItem, AccCreditTag:
		return ""
	case AccCreditAmount:
		return amount(r.credit)
	case AccCreditTax:
		return get(r.credit, func(l *JournalLine) string { return l.TaxCategory })
	case AccCreditTaxAmount:
		return taxAmount(r.credit)

	case AccSide:
		if r.side == nil {
			return ""
		}
		if r.side.Side == "debit" {
			return "借方"
		}
		return "貸方"
	case AccAccount:
		return get(r.side, func(l *JournalLine) string { return l.Account })
	case AccSub:
		return get(r.side, func(l *JournalLine) string { return l.SubAccount })
	case AccTax:
		return get(r.side, func(l *JournalLine) string { return l.TaxCategory })
	case AccAmount:
		return amount(r.side)
	case AccTaxAmt:
		return taxAmount(r.side)
	case AccDept:
		return get(r.side, func(l *JournalLine) string { return l.Department })
	case AccPartner:
		return get(r.side, func(l *JournalLine) string { return l.Partner })
	}
	return ""
}
