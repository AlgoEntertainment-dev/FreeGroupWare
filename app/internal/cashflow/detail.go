package cashflow

// 資金繰りの内訳（2026-09-26 の持ち主の指示）。
//
// 合計だけでは「どの請求・どの買掛でそうなったか」が分からないので、1 件ずつ並べる。
//
// **新しい記録は作らない。**すでにある請求書・入金・買掛・支払を読むだけ。
//
// 出すもの
//
//	入る予定 … 発行済みの請求書（請求額・入金済み・返還済み・**残り**・期日・期日超過）
//	出る予定 … 買掛（金額・払った額・**残り**・期日・期日超過。仕入は計上済みのものだけ）
//	入った   … 入金の記録（どの請求へいくら充てたか）
//	出た     … 支払の記録（**振込はしていない。記録だけ**）
//
// **部分入金・部分支払が分かるようにする。**請求額と入金済みを並べて出し、
// 残りだけを予定として数える（合計の側と同じ数え方）。
//
// **取り消したものは出さない。**取り消した請求書・仕入・支払は、予定にも実績にも入れない。

import (
	"context"

	"gyomu/app/internal/timeutil"
)

// 内訳の種類。
const (
	KindInPlan    = "in_plan"    // 入る予定（請求書）
	KindOutPlan   = "out_plan"   // 出る予定（買掛）
	KindInActual  = "in_actual"  // 入った（入金）
	KindOutActual = "out_actual" // 出た（支払）
)

// Item は内訳の 1 行。
type Item struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
	No   string `json:"no"`
	// Party は相手（お客様・仕入先）
	Party string `json:"party"`
	// On は予定日（予定）または動いた日（実績）
	On string `json:"on"`
	// Amount は、その伝票の金額（請求額・買掛の額・入出金の額）
	Amount int64 `json:"amount"`
	// Settled は、すでに入った（払った）額。**部分入出金が分かるように出す**
	Settled int64 `json:"settled"`
	// Remaining は残り（予定の行だけ。実績の行では 0）
	Remaining int64 `json:"remaining"`
	// Overdue は、期日を過ぎているか（予定の行だけ）
	Overdue bool `json:"overdue"`
	// Path は画面の行き先
	Path string `json:"path"`
	// Note は補足（返還請求の額など）
	Note string `json:"note"`
}

// Detail は、ある期間の内訳。
type Detail struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Items []Item `json:"items"`
	// BalanceNote は、残高の意味の説明（合計の画面と同じ文）
	BalanceNote string `json:"balance_note"`
}

// DetailInput は内訳を出す条件。
type DetailInput struct {
	From      string
	To        string
	CanSeeIn  bool
	CanSeeOut bool
}

// Details は、その期間の入出金を 1 件ずつ返す。
//
// 見る権限の無い側は返さない（件数にも入れない）。
func (s *Service) Details(ctx context.Context, in DetailInput) (Detail, error) {
	q := s.db.Read()
	out := Detail{From: in.From, To: in.To, Items: []Item{}, BalanceNote: balanceNote}
	today := todayOf(s)

	if in.CanSeeIn {
		// 入る予定（発行済みで、まだ残りのある請求書）
		rows, err := q.QueryContext(ctx, `
            SELECT i.id, i.invoice_no, COALESCE(c.name, ''), i.payment_due_on,
                   i.total, i.paid_amount, i.credited_amount
              FROM invoice i LEFT JOIN customer c ON c.id = i.customer_id
             WHERE i.deleted_at IS NULL AND i.status = 'issued'
               AND i.total - i.paid_amount - i.credited_amount > 0
               AND i.payment_due_on IS NOT NULL AND i.payment_due_on BETWEEN ? AND ?
             ORDER BY i.payment_due_on, i.id`, in.From, in.To)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var x Item
			var credited int64
			if err := rows.Scan(&x.ID, &x.No, &x.Party, &x.On, &x.Amount, &x.Settled, &credited); err != nil {
				_ = rows.Close()
				return out, err
			}
			x.Kind, x.Path = KindInPlan, "/invoices/"+itoa(x.ID)
			x.Remaining = x.Amount - x.Settled - credited
			x.Overdue = x.On < today
			if credited > 0 {
				x.Note = "返還 " + yen(credited)
			}
			out.Items = append(out.Items, x)
		}
		if err := rows.Close(); err != nil {
			return out, err
		}

		// 入った（入金の記録）。**取り消した入金は出さない**（cancelled_at）
		if err := s.appendRows(ctx, `
            SELECT p.id, '入金 #' || p.id, COALESCE(c.name, ''), p.paid_on, p.amount
              FROM payment p LEFT JOIN customer c ON c.id = p.customer_id
             WHERE p.deleted_at IS NULL AND p.cancelled_at IS NULL AND p.paid_on BETWEEN ? AND ?
             ORDER BY p.paid_on, p.id`, in.From, in.To, KindInActual, "/payments/", &out); err != nil {
			return out, err
		}
	}

	if in.CanSeeOut {
		// 出る予定（まだ残りのある買掛。仕入を計上したものだけ）
		rows, err := q.QueryContext(ctx, `
            SELECT pa.id, pu.purchase_no, sp.name, pa.due_on, pa.amount,
                   COALESCE((SELECT SUM(a.amount) FROM supplier_payment_allocation a
                               JOIN supplier_payment s2 ON s2.id = a.supplier_payment_id
                              WHERE a.payable_id = pa.id AND s2.status = 'confirmed'), 0)
              FROM payable pa
              JOIN purchase pu ON pu.id = pa.purchase_id
              JOIN supplier sp ON sp.id = pa.supplier_id
             WHERE pa.status IN ('open','partial') AND pu.status = 'confirmed'
               AND pa.due_on BETWEEN ? AND ?
             ORDER BY pa.due_on, pa.id`, in.From, in.To)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var x Item
			if err := rows.Scan(&x.ID, &x.No, &x.Party, &x.On, &x.Amount, &x.Settled); err != nil {
				_ = rows.Close()
				return out, err
			}
			x.Kind, x.Path = KindOutPlan, "/payables/"+itoa(x.ID)
			x.Remaining = x.Amount - x.Settled
			x.Overdue = x.On < today
			out.Items = append(out.Items, x)
		}
		if err := rows.Close(); err != nil {
			return out, err
		}

		// 出た（支払の記録。**振込はしていない**）
		if err := s.appendRows(ctx, `
            SELECT sp.id, sp.payment_no, s.name, sp.paid_on, sp.amount
              FROM supplier_payment sp JOIN supplier s ON s.id = sp.supplier_id
             WHERE sp.status = 'confirmed' AND sp.paid_on BETWEEN ? AND ?
             ORDER BY sp.paid_on, sp.id`, in.From, in.To, KindOutActual, "/supplier-payments/", &out); err != nil {
			return out, err
		}
	}
	return out, nil
}

// appendRows は、実績（入金・支払）の行を足す。
func (s *Service) appendRows(ctx context.Context, q, from, to, kind, path string, out *Detail) error {
	rows, err := s.db.Read().QueryContext(ctx, q, from, to)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var x Item
		if err := rows.Scan(&x.ID, &x.No, &x.Party, &x.On, &x.Amount); err != nil {
			return err
		}
		x.Kind, x.Path = kind, path+itoa(x.ID)
		out.Items = append(out.Items, x)
	}
	return rows.Err()
}

// todayOf は、この会社の今日（試験では差し替えた時計に従う）。
func todayOf(s *Service) string {
	return timeutil.DateIn(s.now(), timeutil.JST)
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [21]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// yen は金額を「1,234 円」の形にする（補足の文に使う）。
func yen(v int64) string {
	s := itoa(v)
	out := make([]byte, 0, len(s)+len(s)/3+1)
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	return string(out) + " 円"
}
