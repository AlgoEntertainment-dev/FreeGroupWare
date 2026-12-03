package server

import (
	"log/slog"
	"net/http"
	"time"
)

// 時間のかかる応答（全データの書き出し・ファイルの取り出し・更新の確かめ）の書き込みの期限。
// サーバー全体の書き込みの期限（cmd/gyomu の WriteTimeout。5 分）のままだと、遅い回線（VPN など）で途中で切れるため、その要求だけ延ばす。
const (
	exportAllWriteLimit    = 2 * time.Hour
	fileDownloadWriteLimit = time.Hour
)

// allowLongResponse は、この要求の応答の書き込みの期限を、いまから d のあとまで延ばす（ほかの要求は 5 分のまま）。
func allowLongResponse(w http.ResponseWriter, d time.Duration) {
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d)); err != nil {
		// 延ばせない書き手（試験の記録など）では、そのまま続ける
		slog.Debug("応答の書き込みの期限を延ばせませんでした", "err", err)
	}
}
