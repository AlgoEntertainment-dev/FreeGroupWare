package server_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"gyomu/app/internal/seed"
)

// お試し用データ（練習用の取引）を入れると、見積の一覧・売上の集計・ホーム・作業工程表に出て、
// 消すと出なくなること（画面が使う API を通して確かめる）。
// ただし、発行した帳票（確定した見積・納品・発行した請求書・返還請求書）と、それに結びつく
// お客様・受注・入金は、お試し用でも消さずに残す。残したことは結果で知らせる。
func TestDemoPracticeDataOnScreens(t *testing.T) {
	h := newHarness(t)
	h.setup()
	admin := h.login("admin", adminPassword)

	res := admin.do("POST", "/api/demo", nil)
	if res.status != http.StatusCreated {
		t.Fatalf("お試し用データを入れられません: %d %s", res.status, res.errorMessage())
	}
	var installed struct {
		Quotes         int      `json:"quotes"`
		EnabledModules []string `json:"enabled_modules"`
		Message        string   `json:"message"`
	}
	res.decode(t, &installed)
	if installed.Quotes != 2 || len(installed.EnabledModules) == 0 || !strings.Contains(installed.Message, "「見積管理」") {
		t.Fatalf("結果が想定と違います: %+v", installed)
	}

	type counts struct {
		quotes                                 int
		report                                 int64
		ordersOpen, projectsOpen, belowReorder float64
		gantt, late                            int
	}
	get := func(path string, dst any) {
		t.Helper()
		r := admin.do("GET", path, nil)
		if r.status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, r.status, r.errorMessage())
		}
		r.decode(t, dst)
	}
	read := func() counts {
		t.Helper()
		var c counts
		var list struct {
			Total int `json:"total"`
		}
		get("/api/quotes?q="+url.QueryEscape("デモ"), &list)
		c.quotes = list.Total
		var rep struct {
			Total int64 `json:"total"`
		}
		get("/api/sales/report?basis=order&group_by=month&from=2000-01-01&to=2099-12-31", &rep)
		c.report = rep.Total
		var dash struct {
			Sales      map[string]any `json:"sales"`
			Operations map[string]any `json:"operations"`
		}
		get("/api/dashboard", &dash)
		c.ordersOpen, _ = dash.Sales["orders_open"].(float64)
		c.projectsOpen, _ = dash.Operations["projects_open"].(float64)
		c.belowReorder, _ = dash.Operations["stock_below_reorder"].(float64)
		var gantt struct {
			Items []struct {
				Late bool `json:"late"`
			} `json:"items"`
		}
		get("/api/process/gantt", &gantt)
		c.gantt = len(gantt.Items)
		for _, g := range gantt.Items {
			if g.Late {
				c.late++
			}
		}
		return c
	}

	// 作業工程表の既定の期間（1 週間前から）には、終わった下見の工程を除く 3 件が入り、1 件が遅れ
	if got := read(); got.quotes != 2 || got.report <= 0 || got.ordersOpen != 2 || got.projectsOpen != 1 ||
		got.belowReorder != 1 || got.gantt != 3 || got.late != 1 {
		t.Fatalf("お試しの取引が画面の数字に出ていません: %+v", got)
	}

	res = admin.do("DELETE", "/api/demo", nil)
	if res.status != http.StatusOK {
		t.Fatalf("お試し用データを消せません: %d %s", res.status, res.errorMessage())
	}
	var removed struct {
		Message string `json:"message"`
		Removed struct {
			Retained seed.RetainedResult `json:"retained"`
		} `json:"removed"`
	}
	res.decode(t, &removed)
	if !strings.Contains(removed.Message, "消しました") {
		t.Errorf("削除の結果のメッセージが想定と違います: %s", removed.Message)
	}
	// 発行した帳票（確定した見積・納品・発行した請求書・返還請求書）と、それに結びつくお客様・受注・入金は、
	// お試し用のデータでも消さない（2026-09-16 の持ち主の決め）。
	// 残したことは、削除の結果で知らせる
	kept := removed.Removed.Retained
	if kept.Documents() == 0 {
		t.Errorf("残した発行済みの帳票の件数を知らせていません: %+v", kept)
	}
	if !strings.Contains(removed.Message, "残しました") {
		t.Errorf("残したことをメッセージに書いていません: %s", removed.Message)
	}
	// 画面の数字には、残した帳票のぶんだけが出る。工程・在庫・作業工程表は、お試しのものが残らない
	got := read()
	if got.quotes != kept.Quotes || got.report <= 0 || got.ordersOpen != float64(kept.Orders) {
		t.Errorf("残した帳票が画面の数字に出ていません: %+v（残した帳票 %+v）", got, kept)
	}
	if got.projectsOpen != 0 || got.belowReorder != 0 || got.gantt != 0 || got.late != 0 {
		t.Errorf("消したあとも、帳票でない お試しの取引が画面の数字に残っています: %+v", got)
	}
}
