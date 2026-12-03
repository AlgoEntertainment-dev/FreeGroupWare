// Package httpx は HTTP 層の共通処理（JSON 応答・エラー整形・ミドルウェア）を担う。
package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
)

// APIError は利用者へ返すエラー。
//
// 要件どおり「原因」と「どうすればよいか」を日本語で示す。
// HTTP のコード番号だけを見せない。
type APIError struct {
	Status int `json:"-"`
	// Code は画面側が分岐に使う識別子（利用者には見せない）。
	Code string `json:"code"`
	// Message は何が起きたかの説明。
	Message string `json:"message"`
	// Remedy はどうすればよいかの案内。
	Remedy string `json:"remedy,omitempty"`
	// Fields は入力項目ごとのエラー（項目名 → 説明）。
	Fields map[string]string `json:"fields,omitempty"`

	// cause は内部向け。応答には含めない（内部構造を漏らさないため）。
	cause error
}

func (e *APIError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.cause)
	}
	return e.Message
}

func (e *APIError) Unwrap() error { return e.cause }

// WithCause は内部エラーを添える（ログにだけ出る）。
func (e *APIError) WithCause(err error) *APIError {
	e.cause = err
	return e
}

// WithField は項目ごとのエラーを追加する。
func (e *APIError) WithField(name, message string) *APIError {
	if e.Fields == nil {
		e.Fields = map[string]string{}
	}
	e.Fields[name] = message
	return e
}

// ---------------------------------------------------------------------------
// よく使うエラー
// ---------------------------------------------------------------------------

// BadRequest は入力内容の誤り。
func BadRequest(message, remedy string) *APIError {
	return &APIError{Status: http.StatusBadRequest, Code: "bad_request", Message: message, Remedy: remedy}
}

// Unauthorized は未ログイン。
func Unauthorized() *APIError {
	return &APIError{
		Status:  http.StatusUnauthorized,
		Code:    "unauthorized",
		Message: "ログインの有効期限が切れました。",
		Remedy:  "もう一度ログインしてください。",
	}
}

// Forbidden は権限不足。
func Forbidden(detail string) *APIError {
	remedy := "この操作を行うには権限が必要です。管理者にお問い合わせください。"
	if detail != "" {
		remedy = detail
	}
	return &APIError{
		Status:  http.StatusForbidden,
		Code:    "forbidden",
		Message: "この操作を行う権限がありません。",
		Remedy:  remedy,
	}
}

// NotFound は対象が見つからない。
func NotFound(what string) *APIError {
	if what == "" {
		what = "対象のデータ"
	}
	return &APIError{
		Status:  http.StatusNotFound,
		Code:    "not_found",
		Message: what + "が見つかりませんでした。",
		Remedy:  "すでに削除されている可能性があります。一覧を再読み込みして確認してください。",
	}
}

// Conflict は更新競合。
func Conflict() *APIError {
	return &APIError{
		Status:  http.StatusConflict,
		Code:    "conflict",
		Message: "ほかの方が先に更新しました。",
		Remedy:  "画面を再読み込みして、最新の内容を確認してからもう一度操作してください。",
	}
}

// UnprocessableEntity は入力の検証エラー。
func UnprocessableEntity(message string) *APIError {
	return &APIError{
		Status:  http.StatusUnprocessableEntity,
		Code:    "validation_error",
		Message: message,
		Remedy:  "赤色で示された項目を修正してください。",
	}
}

// Internal は想定外の内部エラー。詳細は応答に含めず、ログにだけ残す。
func Internal(err error) *APIError {
	return &APIError{
		Status:  http.StatusInternalServerError,
		Code:    "internal_error",
		Message: "処理中に問題が発生しました。",
		Remedy:  "しばらく待ってからもう一度お試しください。繰り返し発生する場合は管理者にお知らせください。",
		cause:   err,
	}
}

// ---------------------------------------------------------------------------
// 応答
// ---------------------------------------------------------------------------

// WriteJSON は JSON を返す。
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// 一覧や帳票のキャッシュによる情報漏れを防ぐ
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)

	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// ヘッダは送信済みのため、ここではログに残すだけ
		slog.Error("応答の書き込みに失敗しました", "error", err)
	}
}

type errorEnvelope struct {
	Error *APIError `json:"error"`
}

// WriteError はエラーを JSON で返す。
//
// APIError 以外のエラーは内部エラーとして扱い、詳細を利用者へ見せない。
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		apiErr = Internal(err)
	}

	// 500 系は原因をログへ残す（利用者には返さない）
	if apiErr.Status >= 500 {
		slog.Error("要求の処理に失敗しました",
			"path", r.URL.Path,
			"method", r.Method,
			"request_id", RequestIDFrom(r.Context()),
			"error", apiErr.Error(),
		)
	}

	WriteJSON(w, apiErr.Status, errorEnvelope{Error: apiErr})
}

// DecodeJSON は要求本文を読み取る。
//
// 本文のサイズを制限し、未知の項目を拒否する。
// 未知の項目を黙って無視すると、綴り違いに気づけないため。
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	const maxBody = 1 << 20 // 1 MiB（添付ファイルは別経路）
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return BadRequest(
			"送信内容を読み取れませんでした。",
			"入力内容を確認して、もう一度お試しください。",
		).WithCause(err)
	}
	return nil
}
