package biz

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"sync/atomic"
	"time"

	"gyomu/app/internal/timeutil"
)

// 送信の識別子（request_key）の決まり
//
//   - 画面は、登録・申請・承認など状態を変える送信ごとに識別子を付ける。通信が切れて押し直すあいだは同じ識別子、
//     保存できた・はっきり断られたら新しい識別子にする（web/src/api/submit.ts の useSubmitKey）
//   - サーバーは、登録と同じトランザクションで識別子を控える。同じ人から同じ識別子が再び届いたら、新しく作らずに
//     最初の結果を返す（応答の replay: true と X-Gyomu-Replay ヘッダ）
//   - 別の人が同じ識別子を送ってきたら断る（ほかの人の登録の結果を返さない）
//   - 別の種類の操作・別の対象に同じ識別子が使われたら断る
//   - 控えは RequestKeyRetention（30 日）で片付ける（PurgeRequestKeys）

const (
	// CodeKeyReused は、同じ送信の識別子が別の種類の操作・別の対象に使われたときの StateError の種類。
	CodeKeyReused = "request_key_reused"
	// CodeKeyOtherUser は、ほかの人が使った送信の識別子が届いたときの StateError の種類。
	CodeKeyOtherUser = "request_key_other_user"
)

// RequestKeyRetention は、送信の識別子を控えておく期間。
//
// 押し直しは数秒〜数日のうちに起きる（開いたままの画面で週明けに押す・長い休みのあとに押す）。
// 30 日あれば年末年始・大型連休をはさんでも足り、控えの数も「1 日の登録の数 × 30」（多くて数万行）で済む。
// 画面は保存できた時点で新しい識別子にするため、30 日より古い識別子が押し直しで届くことは、ふつうは無い。
const RequestKeyRetention = 30 * 24 * time.Hour

var requestKeyRE = regexp.MustCompile(`^[A-Za-z0-9-]{8,100}$`)

// CheckRequestKey は識別子の形を確かめる（空は「識別子なし」として通す）。
func CheckRequestKey(key string) error {
	if key == "" || requestKeyRE.MatchString(key) {
		return nil
	}
	return InvalidField("request_key", "送信の識別子が正しくありません。画面を再読み込みしてください。")
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func errKeyOtherUser() error {
	return State(CodeKeyOtherUser, "この送信は、別の方の操作として受け付け済みです。",
		"画面を再読み込みしてから、もう一度操作してください。")
}

func errKeyReused() error {
	return State(CodeKeyReused, "同じ送信が別の操作に使われています。", "画面を再読み込みしてから操作し直してください。")
}

func lookupKey(ctx context.Context, q rowQuerier, key, resourceType string, actorUserID int64) (id int64, found bool, err error) {
	if key == "" {
		return 0, false, nil
	}
	if err := CheckRequestKey(key); err != nil {
		return 0, false, err
	}
	var t string
	var owner sql.NullInt64
	err = q.QueryRowContext(ctx, `SELECT resource_type, resource_id, created_by FROM request_key WHERE key = ?`, key).
		Scan(&t, &id, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	// ほかの人の識別子なら、何の操作だったかも知らせずに断る
	if !owner.Valid || owner.Int64 != actorUserID {
		return 0, false, errKeyOtherUser()
	}
	if t != resourceType {
		return 0, false, errKeyReused()
	}
	return id, true, nil
}

// ---------------------------------------------------------------------------
// 押し直し（replay）の印
//
// 同じ識別子が再び届いて前の結果を返したことを、要求の文脈に残す。親機は応答に X-Gyomu-Replay: 1 を付け
// （server の wrap）、画面は「前の操作で保存されていました（二重には登録していません）」と知らせる。
// サービスの戻り値を変えずに、どの登録・操作でも同じように伝えるため、文脈で渡す。
// ---------------------------------------------------------------------------

type replayMarkKey struct{}

// ReplayMark は、1 つの要求で前の結果を返したかを覚える。
type ReplayMark struct{ hit atomic.Bool }

// WithReplayMark は要求の文脈に印の置き場を作る（要求ごとに 1 回）。
func WithReplayMark(ctx context.Context) (context.Context, *ReplayMark) {
	m := &ReplayMark{}
	return context.WithValue(ctx, replayMarkKey{}, m), m
}

// Replayed は、前の結果を返したか。
func (m *ReplayMark) Replayed() bool { return m != nil && m.hit.Load() }

// MarkReplay は「前の結果を返した」と印を付ける（識別子が見つかったとき）。
func MarkReplay(ctx context.Context) {
	if m, ok := ctx.Value(replayMarkKey{}).(*ReplayMark); ok {
		m.hit.Store(true)
	}
}

// Replayed は、ctx の要求で前の結果を返したか。
func Replayed(ctx context.Context) bool {
	m, _ := ctx.Value(replayMarkKey{}).(*ReplayMark)
	return m.Replayed()
}

// LookupRequestKey は、同じ送信の識別子（二重クリック・通信の再試行）で、すでに作ったものがあればその ID を返す。
// 識別子が空なら何もしない（found は false）。ほかの人の識別子・別の種類の操作の識別子なら断る（409）。
// 登録と同じトランザクション（tx）の中で呼び、登録したら同じ tx で SaveRequestKey を呼ぶ。
func LookupRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, actorUserID int64) (id int64, found bool, err error) {
	id, found, err = lookupKey(ctx, tx, key, resourceType, actorUserID)
	if found {
		MarkReplay(ctx)
	}
	return id, found, err
}

// PeekRequestKey は、トランザクションの外で識別子を先に確かめる（大きなファイルを受け取り直す前など）。
// 見つかれば押し直しの印を付ける。二重登録の防止は、登録と同じ tx の LookupRequestKey で行う（これは早道だけ）。
func PeekRequestKey(ctx context.Context, q rowQuerier, key, resourceType string, actorUserID int64) (int64, bool, error) {
	id, found, err := lookupKey(ctx, q, key, resourceType, actorUserID)
	if found {
		MarkReplay(ctx)
	}
	return id, found, err
}

// LookupActionKey は、状態を変える操作（発行・承認・取消など）の識別子がすでに控えてあるかを返す。
// 同じ人・同じ操作・同じ対象なら found。対象が違えば「別の操作に使われている」として断る。
func LookupActionKey(ctx context.Context, q rowQuerier, key, action string, targetID, actorUserID int64) (bool, error) {
	id, found, err := lookupKey(ctx, q, key, action, actorUserID)
	if err != nil || !found {
		return false, err
	}
	if id != targetID {
		return false, errKeyReused()
	}
	MarkReplay(ctx)
	return true, nil
}

// SaveRequestKey は送信の識別子を控える（同じ識別子の再送で二重に作らないように）。
func SaveRequestKey(ctx context.Context, tx *sql.Tx, key, resourceType string, id, actorUserID int64) error {
	if key == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO request_key (key, resource_type, resource_id, created_by, created_at) VALUES (?, ?, ?, ?, ?)`,
		key, resourceType, id, actorUserID, timeutil.NowString())
	return err
}

// DeleteRequestKey は控えを消す。登録のあとの続きの処理（承認の申請など）が失敗し、登録そのものを取り消したときに使う
// （控えが残ると、押し直しても「前の操作で保存されていました」と答えてしまうため）。
func DeleteRequestKey(ctx context.Context, q execer, key string) error {
	if key == "" {
		return nil
	}
	_, err := q.ExecContext(ctx, `DELETE FROM request_key WHERE key = ?`, key)
	return err
}

// PurgeRequestKeys は、now から RequestKeyRetention より前に控えた識別子を片付け、消した数を返す。
func PurgeRequestKeys(ctx context.Context, q execer, now time.Time) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM request_key WHERE created_at < ?`, timeutil.Format(now.Add(-RequestKeyRetention)))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
