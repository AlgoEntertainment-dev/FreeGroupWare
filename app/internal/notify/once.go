package notify

import (
	"context"
	"time"

	"gyomu/app/internal/store"
	"gyomu/app/internal/timeutil"
)

// CreateUnlessUnread は、同じ種類・同じ件名のお知らせが within のあいだに作られていて、まだ読んでいない人がいれば、新しく作らない
// （外付けの媒体が外れたまま、毎日のバックアップが失敗し続けても、同じお知らせを積み重ねない）。
// 作らなかったときは 0 を返す。読んだあと・within を過ぎたあとに同じことが起きれば、また知らせる。
func CreateUnlessUnread(ctx context.Context, q store.Queryer, n New, within time.Duration) (int64, error) {
	if n.Kind == "" {
		n.Kind = KindSystem
	}
	var recent int
	err := q.QueryRowContext(ctx, `
        SELECT COUNT(*) FROM notification n
        JOIN notification_recipient nr ON nr.notification_id = n.id
        WHERE n.kind = ? AND n.title = ? AND nr.read_at IS NULL AND nr.dismissed_at IS NULL AND n.created_at > ?`,
		n.Kind, n.Title, timeutil.Format(timeutil.Now().Add(-within))).Scan(&recent)
	if err == nil && recent > 0 {
		return 0, nil
	}
	return Create(ctx, q, n)
}
