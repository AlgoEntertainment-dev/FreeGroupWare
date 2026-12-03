package main

// 知らない指示・打ち間違いで、アプリが黙って起動してしまわないようにする守り。
//
// 起きたこと（2026-09-17）: `gyomu read-only -on` という**無い指示**を渡したとき、flag は
// 「read-only」を余りの言葉として捨てるだけだったため、そのまま**業務サーバーが起動**し、
// 待受の口を掴み、root の持ち場に新しいデータの置き場まで作ってしまった。
//
// 決め
//   - 知らない指示・余りの言葉があれば、**使い方を標準エラーへ出して、0 以外で終わる**
//   - その判断は、設定を読む前・データの置き場を触る前に行う（何も作らない・何も開かない）
//   - 待受の口・仕事の割り当て・データベースは、いっさい起動しない

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// subcommands は、この実行ファイルが受け取る指示（main の振り分けと同じ並び）。
var subcommands = []struct{ name, what string }{
	{"storage-reconcile", "置き場のファイルと記録を照らし合わせて報告する（何も消さない）"},
}

// usageTo は、使い方（指示の一覧とフラグ）を書き出す。
func usageTo(w io.Writer) {
	fmt.Fprintf(w, "使い方:\n  %s [フラグ]                 業務のサーバーを起動する\n", exeName())
	fmt.Fprintf(w, "  %s <指示> [フラグ]           下の指示のどれかを行う\n\n指示:\n", exeName())
	for _, c := range subcommands {
		fmt.Fprintf(w, "  %-20s %s\n", c.name, c.what)
	}
	fmt.Fprint(w, "\nフラグ:\n")
	old := flag.CommandLine.Output()
	flag.CommandLine.SetOutput(w)
	flag.PrintDefaults()
	flag.CommandLine.SetOutput(old)
}

func exeName() string {
	if len(os.Args) > 0 && os.Args[0] != "" {
		return os.Args[0]
	}
	return "gyomu"
}

// rejectUnknownArgs は、フラグを読んだあとに余った言葉（知らない指示・打ち間違い）があれば、
// 使い方を標準エラーへ出して、終了の番号（0 以外）を返す。余りが無ければ -1 を返す。
//
// **ここでは、設定もデータベースも読まない。**
func rejectUnknownArgs(rest []string, w io.Writer) int {
	if len(rest) == 0 {
		return -1
	}
	first := rest[0]
	switch {
	case strings.HasPrefix(first, "-"):
		fmt.Fprintf(w, "知らないフラグです: %s\n\n", first)
	default:
		fmt.Fprintf(w, "知らない指示です: %s\n", first)
		if near := nearest(first); near != "" {
			fmt.Fprintf(w, "もしかして: %s\n", near)
		}
		fmt.Fprint(w, "\n")
	}
	fmt.Fprint(w, "アプリは起動していません（データベース・待受の口・仕事の割り当ては、いっさい作っていません）。\n\n")
	usageTo(w)
	return 2
}

// nearest は、打ち間違いに近い指示を 1 つ返す（無ければ空）。
func nearest(s string) string {
	best, bestD := "", 4
	for _, c := range subcommands {
		if d := editDistance(strings.ToLower(s), c.name); d < bestD {
			best, bestD = c.name, d
		}
	}
	return best
}

// editDistance は、2 つの言葉の違いの数（挿入・削除・置換）。
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min3(cur[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		copy(prev, cur)
	}
	return prev[len(rb)]
}

func min3(a, b, c int) int {
	if b < a {
		a = b
	}
	if c < a {
		a = c
	}
	return a
}
