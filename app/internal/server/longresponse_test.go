package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gyomu/app/internal/httpx"
)

// サーバー全体の書き込みの期限を過ぎても、延ばした要求の応答は最後まで届く（アクセスログの書き手を通しても）。
// 延ばさない要求は、これまでどおり期限で切れる。
func TestAllowLongResponseOutlivesWriteTimeout(t *testing.T) {
	slow := func(extend bool) http.Handler {
		return httpx.AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if extend {
				allowLongResponse(w, 10*time.Second)
			}
			time.Sleep(600 * time.Millisecond)
			_, _ = io.WriteString(w, "ok")
		}))
	}
	for _, c := range []struct{ extend, wantOK bool }{{true, true}, {false, false}} {
		ts := httptest.NewUnstartedServer(slow(c.extend))
		ts.Config.WriteTimeout = 200 * time.Millisecond
		ts.Start()
		res, err := ts.Client().Get(ts.URL)
		var body []byte
		if err == nil {
			body, err = io.ReadAll(res.Body)
			_ = res.Body.Close()
		}
		ts.Close()
		if ok := err == nil && string(body) == "ok"; ok != c.wantOK {
			t.Errorf("延ばす=%v: 届いた=%v（%v のはず）err=%v", c.extend, ok, c.wantOK, err)
		}
	}
}
