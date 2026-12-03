package etrans

import (
	"strings"
	"testing"

	"gyomu/app/internal/biz"
)

func meta() Meta {
	return Meta{DocType: DocInvoice, Direction: Received, TransactedOn: "2026-09-16",
		Amount: 132000, Counterparty: "株式会社ABC商事"}
}

// 入力の確かめ: 要る項目が無い・書き方が違う・長すぎるものは、項目ごとの説明つきで断る。
func TestMetaValidate(t *testing.T) {
	if err := meta().Validate(); err != nil {
		t.Fatalf("正しい入力を断りました: %v", err)
	}
	cases := []struct {
		name  string
		fix   func(*Meta)
		field string
	}{
		{"書類の種類が無い", func(m *Meta) { m.DocType = "" }, "doc_type"},
		{"知らない書類の種類", func(m *Meta) { m.DocType = "zzz" }, "doc_type"},
		{"受領・発行が無い", func(m *Meta) { m.Direction = "" }, "direction"},
		{"取引年月日が無い", func(m *Meta) { m.TransactedOn = "" }, "transacted_on"},
		{"取引年月日の書き方が違う", func(m *Meta) { m.TransactedOn = "2026/09/16" }, "transacted_on"},
		{"取引年月日が日付でない", func(m *Meta) { m.TransactedOn = "2026-13-40" }, "transacted_on"},
		{"取引先が無い", func(m *Meta) { m.Counterparty = "" }, "counterparty"},
		{"取引先が長すぎる", func(m *Meta) { m.Counterparty = strings.Repeat("あ", MaxCounterpartyRunes+1) }, "counterparty"},
		{"取引金額のけたが大きすぎる", func(m *Meta) { m.Amount = MaxAmount + 1 }, "amount"},
		{"取引金額のけたが小さすぎる", func(m *Meta) { m.Amount = -MaxAmount - 1 }, "amount"},
		{"件名が長すぎる", func(m *Meta) { m.Title = strings.Repeat("あ", MaxTitleRunes+1) }, "title"},
		{"書類番号が長すぎる", func(m *Meta) { m.DocNo = strings.Repeat("A", MaxDocNoRunes+1) }, "doc_no"},
	}
	for _, c := range cases {
		m := meta()
		c.fix(&m)
		err := m.Validate()
		var ve *biz.ValidationError
		if err == nil || !asValidation(err, &ve) {
			t.Errorf("%s: 断りませんでした（%v）", c.name, err)
			continue
		}
		if ve.Fields[c.field] == "" {
			t.Errorf("%s: 項目 %s の説明がありません（%v）", c.name, c.field, ve.Fields)
		}
	}
}

func asValidation(err error, dst **biz.ValidationError) bool {
	v, ok := err.(*biz.ValidationError)
	if ok {
		*dst = v
	}
	return ok
}

// マイナスの金額（返品・値引き）は入れられる。
func TestNegativeAmountIsAllowed(t *testing.T) {
	m := meta()
	m.Amount = -50000
	if err := m.Validate(); err != nil {
		t.Fatalf("マイナスの金額を断りました: %v", err)
	}
}

// 前後の空白は取る。0 以下の ID は「選んでいない」に直す。
func TestMetaNormalize(t *testing.T) {
	zero := int64(0)
	m := Meta{Counterparty: "  ABC  ", Title: " 件名 ", Note: " 備考 ", DocNo: " A-1 ",
		TransactedOn: " 2026-09-16 ", CustomerID: &zero, DepartmentID: &zero}
	m.Normalize()
	if m.Counterparty != "ABC" || m.Title != "件名" || m.Note != "備考" || m.DocNo != "A-1" || m.TransactedOn != "2026-09-16" {
		t.Errorf("整えた結果: %+v", m)
	}
	if m.CustomerID != nil || m.DepartmentID != nil {
		t.Errorf("0 の ID を残しました: %+v", m)
	}
}

// 訂正・差し替え・削除の理由は、空だと断る（黙って差し替えさせない）。長すぎても断る。
func TestCheckReason(t *testing.T) {
	if _, err := CheckReason("   "); err == nil {
		t.Error("空の理由を通しました")
	}
	if _, err := CheckReason(strings.Repeat("あ", MaxReasonRunes+1)); err == nil {
		t.Error("長すぎる理由を通しました")
	}
	got, err := CheckReason("  取引先から訂正版を受け取ったため  ")
	if err != nil || got != "取引先から訂正版を受け取ったため" {
		t.Errorf("理由: %q %v", got, err)
	}
}

// 保存期間の満了日は、取引年月日から年数を足した日。年数が変な値なら既定（7 年）。
func TestRetentionUntil(t *testing.T) {
	if got := RetentionUntil("2026-09-16", RetentionDefaultYears); got != "2033-09-16" {
		t.Errorf("7 年: %s", got)
	}
	if got := RetentionUntil("2026-09-16", RetentionLongYears); got != "2036-09-16" {
		t.Errorf("10 年: %s", got)
	}
	if got := RetentionUntil("2026-09-16", 3); got != "2033-09-16" {
		t.Errorf("知らない年数は既定（7 年）にする: %s", got)
	}
	if !ValidRetentionYears(7) || !ValidRetentionYears(10) || ValidRetentionYears(5) {
		t.Error("選べる年数の判定が違います")
	}
}

// 保存期間が過ぎたかは、満了日より後の日付だけ（当日はまだ過ぎていない）。
func TestExpired(t *testing.T) {
	if Expired("2033-09-16", "2033-09-16") {
		t.Error("満了日の当日を「過ぎた」としました")
	}
	if Expired("2033-09-16", "2033-09-15") {
		t.Error("満了日の前を「過ぎた」としました")
	}
	if !Expired("2033-09-16", "2033-09-17") {
		t.Error("満了日の翌日を「過ぎた」としませんでした")
	}
	if Expired("", "2033-09-17") {
		t.Error("満了日が無いものを「過ぎた」としました")
	}
}

// 検索の条件の確かめ: 日付・金額の範囲が逆、知らない値は断る。
func TestSearchFilterValidate(t *testing.T) {
	ok := SearchFilter{DateFrom: "2026-04-01", DateTo: "2027-03-31"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("正しい条件を断りました: %v", err)
	}
	lo, hi := int64(2000), int64(1000)
	cases := []struct {
		name  string
		f     SearchFilter
		field string
	}{
		{"日付が逆", SearchFilter{DateFrom: "2027-03-31", DateTo: "2026-04-01"}, "date_to"},
		{"日付の書き方", SearchFilter{DateFrom: "2026/04/01"}, "date_from"},
		{"金額が逆", SearchFilter{AmountFrom: &lo, AmountTo: &hi}, "amount_to"},
		{"知らない書類の種類", SearchFilter{DocType: "zzz"}, "doc_type"},
		{"知らない区分", SearchFilter{Direction: "zzz"}, "direction"},
		{"知らない関連の種類", SearchFilter{LinkType: "zzz"}, "link_type"},
	}
	for _, c := range cases {
		var ve *biz.ValidationError
		err := c.f.Validate()
		if err == nil || !asValidation(err, &ve) || ve.Fields[c.field] == "" {
			t.Errorf("%s: 断りませんでした（%v）", c.name, err)
		}
	}
}

// ページの大きさは、指定が無ければ既定、大きすぎれば上限で止める。
func TestSearchFilterNormalize(t *testing.T) {
	f := SearchFilter{PerPage: 100000, Counterparty: "  ABC  "}
	f.Normalize()
	if f.Page != 1 || f.PerPage != 500 || f.Counterparty != "ABC" {
		t.Errorf("整えた結果: %+v", f)
	}
}

// 部分一致の条件では、LIKE の特殊文字（% _ \）が効かないようにする。
func TestLikeArgEscapes(t *testing.T) {
	if got := likeArg(`50%_off\x`); got != `%50\%\_off\\x%` {
		t.Errorf("LIKE の引数: %s", got)
	}
}

// 備え付ける書類は、システム概要書・操作説明書・事務処理規程のひな型の 3 つ。会社名と日付が入る。
func TestDocuments(t *testing.T) {
	if len(Documents()) != 3 {
		t.Fatalf("書類の数: %d", len(Documents()))
	}
	for _, key := range []string{"system-overview", "operation-manual", "office-rule"} {
		d, ok := Document(key)
		if !ok {
			t.Fatalf("%s がありません", key)
		}
		body := d.Render("テスト工業株式会社")
		if !strings.Contains(body, "テスト工業株式会社") {
			t.Errorf("%s: 会社名が入っていません", key)
		}
		if strings.Contains(body, "{{") {
			t.Errorf("%s: 差し替えていない印が残っています", key)
		}
	}
	if _, ok := Document("nope"); ok {
		t.Error("知らない鍵で書類を返しました")
	}
	// 事務処理規程は、会社が定めるものであることを書く（この製品が代わりに定めるのではない）
	rule, _ := Document("office-rule")
	if !strings.Contains(rule.Render(""), "この製品が会社に代わって規程を定めることはできません") {
		t.Error("事務処理規程のひな型に、会社が定めるという注意がありません")
	}
	// 対応していないもの（スキャナ保存・帳簿の電子化・優良電子帳簿）を、画面の注意にも書く
	for _, want := range []string{"スキャナ保存", "国税関係帳簿", "優良電子帳簿", "顧問税理士等"} {
		if !strings.Contains(ScopeNotice, want) {
			t.Errorf("この機能で扱わないことの案内に %q がありません", want)
		}
	}
	if strings.Contains(ScopeNotice, "完全対応") && !strings.Contains(ScopeNotice, "「完全対応」を示すものではありません") {
		t.Error("「完全対応」と読める案内になっています")
	}
}

// 登録できる形式には、実行ファイル・スクリプト・HTML・SVG を入れない。
func TestAllowedFormats(t *testing.T) {
	keys := map[string]bool{}
	for _, f := range Formats {
		keys[f.Key] = true
	}
	for _, want := range []string{"pdf", "xlsx", "docx", "csv"} {
		if !keys[want] {
			t.Errorf("%s を登録できません", want)
		}
	}
	for _, bad := range []string{"html", "svg", "exe", "js", "xlsm", "docm"} {
		if keys[bad] {
			t.Errorf("%s を登録できてしまいます", bad)
		}
	}
	if _, err := CheckExt("請求書.html"); err == nil {
		t.Error("HTML を拡張子で断りませんでした")
	}
	if _, err := CheckExt("請求書.pdf"); err != nil {
		t.Errorf("PDF を断りました: %v", err)
	}
}
