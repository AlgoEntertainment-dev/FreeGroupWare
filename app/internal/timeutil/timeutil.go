// Package timeutil は日時の扱いを 1 か所にまとめる。
//
// 規約
//   - DB へは RFC3339 の UTC 文字列で保存する
//   - 画面表示と締日判定は会社設定のタイムゾーン（既定 Asia/Tokyo）で行う
//   - 「日付だけ」の項目は YYYY-MM-DD 文字列とし、タイムゾーン変換をしない
package timeutil

import (
	"time"
)

// JST は既定のタイムゾーン。
// Windows には IANA のタイムゾーンデータベースが無いことがあるため、
// LoadLocation に失敗しても動くよう固定オフセットを用意する。
var JST = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Tokyo"); err == nil {
		return loc
	}
	return time.FixedZone("JST", 9*60*60)
}()

// Location は名前からタイムゾーンを解決する。解決できなければ JST を返す。
func Location(name string) *time.Location {
	if name == "" {
		return JST
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	if name == "Asia/Tokyo" {
		return JST
	}
	return JST
}

// Now（業務の時計のいま）は clock.go にある。テストと開発・検証の起動では差し替えられる。

// Format は DB 保存用の文字列へ変換する（RFC3339 / UTC / 秒精度）。
func Format(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// NowString は現在時刻を DB 保存用の文字列で返す。
func NowString() string { return Format(Now()) }

// Parse は DB から読んだ文字列を time.Time へ戻す。
func Parse(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

// ParseOrZero は解析に失敗したらゼロ値を返す（表示用の緩い変換）。
func ParseOrZero(s string) time.Time {
	t, err := Parse(s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// DateLayout は「日付だけ」の項目の書式。
const DateLayout = "2006-01-02"

// DateIn は指定タイムゾーンでの日付文字列（YYYY-MM-DD）を返す。
func DateIn(t time.Time, loc *time.Location) string {
	return t.In(loc).Format(DateLayout)
}

// Today は指定タイムゾーンでの今日の日付文字列を返す。
func Today(loc *time.Location) string { return DateIn(Now(), loc) }

// ParseDate は YYYY-MM-DD を指定タイムゾーンの 0 時として解釈する。
func ParseDate(s string, loc *time.Location) (time.Time, error) {
	return time.ParseInLocation(DateLayout, s, loc)
}

// IsValidDate は YYYY-MM-DD として妥当かを返す（空文字は妥当として扱う）。
func IsValidDate(s string) bool {
	if s == "" {
		return true
	}
	_, err := time.Parse(DateLayout, s)
	return err == nil
}
