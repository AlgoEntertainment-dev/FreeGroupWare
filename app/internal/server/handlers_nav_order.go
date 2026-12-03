package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"

	"gyomu/app/internal/httpx"
)

// 上のメニューの大分類の並び（利用者ごと。本人が長押しで並べ替えた順。migrations/0105）。
//
// 並びは大分類の鍵（home・sales など）だけを持つ。どの大分類を出すかは、これまでどおり権限と使う機能で決まり、
// 並びに入っていても見られない大分類は出ない（画面が、出す大分類だけをこの順に並べる）。

// navOrderMax は、並びに入れられる鍵の数の上限（大分類の数より十分に多く）。
const navOrderMax = 40

// navOrderKey は、大分類の鍵の形（英小文字・数字・_・-。40 文字まで）。
var navOrderKey = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)

// validNavOrder は、並びの鍵が正しい形で、重なりが無いかを確かめる。
func validNavOrder(keys []string) error {
	if len(keys) > navOrderMax {
		return fmt.Errorf("並べられるのは %d 個までです。", navOrderMax)
	}
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if !navOrderKey.MatchString(k) {
			return fmt.Errorf("メニューの名前の形が正しくありません（%q）。", k)
		}
		if seen[k] {
			return fmt.Errorf("同じメニューが 2 回入っています（%q）。", k)
		}
		seen[k] = true
	}
	return nil
}

// navOrderOf は、本人の大分類の並びを返す（決めていない・読めないときは空）。
func (s *Server) navOrderOf(ctx context.Context, userID int64) []string {
	var raw string
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT nav_order_json FROM app_user WHERE id = ?`, userID).Scan(&raw); err != nil {
		return []string{}
	}
	var keys []string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil || validNavOrder(keys) != nil {
		return []string{}
	}
	return keys
}

type navOrderReq struct {
	Keys []string `json:"keys"`
}

// handleSaveNavOrder は、本人の大分類の並びを保存する（空の並びなら、決まった順に戻す）。本人の分だけ。
func (s *Server) handleSaveNavOrder(w http.ResponseWriter, r *http.Request) error {
	var req navOrderReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	keys := req.Keys
	if keys == nil {
		keys = []string{}
	}
	if err := validNavOrder(keys); err != nil {
		return httpx.UnprocessableEntity("メニューの並びを保存できません。").WithField("keys", err.Error())
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	ctx := r.Context()
	p := principalFrom(ctx)
	if _, err := s.db.Write().ExecContext(ctx,
		`UPDATE app_user SET nav_order_json = ? WHERE id = ?`, string(raw), p.UserID); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"keys": keys})
	return nil
}
