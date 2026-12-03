package filescan

import (
	"context"
	"testing"
)

// statusScanner は、状態（種類・使えるか・版）だけを決めた、この試験の検査器。
type statusScanner struct{ st Status }

func (s statusScanner) Name() string                                 { return s.st.Name }
func (s statusScanner) Scan(context.Context, string) (Result, error) { return Result{}, nil }
func (s statusScanner) Status(context.Context) Status                { return s.st }

// リアルタイム保護が止めた（検査器の検査の前に止まった）記録にも、そのときの検査器のエンジンと定義の版を入れる
// （利用者の指示: 記録に定義・エンジンの版を残す）。別の製品の検査の命令のとき・検査器を使えないときは入れない。
// 検査器が検査した記録の版は、そのまま（上書きしない）。
func TestRealtimeRecordGetsScannerVersions(t *testing.T) {
	defender := Status{Name: "Microsoft Defender", Kind: "defender", Ready: true, EngineVersion: "1.1.1", SignatureVersion: "2.2.2"}
	for _, c := range []struct {
		name       string
		st         Status
		rec        Record
		wantEngine string
		wantSig    string
	}{
		{"Defender が使えるとき", defender, Record{Scanner: realtimeName}, "1.1.1", "2.2.2"},
		{"検査の命令（別の製品）のとき", Status{Name: "ClamAV", Kind: "command", Ready: true, EngineVersion: "9", SignatureVersion: "9"}, Record{Scanner: realtimeName}, "", ""},
		{"検査器を使えないとき", Status{Name: "Microsoft Defender", Kind: "defender", Ready: false, EngineVersion: "1.1.1"}, Record{Scanner: realtimeName}, "", ""},
		{"検査器が検査した記録", defender, Record{Scanner: "Microsoft Defender"}, "", ""},
		{"版がもう入っている記録", defender, Record{Scanner: realtimeName, Engine: "0.9", Signature: "0.8"}, "0.9", "0.8"},
	} {
		in := New(Options{Dir: t.TempDir(), Scanner: statusScanner{st: c.st}})
		rec := c.rec
		in.withScannerVersions(context.Background(), &rec)
		if rec.Engine != c.wantEngine || rec.Signature != c.wantSig {
			t.Errorf("%s: エンジン %q・定義 %q（%q・%q のはず）", c.name, rec.Engine, rec.Signature, c.wantEngine, c.wantSig)
		}
	}
}
