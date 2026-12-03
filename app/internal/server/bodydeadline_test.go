package server

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 本文を読み終えるまでの期限（bodydeadline.go）:
//   - 本文を途中で止めた要求は、期限で切れる（係を握り続けない）
//   - 本文を読み終えたあとの長い処理は、期限を過ぎても取り消されない（サーバーが期限を外す）
//   - 本文の無い要求には期限を付けない（時間のかかる応答の途中で、要求の文脈が取り消されない）
func TestBodyReadDeadlineCutsStalledBodiesButNotLongWork(t *testing.T) {
	h := bodyReadDeadline(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setBodyReadDeadline(w, r, 200*time.Millisecond)
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "stalled", http.StatusRequestTimeout)
			return
		}
		select {
		case <-time.After(600 * time.Millisecond):
		case <-r.Context().Done():
			http.Error(w, "canceled", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. 本文を途中で止める → 期限で切れる
	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	start := time.Now()
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: example\r\nContent-Length: 100\r\n\r\nabc"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "408") || time.Since(start) > 3*time.Second {
		t.Fatalf("本文を止めた要求: %q %v（%v）", line, err, time.Since(start))
	}

	// 2. 本文を読み終えたあとの長い処理（期限より長い）は、取り消されない
	res, err := ts.Client().Post(ts.URL, "text/plain", strings.NewReader("本文"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Errorf("本文を読み終えたあとの長い処理: %d %s", res.StatusCode, body)
	}

	// 3. 本文の無い要求の長い処理も、取り消されない
	res, err = ts.Client().Get(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Errorf("本文の無い要求の長い処理: %d %s", res.StatusCode, body)
	}
}
