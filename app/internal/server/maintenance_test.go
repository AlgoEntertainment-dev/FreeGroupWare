package server

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// 止めるところで新しく受け付けない長い作業（書き出し・ファイルの取り出し）の経路。
func TestLongRoutes(t *testing.T) {
	for _, c := range []struct {
		method, pattern string
		want            bool
	}{
		{"GET", "/api/export/all", true}, {"GET", "/api/customers/export", true}, {"GET", "/api/attachments/{id}/download", true},
		{"GET", "/api/documents/{id}/versions/{no}/preview", true}, {"GET", "/api/mail/attachments/{id}", true},
		{"GET", "/api/customers", false}, {"GET", "/api/mail/attachments", false}, {"POST", "/api/export/all", false},
	} {
		if got := longRoute(route{method: c.method, pattern: c.pattern}); got != c.want {
			t.Errorf("%s %s: %v（%v のはず）", c.method, c.pattern, got, c.want)
		}
	}
}

// アプリを止めるところでも受け付ける要求（見る・検索・ログイン・ログアウト・再認証）。
func TestAllowedWhileDraining(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/customers", true}, {"HEAD", "/api/customers", true}, {"POST", "/api/search", true},
		{"POST", "/api/auth/login", true}, {"POST", "/api/auth/logout", true}, {"POST", "/api/auth/reauth", true},
		{"POST", "/api/customers", false}, {"PATCH", "/api/company", false}, {"DELETE", "/api/customers/1", false},
		{"POST", "/api/backups", false}, {"POST", "/api/me/password", false},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := allowedWhileDraining(r); got != c.want {
			t.Errorf("%s %s: %v（%v のはず）", c.method, c.path, got, c.want)
		}
	}
}

// この 5 分の要求と誤り（500 番台）の数。5 分より前の分は数えない。
func TestRequestMetrics(t *testing.T) {
	now := time.Date(2026, 9, 16, 10, 0, 30, 0, time.UTC)
	m := &requestMetrics{now: func() time.Time { return now }}
	for i := 0; i < 10; i++ {
		m.record(200, false, 3*time.Millisecond)
	}
	m.record(500, false, 3*time.Millisecond)
	now = now.Add(2 * time.Minute)
	m.record(503, false, 3*time.Millisecond)
	if total, errs := m.last5(); total != 12 || errs != 2 {
		t.Errorf("この 5 分: %d・%d", total, errs)
	}
	now = now.Add(4 * time.Minute)
	if total, errs := m.last5(); total != 1 || errs != 1 {
		t.Errorf("古い分を除いた数: %d・%d", total, errs)
	}
	now = now.Add(10 * time.Minute)
	if total, _ := m.last5(); total != 0 {
		t.Errorf("すべて古い: %d", total)
	}
}

// 止めるときは、受け付け済みの登録・変更と長い作業の終わりを待つ（期限を過ぎたら誤りを返して止める）。
func TestDrainWaitsForInflight(t *testing.T) {
	s := &Server{}
	endWrite := s.maint.begin("POST", false)
	endLong := s.maint.begin("GET", true)
	s.maint.begin("GET", false)() // ふつうの読み取りは数えない
	if s.maint.writes.Load() != 1 || s.maint.longs.Load() != 1 {
		t.Fatalf("数: %d・%d", s.maint.writes.Load(), s.maint.longs.Load())
	}
	short, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := s.Drain(short); err == nil {
		t.Fatal("受け付け済みの作業があるのに、待たずに終えました")
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		endWrite()
		endLong()
	}()
	ctx, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	if err := s.Drain(ctx); err != nil {
		t.Fatalf("終わるのを待てませんでした: %v", err)
	}
	if !s.maint.draining.Load() {
		t.Error("止めるところの印がありません")
	}
}
