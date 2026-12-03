package server

import (
	"log/slog"
	"net/http"
	"time"
)

// 本文を読み終えるまでの期限（本文をゆっくり送り続けて、要求を受ける係〈goroutine〉とメモリーを握り続ける要求を止める）。
//
// サーバー全体の読み取りの期限（http.Server.ReadTimeout）は使わない。本文の無い要求（ファイルの取り出し・全データの書き出しなど、
// 時間のかかる応答）では、サーバーが接続の切断を見張る読み取りを始めており、期限が来ると要求の文脈が取り消されてしまうため。
// 代わりに、本文のある要求にだけ、要求ごとに期限を付ける（http.ResponseController）。本文を読み終えると、サーバーが期限を外す
// （そのあとの長い処理と応答は、書き込みの期限で決まる。allowLongResponse）。

// defaultBodyReadLimit は、本文を読み終えるまでの期限の既定（書き込みの期限〈cmd/gyomu の WriteTimeout〉と同じ 5 分。
// それより長くかかる送信は、これまでも応答を書けずに切れていた）。長い本文を受ける口は、口の中で延ばす。
const defaultBodyReadLimit = 5 * time.Minute

// bodyReadDeadline は、本文のある要求に、本文を読み終えるまでの期限（defaultBodyReadLimit）を付ける。
func bodyReadDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setBodyReadDeadline(w, r, defaultBodyReadLimit)
		next.ServeHTTP(w, r)
	})
}

// setBodyReadDeadline は、この要求の本文を読み終えるまでの期限を、いまから d のあとにする（本文を読む前に呼ぶ）。
// 本文の無い要求には付けない（上の理由。付けると、時間のかかる応答の途中で要求の文脈が取り消される）。
func setBodyReadDeadline(w http.ResponseWriter, r *http.Request, d time.Duration) {
	if !hasRequestBody(r) {
		return
	}
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(d)); err != nil {
		// 期限を付けられない書き手（試験の記録など）では、そのまま続ける
		slog.Debug("本文の読み取りの期限を付けられませんでした", "err", err)
	}
}

// hasRequestBody は、要求に本文があるか（長さ 0 と、本文の無い要求は false。長さの分からない送り方〈chunked〉は true）。
func hasRequestBody(r *http.Request) bool {
	return r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0
}
