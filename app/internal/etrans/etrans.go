// Package etrans は、電子帳簿保存法 7 条の「電子取引データの保存」を担う。
//
// 扱うのは、メール・EDI・Web で受け取った／出した取引の記録（見積書・注文書・契約書・納品書・請求書・
// 領収書・支払通知・取引データ）と、その元ファイルである。
//
// 決まり
//   - 1 件の記録は、検索の要件（電帳規 2 条 6 項五）の項目を、専用の列として持つ:
//     取引年月日・取引金額・取引先・書類種別・受領／発行の区分・関連帳票番号。
//     範囲の指定（日付・金額）と、2 つ以上の組合せができる。全文検索では代えない
//   - 元ファイルは版（electronic_transaction_file）で持ち、追記だけ。差し替えるときは理由が要り、
//     前の版は残る（DB の trigger でも守る。電帳規 4 条 1 項三）
//   - 訂正・削除は履歴（electronic_transaction_history）に残る。履歴も追記だけ
//   - 削除は論理削除（ごみ箱）。保存期間のあいだは完全削除を断る
//   - ファイルは、受け取りの共通の口（filescan）でマルウェア検査を通ったものだけを、
//     共有資料と同じ置き場（storagequota・filestore）に置く
//   - 見られる範囲は、担当部署と役割の範囲（rbac）。範囲の外は 404（有るかどうかも見せない）
//
// この機能は「電子取引データの保存」だけを対象にする。紙をスキャナで読み取って保存する（スキャナ保存）・
// 国税関係帳簿の電子化・優良電子帳簿は、この機能では扱わない（画面とヘルプで明示する）。
package etrans

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/timeutil"
)

// DocType は書類種別。
type DocType string

// 書類種別（電子取引で受け取る／出す書類の例。保存の義務は書類の名前ではなく取引情報にかかるため、
// 当てはまらないものは「その他」で登録できる）。
const (
	DocQuote     DocType = "quote"     // 見積書
	DocOrder     DocType = "order"     // 注文書・発注書
	DocContract  DocType = "contract"  // 契約書
	DocDelivery  DocType = "delivery"  // 納品書
	DocInvoice   DocType = "invoice"   // 請求書
	DocReceipt   DocType = "receipt"   // 領収書
	DocStatement DocType = "statement" // 支払通知書・明細
	DocData      DocType = "data"      // EDI・Web から取った取引データ
	DocOther     DocType = "other"     // その他
)

// DocTypeOption は、画面に出す書類種別の選択肢。
type DocTypeOption struct {
	Value DocType `json:"value"`
	Label string  `json:"label"`
}

// DocTypes は、書類種別の選択肢（画面の並び順）。
var DocTypes = []DocTypeOption{
	{DocQuote, "見積書"},
	{DocOrder, "注文書・発注書"},
	{DocContract, "契約書"},
	{DocDelivery, "納品書"},
	{DocInvoice, "請求書"},
	{DocReceipt, "領収書"},
	{DocStatement, "支払通知書・取引明細"},
	{DocData, "取引データ（EDI・Web）"},
	{DocOther, "その他"},
}

// DocTypeLabel は書類種別の表示名を返す（知らない値はそのまま）。
func DocTypeLabel(t DocType) string {
	for _, o := range DocTypes {
		if o.Value == t {
			return o.Label
		}
	}
	return string(t)
}

// ValidDocType は既知の書類種別かを返す。
func ValidDocType(t DocType) bool { return DocTypeLabel(t) != string(t) }

// Direction は受領・発行の区分。
type Direction string

const (
	// Received は取引先から受け取ったもの。
	Received Direction = "received"
	// Issued は自社が出したもの。
	Issued Direction = "issued"
)

// Directions は、区分の選択肢。
var Directions = []struct {
	Value Direction `json:"value"`
	Label string    `json:"label"`
}{
	{Received, "受領（相手から受け取った）"},
	{Issued, "発行（自社が出した）"},
}

// DirectionLabel は区分の表示名。
func DirectionLabel(d Direction) string {
	switch d {
	case Received:
		return "受領"
	case Issued:
		return "発行"
	}
	return string(d)
}

// ValidDirection は既知の区分かを返す。
func ValidDirection(d Direction) bool { return d == Received || d == Issued }

// LinkType は、関連づけられる帳票の種類（販売の伝票と同じ鍵。発行の時点の写しを持つ伝票）。
type LinkType string

const (
	LinkCustomer   LinkType = "customer"
	LinkQuote      LinkType = "quote"
	LinkOrder      LinkType = "sales_order"
	LinkDelivery   LinkType = "delivery"
	LinkInvoice    LinkType = "invoice"
	LinkCreditNote LinkType = "credit_note"
	LinkPayment    LinkType = "payment"
)

// LinkTypes は、関連づけられる種類（画面の並び順）。
var LinkTypes = []struct {
	Value LinkType `json:"value"`
	Label string   `json:"label"`
}{
	{LinkCustomer, "お客様"},
	{LinkQuote, "見積"},
	{LinkOrder, "受注"},
	{LinkDelivery, "納品"},
	{LinkInvoice, "請求書"},
	{LinkCreditNote, "返還請求書"},
	{LinkPayment, "入金"},
}

// LinkLabel は関連の種類の表示名。
func LinkLabel(t LinkType) string {
	for _, o := range LinkTypes {
		if o.Value == t {
			return o.Label
		}
	}
	return string(t)
}

// ValidLinkType は既知の関連の種類かを返す。
func ValidLinkType(t LinkType) bool { return LinkLabel(t) != string(t) }

// 保存期間の年数（会社の設定）。
const (
	// RetentionDefaultYears は既定の年数。
	RetentionDefaultYears = 7
	// RetentionLongYears は、欠損金の繰越しのある年度など、長く残したい会社が選べる年数。
	RetentionLongYears = 10
)

// ValidRetentionYears は、選べる年数かを返す。
func ValidRetentionYears(y int) bool { return y == RetentionDefaultYears || y == RetentionLongYears }

// 入力の長さの上限（画面と API の両方で確かめる）。
const (
	MaxCounterpartyRunes = 120
	MaxTitleRunes        = 200
	MaxNoteRunes         = 2000
	MaxDocNoRunes        = 60
	MaxReasonRunes       = 500
	// MaxAmount は取引金額の上限（円）。けた違いの打ち間違いを止める
	MaxAmount = 1_000_000_000_000
)

// Record は 1 件の電子取引データ（一覧と詳細に出すもの）。
type Record struct {
	ID            int64     `json:"id"`
	DocType       DocType   `json:"doc_type"`
	DocTypeLabel  string    `json:"doc_type_label"`
	Direction     Direction `json:"direction"`
	DirLabel      string    `json:"direction_label"`
	TransactedOn  string    `json:"transacted_on"`
	Amount        int64     `json:"amount"`
	Counterparty  string    `json:"counterparty"`
	CustomerID    *int64    `json:"customer_id,omitempty"`
	CustomerName  string    `json:"customer_name,omitempty"`
	Title         string    `json:"title"`
	Note          string    `json:"note,omitempty"`
	DocNo         string    `json:"doc_no,omitempty"`
	DepartmentID  *int64    `json:"department_id,omitempty"`
	DeptName      string    `json:"department_name,omitempty"`
	CurrentVer    int       `json:"current_version"`
	RetentionTill string    `json:"retention_until"`
	// Expired は、保存期間が過ぎたか（過ぎたものだけ完全に削除できる）
	Expired bool `json:"retention_expired"`
	// Deleted は、ごみ箱に入っているか
	Deleted      bool   `json:"deleted"`
	DeletedAt    string `json:"deleted_at,omitempty"`
	RegisteredAt string `json:"registered_at"`
	RegisteredBy string `json:"registered_by,omitempty"`
	FileName     string `json:"file_name,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
	FileSHA256   string `json:"file_sha256,omitempty"`
	Version      int    `json:"version"`

	// 詳細だけ
	Files   []FileVersion `json:"files,omitempty"`
	Links   []Link        `json:"links,omitempty"`
	History []HistoryRow  `json:"history,omitempty"`
}

// FileVersion は、元ファイルの 1 つの版（追記だけ）。
type FileVersion struct {
	ID           int64  `json:"id"`
	VersionNo    int    `json:"version_no"`
	OriginalName string `json:"original_name"`
	ContentType  string `json:"content_type"`
	SizeBytes    int64  `json:"size_bytes"`
	SHA256       string `json:"sha256"`
	// ScanResult は、マルウェア検査の結果（file_scan の判定。空なら記録が残っていない）
	ScanResult string `json:"scan_result,omitempty"`
	ScanEngine string `json:"scan_engine,omitempty"`
	Reason     string `json:"reason,omitempty"`
	CreatedAt  string `json:"created_at"`
	CreatedBy  string `json:"created_by,omitempty"`
	// Current は、いまの版か
	Current bool `json:"current"`
	// 置き場の保存名は画面へ出さない（内部だけ）
	storedName string
}

// StoredName は、置き場の保存名を返す（同じパッケージの外からは、ダウンロードの口だけが使う）。
func (f FileVersion) StoredName() string { return f.storedName }

// Link は、関連する顧客・伝票。
type Link struct {
	ID        int64    `json:"id"`
	DocType   LinkType `json:"doc_type"`
	TypeLabel string   `json:"doc_type_label"`
	DocID     int64    `json:"doc_id"`
	DocNo     string   `json:"doc_no"`
	// Path は、その伝票の画面（見られる人だけに出す）
	Path string `json:"path,omitempty"`
	// Visible は、いまの人がその伝票を見られるか（見られないものは番号だけ出す）
	Visible   bool   `json:"visible"`
	CreatedAt string `json:"created_at"`
}

// HistoryRow は、訂正・削除の履歴の 1 行。
type HistoryRow struct {
	ID          int64  `json:"id"`
	Action      string `json:"action"`
	ActionLabel string `json:"action_label"`
	Reason      string `json:"reason,omitempty"`
	Changes     string `json:"changes,omitempty"`
	CreatedAt   string `json:"created_at"`
	CreatedBy   string `json:"created_by,omitempty"`
}

// 履歴の種類。
const (
	HistoryRegister = "register"
	HistoryCorrect  = "correct"
	HistoryReplace  = "replace"
	HistoryLink     = "link"
	HistoryUnlink   = "unlink"
	HistoryDelete   = "delete"
	HistoryRestore  = "restore"
	HistoryExport   = "export"
)

// HistoryLabel は履歴の種類の表示名。
func HistoryLabel(a string) string {
	switch a {
	case HistoryRegister:
		return "登録"
	case HistoryCorrect:
		return "訂正"
	case HistoryReplace:
		return "ファイルの差し替え"
	case HistoryLink:
		return "関連づけ"
	case HistoryUnlink:
		return "関連の取り外し"
	case HistoryDelete:
		return "削除"
	case HistoryRestore:
		return "ごみ箱から戻した"
	case HistoryExport:
		return "税務調査用の出力"
	}
	return a
}

// Meta は、登録・訂正で入れる項目。
type Meta struct {
	DocType      DocType   `json:"doc_type"`
	Direction    Direction `json:"direction"`
	TransactedOn string    `json:"transacted_on"`
	Amount       int64     `json:"amount"`
	Counterparty string    `json:"counterparty"`
	CustomerID   *int64    `json:"customer_id"`
	Title        string    `json:"title"`
	Note         string    `json:"note"`
	DocNo        string    `json:"doc_no"`
	DepartmentID *int64    `json:"department_id"`
}

// Normalize は、前後の空白を取り、上限で切らずに確かめられる形にする。
func (m *Meta) Normalize() {
	m.Counterparty = strings.TrimSpace(m.Counterparty)
	m.Title = strings.TrimSpace(m.Title)
	m.Note = strings.TrimSpace(m.Note)
	m.DocNo = strings.TrimSpace(m.DocNo)
	m.TransactedOn = strings.TrimSpace(m.TransactedOn)
	if m.CustomerID != nil && *m.CustomerID <= 0 {
		m.CustomerID = nil
	}
	if m.DepartmentID != nil && *m.DepartmentID <= 0 {
		m.DepartmentID = nil
	}
}

// Validate は、入れた項目を確かめる（項目ごとの説明つき）。
func (m Meta) Validate() error {
	fields := map[string]string{}
	if !ValidDocType(m.DocType) {
		fields["doc_type"] = "書類の種類を選んでください。"
	}
	if !ValidDirection(m.Direction) {
		fields["direction"] = "受領・発行のどちらかを選んでください。"
	}
	switch {
	case m.TransactedOn == "":
		fields["transacted_on"] = "取引年月日を入れてください。"
	case !timeutil.IsValidDate(m.TransactedOn):
		fields["transacted_on"] = "取引年月日は 2026-09-16 のように入れてください。"
	}
	if m.Amount > MaxAmount || m.Amount < -MaxAmount {
		fields["amount"] = "取引金額のけたを確かめてください。"
	}
	switch {
	case m.Counterparty == "":
		fields["counterparty"] = "取引先を入れてください。"
	case utf8.RuneCountInString(m.Counterparty) > MaxCounterpartyRunes:
		fields["counterparty"] = fmt.Sprintf("取引先は %d 文字以内にしてください。", MaxCounterpartyRunes)
	}
	if utf8.RuneCountInString(m.Title) > MaxTitleRunes {
		fields["title"] = fmt.Sprintf("件名は %d 文字以内にしてください。", MaxTitleRunes)
	}
	if utf8.RuneCountInString(m.Note) > MaxNoteRunes {
		fields["note"] = fmt.Sprintf("備考は %d 文字以内にしてください。", MaxNoteRunes)
	}
	if utf8.RuneCountInString(m.DocNo) > MaxDocNoRunes {
		fields["doc_no"] = fmt.Sprintf("書類番号は %d 文字以内にしてください。", MaxDocNoRunes)
	}
	if len(fields) > 0 {
		return biz.Invalid(fields)
	}
	return nil
}

// CheckReason は、訂正・差し替え・削除の理由を整えて確かめる（空は断る。黙って差し替えさせない）。
func CheckReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" {
		return "", biz.InvalidField("reason", "理由を入れてください（あとから、なぜ直したかを確かめられるようにするためです）。")
	}
	if utf8.RuneCountInString(r) > MaxReasonRunes {
		return "", biz.InvalidField("reason", fmt.Sprintf("理由は %d 文字以内にしてください。", MaxReasonRunes))
	}
	return r, nil
}

// RetentionUntil は、取引年月日（YYYY-MM-DD）と年数から、保存期間の満了日（YYYY-MM-DD）を返す。
//
// 何年残すかは会社の税の状況で変わる（欠損金の繰越しのある年度など）。この計算は、画面に目安を出し、
// 保存期間のあいだ完全削除を断るためのもので、税務上の判断の代わりにはしない（ヘルプで税理士への確認を案内する）。
func RetentionUntil(transactedOn string, years int) string {
	if !ValidRetentionYears(years) {
		years = RetentionDefaultYears
	}
	d, err := time.Parse(timeutil.DateLayout, strings.TrimSpace(transactedOn))
	if err != nil {
		d = timeutil.Now().In(timeutil.JST)
	}
	return d.AddDate(years, 0, 0).Format(timeutil.DateLayout)
}

// Expired は、保存期間が過ぎたか（today は YYYY-MM-DD）。
func Expired(retentionUntil, today string) bool {
	if retentionUntil == "" {
		return false
	}
	return today > retentionUntil
}
