// searchbench は、横断検索の性能の試験（GYOMU_PERF=1 の TestSearchPerformance・TestSearchMailPerformance）の結果の JSON を
// まとめ（回数ぶんの中央値と、目標に届いたか）、前と後を比べる。tools/search-bench.sh から使う（標準のライブラリだけ。どのモジュールにも入れない）。
//
//	go run tools/searchbench/main.go summarize <出力の置き場>
//	go run tools/searchbench/main.go compare <前の出力の置き場> <後の出力の置き場>
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 目標（検索の速さの目安）
const (
	targetSingleP95    = 500.0
	targetConc10P95    = 1000.0
	targetConc50P95    = 2000.0
	targetRebuildP95   = 1000.0
	summaryFileName    = "summary.json"
	compareFileName    = "compare.json"
	perfFileName       = "perf.json"
	perfMailFileName   = "perf-mail.json"
	metricNotAvailable = -1.0
)

type latency struct {
	Users   int     `json:"users"`
	Queries int     `json:"queries"`
	Errors  int     `json:"errors"`
	P50     float64 `json:"p50_ms"`
	P95     float64 `json:"p95_ms"`
	P99     float64 `json:"p99_ms"`
	Max     float64 `json:"max_ms"`
	QPS     float64 `json:"queries_per_second"`
}

type single struct {
	Name string  `json:"name"`
	P50  float64 `json:"p50_ms"`
	P95  float64 `json:"p95_ms"`
	Max  float64 `json:"max_ms"`
}

type common struct {
	Who string  `json:"who"`
	Ms  float64 `json:"ms"`
}

// perfReport は TestSearchPerformance の結果（使う値だけ）。
type perfReport struct {
	Index struct {
		Documents    int64   `json:"documents"`
		BuildSeconds float64 `json:"build_seconds"`
		Bytes        int64   `json:"bytes"`
	} `json:"index"`
	Single            []single  `json:"single_user"`
	Search            []latency `json:"search"`
	CommonTerm        []common  `json:"common_term"`
	UpdateToVisibleMs float64   `json:"update_to_visible_ms"`
	BulkUpdate        struct {
		NextSearchMs float64 `json:"next_search_ms"`
	} `json:"bulk_update"`
	Reindex struct {
		Seconds      float64  `json:"seconds"`
		DuringSearch latency  `json:"during_search"`
		UntilDone    *latency `json:"during_search_until_done"`
	} `json:"reindex"`
	HeapMB float64 `json:"heap_mb"`
}

// perfMailReport は TestSearchMailPerformance の結果（使う値だけ）。
type perfMailReport struct {
	Index struct {
		BuildSeconds float64 `json:"build_seconds"`
		Bytes        int64   `json:"bytes"`
	} `json:"index"`
	FirstPage  []single `json:"first_page"`
	Paging     []single `json:"paging"`
	Filters    []single `json:"filters"`
	CommonTerm []common `json:"common_term"`
	Concurrent latency  `json:"concurrent_20"`
	Freshness  struct {
		AfterSendMs           float64 `json:"after_send_ms"`
		AfterOwnPurgeMs       float64 `json:"after_own_purge_ms"`
		AfterEveryonePurgedMs float64 `json:"after_everyone_purged_ms"`
	} `json:"freshness"`
	Reindex struct {
		Seconds      float64 `json:"seconds"`
		Bytes        int64   `json:"bytes"`
		DuringSearch latency `json:"during_search"`
	} `json:"reindex"`
}

// metric は、1 つの値の、回ごとの値と中央値。
type metric struct {
	Median float64   `json:"median"`
	Values []float64 `json:"values"`
}

type summary struct {
	Dir     string             `json:"dir"`
	Runs    int                `json:"runs"`
	Metrics map[string]*metric `json:"metrics"`
	Targets map[string]bool    `json:"targets"`
	Notes   []string           `json:"notes,omitempty"`
}

func (s *summary) add(key string, v float64) {
	m := s.Metrics[key]
	if m == nil {
		m = &metric{}
		s.Metrics[key] = m
	}
	m.Values = append(m.Values, v)
}

func median(vs []float64) float64 {
	if len(vs) == 0 {
		return metricNotAvailable
	}
	s := append([]float64(nil), vs...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

func readJSON(path string, dst any) (bool, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, dst)
}

func addLatency(s *summary, prefix string, l latency) {
	s.add(prefix+".p50_ms", l.P50)
	s.add(prefix+".p95_ms", l.P95)
	s.add(prefix+".p99_ms", l.P99)
	s.add(prefix+".max_ms", l.Max)
	s.add(prefix+".qps", l.QPS)
	s.add(prefix+".errors", float64(l.Errors))
}

func summarize(dir string) (*summary, error) {
	runs, err := filepath.Glob(filepath.Join(dir, "run*"))
	if err != nil {
		return nil, err
	}
	sort.Strings(runs)
	s := &summary{Dir: dir, Metrics: map[string]*metric{}, Targets: map[string]bool{}}
	for _, run := range runs {
		var p perfReport
		ok, err := readJSON(filepath.Join(run, perfFileName), &p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", run, err)
		}
		if ok {
			s.Runs++
			worst := 0.0
			for _, g := range p.Single {
				s.add("search.single."+g.Name+".p50_ms", g.P50)
				s.add("search.single."+g.Name+".p95_ms", g.P95)
				worst = math.Max(worst, g.P95)
			}
			s.add("search.single.worst_p95_ms", worst)
			for _, l := range p.Search {
				addLatency(s, fmt.Sprintf("search.concurrent_%d", l.Users), l)
			}
			for _, c := range p.CommonTerm {
				s.add("search.common_term."+c.Who+".ms", c.Ms)
			}
			s.add("search.update_to_visible_ms", p.UpdateToVisibleMs)
			s.add("search.bulk_update_next_search_ms", p.BulkUpdate.NextSearchMs)
			s.add("search.reindex.seconds", p.Reindex.Seconds)
			addLatency(s, "search.reindex.during_search", p.Reindex.DuringSearch)
			if p.Reindex.UntilDone != nil {
				addLatency(s, "search.reindex.during_search_until_done", *p.Reindex.UntilDone)
			}
			s.add("search.index.build_seconds", p.Index.BuildSeconds)
			s.add("search.index.bytes", float64(p.Index.Bytes))
			s.add("search.heap_mb", p.HeapMB)
		}
		var m perfMailReport
		ok, err = readJSON(filepath.Join(run, perfMailFileName), &m)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", run, err)
		}
		if ok {
			worst := 0.0
			for _, g := range m.FirstPage {
				s.add("mail.first_page."+g.Name+".p50_ms", g.P50)
				worst = math.Max(worst, g.P95)
			}
			s.add("mail.first_page.worst_p95_ms", worst)
			for _, g := range m.Paging {
				s.add("mail.paging."+g.Name+".p50_ms", g.P50)
			}
			for _, g := range m.Filters {
				s.add("mail.filters."+g.Name+".p50_ms", g.P50)
			}
			for _, c := range m.CommonTerm {
				s.add("mail.common_term."+c.Who+".ms", c.Ms)
			}
			addLatency(s, "mail.concurrent_20", m.Concurrent)
			s.add("mail.freshness.after_send_ms", m.Freshness.AfterSendMs)
			s.add("mail.freshness.after_own_purge_ms", m.Freshness.AfterOwnPurgeMs)
			s.add("mail.freshness.after_everyone_purged_ms", m.Freshness.AfterEveryonePurgedMs)
			s.add("mail.reindex.seconds", m.Reindex.Seconds)
			addLatency(s, "mail.reindex.during_search", m.Reindex.DuringSearch)
			s.add("mail.index.build_seconds", m.Index.BuildSeconds)
			s.add("mail.index.bytes", float64(m.Index.Bytes))
		}
	}
	if s.Runs == 0 {
		return nil, fmt.Errorf("%s に結果（run*/%s）がありません", dir, perfFileName)
	}
	for _, m := range s.Metrics {
		m.Median = median(m.Values)
	}
	get := func(key string) float64 {
		if m := s.Metrics[key]; m != nil {
			return m.Median
		}
		return metricNotAvailable
	}
	within := func(key string, limit float64) bool {
		v := get(key)
		return v >= 0 && v <= limit
	}
	errorsZero := true
	for key, m := range s.Metrics {
		if strings.HasSuffix(key, ".errors") {
			for _, v := range m.Values {
				errorsZero = errorsZero && v == 0
			}
		}
	}
	s.Targets["single_p95_500ms"] = within("search.single.worst_p95_ms", targetSingleP95)
	s.Targets["concurrent_10_p95_1s"] = within("search.concurrent_10.p95_ms", targetConc10P95)
	s.Targets["concurrent_50_p95_2s"] = within("search.concurrent_50.p95_ms", targetConc50P95)
	s.Targets["during_rebuild_p95_1s"] = within("search.reindex.during_search.p95_ms", targetRebuildP95)
	if get("search.reindex.during_search_until_done.p95_ms") >= 0 {
		s.Targets["during_rebuild_until_done_p95_1s"] = within("search.reindex.during_search_until_done.p95_ms", targetRebuildP95)
	}
	if get("mail.reindex.during_search.p95_ms") >= 0 {
		s.Targets["mail_during_rebuild_p95_1s"] = within("mail.reindex.during_search.p95_ms", targetRebuildP95)
	}
	s.Targets["no_errors"] = errorsZero
	s.Notes = append(s.Notes, "値は回ごとの中央値。目標は、ひとりの 95%（4 つの組のいちばん遅いもの）・10 人と 50 人の同時の 95%・作り直しのあいだの 95%・失敗 0")
	return s, nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func keys(m map[string]*metric) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func printSummary(s *summary) {
	fmt.Printf("まとめ: %s（%d 回の中央値）\n", s.Dir, s.Runs)
	for _, k := range keys(s.Metrics) {
		fmt.Printf("  %-72s %12.1f\n", k, s.Metrics[k].Median)
	}
	var tk []string
	for k := range s.Targets {
		tk = append(tk, k)
	}
	sort.Strings(tk)
	fmt.Println("目標:")
	for _, k := range tk {
		mark := "届かない"
		if s.Targets[k] {
			mark = "届いた"
		}
		fmt.Printf("  %-40s %s\n", k, mark)
	}
}

type compareRow struct {
	Metric   string  `json:"metric"`
	Before   float64 `json:"before"`
	After    float64 `json:"after"`
	ChangePc float64 `json:"change_percent"`
}

func compare(before, after string) error {
	var b, a summary
	for _, p := range []struct {
		dir string
		dst *summary
	}{{before, &b}, {after, &a}} {
		ok, err := readJSON(filepath.Join(p.dir, summaryFileName), p.dst)
		if err != nil {
			return err
		}
		if !ok {
			s, err := summarize(p.dir)
			if err != nil {
				return err
			}
			*p.dst = *s
		}
	}
	var rows []compareRow
	fmt.Printf("%-72s %12s %12s %9s\n", "値", "前", "後", "変化")
	for _, k := range keys(a.Metrics) {
		bm := b.Metrics[k]
		if bm == nil {
			continue
		}
		r := compareRow{Metric: k, Before: bm.Median, After: a.Metrics[k].Median}
		if r.Before != 0 {
			r.ChangePc = (r.After - r.Before) / math.Abs(r.Before) * 100
		}
		rows = append(rows, r)
		fmt.Printf("%-72s %12.1f %12.1f %8.1f%%\n", k, r.Before, r.After, r.ChangePc)
	}
	fmt.Println("目標（前 → 後）:")
	var tk []string
	for k := range a.Targets {
		tk = append(tk, k)
	}
	sort.Strings(tk)
	for _, k := range tk {
		fmt.Printf("  %-40s %v → %v\n", k, b.Targets[k], a.Targets[k])
	}
	out := map[string]any{"before": b.Dir, "after": a.Dir, "rows": rows, "targets_before": b.Targets, "targets_after": a.Targets}
	return writeJSON(filepath.Join(after, compareFileName), out)
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "使い方: searchbench summarize <出力の置き場> | compare <前> <後>")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "summarize":
		var s *summary
		if s, err = summarize(os.Args[2]); err == nil {
			printSummary(s)
			err = writeJSON(filepath.Join(os.Args[2], summaryFileName), s)
		}
	case "compare":
		if len(os.Args) < 4 {
			err = fmt.Errorf("compare には前と後の出力の置き場が要ります")
		} else {
			err = compare(os.Args[2], os.Args[3])
		}
	default:
		err = fmt.Errorf("知らない指示です: %s", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "searchbench:", err)
		os.Exit(1)
	}
}
