// Package biz は業務パッケージ（販売・勤怠・休暇など）で共通に使う型をまとめる。
//
//   - ValidationError: 入力内容の誤り（項目ごとの説明つき）。HTTP では 422
//   - StateError: いまの状態ではできない操作（原因と対処つき）。HTTP では 409
//   - Actor: 操作した人（作成者と操作履歴の記録に使う）
package biz

import (
	"errors"

	"gyomu/app/internal/audit"
)

// ValidationError は入力内容の誤り（項目ごとのメッセージつき）。
type ValidationError struct {
	Message string
	Fields  map[string]string
}

func (e *ValidationError) Error() string { return e.Message }

// Invalid は項目ごとの誤りをまとめたエラーを返す。
func Invalid(fields map[string]string) error {
	return &ValidationError{Message: "入力内容を確認してください。", Fields: fields}
}

// InvalidField は 1 項目の誤りを返す。
func InvalidField(field, message string) error {
	return Invalid(map[string]string{field: message})
}

// StateError は「いまの状態ではできない操作」。原因と対処を持つ。
type StateError struct {
	Code    string
	Message string
	Remedy  string
}

func (e *StateError) Error() string { return e.Message }

// State は StateError を作る。
func State(code, message, remedy string) *StateError {
	return &StateError{Code: code, Message: message, Remedy: remedy}
}

// IsCode は err が指定の種類の StateError かを返す。
func IsCode(err error, code string) bool {
	var se *StateError
	return errors.As(err, &se) && se.Code == code
}

// Actor は操作した人。
type Actor struct {
	UserID    int64
	LoginID   string
	IP        string
	UserAgent string
	RequestID string
}

// Entry は操作履歴の 1 行を組み立てる。
func (a Actor) Entry(action, targetType string, targetID int64, summary string, detail any) audit.Entry {
	uid, tid := a.UserID, targetID
	return audit.Entry{
		ActorUserID: &uid, ActorLoginID: a.LoginID,
		Action: action, TargetType: targetType, TargetID: &tid,
		Summary: summary, Detail: detail,
		IP: a.IP, UserAgent: a.UserAgent, RequestID: a.RequestID,
	}
}
