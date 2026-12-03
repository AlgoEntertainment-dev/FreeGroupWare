package outbound

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/biz"
	"gyomu/app/internal/store"
)

// Suppression は、これ以上送らない宛先 1 件。
type Suppression struct {
	ID         int64  `json:"id"`
	Address    string `json:"address"`
	Reason     string `json:"reason"`
	Label      string `json:"label"`
	Note       string `json:"note"`
	CreatedAt  string `json:"created_at"`
	CreatedBy  string `json:"created_by"`
	ReleasedAt string `json:"released_at"`
	ReleasedBy string `json:"released_by"`
}

// Active は、いま止まっているか（解除していないか）。
func (s Suppression) Active() bool { return s.ReleasedAt == "" }

// SuppressReasons は、画面に出す理由の一覧。
func SuppressReasons() []map[string]string {
	return []map[string]string{
		{"code": SuppressBounce, "label": suppressLabel(SuppressBounce)},
		{"code": SuppressComplaint, "label": suppressLabel(SuppressComplaint)},
		{"code": SuppressUnsubscribe, "label": suppressLabel(SuppressUnsubscribe)},
		{"code": SuppressManual, "label": suppressLabel(SuppressManual)},
	}
}

func suppressLabel(reason string) string {
	switch reason {
	case SuppressBounce:
		return "宛先不明で戻ってきた"
	case SuppressComplaint:
		return "迷惑メールとして申告された"
	case SuppressUnsubscribe:
		return "先方から「送らないでほしい」と言われた"
	default:
		return "こちらの判断で止めた"
	}
}

// IsSuppressed は、その宛先が「送らない宛先」に入っているかと、その理由を返す。
func IsSuppressed(ctx context.Context, q store.Queryer, address string) (bool, string, error) {
	var reason string
	err := q.QueryRowContext(ctx, `
        SELECT reason FROM outbound_suppression
        WHERE address = ? AND released_at IS NULL
        ORDER BY id DESC LIMIT 1`, strings.ToLower(strings.TrimSpace(address))).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, reason, nil
}

// ListSuppressions は、送らない宛先の一覧を返す（解除したものを含めるかを選べる）。
func (s *Service) ListSuppressions(ctx context.Context, includeReleased bool) ([]Suppression, error) {
	where := "WHERE s.released_at IS NULL"
	if includeReleased {
		where = ""
	}
	rows, err := s.db.Read().QueryContext(ctx, `
        SELECT s.id, s.address, s.reason, s.note, s.created_at, COALESCE(u.display_name, ''),
               COALESCE(s.released_at, ''), COALESCE(r.display_name, '')
        FROM outbound_suppression s
        LEFT JOIN app_user u ON u.id = s.created_by
        LEFT JOIN app_user r ON r.id = s.released_by
        `+where+`
        ORDER BY s.id DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []Suppression{}
	for rows.Next() {
		var x Suppression
		if err := rows.Scan(&x.ID, &x.Address, &x.Reason, &x.Note, &x.CreatedAt, &x.CreatedBy,
			&x.ReleasedAt, &x.ReleasedBy); err != nil {
			return nil, err
		}
		x.Label = suppressLabel(x.Reason)
		list = append(list, x)
	}
	return list, rows.Err()
}

// Suppress は、宛先を「送らない宛先」に入れる。
func (s *Service) Suppress(ctx context.Context, address, reason, note string, a biz.Actor) error {
	addr, err := NormalizeAddress(address)
	if err != nil {
		return err
	}
	switch reason {
	case SuppressBounce, SuppressComplaint, SuppressUnsubscribe, SuppressManual:
	default:
		return biz.InvalidField("reason", "止める理由を選んでください。")
	}
	if on, _, err := IsSuppressed(ctx, s.db.Read(), addr); err != nil {
		return err
	} else if on {
		return biz.State("outbound_already_suppressed", "この宛先は、すでに「送らない宛先」に入っています。", "一覧を読み込み直してください。")
	}
	now := s.nowString()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
            INSERT INTO outbound_suppression (address, reason, note, created_at, created_by)
            VALUES (?, ?, ?, ?, ?)`, addr, reason, clipRunes(strings.TrimSpace(note), maxNoteRunes), now, actorID(a))
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		return audit.Write(ctx, tx, a.Entry(audit.ActionOutboundSuppress, "outbound_suppression", id,
			fmt.Sprintf("%s を「送らない宛先」に入れました（%s）", addr, suppressLabel(reason)),
			map[string]any{"address": addr, "reason": reason}))
	})
}

// ReleaseSuppression は、送らない宛先から外す（記録は残る）。
func (s *Service) ReleaseSuppression(ctx context.Context, id int64, a biz.Actor) error {
	now := s.nowString()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		var addr string
		err := tx.QueryRowContext(ctx,
			`SELECT address FROM outbound_suppression WHERE id = ? AND released_at IS NULL`, id).Scan(&addr)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE outbound_suppression SET released_at = ?, released_by = ? WHERE id = ?`,
			now, actorID(a), id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, a.Entry(audit.ActionOutboundRelease, "outbound_suppression", id,
			fmt.Sprintf("%s を「送らない宛先」から外しました", addr), map[string]any{"address": addr}))
	})
}
