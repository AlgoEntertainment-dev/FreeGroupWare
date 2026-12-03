package sales

// 発行した帳票を、発行の時点で固定する。
//
//   - 見積（確定）・納品（登録）・請求書（発行）・返還請求書（発行）の時点で、帳票に載せる内容をすべて
//     sales_document_snapshot に 1 回だけ書く（DB の trigger で変更・削除を断る）
//   - 発行済みの帳票の画面・PDF・Excel・再ダウンロードは、この写しだけから作る（Snapshot.PrintDocument が 1 つの入口）。
//     あとでお客様・会社の情報を変えても、発行済みの帳票は変わらない
//   - この仕組みの前に発行した帳票（写しが無い）は、写しを自動では作らない。今の登録内容で組み立てて表示し、
//     「発行時点の内容ではない」ことを画面・PDF に示す。管理者が明示して固定したものは basis = migration で残す

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/printdoc"
	"gyomu/app/internal/salesscope"
	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// SnapshotFormat は、固定した帳票の中身（payload）の形の版。形を変えるときは版を上げ、前の版も読めるようにする。
const SnapshotFormat = 1

// 固定の根拠（sales_document_snapshot.basis）。
const (
	// SnapshotBasisIssue は、発行（見積の確定・納品の登録・請求書の発行）の時点で固定したもの
	SnapshotBasisIssue = "issue"
	// SnapshotBasisMigration は、この仕組みの前に発行した帳票を、管理者があとから移行時点の情報で固定したもの（発行時点ではない）
	SnapshotBasisMigration = "migration"
	// SnapshotStateLegacy は、写しの無い、この仕組みの前に発行した帳票（画面の表示用。DB には書かない）
	SnapshotStateLegacy = "legacy"
)

// 帳票の種類（sales_document_snapshot.doc_type・sales_document_link の種類）。
const (
	DocQuote      = "quote"
	DocDelivery   = "delivery"
	DocInvoice    = "invoice"
	DocCreditNote = "credit_note"
	// DocOrderAck は受注書・注文請書
	DocOrderAck = "order_ack"
	// DocReceipt は領収書
	DocReceipt = "receipt"
)

// 帳票どうしの関連（sales_document_link.relation）。
const (
	// RelCorrects は、訂正版がどの帳票を訂正したか
	RelCorrects = "corrects"
	// RelSupersedes は、新しい版がどの版を差し替えたか
	RelSupersedes = "supersedes"
	// RelReissues は、取り消した帳票を作り直したこと
	RelReissues = "reissues"
)

// 関連する帳票の種類（SnapshotRef.Type。salesscope の種類と同じ名前）。
const (
	RefQuote    = "quote"
	RefOrder    = "sales_order"
	RefDelivery = "delivery"
	RefInvoice  = "invoice"
	RefPayment  = "payment"
)

// addDocumentLink は、帳票どうしの関連を 1 行足す（追記だけ。DB の trigger が変更・削除を断る）。
func addDocumentLink(ctx context.Context, tx *sql.Tx, fromType string, fromID int64, relation, toType string, toID int64,
	reason string, actorID int64) error {
	var by any
	if actorID > 0 {
		by = actorID
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO sales_document_link (from_type, from_id, relation, to_type, to_id, reason, created_at, created_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, fromType, fromID, relation, toType, toID, reason, timeutil.NowString(), by)
	return translateDBError(err)
}

// PriceBasisTaxExcluded は「単価・金額は税抜」。このアプリの単価・金額はすべて税抜で、税込の単価は受け付けない
// （1 つの帳票に税込と税抜が混ざらない）。
const PriceBasisTaxExcluded = "tax_excluded"

// 状態の誤りの種類。
const (
	// CodeTotalsMismatch は、帳票の金額が、明細から税率ごとに 1 回の端数処理で計算し直した金額と合わないこと
	CodeTotalsMismatch = "totals_mismatch"
	// CodeAlreadyFrozen は、すでに固定した帳票をもう一度固定しようとしたこと
	CodeAlreadyFrozen = "already_frozen"
	// CodeNotIssued は、発行していない帳票を固定しようとしたこと
	CodeNotIssued = "not_issued"
	// CodeRetained は、発行した帳票と、その記録を消そう・変えようとしたこと
	CodeRetained = "issued_document_retained"
)

// SnapshotParty は宛先（発行時点のお客様の情報）。
type SnapshotParty struct {
	CustomerID   int64  `json:"customer_id"`
	CustomerCode string `json:"customer_code"`
	CustomerType string `json:"customer_type"`
	Name         string `json:"name"`
	Honorific    string `json:"honorific"`
	PostalCode   string `json:"postal_code"`
	Address      string `json:"address"`
	// Contact は先方の部署・担当者（「様」「御中」まで含む）
	Contact string `json:"contact"`
}

// SnapshotIssuer は発行者（発行時点の自社の情報）。
type SnapshotIssuer struct {
	Name       string `json:"name"`
	PostalCode string `json:"postal_code"`
	Address    string `json:"address"`
	Phone      string `json:"phone"`
	Fax        string `json:"fax"`
	Email      string `json:"email"`
	// RegNo は適格請求書発行事業者の登録番号（T＋13 桁。未登録なら空）
	RegNo string `json:"reg_no"`
	// Staff は自社の担当者
	Staff string `json:"staff"`
}

// SnapshotLine は明細の 1 行。
type SnapshotLine struct {
	LineNo int `json:"line_no"`
	// Date は取引の日（請求書・返還請求書の明細。YYYY-MM-DD。無ければ空）
	Date          string `json:"date"`
	ItemName      string `json:"item_name"`
	Spec          string `json:"spec"`
	QuantityMilli int64  `json:"quantity_milli"`
	QuantityText  string `json:"quantity_text"`
	Unit          string `json:"unit"`
	UnitPrice     int64  `json:"unit_price"`
	TaxRate       int    `json:"tax_rate"`
	// Reduced は軽減税率（8%）の対象
	Reduced bool   `json:"reduced"`
	Amount  int64  `json:"amount"`
	Note    string `json:"note"`
}

// SnapshotTaxRow は税率ごとの合計（適格請求書の記載事項）。
type SnapshotTaxRow struct {
	TaxRate int `json:"tax_rate"`
	// Gross は、その税率の明細の合計（税抜。値引きの行を含む）
	Gross int64 `json:"gross"`
	// Discount は、伝票全体の値引きのうち、この税率に割り振った額
	Discount int64 `json:"discount"`
	// Taxable は税率ごとに区分した対価の額（税抜。値引きを引いたあと）
	Taxable int64 `json:"taxable_amount"`
	// Tax は税率ごとの消費税額（端数処理は、この帳票のこの税率で 1 回だけ）
	Tax int64 `json:"tax_amount"`
}

// SnapshotRef は関連する帳票。画面へ返すときは、見る人が見られるものだけに絞る（RedactFrozen）。
type SnapshotRef struct {
	// Type は quote・sales_order・delivery・invoice
	Type string `json:"type"`
	ID   int64  `json:"id"`
	No   string `json:"no"`
	Date string `json:"date"`
}

// Snapshot は、発行した時点の帳票の内容。画面・PDF・Excel はこれだけから作る。
type Snapshot struct {
	Format  int    `json:"format"`
	Basis   string `json:"basis"`
	FixedAt string `json:"fixed_at"`

	DocType string `json:"doc_type"`
	DocID   int64  `json:"doc_id"`
	Title   string `json:"title"`
	Number  string `json:"number"`
	// Date は帳票の日付（見積日・納品日・請求日・返還の日）
	Date         string `json:"date"`
	ValidUntil   string `json:"valid_until,omitempty"`
	PeriodFrom   string `json:"period_from,omitempty"`
	PeriodTo     string `json:"period_to,omitempty"`
	PaymentDueOn string `json:"payment_due_on,omitempty"`
	Subject      string `json:"subject"`
	Lead         string `json:"lead"`
	TotalLabel   string `json:"total_label"`

	Recipient SnapshotParty  `json:"recipient"`
	Issuer    SnapshotIssuer `json:"issuer"`

	// PriceBasis は単価・金額の税抜・税込の区分（いまは常に tax_excluded）
	PriceBasis string `json:"price_basis"`
	// Rounding は消費税の端数処理（floor / ceil / round）。明細から計算し直して確かめた方法。分からないときは空
	Rounding string `json:"rounding"`

	ShowDate bool             `json:"show_date"`
	Lines    []SnapshotLine   `json:"lines"`
	Subtotal int64            `json:"subtotal"`
	Discount int64            `json:"discount"`
	TaxTotal int64            `json:"tax_total"`
	Total    int64            `json:"total"`
	TaxRows  []SnapshotTaxRow `json:"tax_rows"`

	BankAccount string `json:"bank_account,omitempty"`
	Notes       string `json:"notes"`

	// Related は関連する見積・受注・納品・請求書（番号と日付）
	Related []SnapshotRef `json:"related,omitempty"`
	// Corrects は、この帳票が訂正した前の帳票（修正インボイス）
	Corrects *SnapshotRef `json:"corrects,omitempty"`
	// CreditKind・Reason は返還請求書の種類（返品・値引きなど）と理由
	CreditKind string `json:"credit_kind,omitempty"`
	Reason     string `json:"reason,omitempty"`

	// --- 受注書・注文請書（DocOrderAck）。形は同じで、使う帳票のときだけ値が入る ---
	// AckKind は confirmation（受注書）・acceptance（注文請書）
	AckKind  string `json:"ack_kind,omitempty"`
	Revision int    `json:"revision,omitempty"`
	// SupersedesNo は、この版が差し替えた前の版の番号
	SupersedesNo string `json:"supersedes_no,omitempty"`
	// CustomerPONo・CustomerPOOn はお客様の注文書の番号・日付（注文請書）
	CustomerPONo  string `json:"customer_po_no,omitempty"`
	CustomerPOOn  string `json:"customer_po_on,omitempty"`
	DeliveryTerms string `json:"delivery_terms,omitempty"`
	PaymentTerms  string `json:"payment_terms,omitempty"`

	// --- 領収書（DocReceipt） ---
	// Purpose は但し書き（「〜代として」）
	Purpose string `json:"purpose,omitempty"`
	// PaidOn・PaymentMethod は、代金を受け取った日と方法
	PaidOn        string `json:"paid_on,omitempty"`
	PaymentMethod string `json:"payment_method,omitempty"`
	// ReissueOfNo は、取り消した領収書を作り直したときの、元の領収番号
	ReissueOfNo string `json:"reissue_of_no,omitempty"`
	// Simple が true なら、合計欄は税込の 1 行だけにする（領収書。税抜・消費税の内訳を持たない）
	Simple bool `json:"simple,omitempty"`

	// roundingOK は、保存した金額が明細から計算し直した金額と一致したか（保存しない）
	roundingOK bool
}

// relatedNos は、関連する帳票のうち種類 t の番号を返す。
func (s *Snapshot) relatedNos(t string) []string {
	var out []string
	for _, r := range s.Related {
		if r.Type == t {
			out = append(out, r.No)
		}
	}
	return out
}

// RoundingLabel は端数処理の表示名。
func RoundingLabel(mode string) string {
	switch mode {
	case RoundFloor:
		return "切り捨て"
	case RoundCeil:
		return "切り上げ"
	case RoundHalf:
		return "四捨五入"
	default:
		return "不明"
	}
}

// PriceBasisLabel は税抜・税込の区分の表示名。
func PriceBasisLabel(basis string) string {
	if basis == PriceBasisTaxExcluded {
		return "税抜"
	}
	return basis
}

// PrintView は、PDF・Excel と同じ並び・同じ言葉の帳票の中身（画面はこれを表示する）。
type PrintView struct {
	*printdoc.Document
	Totals []printdoc.TotalLine `json:"totals"`
}

// newPrintView は、帳票の中身を画面用の形にする。
// 並びの項目が 1 つも無いとき、Go の nil の並びは JSON で null になり、画面が読めずに落ちる
// （2026-09-16 の実ブラウザの確かめで、特記事項の無い見積・納品・請求書の詳細が
// 「Cannot read properties of null」で開けなかった）。**必ず空の並び `[]` にして返す。**
func newPrintView(d *printdoc.Document) *PrintView {
	if d != nil {
		if d.Fields == nil {
			d.Fields = []printdoc.Field{}
		}
		if d.Lines == nil {
			d.Lines = []printdoc.Line{}
		}
		if d.TaxRows == nil {
			d.TaxRows = []printdoc.TaxRow{}
		}
		if d.Extra == nil {
			d.Extra = []printdoc.Field{}
		}
	}
	totals := d.TotalLines()
	if totals == nil {
		totals = []printdoc.TotalLine{}
	}
	return &PrintView{Document: d, Totals: totals}
}

// FrozenDocument は、発行済みの帳票の画面に出す「帳票の内容」と、その根拠。
type FrozenDocument struct {
	// State は issue（発行の時点で固定）・migration（移行時点の情報で固定。発行時点ではない）・
	// legacy（固定する前に発行した帳票。今の登録内容で組み立てたもの）
	State string `json:"state"`
	// Label は State の表示名
	Label string `json:"label"`
	// Notice は、画面に出す注意（legacy・migration のとき）
	Notice  string `json:"notice"`
	FixedAt string `json:"fixed_at"`
	FixedBy string `json:"fixed_by"`
	// CanFreeze は「移行時点の情報で固定する」を出してよいか（legacy のときだけ。権限の絞り込みは HTTP 層）
	CanFreeze       bool             `json:"can_freeze"`
	Rounding        string           `json:"rounding"`
	RoundingLabel   string           `json:"rounding_label"`
	PriceBasis      string           `json:"price_basis"`
	PriceBasisLabel string           `json:"price_basis_label"`
	TaxRows         []SnapshotTaxRow `json:"tax_rows"`
	// Related は関連する帳票（見る人が見られるものだけ。RedactFrozen で絞る）
	Related []SnapshotRef `json:"related"`
	// Print は、PDF・Excel と同じ帳票の中身（印・注意書きを含む）
	Print *PrintView `json:"print"`

	// Snapshot は、帳票の元（画面へは Print と上の項目だけを返す）
	Snapshot *Snapshot `json:"-"`
}

// StoredSnapshot は DB から読んだ写しと、その記録。
type StoredSnapshot struct {
	Snapshot *Snapshot
	Basis    string
	FixedAt  string
	FixedBy  string
	Note     string
}

// ---------------------------------------------------------------------------
// 読む・書く
// ---------------------------------------------------------------------------

// LoadSnapshot は、帳票の写しを読む（無ければ nil）。中身の SHA-256 を確かめ、合わなければ誤りにする。
func LoadSnapshot(ctx context.Context, q store.Queryer, docType string, docID int64) (*StoredSnapshot, error) {
	var (
		st           StoredSnapshot
		format       int
		payload, sum string
	)
	err := q.QueryRowContext(ctx, `
        SELECT s.basis, s.format, s.payload, s.payload_sha256, s.note, s.created_at, COALESCE(u.display_name, '')
        FROM sales_document_snapshot s LEFT JOIN app_user u ON u.id = s.created_by
        WHERE s.doc_type = ? AND s.doc_id = ?`, docType, docID).
		Scan(&st.Basis, &format, &payload, &sum, &st.Note, &st.FixedAt, &st.FixedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	got := sha256.Sum256([]byte(payload))
	if hex.EncodeToString(got[:]) != sum {
		return nil, fmt.Errorf("発行した帳票（%s %d）の写しが壊れています（中身の確かめの値が合いません）。バックアップから戻してください", docType, docID)
	}
	if format < 1 || format > SnapshotFormat {
		return nil, fmt.Errorf("発行した帳票（%s %d）の写しの形（版 %d）を、この版のアプリは読めません", docType, docID, format)
	}
	var snap Snapshot
	if err := json.Unmarshal([]byte(payload), &snap); err != nil {
		return nil, fmt.Errorf("発行した帳票（%s %d）の写しを読めません: %w", docType, docID, err)
	}
	st.Snapshot = &snap
	return &st, nil
}

// saveSnapshot は写しを 1 回だけ書く（同じ帳票の 2 回目は DB の一意索引で断られる）。
func saveSnapshot(ctx context.Context, tx *sql.Tx, snap *Snapshot, basis string, actorID int64, note string) error {
	snap.Format = SnapshotFormat
	snap.Basis = basis
	snap.FixedAt = timeutil.NowString()
	payload, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(payload)
	var by any
	if actorID > 0 {
		by = actorID
	}
	_, err = tx.ExecContext(ctx, `
        INSERT INTO sales_document_snapshot (doc_type, doc_id, basis, format, payload, payload_sha256, note, created_at, created_by)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		snap.DocType, snap.DocID, basis, SnapshotFormat, string(payload), hex.EncodeToString(sum[:]), note, snap.FixedAt, by)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return stateError(CodeAlreadyFrozen, "この帳票は、すでに発行した時点の内容で固定しています。", "画面を読み込み直してください。")
	}
	return err
}

// freezeIssued は、発行（確定・登録）と同じトランザクションで、帳票の内容を固定する。
//
// strict なら、保存した金額が、明細から税率ごとに 1 回の端数処理で計算し直した金額と合わないときに発行を断る
// （請求書・返還請求書。消費税の額が、記載した対価の額から計算できない帳票を出さないため）。
func freezeIssued(ctx context.Context, tx *sql.Tx, docType string, id, actorID int64, strict bool) (*Snapshot, error) {
	snap, err := buildSnapshot(ctx, tx, docType, id, false)
	if err != nil {
		return nil, err
	}
	if strict && !snap.roundingOK {
		return nil, stateError(CodeTotalsMismatch,
			fmt.Sprintf("%s %s の金額が、明細から税率ごとに計算し直した金額と合わないため、発行を止めました（保存している消費税 %s）。",
				snap.Title, snap.Number, FormatYen(snap.TaxTotal)),
			"この帳票を取りやめて、作り直してください。直らないときは、サポートへ番号を知らせてください。")
	}
	return snap, saveSnapshot(ctx, tx, snap, SnapshotBasisIssue, actorID, "")
}

// frozenView は、発行済みの帳票の画面に出す内容を返す（発行していない帳票は nil）。Print は呼ぶ側が付ける。
func frozenView(ctx context.Context, q store.Queryer, docType string, id int64, issued bool) (*FrozenDocument, error) {
	st, err := LoadSnapshot(ctx, q, docType, id)
	if err != nil {
		return nil, err
	}
	var v *FrozenDocument
	switch {
	case st != nil:
		v = &FrozenDocument{State: st.Basis, FixedAt: st.FixedAt, FixedBy: st.FixedBy, Snapshot: st.Snapshot}
		if st.Basis == SnapshotBasisMigration {
			v.Label = "移行時点の情報で固定（発行時点ではない）"
			v.Notice = migrationNotice(st.FixedAt, st.FixedBy)
		} else {
			v.Label = "発行した時点の内容"
		}
	case issued:
		live, err := buildSnapshot(ctx, q, docType, id, true)
		if err != nil {
			return nil, err
		}
		v = &FrozenDocument{State: SnapshotStateLegacy, Label: "発行時点の内容を保存していない帳票",
			Notice: legacyNotice(docType), Snapshot: live, CanFreeze: true}
	default:
		return nil, nil
	}
	snap := v.Snapshot
	v.Rounding, v.RoundingLabel = snap.Rounding, RoundingLabel(snap.Rounding)
	v.PriceBasis, v.PriceBasisLabel = snap.PriceBasis, PriceBasisLabel(snap.PriceBasis)
	v.TaxRows = append([]SnapshotTaxRow{}, snap.TaxRows...)
	v.Related = append([]SnapshotRef{}, snap.Related...)
	return v, nil
}

// RedactFrozen は、画面へ返す帳票の内容の「関連する帳票」から、見る人が見られないもの（範囲の外・権限が無い）を除く。
//
// 帳票に印刷した記載（明細の「納品 …」・納品書の受注番号・訂正前の番号）は帳票そのものの内容のため、Print には残る
// （その帳票を見てよい人は、PDF でも同じものを見られる）。
func RedactFrozen(ctx context.Context, q store.Queryer, f *FrozenDocument, a LinkAccess) error {
	if f == nil || len(f.Related) == 0 {
		return nil
	}
	access := map[string]salesscope.Access{RefQuote: a.Quote, RefOrder: a.Order, RefDelivery: a.Delivery,
		RefInvoice: a.Invoice, RefPayment: a.Payment}
	kinds := map[string]salesscope.Kind{RefQuote: salesscope.Quote, RefOrder: salesscope.Order,
		RefDelivery: salesscope.Delivery, RefInvoice: salesscope.Invoice, RefPayment: salesscope.Payment}
	ids := map[string][]int64{}
	for _, r := range f.Related {
		ids[r.Type] = append(ids[r.Type], r.ID)
	}
	visible := map[string]map[int64]bool{}
	for t, list := range ids {
		k, ok := kinds[t]
		if !ok {
			continue
		}
		v, err := salesscope.VisibleIDs(ctx, q, k, list, access[t])
		if err != nil {
			return err
		}
		visible[t] = v
	}
	kept := make([]SnapshotRef, 0, len(f.Related))
	for _, r := range f.Related {
		if visible[r.Type][r.ID] {
			kept = append(kept, r)
		}
	}
	f.Related = kept
	return nil
}

// legacyNotice は、この仕組みの前に発行した帳票の画面に出す注意。
func legacyNotice(docType string) string {
	const head = "この帳票は、発行した時点の内容を保存する仕組み（2026 年 9 月）の前に発行したものです。"
	const tail = "発行したときの内容と違う場合があり、過去の状態を完全には再現できないことがあります。"
	switch docType {
	case DocInvoice:
		return head + "発行者の名称・住所・電話・登録番号は発行したときの写しですが、宛先（お客様の名前・住所）と振込先は、今の登録内容で表示しています。" + tail
	case DocQuote:
		return head + "宛先・担当者・自社の情報は、今のお客様・会社・社員の登録内容で表示しています（金額と明細は確定したときのままです）。" + tail
	default:
		return head + "宛先・担当者・自社の情報は、今のお客様・会社・社員の登録内容で表示しています（金額と明細は登録したときのままです）。" + tail
	}
}

func migrationNotice(fixedAt, fixedBy string) string {
	who := fixedBy
	if who == "" {
		who = "（記録なし）"
	}
	return "この帳票は、発行した時点の内容を保存する仕組みの前に発行したもので、" + jstDateTime(fixedAt) + "に" + who +
		"さんが、その時点のお客様・会社の情報で固定しました（発行した時点の情報ではありません）。これより後にお客様・会社の情報を変えても、この帳票は変わりません。"
}

// legacyFooter は、写しの無い発行済みの帳票の PDF・Excel に入れる注意。
const legacyFooter = "※この帳票は、発行時点の内容を保存する前に発行したため、宛先などを今の登録内容で表示しています（発行時と異なる場合があります）。"

func migrationFooter(fixedAt string) string {
	return "※" + jstDate(fixedAt) + "に、その時点の登録内容で固定した帳票です（発行した時点の内容ではありません）。"
}

// frozenFooter は、固定の根拠に合わせて、帳票の下に注意を足す（発行の時点で固定したものには足さない）。
func frozenFooter(d *printdoc.Document, f *FrozenDocument) {
	if f == nil {
		return
	}
	var note string
	switch f.State {
	case SnapshotStateLegacy:
		note = legacyFooter
	case SnapshotBasisMigration:
		note = migrationFooter(f.FixedAt)
	default:
		return
	}
	if d.Footer != "" {
		d.Footer += "\n"
	}
	d.Footer += note
}

// ---------------------------------------------------------------------------
// 移行時点の情報で固定する（管理者が明示して行う。発行時点ではない）
// ---------------------------------------------------------------------------

// FreezeLegacy は、この仕組みの前に発行した帳票（写しが無い）を、いまのお客様・会社の情報で固定する。
//
// 発行した時点の情報ではないため basis = migration で残し、画面・PDF にもそう示す。操作履歴に残す。
func (s *Service) FreezeLegacy(ctx context.Context, docType string, id int64, actor Actor) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		no, issued, err := issuedState(ctx, tx, docType, id)
		if err != nil {
			return err
		}
		if !issued {
			return stateError(CodeNotIssued, "発行（確定）していない帳票は固定できません。", "発行した時点で、自動で固定されます。")
		}
		existing, err := LoadSnapshot(ctx, tx, docType, id)
		if err != nil {
			return err
		}
		if existing != nil {
			return stateError(CodeAlreadyFrozen, "この帳票は、すでに固定しています。", "画面を読み込み直してください。")
		}
		snap, err := buildSnapshot(ctx, tx, docType, id, true)
		if err != nil {
			return err
		}
		if err := saveSnapshot(ctx, tx, snap, SnapshotBasisMigration, actor.UserID, "移行時点の情報で固定（発行時点ではない）"); err != nil {
			return err
		}
		return audit.Write(ctx, tx, actor.entry(audit.ActionUpdate, docType, id,
			fmt.Sprintf("%s %s を、移行時点（いま）のお客様・会社の情報で固定しました（発行した時点の情報ではありません）", snap.Title, no),
			map[string]any{"basis": SnapshotBasisMigration, "recipient": snap.Recipient.Name, "issuer": snap.Issuer.Name,
				"issuer_reg_no": snap.Issuer.RegNo, "total": snap.Total}))
	})
}

// issuedState は、帳票の番号と、発行（確定）済みかを返す。
func issuedState(ctx context.Context, q store.Queryer, docType string, id int64) (no string, issued bool, err error) {
	var query string
	switch docType {
	case DocQuote:
		query = `SELECT quote_no, confirmed_at IS NOT NULL FROM quote WHERE id = ? AND deleted_at IS NULL`
	case DocDelivery:
		query = `SELECT delivery_no, 1 FROM delivery WHERE id = ? AND deleted_at IS NULL`
	case DocInvoice:
		query = `SELECT invoice_no, issued_at IS NOT NULL FROM invoice WHERE id = ? AND deleted_at IS NULL`
	case DocCreditNote:
		query = `SELECT credit_no, issued_at IS NOT NULL FROM credit_note WHERE id = ? AND deleted_at IS NULL`
	case DocOrderAck:
		query = `SELECT ack_no, issued_at IS NOT NULL FROM order_ack WHERE id = ? AND deleted_at IS NULL`
	case DocReceipt:
		query = `SELECT receipt_no, issued_at IS NOT NULL FROM receipt WHERE id = ? AND deleted_at IS NULL`
	default:
		return "", false, fmt.Errorf("内部エラー: 不正な帳票の種類 %q", docType)
	}
	err = q.QueryRowContext(ctx, query, id).Scan(&no, &issued)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, store.ErrNotFound
	}
	return no, issued, err
}

// ---------------------------------------------------------------------------
// 組み立て（発行の時点・写しの無い帳票の表示）
// ---------------------------------------------------------------------------

// buildSnapshot は、いまの DB の内容から帳票の内容を組み立てる。
//
// legacy が true なら、写しの無い発行済みの帳票の表示・移行時点の固定のため（請求書の発行者は、発行したときの写しの列を使う）。
func buildSnapshot(ctx context.Context, q store.Queryer, docType string, id int64, legacy bool) (*Snapshot, error) {
	switch docType {
	case DocQuote:
		return buildQuoteSnapshot(ctx, q, id)
	case DocDelivery:
		return buildDeliverySnapshot(ctx, q, id)
	case DocInvoice:
		return buildInvoiceSnapshot(ctx, q, id, legacy)
	case DocCreditNote:
		return buildCreditNoteSnapshot(ctx, q, id)
	case DocOrderAck:
		return buildOrderAckSnapshot(ctx, q, id)
	case DocReceipt:
		return buildReceiptSnapshot(ctx, q, id)
	}
	return nil, fmt.Errorf("内部エラー: 不正な帳票の種類 %q", docType)
}

func buildQuoteSnapshot(ctx context.Context, q store.Queryer, id int64) (*Snapshot, error) {
	var (
		no, subject, quotedOn, validUntil, staff, note, parentNo, parentOn string
		customerID                                                         int64
		contactID, parentID                                                *int64
		t                                                                  Totals
	)
	err := q.QueryRowContext(ctx, `
        SELECT q.quote_no, q.customer_id, q.contact_id, q.subject, q.quoted_on, COALESCE(q.valid_until, ''),
               COALESCE(e.last_name || ' ' || e.first_name, ''), q.subtotal, q.discount, q.tax_total, q.total, q.note,
               q.parent_quote_id, COALESCE(pq.quote_no, ''), COALESCE(pq.quoted_on, '')
        FROM quote q LEFT JOIN employee e ON e.id = q.staff_employee_id
        LEFT JOIN quote pq ON pq.id = q.parent_quote_id
        WHERE q.id = ? AND q.deleted_at IS NULL`, id).
		Scan(&no, &customerID, &contactID, &subject, &quotedOn, &validUntil, &staff,
			&t.Subtotal, &t.Discount, &t.TaxTotal, &t.Total, &note, &parentID, &parentNo, &parentOn)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	lines, err := LoadQuoteLines(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if t.Rows, err = LoadTaxSummary(ctx, q, "quote", id); err != nil {
		return nil, err
	}
	comp := LoadCompany(ctx, q)
	recipient, err := snapshotRecipient(ctx, q, customerID, contactID)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{
		DocType: DocQuote, DocID: id, Title: "御見積書", Number: no, Date: quotedOn, ValidUntil: validUntil,
		Subject: subject, Lead: "下記のとおりお見積り申し上げます。", TotalLabel: "御見積金額（税込）",
		Recipient: recipient, Issuer: snapshotIssuer(comp, staff), Notes: note,
	}
	if parentID != nil && parentNo != "" {
		snap.Related = append(snap.Related, SnapshotRef{Type: RefQuote, ID: *parentID, No: parentNo, Date: parentOn})
	}
	fillAmounts(snap, lines, nil, t, comp.Rounding)
	return snap, nil
}

func buildDeliverySnapshot(ctx context.Context, q store.Queryer, id int64) (*Snapshot, error) {
	var (
		no, orderNo, orderedOn, subject, staff, deliveredOn, note, quoteNo, quotedOn string
		customerID                                                                   int64
		contactID, orderID, quoteID                                                  *int64
		t                                                                            Totals
	)
	err := q.QueryRowContext(ctx, `
        SELECT d.delivery_no, d.customer_id, d.order_id, COALESCE(so.order_no, ''), COALESCE(so.ordered_on, ''),
               COALESCE(so.subject, ''), so.contact_id, COALESCE(e.last_name || ' ' || e.first_name, ''),
               d.delivered_on, d.subtotal, d.tax_total, d.total, d.note,
               so.source_quote_id, COALESCE(qt.quote_no, ''), COALESCE(qt.quoted_on, '')
        FROM delivery d
        LEFT JOIN sales_order so ON so.id = d.order_id
        LEFT JOIN employee e ON e.id = so.staff_employee_id
        LEFT JOIN quote qt ON qt.id = so.source_quote_id
        WHERE d.id = ? AND d.deleted_at IS NULL`, id).
		Scan(&no, &customerID, &orderID, &orderNo, &orderedOn, &subject, &contactID, &staff, &deliveredOn,
			&t.Subtotal, &t.TaxTotal, &t.Total, &note, &quoteID, &quoteNo, &quotedOn)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	lines, err := LoadDeliveryLines(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if t.Rows, err = LoadTaxSummary(ctx, q, "delivery", id); err != nil {
		return nil, err
	}
	comp := LoadCompany(ctx, q)
	recipient, err := snapshotRecipient(ctx, q, customerID, contactID)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{
		DocType: DocDelivery, DocID: id, Title: "納品書", Number: no, Date: deliveredOn,
		Subject: subject, Lead: "下記のとおり納品いたしました。", TotalLabel: "合計金額（税込）",
		Recipient: recipient, Issuer: snapshotIssuer(comp, staff), Notes: note,
	}
	if orderID != nil && orderNo != "" {
		snap.Related = append(snap.Related, SnapshotRef{Type: RefOrder, ID: *orderID, No: orderNo, Date: orderedOn})
	}
	if quoteID != nil && quoteNo != "" {
		snap.Related = append(snap.Related, SnapshotRef{Type: RefQuote, ID: *quoteID, No: quoteNo, Date: quotedOn})
	}
	fillAmounts(snap, lines, nil, t, comp.Rounding)
	return snap, nil
}

func buildInvoiceSnapshot(ctx context.Context, q store.Queryer, id int64, legacy bool) (*Snapshot, error) {
	var (
		no, invoicedOn, periodFrom, periodTo, dueOn, note string
		issuerName, issuerAddress, issuerTel, issuerRegNo string
		customerID                                        int64
		t                                                 Totals
	)
	err := q.QueryRowContext(ctx, `
        SELECT i.invoice_no, i.customer_id, i.invoiced_on, COALESCE(i.period_from, ''), COALESCE(i.period_to, ''),
               COALESCE(i.payment_due_on, ''), i.subtotal, i.discount, i.tax_total, i.total, i.note,
               i.issuer_name, i.issuer_address, i.issuer_tel, i.issuer_reg_no
        FROM invoice i WHERE i.id = ? AND i.deleted_at IS NULL`, id).
		Scan(&no, &customerID, &invoicedOn, &periodFrom, &periodTo, &dueOn,
			&t.Subtotal, &t.Discount, &t.TaxTotal, &t.Total, &note,
			&issuerName, &issuerAddress, &issuerTel, &issuerRegNo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	lines, err := LoadInvoiceLines(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if t.Rows, err = LoadTaxSummary(ctx, q, "invoice", id); err != nil {
		return nil, err
	}
	comp := LoadCompany(ctx, q)
	recipient, err := snapshotRecipient(ctx, q, customerID, nil)
	if err != nil {
		return nil, err
	}
	issuer := snapshotIssuer(comp, "")
	if legacy && issuerName != "" {
		// 発行したときに書き写した自社の情報（住所には〒を含めて保存している）
		issuer = SnapshotIssuer{Name: issuerName, Address: issuerAddress, Phone: issuerTel, RegNo: issuerRegNo}
	}
	snap := &Snapshot{
		DocType: DocInvoice, DocID: id, Title: "請求書", Number: no, Date: invoicedOn,
		PeriodFrom: periodFrom, PeriodTo: periodTo, PaymentDueOn: dueOn,
		Subject: strings.Join(distinctStrings(ctx, q, `SELECT DISTINCT so.subject FROM invoice_line il JOIN sales_order so ON so.id = il.order_id
            WHERE il.invoice_id = ? AND so.subject <> '' ORDER BY so.subject LIMIT 3`, id), "、"),
		Lead: "下記のとおりご請求申し上げます。", TotalLabel: "ご請求金額（税込）", ShowDate: true,
		Recipient: recipient, Issuer: issuer, Notes: note, BankAccount: strings.TrimSpace(comp.BankAccount),
	}
	for _, rq := range []struct{ typ, query string }{
		{RefDelivery, `SELECT DISTINCT d.id, d.delivery_no, d.delivered_on FROM invoice_line il
            JOIN delivery_line dl ON dl.id = il.delivery_line_id JOIN delivery d ON d.id = dl.delivery_id
            WHERE il.invoice_id = ? ORDER BY d.delivery_no`},
		{RefOrder, `SELECT DISTINCT so.id, so.order_no, so.ordered_on FROM invoice_line il JOIN sales_order so ON so.id = il.order_id
            WHERE il.invoice_id = ? ORDER BY so.order_no`},
		{RefQuote, `SELECT DISTINCT qt.id, qt.quote_no, qt.quoted_on FROM invoice_line il JOIN sales_order so ON so.id = il.order_id
            JOIN quote qt ON qt.id = so.source_quote_id WHERE il.invoice_id = ? ORDER BY qt.quote_no`},
	} {
		refs, err := loadRefs(ctx, q, rq.typ, rq.query, id)
		if err != nil {
			return nil, err
		}
		snap.Related = append(snap.Related, refs...)
	}
	snap.Corrects = correctedRef(ctx, q, id)
	fillAmounts(snap, lines, invoiceLineSources(ctx, q, id), t, comp.Rounding)
	return snap, nil
}

// loadRefs は、関連する帳票（id・番号・日付を選ぶ query）を読む。
func loadRefs(ctx context.Context, q store.Queryer, typ, query string, args ...any) ([]SnapshotRef, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SnapshotRef
	for rows.Next() {
		r := SnapshotRef{Type: typ}
		if err := rows.Scan(&r.ID, &r.No, &r.Date); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// fillAmounts は明細と税率ごとの合計を写し、端数処理の方法を明細から計算し直して確かめる。
func fillAmounts(snap *Snapshot, lines []DocLine, sources map[int64]lineSource, stored Totals, preferred string) {
	snap.PriceBasis = PriceBasisTaxExcluded
	snap.Lines = make([]SnapshotLine, 0, len(lines))
	gross := map[int]int64{}
	for _, l := range lines {
		sl := SnapshotLine{
			LineNo: l.LineNo, ItemName: l.ItemName, Spec: l.Spec, QuantityMilli: l.QuantityMilli,
			QuantityText: FormatQuantity(l.QuantityMilli), Unit: l.Unit, UnitPrice: l.UnitPrice, TaxRate: l.TaxRate,
			Reduced: l.TaxRate == 8, Amount: l.Amount, Note: l.Note,
		}
		if src, ok := sources[l.ID]; ok {
			sl.Date = src.deliveredOn
			sl.Note = "納品 " + src.deliveryNo
		}
		snap.Lines = append(snap.Lines, sl)
		gross[l.TaxRate] += l.Amount
	}
	snap.Subtotal, snap.Discount, snap.TaxTotal, snap.Total = stored.Subtotal, stored.Discount, stored.TaxTotal, stored.Total
	snap.TaxRows = make([]SnapshotTaxRow, 0, len(stored.Rows))
	for _, r := range stored.Rows {
		row := SnapshotTaxRow{TaxRate: r.TaxRate, Gross: gross[r.TaxRate], Taxable: r.Taxable, Tax: r.Tax}
		if stored.Discount > 0 {
			row.Discount = row.Gross - row.Taxable
		}
		snap.TaxRows = append(snap.TaxRows, row)
	}
	snap.Rounding, snap.roundingOK = inferRounding(lines, stored, preferred)
}

// inferRounding は、保存した金額を明細から再現できる端数処理の方法を返す（会社の設定を先に試す）。
//
// 消費税は「帳票ごと・税率ごとに 1 回」の端数処理（Compute）で計算している。どの方法でも再現できなければ ok は false。
func inferRounding(lines []DocLine, stored Totals, preferred string) (string, bool) {
	for _, mode := range []string{preferred, RoundFloor, RoundHalf, RoundCeil} {
		if mode == "" {
			continue
		}
		if sameTotals(Compute(ToTaxLines(lines), stored.Discount, mode), stored) {
			return mode, true
		}
	}
	return "", false
}

func sameTotals(a, b Totals) bool {
	if a.Subtotal != b.Subtotal || a.Discount != b.Discount || a.TaxTotal != b.TaxTotal || a.Total != b.Total ||
		len(a.Rows) != len(b.Rows) {
		return false
	}
	for i := range a.Rows {
		if a.Rows[i] != b.Rows[i] {
			return false
		}
	}
	return true
}

// snapshotRecipient は宛先を組み立てる（お客様がごみ箱にあっても、記録の名前・住所を使う）。
func snapshotRecipient(ctx context.Context, q store.Queryer, customerID int64, contactID *int64) (SnapshotParty, error) {
	var c Customer
	err := q.QueryRowContext(ctx, `
        SELECT id, code, name, customer_type, postal_code, address1, address2, contact_department
        FROM customer WHERE id = ?`, customerID).
		Scan(&c.ID, &c.Code, &c.Name, &c.CustomerType, &c.PostalCode, &c.Address1, &c.Address2, &c.ContactDepartment)
	if errors.Is(err, sql.ErrNoRows) {
		return SnapshotParty{}, store.ErrNotFound
	}
	if err != nil {
		return SnapshotParty{}, err
	}
	p := recipientOf(&c, contactLine(ctx, q, contactID))
	return SnapshotParty{
		CustomerID: c.ID, CustomerCode: c.Code, CustomerType: c.CustomerType,
		Name: p.Name, Honorific: p.Honorific, PostalCode: p.PostalCode, Address: p.Address, Contact: p.Contact,
	}, nil
}

func snapshotIssuer(comp Company, staff string) SnapshotIssuer {
	return SnapshotIssuer{
		Name: comp.Name, PostalCode: comp.PostalCode, Address: comp.Address, Phone: comp.Phone,
		Fax: comp.Fax, Email: comp.Email, RegNo: comp.RegNo, Staff: staff,
	}
}

// correctedRef は、請求書 id が訂正した前の請求書（無ければ nil）。
func correctedRef(ctx context.Context, q store.Queryer, id int64) *SnapshotRef {
	r := SnapshotRef{Type: RefInvoice}
	err := q.QueryRowContext(ctx, `
        SELECT i.id, i.invoice_no, i.invoiced_on FROM sales_document_link l JOIN invoice i ON i.id = l.to_id
        WHERE l.from_type = 'invoice' AND l.from_id = ? AND l.relation = 'corrects' AND l.to_type = 'invoice'
        ORDER BY l.id DESC LIMIT 1`, id).Scan(&r.ID, &r.No, &r.Date)
	if err != nil {
		return nil
	}
	return &r
}

// ---------------------------------------------------------------------------
// 帳票（PDF・Excel）へ
// ---------------------------------------------------------------------------

// PrintDocument は、帳票の内容から PDF・Excel の元（printdoc.Document）を作る。印（下書き・取消など）は呼ぶ側が付ける。
//
// 画面・PDF・Excel の内容はここだけで決める（同じ写しからは、いつ作っても同じ帳票になる）。
func (s *Snapshot) PrintDocument() *printdoc.Document {
	d := &printdoc.Document{
		Kind: s.DocType, Title: s.Title, Number: s.Number,
		Fields: s.fields(),
		Recipient: printdoc.Party{
			Name: s.Recipient.Name, Honorific: s.Recipient.Honorific, PostalCode: s.Recipient.PostalCode,
			Address: s.Recipient.Address, Contact: s.Recipient.Contact,
		},
		Issuer: printdoc.Issuer{
			Name: s.Issuer.Name, PostalCode: s.Issuer.PostalCode, Address: s.Issuer.Address, Phone: s.Issuer.Phone,
			Fax: s.Issuer.Fax, Email: s.Issuer.Email, RegNo: s.Issuer.RegNo, Staff: s.Issuer.Staff,
		},
		Subject: s.Subject, Lead: s.Lead, TotalLabel: s.TotalLabel, ShowDate: s.ShowDate,
		Subtotal: s.Subtotal, Discount: s.Discount, TaxTotal: s.TaxTotal, Total: s.Total,
		Simple: s.Simple, Notes: s.Notes, CreatedAt: s.createdAt(),
	}
	d.Lines = make([]printdoc.Line, 0, len(s.Lines))
	for _, l := range s.Lines {
		d.Lines = append(d.Lines, printdoc.Line{
			Date: printdoc.ShortDate(l.Date), Item: l.ItemName, Spec: l.Spec, Quantity: l.QuantityText, Unit: l.Unit,
			UnitPrice: l.UnitPrice, TaxRate: l.TaxRate, Amount: l.Amount, Note: l.Note,
		})
	}
	d.TaxRows = make([]printdoc.TaxRow, 0, len(s.TaxRows))
	for _, r := range s.TaxRows {
		d.TaxRows = append(d.TaxRows, printdoc.TaxRow{Rate: r.TaxRate, Taxable: r.Taxable, Tax: r.Tax, Discount: r.Discount})
	}
	if s.BankAccount != "" {
		d.Extra = append(d.Extra, printdoc.Field{Label: "お振込先", Value: s.BankAccount})
	}
	if s.Corrects != nil {
		d.Extra = append(d.Extra, printdoc.Field{Label: "訂正",
			Value: "この請求書は、請求書 " + s.Corrects.No + "（" + printdoc.JapaneseDate(s.Corrects.Date) +
				"付け）の記載を訂正したものです。訂正前の請求書は取り消しました。"})
	}
	switch s.DocType {
	case DocCreditNote:
		d.Extra = append(d.Extra, creditNoteExtra(s)...)
	case DocOrderAck:
		d.Extra = append(d.Extra, orderAckExtra(s)...)
	case DocReceipt:
		d.Extra = append(d.Extra, receiptExtra(s)...)
	}
	if d.HasReducedRate() {
		d.Footer = reducedRateFooter
	}
	if s.DocType == DocReceipt {
		// 領収書は適格請求書ではないことを、帳票にも書いておく
		d.Footer = strings.TrimSpace(d.Footer + "\n" + ReceiptNotInvoiceNotice)
	}
	return d
}

func (s *Snapshot) fields() []printdoc.Field {
	var f []printdoc.Field
	switch s.DocType {
	case DocQuote:
		f = []printdoc.Field{{Label: "見積番号", Value: s.Number}, {Label: "見積日", Value: printdoc.JapaneseDate(s.Date)}}
		if s.ValidUntil != "" {
			f = append(f, printdoc.Field{Label: "有効期限", Value: printdoc.JapaneseDate(s.ValidUntil)})
		}
	case DocDelivery:
		f = []printdoc.Field{{Label: "納品番号", Value: s.Number}, {Label: "納品日", Value: printdoc.JapaneseDate(s.Date)}}
		if nos := s.relatedNos(RefOrder); len(nos) > 0 {
			f = append(f, printdoc.Field{Label: "受注番号", Value: nos[0]})
		}
	case DocInvoice:
		f = []printdoc.Field{{Label: "請求番号", Value: s.Number}, {Label: "請求日", Value: printdoc.JapaneseDate(s.Date)}}
		if s.PeriodFrom != "" && s.PeriodTo != "" {
			f = append(f, printdoc.Field{Label: "対象期間", Value: printdoc.ShortDate(s.PeriodFrom) + "〜" + printdoc.ShortDate(s.PeriodTo)})
		}
		if s.PaymentDueOn != "" {
			f = append(f, printdoc.Field{Label: "お支払期限", Value: printdoc.JapaneseDate(s.PaymentDueOn)})
		}
		if s.Corrects != nil {
			f = append(f, printdoc.Field{Label: "訂正前の請求番号", Value: s.Corrects.No})
		}
	case DocCreditNote:
		f = creditNoteFields(s)
	case DocOrderAck:
		f = orderAckFields(s)
	case DocReceipt:
		f = receiptFields(s)
	}
	return f
}

// createdAt は PDF の作成日時。固定した帳票は固定した日時（いつ作り直しても同じ PDF になるように）、そうでなければ今。
func (s *Snapshot) createdAt() time.Time {
	if s.FixedAt != "" {
		if t, err := time.Parse(time.RFC3339, s.FixedAt); err == nil {
			return t
		}
	}
	return timeutil.Now()
}

// jstDateTime は保存用の日時（UTC）を日本時間の「2026/09/10 15:04」にする。
func jstDateTime(ts string) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return ts
	}
	return t.In(timeutil.JST).Format("2006/01/02 15:04")
}
