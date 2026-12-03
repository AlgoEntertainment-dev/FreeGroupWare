package auth_test

// 端末の名前（ログイン中の端末の一覧に出す）。
//
// ブラウザの名乗り（User-Agent）は自由に書ける文字なので、そのまま画面へ出さず、
// 決まった言葉に当てはめる。当てはまらなければ「ほかの端末」。

import (
	"strings"
	"testing"

	"gyomu/app/internal/auth"
)

func TestDeviceLabel(t *testing.T) {
	cases := []struct {
		ua   string
		want string
	}{
		{
			ua:   "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1",
			want: "iPhone の Safari",
		},
		{
			ua:   "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/126.0 Mobile/15E148 Safari/604.1",
			want: "iPhone の Chrome",
		},
		{
			ua:   "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Mobile Safari/537.36",
			want: "Android の Chrome",
		},
		{
			ua:   "Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/604.1",
			want: "iPad の Safari",
		},
		{
			ua:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 Edg/126.0.0.0",
			want: "Windows の Edge",
		},
		{
			ua:   "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36",
			want: "Mac の Chrome",
		},
		{
			ua:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:127.0) Gecko/20100101 Firefox/127.0",
			want: "Windows の Firefox",
		},
		{ua: "", want: "不明な端末"},
		{ua: "curl/8.7.1", want: "ほかの端末"},
	}
	for _, c := range cases {
		if got := auth.DeviceLabel(c.ua); got != c.want {
			t.Errorf("DeviceLabel(%q) = %q（%q を期待）", c.ua, got, c.want)
		}
	}
}

// 名乗りに細工をされても、その文字を画面へそのまま出さない。
func TestDeviceLabelDoesNotEchoTheUserAgent(t *testing.T) {
	for _, ua := range []string{
		`<script>alert(1)</script>`,
		`Mozilla/5.0 (iPhone) <img src=x onerror=alert(1)> Safari/604.1`,
		strings.Repeat("A", 500),
	} {
		got := auth.DeviceLabel(ua)
		if strings.ContainsAny(got, "<>&\"'") {
			t.Errorf("端末の名前に、名乗りの文字がそのまま出ています: %q", got)
		}
		if len([]rune(got)) > 30 {
			t.Errorf("端末の名前が長すぎます: %q", got)
		}
	}
}
