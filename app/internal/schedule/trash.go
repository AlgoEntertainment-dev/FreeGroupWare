package schedule

// ごみ箱との受け渡し: ごみ箱の一覧に出す名前と、戻すときの部屋・車の予約の重なりの確かめ。

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gyomu/app/internal/timeutil"
)

// trashLabel は、ごみ箱の一覧に出す予定の名前（非公開の予定は件名を出さない。日付をつける）。
func trashLabel(title string, e *Event) string {
	date := ""
	if e != nil && e.StartDate != "" {
		date = "（" + jpDate(e.StartDate) + "）"
	}
	if e != nil && e.IsPrivate {
		return "非公開の予定" + date
	}
	return title + date
}

// CheckRestore は、ごみ箱から戻す予定 id（くり返しの予定は、取り消した日を除くすべての回）が、部屋・車のほかの予約
// （くり返しの回を含む）と重ならないかを確かめる。重なれば、予約の保存と同じ誤り（room_conflict・vehicle_conflict）を返す。
// 戻す取引の中（deleted_at を消す前）で呼ぶ。
func CheckRestore(ctx context.Context, tx *sql.Tx, id int64) error {
	e, err := scanEvent(tx.QueryRowContext(ctx, `SELECT `+eventColumns+eventFrom+` WHERE e.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var room, vehicle sql.NullInt64
	var endAll string
	if err := tx.QueryRowContext(ctx, `SELECT room_id, vehicle_id, COALESCE(repeat_end_at, end_at) FROM schedule_event WHERE id = ?`, id).
		Scan(&room, &vehicle, &endAll); err != nil {
		return err
	}
	var list []resource
	if room.Valid {
		var name string
		_ = tx.QueryRowContext(ctx, `SELECT name FROM room WHERE id = ?`, room.Int64).Scan(&name)
		list = append(list, resource{column: "room_id", id: room.Int64, name: name, code: CodeRoomConflict,
			remedy: "予約の時間か部屋を変えてから、もう一度戻してください。", thing: "部屋"})
	}
	if vehicle.Valid {
		var name string
		_ = tx.QueryRowContext(ctx, `SELECT name FROM vehicle WHERE id = ?`, vehicle.Int64).Scan(&name)
		list = append(list, resource{column: "vehicle_id", id: vehicle.Int64, name: name, code: CodeVehicleConflict,
			remedy: "予約の時間か車を変えてから、もう一度戻してください。", thing: "車"})
	}
	if len(list) == 0 {
		return nil
	}
	from, err := timeutil.Parse(e.StartAt)
	if err != nil {
		return err
	}
	to, err := timeutil.Parse(endAll)
	if err != nil {
		return err
	}
	busy, err := expandBusy(ctx, tx, []*Event{&e}, from, to.Add(time.Second))
	if err != nil {
		return err
	}
	cands := make([]interval, len(busy))
	for i, b := range busy {
		cands[i] = b.interval
	}
	for _, rs := range list {
		// 見る人は決まっていない（非公開の予定の件名は出さない）
		if err := checkResource(ctx, tx, Viewer{}, rs, cands, id); err != nil {
			return err
		}
	}
	return nil
}
