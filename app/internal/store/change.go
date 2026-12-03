package store

// マイグレーションの変わり方の分け方（戻せる変更と戻せない変更）。
//
//	compatible（前の版がそのまま使える）: 新しい表・NULL か既定の値のある新しい列・一意でない索引だけを足す。前の版の書き込みを
//	    断る決まり（trigger・一意の索引・外部キーのある表への制約）を足さない。前の版の実行ファイルに戻すだけで戻せる
//	    （データを戻さないので、更新のあとの入力も消えない）
//	transforming（作り替え）: 表・列を消す・名前を変える・データを書き換える・trigger や一意の索引を足す など。戻すには、更新の前の
//	    データベースの写し（pre-migrate）に戻す（更新のあとの入力は消える）
//
// 決めるのはマイグレーションを書いた人で、SQL の先頭のコメントに書く:
//
//	-- gyomu:change=compatible
//	-- gyomu:change=transforming
//
// 書いていない前からのマイグレーション（0041 まで）は、戻せないもの（transforming）として扱う。新しいマイグレーション（0042 から）は
// 書くことを試験で求める。DetectChange は、書いた人の手がかり（と、試験での食い違いの確かめ）で、決めの代わりにはしない。

import (
	"regexp"
	"strings"
)

// マイグレーションの変わり方。
const (
	ChangeCompatible   = "compatible"
	ChangeTransforming = "transforming"
)

// FirstDeclaredMigration は、変わり方を書くことを求める最初のマイグレーションの番号（これより前は書いていない）。
const FirstDeclaredMigration = 42

var changeHeaderRE = regexp.MustCompile(`(?m)^\s*--\s*gyomu:change\s*=\s*([a-z_]+)\s*$`)

// DeclaredChange は、SQL の先頭のコメントに書いた変わり方を返す（書いていなければ空）。
func DeclaredChange(sql string) string {
	m := changeHeaderRE.FindStringSubmatch(sql)
	if m == nil {
		return ""
	}
	switch m[1] {
	case ChangeCompatible, ChangeTransforming:
		return m[1]
	}
	return "invalid:" + m[1]
}

// Change は、このマイグレーションの変わり方（書いていなければ transforming として扱う）。
func (m Migration) Change() string {
	if d := DeclaredChange(m.SQL); d == ChangeCompatible || d == ChangeTransforming {
		return d
	}
	return ChangeTransforming
}

var (
	createTableRE   = regexp.MustCompile(`(?is)^CREATE\s+TABLE\s+(IF\s+NOT\s+EXISTS\s+)?[A-Za-z_][A-Za-z0-9_]*\s*\(`)
	createIndexRE   = regexp.MustCompile(`(?is)^CREATE\s+INDEX\s`)
	addColumnRE     = regexp.MustCompile(`(?is)^ALTER\s+TABLE\s+[A-Za-z_][A-Za-z0-9_]*\s+ADD\s+(COLUMN\s+)?`)
	notNullNoDefRE  = regexp.MustCompile(`(?is)\bNOT\s+NULL\b`)
	defaultRE       = regexp.MustCompile(`(?is)\bDEFAULT\b`)
	insertValuesRE  = regexp.MustCompile(`(?is)^INSERT\s+(OR\s+IGNORE\s+)?INTO\s+[A-Za-z_][A-Za-z0-9_]*\s*(\([^)]*\))?\s*VALUES\s`)
	commentPrefixRE = regexp.MustCompile(`(?m)^\s*--.*$`)
)

// DetectChange は、SQL の文から変わり方の手がかりを返す（足すだけの文だけなら compatible、そうでなければ transforming）。
// trigger・一意の索引・NOT NULL で既定の値の無い列・既存の行の書き換え・消す・名前を変える は、どれも transforming にする。
func DetectChange(sql string) string {
	for _, stmt := range splitStatements(sql) {
		s := strings.TrimSpace(commentPrefixRE.ReplaceAllString(stmt, ""))
		if s == "" {
			continue
		}
		switch {
		case createTableRE.MatchString(s):
			if regexp.MustCompile(`(?is)\bAS\s+SELECT\b`).MatchString(s) {
				return ChangeTransforming
			}
		case createIndexRE.MatchString(s):
			// 一意でない索引だけ（CREATE UNIQUE INDEX は前の版の書き込みを断ることがある）
		case addColumnRE.MatchString(s):
			if notNullNoDefRE.MatchString(s) && !defaultRE.MatchString(s) {
				return ChangeTransforming
			}
			if regexp.MustCompile(`(?is)\b(REFERENCES|UNIQUE|CHECK)\b`).MatchString(s) {
				return ChangeTransforming
			}
		case insertValuesRE.MatchString(s):
			// 決まった行を足すだけ（既存の行は変えない）
		default:
			return ChangeTransforming
		}
	}
	return ChangeCompatible
}
