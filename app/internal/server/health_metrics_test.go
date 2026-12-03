package server

// 死活の確かめに足した数（応答の速さ・ログインが通っているか）の試験。

import (
	"strings"
	"testing"
	"time"
)

// この 5 分の応答の速さ（95% の値）。遅いものが混じると、その目盛りまで上がる。
func TestRequestMetricsP95(t *testing.T) {
	now := time.Date(2026, 9, 16, 10, 0, 30, 0, time.UTC)
	m := &requestMetrics{now: func() time.Time { return now }}
	if got := m.p95MS(); got != 0 {
		t.Fatalf("要求が無いときは 0: %d", got)
	}
	// 100 件のうち 90 件が速く、10 件が遅い → 95% 目は遅いほうに入る
	for i := 0; i < 90; i++ {
		m.record(200, false, 3*time.Millisecond)
	}
	for i := 0; i < 10; i++ {
		m.record(200, false, 900*time.Millisecond)
	}
	if got := m.p95MS(); got != 1000 {
		t.Fatalf("95%% の応答: %d ミリ秒（1000 のはず）", got)
	}
	// 100 件のうち 95 件が速ければ、95% 目は速いほう（目盛りの上の端 5 ミリ秒）
	m2 := &requestMetrics{now: func() time.Time { return now }}
	for i := 0; i < 95; i++ {
		m2.record(200, false, 3*time.Millisecond)
	}
	for i := 0; i < 5; i++ {
		m2.record(200, false, 900*time.Millisecond)
	}
	if got := m2.p95MS(); got != 5 {
		t.Fatalf("95%% の応答: %d ミリ秒（5 のはず）", got)
	}
	// 5 分より前の分は数えない
	now = now.Add(6 * time.Minute)
	if got := m.p95MS(); got != 0 {
		t.Fatalf("古い分を数えました: %d", got)
	}
	// いちばん上の目盛りより遅いものは、5 秒より遅いことが分かる値で出す
	m.record(200, false, 20*time.Second)
	if got := m.p95MS(); got != latencyOverMS {
		t.Fatalf("とても遅いとき: %d", got)
	}
}

// ログインの試みと、通らなかった数（ログイン ID・送信元は数えない）。
func TestRequestMetricsLogins(t *testing.T) {
	now := time.Date(2026, 9, 16, 10, 0, 30, 0, time.UTC)
	m := &requestMetrics{now: func() time.Time { return now }}
	m.record(200, true, 20*time.Millisecond)  // 通った
	m.record(401, true, 20*time.Millisecond)  // 通らなかった
	m.record(429, true, 20*time.Millisecond)  // 通らなかった（続けて間違えて止められた）
	m.record(503, true, 20*time.Millisecond)  // 通らなかった（止めているあいだ）
	m.record(200, false, 20*time.Millisecond) // ログインでない要求は数えない
	tries, failures := m.lastLogins5()
	if tries != 4 || failures != 3 {
		t.Fatalf("ログイン: 試み %d・通らなかった %d", tries, failures)
	}
	now = now.Add(6 * time.Minute)
	if tries, failures := m.lastLogins5(); tries != 0 || failures != 0 {
		t.Fatalf("古い分を数えました: %d・%d", tries, failures)
	}
}

// 死活の確かめの「名前=値」の行に、足した 3 つが出る。
func TestHealthTextHasNewFields(t *testing.T) {
	rep := HealthReport{Status: "ok", Edition: "local", Database: "ok",
		P95MS: 250, Logins5m: 8, LoginFailures5m: 8}
	text := rep.Text()
	for _, want := range []string{"p95_ms=250", "logins_5m=8", "login_failures_5m=8"} {
		if !strings.Contains(text, want) {
			t.Errorf("死活の確かめに %q がありません:\n%s", want, text)
		}
	}
}
