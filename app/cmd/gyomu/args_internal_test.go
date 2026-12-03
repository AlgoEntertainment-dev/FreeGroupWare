package main

// 知らない指示の断り方と、root での起動の断り方（args.go）。

import (
	"bytes"
	"strings"
	"testing"
)

func TestRejectUnknownArgs(t *testing.T) {
	cases := []struct {
		name string
		rest []string
		want int
	}{
		{"何も余っていない", nil, -1},
		{"無いサブコマンド", []string{"read-only", "-on"}, 2},
		{"打ち間違い", []string{"migrate-chek"}, 2},
		{"余ったフラグ", []string{"-on"}, 2},
	}
	for _, c := range cases {
		var b bytes.Buffer
		got := rejectUnknownArgs(c.rest, &b)
		if got != c.want {
			t.Fatalf("%s: 終了の番号 %d（望む %d）", c.name, got, c.want)
		}
		if c.want < 0 {
			if b.Len() != 0 {
				t.Fatalf("%s: 何も出さないはずが %q", c.name, b.String())
			}
			continue
		}
		out := b.String()
		for _, want := range []string{"使い方", "アプリは起動していません", "storage-reconcile"} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s: %q が出ていません: %q", c.name, want, out)
			}
		}
	}
}

func TestRejectUnknownArgsSuggestsNearest(t *testing.T) {
	var b bytes.Buffer
	rejectUnknownArgs([]string{"storage-reconcil"}, &b)
	if !strings.Contains(b.String(), "もしかして: storage-reconcile") {
		t.Fatalf("近い指示を教えていません: %q", b.String())
	}
}
