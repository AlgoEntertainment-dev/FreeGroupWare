// Package numbering は見積番号・受注番号などの採番を担う。
//
// 重複しないことの保証は三段構えにする。
//
//  1. 採番そのものを 1 つのトランザクション内で行い、
//     版番号つきの条件更新（楽観ロック）で同時実行を検出する
//  2. 採番結果を入れる列に UNIQUE 制約を張る（DB レベルの最後の砦）
//  3. 「発行済みの最大番号」を DB の外（控えファイル）にも記録する
//
// 3 が必要なのは、バックアップから復元すると DB 全体が過去へ戻るため。
// DB の中の情報だけでは、復元後に「取引先へ渡した番号」を再発行してしまう。
// 詳しくは watermark.go を参照。
//
// カウンターは「期」（年度・月など）ごとに持つ。以前は「現在の期」1 つだけを
// 持っていたため、過去の日付の伝票を登録すると期が切り替わり、
// 現在の期の番号が 1 から振り直されて衝突していた。
package numbering

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// リセット単位。
const (
	ResetNone       = "none"
	ResetYear       = "year"
	ResetFiscalYear = "fiscal_year"
	ResetMonth      = "month"
)

// 採番の種別。文字列を散らさないため定数で持つ。
const (
	CodeQuote    = "quote"
	CodeOrder    = "order"
	CodeDelivery = "delivery"
	CodeInvoice  = "invoice"
	// CodeCreditNote は返還請求書（返品・値引き・割戻しの適格返還請求書）の番号
	CodeCreditNote = "credit_note"
	// CodeOrderAck は受注書・注文請書の番号
	CodeOrderAck = "order_ack"
	// CodeReceipt は領収書の番号
	CodeReceipt   = "receipt"
	CodeProject   = "project"
	CodeClaim     = "claim"
	CodeEmployee  = "employee"
	CodeCustomer  = "customer"
	CodeExpense   = "expense"
	CodeItem      = "item"
	CodeEquipment = "equipment"
)

var (
	// ErrRuleNotFound は採番規則が登録されていないことを表す。
	ErrRuleNotFound = errors.New("採番規則が登録されていません")
	// ErrConcurrent は同時採番を検出したことを表す。呼び出し側は再試行できる。
	ErrConcurrent = errors.New("同時に採番が行われました")
)

// Rule は採番規則。
type Rule struct {
	Code          string `json:"code"`
	Name          string `json:"name"`
	Prefix        string `json:"prefix"`
	Digits        int    `json:"digits"`
	ResetPeriod   string `json:"reset_period"`
	CurrentPeriod string `json:"current_period"`
	NextSeq       int64  `json:"next_seq"`
	Version       int    `json:"version"`
}

// PeriodKey は日付とリセット単位から「期」の識別子を作る。
//
// 会計年度は会社設定の開始月による。たとえば 4 月開始なら、
// 2026-03-31 は「2025 年度」、2026-04-01 は「2026 年度」になる。
func PeriodKey(on time.Time, resetPeriod string, fiscalStartMonth int) string {
	local := on.In(timeutil.JST)

	switch resetPeriod {
	case ResetYear:
		return fmt.Sprintf("%04d", local.Year())

	case ResetFiscalYear:
		if fiscalStartMonth < 1 || fiscalStartMonth > 12 {
			fiscalStartMonth = 4
		}
		year := local.Year()
		if int(local.Month()) < fiscalStartMonth {
			year--
		}
		return fmt.Sprintf("%04d", year)

	case ResetMonth:
		return fmt.Sprintf("%04d-%02d", local.Year(), int(local.Month()))

	default: // ResetNone
		return ""
	}
}

func loadRule(ctx context.Context, q store.Queryer, code string) (Rule, error) {
	var r Rule
	err := q.QueryRowContext(ctx, `
        SELECT code, name, prefix, digits, reset_period, current_period, next_seq, version
        FROM numbering_rule WHERE code = ?`, code).
		Scan(&r.Code, &r.Name, &r.Prefix, &r.Digits, &r.ResetPeriod,
			&r.CurrentPeriod, &r.NextSeq, &r.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("%w: %s", ErrRuleNotFound, code)
	}
	if err != nil {
		return r, fmt.Errorf("採番規則を取得できません: %w", err)
	}
	return r, nil
}

// readCounter は期ごとのカウンターを読む。無ければ exists=false。
func readCounter(ctx context.Context, q store.Queryer, code, period string) (next int64, version int, exists bool, err error) {
	err = q.QueryRowContext(ctx,
		`SELECT next_seq, version FROM numbering_counter WHERE code = ? AND period = ?`,
		code, period).Scan(&next, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, fmt.Errorf("採番の状態を取得できません: %w", err)
	}
	return next, version, true, nil
}

// Next は次の番号を採番して返す。
//
// **必ず store.DB.Tx のトランザクション内で呼ぶこと。** 採番だけを先に確定させると、
// 業務データの登録に失敗したときに番号が飛ぶ。巻き戻された採番は消費されない。
//
// on には、その伝票の基準日（見積日・受注日など）を渡す。
// 作成時刻ではなく伝票の日付で期を判定するため、月をまたいだ入力でも
// 正しい期の番号になる。
func Next(ctx context.Context, tx *sql.Tx, code string, on time.Time, fiscalStartMonth int) (string, error) {
	r, err := loadRule(ctx, tx, code)
	if err != nil {
		return "", err
	}

	period := PeriodKey(on, r.ResetPeriod, fiscalStartMonth)

	seq, version, exists, err := readCounter(ctx, tx, code, period)
	if err != nil {
		return "", err
	}

	// 復元などで DB のカウンターが過去へ戻っていても、発行済みの番号は使わない
	w := activeWatermark()
	if hw := w.Max(code, period); seq <= hw {
		seq = hw + 1
	}

	now := timeutil.NowString()
	if exists {
		// 版番号を条件に入れる。同じ期を同時に採番すると、あとから来た方は 0 行になる
		res, err := tx.ExecContext(ctx, `
            UPDATE numbering_counter SET next_seq = ?, updated_at = ?, version = version + 1
            WHERE code = ? AND period = ? AND version = ?`,
			seq+1, now, code, period, version)
		if err != nil {
			return "", fmt.Errorf("採番できません: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return "", ErrConcurrent
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
            INSERT INTO numbering_counter (code, period, next_seq, updated_at) VALUES (?, ?, ?, ?)`,
			code, period, seq+1, now); err != nil {
			if isUniqueViolation(err) {
				return "", ErrConcurrent
			}
			return "", fmt.Errorf("採番できません: %w", err)
		}
	}

	// 規則にも「最後に使った期」を残す（設定画面の表示用）
	if _, err := tx.ExecContext(ctx, `
        UPDATE numbering_rule SET current_period = ?, next_seq = ?, updated_at = ?, version = version + 1
        WHERE code = ?`, period, seq+1, now, code); err != nil {
		return "", fmt.Errorf("採番規則を更新できません: %w", err)
	}

	// 確定したときだけ、DB の外の控えにも記録する（巻き戻されたら記録しない）
	if w != nil {
		issued := seq
		store.OnCommit(tx, func() {
			if err := w.Record(code, period, issued); err != nil {
				slog.Warn("採番の控えを記録できませんでした（復元時の保護が弱まります）",
					"code", code, "period", period, "error", err)
			}
		})
	}

	return Format(r, period, seq), nil
}

// Format は規則と期・連番から番号の文字列を組み立てる。
//
// 期でリセットする場合は番号にも期を含める。
// 含めないと、年度が変わったときに同じ番号が二度発行されてしまう。
func Format(r Rule, period string, seq int64) string {
	digits := r.Digits
	if digits < 1 || digits > 12 {
		digits = 4
	}

	var b strings.Builder
	b.WriteString(r.Prefix)
	if period != "" {
		b.WriteString(period)
		b.WriteString("-")
	}
	b.WriteString(fmt.Sprintf("%0*d", digits, seq))
	return b.String()
}

// ParseNumber は番号の文字列から期と連番を読み取る（Format の逆）。
//
// 改訂の枝番（-R2 など）は無視する。規則と形が合わなければ ok=false。
// 復元時に「発行済みの最大番号」を業務データから拾い直すために使う。
func ParseNumber(r Rule, no string) (period string, seq int64, ok bool) {
	if !strings.HasPrefix(no, r.Prefix) {
		return "", 0, false
	}
	rest := no[len(r.Prefix):]
	if i := strings.LastIndex(rest, "-R"); i >= 0 && allDigits(rest[i+2:]) {
		rest = rest[:i]
	}

	parts := strings.Split(rest, "-")
	var seqPart string
	switch r.ResetPeriod {
	case ResetNone:
		if len(parts) != 1 {
			return "", 0, false
		}
		seqPart = parts[0]
	case ResetYear, ResetFiscalYear:
		if len(parts) != 2 || len(parts[0]) != 4 || !allDigits(parts[0]) {
			return "", 0, false
		}
		period, seqPart = parts[0], parts[1]
	case ResetMonth:
		if len(parts) != 3 || len(parts[0]) != 4 || len(parts[1]) != 2 ||
			!allDigits(parts[0]) || !allDigits(parts[1]) {
			return "", 0, false
		}
		period, seqPart = parts[0]+"-"+parts[1], parts[2]
	default:
		return "", 0, false
	}

	if seqPart == "" || !allDigits(seqPart) {
		return "", 0, false
	}
	var n int64
	for _, c := range seqPart {
		n = n*10 + int64(c-'0')
		if n > 1_000_000_000_000 {
			return "", 0, false
		}
	}
	return period, n, true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Preview は「次に発行される番号」を返す（採番はしない）。
//
// 画面で「この見積は Q-2026-0007 になります」と事前に見せるために使う。
// 実際の採番時にほかの人が先に取ることがあるため、確定値ではない。
func Preview(ctx context.Context, q store.Queryer, code string, on time.Time, fiscalStartMonth int) (string, error) {
	r, err := loadRule(ctx, q, code)
	if err != nil {
		return "", err
	}
	period := PeriodKey(on, r.ResetPeriod, fiscalStartMonth)
	seq, _, _, err := readCounter(ctx, q, code, period)
	if err != nil {
		return "", err
	}
	if hw := activeWatermark().Max(code, period); seq <= hw {
		seq = hw + 1
	}
	return Format(r, period, seq), nil
}

// FiscalYearStartMonth は会社設定の年度開始月を返す。
func FiscalYearStartMonth(ctx context.Context, q store.Queryer) (int, error) {
	var m int
	err := q.QueryRowContext(ctx, `SELECT fiscal_year_start_month FROM company WHERE id = 1`).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		return 4, nil // 会社情報が未登録なら 4 月開始とみなす
	}
	if err != nil {
		return 4, err
	}
	if m < 1 || m > 12 {
		return 4, nil
	}
	return m, nil
}

// NextWithRetry は同時採番を検出したときに数回だけ再試行する。
//
// 書き込み接続は 1 本に固定してあるため通常は競合しないが、
// 将来その前提が変わっても壊れないようにしておく。
func NextWithRetry(ctx context.Context, tx *sql.Tx, code string, on time.Time, fiscalStartMonth int) (string, error) {
	const attempts = 5
	var lastErr error
	for i := 0; i < attempts; i++ {
		no, err := Next(ctx, tx, code, on, fiscalStartMonth)
		if err == nil {
			return no, nil
		}
		if !errors.Is(err, ErrConcurrent) {
			return "", err
		}
		lastErr = err
	}
	return "", fmt.Errorf("採番が繰り返し競合しました。もう一度お試しください: %w", lastErr)
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
