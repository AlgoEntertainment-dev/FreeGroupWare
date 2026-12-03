package server

import (
	"net/http/httptest"
	"testing"
)

// この端末からの接続かどうか（初期設定と業務データの保存場所の設定に使う）: 接続元（RemoteAddr）が loopback で、
// 開いた名前が localhost・127.0.0.1・::1 のときだけ。転送のヘッダー（X-Forwarded-For・X-Forwarded-Host）は見ない。
func TestLoopbackRequest(t *testing.T) {
	for _, c := range []struct {
		remote, host string
		from, name   bool
	}{
		{"127.0.0.1:50000", "localhost:8765", true, true},
		{"127.0.0.1:50000", "127.0.0.1:8765", true, true},
		{"[::1]:50000", "[::1]:8765", true, true},
		{"127.0.0.1:50000", "LOCALHOST", true, true},
		{"192.168.1.20:50000", "localhost:8765", false, true},
		{"10.8.0.5:50000", "127.0.0.1:8765", false, true},
		{"127.0.0.1:50000", "gyomu-office.local:8765", true, false},
		{"127.0.0.1:50000", "192.168.1.10:8765", true, false},
		{"garbage", "localhost", false, true},
	} {
		r := httptest.NewRequest("POST", "/api/setup", nil)
		r.RemoteAddr, r.Host = c.remote, c.host
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		r.Header.Set("X-Forwarded-Host", "localhost")
		from, name := loopbackRequest(r)
		if from != c.from || name != c.name {
			t.Errorf("%s・%s: 接続元 %v・名前 %v（%v・%v のはず）", c.remote, c.host, from, name, c.from, c.name)
		}
	}
}
