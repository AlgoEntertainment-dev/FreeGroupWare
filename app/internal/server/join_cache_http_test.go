package server_test

import (
	"net/http"
	"testing"
)

// 社員の招待のリンク（/join?code=…）は URL に合言葉が入るため、画面の入り口を no-store で返し、
// ブラウザのキャッシュに URL を鍵として残さない（ほかの画面の入り口は、これまでどおり no-cache。2026-09-28 の確かめ）。
func TestJoinPageIsNotStored(t *testing.T) {
	h := newHarness(t)
	get := func(path string) *http.Response {
		t.Helper()
		resp, err := http.Get(h.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}
	if r := get("/join?code=abcdefghijklmnopqrstuvwxyz0123456789"); r.StatusCode != http.StatusOK ||
		r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("/join: %d Cache-Control=%q Referrer-Policy=%q", r.StatusCode, r.Header.Get("Cache-Control"), r.Header.Get("Referrer-Policy"))
	}
	if r := get("/"); r.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("/: Cache-Control=%q（no-cache のまま）", r.Header.Get("Cache-Control"))
	}
}
